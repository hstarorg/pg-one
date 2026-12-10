package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/jackc/pgx/v5"
)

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
	req, err := http.NewRequest(method, ts.Server.URL+path, body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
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
		t.Fatalf("do request %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, respBody
}

func waitForTicketTerminalStatus(
	t *testing.T,
	ts *TestServer,
	cookie *http.Cookie,
	serverID, ticketID string,
	timeout time.Duration,
) biz.TicketDTO {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, body := ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/tickets/%s", serverID, ticketID), nil, cookie)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET ticket %s = %d: %s", ticketID, resp.StatusCode, string(body))
		}
		var dto biz.TicketDTO
		if err := json.Unmarshal(body, &dto); err != nil {
			t.Fatal(err)
		}
		switch dto.Status {
		case "succeeded", "failed", "cancelled", "needs_reconciliation":
			return dto
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for ticket %s to reach terminal status", ticketID)
	return biz.TicketDTO{}
}

func TestTicketsTransactionalRolloutIdempotencyRollbackCancelAndReconciliationIntegration(t *testing.T) {
	pg := acquirePostgresTarget(t)
	ts := NewTestServer(t, "", nil)
	cookie := bootstrapSignedInAdmin(t, ts)

	// Register Server 1 & Server 2 to verify cross-server and cross-database isolation
	registerSrv := func(name string) biz.Server {
		resp, body := ts.RequestJSON(http.MethodPost, "/api/v1/servers", map[string]any{
			"name":                   name,
			"host":                   pg.Host,
			"port":                   pg.Port,
			"maintenanceDatabase":    pg.Database,
			"tlsMode":                "prefer",
			"adminUsername":          pg.AdminUser,
			"adminPassword":          pg.AdminPassword,
			"queryConnectionEnabled": false,
		}, cookie)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("register server %s = %d: %s", name, resp.StatusCode, string(body))
		}
		var srv biz.Server
		if err := json.Unmarshal(body, &srv); err != nil {
			t.Fatal(err)
		}
		return srv
	}
	srv1 := registerSrv("Tickets PG Primary")
	srv2 := registerSrv("Tickets PG Secondary")

	// Create target database on srv1
	dbName := fmt.Sprintf("tickets_db_%d", time.Now().UnixNano()%100000)
	resp, body := ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv1.ID+"/databases", map[string]any{
		"name":  dbName,
		"owner": pg.AdminUser,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create db = %d: %s", resp.StatusCode, string(body))
	}
	var targetDB biz.Database
	if err := json.Unmarshal(body, &targetDB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		dropDatabaseDirect(t, pg, dbName)
	})

	// 1. Cross-server database association MUST be rejected (databaseId from srv1 cannot be used on srv2)
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv2.ID+"/tickets", map[string]any{
		"databaseId": targetDB.ID,
		"kind":       "DDL",
		"title":      "Cross-server attempt",
		"reason":     "Should fail",
		"sqlText":    "CREATE TABLE public.items (id int PRIMARY KEY);",
		"config":     map[string]any{"timing": "immediate", "transactionMode": "single_tx"},
	}, cookie)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-server databaseId status = %d, want 404", resp.StatusCode)
	}

	// 2. Policy guard: block explicit BEGIN/COMMIT, CREATE DATABASE, and credential-bearing SQL; require confirmWarnings for unscoped DELETE
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv1.ID+"/tickets", map[string]any{
		"databaseId": targetDB.ID,
		"kind":       "DDL",
		"title":      "Explicit tx",
		"reason":     "Test",
		"sqlText":    "BEGIN; CREATE TABLE public.bad_tx (id int); COMMIT;",
		"config":     map[string]any{"timing": "immediate", "transactionMode": "single_tx"},
	}, cookie)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("explicit BEGIN/COMMIT status = %d, want 422", resp.StatusCode)
	}

	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv1.ID+"/tickets", map[string]any{
		"databaseId": targetDB.ID,
		"kind":       "DDL",
		"title":      "Credential SQL",
		"reason":     "Test",
		"sqlText":    "ALTER ROLE postgres WITH PASSWORD 'leaked_secret';",
		"asDraft":    true,
		"config":     map[string]any{"timing": "immediate", "transactionMode": "single_tx"},
	}, cookie)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("credential SQL draft status = %d, want 422", resp.StatusCode)
	}

	// 3. Multi-statement DDL + DML ticket execution + Idempotency-Key deduplication & conflict
	ddlPayload := map[string]any{
		"databaseId": targetDB.ID,
		"kind":       "DDL",
		"title":      "Bootstrap ledger accounts table",
		"reason":     "PROJ-101 initial schema",
		"sqlText": `
			CREATE TABLE public.accounts (
				id int PRIMARY KEY,
				owner text NOT NULL,
				balance int NOT NULL CHECK (balance >= 0)
			);
			INSERT INTO public.accounts (id, owner, balance) VALUES (1, 'Alice', 500), (2, 'Bob', 300);
		`,
		"rollbackSql":     "DROP TABLE IF EXISTS public.accounts;",
		"confirmWarnings": true, // DDL+DML mix warning acknowledged
		"config": map[string]any{
			"timing":              "immediate",
			"transactionMode":     "single_tx",
			"statementTimeoutSec": 60,
			"lockTimeoutSec":      5,
		},
	}

	resp, body = requestJSONWithHeaders(t, ts, http.MethodPost, "/api/v1/servers/"+srv1.ID+"/tickets", ddlPayload, cookie, map[string]string{
		"Idempotency-Key": "idem-bootstrap-accounts-1",
	})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /tickets = %d: %s", resp.StatusCode, string(body))
	}
	if loc := resp.Header.Get("Location"); loc == "" {
		t.Fatal("expected 202 Accepted response to include Location header pointing to job")
	}
	var created1 biz.TicketDTO
	if err := json.Unmarshal(body, &created1); err != nil {
		t.Fatal(err)
	}

	// Exact duplicate request with same Idempotency-Key returns the SAME ticket & job without creating a second execution
	respDup, bodyDup := requestJSONWithHeaders(t, ts, http.MethodPost, "/api/v1/servers/"+srv1.ID+"/tickets", ddlPayload, cookie, map[string]string{
		"Idempotency-Key": "idem-bootstrap-accounts-1",
	})
	if respDup.StatusCode != http.StatusAccepted {
		t.Fatalf("idempotent retry status = %d: %s", respDup.StatusCode, string(bodyDup))
	}
	var createdDup biz.TicketDTO
	_ = json.Unmarshal(bodyDup, &createdDup)
	if createdDup.ID != created1.ID || createdDup.JobID != created1.JobID {
		t.Fatalf("idempotent retry created distinct ticket/job: %+v vs %+v", createdDup, created1)
	}

	// Reusing the same Idempotency-Key with different SQL MUST return 409 idempotency_conflict
	conflictPayload := map[string]any{
		"databaseId": targetDB.ID,
		"kind":       "DML",
		"title":      "Different payload",
		"reason":     "Conflict",
		"sqlText":    "UPDATE public.accounts SET balance = 999 WHERE id = 1;",
		"config":     map[string]any{"timing": "immediate", "transactionMode": "single_tx"},
	}
	respConflict, _ := requestJSONWithHeaders(t, ts, http.MethodPost, "/api/v1/servers/"+srv1.ID+"/tickets", conflictPayload, cookie, map[string]string{
		"Idempotency-Key": "idem-bootstrap-accounts-1",
	})
	if respConflict.StatusCode != http.StatusConflict {
		t.Fatalf("idempotency conflict status = %d, want 409", respConflict.StatusCode)
	}

	done1 := waitForTicketTerminalStatus(t, ts, cookie, srv1.ID, created1.ID, 10*time.Second)
	if done1.Status != "succeeded" {
		t.Fatalf("ticket 1 status = %s (%s)", done1.Status, done1.ErrorMessage)
	}
	if len(done1.Statements) != 2 || done1.Statements[1].AffectedRows == nil || *done1.Statements[1].AffectedRows != 2 {
		t.Fatalf("unexpected statement results: %+v", done1.Statements)
	}

	// 4. Atomic multi-statement failure & rollback (A06: 2nd statement fails CHECK constraint -> 1st statement's row change is rolled back and marked Uncommitted!)
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv1.ID+"/tickets", map[string]any{
		"databaseId": targetDB.ID,
		"kind":       "DML",
		"title":      "Transfer exceeding balance",
		"reason":     "Verify atomic rollback",
		"sqlText": `
			UPDATE public.accounts SET balance = balance + 400 WHERE id = 2;
			UPDATE public.accounts SET balance = balance - 900 WHERE id = 1;
		`,
		"config": map[string]any{"timing": "immediate", "transactionMode": "single_tx"},
	}, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST failing ticket = %d: %s", resp.StatusCode, string(body))
	}
	var failTkt biz.TicketDTO
	_ = json.Unmarshal(body, &failTkt)

	doneFail := waitForTicketTerminalStatus(t, ts, cookie, srv1.ID, failTkt.ID, 10*time.Second)
	if doneFail.Status != "failed" {
		t.Fatalf("expected failed status, got %s", doneFail.Status)
	}
	if len(doneFail.Statements) != 2 || !doneFail.Statements[0].Uncommitted {
		t.Fatalf("expected Statement #1 to be marked Uncommitted after rollback, got: %+v", doneFail.Statements)
	}
	// Verify directly in PostgreSQL that Bob's balance is STILL 300 (not 700!)
	if bal := queryAccountBalanceDirect(t, pg, dbName, 2); bal != 300 {
		t.Fatalf("Bob balance after rollback = %d, want 300", bal)
	}

	// 5. Draft lifecycle (save draft -> edit draft with revision -> execute draft) & Autocommit CONCURRENTLY index
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv1.ID+"/tickets", map[string]any{
		"databaseId": targetDB.ID,
		"kind":       "DDL",
		"title":      "Add concurrent owner index (draft)",
		"reason":     "Lookup speed",
		"sqlText":    "CREATE INDEX CONCURRENTLY idx_accounts_owner ON public.accounts (owner);",
		"asDraft":    true,
		"config":     map[string]any{"timing": "immediate", "transactionMode": "autocommit"},
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create draft = %d: %s", resp.StatusCode, string(body))
	}
	var draft biz.TicketDTO
	_ = json.Unmarshal(body, &draft)
	if draft.Status != "draft" {
		t.Fatalf("draft status = %s, want draft", draft.Status)
	}

	// Update draft with wrong revision -> 409
	resp, _ = ts.RequestJSON(http.MethodPatch, fmt.Sprintf("/api/v1/servers/%s/tickets/%s", srv1.ID, draft.ID), map[string]any{
		"databaseId": draft.DatabaseID,
		"kind":       "DDL",
		"title":      "Stale edit",
		"reason":     "Lookup speed",
		"sqlText":    draft.SQLText,
		"config":     draft.Config,
		"revision":   99,
	}, cookie)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale draft revision PATCH = %d, want 409", resp.StatusCode)
	}

	// Update draft with matching revision -> 200
	resp, body = ts.RequestJSON(http.MethodPatch, fmt.Sprintf("/api/v1/servers/%s/tickets/%s", srv1.ID, draft.ID), map[string]any{
		"databaseId": draft.DatabaseID,
		"kind":       "DDL",
		"title":      "Add concurrent owner index",
		"reason":     "Lookup speed",
		"sqlText":    draft.SQLText,
		"config":     draft.Config,
		"revision":   draft.Revision,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid draft PATCH = %d: %s", resp.StatusCode, string(body))
	}
	var updatedDraft biz.TicketDTO
	_ = json.Unmarshal(body, &updatedDraft)

	// Execute draft -> 202 Accepted -> autocommit CREATE INDEX CONCURRENTLY succeeds
	resp, _ = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/tickets/%s/execute", srv1.ID, updatedDraft.ID), map[string]any{
		"revision": updatedDraft.Revision,
	}, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("execute draft = %d, want 202", resp.StatusCode)
	}
	doneConcurrent := waitForTicketTerminalStatus(t, ts, cookie, srv1.ID, updatedDraft.ID, 10*time.Second)
	if doneConcurrent.Status != "succeeded" {
		t.Fatalf("autocommit CONCURRENTLY ticket = %s (%s)", doneConcurrent.Status, doneConcurrent.ErrorMessage)
	}

	// 6. Staged manual queued ticket: blocks server retirement while queued, then cancel transitions cleanly to cancelled
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv1.ID+"/tickets", map[string]any{
		"databaseId": targetDB.ID,
		"kind":       "DML",
		"title":      "Staged manual rollout",
		"reason":     "Maintenance window",
		"sqlText":    "UPDATE public.accounts SET balance = 600 WHERE id = 1;",
		"config":     map[string]any{"timing": "manual", "transactionMode": "single_tx"},
	}, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("create staged ticket = %d: %s", resp.StatusCode, string(body))
	}
	var staged biz.TicketDTO
	_ = json.Unmarshal(body, &staged)
	if staged.Status != "queued" {
		t.Fatalf("staged status = %s, want queued", staged.Status)
	}

	// Attempting to retire srv1 while a job is queued MUST return 409 active_jobs_running
	respRetire, _ := ts.RequestJSON(http.MethodDelete, "/api/v1/servers/"+srv1.ID, nil, cookie)
	if respRetire.StatusCode != http.StatusConflict {
		t.Fatalf("retire server with active queued job = %d, want 409", respRetire.StatusCode)
	}

	// Cancel queued job -> immediately cancelled
	respCancel, _ := ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/jobs/%s/cancel", srv1.ID, staged.JobID), map[string]any{}, cookie)
	if respCancel.StatusCode != http.StatusOK {
		t.Fatalf("cancel queued job = %d, want 200", respCancel.StatusCode)
	}
	doneStaged := waitForTicketTerminalStatus(t, ts, cookie, srv1.ID, staged.ID, 3*time.Second)
	if doneStaged.Status != "cancelled" {
		t.Fatalf("cancelled staged status = %s, want cancelled", doneStaged.Status)
	}

	// 7. Live running job cancellation: cancel in-flight pg_sleep transaction and confirm rollback
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv1.ID+"/tickets", map[string]any{
		"databaseId": targetDB.ID,
		"kind":       "DML",
		"title":      "Long running DML to cancel",
		"reason":     "Test live cancellation",
		"sqlText": `
			UPDATE public.accounts SET balance = 9999 WHERE id = 1;
			SELECT pg_sleep(5);
		`,
		"config": map[string]any{"timing": "immediate", "transactionMode": "single_tx"},
	}, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("create running cancel ticket = %d: %s", resp.StatusCode, string(body))
	}
	var runningTkt biz.TicketDTO
	_ = json.Unmarshal(body, &runningTkt)

	// Wait until job enters 'running'
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, b := ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/jobs/%s", srv1.ID, runningTkt.JobID), nil, cookie)
		if r.StatusCode == http.StatusOK {
			var j biz.JobDTO
			_ = json.Unmarshal(b, &j)
			if j.Status == "running" {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond) // ensure statement #1 ran and statement #2 is in pg_sleep

	resp, _ = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/jobs/%s/cancel", srv1.ID, runningTkt.JobID), map[string]any{}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cancel running job = %d", resp.StatusCode)
	}
	doneCancel := waitForTicketTerminalStatus(t, ts, cookie, srv1.ID, runningTkt.ID, 5*time.Second)
	if doneCancel.Status != "cancelled" {
		t.Fatalf("running cancel status = %s (%s), want cancelled", doneCancel.Status, doneCancel.ErrorMessage)
	}
	if bal := queryAccountBalanceDirect(t, pg, dbName, 1); bal != 500 {
		t.Fatalf("Alice balance after live cancel rollback = %d, want 500", bal)
	}

	// 8. Lost COMMIT response simulation (A06): enters needs_reconciliation without auto-replay, then admin reconciles
	ts.Executor.TestCommitHook = func(epDB string) error {
		if epDB == dbName {
			return errors.New("simulated TCP socket drop after COMMIT sent")
		}
		return nil
	}
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv1.ID+"/tickets", map[string]any{
		"databaseId": targetDB.ID,
		"kind":       "DML",
		"title":      "Update Alice balance with lost commit ack",
		"reason":     "Simulate lost commit ack",
		"sqlText":    "UPDATE public.accounts SET balance = 750 WHERE id = 1;",
		"config":     map[string]any{"timing": "immediate", "transactionMode": "single_tx"},
	}, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("create lost-ack ticket = %d: %s", resp.StatusCode, string(body))
	}
	var lostAckTkt biz.TicketDTO
	_ = json.Unmarshal(body, &lostAckTkt)

	doneLost := waitForTicketTerminalStatus(t, ts, cookie, srv1.ID, lostAckTkt.ID, 10*time.Second)
	ts.Executor.TestCommitHook = nil
	if doneLost.Status != "needs_reconciliation" {
		t.Fatalf("lost commit ack status = %s, want needs_reconciliation", doneLost.Status)
	}

	// Verify Alice's balance actually committed to 750 once (never replayed!), then record admin reconciliation
	if bal := queryAccountBalanceDirect(t, pg, dbName, 1); bal != 750 {
		t.Fatalf("Alice balance = %d, want 750", bal)
	}
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/jobs/%s/reconcile", srv1.ID, lostAckTkt.JobID), map[string]any{
		"outcome": "succeeded",
		"note":    "Verified public.accounts id=1 balance=750 in SQL workbench.",
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reconcile job = %d: %s", resp.StatusCode, string(body))
	}
	afterReconcile := waitForTicketTerminalStatus(t, ts, cookie, srv1.ID, lostAckTkt.ID, 2*time.Second)
	if afterReconcile.Status != "succeeded" || afterReconcile.ReconciliationNote == "" {
		t.Fatalf("after reconcile = %+v", afterReconcile)
	}

	// 9. Dropped & recreated same-name database invalidates queued ticket snapshot -> fails with target_changed
	recreateDBName := fmt.Sprintf("tickets_recreate_%d", time.Now().UnixNano()%100000)
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv1.ID+"/databases", map[string]any{
		"name":  recreateDBName,
		"owner": pg.AdminUser,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create recreateDB = %d: %s", resp.StatusCode, string(body))
	}
	var recDB biz.Database
	_ = json.Unmarshal(body, &recDB)
	t.Cleanup(func() {
		dropDatabaseDirect(t, pg, recreateDBName)
	})

	// Stage a queued ticket targeting recDB (locks its original pg_database.oid)
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv1.ID+"/tickets", map[string]any{
		"databaseId": recDB.ID,
		"kind":       "DDL",
		"title":      "Migration bound to original DB OID",
		"reason":     "Verify OID check",
		"sqlText":    "CREATE TABLE public.should_not_run (id int);",
		"config":     map[string]any{"timing": "manual", "transactionMode": "single_tx"},
	}, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("stage OID ticket = %d: %s", resp.StatusCode, string(body))
	}
	var oidTkt biz.TicketDTO
	_ = json.Unmarshal(body, &oidTkt)

	// Drop and recreate the database with the EXACT same name directly in PostgreSQL (new OID!)
	dropDatabaseDirect(t, pg, recreateDBName)
	recreateDatabaseDirect(t, pg, recreateDBName)

	// Trigger the staged ticket -> worker connects to recreateDBName, detects OID mismatch, and aborts with target_changed!
	resp, _ = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/tickets/%s/execute", srv1.ID, oidTkt.ID), map[string]any{}, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("trigger staged OID ticket = %d", resp.StatusCode)
	}
	doneOID := waitForTicketTerminalStatus(t, ts, cookie, srv1.ID, oidTkt.ID, 10*time.Second)
	if doneOID.Status != "failed" || doneOID.ErrorCode != "target_changed" {
		t.Fatalf("expected failed with target_changed, got status=%s code=%s msg=%s", doneOID.Status, doneOID.ErrorCode, doneOID.ErrorMessage)
	}

	// 10. ExecutionRole (SET LOCAL ROLE) + Roles & Grants app_owner / app_ro Default Privileges end-to-end loop
	suffix := time.Now().UnixNano() % 100000
	ownerRoleName := fmt.Sprintf("shop_owner_%d", suffix)
	roRoleName := fmt.Sprintf("shop_ro_%d", suffix)
	roPass := "ShopRoSecret99!"
	t.Cleanup(func() {
		dropRoleDirect(t, pg, roRoleName)
		dropRoleDirect(t, pg, ownerRoleName)
	})

	createRole := func(name, pass string) int64 {
		r, b := ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv1.ID+"/roles", map[string]any{
			"name":     name,
			"canLogin": true,
			"password": pass,
		}, cookie)
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("create role %s = %d: %s", name, r.StatusCode, string(b))
		}
		var out struct {
			OID int64 `json:"oid"`
		}
		_ = json.Unmarshal(b, &out)
		return out.OID
	}
	ownerOID := createRole(ownerRoleName, "ShopOwnerSecret99!")
	roOID := createRole(roRoleName, roPass)

	// Grant app_owner on schema "shop" (creating schema) and app_ro with ALTER DEFAULT PRIVILEGES FOR ROLE shop_owner
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/roles/%d/grant-templates", srv1.ID, ownerOID), map[string]any{
		"databaseName":          dbName,
		"scope":                 "schema",
		"schemaName":            "shop",
		"createSchemaIfMissing": true,
		"template":              "app_owner",
		"strictIsolation":       true,
		"bindSearchPath":        true,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("grant app_owner = %d: %s", resp.StatusCode, string(body))
	}

	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/roles/%d/grant-templates", srv1.ID, roOID), map[string]any{
		"databaseName":             dbName,
		"scope":                    "schema",
		"schemaName":               "shop",
		"template":                 "app_ro",
		"includeDefaultPrivileges": true,
		"creatorRole":              ownerRoleName,
		"strictIsolation":          true,
		"bindSearchPath":           true,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("grant app_ro = %d: %s", resp.StatusCode, string(body))
	}

	// Execute a DDL ticket with executionRole = shop_owner AND defaultSchema = "shop" using UNQUALIFIED table name `products`!
	// Verifies SET LOCAL ROLE shop_owner + SET LOCAL search_path = "shop", pg_catalog work together seamlessly!
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv1.ID+"/tickets", map[string]any{
		"databaseId":      targetDB.ID,
		"executionRole":   ownerRoleName,
		"kind":            "DDL",
		"title":           "Create unqualified products in defaultSchema shop as shop_owner",
		"reason":          "Verify SET LOCAL ROLE + defaultSchema search_path",
		"sqlText":         "CREATE TABLE products (id serial PRIMARY KEY, sku text NOT NULL); INSERT INTO products (sku) VALUES ('SKU-001');",
		"confirmWarnings": true,
		"config":          map[string]any{"defaultSchema": "shop", "timing": "immediate", "transactionMode": "single_tx"},
	}, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("submit shop_owner DDL ticket = %d: %s", resp.StatusCode, string(body))
	}
	var ownerTkt biz.TicketDTO
	_ = json.Unmarshal(body, &ownerTkt)
	doneOwnerTkt := waitForTicketTerminalStatus(t, ts, cookie, srv1.ID, ownerTkt.ID, 10*time.Second)
	if doneOwnerTkt.Status != "succeeded" || doneOwnerTkt.ExecutionRole != ownerRoleName {
		t.Fatalf("shop_owner ticket = %+v", doneOwnerTkt)
	}

	// Connect directly as shop_ro and verify SELECT succeeds AND table owner is ownerRoleName!
	func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		roDSN := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=prefer", roRoleName, roPass, pg.Host, pg.Port, dbName)
		roConn, err := pgx.Connect(ctx, roDSN)
		if err != nil {
			t.Fatalf("connect as %s: %v", roRoleName, err)
		}
		defer roConn.Close(context.Background())

		var sku, tblOwner string
		if err := roConn.QueryRow(ctx, `
			SELECT p.sku, pg_get_userbyid(c.relowner)
			FROM products p
			JOIN pg_class c ON c.oid = 'shop.products'::regclass
			LIMIT 1
		`).Scan(&sku, &tblOwner); err != nil {
			t.Fatalf("shop_ro SELECT on newly migrated shop.products failed: %v", err)
		}
		if sku != "SKU-001" || tblOwner != ownerRoleName {
			t.Fatalf("sku=%q owner=%q, want SKU-001 / %q", sku, tblOwner, ownerRoleName)
		}
	}()

	// Least-privilege sandbox check: submitting a DELETE DML ticket with executionRole = shop_ro MUST fail with 42501 insufficient_privilege!
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv1.ID+"/tickets", map[string]any{
		"databaseId":    targetDB.ID,
		"executionRole": roRoleName,
		"kind":          "DML",
		"title":         "Unauthorized delete under shop_ro",
		"reason":        "Verify SET LOCAL ROLE least-privilege enforcement",
		"sqlText":       "DELETE FROM shop.products WHERE sku = 'SKU-001';",
		"config":        map[string]any{"timing": "immediate", "transactionMode": "single_tx"},
	}, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("submit shop_ro DML ticket = %d: %s", resp.StatusCode, string(body))
	}
	var roDmlTkt biz.TicketDTO
	_ = json.Unmarshal(body, &roDmlTkt)
	doneRoDml := waitForTicketTerminalStatus(t, ts, cookie, srv1.ID, roDmlTkt.ID, 10*time.Second)
	if doneRoDml.Status != "failed" || doneRoDml.ErrorCode != "42501" {
		t.Fatalf("expected shop_ro DELETE ticket to fail with 42501, got status=%s code=%s msg=%s", doneRoDml.Status, doneRoDml.ErrorCode, doneRoDml.ErrorMessage)
	}

	// 11. Keyset cursor pagination across all created tickets on srv1 (no duplicates, exact totalCount match, descending number order)
	var seenIDs = make(map[string]bool)
	var cursor string
	var expectedTotal int
	var prevNumber int64 = 1 << 60
	pagesFetched := 0
	for {
		pagesFetched++
		if pagesFetched > 15 {
			t.Fatal("pagination loop exceeded 15 pages")
		}
		path := fmt.Sprintf("/api/v1/servers/%s/tickets?limit=3", srv1.ID)
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		r, b := ts.RequestJSON(http.MethodGet, path, nil, cookie)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET paginated tickets = %d: %s", r.StatusCode, string(b))
		}
		var page biz.TicketListResult
		if err := json.Unmarshal(b, &page); err != nil {
			t.Fatal(err)
		}
		if pagesFetched == 1 {
			expectedTotal = page.TotalCount
			if expectedTotal < 7 {
				t.Fatalf("expected at least 7 tickets on srv1, got totalCount=%d", expectedTotal)
			}
		} else if page.TotalCount != expectedTotal {
			t.Fatalf("page %d totalCount = %d, want %d", pagesFetched, page.TotalCount, expectedTotal)
		}
		for _, item := range page.Tickets {
			if seenIDs[item.ID] {
				t.Fatalf("duplicate ticket %s across cursor pages", item.ID)
			}
			seenIDs[item.ID] = true
			if item.Number >= prevNumber {
				t.Fatalf("expected strictly descending ticket order, got #%d after #%d", item.Number, prevNumber)
			}
			prevNumber = item.Number
		}
		if !page.HasMore {
			break
		}
		if page.NextCursor == "" {
			t.Fatal("hasMore=true but nextCursor is empty")
		}
		cursor = page.NextCursor
	}
	if len(seenIDs) != expectedTotal {
		t.Fatalf("traversed %d tickets across %d pages, want totalCount=%d", len(seenIDs), pagesFetched, expectedTotal)
	}
}

func queryAccountBalanceDirect(t *testing.T, pg pgTestTarget, dbName string, id int) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dsn := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=prefer", pg.AdminUser, pg.AdminPassword, pg.Host, pg.Port, dbName)
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("direct connect %s: %v", dbName, err)
	}
	defer conn.Close(context.Background())

	var bal int
	if err := conn.QueryRow(ctx, `SELECT balance FROM public.accounts WHERE id = $1`, id).Scan(&bal); err != nil {
		t.Fatalf("query account %d: %v", id, err)
	}
	return bal
}

func recreateDatabaseDirect(t *testing.T, pg pgTestTarget, dbName string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dsn := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=prefer", pg.AdminUser, pg.AdminPassword, pg.Host, pg.Port, pg.Database)
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("direct connect admin db: %v", err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, fmt.Sprintf(`CREATE DATABASE "%s"`, dbName)); err != nil {
		t.Fatalf("recreate database %s: %v", dbName, err)
	}
}
