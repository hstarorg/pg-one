package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/data/postgres"
	"github.com/jackc/pgx/v5"
)

func TestCatalogDatabasesSchemasRelationsAndPreviewIntegration(t *testing.T) {
	pg := acquirePostgresTarget(t)
	ts := NewTestServer(t, "", nil)
	cookie := bootstrapSignedInAdmin(t, ts)

	// Register live PostgreSQL server with isolated query role
	resp, body := ts.RequestJSON(http.MethodPost, "/api/v1/servers", map[string]any{
		"name":                   "Catalog Test PG",
		"host":                   pg.Host,
		"port":                   pg.Port,
		"maintenanceDatabase":    pg.Database,
		"tlsMode":                "prefer",
		"adminUsername":          pg.AdminUser,
		"adminPassword":          pg.AdminPassword,
		"queryConnectionEnabled": true,
		"queryUsername":          pg.QueryUser,
		"queryPassword":          pg.QueryPassword,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register server = %d: %s", resp.StatusCode, string(body))
	}
	var srv biz.Server
	if err := json.Unmarshal(body, &srv); err != nil {
		t.Fatal(err)
	}

	// 1. Unknown server returns 404 server_not_found
	resp, _ = ts.RequestJSON(http.MethodGet, "/api/v1/servers/srv_missing/databases", nil, cookie)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing server GET /databases = %d, want 404", resp.StatusCode)
	}

	// 2. List initial databases (includes postgres + template1/template0) and persists stable dbr_* refs
	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/databases", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /databases = %d: %s", resp.StatusCode, string(body))
	}
	var dbList biz.DatabaseListResult
	if err := json.Unmarshal(body, &dbList); err != nil {
		t.Fatal(err)
	}
	if len(dbList.Databases) == 0 || len(dbList.RoleNames) == 0 {
		t.Fatalf("expected non-empty databases and roleNames, got %+v", dbList)
	}

	// 3. Create a new database via non-transactional admin endpoint
	newDBName := fmt.Sprintf("commerce_it_%d", time.Now().UnixNano()%100000)
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/databases", map[string]any{
		"name":  newDBName,
		"owner": pg.AdminUser,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /databases = %d: %s", resp.StatusCode, string(body))
	}
	var createdDB biz.Database
	if err := json.Unmarshal(body, &createdDB); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(createdDB.ID, "dbr_") || createdDB.Name != newDBName || !createdDB.Connectable {
		t.Fatalf("unexpected created database DTO: %+v", createdDB)
	}

	// Duplicate database returns 409 duplicate_database
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/databases", map[string]any{
		"name":  newDBName,
		"owner": pg.AdminUser,
	}, cookie)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate POST /databases = %d, want 409: %s", resp.StatusCode, string(body))
	}

	// Invalid database name / non-existent owner role validation
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/databases", map[string]any{
		"name": "",
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty db name = %d, want 400", resp.StatusCode)
	}
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/databases", map[string]any{
		"name":  newDBName + "_badowner",
		"owner": "nonexistent_role_xyz",
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("undefined owner role = %d, want 400", resp.StatusCode)
	}

	// Re-listing databases preserves the exact same dbr_* ID for createdDB
	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/databases", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("re-list /databases = %d: %s", resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, &dbList); err != nil {
		t.Fatal(err)
	}
	var matchedID string
	for _, item := range dbList.Databases {
		if item.Name == newDBName {
			matchedID = item.ID
			break
		}
	}
	if matchedID != createdDB.ID {
		t.Fatalf("database ref ID changed across sync: got %q, want %q", matchedID, createdDB.ID)
	}

	// 4. Create Schema & Reject reserved pg_* schema prefix and duplicate schema
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/databases/"+createdDB.ID+"/schemas", map[string]any{
		"name": "pg_forbidden",
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("reserved pg_ schema status = %d, want 400", resp.StatusCode)
	}

	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/databases/"+createdDB.ID+"/schemas", map[string]any{
		"name":  "Billing Ops", // mixed-case + space identifier
		"owner": pg.AdminUser,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /schemas = %d: %s", resp.StatusCode, string(body))
	}

	// Duplicate schema -> 409 duplicate_schema
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/databases/"+createdDB.ID+"/schemas", map[string]any{
		"name": "Billing Ops",
	}, cookie)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate POST /schemas = %d, want 409", resp.StatusCode)
	}

	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/databases/"+createdDB.ID+"/schemas", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /schemas = %d: %s", resp.StatusCode, string(body))
	}

	// 5. Seed complex PostgreSQL schema objects directly in createdDB:
	// - composite PK table, FK table, view, no-PK table, mixed-case & whitespace column names,
	//   NULL vs empty string, JSONB, arrays, bytea, huge int64 (> 2^53-1), numeric, and Grant SELECT to query role
	seedTestDatabaseObjects(t, pg, newDBName)

	// 6. List Relations & Inspect Structure Details
	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/databases/"+createdDB.ID+"/relations", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /relations = %d: %s", resp.StatusCode, string(body))
	}
	var relList struct {
		Relations []biz.RelationSummaryDTO `json:"relations"`
	}
	if err := json.Unmarshal(body, &relList); err != nil {
		t.Fatal(err)
	}

	oidByName := make(map[string]int64)
	for _, r := range relList.Relations {
		oidByName[r.Schema+"."+r.Name] = r.OID
	}
	customersOID := oidByName["public.customers"]
	ordersOID := oidByName["Billing Ops.Order Items"]
	viewOID := oidByName["public.active_customers_v"]
	auditNoPKOID := oidByName["public.event_stream"]
	deniedOID := oidByName["public.secret_payroll"]

	if customersOID == 0 || ordersOID == 0 || viewOID == 0 || auditNoPKOID == 0 || deniedOID == 0 {
		t.Fatalf("missing seeded relations in %+v", oidByName)
	}

	// Inspect FK relation detail (composite PK, FK reference OID to public.customers, indexes, comments)
	resp, body = ts.RequestJSON(
		http.MethodGet,
		fmt.Sprintf("/api/v1/servers/%s/databases/%s/relations/%d", srv.ID, createdDB.ID, ordersOID),
		nil,
		cookie,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /relations/%d = %d: %s", ordersOID, resp.StatusCode, string(body))
	}
	var orderDetail biz.RelationDetailDTO
	if err := json.Unmarshal(body, &orderDetail); err != nil {
		t.Fatal(err)
	}
	if len(orderDetail.Columns) != 5 || len(orderDetail.Constraints) < 2 || len(orderDetail.Indexes) == 0 {
		t.Fatalf("expected columns, constraints & indexes on Order Items, got %+v", orderDetail)
	}
	hasFKToCustomers := false
	for _, con := range orderDetail.Constraints {
		if con.Kind == "FOREIGN KEY" && con.ReferencedRelationOID == customersOID {
			hasFKToCustomers = true
		}
	}
	if !hasFKToCustomers {
		t.Fatalf("expected FK referencing customers OID %d, got %+v", customersOID, orderDetail.Constraints)
	}

	// Inspect View definition
	resp, body = ts.RequestJSON(
		http.MethodGet,
		fmt.Sprintf("/api/v1/servers/%s/databases/%s/relations/%d", srv.ID, createdDB.ID, viewOID),
		nil,
		cookie,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET view detail = %d: %s", resp.StatusCode, string(body))
	}
	var viewDetail biz.RelationDetailDTO
	if err := json.Unmarshal(body, &viewDetail); err != nil {
		t.Fatal(err)
	}
	if viewDetail.Kind != "view" || viewDetail.ViewDefinition == "" {
		t.Fatalf("expected view definition, got %+v", viewDetail)
	}

	// 7. Data Preview: filter operators, pagination (hasMore), NULL vs "", JSONB, bigint > 2^53-1 stringification,
	//    mixed-case quoted identifiers, no-PK warning, and 403 insufficient_privilege when query role lacks SELECT
	previewURL := fmt.Sprintf("/api/v1/servers/%s/databases/%s/relations/%d/preview", srv.ID, createdDB.ID, customersOID)

	// Batch limit=1 -> hasMore=true, hasStableKey=true, executedRole=queryUser
	resp, body = ts.RequestJSON(http.MethodPost, previewURL, map[string]any{
		"limit":         1,
		"offset":        0,
		"sortColumn":    "__pk__",
		"sortDirection": "ASC",
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST preview limit=1 = %d: %s", resp.StatusCode, string(body))
	}
	var preview postgres.PreviewResult
	if err := json.Unmarshal(body, &preview); err != nil {
		t.Fatal(err)
	}
	if len(preview.Rows) != 1 || !preview.HasMore || !preview.HasStableKey || preview.ExecutedRole != pg.QueryUser {
		t.Fatalf("unexpected limit=1 preview result: %+v", preview)
	}
	// Bigint > 2^53-1 must be transmitted as string to avoid JS precision loss
	if ledgerID, ok := preview.Rows[0]["external_ledger_id"].(string); !ok || ledgerID != "9007199254740999" {
		t.Fatalf("expected huge int64 string '9007199254740999', got %T (%v)", preview.Rows[0]["external_ledger_id"], preview.Rows[0]["external_ledger_id"])
	}

	// Filter operators: eq, contains, is_null, not_null
	for _, opCase := range []struct {
		col      string
		op       string
		val      string
		wantRows int
	}{
		{col: "email", op: "eq", val: "lin.mei@acme.io", wantRows: 1},
		{col: "full_name", op: "contains", val: "lin", wantRows: 1},
		{col: "note", op: "is_null", wantRows: 1},
		{col: "note", op: "not_null", wantRows: 2},
	} {
		res, raw := ts.RequestJSON(http.MethodPost, previewURL, map[string]any{
			"filterColumn":   opCase.col,
			"filterOperator": opCase.op,
			"filterValue":    opCase.val,
			"sortColumn":     "email",
			"sortDirection":  "DESC",
			"limit":          50,
		}, cookie)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("filter %s %s = %d: %s", opCase.col, opCase.op, res.StatusCode, string(raw))
		}
		var pr postgres.PreviewResult
		if err := json.Unmarshal(raw, &pr); err != nil {
			t.Fatal(err)
		}
		if len(pr.Rows) != opCase.wantRows {
			t.Fatalf("filter %s %s rows = %d, want %d", opCase.col, opCase.op, len(pr.Rows), opCase.wantRows)
		}
	}

	// Preview mixed-case + space table & column names
	ordersPreviewURL := fmt.Sprintf("/api/v1/servers/%s/databases/%s/relations/%d/preview", srv.ID, createdDB.ID, ordersOID)
	resp, body = ts.RequestJSON(http.MethodPost, ordersPreviewURL, map[string]any{
		"filterColumn":   "Item Label",
		"filterOperator": "contains",
		"filterValue":    "Pro",
		"sortColumn":     "Unit Price",
		"sortDirection":  "DESC",
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("preview mixed-case identifiers = %d: %s", resp.StatusCode, string(body))
	}

	// Preview table without primary key reports hasStableKey=false
	noPKPreviewURL := fmt.Sprintf("/api/v1/servers/%s/databases/%s/relations/%d/preview", srv.ID, createdDB.ID, auditNoPKOID)
	resp, body = ts.RequestJSON(http.MethodPost, noPKPreviewURL, map[string]any{"limit": 50}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("preview no-PK table = %d: %s", resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, &preview); err != nil || preview.HasStableKey {
		t.Fatalf("expected hasStableKey=false on event_stream, got %+v", preview)
	}

	// Preview table where query role lacks SELECT privilege returns 403 insufficient_privilege
	deniedPreviewURL := fmt.Sprintf("/api/v1/servers/%s/databases/%s/relations/%d/preview", srv.ID, createdDB.ID, deniedOID)
	resp, body = ts.RequestJSON(http.MethodPost, deniedPreviewURL, map[string]any{"limit": 10}, cookie)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("denied table preview = %d, want 403: %s", resp.StatusCode, string(body))
	}
	if errPayload := decodeAPIError(t, body); errPayload.Code != "insufficient_privilege" {
		t.Fatalf("expected insufficient_privilege code, got %+v", errPayload)
	}

	// Unknown column or invalid operator returns 400 invalid_field
	resp, _ = ts.RequestJSON(http.MethodPost, previewURL, map[string]any{
		"filterColumn":   "injected_col; DROP TABLE customers;--",
		"filterOperator": "eq",
		"filterValue":    "x",
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown filterColumn status = %d, want 400", resp.StatusCode)
	}

	// Unknown database ID / relation OID returns 404
	resp, _ = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/databases/dbr_missing/schemas", nil, cookie)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing databaseId = %d, want 404", resp.StatusCode)
	}
	resp, _ = ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/databases/%s/relations/99999999", srv.ID, createdDB.ID), nil, cookie)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing relation OID = %d, want 404", resp.StatusCode)
	}

	// 8. Drop database externally and verify SyncObserved marks its old database_ref retired
	dropDatabaseDirect(t, pg, newDBName)
	resp, _ = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/databases", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sync after drop = %d", resp.StatusCode)
	}
	resp, _ = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/databases/"+createdDB.ID+"/schemas", nil, cookie)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("retired database_ref status = %d, want 404", resp.StatusCode)
	}
}

func seedTestDatabaseObjects(t *testing.T, pg pgTestTarget, dbName string) {
	t.Helper()
	connStr := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", pg.AdminUser, pg.AdminPassword, pg.Host, pg.Port, dbName)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	conn, err := pgx.Connect(ctx, connStr)
	if err != nil {
		t.Fatalf("connect %s: %v", dbName, err)
	}
	defer conn.Close(ctx)

	sql := fmt.Sprintf(`
		CREATE TABLE public.customers (
			id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			email text NOT NULL UNIQUE,
			full_name text NOT NULL,
			note text,
			external_ledger_id bigint NOT NULL,
			profile jsonb NOT NULL DEFAULT '{}'::jsonb,
			tags text[] NOT NULL DEFAULT '{}',
			avatar_digest bytea,
			created_at timestamptz NOT NULL DEFAULT now()
		);
		COMMENT ON COLUMN public.customers.email IS 'Primary billing contact email';

		INSERT INTO public.customers (email, full_name, note, external_ledger_id, profile, tags, avatar_digest)
		VALUES
			('lin.mei@acme.io', 'Lin Mei', NULL, 9007199254740999, '{"tier":"enterprise"}'::jsonb, ARRAY['vip','apac'], decode('deadbeef', 'hex')),
			('alex@beta.dev', 'Alex Rivera', '', 42, '{"tier":"pro"}'::jsonb, ARRAY['self-serve'], NULL),
			('sara@gamma.io', 'Sara Chen', 'Annual contract', 108, '{"tier":"team"}'::jsonb, ARRAY['annual'], NULL);

		CREATE TABLE "Billing Ops"."Order Items" (
			order_id bigint NOT NULL,
			line_no integer NOT NULL,
			customer_id bigint NOT NULL REFERENCES public.customers(id),
			"Item Label" text NOT NULL,
			"Unit Price" numeric(12,2) NOT NULL CHECK ("Unit Price" >= 0),
			PRIMARY KEY (order_id, line_no)
		);
		CREATE INDEX idx_order_items_customer ON "Billing Ops"."Order Items" (customer_id);

		INSERT INTO "Billing Ops"."Order Items" (order_id, line_no, customer_id, "Item Label", "Unit Price")
		VALUES (9001, 1, 1, 'PGOne Pro Seat', 49.50);

		CREATE VIEW public.active_customers_v AS
			SELECT id, email, full_name FROM public.customers;

		CREATE TABLE public.event_stream (
			recorded_at timestamptz NOT NULL DEFAULT now(),
			kind text NOT NULL
		);
		INSERT INTO public.event_stream (kind) VALUES ('db.seeded');

		CREATE TABLE public.secret_payroll (
			id integer PRIMARY KEY,
			salary integer NOT NULL
		);

		GRANT CONNECT ON DATABASE %s TO %s;
		GRANT USAGE ON SCHEMA public, "Billing Ops" TO %s;
		GRANT SELECT ON public.customers, public.active_customers_v, public.event_stream, "Billing Ops"."Order Items" TO %s;
	`, postgres.QuoteIdentifier(dbName), postgres.QuoteIdentifier(pg.QueryUser), postgres.QuoteIdentifier(pg.QueryUser), postgres.QuoteIdentifier(pg.QueryUser))

	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatalf("seed objects in %s: %v", dbName, err)
	}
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

	_, err = conn.Exec(ctx, fmt.Sprintf("DROP DATABASE %s WITH (FORCE)", postgres.QuoteIdentifier(dbName)))
	if err != nil {
		t.Fatalf("drop database %s: %v", dbName, err)
	}
}
