package postgres

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type ProbeInput struct {
	Host                   string
	Port                   int
	MaintenanceDatabase    string
	TLSMode                string
	CARef                  string
	AdminUsername          string
	AdminPassword          string
	QueryConnectionEnabled bool
	QueryUsername          string
	QueryPassword          string
}

type StageStatus struct {
	Status string `json:"status"` // "ok" | "warning" | "error" | "skipped"
	Detail string `json:"detail"`
}

type ProbeStages struct {
	Network   StageStatus `json:"network"`
	TLS       StageStatus `json:"tls"`
	AdminAuth StageStatus `json:"adminAuth"`
	QueryAuth StageStatus `json:"queryAuth"`
}

type Capability struct {
	Enabled bool   `json:"enabled"`
	Detail  string `json:"detail"`
}

type ProbeCapabilities struct {
	Admin  Capability `json:"admin"`
	Query  Capability `json:"query"`
	Backup Capability `json:"backup"`
}

type ProbeDiagnostic struct {
	Overall          string            `json:"overall"` // "ok" | "error"
	CheckedAt        string            `json:"checkedAt"`
	LatencyMs        int64             `json:"latencyMs"`
	PGVersion        string            `json:"pgVersion,omitempty"`
	SystemIdentifier string            `json:"systemIdentifier,omitempty"`
	ErrorStage       string            `json:"errorStage,omitempty"` // "network" | "tls" | "auth" | "database"
	ErrorMessage     string            `json:"errorMessage,omitempty"`
	Stages           ProbeStages       `json:"stages"`
	Capabilities     ProbeCapabilities `json:"capabilities"`
}

type Prober struct {
	DialTimeout  time.Duration
	ProbeTimeout time.Duration
}

func NewProber() *Prober {
	return &Prober{
		DialTimeout:  3 * time.Second,
		ProbeTimeout: 5 * time.Second,
	}
}

func (p *Prober) Probe(ctx context.Context, input ProbeInput) ProbeDiagnostic {
	now := time.Now().UTC()
	checkedAt := now.Format(time.RFC3339)
	address := net.JoinHostPort(strings.Trim(input.Host, "[]"), strconv.Itoa(input.Port))

	defaultBackupCap := Capability{
		Enabled: false,
		Detail:  "Pending pgBackRest repository configuration",
	}

	// Stage 1: TCP network reachability (rejecting link-local / multicast / unspecified targets)
	tcpStart := time.Now()
	tcpConn, err := safeDialTCP(ctx, address, p.DialTimeout)
	latencyMs := max(1, time.Since(tcpStart).Milliseconds())
	if err != nil {
		return ProbeDiagnostic{
			Overall:      "error",
			CheckedAt:    checkedAt,
			LatencyMs:    latencyMs,
			ErrorStage:   "network",
			ErrorMessage: fmt.Sprintf("Dial TCP %s: %v", address, sanitizeError(err)),
			Stages: ProbeStages{
				Network:   StageStatus{Status: "error", Detail: fmt.Sprintf("Could not connect to %s (%v)", address, sanitizeError(err))},
				TLS:       StageStatus{Status: "skipped", Detail: "Not reached"},
				AdminAuth: StageStatus{Status: "skipped", Detail: "Not reached"},
				QueryAuth: StageStatus{Status: "skipped", Detail: "Not reached"},
			},
			Capabilities: ProbeCapabilities{
				Admin:  Capability{Enabled: false, Detail: "Unavailable until connection succeeds"},
				Query:  Capability{Enabled: false, Detail: "Unavailable until connection succeeds"},
				Backup: defaultBackupCap,
			},
		}
	}
	_ = tcpConn.Close()
	networkStage := StageStatus{
		Status: "ok",
		Detail: fmt.Sprintf("TCP connected to %s (%d ms)", address, latencyMs),
	}

	// Build TLS configuration
	tlsCfg, fallbackCfg, tlsBuildErr := buildTLSConfigs(input.Host, input.TLSMode, input.CARef)
	if tlsBuildErr != nil {
		return ProbeDiagnostic{
			Overall:      "error",
			CheckedAt:    checkedAt,
			LatencyMs:    latencyMs,
			ErrorStage:   "tls",
			ErrorMessage: tlsBuildErr.Error(),
			Stages: ProbeStages{
				Network:   networkStage,
				TLS:       StageStatus{Status: "error", Detail: tlsBuildErr.Error()},
				AdminAuth: StageStatus{Status: "skipped", Detail: "Aborted before authentication"},
				QueryAuth: StageStatus{Status: "skipped", Detail: "Aborted before authentication"},
			},
			Capabilities: ProbeCapabilities{
				Admin:  Capability{Enabled: false, Detail: "Blocked by TLS configuration failure"},
				Query:  Capability{Enabled: false, Detail: "Blocked by TLS configuration failure"},
				Backup: defaultBackupCap,
			},
		}
	}

	// Stage 2 & 3: TLS negotiation + Admin Role connection
	probeCtx, cancel := context.WithTimeout(ctx, p.ProbeTimeout)
	defer cancel()

	adminCfg, err := makeConnConfig(input.Host, input.Port, input.MaintenanceDatabase, input.AdminUsername, input.AdminPassword, tlsCfg, fallbackCfg, p.DialTimeout)
	if err != nil {
		return ProbeDiagnostic{
			Overall:      "error",
			CheckedAt:    checkedAt,
			LatencyMs:    latencyMs,
			ErrorStage:   "database",
			ErrorMessage: sanitizeError(err),
			Stages: ProbeStages{
				Network:   networkStage,
				TLS:       StageStatus{Status: "skipped", Detail: "Invalid connection configuration"},
				AdminAuth: StageStatus{Status: "error", Detail: sanitizeError(err)},
				QueryAuth: StageStatus{Status: "skipped", Detail: "Not reached"},
			},
			Capabilities: ProbeCapabilities{
				Admin:  Capability{Enabled: false, Detail: "Invalid connection settings"},
				Query:  Capability{Enabled: false, Detail: "Invalid connection settings"},
				Backup: defaultBackupCap,
			},
		}
	}

	var negotiatedTLSVersion uint16
	var negotiatedTLS bool
	if adminCfg.TLSConfig != nil {
		origVerify := adminCfg.TLSConfig.VerifyConnection
		adminCfg.TLSConfig.VerifyConnection = func(cs tls.ConnectionState) error {
			negotiatedTLS = true
			negotiatedTLSVersion = cs.Version
			if origVerify != nil {
				return origVerify(cs)
			}
			return nil
		}
	}

	connStart := time.Now()
	adminConn, err := pgx.ConnectConfig(probeCtx, adminCfg)
	if err != nil {
		stage, tlsStage, adminStage, errMsg := classifyConnectError(err, input.TLSMode, input.CARef, input.AdminUsername, input.MaintenanceDatabase, negotiatedTLS, negotiatedTLSVersion)
		return ProbeDiagnostic{
			Overall:      "error",
			CheckedAt:    checkedAt,
			LatencyMs:    latencyMs,
			ErrorStage:   stage,
			ErrorMessage: errMsg,
			Stages: ProbeStages{
				Network:   networkStage,
				TLS:       tlsStage,
				AdminAuth: adminStage,
				QueryAuth: StageStatus{Status: "skipped", Detail: "Skipped after admin connection failed"},
			},
			Capabilities: ProbeCapabilities{
				Admin:  Capability{Enabled: false, Detail: "Admin connection failed"},
				Query:  Capability{Enabled: false, Detail: "Admin connection failed"},
				Backup: defaultBackupCap,
			},
		}
	}
	defer adminConn.Close(context.Background())

	roundTripMs := max(1, time.Since(connStart).Milliseconds())
	tlsStage := describeTLSStage(input.TLSMode, input.CARef, negotiatedTLS, negotiatedTLSVersion)

	var serverVersion string
	var canCreateRole, canCreateDB, isSuper bool
	err = adminConn.QueryRow(probeCtx, `
		SELECT
			current_setting('server_version'),
			r.rolsuper,
			r.rolcreaterole,
			r.rolcreatedb
		FROM pg_catalog.pg_roles r
		WHERE r.rolname = current_user
	`).Scan(&serverVersion, &isSuper, &canCreateRole, &canCreateDB)
	if err != nil {
		return ProbeDiagnostic{
			Overall:      "error",
			CheckedAt:    checkedAt,
			LatencyMs:    roundTripMs,
			ErrorStage:   "database",
			ErrorMessage: fmt.Sprintf("Failed to inspect PostgreSQL catalog: %s", sanitizeError(err)),
			Stages: ProbeStages{
				Network:   networkStage,
				TLS:       tlsStage,
				AdminAuth: StageStatus{Status: "error", Detail: sanitizeError(err)},
				QueryAuth: StageStatus{Status: "skipped", Detail: "Skipped after catalog check failed"},
			},
			Capabilities: ProbeCapabilities{
				Admin:  Capability{Enabled: false, Detail: "Catalog metadata query failed"},
				Query:  Capability{Enabled: false, Detail: "Catalog metadata query failed"},
				Backup: defaultBackupCap,
			},
		}
	}

	pgVersion := "PostgreSQL " + strings.Fields(serverVersion)[0]

	var systemIdentifier string
	_ = adminConn.QueryRow(probeCtx, `SELECT system_identifier::text FROM pg_catalog.pg_control_system()`).Scan(&systemIdentifier)

	privTraits := make([]string, 0, 3)
	if isSuper {
		privTraits = append(privTraits, "SUPERUSER")
	} else {
		if canCreateRole {
			privTraits = append(privTraits, "CREATEROLE")
		}
		if canCreateDB {
			privTraits = append(privTraits, "CREATEDB")
		}
	}
	privSuffix := ""
	if len(privTraits) > 0 {
		privSuffix = fmt.Sprintf(" (%s)", strings.Join(privTraits, ", "))
	}

	adminAuthStage := StageStatus{
		Status: "ok",
		Detail: fmt.Sprintf(`Authenticated as "%s" on database "%s"%s`, input.AdminUsername, input.MaintenanceDatabase, privSuffix),
	}

	// Stage 4: Optional Read-Only Query Role verification
	queryConfigured := input.QueryConnectionEnabled && strings.TrimSpace(input.QueryUsername) != ""
	if !queryConfigured {
		return ProbeDiagnostic{
			Overall:          "ok",
			CheckedAt:        checkedAt,
			LatencyMs:        roundTripMs,
			PGVersion:        pgVersion,
			SystemIdentifier: systemIdentifier,
			Stages: ProbeStages{
				Network:   networkStage,
				TLS:       tlsStage,
				AdminAuth: adminAuthStage,
				QueryAuth: StageStatus{
					Status: "warning",
					Detail: "Not configured yet — catalog loads via admin role; configure a read-only role before opening SQL workbench",
				},
			},
			Capabilities: ProbeCapabilities{
				Admin: Capability{
					Enabled: true,
					Detail:  fmt.Sprintf(`Databases, schemas, roles & DDL/DML tickets via "%s"`, input.AdminUsername),
				},
				Query: Capability{
					Enabled: false,
					Detail:  "Configure a dedicated low-privilege query role in Server Settings to enable SQL workbench",
				},
				Backup: Capability{
					Enabled: false,
					Detail:  "Not configured — set up pgBackRest stanza and repository after registering",
				},
			},
		}
	}

	qryTLS, qryFallback, _ := buildTLSConfigs(input.Host, input.TLSMode, input.CARef)
	queryCfg, err := makeConnConfig(input.Host, input.Port, input.MaintenanceDatabase, input.QueryUsername, input.QueryPassword, qryTLS, qryFallback, p.DialTimeout)
	if err != nil {
		return queryFailureResult(checkedAt, roundTripMs, pgVersion, systemIdentifier, input.AdminUsername, input.QueryUsername, networkStage, tlsStage, adminAuthStage, "database", sanitizeError(err))
	}

	queryConn, err := pgx.ConnectConfig(probeCtx, queryCfg)
	if err != nil {
		stage, _, _, errMsg := classifyConnectError(err, input.TLSMode, input.CARef, input.QueryUsername, input.MaintenanceDatabase, negotiatedTLS, negotiatedTLSVersion)
		return queryFailureResult(checkedAt, roundTripMs, pgVersion, systemIdentifier, input.AdminUsername, input.QueryUsername, networkStage, tlsStage, adminAuthStage, stage, fmt.Sprintf("Query connection failed: %s", errMsg))
	}
	defer queryConn.Close(context.Background())

	var one int
	tx, txErr := queryConn.BeginTx(probeCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if txErr == nil {
		txErr = tx.QueryRow(probeCtx, "SELECT 1").Scan(&one)
		_ = tx.Rollback(probeCtx)
	}
	if txErr != nil {
		return queryFailureResult(checkedAt, roundTripMs, pgVersion, systemIdentifier, input.AdminUsername, input.QueryUsername, networkStage, tlsStage, adminAuthStage, "database", fmt.Sprintf("Query READ ONLY session check failed: %s", sanitizeError(txErr)))
	}

	return ProbeDiagnostic{
		Overall:          "ok",
		CheckedAt:        checkedAt,
		LatencyMs:        roundTripMs,
		PGVersion:        pgVersion,
		SystemIdentifier: systemIdentifier,
		Stages: ProbeStages{
			Network:   networkStage,
			TLS:       tlsStage,
			AdminAuth: adminAuthStage,
			QueryAuth: StageStatus{
				Status: "ok",
				Detail: fmt.Sprintf(`Authenticated as "%s" (READ ONLY session verified)`, input.QueryUsername),
			},
		},
		Capabilities: ProbeCapabilities{
			Admin: Capability{
				Enabled: true,
				Detail:  fmt.Sprintf(`Databases, schemas, roles & DDL/DML tickets via "%s"`, input.AdminUsername),
			},
			Query: Capability{
				Enabled: true,
				Detail:  fmt.Sprintf(`SQL workbench & table data preview isolated under "%s"`, input.QueryUsername),
			},
			Backup: Capability{
				Enabled: false,
				Detail:  "Not configured — set up pgBackRest stanza and repository after registering",
			},
		},
	}
}

func queryFailureResult(
	checkedAt string,
	latencyMs int64,
	pgVersion, sysIdent, adminUser, queryUser string,
	networkStage, tlsStage, adminStage StageStatus,
	errorStage, errorMessage string,
) ProbeDiagnostic {
	return ProbeDiagnostic{
		Overall:          "error",
		CheckedAt:        checkedAt,
		LatencyMs:        latencyMs,
		PGVersion:        pgVersion,
		SystemIdentifier: sysIdent,
		ErrorStage:       errorStage,
		ErrorMessage:     errorMessage,
		Stages: ProbeStages{
			Network:   networkStage,
			TLS:       tlsStage,
			AdminAuth: adminStage,
			QueryAuth: StageStatus{
				Status: "error",
				Detail: fmt.Sprintf(`Failed for query role "%s": %s`, queryUser, errorMessage),
			},
		},
		Capabilities: ProbeCapabilities{
			Admin: Capability{
				Enabled: true,
				Detail:  fmt.Sprintf(`Admin role "%s" verified`, adminUser),
			},
			Query: Capability{
				Enabled: false,
				Detail:  "Fix query role credentials or permissions before registering",
			},
			Backup: Capability{
				Enabled: false,
				Detail:  "Pending pgBackRest repository configuration",
			},
		},
	}
}

func makeConnConfig(
	host string,
	port int,
	database, user, password string,
	tlsCfg *tls.Config,
	fallbackTLS *tls.Config,
	dialTimeout time.Duration,
) (*pgx.ConnConfig, error) {
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return nil, err
	}
	cfg.Host = strings.Trim(host, "[]")
	cfg.Port = uint16(port)
	cfg.Database = database
	cfg.User = user
	cfg.Password = password
	cfg.ConnectTimeout = dialTimeout
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.HasPrefix(network, "tcp") {
			return safeDialTCP(ctx, addr, dialTimeout)
		}
		d := &net.Dialer{Timeout: dialTimeout}
		return d.DialContext(ctx, network, addr)
	}
	cfg.TLSConfig = tlsCfg
	cfg.Fallbacks = nil
	if fallbackTLS != nil {
		// In "prefer" mode, fallbackTLS is plain TCP (nil TLSConfig) referencing the same Host & Port
		cfg.Fallbacks = []*pgconn.FallbackConfig{{
			Host:      cfg.Host,
			Port:      cfg.Port,
			TLSConfig: nil,
		}}
	}
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["application_name"] = "pg-one-probe"
	return cfg, nil
}

// buildTLSConfigs builds the primary *tls.Config and an optional marker *tls.Config
// indicating a plain-TCP fallback is allowed ("prefer" mode).
func buildTLSConfigs(host, tlsMode, caRef string) (*tls.Config, *tls.Config, error) {
	cleanHost := strings.Trim(host, "[]")
	switch tlsMode {
	case "disable":
		return nil, nil, nil
	case "prefer":
		// Primary tries TLS without strict verification; fallback marker non-nil means allow plain TCP fallback
		return &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}, &tls.Config{}, nil
	case "require":
		return &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}, nil, nil
	case "verify-ca", "verify-full":
		var roots *x509.CertPool
		if strings.TrimSpace(caRef) != "" {
			pemBytes, err := readBoundedRegularFile(strings.TrimSpace(caRef), maxCACertFileBytes)
			if err != nil {
				return nil, nil, fmt.Errorf("read CA certificate %q: %v", caRef, sanitizeError(err))
			}
			roots = x509.NewCertPool()
			if !roots.AppendCertsFromPEM(pemBytes) {
				return nil, nil, fmt.Errorf("CA file %q does not contain valid PEM certificates", caRef)
			}
		} else {
			sysPool, err := x509.SystemCertPool()
			if err != nil {
				roots = x509.NewCertPool()
			} else {
				roots = sysPool
			}
		}
		return buildTLSConfigsWithRoots(cleanHost, tlsMode, roots)
	default:
		return nil, nil, fmt.Errorf("unsupported TLS mode %q", tlsMode)
	}
}

func buildTLSConfigsWithRoots(host, tlsMode string, roots *x509.CertPool) (*tls.Config, *tls.Config, error) {
	cleanHost := strings.Trim(host, "[]")
	if tlsMode == "verify-full" {
		return &tls.Config{
			RootCAs:    roots,
			ServerName: cleanHost,
			MinVersion: tls.VersionTLS12,
		}, nil, nil
	}

	// verify-ca: verify chain against RootCAs without hostname matching
	return &tls.Config{
		InsecureSkipVerify: true,
		RootCAs:            roots,
		MinVersion:         tls.VersionTLS12,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("x509: server presented no TLS certificates")
			}
			certs := make([]*x509.Certificate, len(rawCerts))
			for i, asn1Data := range rawCerts {
				cert, err := x509.ParseCertificate(asn1Data)
				if err != nil {
					return fmt.Errorf("x509: failed to parse server certificate: %w", err)
				}
				certs[i] = cert
			}
			intermediates := x509.NewCertPool()
			for _, cert := range certs[1:] {
				intermediates.AddCert(cert)
			}
			_, err := certs[0].Verify(x509.VerifyOptions{
				Roots:         roots,
				Intermediates: intermediates,
			})
			return err
		},
	}, nil, nil
}

func describeTLSStage(tlsMode, caRef string, negotiated bool, version uint16) StageStatus {
	if tlsMode == "disable" {
		return StageStatus{
			Status: "warning",
			Detail: "Unencrypted TCP session (tls_mode=disable)",
		}
	}
	if !negotiated {
		return StageStatus{
			Status: "warning",
			Detail: fmt.Sprintf("Server does not use SSL; fell back to unencrypted TCP (%s)", tlsMode),
		}
	}
	verName := tlsVersionLabel(version)
	if strings.TrimSpace(caRef) != "" {
		return StageStatus{
			Status: "ok",
			Detail: fmt.Sprintf("%s negotiated (%s, custom CA)", verName, tlsMode),
		}
	}
	return StageStatus{
		Status: "ok",
		Detail: fmt.Sprintf("%s negotiated (%s)", verName, tlsMode),
	}
}

func classifyConnectError(
	err error,
	tlsMode, caRef, username, database string,
	negotiatedTLS bool,
	tlsVersion uint16,
) (errorStage string, tlsStage StageStatus, authStage StageStatus, errMsg string) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		tlsStage = describeTLSStage(tlsMode, caRef, negotiatedTLS, tlsVersion)
		code := pgErr.Code
		switch {
		case strings.HasPrefix(code, "28"): // 28000, 28P01 invalid authorization / password
			msg := fmt.Sprintf(`FATAL: %s (SQLSTATE %s)`, pgErr.Message, code)
			return "auth", tlsStage, StageStatus{
				Status: "error",
				Detail: fmt.Sprintf(`Role "%s" rejected (%s, SQLSTATE %s)`, username, pgErr.Message, code),
			}, msg
		case code == "3D000": // invalid_catalog_name
			msg := fmt.Sprintf(`FATAL: database "%s" does not exist (SQLSTATE 3D000)`, database)
			return "database", tlsStage, StageStatus{
				Status: "error",
				Detail: msg,
			}, msg
		default:
			msg := fmt.Sprintf(`FATAL: %s (SQLSTATE %s)`, pgErr.Message, code)
			return "database", tlsStage, StageStatus{
				Status: "error",
				Detail: msg,
			}, msg
		}
	}

	raw := sanitizeError(err)
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "tls") ||
		strings.Contains(lower, "x509") ||
		strings.Contains(lower, "certificate") ||
		strings.Contains(lower, "server refused tls") ||
		strings.Contains(lower, "ssl is not enabled") {
		return "tls",
			StageStatus{Status: "error", Detail: raw},
			StageStatus{Status: "skipped", Detail: "Aborted before authentication"},
			raw
	}

	if strings.Contains(lower, "password") || strings.Contains(lower, "authentication") || strings.Contains(lower, "sasl") || strings.Contains(lower, "scram") {
		tlsStage = describeTLSStage(tlsMode, caRef, negotiatedTLS, tlsVersion)
		return "auth",
			tlsStage,
			StageStatus{Status: "error", Detail: raw},
			raw
	}

	return "network",
		StageStatus{Status: "skipped", Detail: "Connection interrupted"},
		StageStatus{Status: "skipped", Detail: "Not reached"},
		raw
}

func tlsVersionLabel(v uint16) string {
	switch v {
	case tls.VersionTLS13:
		return "TLS 1.3"
	case tls.VersionTLS12:
		return "TLS 1.2"
	default:
		return "TLS"
	}
}

func sanitizeError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	// Strip any accidental URI password info if present
	if idx := strings.Index(msg, "password="); idx >= 0 {
		return msg[:idx] + "password=[REDACTED]"
	}
	return msg
}

// IsBlockedTargetIP rejects link-local (e.g. 169.254.0.0/16 cloud metadata, fe80::/10),
// multicast, and unspecified (0.0.0.0, ::) addresses while permitting loopback, RFC1918 LAN,
// and public PostgreSQL hosts for self-hosted deployments.
func IsBlockedTargetIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	return ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast()
}

func safeDialTCP(ctx context.Context, addr string, timeout time.Duration) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	cleanHost := strings.Trim(host, "[]")
	dialer := &net.Dialer{Timeout: timeout}

	if ip := net.ParseIP(cleanHost); ip != nil {
		if IsBlockedTargetIP(ip) {
			return nil, fmt.Errorf("target IP %s is not permitted (link-local, multicast, or unspecified)", ip.String())
		}
		return dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
	}

	resolveCtx, cancel := context.WithTimeout(ctx, timeout)
	ips, err := net.DefaultResolver.LookupIPAddr(resolveCtx, cleanHost)
	cancel()
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no IP addresses resolved for %s", cleanHost)
	}
	var allowed []net.IP
	for _, item := range ips {
		if IsBlockedTargetIP(item.IP) {
			return nil, fmt.Errorf("host %s resolved to blocked address %s", cleanHost, item.IP.String())
		}
		allowed = append(allowed, item.IP)
	}

	var lastErr error
	for _, ip := range allowed {
		conn, dErr := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if dErr == nil {
			return conn, nil
		}
		lastErr = dErr
	}
	return nil, lastErr
}
