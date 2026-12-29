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

func TestRolesMembershipsSCRAMPasswordsAndGrantTemplatesIntegration(t *testing.T) {
	pg := acquirePostgresTarget(t)
	ts := NewTestServer(t, "", nil)
	cookie := bootstrapSignedInAdmin(t, ts)

	srv := registerTestServer(t, ts, pg, cookie, "Roles Test PG", false)

	// Create a dedicated test database + table + sequence so grant templates & revocations exercise TABLE, SEQUENCE, SCHEMA, DATABASE, DEFAULT PRIVILEGES
	dbName := fmt.Sprintf("roles_db_%d", time.Now().UnixNano()%100000)
	resp, body := ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/databases", map[string]any{
		"name":  dbName,
		"owner": pg.AdminUser,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create db = %d: %s", resp.StatusCode, string(body))
	}
	t.Cleanup(func() {
		dropDatabaseDirect(t, pg, dbName)
	})
	seedRolesTestSchema(t, pg, dbName)

	// 1. List roles includes pgone_admin (superuser) and pgone_reader
	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/roles", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /roles = %d: %s", resp.StatusCode, string(body))
	}
	var listPayload struct {
		Roles []postgres.RoleSummary `json:"roles"`
	}
	if err := json.Unmarshal(body, &listPayload); err != nil {
		t.Fatal(err)
	}
	var superOID int64
	for _, r := range listPayload.Roles {
		if r.IsSuperuser {
			superOID = r.OID
			break
		}
	}
	if superOID == 0 {
		t.Fatalf("expected at least one superuser in %+v", listPayload.Roles)
	}

	// Superuser roles are strictly read-only (cannot toggle login, reset password, or mutate grants)
	resp, _ = ts.RequestJSON(http.MethodPatch, fmt.Sprintf("/api/v1/servers/%s/roles/%d", srv.ID, superOID), map[string]any{
		"canLogin": false,
	}, cookie)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("superuser PATCH status = %d, want 403", resp.StatusCode)
	}

	// 2. Validation: reserved pg_* role prefix & short password rejected
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/roles", map[string]any{
		"name":     "pg_reserved_test",
		"canLogin": false,
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("pg_* role status = %d, want 400", resp.StatusCode)
	}
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/roles", map[string]any{
		"name":     "short_pw_role",
		"canLogin": true,
		"password": "123",
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("short role password status = %d, want 400", resp.StatusCode)
	}

	// 3. Create a NOLOGIN group role and a LOGIN service role (using SCRAM-SHA-256 verifier)
	suffix := time.Now().UnixNano() % 100000
	groupName := fmt.Sprintf("analytics_grp_%d", suffix)
	appRoleName := fmt.Sprintf("checkout_svc_%d", suffix)
	initialSecret := "InitialRoleSecret88!"

	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/roles", map[string]any{
		"name":     groupName,
		"canLogin": false,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create group role = %d: %s", resp.StatusCode, string(body))
	}
	var groupRole postgres.RoleDetail
	if err := json.Unmarshal(body, &groupRole); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dropRoleDirect(t, pg, groupName) })

	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/roles", map[string]any{
		"name":     appRoleName,
		"canLogin": true,
		"password": initialSecret,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create login role = %d: %s", resp.StatusCode, string(body))
	}
	if strings.Contains(string(body), initialSecret) {
		t.Fatal("POST /roles response leaked initial password!")
	}
	var appRole postgres.RoleDetail
	if err := json.Unmarshal(body, &appRole); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dropRoleDirect(t, pg, appRoleName) })

	if !appRole.CanLogin || appRole.IsSuperuser {
		t.Fatalf("unexpected created role attributes: %+v", appRole)
	}

	// Verify GET /roles/:oid returns full role detail, and invalid/missing OIDs return 404
	var fetchedRole postgres.RoleDetail
	ts.MustJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/roles/%d", srv.ID, appRole.OID), nil, cookie, http.StatusOK, &fetchedRole)
	if fetchedRole.OID != appRole.OID || fetchedRole.Name != appRoleName {
		t.Fatalf("GET /roles/%d = %+v, want %s", appRole.OID, fetchedRole, appRoleName)
	}
	for _, badOID := range []string{"0", "-1", "notanumber", "999999999"} {
		badResp, _ := ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/roles/%s", srv.ID, badOID), nil, cookie)
		if badResp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET /roles/%s status = %d, want 404", badOID, badResp.StatusCode)
		}
	}

	// Verify the SCRAM-SHA-256 pre-hashed verifier actually authenticates a real pgx connection to PostgreSQL!
	if err := tryDirectRoleConnect(t, pg, dbName, appRoleName, initialSecret); err != nil {
		t.Fatalf("SCRAM-SHA-256 verifier failed real PostgreSQL login for %s: %v", appRoleName, err)
	}

	// 4. Grant & Revoke Group Membership
	resp, body = ts.RequestJSON(
		http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/roles/%d/memberships", srv.ID, appRole.OID),
		map[string]any{"groupRole": groupName},
		cookie,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("grant membership = %d: %s", resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, &appRole); err != nil || len(appRole.MemberOf) != 1 || appRole.MemberOf[0] != groupName {
		t.Fatalf("expected memberOf=[%s], got %+v", groupName, appRole.MemberOf)
	}

	resp, body = ts.RequestJSON(
		http.MethodDelete,
		fmt.Sprintf("/api/v1/servers/%s/roles/%d/memberships/%s", srv.ID, appRole.OID, groupName),
		nil,
		cookie,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke membership = %d: %s", resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, &appRole); err != nil || len(appRole.MemberOf) != 0 {
		t.Fatalf("expected empty memberOf after revoke, got %+v", appRole.MemberOf)
	}

	// 5. Disable LOGIN -> verify connection fails -> Re-enable LOGIN & Auto-generate one-time password reset
	resp, body = ts.RequestJSON(
		http.MethodPatch,
		fmt.Sprintf("/api/v1/servers/%s/roles/%d", srv.ID, appRole.OID),
		map[string]any{"canLogin": false},
		cookie,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable login = %d: %s", resp.StatusCode, string(body))
	}
	if err := tryDirectRoleConnect(t, pg, dbName, appRoleName, initialSecret); err == nil {
		t.Fatal("expected NOLOGIN role connection to be rejected by PostgreSQL")
	}

	resp, _ = ts.RequestJSON(
		http.MethodPatch,
		fmt.Sprintf("/api/v1/servers/%s/roles/%d", srv.ID, appRole.OID),
		map[string]any{"canLogin": true},
		cookie,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("re-enable login = %d", resp.StatusCode)
	}

	resp, body = ts.RequestJSON(
		http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/roles/%d/password-reset", srv.ID, appRole.OID),
		map[string]any{},
		cookie,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("password-reset = %d: %s", resp.StatusCode, string(body))
	}
	var resetRes biz.ResetRolePasswordResponse
	if err := json.Unmarshal(body, &resetRes); err != nil || !strings.HasPrefix(resetRes.GeneratedPassword, "pg1_") {
		t.Fatalf("expected one-time generated password, got %+v", resetRes)
	}
	if err := tryDirectRoleConnect(t, pg, dbName, appRoleName, resetRes.GeneratedPassword); err != nil {
		t.Fatalf("generated password failed real PostgreSQL login: %v", err)
	}

	// 6. Apply Read-Write Grant Template (including ALTER DEFAULT PRIVILEGES) & Verify Live ACL Discovery + Real DML Execution
	resp, body = ts.RequestJSON(
		http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/roles/%d/grant-templates", srv.ID, appRole.OID),
		map[string]any{
			"databaseName":             dbName,
			"schemaName":               "public",
			"template":                 "readwrite",
			"includeDefaultPrivileges": true,
			"creatorRole":              pg.AdminUser,
		},
		cookie,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("apply readwrite grant template = %d: %s", resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, &appRole); err != nil {
		t.Fatal(err)
	}

	scopesSeen := make(map[string]bool)
	for _, g := range appRole.Grants {
		if g.DatabaseName == dbName && g.Source == "direct" {
			scopesSeen[g.Scope] = true
		}
	}
	for _, wantScope := range []string{"DATABASE", "SCHEMA", "TABLE", "SEQUENCE", "DEFAULT PRIVILEGES"} {
		if !scopesSeen[wantScope] {
			t.Fatalf("expected direct grant scope %q in %+v", wantScope, appRole.Grants)
		}
	}

	// Verify appRole can actually INSERT & SELECT on dbName.public.invoices using its reset password!
	if err := verifyRoleCanReadWriteInvoices(t, pg, dbName, appRoleName, resetRes.GeneratedPassword); err != nil {
		t.Fatalf("expected readwrite role to INSERT+SELECT on invoices: %v", err)
	}

	// 7. Revoke direct grants across all supported scopes (TABLE, VIEW, SEQUENCE, DEFAULT PRIVILEGES TABLES/SEQUENCES, SCHEMA, DATABASE, SCHEMA_PUBLIC, DATABASE_PUBLIC)
	// First test validation errors & superuser protection on revocations
	for _, badRevoke := range []struct {
		name string
		oid  int64
		body map[string]any
		want int
	}{
		{name: "unsupported scope", oid: appRole.OID, body: map[string]any{"scope": "FUNCTION", "databaseName": dbName}, want: http.StatusBadRequest},
		{name: "missing database", oid: appRole.OID, body: map[string]any{"scope": "DATABASE"}, want: http.StatusBadRequest},
		{name: "missing schema for SCHEMA", oid: appRole.OID, body: map[string]any{"scope": "SCHEMA", "databaseName": dbName}, want: http.StatusBadRequest},
		{name: "missing object for TABLE", oid: appRole.OID, body: map[string]any{"scope": "TABLE", "databaseName": dbName, "schemaName": "public"}, want: http.StatusBadRequest},
		{name: "superuser immutable", oid: superOID, body: map[string]any{"scope": "DATABASE", "databaseName": dbName}, want: http.StatusForbidden},
	} {
		rResp, rBody := ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/roles/%d/revocations", srv.ID, badRevoke.oid), badRevoke.body, cookie)
		if rResp.StatusCode != badRevoke.want {
			t.Fatalf("revoke validation %s = %d, want %d: %s", badRevoke.name, rResp.StatusCode, badRevoke.want, string(rBody))
		}
	}

	// Custom password reset (plus short password rejection)
	resp, _ = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/roles/%d/password-reset", srv.ID, appRole.OID), map[string]any{"password": "short"}, cookie)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("short custom password reset = %d, want 400", resp.StatusCode)
	}
	customResetSecret := "CustomRoleSecret99!"
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/roles/%d/password-reset", srv.ID, appRole.OID), map[string]any{"password": customResetSecret}, cookie)
	if resp.StatusCode != http.StatusOK || strings.Contains(string(body), customResetSecret) {
		t.Fatalf("custom password reset = %d (leaked=%v): %s", resp.StatusCode, strings.Contains(string(body), customResetSecret), string(body))
	}
	if err := tryDirectRoleConnect(t, pg, dbName, appRoleName, customResetSecret); err != nil {
		t.Fatalf("custom reset password failed login: %v", err)
	}

	resp, body = ts.RequestJSON(
		http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/roles/%d/revocations", srv.ID, appRole.OID),
		map[string]any{
			"scope":        "TABLE",
			"databaseName": dbName,
			"schemaName":   "public",
			"objectName":   "invoices",
			"privileges":   []string{"SELECT", "INSERT", "UPDATE", "DELETE"},
		},
		cookie,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke direct table grant = %d: %s", resp.StatusCode, string(body))
	}
	if err := json.Unmarshal(body, &appRole); err != nil {
		t.Fatal(err)
	}
	for _, g := range appRole.Grants {
		if g.Scope == "TABLE" && g.ObjectName == "invoices" && g.Source == "direct" {
			t.Fatalf("expected direct TABLE grant on invoices to be revoked, still present: %+v", g)
		}
	}

	// Revoke SEQUENCE, VIEW, DEFAULT PRIVILEGES (TABLES & SEQUENCES), SCHEMA, DATABASE, SCHEMA_PUBLIC, DATABASE_PUBLIC
	for _, rev := range []map[string]any{
		{"scope": "SEQUENCE", "databaseName": dbName, "schemaName": "public", "objectName": "invoices_seq", "privileges": []string{}},
		{"scope": "VIEW", "databaseName": dbName, "schemaName": "public", "objectName": "invoices", "privileges": []string{}},
		{"scope": "DEFAULT PRIVILEGES", "databaseName": dbName, "schemaName": "public", "creatorRole": pg.AdminUser, "objectKind": "TABLES", "privileges": []string{}},
		{"scope": "DEFAULT PRIVILEGES", "databaseName": dbName, "schemaName": "public", "creatorRole": pg.AdminUser, "objectKind": "SEQUENCES", "privileges": []string{}},
		{"scope": "SCHEMA", "databaseName": dbName, "schemaName": "public", "privileges": []string{}},
		{"scope": "DATABASE", "databaseName": dbName, "privileges": []string{}},
		{"scope": "SCHEMA_PUBLIC", "databaseName": dbName, "schemaName": "public"},
		{"scope": "DATABASE_PUBLIC", "databaseName": dbName},
	} {
		rResp, rBody := ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/roles/%d/revocations", srv.ID, appRole.OID), rev, cookie)
		if rResp.StatusCode != http.StatusOK {
			t.Fatalf("revoke scope %v = %d: %s", rev["scope"], rResp.StatusCode, string(rBody))
		}
	}

	// 8. Verify 1-Schema-per-App isolation model (app_owner + app_rw + app_ro + strictIsolation + bindSearchPath):
	//    - Create a second database (`forbidden_db`) and lock both databases with StrictIsolation
	//    - Create `blog_owner`, `blog_rw`, `blog_ro` scoped ONLY to `dbName.app_blog`
	//    - `blog_owner` creates `posts` table unqualified (via bound search_path = app_blog), CANNOT touch `public` or `forbidden_db`
	//    - `blog_rw` automatically inherits DML on `posts` (via ALTER DEFAULT PRIVILEGES FOR ROLE blog_owner), CANNOT run DDL or touch `public`
	//    - `blog_ro` automatically inherits SELECT on `posts`, CANNOT INSERT or run DDL
	forbiddenDB := fmt.Sprintf("forbidden_db_%d", suffix)
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/databases", map[string]any{
		"name":  forbiddenDB,
		"owner": pg.AdminUser,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create forbidden_db = %d: %s", resp.StatusCode, string(body))
	}
	t.Cleanup(func() { dropDatabaseDirect(t, pg, forbiddenDB) })

	createTestLoginRole := func(rName, rPass string) int64 {
		res, raw := ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/roles", map[string]any{
			"name":     rName,
			"canLogin": true,
			"password": rPass,
		}, cookie)
		if res.StatusCode != http.StatusCreated {
			t.Fatalf("create %s = %d: %s", rName, res.StatusCode, string(raw))
		}
		var d postgres.RoleDetail
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { dropRoleDirect(t, pg, rName) })
		return d.OID
	}

	rolePass := "IsolatedAppPass99!"
	blogOwnerName := fmt.Sprintf("blog_owner_%d", suffix)
	blogRWName := fmt.Sprintf("blog_rw_%d", suffix)
	blogROName := fmt.Sprintf("blog_ro_%d", suffix)

	blogOwnerOID := createTestLoginRole(blogOwnerName, rolePass)
	blogRWOID := createTestLoginRole(blogRWName, rolePass)
	blogROOID := createTestLoginRole(blogROName, rolePass)

	// Lock forbiddenDB against PUBLIC so isolated app roles cannot connect to it
	lockForbiddenIsolation(t, pg, forbiddenDB)

	// Apply app_owner on new schema "app_blog" with strictIsolation + bindSearchPath + createSchemaIfMissing
	resp, body = ts.RequestJSON(
		http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/roles/%d/grant-templates", srv.ID, blogOwnerOID),
		map[string]any{
			"databaseName":          dbName,
			"scope":                 "schema",
			"schemaName":            "app_blog",
			"createSchemaIfMissing": true,
			"template":              "app_owner",
			"strictIsolation":       true,
			"bindSearchPath":        true,
		},
		cookie,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("apply app_owner = %d: %s", resp.StatusCode, string(body))
	}

	// Apply app_rw and app_ro on "app_blog" inheriting future objects created by blogOwnerName
	for _, item := range []struct {
		oid int64
		tpl string
	}{
		{oid: blogRWOID, tpl: "app_rw"},
		{oid: blogROOID, tpl: "app_ro"},
	} {
		res, raw := ts.RequestJSON(
			http.MethodPost,
			fmt.Sprintf("/api/v1/servers/%s/roles/%d/grant-templates", srv.ID, item.oid),
			map[string]any{
				"databaseName":             dbName,
				"scope":                    "schema",
				"schemaName":               "app_blog",
				"template":                 item.tpl,
				"includeDefaultPrivileges": true,
				"creatorRole":              blogOwnerName,
				"strictIsolation":          true,
				"bindSearchPath":           true,
			},
			cookie,
		)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("apply %s = %d: %s", item.tpl, res.StatusCode, string(raw))
		}
	}

	// Verify real PostgreSQL runtime enforcement for blog_owner, blog_rw, blog_ro!
	verifySingleSchemaAppIsolation(t, pg, dbName, forbiddenDB, blogOwnerName, blogRWName, blogROName, rolePass)

	// Also verify Whole-DB scope ("database") works cleanly
	resp, body = ts.RequestJSON(
		http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/roles/%d/grant-templates", srv.ID, appRole.OID),
		map[string]any{
			"databaseName":             dbName,
			"scope":                    "database",
			"template":                 "app_ro",
			"includeDefaultPrivileges": true,
			"creatorRole":              pg.AdminUser,
		},
		cookie,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("apply whole-db app_ro = %d: %s", resp.StatusCode, string(body))
	}

	// 9. Verify audit log contains role lifecycle actions and ZERO password leaks
	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/audit-events?limit=100", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /audit-events = %d", resp.StatusCode)
	}
	rawAudit := string(body)
	if strings.Contains(rawAudit, initialSecret) || strings.Contains(rawAudit, resetRes.GeneratedPassword) {
		t.Fatal("audit_events leaked role password!")
	}
	for _, expectedAction := range []string{
		"role.created",
		"role.membership_granted",
		"role.membership_revoked",
		"role.login_disabled",
		"role.login_enabled",
		"role.password_reset",
		"role.grant_template_applied",
		"role.grant_revoked",
	} {
		if !strings.Contains(rawAudit, expectedAction) {
			t.Fatalf("expected audit action %q in %s", expectedAction, rawAudit)
		}
	}

	// 10. Verify every database & role mutation generated a tagged ticket (ui_catalog / ui_role),
	//     password SQL was redacted to '********', and all ephemeral job ciphertexts were wiped!
	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/tickets?source=ui_role&limit=50", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /tickets?source=ui_role = %d: %s", resp.StatusCode, string(body))
	}
	var roleTicketsPage biz.TicketListResult
	if err := json.Unmarshal(body, &roleTicketsPage); err != nil {
		t.Fatal(err)
	}
	if len(roleTicketsPage.Tickets) < 8 {
		t.Fatalf("expected at least 8 ui_role tickets recorded, got %d", len(roleTicketsPage.Tickets))
	}
	rawTicketsJSON := string(body)
	if strings.Contains(rawTicketsJSON, initialSecret) || strings.Contains(rawTicketsJSON, resetRes.GeneratedPassword) || strings.Contains(rawTicketsJSON, "SCRAM-SHA-256$") {
		t.Fatalf("tickets SQL leaked password or SCRAM verifier: %s", rawTicketsJSON)
	}
	foundMaskedCreate, foundMaskedRotate, foundGrantTemplate := false, false, false
	for _, tkt := range roleTicketsPage.Tickets {
		if tkt.Source != "ui_role" {
			t.Fatalf("expected source ui_role, got %q", tkt.Source)
		}
		if tkt.ActionTag == "role.create" && strings.Contains(tkt.SQLText, "PASSWORD '********'") {
			foundMaskedCreate = true
		}
		if tkt.ActionTag == "role.password_reset" && strings.Contains(tkt.SQLText, "PASSWORD '********'") {
			foundMaskedRotate = true
		}
		if tkt.ActionTag == "role.grant_template_applied" && strings.Contains(tkt.SQLText, "GRANT") {
			foundGrantTemplate = true
		}
	}
	if !foundMaskedCreate || !foundMaskedRotate || !foundGrantTemplate {
		t.Fatalf("missing expected redacted/grant ui_role ticket entries (create=%v rotate=%v grant=%v)", foundMaskedCreate, foundMaskedRotate, foundGrantTemplate)
	}

	var leftoverSecrets int
	if err := ts.DB.QueryRow(`SELECT COUNT(1) FROM jobs WHERE server_id = ? AND ephemeral_secret_ciphertext IS NOT NULL`, srv.ID).Scan(&leftoverSecrets); err != nil {
		t.Fatal(err)
	}
	if leftoverSecrets != 0 {
		t.Fatalf("expected 0 leftover ephemeral_secret_ciphertext rows after completion, got %d", leftoverSecrets)
	}

	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/tickets?source=ui_catalog&limit=20", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /tickets?source=ui_catalog = %d: %s", resp.StatusCode, string(body))
	}
	var catTicketsPage biz.TicketListResult
	_ = json.Unmarshal(body, &catTicketsPage)
	if len(catTicketsPage.Tickets) < 1 || catTicketsPage.Tickets[0].ActionTag != "database.create" {
		t.Fatalf("expected ui_catalog database.create ticket, got %+v", catTicketsPage.Tickets)
	}
}

func seedRolesTestSchema(t *testing.T, pg pgTestTarget, dbName string) {
	t.Helper()
	connStr := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", pg.AdminUser, pg.AdminPassword, pg.Host, pg.Port, dbName)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, connStr)
	if err != nil {
		t.Fatalf("connect %s: %v", dbName, err)
	}
	defer conn.Close(ctx)

	_, err = conn.Exec(ctx, `
		CREATE SEQUENCE public.invoices_seq START 100;
		CREATE TABLE public.invoices (
			id bigint PRIMARY KEY DEFAULT nextval('public.invoices_seq'),
			amount integer NOT NULL
		);
	`)
	if err != nil {
		t.Fatalf("seed invoices in %s: %v", dbName, err)
	}
}

func tryDirectRoleConnect(t *testing.T, pg pgTestTarget, dbName, roleName, password string) error {
	t.Helper()
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return err
	}
	cfg.Host = pg.Host
	cfg.Port = uint16(pg.Port)
	cfg.Database = dbName
	cfg.User = roleName
	cfg.Password = password
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	return conn.Close(ctx)
}

func verifyRoleCanReadWriteInvoices(t *testing.T, pg pgTestTarget, dbName, roleName, password string) error {
	t.Helper()
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return err
	}
	cfg.Host = pg.Host
	cfg.Port = uint16(pg.Port)
	cfg.Database = dbName
	cfg.User = roleName
	cfg.Password = password
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)

	var insertedID int64
	if err := conn.QueryRow(ctx, "INSERT INTO public.invoices (amount) VALUES (2500) RETURNING id").Scan(&insertedID); err != nil {
		return err
	}
	if insertedID < 100 {
		return fmt.Errorf("unexpected sequence id %d", insertedID)
	}
	return nil
}

func lockForbiddenIsolation(t *testing.T, pg pgTestTarget, dbName string) {
	t.Helper()
	connStr := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", pg.AdminUser, pg.AdminPassword, pg.Host, pg.Port, dbName)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, connStr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, fmt.Sprintf("REVOKE CONNECT ON DATABASE %s FROM PUBLIC", postgres.QuoteIdentifier(dbName))); err != nil {
		t.Fatal(err)
	}
}

func verifySingleSchemaAppIsolation(
	t *testing.T,
	pg pgTestTarget,
	appDB, forbiddenDB string,
	ownerRole, rwRole, roRole, pass string,
) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// 1. None of the 3 app roles can connect to forbiddenDB
	for _, r := range []string{ownerRole, rwRole, roRole} {
		if err := tryDirectRoleConnect(t, pg, forbiddenDB, r, pass); err == nil {
			t.Fatalf("role %s should NOT be allowed to CONNECT to %s", r, forbiddenDB)
		}
	}

	openAs := func(role string) *pgx.Conn {
		cfg, err := pgx.ParseConfig("")
		if err != nil {
			t.Fatal(err)
		}
		cfg.Host = pg.Host
		cfg.Port = uint16(pg.Port)
		cfg.Database = appDB
		cfg.User = role
		cfg.Password = pass
		c, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			t.Fatalf("connect %s to %s: %v", role, appDB, err)
		}
		return c
	}

	// 2. blog_owner: unqualified CREATE TABLE lands in app_blog via bound search_path, and CANNOT access public.invoices
	ownerConn := openAs(ownerRole)
	defer ownerConn.Close(ctx)

	if _, err := ownerConn.Exec(ctx, `
		CREATE TABLE posts (
			id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			title text NOT NULL
		)
	`); err != nil {
		t.Fatalf("ownerRole CREATE TABLE posts in bound search_path failed: %v", err)
	}
	if _, err := ownerConn.Exec(ctx, `SELECT * FROM public.invoices`); err == nil {
		t.Fatal("ownerRole should NOT be able to read public.invoices in sibling schema")
	}
	if _, err := ownerConn.Exec(ctx, `CREATE TABLE public.hacked (id int)`); err == nil {
		t.Fatal("ownerRole should NOT be able to create tables in sibling public schema")
	}

	// 3. blog_rw: can INSERT & SELECT on `posts` unqualified (via default privileges + bound search_path),
	//    but CANNOT run CREATE/DROP DDL and CANNOT touch `public.invoices`
	rwConn := openAs(rwRole)
	defer rwConn.Close(ctx)

	var postID int64
	if err := rwConn.QueryRow(ctx, `INSERT INTO posts (title) VALUES ('Hello Isolation') RETURNING id`).Scan(&postID); err != nil {
		t.Fatalf("rwRole INSERT INTO posts failed: %v", err)
	}
	if _, err := rwConn.Exec(ctx, `DROP TABLE posts`); err == nil {
		t.Fatal("rwRole should NOT be able to DROP TABLE posts")
	}
	if _, err := rwConn.Exec(ctx, `CREATE TABLE extra_tbl (id int)`); err == nil {
		t.Fatal("rwRole should NOT be able to CREATE TABLE in app_blog")
	}
	if _, err := rwConn.Exec(ctx, `SELECT * FROM public.invoices`); err == nil {
		t.Fatal("rwRole should NOT be able to read public.invoices")
	}

	// 4. blog_ro: can SELECT from `posts` unqualified, CANNOT INSERT and CANNOT touch `public.invoices`
	roConn := openAs(roRole)
	defer roConn.Close(ctx)

	var title string
	if err := roConn.QueryRow(ctx, `SELECT title FROM posts WHERE id = $1`, postID).Scan(&title); err != nil || title != "Hello Isolation" {
		t.Fatalf("roRole SELECT FROM posts = %q, err = %v", title, err)
	}
	if _, err := roConn.Exec(ctx, `INSERT INTO posts (title) VALUES ('forbidden write')`); err == nil {
		t.Fatal("roRole should NOT be able to INSERT INTO posts")
	}
	if _, err := roConn.Exec(ctx, `SELECT * FROM public.invoices`); err == nil {
		t.Fatal("roRole should NOT be able to read public.invoices")
	}
}
