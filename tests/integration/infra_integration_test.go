package integration_test

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hstarorg/pg-one/internal/data/postgres"
	"github.com/hstarorg/pg-one/internal/infra/pgbackrest"
	"github.com/hstarorg/pg-one/internal/infra/secretbox"
	"github.com/hstarorg/pg-one/internal/infra/sqlguard"
	"github.com/jackc/pgx/v5/pgconn"
)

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

func TestSQLGuardValidateReadOnlySelectIntegration(t *testing.T) {
	allowedCases := []struct {
		name string
		sql  string
	}{
		{
			name: "basic select with trailing semicolon and comments",
			sql:  "-- leading comment\nSELECT id, email FROM public.customers /* nested /* block */ comment */ WHERE plan = 'pro';",
		},
		{
			name: "select with write keywords inside string and dollar-quoted literals",
			sql:  `SELECT 'UPDATE orders SET x = 1; DROP TABLE users;' AS msg, $tag$DELETE FROM foo; COMMIT;$tag$ AS body, "FOR UPDATE" AS col FROM (VALUES (1, 'a')) AS t("FOR UPDATE", b);`,
		},
		{
			name: "read-only WITH recursive CTE",
			sql:  `WITH RECURSIVE nums(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM nums WHERE n < 5) SELECT * FROM nums;`,
		},
		{
			name: "multiple read-only CTEs with MATERIALIZED",
			sql:  `WITH a AS MATERIALIZED (SELECT 1 AS id), b AS NOT MATERIALIZED (SELECT id FROM a) SELECT * FROM b;`,
		},
		{
			name: "substring with FROM ... FOR expression is not confused with FOR UPDATE",
			sql:  `SELECT SUBSTRING('postgresql' FROM 1 FOR 4);`,
		},
		{
			name: "standalone VALUES",
			sql:  `VALUES (1, 'alpha'), (2, 'beta');`,
		},
		{
			name: "parenthesized UNION query",
			sql:  `(SELECT 1 AS n) UNION ALL (SELECT 2 AS n);`,
		},
		{
			name: "business columns and table aliases named release, commit, action, copy, begin, notify, execute",
			sql:  `SELECT d.id, d.release, d.commit, d.action, d.copy, d.begin, d.notify, d.execute, now() AT TIME ZONE 'UTC' AS ts FROM public.deployments d WHERE (d.release = 'v1.2.0') ORDER BY d.commit DESC;`,
		},
	}

	for _, tc := range allowedCases {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			res := sqlguard.ValidateReadOnlySelect(tc.sql)
			if !res.Allowed {
				t.Fatalf("expected allowed, got rejected (%s): %s", res.RejectCode, res.RejectMessage)
			}
			if res.CleanedSQL == "" {
				t.Fatal("expected non-empty CleanedSQL")
			}
		})
	}

	rejectedCases := []struct {
		name     string
		sql      string
		wantCode string
	}{
		{name: "empty whitespace and comments", sql: "  -- only a comment\n /* empty */ ", wantCode: "empty_query"},
		{name: "multi-statement batch", sql: "SELECT 1; SELECT 2;", wantCode: "multiple_statements"},
		{name: "select followed by update", sql: "SELECT 1; UPDATE customers SET plan = 'free';", wantCode: "multiple_statements"},
		{name: "direct UPDATE", sql: "UPDATE public.orders SET status = 'paid' WHERE id = 1;", wantCode: "read_only_violation"},
		{name: "direct DELETE", sql: "DELETE FROM public.orders WHERE id = 1", wantCode: "read_only_violation"},
		{name: "direct CREATE TABLE", sql: "CREATE TABLE public.t (id int)", wantCode: "read_only_violation"},
		{name: "SET session variable", sql: "SET statement_timeout = 0", wantCode: "read_only_violation"},
		{name: "BEGIN transaction", sql: "BEGIN", wantCode: "read_only_violation"},
		{name: "writable CTE deleting rows", sql: "WITH deleted AS (DELETE FROM public.orders RETURNING *) SELECT * FROM deleted", wantCode: "writable_cte_blocked"},
		{name: "writable CTE updating in second CTE", sql: "WITH s AS (SELECT 1), u AS (UPDATE public.orders SET status = 'x' RETURNING *) SELECT * FROM u", wantCode: "writable_cte_blocked"},
		{name: "parenthesized writable UPDATE CTE", sql: "WITH t AS ((UPDATE public.users SET admin = true RETURNING *)) SELECT * FROM t", wantCode: "writable_cte_blocked"},
		{name: "nested writable CTE inside CTE", sql: "WITH a AS (WITH b AS (UPDATE public.users SET admin = true RETURNING *) SELECT * FROM b) SELECT * FROM a", wantCode: "writable_cte_blocked"},
		{name: "writable CTE inside FROM subquery", sql: "SELECT * FROM (WITH rogue AS (DELETE FROM public.orders RETURNING *) SELECT * FROM rogue) sub", wantCode: "writable_cte_blocked"},
		{name: "WITH followed by INSERT", sql: "WITH s AS (SELECT 1) INSERT INTO public.orders VALUES (1)", wantCode: "read_only_violation"},
		{name: "SELECT INTO new table", sql: "SELECT id, email INTO public.backup_customers FROM public.customers", wantCode: "select_into_blocked"},
		{name: "FOR UPDATE row lock", sql: "SELECT * FROM public.customers WHERE id = 1 FOR UPDATE", wantCode: "locking_clause_blocked"},
		{name: "FOR SHARE row lock", sql: "SELECT * FROM public.customers FOR SHARE", wantCode: "locking_clause_blocked"},
		{name: "FOR NO KEY UPDATE row lock", sql: "SELECT * FROM public.customers FOR NO KEY UPDATE", wantCode: "locking_clause_blocked"},
		{name: "FOR KEY SHARE row lock", sql: "SELECT * FROM public.customers FOR KEY SHARE", wantCode: "locking_clause_blocked"},
		{name: "volatile nextval sequence mutation", sql: "SELECT nextval('orders_id_seq')", wantCode: "volatile_function_blocked"},
		{name: "pg_terminate_backend admin function", sql: "SELECT pg_terminate_backend(1234)", wantCode: "volatile_function_blocked"},
		{name: "quoted pg_terminate_backend bypass attempt", sql: `SELECT pg_catalog."pg_terminate_backend"(1234)`, wantCode: "volatile_function_blocked"},
		{name: "quoted pg_reload_conf bypass attempt", sql: `SELECT "pg_reload_conf"()`, wantCode: "volatile_function_blocked"},
		{name: "pg_advisory_lock in read-only workbench", sql: `SELECT pg_advisory_lock(42)`, wantCode: "volatile_function_blocked"},
		{name: "set_config in read-only workbench", sql: `SELECT set_config('work_mem', '64MB', true)`, wantCode: "volatile_function_blocked"},
		{name: "unterminated string literal", sql: "SELECT 'broken", wantCode: "syntax_error"},
		{name: "unterminated block comment", sql: "SELECT /* broken", wantCode: "syntax_error"},
		{name: "unterminated dollar string", sql: "SELECT $body$broken", wantCode: "syntax_error"},
		{name: "parenthesized INSERT subquery", sql: "SELECT * FROM (INSERT INTO public.orders VALUES (1) RETURNING *) t", wantCode: "read_only_violation"},
		{name: "parenthesized MERGE subquery", sql: "SELECT * FROM (MERGE INTO public.orders USING src ON true WHEN MATCHED THEN DELETE) t", wantCode: "read_only_violation"},
		{name: "parenthesized DELETE subquery", sql: "SELECT * FROM (DELETE FROM public.orders RETURNING *) t", wantCode: "read_only_violation"},
		{name: "parenthesized DELETE ONLY subquery", sql: "SELECT * FROM (DELETE ONLY public.orders RETURNING *) t", wantCode: "read_only_violation"},
		{name: "parenthesized UPDATE subquery", sql: "SELECT * FROM (UPDATE public.orders SET status = 'x' RETURNING *) t", wantCode: "read_only_violation"},
		{name: "nested parenthesized UPDATE subquery", sql: "SELECT * FROM ((UPDATE public.orders SET status = 'x' RETURNING *)) t", wantCode: "read_only_violation"},
	}

	for _, tc := range rejectedCases {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			res := sqlguard.ValidateReadOnlySelect(tc.sql)
			if res.Allowed {
				t.Fatalf("expected rejected (%s), but query was allowed: %s", tc.wantCode, tc.sql)
			}
			if res.RejectCode != tc.wantCode {
				t.Fatalf("RejectCode = %q, want %q (msg: %s)", res.RejectCode, tc.wantCode, res.RejectMessage)
			}
		})
	}
}

func TestSQLGuardCredentialsAndBatchReviewIntegration(t *testing.T) {
	if !sqlguard.ContainsSensitiveCredential("ALTER ROLE app_user WITH PASSWORD 'topsecret';") {
		t.Fatal("expected ALTER ROLE ... PASSWORD '...' to be flagged")
	}
	if !sqlguard.ContainsSensitiveCredential(`CREATE USER MAPPING FOR app SERVER remote OPTIONS ("password" 'topsecret');`) {
		t.Fatal("expected quoted OPTIONS (\"password\" '...') to be flagged")
	}
	if !sqlguard.ContainsSensitiveCredential(`DO $$ BEGIN EXECUTE 'ALTER ROLE app PASSWORD ''topsecret'''; END $$;`) {
		t.Fatal("expected DO block with embedded PASSWORD literal to be flagged")
	}
	if sqlguard.ContainsSensitiveCredential("SELECT username FROM users WHERE password_hash IS NOT NULL;") {
		t.Fatal("expected normal SELECT referencing password_hash column NOT to be flagged")
	}

	t.Run("splits multi-statement batch respecting quotes and dollar-quoted strings", func(t *testing.T) {
		raw := `
			-- update customer
			UPDATE public.customers SET note = 'semi;colon' WHERE id = 1;
			INSERT INTO public.audit_notes (body) VALUES ($tag$line1; line2; COMMIT;$tag$);
		`
		res := sqlguard.SplitAndReviewTicketSQL(raw, "DML", "single_tx")
		if res.HasErrors || res.HasWarnings {
			t.Fatalf("expected clean DML batch, got findings: %+v", res.Findings)
		}
		if len(res.Statements) != 2 {
			t.Fatalf("len(Statements) = %d, want 2: %+v", len(res.Statements), res.Statements)
		}
	})

	t.Run("blocks explicit transaction control, cluster database DDL, and role escapes", func(t *testing.T) {
		resTx := sqlguard.SplitAndReviewTicketSQL("BEGIN; UPDATE public.orders SET status = 'paid' WHERE id = 1; COMMIT;", "DML", "single_tx")
		if !resTx.HasErrors {
			t.Fatalf("expected explicit BEGIN/COMMIT to produce blocking error")
		}
		for _, txSQL := range []string{
			"START TRANSACTION;",
			"SET TRANSACTION ISOLATION LEVEL SERIALIZABLE;",
			"SAVEPOINT sp1;",
			"RELEASE SAVEPOINT sp1;",
			"ROLLBACK;",
			"ABORT;",
		} {
			if r := sqlguard.SplitAndReviewTicketSQL(txSQL, "DML", "single_tx"); !r.HasErrors {
				t.Fatalf("expected tx control %q to produce error", txSQL)
			}
		}
		if r := sqlguard.SplitAndReviewTicketSQL("VACUUM public.orders;", "DDL", "autocommit"); !r.HasErrors {
			t.Fatalf("expected VACUUM to produce error")
		}
		resDb := sqlguard.SplitAndReviewTicketSQL("CREATE DATABASE rogue_db;", "DDL", "single_tx")
		if !resDb.HasErrors {
			t.Fatalf("expected CREATE DATABASE to produce blocking error")
		}
		for _, escapeSQL := range []string{
			"SET ROLE postgres; DROP TABLE public.orders;",
			"SET LOCAL ROLE pgone_admin;",
			`SET "role" TO NONE;`,
			`RESET "role";`,
			"RESET ROLE;",
			"SET SESSION AUTHORIZATION postgres;",
			`SET "session_authorization" TO DEFAULT;`,
			`RESET SESSION AUTHORIZATION;`,
			`SELECT set_config('role', 'none', false);`,
			`SELECT set_config(E'role', 'none', false);`,
			`SELECT set_config($$role$$, 'none', false);`,
			`SELECT set_config('ro' || 'le', 'none', false);`,
			`DO $$ BEGIN RESET ROLE; DELETE FROM public.orders WHERE id = 1; END $$;`,
			`DO $$ BEGIN PERFORM set_config('role', 'none', false); END $$;`,
			"DISCARD ALL;",
		} {
			resEsc := sqlguard.SplitAndReviewTicketSQL(escapeSQL, "DDL", "single_tx")
			if !resEsc.HasErrors {
				t.Fatalf("expected role escape %q to produce blocking error", escapeSQL)
			}
		}
		// Benign DO block without role escape remains allowed
		resBenignDO := sqlguard.SplitAndReviewTicketSQL(`DO $$ BEGIN PERFORM pg_sleep(0.01); END $$;`, "DML", "single_tx")
		if resBenignDO.HasErrors {
			t.Fatalf("expected benign DO block to be allowed, got: %+v", resBenignDO.Findings)
		}
	})

	t.Run("blocks CONCURRENTLY in single_tx but allows in autocommit", func(t *testing.T) {
		sql := "CREATE INDEX CONCURRENTLY idx_orders_cust ON public.orders (customer_id);"
		resSingle := sqlguard.SplitAndReviewTicketSQL(sql, "DDL", "single_tx")
		if !resSingle.HasErrors {
			t.Fatalf("expected CONCURRENTLY in single_tx to fail")
		}
		resAuto := sqlguard.SplitAndReviewTicketSQL(sql, "DDL", "autocommit")
		if resAuto.HasErrors {
			t.Fatalf("expected CONCURRENTLY in autocommit to pass, got: %+v", resAuto.Findings)
		}
	})

	t.Run("flags unscoped UPDATE/DELETE, DROP/TRUNCATE, ADD COLUMN NOT NULL, kind mismatch, and standard CREATE INDEX", func(t *testing.T) {
		resUnscoped := sqlguard.SplitAndReviewTicketSQL("DELETE FROM public.temp_logs;", "DML", "single_tx")
		if resUnscoped.HasErrors || !resUnscoped.RequiresConfirm {
			t.Fatalf("expected unscoped DELETE to require confirmation, got: %+v", resUnscoped)
		}
		resDrop := sqlguard.SplitAndReviewTicketSQL("DROP TABLE IF EXISTS public.legacy_items;", "DDL", "single_tx")
		if resDrop.HasErrors || !resDrop.RequiresConfirm {
			t.Fatalf("expected DROP TABLE to require confirmation, got: %+v", resDrop)
		}
		resNotNull := sqlguard.SplitAndReviewTicketSQL("ALTER TABLE public.orders ADD COLUMN sku text NOT NULL;", "DDL", "single_tx")
		if resNotNull.HasErrors || !resNotNull.RequiresConfirm {
			t.Fatalf("expected ADD COLUMN NOT NULL without DEFAULT to warn, got: %+v", resNotNull)
		}
		resWithDefault := sqlguard.SplitAndReviewTicketSQL("ALTER TABLE public.orders ADD COLUMN sku text NOT NULL DEFAULT 'none';", "DDL", "single_tx")
		if resWithDefault.HasErrors || resWithDefault.HasWarnings {
			t.Fatalf("expected ADD COLUMN NOT NULL WITH DEFAULT to pass cleanly, got: %+v", resWithDefault)
		}
		resStdIdx := sqlguard.SplitAndReviewTicketSQL("CREATE UNIQUE INDEX idx_orders_sku ON public.orders (sku);", "DDL", "single_tx")
		if resStdIdx.HasErrors || len(resStdIdx.Findings) == 0 || resStdIdx.Findings[0].RuleID != "pg.ddl.prefer-index-concurrently" {
			t.Fatalf("expected standard CREATE UNIQUE INDEX info finding, got: %+v", resStdIdx)
		}
		resMismatch1 := sqlguard.SplitAndReviewTicketSQL("CREATE TABLE public.tmp_x (id int);", "DML", "single_tx")
		if !resMismatch1.HasWarnings {
			t.Fatalf("expected DDL inside DML warning, got: %+v", resMismatch1)
		}
		resMismatch2 := sqlguard.SplitAndReviewTicketSQL("INSERT INTO public.orders (id) VALUES (1);", "DDL", "single_tx")
		if !resMismatch2.HasWarnings {
			t.Fatalf("expected DML inside DDL warning, got: %+v", resMismatch2)
		}
	})

	t.Run("maps PostgreSQL SQLSTATE errors via DescribePgError", func(t *testing.T) {
		for _, tc := range []struct {
			sqlState string
			wantCode string
			wantHTTP int
		}{
			{"42P04", "duplicate_database", 409},
			{"42P06", "duplicate_schema", 409},
			{"42710", "duplicate_role", 409},
			{"42501", "insufficient_privilege", 403},
			{"42704", "undefined_object", 400},
			{"3D000", "database_not_found", 404},
			{"42P01", "relation_not_found", 404},
			{"57014", "query_timeout", 504},
			{"22P02", "postgres_error", 422},
		} {
			code, status, msg := postgres.DescribePgError(&pgconn.PgError{Code: tc.sqlState, Message: "detail"})
			if code != tc.wantCode || status != tc.wantHTTP || msg == "" {
				t.Fatalf("DescribePgError(%s) = (%q, %d, %q), want (%q, %d)", tc.sqlState, code, status, msg, tc.wantCode, tc.wantHTTP)
			}
		}
		if code, status, _ := postgres.DescribePgError(context.Canceled); code != "" || status != 0 {
			t.Fatalf("expected non-PgError to return empty, got (%q, %d)", code, status)
		}
	})
}

func TestPGBackRestConfigRedactionInfoAndDSTScheduleIntegration(t *testing.T) {
	diskINI, diskSecrets, err := pgbackrest.RenderConfig(pgbackrest.RenderOptions{
		Repository: pgbackrest.RepositoryConfig{
			Stanza:        "prod-eu-1",
			RepoNumber:    1,
			Kind:          pgbackrest.RepoKindDisk,
			RepoPath:      "/var/lib/pgbackrest/repo1",
			RetentionFull: 3,
		},
		PGDataPath: "/var/lib/postgresql/18/main",
		PGPort:     5432,
		PGUser:     "postgres",
	})
	if err != nil {
		t.Fatalf("RenderConfig disk failed: %v", err)
	}
	if len(diskSecrets) != 0 {
		t.Fatalf("expected 0 secrets for disk repo, got %d", len(diskSecrets))
	}
	for _, want := range []string{
		"repo1-type=posix",
		"repo1-path=/var/lib/pgbackrest/repo1",
		"repo1-retention-full=3",
		"[prod-eu-1]",
		"pg1-path=/var/lib/postgresql/18/main",
		"pg1-port=5432",
	} {
		if !strings.Contains(diskINI, want) {
			t.Fatalf("disk INI missing %q:\n%s", want, diskINI)
		}
	}

	env := map[string]string{
		"PGONE_S3_KEY":    "AKIAIOSFODNN7EXAMPLE",
		"PGONE_S3_SECRET": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
	}
	s3INI, s3Secrets, err := pgbackrest.RenderConfig(pgbackrest.RenderOptions{
		Repository: pgbackrest.RepositoryConfig{
			Stanza:        "prod-s3",
			Kind:          pgbackrest.RepoKindS3,
			RetentionFull: 2,
			S3Bucket:      "pgone-prod-backups",
			S3Region:      "eu-central-1",
			S3Endpoint:    "https://s3.eu-central-1.amazonaws.com/",
			S3PathPrefix:  "clusters/eu-1",
			S3AuthMode:    pgbackrest.S3AuthEnv,
			S3KeyEnv:      "PGONE_S3_KEY",
			S3SecretEnv:   "PGONE_S3_SECRET",
		},
		PGDataPath: "/var/lib/postgresql/data",
		EnvLookup:  func(k string) string { return env[k] },
	})
	if err != nil {
		t.Fatalf("RenderConfig s3 failed: %v", err)
	}
	if len(s3Secrets) != 2 {
		t.Fatalf("expected 2 secrets for s3 env mode, got %d", len(s3Secrets))
	}
	for _, want := range []string{
		"repo1-type=s3",
		"repo1-path=/clusters/eu-1",
		"repo1-s3-bucket=pgone-prod-backups",
		"repo1-s3-endpoint=s3.eu-central-1.amazonaws.com",
		"repo1-s3-uri-style=path",
		"repo1-s3-key-type=shared",
	} {
		if !strings.Contains(s3INI, want) {
			t.Fatalf("s3 INI missing %q:\n%s", want, s3INI)
		}
	}

	if _, _, err := pgbackrest.RenderConfig(pgbackrest.RenderOptions{
		Repository: pgbackrest.RepositoryConfig{
			Stanza:     "prod-s3",
			Kind:       pgbackrest.RepoKindS3,
			S3Bucket:   "pgone-prod-backups",
			S3Region:   "eu-central-1",
			S3AuthMode: pgbackrest.S3AuthEnv,
		},
		PGDataPath: "/var/lib/postgresql/data",
		EnvLookup:  func(string) string { return "" },
	}); err == nil {
		t.Fatalf("expected error when S3 env credentials are absent")
	}

	if _, err := pgbackrest.NormalizeAndValidateRepoConfig(pgbackrest.RepositoryConfig{
		Stanza:   "bad;rm -rf /",
		Kind:     pgbackrest.RepoKindDisk,
		RepoPath: "/var/backups",
	}); err == nil {
		t.Fatalf("expected invalid stanza error")
	}
	if _, err := pgbackrest.NormalizeAndValidateRepoConfig(pgbackrest.RepositoryConfig{
		Stanza:   "valid-stanza",
		Kind:     pgbackrest.RepoKindDisk,
		RepoPath: "relative/path",
	}); err == nil {
		t.Fatalf("expected relative repoPath error")
	}

	raw := `ERROR: [039]: HTTP error repo1-s3-key-secret=superSecretKey123 Bearer pga_liveToken123456789 postgres://admin:dbPass99@127.0.0.1:5432/app CUSTOM_SECRET_XYZ`
	redacted := pgbackrest.RedactOutput(raw, "CUSTOM_SECRET_XYZ")
	for _, forbidden := range []string{"superSecretKey123", "pga_liveToken123456789", "dbPass99", "CUSTOM_SECRET_XYZ"} {
		if strings.Contains(redacted, forbidden) {
			t.Fatalf("redacted output leaked %q: %s", forbidden, redacted)
		}
	}

	sample := `[
	  {
	    "name": "prod-main",
	    "cipher": "none",
	    "status": {"code": 0, "message": "ok"},
	    "db": [{"id": 1, "system-id": 7384910293847561920, "version": 180000}],
	    "archive": [{"id": "18-1", "min": "0000000100000004000000A1", "max": "0000000100000004000000B9"}],
	    "backup": [
	      {
	        "label": "20261207-020004F",
	        "type": "full",
	        "error": false,
	        "timestamp": {"start": 1796608804, "stop": 1796609100},
	        "info": {"size": 4294967296, "repository": {"size": 1288490188, "delta": 1288490188}},
	        "archive": {"start": "0000000100000004000000A1", "stop": "0000000100000004000000A4"}
	      },
	      {
	        "label": "20261208-020004F_20261209-020003D",
	        "type": "diff",
	        "prior": "20261207-020004F",
	        "error": false,
	        "timestamp": {"start": 1796781603, "stop": 1796781690},
	        "info": {"size": 4310000000, "repository": {"size": 1299000000, "delta": 148897792}},
	        "archive": {"start": "0000000100000004000000B8", "stop": "0000000100000004000000B9"}
	      }
	    ]
	  }
	]`
	snap, err := pgbackrest.ParseInfoJSON([]byte(sample), "prod-main")
	if err != nil {
		t.Fatalf("ParseInfoJSON failed: %v", err)
	}
	if snap.StatusCode != 0 || snap.PGSystemID != "7384910293847561920" || snap.PGVersion != 180000 || len(snap.Backups) != 2 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if snap.Backups[1].BackupType != pgbackrest.BackupTypeDiff || snap.Backups[1].ParentLabel != "20261207-020004F" {
		t.Fatalf("unexpected diff backup metadata: %+v", snap.Backups[1])
	}

	tmpPGData := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpPGData, "global"), 0o700); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	binary.LittleEndian.PutUint64(buf[:8], 7384910293847561920)
	if err := os.WriteFile(filepath.Join(tmpPGData, "global", "pg_control"), buf, 0o600); err != nil {
		t.Fatal(err)
	}
	runner := pgbackrest.NewRunner("pgbackrest")
	sysID, err := runner.ReadSystemIdentifier(context.Background(), tmpPGData)
	if err != nil || sysID != "7384910293847561920" {
		t.Fatalf("ReadSystemIdentifier = %q, err = %v", sysID, err)
	}

	nyLoc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation America/New_York: %v", err)
	}

	// 1. US Spring-Forward DST (nonexistent Sunday 2026-03-08 02:30 skipped -> Monday 02:30 EDT)
	beforeSpring := time.Date(2026, time.March, 8, 1, 0, 0, 0, nyLoc).UTC()
	nextSpring, err := pgbackrest.NextRunAt(pgbackrest.ScheduleSpec{
		WeekDays:  []int{0, 1},
		LocalTime: "02:30",
		Timezone:  "America/New_York",
	}, beforeSpring)
	if err != nil {
		t.Fatalf("NextRunAt spring-forward failed: %v", err)
	}
	wantMonday := time.Date(2026, time.March, 9, 2, 30, 0, 0, nyLoc).UTC()
	if !nextSpring.Equal(wantMonday) {
		t.Fatalf("expected spring-forward skip to %s, got %s", wantMonday, nextSpring)
	}

	// 2. US Fall-Back DST (repeated Sunday 2026-11-01 01:30 triggers once at first occurrence, never twice)
	beforeFall := time.Date(2026, time.November, 1, 4, 0, 0, 0, time.UTC)
	firstFall, err := pgbackrest.NextRunAt(pgbackrest.ScheduleSpec{
		WeekDays:  []int{0, 1},
		LocalTime: "01:30",
		Timezone:  "America/New_York",
	}, beforeFall)
	if err != nil {
		t.Fatalf("NextRunAt fall-back (before) failed: %v", err)
	}
	wantFirst := time.Date(2026, time.November, 1, 5, 30, 0, 0, time.UTC)
	if !firstFall.Equal(wantFirst) {
		t.Fatalf("expected first fall-back occurrence %s, got %s", wantFirst, firstFall)
	}
	afterFirst, err := pgbackrest.NextRunAt(pgbackrest.ScheduleSpec{
		WeekDays:  []int{0, 1},
		LocalTime: "01:30",
		Timezone:  "America/New_York",
	}, firstFall)
	if err != nil {
		t.Fatalf("NextRunAt fall-back (after first) failed: %v", err)
	}
	wantNextDay := time.Date(2026, time.November, 2, 1, 30, 0, 0, nyLoc).UTC()
	if !afterFirst.Equal(wantNextDay) {
		t.Fatalf("expected no duplicate run on fall-back day (want %s), got %s", wantNextDay, afterFirst)
	}
}
