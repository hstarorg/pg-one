package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hstarorg/pg-one/internal/biz"
)

func TestSqlWorkbenchQueriesCancelAndHistoryIntegration(t *testing.T) {
	pg := acquirePostgresTarget(t)
	ts := NewTestServer(t, "", nil)
	cookie := bootstrapSignedInAdmin(t, ts)

	// 1. Register server WITHOUT query role first -> SELECT fails with 409 query_role_required,
	//    while DML rejection still works cleanly so Carry into Ticket is never blocked.
	resp, body := ts.RequestJSON(http.MethodPost, "/api/v1/servers", map[string]any{
		"name":                   "Workbench PG",
		"host":                   pg.Host,
		"port":                   pg.Port,
		"maintenanceDatabase":    pg.Database,
		"tlsMode":                "prefer",
		"adminUsername":          pg.AdminUser,
		"adminPassword":          pg.AdminPassword,
		"queryConnectionEnabled": false,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register server = %d: %s", resp.StatusCode, string(body))
	}
	var srv biz.Server
	if err := json.Unmarshal(body, &srv); err != nil {
		t.Fatal(err)
	}

	// Sync database refs
	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/databases", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list databases = %d: %s", resp.StatusCode, string(body))
	}
	var dbList biz.DatabaseListResult
	if err := json.Unmarshal(body, &dbList); err != nil {
		t.Fatal(err)
	}
	var maintDBID string
	for _, d := range dbList.Databases {
		if d.Name == pg.Database {
			maintDBID = d.ID
			break
		}
	}
	if maintDBID == "" {
		t.Fatalf("maintenance database %q not found in %+v", pg.Database, dbList.Databases)
	}

	queriesPath := fmt.Sprintf("/api/v1/servers/%s/databases/%s/queries", srv.ID, maintDBID)

	t.Run("same-name database replacement requires reselection", func(t *testing.T) {
		dbName := fmt.Sprintf("workbench_target_%d", time.Now().UnixNano())
		recreateDatabaseDirect(t, pg, dbName)
		t.Cleanup(func() { dropDatabaseDirect(t, pg, dbName) })
		listPath := "/api/v1/servers/" + srv.ID + "/databases"
		listResp, listBody := ts.RequestJSON(http.MethodGet, listPath, nil, cookie)
		var databases biz.DatabaseListResult
		if listResp.StatusCode != http.StatusOK || json.Unmarshal(listBody, &databases) != nil {
			t.Fatalf("list databases: %d %s", listResp.StatusCode, listBody)
		}
		var targetID string
		for _, db := range databases.Databases {
			if db.Name == dbName {
				targetID = db.ID
				break
			}
		}
		if targetID == "" {
			t.Fatalf("database %q is missing from catalog", dbName)
		}

		dropDatabaseDirect(t, pg, dbName)
		recreateDatabaseDirect(t, pg, dbName)

		// Run before refreshing the catalog so the old ID is still active in SQLite.
		queryPath := fmt.Sprintf("%s/%s/queries", listPath, targetID)
		queryResp, queryBody := ts.RequestJSON(http.MethodPost, queryPath, map[string]any{
			"sql": "SELECT current_database()",
		}, cookie)
		var result biz.QueryResponse
		if queryResp.StatusCode != http.StatusOK || json.Unmarshal(queryBody, &result) != nil ||
			result.Status != "failed" || result.Error == nil || result.Error.Code != "target_changed" {
			t.Fatalf("expected the stale target to be rejected: %d %s", queryResp.StatusCode, queryBody)
		}
	})

	// Without dedicated query role configured, valid SELECT runs seamlessly via AdminConn inside a strict READ ONLY transaction!
	resp, body = ts.RequestJSON(http.MethodPost, queriesPath, map[string]any{
		"queryId": "qry_admin_readonly_fallback",
		"sql":     "SELECT current_user::text, current_setting('transaction_read_only') AS ro;",
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 admin READ ONLY fallback, got %d: %s", resp.StatusCode, string(body))
	}
	var adminFallbackRes biz.QueryResponse
	if err := json.Unmarshal(body, &adminFallbackRes); err != nil {
		t.Fatal(err)
	}
	if adminFallbackRes.Status != "succeeded" || adminFallbackRes.ExecutedRole != pg.AdminUser || len(adminFallbackRes.Rows) != 1 || adminFallbackRes.Rows[0][1] != "on" {
		t.Fatalf("unexpected admin READ ONLY fallback result: %+v", adminFallbackRes)
	}

	resp, body = ts.RequestJSON(http.MethodPost, queriesPath, map[string]any{
		"sql": "SELECT pg_sleep(2)", "explain": true,
	}, cookie)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"status":"succeeded"`) ||
		!strings.Contains(string(body), "QUERY PLAN") || strings.Contains(string(body), "Actual Total Time") {
		t.Fatalf("expected an estimated plan without running the query: %d %s", resp.StatusCode, body)
	}
	resp, body = ts.RequestJSON(http.MethodPost, queriesPath, map[string]any{
		"sql": "DELETE FROM customers", "explain": true,
	}, cookie)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"status":"rejected"`) {
		t.Fatalf("expected the explain request to enforce the read-only policy: %d %s", resp.StatusCode, body)
	}

	// Enable dedicated read-only query role via PATCH /servers/:id and verify subsequent queries switch to QueryUser
	resp, body = ts.RequestJSON(http.MethodPatch, "/api/v1/servers/"+srv.ID, map[string]any{
		"queryConnectionEnabled": true,
		"queryUsername":          pg.QueryUser,
		"queryPassword":          pg.QueryPassword,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enable query role = %d: %s", resp.StatusCode, string(body))
	}

	// Verify explicit mode="admin_ro" vs mode="query_role" when BOTH admin and dedicated query role are configured!
	resp, body = ts.RequestJSON(http.MethodPost, queriesPath, map[string]any{
		"queryId": "qry_mode_admin_ro",
		"mode":    "admin_ro",
		"sql":     "SELECT current_user::text, current_setting('transaction_read_only');",
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mode=admin_ro status = %d: %s", resp.StatusCode, string(body))
	}
	var modeAdminRes biz.QueryResponse
	_ = json.Unmarshal(body, &modeAdminRes)
	if modeAdminRes.ExecutedRole != pg.AdminUser || modeAdminRes.Rows[0][1] != "on" {
		t.Fatalf("mode=admin_ro expected role=%s ro=on, got %+v", pg.AdminUser, modeAdminRes)
	}

	resp, body = ts.RequestJSON(http.MethodPost, queriesPath, map[string]any{
		"queryId": "qry_mode_query_role",
		"mode":    "query_role",
		"sql":     "SELECT current_user::text, current_setting('transaction_read_only');",
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mode=query_role status = %d: %s", resp.StatusCode, string(body))
	}
	var modeQueryRes biz.QueryResponse
	_ = json.Unmarshal(body, &modeQueryRes)
	if modeQueryRes.ExecutedRole != pg.QueryUser || modeQueryRes.Rows[0][1] != "on" {
		t.Fatalf("mode=query_role expected role=%s ro=on, got %+v", pg.QueryUser, modeQueryRes)
	}

	// 2. Credential-bearing SQL is refused with 400 and NEVER persisted into query_history
	resp, body = ts.RequestJSON(http.MethodPost, queriesPath, map[string]any{
		"sql": "ALTER ROLE pgone_reader WITH PASSWORD 'leaked-inline-secret';",
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("credential SQL status = %d, want 400: %s", resp.StatusCode, string(body))
	}

	// Empty SQL returns 400 invalid_field
	resp, _ = ts.RequestJSON(http.MethodPost, queriesPath, map[string]any{
		"sql": "  -- empty comment ",
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty SQL status = %d, want 400", resp.StatusCode)
	}

	// 3. Blocked statements (DML, writable CTE, FOR UPDATE, multi-statement) return status="rejected" and record history
	for _, blockedSQL := range []string{
		"UPDATE pg_database SET datistemplate = false;",
		"WITH d AS (DELETE FROM pg_roles RETURNING *) SELECT * FROM d;",
		"SELECT datname FROM pg_database FOR UPDATE;",
		"SELECT 1; SELECT 2;",
	} {
		res, raw := ts.RequestJSON(http.MethodPost, queriesPath, map[string]any{
			"sql": blockedSQL,
		}, cookie)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("blocked query HTTP status = %d: %s", res.StatusCode, string(raw))
		}
		var qr biz.QueryResponse
		if err := json.Unmarshal(raw, &qr); err != nil {
			t.Fatal(err)
		}
		if qr.Status != "rejected" || qr.Error == nil {
			t.Fatalf("expected status=rejected for %q, got %+v", blockedSQL, qr)
		}
	}

	// 4. Valid SELECT & WITH ... SELECT verify READ ONLY session, types, NULLs, and >1,000-row safety truncation
	resp, body = ts.RequestJSON(http.MethodPost, queriesPath, map[string]any{
		"queryId": "qry_valid_1",
		"sql": `
			WITH meta AS (
				SELECT
					current_user AS role_name,
					current_setting('transaction_read_only') AS read_only,
					NULL::text AS empty_null,
					''::text AS blank_str,
					9007199254740995::bigint AS big_id
			)
			SELECT role_name, read_only, empty_null, blank_str, big_id FROM meta;
		`,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid CTE SELECT = %d: %s", resp.StatusCode, string(body))
	}
	var qr biz.QueryResponse
	if err := json.Unmarshal(body, &qr); err != nil {
		t.Fatal(err)
	}
	if qr.Status != "succeeded" || qr.ReturnedRows != 1 || qr.Truncated || qr.ExecutedRole != pg.QueryUser {
		t.Fatalf("unexpected valid query response: %+v", qr)
	}
	row0 := qr.Rows[0]
	if row0[0] != pg.QueryUser || row0[1] != "on" || row0[2] != nil || row0[3] != "" || row0[4] != "9007199254740995" {
		t.Fatalf("unexpected row0 serialization: %#v", row0)
	}

	// 1,050 rows generated via generate_series -> truncated at 1,000 rows with truncated=true, truncatedReason=row_limit
	resp, body = ts.RequestJSON(http.MethodPost, queriesPath, map[string]any{
		"sql": "SELECT g AS seq FROM generate_series(1, 1050) AS g;",
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("truncation query = %d: %s", resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, &qr); err != nil {
		t.Fatal(err)
	}
	if qr.Status != "succeeded" || qr.ReturnedRows != 1000 || !qr.Truncated || qr.TruncatedReason != "row_limit" {
		t.Fatalf("expected 1000-row truncation, got %+v", qr)
	}

	// 5. SQL execution error (e.g. undefined table / syntax error in PG) returns status="failed" with SQLSTATE + position
	resp, body = ts.RequestJSON(http.MethodPost, queriesPath, map[string]any{
		"sql": "SELECT * FROM public.nonexistent_table_xyz;",
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("failed SQL HTTP status = %d: %s", resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, &qr); err != nil {
		t.Fatal(err)
	}
	if qr.Status != "failed" || qr.Error == nil || qr.Error.Code != "42P01" || qr.Error.Position <= 0 {
		t.Fatalf("expected SQLSTATE 42P01 with position > 0, got %+v", qr)
	}

	// 6. Explicit live cancellation via POST .../queries/:queryId/cancel stops pg_sleep(5) promptly and records status="cancelled"
	cancelID := "qry_long_sleep"
	var wg sync.WaitGroup
	var sleepQR biz.QueryResponse
	wg.Add(1)
	start := time.Now()
	go func() {
		defer wg.Done()
		res, raw := ts.RequestJSON(http.MethodPost, queriesPath, map[string]any{
			"queryId": cancelID,
			"sql":     "SELECT pg_sleep(8);",
		}, cookie)
		if res.StatusCode == http.StatusOK {
			_ = json.Unmarshal(raw, &sleepQR)
		}
	}()

	// Poll cancel endpoint until running query is caught and cancelled
	cancelled := false
	cancelPath := fmt.Sprintf("%s/%s/cancel", queriesPath, cancelID)
	for range 40 {
		time.Sleep(40 * time.Millisecond)
		cRes, cRaw := ts.RequestJSON(http.MethodPost, cancelPath, map[string]any{}, cookie)
		if cRes.StatusCode == http.StatusOK {
			var cBody struct {
				Cancelled bool `json:"cancelled"`
			}
			_ = json.Unmarshal(cRaw, &cBody)
			if cBody.Cancelled {
				cancelled = true
				break
			}
		}
	}
	wg.Wait()
	if !cancelled {
		t.Fatal("expected cancel endpoint to cancel running pg_sleep query")
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("cancellation took too long: %v", elapsed)
	}
	if sleepQR.Status != "cancelled" {
		t.Fatalf("expected cancelled query status, got %+v", sleepQR)
	}

	// 7. Query history lists succeeded, rejected, failed, and cancelled items (and NEVER contains leaked-inline-secret)
	resp, body = ts.RequestJSON(
		http.MethodGet,
		fmt.Sprintf("/api/v1/servers/%s/query-history?databaseId=%s&limit=20", srv.ID, maintDBID),
		nil,
		cookie,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /query-history = %d: %s", resp.StatusCode, string(body))
	}
	if strings.Contains(string(body), "leaked-inline-secret") {
		t.Fatal("query_history leaked password from refused statement!")
	}
	var histPayload struct {
		Items []biz.QueryHistoryItem `json:"items"`
	}
	if err := json.Unmarshal(body, &histPayload); err != nil {
		t.Fatal(err)
	}
	seenStatuses := make(map[string]bool)
	for _, item := range histPayload.Items {
		seenStatuses[item.Status] = true
	}
	for _, want := range []string{"succeeded", "rejected", "failed", "cancelled"} {
		if !seenStatuses[want] {
			t.Fatalf("expected status %q in query_history, saw %+v", want, seenStatuses)
		}
	}
}
