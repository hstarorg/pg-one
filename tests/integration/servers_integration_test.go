package integration_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/data/postgres"
	"github.com/hstarorg/pg-one/internal/infra/secretbox"
	"github.com/jackc/pgx/v5"
)

type pgTestTarget struct {
	Host          string
	Port          int
	Database      string
	AdminUser     string
	AdminPassword string
	QueryUser     string
	QueryPassword string
}

// acquirePostgresTarget connects to PGONE_TEST_PG_* when provided (e.g. GitHub Actions service container),
// or launches an ephemeral local Docker postgres container using any cached postgres:* image.
func acquirePostgresTarget(t *testing.T) pgTestTarget {
	t.Helper()

	if envHost := strings.TrimSpace(os.Getenv("PGONE_TEST_PG_HOST")); envHost != "" {
		port, err := strconv.Atoi(envOrDefault("PGONE_TEST_PG_PORT", "5432"))
		if err != nil {
			t.Fatalf("invalid PGONE_TEST_PG_PORT: %v", err)
		}
		target := pgTestTarget{
			Host:          envHost,
			Port:          port,
			Database:      envOrDefault("PGONE_TEST_PG_DATABASE", "postgres"),
			AdminUser:     envOrDefault("PGONE_TEST_PG_ADMIN_USER", "pgone_admin"),
			AdminPassword: envOrDefault("PGONE_TEST_PG_ADMIN_PASSWORD", "admin-secret-123"),
			QueryUser:     envOrDefault("PGONE_TEST_PG_QUERY_USER", "pgone_reader"),
			QueryPassword: envOrDefault("PGONE_TEST_PG_QUERY_PASSWORD", "reader-secret-123"),
		}
		ensureQueryRole(t, target)
		return target
	}

	dockerBin, err := exec.LookPath("docker")
	if err != nil {
		// Check macOS Docker Desktop user path fallback
		if home, hErr := os.UserHomeDir(); hErr == nil {
			candidate := filepath.Join(home, ".docker", "bin", "docker")
			if _, sErr := os.Stat(candidate); sErr == nil {
				dockerBin = candidate
			}
		}
	}
	if dockerBin == "" {
		t.Skip("skipping live PostgreSQL integration test: neither PGONE_TEST_PG_HOST nor docker is available")
	}

	image := envOrDefault("PGONE_TEST_PG_IMAGE", "")
	if image == "" {
		out, err := exec.CommandContext(t.Context(), dockerBin, "images", "postgres", "--format", "{{.Repository}}:{{.Tag}}").Output()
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

	runOut, err := exec.CommandContext(
		t.Context(),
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
		t.Skipf("skipping live PostgreSQL test (docker run %s failed: %v: %s)", image, err, strings.TrimSpace(string(runOut)))
	}
	containerID := strings.TrimSpace(string(runOut))
	t.Cleanup(func() {
		_ = exec.Command(dockerBin, "rm", "-f", containerID).Run()
	})

	portOut, err := exec.CommandContext(t.Context(), dockerBin, "port", containerID, "5432/tcp").CombinedOutput()
	if err != nil {
		t.Fatalf("docker port %s: %v (%s)", containerID, err, string(portOut))
	}
	_, portStr, err := net.SplitHostPort(strings.TrimSpace(strings.Split(string(portOut), "\n")[0]))
	if err != nil {
		t.Fatalf("parse mapped port %q: %v", string(portOut), err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("atoi port %q: %v", portStr, err)
	}

	target := pgTestTarget{
		Host:          "127.0.0.1",
		Port:          port,
		Database:      dbName,
		AdminUser:     adminUser,
		AdminPassword: adminPass,
		QueryUser:     queryUser,
		QueryPassword: queryPass,
	}

	// Wait for PostgreSQL to accept connections
	deadline := time.Now().Add(20 * time.Second)
	connStr := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", adminUser, adminPass, target.Host, target.Port, dbName)
	for {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		conn, connErr := pgx.Connect(ctx, connStr)
		cancel()
		if connErr == nil {
			_ = conn.Close(t.Context())
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for ephemeral PostgreSQL container %s: %v", containerID, connErr)
		}
		time.Sleep(150 * time.Millisecond)
	}

	ensureQueryRole(t, target)
	return target
}

func ensureQueryRole(t *testing.T, target pgTestTarget) {
	t.Helper()
	connStr := fmt.Sprintf(
		"postgres://%s:%s@%s:%d/%s?sslmode=disable",
		target.AdminUser, target.AdminPassword, target.Host, target.Port, target.Database,
	)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, connStr)
	if err != nil {
		t.Fatalf("connect admin to bootstrap query role: %v", err)
	}
	defer conn.Close(ctx)

	sql := fmt.Sprintf(`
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
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatalf("ensure query role %s: %v", target.QueryUser, err)
	}
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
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
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "pgone_session" {
			cookie = c
			break
		}
	}
	if cookie == nil {
		t.Fatal("expected pgone_session cookie")
	}
	return cookie
}

func TestSecretboxKeyParsingAndSealOpenIntegration(t *testing.T) {
	dir := t.TempDir()

	// 1. Auto-generated key file persistence and reload
	k1, err := secretbox.ParseOrLoadKey("", dir)
	if err != nil {
		t.Fatalf("auto-generate key: %v", err)
	}
	k2, err := secretbox.ParseOrLoadKey("", dir)
	if err != nil {
		t.Fatalf("reload key: %v", err)
	}
	if hex.EncodeToString(k1) != hex.EncodeToString(k2) {
		t.Fatal("reloaded master.key did not match original key")
	}

	// 2. Hex, base64, and passphrase formats + short passphrase rejection
	if _, err := secretbox.ParseOrLoadKey(hex.EncodeToString(k1), dir); err != nil {
		t.Fatalf("parse hex key: %v", err)
	}
	if _, err := secretbox.ParseOrLoadKey(base64.StdEncoding.EncodeToString(k1), dir); err != nil {
		t.Fatalf("parse base64 key: %v", err)
	}
	if _, err := secretbox.ParseOrLoadKey("long-deployment-passphrase-2026", dir); err != nil {
		t.Fatalf("parse passphrase key: %v", err)
	}
	if _, err := secretbox.ParseOrLoadKey("too-short", dir); err == nil {
		t.Fatal("expected short PGONE_SECRET_KEY to be rejected")
	}

	// 3. Seal / Open & AAD tamper resistance
	box, err := secretbox.New(k1)
	if err != nil {
		t.Fatalf("new box: %v", err)
	}
	cipher, err := box.Seal("super-secret-pg-pass", "srv_1:admin")
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if strings.Contains(cipher, "super-secret-pg-pass") {
		t.Fatal("ciphertext leaked plaintext")
	}
	opened, err := box.Open(cipher, "srv_1:admin")
	if err != nil || opened != "super-secret-pg-pass" {
		t.Fatalf("open = %q, err = %v", opened, err)
	}
	if _, err := box.Open(cipher, "srv_2:admin"); err == nil {
		t.Fatal("expected mismatched AAD to fail decryption")
	}
	if _, err := box.Open("invalid-prefix$abc", "srv_1:admin"); err == nil {
		t.Fatal("expected unsupported ciphertext prefix to fail")
	}
}

func TestServersValidationAndProbeFailuresIntegration(t *testing.T) {
	ts := NewTestServer(t, "", nil)

	// Unauthenticated requests are rejected with 401
	resp, _ := ts.RequestJSON(http.MethodGet, "/api/v1/servers", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /servers = %d, want 401", resp.StatusCode)
	}

	cookie := bootstrapSignedInAdmin(t, ts)

	// Initial list is empty
	resp, body := ts.RequestJSON(http.MethodGet, "/api/v1/servers", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /servers = %d: %s", resp.StatusCode, string(body))
	}

	// Input validation boundaries
	for _, tc := range []struct {
		name      string
		payload   map[string]any
		wantField string
	}{
		{
			name:      "empty name",
			payload:   map[string]any{"name": "  ", "host": "127.0.0.1", "port": 5432, "maintenanceDatabase": "postgres", "tlsMode": "prefer", "adminUsername": "pg", "adminPassword": "pw"},
			wantField: "name",
		},
		{
			name:      "invalid host",
			payload:   map[string]any{"name": "Prod", "host": "bad host/path", "port": 5432, "maintenanceDatabase": "postgres", "tlsMode": "prefer", "adminUsername": "pg", "adminPassword": "pw"},
			wantField: "host",
		},
		{
			name:      "invalid port",
			payload:   map[string]any{"name": "Prod", "host": "127.0.0.1", "port": 70000, "maintenanceDatabase": "postgres", "tlsMode": "prefer", "adminUsername": "pg", "adminPassword": "pw"},
			wantField: "port",
		},
		{
			name:      "invalid tlsMode",
			payload:   map[string]any{"name": "Prod", "host": "127.0.0.1", "port": 5432, "maintenanceDatabase": "postgres", "tlsMode": "bogus", "adminUsername": "pg", "adminPassword": "pw"},
			wantField: "tlsMode",
		},
		{
			name:      "query role same as admin role",
			payload:   map[string]any{"name": "Prod", "host": "127.0.0.1", "port": 5432, "maintenanceDatabase": "postgres", "tlsMode": "prefer", "adminUsername": "pg_admin", "adminPassword": "pw", "queryConnectionEnabled": true, "queryUsername": "pg_admin", "queryPassword": "pw"},
			wantField: "queryUsername",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, raw := ts.RequestJSON(http.MethodPost, "/api/v1/servers", tc.payload, cookie)
			if res.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", res.StatusCode, string(raw))
			}
			errBody := decodeAPIError(t, raw)
			if errBody.FieldErrors[tc.wantField] == "" {
				t.Fatalf("expected fieldErrors[%q], got %+v", tc.wantField, errBody)
			}
		})
	}

	// Closed local TCP port -> Stage 1 network error on connection test, and 422 connection_failed on register
	closedListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := closedListener.Addr().(*net.TCPAddr).Port
	_ = closedListener.Close()

	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/server-connection-tests", map[string]any{
		"host":                   "127.0.0.1",
		"port":                   closedPort,
		"maintenanceDatabase":    "postgres",
		"tlsMode":                "prefer",
		"adminUsername":          "pgone_admin",
		"adminPassword":          "secret",
		"queryConnectionEnabled": false,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /server-connection-tests = %d: %s", resp.StatusCode, string(body))
	}
	var diag postgres.ProbeDiagnostic
	if err := json.Unmarshal(body, &diag); err != nil {
		t.Fatalf("unmarshal diagnostic: %v", err)
	}
	if diag.Overall != "error" || diag.ErrorStage != "network" || diag.Stages.Network.Status != "error" {
		t.Fatalf("expected network stage error, got %+v", diag)
	}

	// Registering an unreachable server returns 422 with embedded probe details and does NOT persist
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers", map[string]any{
		"name":                   "Unreachable PG",
		"host":                   "127.0.0.1",
		"port":                   closedPort,
		"maintenanceDatabase":    "postgres",
		"tlsMode":                "prefer",
		"adminUsername":          "pgone_admin",
		"adminPassword":          "secret",
		"queryConnectionEnabled": false,
	}, cookie)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("POST /servers unreachable = %d, want 422: %s", resp.StatusCode, string(body))
	}

	// Open TCP listener that fails CA certificate loading in verify-ca mode
	dummyListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer dummyListener.Close()
	go func() {
		for {
			conn, acceptErr := dummyListener.Accept()
			if acceptErr != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	dummyPort := dummyListener.Addr().(*net.TCPAddr).Port

	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/server-connection-tests", map[string]any{
		"host":                "127.0.0.1",
		"port":                dummyPort,
		"maintenanceDatabase": "postgres",
		"tlsMode":             "verify-ca",
		"caCertRef":           filepath.Join(t.TempDir(), "missing-ca.pem"),
		"adminUsername":       "pgone_admin",
		"adminPassword":       "secret",
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("verify-ca missing file status = %d: %s", resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, &diag); err != nil {
		t.Fatal(err)
	}
	if diag.Overall != "error" || diag.ErrorStage != "tls" {
		t.Fatalf("expected tls stage error for missing CA, got %+v", diag)
	}

	// Valid PEM CA file + mock PostgreSQL SSL handshake listener exercises require, verify-ca, and verify-full
	caFile, invalidPEMFile, serverTLSCert := generateTLSFixture(t)

	// Invalid PEM content -> TLS configuration error
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/server-connection-tests", map[string]any{
		"host":                "127.0.0.1",
		"port":                dummyPort,
		"maintenanceDatabase": "postgres",
		"tlsMode":             "verify-ca",
		"caCertRef":           invalidPEMFile,
		"adminUsername":       "pgone_admin",
		"adminPassword":       "secret",
	}, cookie)
	if err := json.Unmarshal(body, &diag); err != nil || diag.ErrorStage != "tls" {
		t.Fatalf("expected invalid PEM CA error at tls stage, got %+v", diag)
	}

	sslPort := startMockPostgresTLSServer(t, serverTLSCert)
	for _, tc := range []struct {
		name      string
		tlsMode   string
		caCertRef string
		wantStage string
	}{
		{name: "tls require negotiated then PG 28P01 auth rejection", tlsMode: "require", wantStage: "auth"},
		{name: "tls verify-ca with custom CA negotiated then PG 28P01", tlsMode: "verify-ca", caCertRef: caFile, wantStage: "auth"},
		{name: "tls verify-full with custom CA and SAN IP negotiated then PG 28P01", tlsMode: "verify-full", caCertRef: caFile, wantStage: "auth"},
		{name: "tls verify-ca without custom CA fails unknown authority", tlsMode: "verify-ca", wantStage: "tls"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, raw := ts.RequestJSON(http.MethodPost, "/api/v1/server-connection-tests", map[string]any{
				"host":                "127.0.0.1",
				"port":                sslPort,
				"maintenanceDatabase": "postgres",
				"tlsMode":             tc.tlsMode,
				"caCertRef":           tc.caCertRef,
				"adminUsername":       "pgone_admin",
				"adminPassword":       "secret",
			}, cookie)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("status = %d: %s", res.StatusCode, string(raw))
			}
			var d postgres.ProbeDiagnostic
			if err := json.Unmarshal(raw, &d); err != nil {
				t.Fatal(err)
			}
			if d.Overall != "error" || d.ErrorStage != tc.wantStage {
				t.Fatalf("got stage=%q overall=%q, want stage=%q: %+v", d.ErrorStage, d.Overall, tc.wantStage, d)
			}
		})
	}

	// Unknown server ID returns 404 server_not_found
	for _, method := range []string{http.MethodGet, http.MethodPatch, http.MethodDelete} {
		var payload any
		if method == http.MethodPatch {
			payload = map[string]any{"name": "Renamed"}
		}
		res, raw := ts.RequestJSON(method, "/api/v1/servers/srv_nonexistent", payload, cookie)
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("%s /servers/srv_nonexistent = %d, want 404: %s", method, res.StatusCode, string(raw))
		}
	}
}

func TestServersLivePostgresLifecycleIntegration(t *testing.T) {
	pg := acquirePostgresTarget(t)
	ts := NewTestServer(t, "", nil)
	cookie := bootstrapSignedInAdmin(t, ts)

	// 1. Bad admin password returns overall=error, errorStage=auth (SQLSTATE 28P01)
	resp, body := ts.RequestJSON(http.MethodPost, "/api/v1/server-connection-tests", map[string]any{
		"host":                   pg.Host,
		"port":                   pg.Port,
		"maintenanceDatabase":    pg.Database,
		"tlsMode":                "prefer",
		"adminUsername":          pg.AdminUser,
		"adminPassword":          "definitely-wrong-password",
		"queryConnectionEnabled": false,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("probe wrong admin password = %d: %s", resp.StatusCode, string(body))
	}
	var diag postgres.ProbeDiagnostic
	if err := json.Unmarshal(body, &diag); err != nil {
		t.Fatal(err)
	}
	if diag.Overall != "error" || diag.ErrorStage != "auth" || diag.Stages.AdminAuth.Status != "error" {
		t.Fatalf("expected auth error for wrong admin password, got %+v", diag)
	}

	// 2. Non-existent maintenance database returns errorStage=database (SQLSTATE 3D000)
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/server-connection-tests", map[string]any{
		"host":                   pg.Host,
		"port":                   pg.Port,
		"maintenanceDatabase":    "nonexistent_maint_db_xyz",
		"tlsMode":                "disable",
		"adminUsername":          pg.AdminUser,
		"adminPassword":          pg.AdminPassword,
		"queryConnectionEnabled": false,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("probe missing database = %d: %s", resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, &diag); err != nil {
		t.Fatal(err)
	}
	if diag.Overall != "error" || diag.ErrorStage != "database" {
		t.Fatalf("expected database stage error (3D000), got %+v", diag)
	}

	// 3. Valid admin password + bad query password fails at Stage 4 (queryAuth)
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/server-connection-tests", map[string]any{
		"host":                   pg.Host,
		"port":                   pg.Port,
		"maintenanceDatabase":    pg.Database,
		"tlsMode":                "prefer",
		"adminUsername":          pg.AdminUser,
		"adminPassword":          pg.AdminPassword,
		"queryConnectionEnabled": true,
		"queryUsername":          pg.QueryUser,
		"queryPassword":          "wrong-query-password",
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("probe wrong query password = %d: %s", resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, &diag); err != nil {
		t.Fatal(err)
	}
	if diag.Overall != "error" || diag.Stages.AdminAuth.Status != "ok" || diag.Stages.QueryAuth.Status != "error" {
		t.Fatalf("expected admin=ok and query=error, got %+v", diag)
	}

	// 4. Register PostgreSQL server initially WITHOUT query role
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers", map[string]any{
		"name":                   "Primary Analytics PG",
		"host":                   pg.Host,
		"port":                   pg.Port,
		"maintenanceDatabase":    pg.Database,
		"tlsMode":                "prefer",
		"adminUsername":          pg.AdminUser,
		"adminPassword":          pg.AdminPassword,
		"queryConnectionEnabled": false,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /servers = %d: %s", resp.StatusCode, string(body))
	}
	if strings.Contains(string(body), pg.AdminPassword) {
		t.Fatal("POST /servers response leaked adminPassword!")
	}

	var created biz.Server
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || !created.HasAdminPassword || created.QueryConnectionEnabled || created.Probe == nil || !strings.HasPrefix(created.Probe.PGVersion, "PostgreSQL ") {
		t.Fatalf("unexpected created server DTO: %+v", created)
	}

	// Verify SQLite stores encrypted ciphertext (never plaintext password)
	var storedCipher string
	if err := ts.DB.QueryRowContext(t.Context(), `SELECT credential_ciphertext FROM server_connections WHERE server_id = ? AND purpose = 'admin'`, created.ID).Scan(&storedCipher); err != nil {
		t.Fatalf("query stored ciphertext: %v", err)
	}
	if !strings.HasPrefix(storedCipher, "aes256gcm-v1$") || strings.Contains(storedCipher, pg.AdminPassword) {
		t.Fatalf("unexpected stored credential_ciphertext: %q", storedCipher)
	}

	// 5. Re-test connection using serverId WITHOUT resending stored password
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/server-connection-tests", map[string]any{
		"serverId":               created.ID,
		"host":                   created.Host,
		"port":                   created.Port,
		"maintenanceDatabase":    created.MaintenanceDatabase,
		"tlsMode":                created.TLSMode,
		"adminUsername":          created.AdminUsername,
		"queryConnectionEnabled": false,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("re-test stored server = %d: %s", resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, &diag); err != nil {
		t.Fatal(err)
	}
	if diag.Overall != "ok" {
		t.Fatalf("expected stored server re-test ok, got %+v", diag)
	}

	// 6. PATCH server to rename + enable dedicated read-only query role (verifies live query READ ONLY transaction)
	resp, body = ts.RequestJSON(http.MethodPatch, "/api/v1/servers/"+created.ID, map[string]any{
		"name":                   "Primary Orders PG",
		"tlsMode":                "disable",
		"queryConnectionEnabled": true,
		"queryUsername":          pg.QueryUser,
		"queryPassword":          pg.QueryPassword,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /servers/%s = %d: %s", created.ID, resp.StatusCode, string(body))
	}
	if strings.Contains(string(body), pg.QueryPassword) {
		t.Fatal("PATCH /servers response leaked queryPassword!")
	}
	var updated biz.Server
	if err := json.Unmarshal(body, &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Name != "Primary Orders PG" || !updated.QueryConnectionEnabled || updated.QueryUsername != pg.QueryUser || !updated.HasQueryPassword {
		t.Fatalf("unexpected updated server DTO: %+v", updated)
	}

	// 7. GET /servers/:id and GET /servers reflect updated state
	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+created.ID, nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /servers/%s = %d: %s", created.ID, resp.StatusCode, string(body))
	}
	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /servers = %d: %s", resp.StatusCode, string(body))
	}
	var listed struct {
		Servers []biz.Server `json:"servers"`
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Servers) != 1 || listed.Servers[0].Name != "Primary Orders PG" {
		t.Fatalf("expected 1 active server named Primary Orders PG, got %+v", listed.Servers)
	}

	// 8. Register a second server WITH query connection enabled right away, re-test with minimal payload, and test rotation validation
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers", map[string]any{
		"name":                   "With Query Pool",
		"host":                   pg.Host,
		"port":                   pg.Port,
		"maintenanceDatabase":    pg.Database,
		"tlsMode":                "disable",
		"adminUsername":          pg.AdminUser,
		"adminPassword":          pg.AdminPassword,
		"queryConnectionEnabled": true,
		"queryUsername":          pg.QueryUser,
		"queryPassword":          pg.QueryPassword,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register with query pool = %d: %s", resp.StatusCode, string(body))
	}
	var second biz.Server
	if err := json.Unmarshal(body, &second); err != nil {
		t.Fatal(err)
	}

	// Minimal re-test payload (only serverId + queryConnectionEnabled=true) loads stored host/port/db/tls/admin/query secrets
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/server-connection-tests", map[string]any{
		"serverId":               second.ID,
		"queryConnectionEnabled": true,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("minimal re-test = %d: %s", resp.StatusCode, string(body))
	}

	// Changing admin role without providing new password returns 400 invalid_field
	resp, _ = ts.RequestJSON(http.MethodPatch, "/api/v1/servers/"+second.ID, map[string]any{
		"adminUsername": "different_admin",
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when changing adminUsername without password, got %d", resp.StatusCode)
	}

	// Changing query role without providing new password returns 400 invalid_field
	resp, _ = ts.RequestJSON(http.MethodPatch, "/api/v1/servers/"+second.ID, map[string]any{
		"queryConnectionEnabled": true,
		"queryUsername":          "different_reader",
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when changing queryUsername without password, got %d", resp.StatusCode)
	}

	// Testing connection with serverId + changed adminUsername without password returns 400 invalid_field
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/server-connection-tests", map[string]any{
		"serverId":      second.ID,
		"adminUsername": "different_admin",
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when testing changed adminUsername without password, got %d", resp.StatusCode)
	}

	// Testing connection with serverId + changed queryUsername without password returns 400 invalid_field
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/server-connection-tests", map[string]any{
		"serverId":               second.ID,
		"queryConnectionEnabled": true,
		"queryUsername":          "different_reader",
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when testing changed queryUsername without password, got %d", resp.StatusCode)
	}

	// Rotating admin & query passwords in place succeeds; failed rotation attempt records failed audit event & returns 422
	resp, _ = ts.RequestJSON(http.MethodPatch, "/api/v1/servers/"+second.ID, map[string]any{
		"adminPassword": "wrong-rotated-password",
	}, cookie)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on wrong rotated password, got %d", resp.StatusCode)
	}

	resp, body = ts.RequestJSON(http.MethodPatch, "/api/v1/servers/"+second.ID, map[string]any{
		"adminPassword": pg.AdminPassword,
		"queryPassword": pg.QueryPassword,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rotate passwords = %d: %s", resp.StatusCode, string(body))
	}

	// GET /servers/:serverId/audit-events lists persisted redacted audit events
	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+second.ID+"/audit-events?limit=20", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /audit-events = %d: %s", resp.StatusCode, string(body))
	}
	if strings.Contains(string(body), pg.AdminPassword) || strings.Contains(string(body), pg.QueryPassword) || strings.Contains(string(body), "wrong-rotated-password") {
		t.Fatal("audit-events leaked credentials!")
	}
	var auditPayload struct {
		Events []biz.AuditEvent `json:"events"`
	}
	if err := json.Unmarshal(body, &auditPayload); err != nil {
		t.Fatal(err)
	}
	seenActions := make(map[string]bool)
	for _, evt := range auditPayload.Events {
		seenActions[evt.Action] = true
	}
	for _, wantAction := range []string{"server.registered", "server.settings.update_failed", "server.settings.updated"} {
		if !seenActions[wantAction] {
			t.Fatalf("expected audit action %q, saw %+v", wantAction, seenActions)
		}
	}

	// Retire second server
	resp, _ = ts.RequestJSON(http.MethodDelete, "/api/v1/servers/"+second.ID, nil, cookie)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("retire second server = %d", resp.StatusCode)
	}

	// 9. PATCH disabling query pool on first server removes query connection record cleanly
	resp, body = ts.RequestJSON(http.MethodPatch, "/api/v1/servers/"+created.ID, map[string]any{
		"queryConnectionEnabled": false,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH disable query pool = %d: %s", resp.StatusCode, string(body))
	}

	// Enabling query pool again without password returns 400 invalid_field
	resp, _ = ts.RequestJSON(http.MethodPatch, "/api/v1/servers/"+created.ID, map[string]any{
		"queryConnectionEnabled": true,
		"queryUsername":          pg.QueryUser,
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when enabling query pool without password, got %d", resp.StatusCode)
	}

	// 10. DELETE /servers/:id retires first server from active list
	resp, body = ts.RequestJSON(http.MethodDelete, "/api/v1/servers/"+created.ID, nil, cookie)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /servers/%s = %d: %s", created.ID, resp.StatusCode, string(body))
	}

	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers", nil, cookie)
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Servers) != 0 {
		t.Fatalf("expected 0 active servers after retirement, got %+v", listed.Servers)
	}
}

func generateTLSFixture(t *testing.T) (caPath string, invalidPath string, serverCert tls.Certificate) {
	t.Helper()
	caPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "PGOne Test Root CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caPriv.PublicKey, caPriv)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	caPath = filepath.Join(dir, "root-ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	invalidPath = filepath.Join(dir, "invalid.pem")
	if err := os.WriteFile(invalidPath, []byte("not a valid certificate"), 0o600); err != nil {
		t.Fatal(err)
	}

	srvPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvPriv.PublicKey, caPriv)
	if err != nil {
		t.Fatal(err)
	}
	srvKeyBytes, err := x509.MarshalECPrivateKey(srvPriv)
	if err != nil {
		t.Fatal(err)
	}
	srvPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: srvKeyBytes})
	pair, err := tls.X509KeyPair(srvPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return caPath, invalidPath, pair
}

// startMockPostgresTLSServer implements the PostgreSQL wire SSLRequest ('S') upgrade,
// completes TLS 1.3 handshake, reads the StartupMessage, and responds with a PostgreSQL
// ErrorResponse ('E') carrying SQLSTATE 28P01 so TLS verification + auth classification are tested end-to-end.
func startMockPostgresTLSServer(t *testing.T, cert tls.Certificate) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			rawConn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(3 * time.Second))

				// Read 8-byte SSLRequest: int32(8), int32(80877103)
				var hdr [8]byte
				if _, err := io.ReadFull(c, hdr[:]); err != nil {
					return
				}
				if binary.BigEndian.Uint32(hdr[4:8]) != 80877103 {
					return
				}
				// Reply 'S' (SSL supported)
				if _, err := c.Write([]byte{'S'}); err != nil {
					return
				}
				tlsConn := tls.Server(c, &tls.Config{
					Certificates: []tls.Certificate{cert},
					MinVersion:   tls.VersionTLS12,
				})
				if err := tlsConn.Handshake(); err != nil {
					return
				}
				// Read StartupMessage length
				var lenBuf [4]byte
				if _, err := io.ReadFull(tlsConn, lenBuf[:]); err != nil {
					return
				}
				msgLen := int(binary.BigEndian.Uint32(lenBuf[:])) - 4
				if msgLen > 0 && msgLen < 8192 {
					buf := make([]byte, msgLen)
					_, _ = io.ReadFull(tlsConn, buf)
				}
				// Send PostgreSQL ErrorResponse ('E') with SQLSTATE 28P01
				fields := []byte("SFATAL\x00VFATAL\x00C28P01\x00Mpassword authentication failed for user\x00\x00")
				resp := make([]byte, 1+4+len(fields))
				resp[0] = 'E'
				binary.BigEndian.PutUint32(resp[1:5], uint32(4+len(fields)))
				copy(resp[5:], fields)
				_, _ = tlsConn.Write(resp)
			}(rawConn)
		}
	}()

	return ln.Addr().(*net.TCPAddr).Port
}
