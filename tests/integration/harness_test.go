package integration_test

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/data"
	"github.com/hstarorg/pg-one/internal/data/postgres"
	"github.com/hstarorg/pg-one/internal/httpapi"
	"github.com/hstarorg/pg-one/internal/infra/secretbox"
	"github.com/jackc/pgx/v5"
)

// ============================================================================
// Suite-Level Shared PostgreSQL Lifecycle (TestMain)
// ============================================================================

type pgTestTarget struct {
	Host          string
	Port          int
	Database      string
	AdminUser     string
	AdminPassword string
	QueryUser     string
	QueryPassword string
}

var (
	sharedPGOnce      sync.Once
	sharedPGTarget    pgTestTarget
	sharedPGSkipMsg   string
	sharedPGFatalMsg  string
	sharedPGDockerBin string
	sharedPGContainer string
)

func TestMain(m *testing.M) {
	code := m.Run()
	if sharedPGDockerBin != "" && sharedPGContainer != "" {
		_ = exec.Command(sharedPGDockerBin, "rm", "-f", sharedPGContainer).Run()
	}
	os.Exit(code)
}

// acquirePostgresTarget connects to PGONE_TEST_PG_* when provided (e.g. CI service container),
// or boots a single suite-shared ephemeral Docker PostgreSQL container across all integration tests.
func acquirePostgresTarget(t *testing.T) pgTestTarget {
	t.Helper()

	sharedPGOnce.Do(func() {
		if envHost := strings.TrimSpace(os.Getenv("PGONE_TEST_PG_HOST")); envHost != "" {
			port, err := strconv.Atoi(envOrDefault("PGONE_TEST_PG_PORT", "5432"))
			if err != nil {
				sharedPGFatalMsg = fmt.Sprintf("invalid PGONE_TEST_PG_PORT: %v", err)
				return
			}
			sharedPGTarget = pgTestTarget{
				Host:          envHost,
				Port:          port,
				Database:      envOrDefault("PGONE_TEST_PG_DATABASE", "postgres"),
				AdminUser:     envOrDefault("PGONE_TEST_PG_ADMIN_USER", "pgone_admin"),
				AdminPassword: envOrDefault("PGONE_TEST_PG_ADMIN_PASSWORD", "admin-secret-123"),
				QueryUser:     envOrDefault("PGONE_TEST_PG_QUERY_USER", "pgone_reader"),
				QueryPassword: envOrDefault("PGONE_TEST_PG_QUERY_PASSWORD", "reader-secret-123"),
			}
			if err := ensureQueryRoleBootstrap(sharedPGTarget); err != nil {
				sharedPGFatalMsg = err.Error()
			}
			return
		}

		dockerBin, err := exec.LookPath("docker")
		if err != nil {
			if home, hErr := os.UserHomeDir(); hErr == nil {
				candidate := filepath.Join(home, ".docker", "bin", "docker")
				if _, sErr := os.Stat(candidate); sErr == nil {
					dockerBin = candidate
				}
			}
		}
		if dockerBin == "" {
			sharedPGSkipMsg = "skipping live PostgreSQL integration test: neither PGONE_TEST_PG_HOST nor docker is available"
			return
		}

		image := envOrDefault("PGONE_TEST_PG_IMAGE", "")
		if image == "" {
			out, err := exec.Command(dockerBin, "images", "postgres", "--format", "{{.Repository}}:{{.Tag}}").Output()
			if err == nil {
				for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
					line = strings.TrimSpace(line)
					if line != "" && !strings.Contains(line, "<none>") {
						image = line
						break
					}
				}
			}
		}
		if image == "" {
			image = "postgres:17-alpine"
		}

		adminUser := "pgone_admin"
		adminPass := "admin-secret-123"
		queryUser := "pgone_reader"
		queryPass := "reader-secret-123"
		dbName := "postgres"

		runOut, err := exec.Command(
			dockerBin, "run", "-d", "--rm",
			"-e", "POSTGRES_USER="+adminUser,
			"-e", "POSTGRES_PASSWORD="+adminPass,
			"-e", "POSTGRES_DB="+dbName,
			"-p", "127.0.0.1::5432",
			image,
			"-c", "fsync=off",
			"-c", "full_page_writes=off",
		).CombinedOutput()
		if err != nil {
			sharedPGSkipMsg = fmt.Sprintf("skipping live PostgreSQL test (docker run %s failed: %v: %s)", image, err, strings.TrimSpace(string(runOut)))
			return
		}

		sharedPGDockerBin = dockerBin
		sharedPGContainer = strings.TrimSpace(string(runOut))

		portOut, err := exec.Command(dockerBin, "port", sharedPGContainer, "5432/tcp").CombinedOutput()
		if err != nil {
			sharedPGFatalMsg = fmt.Sprintf("docker port %s: %v (%s)", sharedPGContainer, err, string(portOut))
			return
		}
		_, portStr, err := net.SplitHostPort(strings.TrimSpace(strings.Split(string(portOut), "\n")[0]))
		if err != nil {
			sharedPGFatalMsg = fmt.Sprintf("parse mapped port %q: %v", string(portOut), err)
			return
		}
		port, err := strconv.Atoi(portStr)
		if err != nil {
			sharedPGFatalMsg = fmt.Sprintf("atoi port %q: %v", portStr, err)
			return
		}

		sharedPGTarget = pgTestTarget{
			Host:          "127.0.0.1",
			Port:          port,
			Database:      dbName,
			AdminUser:     adminUser,
			AdminPassword: adminPass,
			QueryUser:     queryUser,
			QueryPassword: queryPass,
		}

		deadline := time.Now().Add(20 * time.Second)
		connStr := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", adminUser, adminPass, sharedPGTarget.Host, sharedPGTarget.Port, dbName)
		for {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			conn, connErr := pgx.Connect(ctx, connStr)
			cancel()
			if connErr == nil {
				_ = conn.Close(context.Background())
				break
			}
			if time.Now().After(deadline) {
				sharedPGFatalMsg = fmt.Sprintf("timed out waiting for PostgreSQL container %s: %v", sharedPGContainer, connErr)
				return
			}
			time.Sleep(120 * time.Millisecond)
		}

		if err := ensureQueryRoleBootstrap(sharedPGTarget); err != nil {
			sharedPGFatalMsg = err.Error()
		}
	})

	if sharedPGSkipMsg != "" {
		t.Skip(sharedPGSkipMsg)
	}
	if sharedPGFatalMsg != "" {
		t.Fatal(sharedPGFatalMsg)
	}
	// Re-ensure query role credentials before each test in case a previous test rotated pgone_reader's password.
	if err := ensureQueryRoleBootstrap(sharedPGTarget); err != nil {
		t.Fatal(err)
	}
	return sharedPGTarget
}

func ensureQueryRoleBootstrap(target pgTestTarget) error {
	connStr := fmt.Sprintf(
		"postgres://%s:%s@%s:%d/%s?sslmode=disable",
		target.AdminUser, target.AdminPassword, target.Host, target.Port, target.Database,
	)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, connStr)
	if err != nil {
		return fmt.Errorf("connect admin to bootstrap query role: %w", err)
	}
	defer conn.Close(ctx)

	sqlText := fmt.Sprintf(`
		DO $$
		BEGIN
			IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = '%s') THEN
				CREATE ROLE %s LOGIN PASSWORD '%s';
			ELSE
				ALTER ROLE %s WITH LOGIN PASSWORD '%s';
			END IF;
		END
		$$;
	`, target.QueryUser, target.QueryUser, target.QueryPassword, target.QueryUser, target.QueryPassword)
	if _, err := conn.Exec(ctx, sqlText); err != nil {
		return fmt.Errorf("ensure query role %s: %w", target.QueryUser, err)
	}
	return nil
}

// ============================================================================
// In-Process PGOne Control Plane Test Harness
// ============================================================================

type TestServer struct {
	T        *testing.T
	DBPath   string
	DB       *sql.DB
	Origin   string
	Server   *httptest.Server
	Client   *http.Client
	Executor    *postgres.TicketExecutor
	Pools       *postgres.PoolManager
	Backups     *biz.Backups
	Maintenance *biz.Maintenance
}

func NewTestServer(t *testing.T, publicOrigin string, assets fs.FS) *TestServer {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "pg-one-integration.sqlite")
	return NewTestServerWithDBPath(t, dbPath, publicOrigin, assets, false)
}

func NewTestServerWithDBPath(t *testing.T, dbPath, publicOrigin string, assets fs.FS, useTLS bool) *TestServer {
	t.Helper()
	db, err := data.OpenSQLite(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	key, err := secretbox.ParseOrLoadKey("", filepath.Dir(dbPath))
	if err != nil {
		t.Fatalf("load secret key: %v", err)
	}
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatalf("new secretbox: %v", err)
	}

	pgPools := postgres.NewPoolManager()

	authStore := data.NewAuthStore(db)
	auditStore := data.NewAuditStore(db)
	auth := biz.NewAuth(authStore, auditStore)
	serverStore := data.NewServerStore(db)
	dbRefStore := data.NewDatabaseRefStore(db)
	historyStore := data.NewQueryHistoryStore(db)
	maintenance := biz.NewMaintenance(authStore, historyStore, biz.DefaultQueryHistoryRetentionDays)
	ticketStore := data.NewTicketStore(db)
	pgCatalog := postgres.NewCatalog(pgPools)
	servers := biz.NewServers(serverStore, auditStore, ticketStore, pgPools, postgres.NewProber(), box)
	ticketExecutor := postgres.NewTicketExecutor()
	tickets := biz.NewTickets(serverStore, dbRefStore, ticketStore, auditStore, pgCatalog, ticketExecutor, box)
	catalog := biz.NewCatalog(serverStore, dbRefStore, historyStore, tickets, pgCatalog, box)
	queries := biz.NewQueries(serverStore, dbRefStore, historyStore, data.NewSavedQueryStore(db), postgres.NewQueryRunner(pgPools), box)
	roles := biz.NewRoles(serverStore, tickets, pgCatalog, postgres.NewRolesManager(pgPools), box)

	workerCtx, cancelWorker := context.WithCancel(context.Background())
	maintenance.Start(workerCtx)
	tickets.StartWorker(workerCtx)

	backupStore := data.NewBackupStore(db)
	ts := httptest.NewUnstartedServer(nil)
	start := ts.Start
	if useTLS {
		start = ts.StartTLS
	}

	var backups *biz.Backups
	origin := publicOrigin
	if origin == "" {
		start()
		origin = ts.URL
		backups = biz.NewBackups(backupStore, serverStore, origin)
		if err := backups.StartScheduler(workerCtx); err != nil {
			t.Fatalf("start backup scheduler: %v", err)
		}
		ts.Config.Handler = httpapi.New(auth, servers, catalog, queries, roles, tickets, backups, db.PingContext, assets, origin)
	} else {
		backups = biz.NewBackups(backupStore, serverStore, origin)
		if err := backups.StartScheduler(workerCtx); err != nil {
			t.Fatalf("start backup scheduler: %v", err)
		}
		ts.Config.Handler = httpapi.New(auth, servers, catalog, queries, roles, tickets, backups, db.PingContext, assets, "")
		start()
	}
	t.Cleanup(func() {
		backups.Shutdown()
		ts.Close()
		cancelWorker()
		tickets.Wait()
		backups.Wait()
		maintenance.Wait()
		pgPools.Close()
	})

	return &TestServer{
		T:           t,
		DBPath:      dbPath,
		DB:          db,
		Origin:      origin,
		Server:      ts,
		Client:      ts.Client(),
		Executor:    ticketExecutor,
		Pools:       pgPools,
		Backups:     backups,
		Maintenance: maintenance,
	}
}

func (s *TestServer) RequestJSON(method, path string, payload any, cookie *http.Cookie) (*http.Response, []byte) {
	s.T.Helper()
	return requestJSONWithHeaders(s.T, s, method, path, payload, cookie, nil)
}

func (s *TestServer) MustJSON(method, path string, payload any, cookie *http.Cookie, wantStatus int, out any) {
	s.T.Helper()
	resp, body := s.RequestJSON(method, path, payload, cookie)
	if resp.StatusCode != wantStatus {
		s.T.Fatalf("%s %s: got %d, want %d: %s", method, path, resp.StatusCode, wantStatus, body)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			s.T.Fatalf("decode %s %s: %v (%s)", method, path, err, body)
		}
	}
}

func registerTestServer(t *testing.T, ts *TestServer, pg pgTestTarget, cookie *http.Cookie, name string, withQueryPool bool) biz.Server {
	t.Helper()
	req := biz.CreateServerRequest{
		Name:                   name,
		Host:                   pg.Host,
		Port:                   pg.Port,
		MaintenanceDatabase:    pg.Database,
		TLSMode:                "disable",
		AdminUsername:          pg.AdminUser,
		AdminPassword:          pg.AdminPassword,
		QueryConnectionEnabled: withQueryPool,
	}
	if withQueryPool {
		req.QueryUsername = pg.QueryUser
		req.QueryPassword = pg.QueryPassword
	}
	var srv biz.Server
	ts.MustJSON(http.MethodPost, "/api/v1/servers", req, cookie, http.StatusCreated, &srv)
	return srv
}

func lookupDatabaseID(t *testing.T, ts *TestServer, cookie *http.Cookie, serverID, dbName string) string {
	t.Helper()
	var dbList biz.DatabaseListResult
	ts.MustJSON(http.MethodGet, "/api/v1/servers/"+serverID+"/databases", nil, cookie, http.StatusOK, &dbList)
	for _, d := range dbList.Databases {
		if d.Name == dbName {
			return d.ID
		}
	}
	if len(dbList.Databases) > 0 && dbName == "" {
		return dbList.Databases[0].ID
	}
	t.Fatalf("database %q not found in %+v", dbName, dbList.Databases)
	return ""
}

// ============================================================================
// Shared HTTP, Auth & Direct PostgreSQL Teardown Helpers
// ============================================================================

type apiErrorPayload struct {
	Code        string            `json:"code"`
	Message     string            `json:"message"`
	FieldErrors map[string]string `json:"fieldErrors"`
}

func decodeAPIError(t *testing.T, body []byte) apiErrorPayload {
	t.Helper()
	var payload apiErrorPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode error JSON %q: %v", string(body), err)
	}
	return payload
}

func requestJSONWithHeaders(
	t *testing.T,
	ts *TestServer,
	method, path string,
	payload any,
	cookie *http.Cookie,
	headers map[string]string,
) (*http.Response, []byte) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		body = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(t.Context(), method, ts.Server.URL+path, body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Origin", ts.Origin)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}

	resp, err := ts.Client.Do(req)
	if err != nil {
		t.Fatalf("%s %s failed: %v", method, path, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp, respBody
}

func bootstrapSignedInAdmin(t *testing.T, ts *TestServer) *http.Cookie {
	t.Helper()
	resp, body := ts.RequestJSON(http.MethodPost, "/api/v1/setup", map[string]string{
		"username": "admin",
		"password": "admin-password-123",
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup admin: %d %s", resp.StatusCode, string(body))
	}
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/session", map[string]string{
		"username": "admin",
		"password": "admin-password-123",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login admin: %d %s", resp.StatusCode, string(body))
	}
	for _, c := range resp.Cookies() {
		if c.Name == "pgone_session" {
			return c
		}
	}
	t.Fatal("expected pgone_session cookie")
	return nil
}

func dropDatabaseDirect(t *testing.T, pg pgTestTarget, dbName string) {
	t.Helper()
	connStr := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", pg.AdminUser, pg.AdminPassword, pg.Host, pg.Port, pg.Database)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, err := pgx.Connect(ctx, connStr)
	if err != nil {
		t.Fatalf("connect maint db: %v", err)
	}
	defer conn.Close(ctx)

	_, err = conn.Exec(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", postgres.QuoteIdentifier(dbName)))
	if err != nil {
		t.Fatalf("drop database %s: %v", dbName, err)
	}
}

func dropRoleDirect(t *testing.T, pg pgTestTarget, roleName string) {
	t.Helper()
	connStr := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", pg.AdminUser, pg.AdminPassword, pg.Host, pg.Port, pg.Database)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := pgx.Connect(ctx, connStr)
	if err != nil {
		return
	}
	defer conn.Close(ctx)

	_, _ = conn.Exec(ctx, fmt.Sprintf("DROP OWNED BY %s CASCADE", postgres.QuoteIdentifier(roleName)))
	_, _ = conn.Exec(ctx, fmt.Sprintf("DROP ROLE IF EXISTS %s", postgres.QuoteIdentifier(roleName)))
}

func envOrDefault(key, fallback string) string {
	return cmp.Or(strings.TrimSpace(os.Getenv(key)), fallback)
}
