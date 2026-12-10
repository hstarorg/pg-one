package sqlguard_test

import (
	"testing"

	"github.com/hstarorg/pg-one/internal/infra/sqlguard"
)

func TestValidateReadOnlySelect(t *testing.T) {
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
		{name: "WITH followed by INSERT", sql: "WITH s AS (SELECT 1) INSERT INTO public.orders VALUES (1)", wantCode: "read_only_violation"},
		{name: "SELECT INTO new table", sql: "SELECT id, email INTO public.backup_customers FROM public.customers", wantCode: "select_into_blocked"},
		{name: "FOR UPDATE row lock", sql: "SELECT * FROM public.customers WHERE id = 1 FOR UPDATE", wantCode: "locking_clause_blocked"},
		{name: "FOR SHARE row lock", sql: "SELECT * FROM public.customers FOR SHARE", wantCode: "locking_clause_blocked"},
		{name: "FOR NO KEY UPDATE row lock", sql: "SELECT * FROM public.customers FOR NO KEY UPDATE", wantCode: "locking_clause_blocked"},
		{name: "FOR KEY SHARE row lock", sql: "SELECT * FROM public.customers FOR KEY SHARE", wantCode: "locking_clause_blocked"},
		{name: "volatile nextval sequence mutation", sql: "SELECT nextval('orders_id_seq')", wantCode: "volatile_function_blocked"},
		{name: "pg_terminate_backend admin function", sql: "SELECT pg_terminate_backend(1234)", wantCode: "volatile_function_blocked"},
		{name: "unterminated string literal", sql: "SELECT 'broken", wantCode: "syntax_error"},
		{name: "unterminated block comment", sql: "SELECT /* broken", wantCode: "syntax_error"},
		{name: "unterminated dollar string", sql: "SELECT $body$broken", wantCode: "syntax_error"},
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

func TestContainsSensitiveCredential(t *testing.T) {
	if !sqlguard.ContainsSensitiveCredential("ALTER ROLE app_user WITH PASSWORD 'topsecret';") {
		t.Fatal("expected ALTER ROLE ... PASSWORD '...' to be flagged")
	}
	if sqlguard.ContainsSensitiveCredential("SELECT username FROM users WHERE password_hash IS NOT NULL;") {
		t.Fatal("expected normal SELECT referencing password_hash column NOT to be flagged")
	}
}
