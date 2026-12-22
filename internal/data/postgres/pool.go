package postgres

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultPoolMaxConns    = 4
	defaultPoolMaxIdleTime = 90 * time.Second
	defaultPoolMaxLifetime = 20 * time.Minute
	defaultPoolHealthTick  = 30 * time.Second
	maxCachedPools         = 128
	maxCACertFileBytes     = 2 << 20 // 2 MiB
)

type poolKey struct {
	serverID       string
	purpose        string
	targetRevision int
	connRevision   int
	host           string
	port           int
	database       string
	tlsMode        string
	caRef          string
	username       string
	passwordHash   string
	appName        string
}

type poolEntry struct {
	pool     *pgxpool.Pool
	lastUsed time.Time
}

type caCacheKey struct {
	path        string
	modTimeNano int64
	size        int64
}

// PooledConn wraps either a pooled *pgxpool.Conn or an unpooled *pgx.Conn fallback.
type PooledConn struct {
	poolConn *pgxpool.Conn
	rawConn  *pgx.Conn
}

func (c *PooledConn) Conn() *pgx.Conn {
	if c == nil {
		return nil
	}
	if c.poolConn != nil {
		return c.poolConn.Conn()
	}
	return c.rawConn
}

func (c *PooledConn) Release() {
	if c == nil {
		return
	}
	if c.poolConn != nil {
		c.poolConn.Release()
		return
	}
	if c.rawConn != nil {
		_ = c.rawConn.Close(context.Background())
	}
}

// PoolManager caches bounded pgx connection pools keyed by server, purpose, database, and config revision,
// and evicts/closes pools immediately on credential rotation, endpoint update, or server retirement.
type PoolManager struct {
	mu      sync.Mutex
	closed  bool
	pools   map[poolKey]*poolEntry
	caPools map[string]struct {
		key  caCacheKey
		pool *x509.CertPool
	}
}

func NewPoolManager() *PoolManager {
	return &PoolManager{
		pools: make(map[poolKey]*poolEntry),
		caPools: make(map[string]struct {
			key  caCacheKey
			pool *x509.CertPool
		}),
	}
}

func (pm *PoolManager) Acquire(
	ctx context.Context,
	ep Endpoint,
	appName string,
	dialTimeout time.Duration,
) (*PooledConn, error) {
	if pm == nil {
		conn, err := dialStandaloneConn(ctx, ep, appName, dialTimeout)
		if err != nil {
			return nil, err
		}
		return &PooledConn{rawConn: conn}, nil
	}

	pool, err := pm.getOrCreatePool(ep, appName, dialTimeout)
	if err != nil {
		return nil, err
	}
	pconn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return &PooledConn{poolConn: pconn}, nil
}

func (pm *PoolManager) getOrCreatePool(
	ep Endpoint,
	appName string,
	dialTimeout time.Duration,
) (*pgxpool.Pool, error) {
	key := makePoolKey(ep, appName)
	now := time.Now()

	pm.mu.Lock()
	if pm.closed {
		pm.mu.Unlock()
		return nil, errors.New("postgres pool manager is closed")
	}
	if existing, ok := pm.pools[key]; ok {
		existing.lastUsed = now
		p := existing.pool
		pm.mu.Unlock()
		return p, nil
	}
	pm.mu.Unlock()

	tlsCfg, fallbackCfg, err := pm.buildCachedTLSConfigs(ep.Host, ep.TLSMode, ep.CARef)
	if err != nil {
		return nil, err
	}
	connCfg, err := makeConnConfig(ep.Host, ep.Port, ep.Database, ep.Username, ep.Password, tlsCfg, fallbackCfg, dialTimeout)
	if err != nil {
		return nil, err
	}
	if appName != "" {
		connCfg.RuntimeParams["application_name"] = appName
	}

	poolCfg, err := pgxpool.ParseConfig("")
	if err != nil {
		return nil, err
	}
	poolCfg.ConnConfig = connCfg
	poolCfg.MaxConns = defaultPoolMaxConns
	poolCfg.MinConns = 0
	poolCfg.MaxConnIdleTime = defaultPoolMaxIdleTime
	poolCfg.MaxConnLifetime = defaultPoolMaxLifetime
	poolCfg.HealthCheckPeriod = defaultPoolHealthTick
	poolCfg.BeforeAcquire = func(_ context.Context, conn *pgx.Conn) bool {
		return conn != nil && !conn.PgConn().IsClosed()
	}

	created, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		return nil, err
	}

	var evicted []*pgxpool.Pool
	pm.mu.Lock()
	if pm.closed {
		pm.mu.Unlock()
		created.Close()
		return nil, errors.New("postgres pool manager is closed")
	}
	if existing, ok := pm.pools[key]; ok {
		existing.lastUsed = now
		p := existing.pool
		pm.mu.Unlock()
		created.Close()
		return p, nil
	}
	if len(pm.pools) >= maxCachedPools {
		var oldestKey poolKey
		var oldestTime time.Time
		first := true
		for k, entry := range pm.pools {
			if first || entry.lastUsed.Before(oldestTime) {
				oldestKey = k
				oldestTime = entry.lastUsed
				first = false
			}
		}
		if !first {
			evicted = append(evicted, pm.pools[oldestKey].pool)
			delete(pm.pools, oldestKey)
		}
	}
	pm.pools[key] = &poolEntry{pool: created, lastUsed: now}
	pm.mu.Unlock()

	for _, old := range evicted {
		go old.Close()
	}
	return created, nil
}

// EvictServer removes and asynchronously closes all cached pools belonging to serverID.
func (pm *PoolManager) EvictServer(serverID string) {
	if pm == nil || strings.TrimSpace(serverID) == "" {
		return
	}
	target := strings.TrimSpace(serverID)
	var toClose []*pgxpool.Pool

	pm.mu.Lock()
	for k, entry := range pm.pools {
		if k.serverID == target {
			toClose = append(toClose, entry.pool)
			delete(pm.pools, k)
		}
	}
	pm.mu.Unlock()

	for _, p := range toClose {
		go p.Close()
	}
}

// Close shuts down all cached PostgreSQL pools synchronously.
func (pm *PoolManager) Close() {
	if pm == nil {
		return
	}
	var toClose []*pgxpool.Pool
	pm.mu.Lock()
	if !pm.closed {
		pm.closed = true
		for k, entry := range pm.pools {
			toClose = append(toClose, entry.pool)
			delete(pm.pools, k)
		}
	}
	pm.mu.Unlock()

	var wg sync.WaitGroup
	for _, p := range toClose {
		wg.Add(1)
		go func(pool *pgxpool.Pool) {
			defer wg.Done()
			pool.Close()
		}(p)
	}
	wg.Wait()
}

// ActivePoolCount returns the number of cached pools (optionally filtered by serverID when non-empty).
func (pm *PoolManager) ActivePoolCount(serverID string) int {
	if pm == nil {
		return 0
	}
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if serverID == "" {
		return len(pm.pools)
	}
	n := 0
	for k := range pm.pools {
		if k.serverID == serverID {
			n++
		}
	}
	return n
}

func (pm *PoolManager) buildCachedTLSConfigs(host, tlsMode, caRef string) (*tls.Config, *tls.Config, error) {
	trimmedCA := strings.TrimSpace(caRef)
	if (tlsMode == "verify-ca" || tlsMode == "verify-full") && trimmedCA != "" {
		roots, err := pm.loadCachedCACertPool(trimmedCA)
		if err != nil {
			return nil, nil, err
		}
		return buildTLSConfigsWithRoots(host, tlsMode, roots)
	}
	return buildTLSConfigs(host, tlsMode, caRef)
}

func (pm *PoolManager) loadCachedCACertPool(caPath string) (*x509.CertPool, error) {
	info, err := os.Stat(caPath)
	if err != nil {
		return nil, fmt.Errorf("read CA certificate %q: %v", caPath, sanitizeError(err))
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("CA file %q must be a regular PEM file", caPath)
	}
	if info.Size() <= 0 || info.Size() > maxCACertFileBytes {
		return nil, fmt.Errorf("CA file %q exceeds maximum 2 MiB size", caPath)
	}
	ck := caCacheKey{
		path:        caPath,
		modTimeNano: info.ModTime().UnixNano(),
		size:        info.Size(),
	}

	pm.mu.Lock()
	if cached, ok := pm.caPools[caPath]; ok && cached.key == ck {
		pool := cached.pool
		pm.mu.Unlock()
		return pool, nil
	}
	pm.mu.Unlock()

	pemBytes, err := readBoundedRegularFile(caPath, maxCACertFileBytes)
	if err != nil {
		return nil, fmt.Errorf("read CA certificate %q: %v", caPath, sanitizeError(err))
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("CA file %q does not contain valid PEM certificates", caPath)
	}

	pm.mu.Lock()
	pm.caPools[caPath] = struct {
		key  caCacheKey
		pool *x509.CertPool
	}{key: ck, pool: roots}
	pm.mu.Unlock()
	return roots, nil
}

func readBoundedRegularFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if info.Size() > maxBytes {
		return nil, errors.New("file exceeds maximum size")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("file exceeds maximum size")
	}
	return data, nil
}

func dialStandaloneConn(ctx context.Context, ep Endpoint, appName string, dialTimeout time.Duration) (*pgx.Conn, error) {
	tlsCfg, fallbackCfg, err := buildTLSConfigs(ep.Host, ep.TLSMode, ep.CARef)
	if err != nil {
		return nil, err
	}
	connCfg, err := makeConnConfig(ep.Host, ep.Port, ep.Database, ep.Username, ep.Password, tlsCfg, fallbackCfg, dialTimeout)
	if err != nil {
		return nil, err
	}
	if appName != "" {
		connCfg.RuntimeParams["application_name"] = appName
	}
	return pgx.ConnectConfig(ctx, connCfg)
}

func acquireConn(
	ctx context.Context,
	pm *PoolManager,
	ep Endpoint,
	appName string,
	dialTimeout time.Duration,
) (*PooledConn, error) {
	if pm != nil {
		return pm.Acquire(ctx, ep, appName, dialTimeout)
	}
	conn, err := dialStandaloneConn(ctx, ep, appName, dialTimeout)
	if err != nil {
		return nil, err
	}
	return &PooledConn{rawConn: conn}, nil
}

func makePoolKey(ep Endpoint, appName string) poolKey {
	pwDigest := sha256.Sum256([]byte(ep.Password))
	return poolKey{
		serverID:       strings.TrimSpace(ep.ServerID),
		purpose:        strings.TrimSpace(ep.Purpose),
		targetRevision: ep.TargetRevision,
		connRevision:   ep.ConnRevision,
		host:           strings.Trim(strings.TrimSpace(ep.Host), "[]"),
		port:           ep.Port,
		database:       ep.Database,
		tlsMode:        ep.TLSMode,
		caRef:          strings.TrimSpace(ep.CARef),
		username:       ep.Username,
		passwordHash:   hex.EncodeToString(pwDigest[:16]),
		appName:        appName,
	}
}
