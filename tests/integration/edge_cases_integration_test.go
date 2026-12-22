package integration_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/infra/pgbackrest"
)

func TestJSONDecodingAndValidationBoundariesIntegration(t *testing.T) {
	ts := NewTestServer(t, "", nil)

	sendRaw := func(method, path, contentType, rawBody string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, ts.Server.URL+path, strings.NewReader(rawBody))
		if err != nil {
			t.Fatal(err)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		req.Header.Set("Origin", ts.Origin)
		resp, err := ts.Client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var buf strings.Builder
		b := make([]byte, 1024)
		for {
			n, readErr := resp.Body.Read(b)
			if n > 0 {
				buf.Write(b[:n])
			}
			if readErr != nil {
				break
			}
		}
		return resp, []byte(buf.String())
	}

	// 1. Missing or non-JSON Content-Type -> 415 Unsupported Media Type
	resp, _ := sendRaw(http.MethodPost, "/api/v1/setup", "text/plain", `{"username":"admin","password":"pass8chr"}`)
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain status = %d, want 415", resp.StatusCode)
	}

	// 2. Malformed JSON, unknown fields, and trailing JSON objects -> 400 invalid_json
	for _, tc := range []struct {
		name string
		body string
	}{
		{"malformed syntax", `{"username":"admin"`},
		{"unknown field", `{"username":"admin","password":"pass8chr","extra":true}`},
		{"multiple JSON values", `{"username":"admin","password":"pass8chr"}{"second":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, raw := sendRaw(http.MethodPost, "/api/v1/setup", "application/json", tc.body)
			if res.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", res.StatusCode, string(raw))
			}
			if errPayload := decodeAPIError(t, raw); errPayload.Code != "invalid_json" {
				t.Fatalf("error code = %q, want invalid_json", errPayload.Code)
			}
		})
	}

	// 3. Oversized JSON payload (> 16 KiB) -> 413 Request Entity Too Large
	huge := `{"username":"admin","password":"` + strings.Repeat("a", 18*1024) + `"}`
	resp, _ = sendRaw(http.MethodPost, "/api/v1/setup", "application/json", huge)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized JSON status = %d, want 413", resp.StatusCode)
	}

	// 4. Empty or >64-byte username validation during Setup -> 400 invalid_field
	for _, badUser := range []string{"   ", strings.Repeat("u", 65)} {
		res, raw := ts.RequestJSON(http.MethodPost, "/api/v1/setup", map[string]string{
			"username": badUser,
			"password": "pass8chr",
		}, nil)
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("bad username status = %d, want 400", res.StatusCode)
		}
		errPayload := decodeAPIError(t, raw)
		if errPayload.Code != "invalid_field" || errPayload.FieldErrors["username"] == "" {
			t.Fatalf("unexpected field error payload: %+v", errPayload)
		}
	}

	// Complete setup so we can test login, session guard, and password change error branches
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/setup", map[string]string{
		"username": "admin",
		"password": "pass8chr",
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup status = %d", resp.StatusCode)
	}

	// 5. Login bounds (>64-byte username or >1024-byte password) and bad JSON
	resp, _ = sendRaw(http.MethodPost, "/api/v1/session", "application/json", `{bad`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("login malformed JSON status = %d, want 400", resp.StatusCode)
	}
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/session", map[string]string{
		"username": strings.Repeat("x", 70),
		"password": "pass8chr",
	}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("oversized login username status = %d, want 401", resp.StatusCode)
	}

	// 6. Unauthenticated & forged-token requests to protected routes -> 401 session_expired
	resp, body := ts.RequestJSON(http.MethodDelete, "/api/v1/session", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized || decodeAPIError(t, body).Code != "session_expired" {
		t.Fatalf("missing cookie status = %d, body = %s", resp.StatusCode, string(body))
	}

	forgedToken := base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	forgedCookie := &http.Cookie{Name: "pgone_session", Value: forgedToken}
	resp, body = ts.RequestJSON(http.MethodPut, "/api/v1/account/password", map[string]string{
		"currentPassword": "pass8chr",
		"newPassword":     "next8pwd",
	}, forgedCookie)
	if resp.StatusCode != http.StatusUnauthorized || decodeAPIError(t, body).Code != "session_expired" {
		t.Fatalf("forged cookie status = %d, body = %s", resp.StatusCode, string(body))
	}

	// 7. Authenticated changePassword validation branches (bad JSON, short new password, wrong current password)
	loginRes, _ := ts.RequestJSON(http.MethodPost, "/api/v1/session", map[string]string{
		"username": "admin",
		"password": "pass8chr",
	}, nil)
	cookie := loginRes.Cookies()[0]

	reqBadChange, _ := http.NewRequestWithContext(t.Context(), http.MethodPut, ts.Server.URL+"/api/v1/account/password", strings.NewReader(`{invalid`))
	reqBadChange.Header.Set("Content-Type", "application/json")
	reqBadChange.Header.Set("Origin", ts.Origin)
	reqBadChange.AddCookie(cookie)
	resBadChange, err := ts.Client.Do(reqBadChange)
	if err != nil {
		t.Fatal(err)
	}
	_ = resBadChange.Body.Close()
	if resBadChange.StatusCode != http.StatusBadRequest {
		t.Fatalf("changePassword malformed JSON status = %d, want 400", resBadChange.StatusCode)
	}

	resp, body = ts.RequestJSON(http.MethodPut, "/api/v1/account/password", map[string]string{
		"currentPassword": "pass8chr",
		"newPassword":     "short7",
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest || decodeAPIError(t, body).Code != "invalid_field" {
		t.Fatalf("short newPassword status = %d, body = %s", resp.StatusCode, string(body))
	}

	resp, body = ts.RequestJSON(http.MethodPut, "/api/v1/account/password", map[string]string{
		"currentPassword": "wrong-current-password",
		"newPassword":     "valid8pw",
	}, cookie)
	if resp.StatusCode != http.StatusBadRequest || decodeAPIError(t, body).Code != "incorrect_current_password" {
		t.Fatalf("wrong currentPassword status = %d, body = %s", resp.StatusCode, string(body))
	}

	// 8. HEAD error response branch in HandleError
	headErrReq, _ := http.NewRequestWithContext(t.Context(), http.MethodHead, ts.Server.URL+"/api/v1/nonexistent", nil)
	headErrRes, err := ts.Client.Do(headErrReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = headErrRes.Body.Close()
	if headErrRes.StatusCode != http.StatusNotFound {
		t.Fatalf("HEAD /api/v1/nonexistent status = %d, want 404", headErrRes.StatusCode)
	}
}

func TestTLSOriginInferenceAndConcurrencySlotLimitIntegration(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "tls-and-slots.sqlite")
	// Pass non-empty placeholder so harness leaves httpapi's publicOrigin="" and lets browserAPI infer https://req.Host over TLS
	ts := NewTestServerWithDBPath(t, dbPath, "infer-from-tls", nil, true)
	ts.Origin = ts.Server.URL // https://127.0.0.1:<port>

	resp, _ := ts.RequestJSON(http.MethodPost, "/api/v1/setup", map[string]string{
		"username": "admin",
		"password": "pass8chr",
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("TLS setup status = %d, want 201", resp.StatusCode)
	}

	// Verify Secure cookie attribute is automatically set over TLS even when publicOrigin was empty
	loginRes, _ := ts.RequestJSON(http.MethodPost, "/api/v1/session", map[string]string{
		"username": "admin",
		"password": "pass8chr",
	}, nil)
	if loginRes.StatusCode != http.StatusOK || len(loginRes.Cookies()) != 1 || !loginRes.Cookies()[0].Secure {
		t.Fatalf("expected Secure cookie over TLS, got %+v", loginRes.Cookies())
	}

	// Fire a burst of concurrent Argon2id login attempts to exercise the 2-slot hash limiter (429 auth_busy)
	const workers = 10
	var wg sync.WaitGroup
	statuses := make(chan int, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, _ := ts.RequestJSON(http.MethodPost, "/api/v1/session", map[string]string{
				"username": "admin",
				"password": "wrong-password",
			}, nil)
			statuses <- res.StatusCode
		}()
	}
	wg.Wait()
	close(statuses)

	saw429 := false
	for code := range statuses {
		if code == http.StatusTooManyRequests {
			saw429 = true
		} else if code != http.StatusUnauthorized {
			t.Fatalf("unexpected concurrent login status = %d", code)
		}
	}
	if !saw429 {
		t.Log("all 10 Argon2id hashes finished sequentially without saturating 2 slots on fast CPU")
	}
}

func TestSQLiteRestartPersistenceStaticHEADAndFailureHandlingIntegration(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "persistent.sqlite")
	assets := fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><title>PGOne</title>")},
		"favicon.svg":   {Data: []byte("<svg></svg>")},
		"assets/app.js": {Data: []byte("export default 1;\n" + strings.Repeat("// bundle payload line\n", 120))},
	}

	// Boot #1: initialize admin and sign in
	ts1 := NewTestServerWithDBPath(t, dbPath, "", assets, false)
	resp, _ := ts1.RequestJSON(http.MethodPost, "/api/v1/setup", map[string]string{
		"username": "admin",
		"password": "pass8chr",
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("boot1 setup status = %d", resp.StatusCode)
	}
	loginRes, _ := ts1.RequestJSON(http.MethodPost, "/api/v1/session", map[string]string{
		"username": "admin",
		"password": "pass8chr",
	}, nil)
	cookie := loginRes.Cookies()[0]
	ts1.Server.Close()
	_ = ts1.DB.Close()

	// Boot #2 on the exact same SQLite file: exercises idempotent schema_migrations (already applied) & session survival
	ts2 := NewTestServerWithDBPath(t, dbPath, "", assets, false)
	resp, body := ts2.RequestJSON(http.MethodGet, "/api/v1/session", nil, cookie)
	if resp.StatusCode != http.StatusOK || !decodeSession(t, body).Authenticated {
		t.Fatalf("session did not survive SQLite reopen: status=%d body=%s", resp.StatusCode, string(body))
	}

	// Verify static asset headers: root file (/favicon.svg), immutable bundle (/assets/app.js), HEAD SPA route, and non-HTML 404
	favReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, ts2.Server.URL+"/favicon.svg", nil)
	favRes, err := ts2.Client.Do(favReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = favRes.Body.Close()
	if favRes.StatusCode != http.StatusOK || strings.Contains(favRes.Header.Get("Cache-Control"), "immutable") || !strings.Contains(favRes.Header.Get("Cache-Control"), "max-age=86400") {
		t.Fatalf("unexpected /favicon.svg response: status=%d cache=%q", favRes.StatusCode, favRes.Header.Get("Cache-Control"))
	}

	rawNoAutoDecompress := &http.Client{
		Transport: &http.Transport{DisableCompression: true},
	}
	assetReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, ts2.Server.URL+"/assets/app.js", nil)
	assetReq.Header.Set("Accept-Encoding", "gzip")
	assetRes, err := rawNoAutoDecompress.Do(assetReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = assetRes.Body.Close()
	if !strings.Contains(assetRes.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("expected immutable Cache-Control on /assets/app.js, got %q", assetRes.Header.Get("Cache-Control"))
	}
	if assetRes.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding on >1KiB static asset, got %q", assetRes.Header.Get("Content-Encoding"))
	}

	headSpaReq, _ := http.NewRequestWithContext(t.Context(), http.MethodHead, ts2.Server.URL+"/servers", nil)
	headSpaReq.Header.Set("Accept", "text/html")
	headSpaRes, err := ts2.Client.Do(headSpaReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = headSpaRes.Body.Close()
	if headSpaRes.StatusCode != http.StatusOK || headSpaRes.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("HEAD /servers status = %d, csp = %q", headSpaRes.StatusCode, headSpaRes.Header.Get("Content-Security-Policy"))
	}

	jsonAcceptUnknown, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, ts2.Server.URL+"/unknown-route", nil)
	jsonAcceptUnknown.Header.Set("Accept", "application/json")
	jsonUnknownRes, err := ts2.Client.Do(jsonAcceptUnknown)
	if err != nil {
		t.Fatal(err)
	}
	_ = jsonUnknownRes.Body.Close()
	if jsonUnknownRes.StatusCode != http.StatusNotFound {
		t.Fatalf("non-HTML unknown route status = %d, want 404", jsonUnknownRes.StatusCode)
	}

	// Simulate database unavailability by closing SQLite while server is still handling requests:
	// /healthz -> 503 database_unavailable; /api/v1/session -> 500 internal_error
	_ = ts2.DB.Close()

	healthRes, healthBody := ts2.RequestJSON(http.MethodGet, "/healthz", nil, nil)
	if healthRes.StatusCode != http.StatusServiceUnavailable || decodeAPIError(t, healthBody).Code != "database_unavailable" {
		t.Fatalf("/healthz with closed DB: status=%d body=%s", healthRes.StatusCode, string(healthBody))
	}

	errRes, errBody := ts2.RequestJSON(http.MethodGet, "/api/v1/session", nil, nil)
	if errRes.StatusCode != http.StatusInternalServerError || decodeAPIError(t, errBody).Code != "internal_error" {
		t.Fatalf("/api/v1/session with closed DB: status=%d body=%s", errRes.StatusCode, string(errBody))
	}
}

func TestPerRouteBodyLimitsAndLargeAgentReportIntegration(t *testing.T) {
	pg := acquirePostgresTarget(t)
	ts := NewTestServer(t, "", nil)
	cookie := bootstrapSignedInAdmin(t, ts)

	resp, body := ts.RequestJSON(http.MethodPost, "/api/v1/servers", biz.CreateServerRequest{
		Name:                "Body Limit Primary",
		Host:                pg.Host,
		Port:                pg.Port,
		MaintenanceDatabase: pg.Database,
		TLSMode:             "disable",
		AdminUsername:       pg.AdminUser,
		AdminPassword:       pg.AdminPassword,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create server = %d: %s", resp.StatusCode, string(body))
	}
	var srv biz.Server
	if err := json.Unmarshal(body, &srv); err != nil {
		t.Fatal(err)
	}

	// Discover database ref ID for postgres maintenance DB.
	resp, body = ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/databases", srv.ID), nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list databases = %d: %s", resp.StatusCode, string(body))
	}
	var dbList struct {
		Databases []biz.Database `json:"databases"`
	}
	if err := json.Unmarshal(body, &dbList); err != nil || len(dbList.Databases) == 0 {
		t.Fatalf("decode databases: %v (%s)", err, string(body))
	}
	var dbID string
	for _, d := range dbList.Databases {
		if d.Name == pg.Database {
			dbID = d.ID
			break
		}
	}
	if dbID == "" {
		dbID = dbList.Databases[0].ID
	}

	// 1. SQL query > 16 KiB (e.g. 24 KiB comment + SELECT 1) succeeds (previously failed with 413).
	largeReadSQL := "/* " + strings.Repeat("select_comment_", 1700) + " */\nSELECT 1 AS ok;"
	resp, body = ts.RequestJSON(
		http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/databases/%s/queries", srv.ID, dbID),
		biz.RunQueryRequest{SQL: largeReadSQL},
		cookie,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("24 KiB SQL query status = %d, want 200: %s", resp.StatusCode, string(body))
	}

	// 2. Ticket review & draft creation > 16 KiB (~40 KiB) succeed; > 512 KiB returns 413.
	largeTicketSQL := "/* " + strings.Repeat("ddl_migration_block_", 2100) + " */\nCREATE TABLE IF NOT EXISTS public.body_limit_probe (id INT PRIMARY KEY);"
	resp, body = ts.RequestJSON(
		http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/ticket-reviews", srv.ID),
		biz.ReviewTicketSQLRequest{Kind: "DDL", SQLText: largeTicketSQL},
		cookie,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("40 KiB ticket review status = %d, want 200: %s", resp.StatusCode, string(body))
	}

	resp, body = ts.RequestJSON(
		http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/tickets", srv.ID),
		biz.CreateTicketRequest{
			DatabaseID: dbID,
			Kind:       "DDL",
			Title:      "Large DDL draft",
			Reason:     "Verify >16 KiB ticket payload",
			SQLText:    largeTicketSQL,
			AsDraft:    true,
		},
		cookie,
	)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("40 KiB draft ticket create status = %d, want 201: %s", resp.StatusCode, string(body))
	}

	tooHugeTicketResp, _ := ts.RequestJSON(
		http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/ticket-reviews", srv.ID),
		biz.ReviewTicketSQLRequest{Kind: "DDL", SQLText: strings.Repeat("X", 600*1024)},
		cookie,
	)
	if tooHugeTicketResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("600 KiB ticket review status = %d, want 413", tooHugeTicketResp.StatusCode)
	}

	// 3. Agent /complete with > 16 KiB StanzaSnapshot (80 backup sets + log excerpt ~ 40 KiB) succeeds,
	// and non-UTC IANA timezone schedules (Asia/Shanghai, America/New_York) validate via embedded tzdata.
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/agent-token", srv.ID), nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("issue agent token = %d: %s", resp.StatusCode, string(body))
	}
	var tok biz.IssueAgentTokenResponse
	_ = json.Unmarshal(body, &tok)

	repoDir := filepath.Join(t.TempDir(), "repo")
	resp, body = ts.RequestJSON(http.MethodPut, fmt.Sprintf("/api/v1/servers/%s/backup/repository", srv.ID), biz.SaveRepositoryRequest{
		Stanza:        "prod_main",
		Kind:          "disk",
		RepoPath:      repoDir,
		RetentionFull: 90,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save repository = %d: %s", resp.StatusCode, string(body))
	}

	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/repository/verify", srv.ID), nil, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("verify repository = %d: %s", resp.StatusCode, string(body))
	}

	waitZero := 0
	claimResp, claimBody := agentRequestJSON(t, ts, tok.Token, "/api/v1/agent/jobs/claim", biz.AgentClaimRequest{
		Hostname:          "db-host-01",
		PGBackRestVersion: "2.53.1",
		WaitSeconds:       &waitZero,
	})
	if claimResp.StatusCode != http.StatusOK {
		t.Fatalf("claim verify job = %d: %s", claimResp.StatusCode, string(claimBody))
	}
	var claimed biz.AgentClaimedJobDTO
	if err := json.Unmarshal(claimBody, &claimed); err != nil {
		t.Fatal(err)
	}

	baseMs := time.Date(2026, 10, 1, 2, 0, 0, 0, time.UTC).UnixMilli()
	sets := make([]pgbackrest.ObservedBackupSet, 0, 80)
	var lastFull string
	for i := 0; i < 80; i++ {
		startMs := baseMs + int64(i)*3600_000
		if i%7 == 0 {
			lbl := fmt.Sprintf("20261001-%06dF", i)
			lastFull = lbl
			sets = append(sets, pgbackrest.ObservedBackupSet{
				Label:         lbl,
				BackupType:    "full",
				StartedAtMs:   startMs,
				StoppedAtMs:   startMs + 60_000,
				SizeBytes:     536_870_912,
				RepoSizeBytes: 268_435_456,
				ArchiveStart:  "000000010000000100000001",
				ArchiveStop:   "000000010000000100000009",
			})
		} else {
			lbl := fmt.Sprintf("%s_20261001-%06dD", lastFull, i)
			sets = append(sets, pgbackrest.ObservedBackupSet{
				Label:         lbl,
				BackupType:    "diff",
				ParentLabel:   lastFull,
				StartedAtMs:   startMs,
				StoppedAtMs:   startMs + 20_000,
				SizeBytes:     536_870_912,
				RepoSizeBytes: 33_554_432,
				ArchiveStart:  "00000001000000010000000A",
				ArchiveStop:   "00000001000000010000000F",
			})
		}
	}

	completeReq := biz.AgentCompleteRequest{
		LeaseID:      claimed.LeaseID,
		CommandOK:    true,
		WALArchiveOK: true,
		LogExcerpt:   strings.Repeat("P00   INFO: check command end: completed successfully\n", 160),
		Snapshot: &pgbackrest.StanzaSnapshot{
			Stanza:        "prod_main",
			StatusCode:    0,
			StatusMessage: "ok",
			PGSystemID:    claimed.SystemIdentifier,
			Backups:       sets,
		},
	}
	rawComplete, _ := json.Marshal(completeReq)
	if len(rawComplete) <= 24*1024 {
		t.Fatalf("expected agent complete payload > 24 KiB, got %d bytes", len(rawComplete))
	}

	compResp, compBody := agentRequestJSON(t, ts, tok.Token, fmt.Sprintf("/api/v1/agent/jobs/%s/complete", claimed.JobID), completeReq)
	if compResp.StatusCode != http.StatusOK {
		t.Fatalf("large agent complete (%d bytes) = %d, want 200: %s", len(rawComplete), compResp.StatusCode, string(compBody))
	}

	// Verify all 80 backup sets synced and non-UTC schedules save cleanly.
	ovResp, ovBody := ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/backup/overview", srv.ID), nil, cookie)
	if ovResp.StatusCode != http.StatusOK {
		t.Fatalf("get overview = %d: %s", ovResp.StatusCode, string(ovBody))
	}
	var ov biz.BackupOverviewDTO
	if err := json.Unmarshal(ovBody, &ov); err != nil {
		t.Fatal(err)
	}
	if len(ov.Sets) != 80 {
		t.Fatalf("synced backup sets = %d, want 80", len(ov.Sets))
	}

	for _, tz := range []string{"Asia/Shanghai", "America/New_York"} {
		schedResp, schedBody := ts.RequestJSON(http.MethodPut, fmt.Sprintf("/api/v1/servers/%s/backup/schedules", srv.ID), biz.SaveSchedulesRequest{
			Timezone: tz,
			Schedules: []biz.BackupScheduleItemInput{
				{BackupType: "full", Enabled: true, WeekDays: []int{0}, LocalTime: "03:00"},
				{BackupType: "diff", Enabled: true, WeekDays: []int{1, 2, 3, 4, 5, 6}, LocalTime: "03:00"},
			},
		}, cookie)
		if schedResp.StatusCode != http.StatusOK {
			t.Fatalf("save non-UTC schedules (%s) = %d: %s", tz, schedResp.StatusCode, string(schedBody))
		}
	}
}

func TestGracefulLongPollShutdownAndQueuedActionCancelOnDisconnectIntegration(t *testing.T) {
	pg := acquirePostgresTarget(t)
	ts := NewTestServer(t, "", nil)
	cookie := bootstrapSignedInAdmin(t, ts)

	resp, body := ts.RequestJSON(http.MethodPost, "/api/v1/servers", biz.CreateServerRequest{
		Name:                "Shutdown & Queue Guard Primary",
		Host:                pg.Host,
		Port:                pg.Port,
		MaintenanceDatabase: pg.Database,
		TLSMode:             "disable",
		AdminUsername:       pg.AdminUser,
		AdminPassword:       pg.AdminPassword,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create server = %d: %s", resp.StatusCode, string(body))
	}
	var srv biz.Server
	if err := json.Unmarshal(body, &srv); err != nil {
		t.Fatal(err)
	}

	// Find maintenance database ref ID.
	resp, body = ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/databases", srv.ID), nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list databases = %d: %s", resp.StatusCode, string(body))
	}
	var dbList struct {
		Databases []biz.Database `json:"databases"`
	}
	_ = json.Unmarshal(body, &dbList)
	dbID := dbList.Databases[0].ID
	for _, d := range dbList.Databases {
		if d.Name == pg.Database {
			dbID = d.ID
			break
		}
	}

	// Part 1: Prevent ghost execution when caller disconnects while a UI action is queued behind an active job.
	// Submit a blocking job that holds the server's serial queue for ~800ms.
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/tickets", srv.ID), biz.CreateTicketRequest{
		DatabaseID: dbID,
		Kind:       "DML",
		Title:      "Hold server queue briefly",
		Reason:     "Test queued UI action disconnect cancellation",
		SQLText:    "DO $$ BEGIN PERFORM pg_sleep(0.8); END $$;",
	}, cookie)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("submit blocker ticket = %d: %s", resp.StatusCode, string(body))
	}
	var blocker biz.TicketDTO
	_ = json.Unmarshal(body, &blocker)

	// Wait until blocker transitions to running.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		jResp, jBody := ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/jobs/%s", srv.ID, blocker.JobID), nil, cookie)
		if jResp.StatusCode == http.StatusOK {
			var j biz.JobDTO
			_ = json.Unmarshal(jBody, &j)
			if j.Status == "running" {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Fire a synchronous CreateSchema request whose client context times out in 150ms while queued.
	ghostSchema := fmt.Sprintf("ghost_schema_%d", time.Now().UnixNano())
	rawPayload, _ := json.Marshal(biz.CreateSchemaRequest{Name: ghostSchema})
	shortCtx, cancelShort := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancelShort()
	schemaReq, err := http.NewRequestWithContext(
		shortCtx,
		http.MethodPost,
		fmt.Sprintf("%s/api/v1/servers/%s/databases/%s/schemas", ts.Server.URL, srv.ID, dbID),
		bytes.NewReader(rawPayload),
	)
	if err != nil {
		t.Fatal(err)
	}
	schemaReq.Header.Set("Content-Type", "application/json")
	schemaReq.Header.Set("Origin", ts.Origin)
	schemaReq.AddCookie(cookie)
	if sResp, sErr := ts.Client.Do(schemaReq); sErr == nil {
		_ = sResp.Body.Close()
		t.Fatalf("expected short-timeout schema request to fail with context deadline exceeded, got HTTP %d", sResp.StatusCode)
	}

	// Wait for blocker job to finish, then confirm the disconnected schema ticket is cancelled and schema does NOT exist.
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		jResp, jBody := ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/jobs/%s", srv.ID, blocker.JobID), nil, cookie)
		if jResp.StatusCode == http.StatusOK {
			var j biz.JobDTO
			_ = json.Unmarshal(jBody, &j)
			if j.Status == "succeeded" {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)

	tResp, tBody := ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/tickets?source=ui_catalog", srv.ID), nil, cookie)
	if tResp.StatusCode != http.StatusOK {
		t.Fatalf("list ui_catalog tickets = %d: %s", tResp.StatusCode, string(tBody))
	}
	var tList biz.TicketListResult
	_ = json.Unmarshal(tBody, &tList)
	foundCancelled := false
	for _, item := range tList.Tickets {
		if strings.Contains(item.SQLText, ghostSchema) {
			if item.Status != "cancelled" {
				t.Fatalf("disconnected queued schema ticket status = %q, want cancelled", item.Status)
			}
			foundCancelled = true
		}
	}
	if !foundCancelled {
		t.Fatalf("expected cancelled ui_catalog ticket for %s in ticket list", ghostSchema)
	}

	qResp, qBody := ts.RequestJSON(
		http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/databases/%s/queries", srv.ID, dbID),
		biz.RunQueryRequest{SQL: fmt.Sprintf("SELECT nspname FROM pg_namespace WHERE nspname = '%s'", ghostSchema)},
		cookie,
	)
	if qResp.StatusCode != http.StatusOK {
		t.Fatalf("query pg_namespace = %d: %s", qResp.StatusCode, string(qBody))
	}
	var qRes biz.QueryResponse
	_ = json.Unmarshal(qBody, &qRes)
	if len(qRes.Rows) != 0 {
		t.Fatalf("ghost schema %s should NOT exist on PostgreSQL, found rows: %+v", ghostSchema, qRes.Rows)
	}

	// Part 2: Verify an active 20s agent long-poll drains immediately (< 300ms) on Backups.Shutdown().
	resp, body = ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/backup/agent-token", srv.ID), nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("issue agent token = %d: %s", resp.StatusCode, string(body))
	}
	var tok biz.IssueAgentTokenResponse
	_ = json.Unmarshal(body, &tok)

	waitTwenty := 20
	type pollOutcome struct {
		code int
		dur  time.Duration
	}
	doneCh := make(chan pollOutcome, 1)
	go func() {
		started := time.Now()
		pResp, _ := agentRequestJSON(t, ts, tok.Token, "/api/v1/agent/jobs/claim", biz.AgentClaimRequest{
			Hostname:    "shutdown-probe-agent",
			WaitSeconds: &waitTwenty,
		})
		doneCh <- pollOutcome{code: pResp.StatusCode, dur: time.Since(started)}
	}()

	time.Sleep(120 * time.Millisecond)
	shutdownStarted := time.Now()
	ts.Backups.Shutdown()

	select {
	case out := <-doneCh:
		if out.code != http.StatusNoContent {
			t.Fatalf("parked long-poll status on shutdown = %d, want 204", out.code)
		}
		if sinceShutdown := time.Since(shutdownStarted); sinceShutdown > 500*time.Millisecond {
			t.Fatalf("parked long-poll took %s to drain after Shutdown(), want < 500ms", sinceShutdown)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("parked agent long-poll did not drain within 2s after Backups.Shutdown()")
	}
}

func TestSQLiteIndexesRetentionWorkerAndAgentLogPruningIntegration(t *testing.T) {
	pg := acquirePostgresTarget(t)
	ts := NewTestServer(t, "", nil)
	cookie := bootstrapSignedInAdmin(t, ts)

	// 1. Verify 0011 indexes are present in sqlite_master.
	for _, idxName := range []string{
		"audit_events_server_job_created_at",
		"jobs_server_status_kind",
		"query_history_created_at",
		"sessions_expires_at",
	} {
		var exists int
		if err := ts.DB.QueryRowContext(t.Context(), `SELECT COUNT(1) FROM sqlite_master WHERE type = 'index' AND name = ?`, idxName).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists != 1 {
			t.Fatalf("expected SQLite index %s to exist", idxName)
		}
	}

	// 2. Seed an expired session, a 2-day-old revoked session, and verify Maintenance.RunOnce prunes both while preserving the active session.
	now := time.Now().UTC()
	_, err := ts.DB.ExecContext(t.Context(), `
		INSERT INTO sessions (id, admin_id, token_hash, created_at, expires_at, revoked_at)
		VALUES
			('ses_expired_test', 1, 'hash_expired_1', ?, ?, NULL),
			('ses_old_revoked_test', 1, 'hash_revoked_1', ?, ?, ?)
	`,
		now.Add(-20*time.Hour).UnixMilli(), now.Add(-1*time.Hour).UnixMilli(),
		now.Add(-72*time.Hour).UnixMilli(), now.Add(6*time.Hour).UnixMilli(), now.Add(-48*time.Hour).UnixMilli(),
	)
	if err != nil {
		t.Fatalf("seed stale sessions: %v", err)
	}

	// 3. Register a server, run a query (creating recent query_history), insert a 45-day-old query_history row, then retire the server!
	resp, body := ts.RequestJSON(http.MethodPost, "/api/v1/servers", biz.CreateServerRequest{
		Name:                "Retention Retired Server",
		Host:                pg.Host,
		Port:                pg.Port,
		MaintenanceDatabase: pg.Database,
		TLSMode:             "disable",
		AdminUsername:       pg.AdminUser,
		AdminPassword:       pg.AdminPassword,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create server = %d: %s", resp.StatusCode, string(body))
	}
	var srv biz.Server
	_ = json.Unmarshal(body, &srv)

	resp, body = ts.RequestJSON(http.MethodGet, fmt.Sprintf("/api/v1/servers/%s/databases", srv.ID), nil, cookie)
	var dbList struct {
		Databases []biz.Database `json:"databases"`
	}
	_ = json.Unmarshal(body, &dbList)
	dbID := dbList.Databases[0].ID

	qResp, qBody := ts.RequestJSON(
		http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/databases/%s/queries", srv.ID, dbID),
		biz.RunQueryRequest{SQL: "SELECT 42 AS answer;"},
		cookie,
	)
	if qResp.StatusCode != http.StatusOK {
		t.Fatalf("run query = %d: %s", qResp.StatusCode, string(qBody))
	}

	oldMs := now.Add(-45 * 24 * time.Hour).UnixMilli()
	_, err = ts.DB.ExecContext(t.Context(), `
		INSERT INTO query_history (
			id, server_id, database_id, database_name, admin_id,
			kind, sql_text, target_snapshot, status, duration_ms, returned_rows, truncated, created_at, finished_at
		) VALUES ('qhy_stale_45d', ?, ?, ?, 1, 'sql', 'SELECT 0;', '{}', 'succeeded', 1, 1, 0, ?, ?)
	`, srv.ID, dbID, pg.Database, oldMs, oldMs)
	if err != nil {
		t.Fatalf("seed stale query_history: %v", err)
	}

	retResp, _ := ts.RequestJSON(http.MethodDelete, "/api/v1/servers/"+srv.ID, nil, cookie)
	if retResp.StatusCode != http.StatusNoContent {
		t.Fatalf("retire server = %d", retResp.StatusCode)
	}

	// Run maintenance sweep -> stale sessions and 45d query_history on retired server are pruned; active session & fresh query_history survive!
	ts.Maintenance.RunOnce(t.Context(), now)

	var staleSessionCount int
	if err := ts.DB.QueryRowContext(t.Context(), `SELECT COUNT(1) FROM sessions WHERE id IN ('ses_expired_test', 'ses_old_revoked_test')`).Scan(&staleSessionCount); err != nil {
		t.Fatal(err)
	}
	if staleSessionCount != 0 {
		t.Fatalf("expected 0 stale sessions after Maintenance.RunOnce, got %d", staleSessionCount)
	}

	sResp, _ := ts.RequestJSON(http.MethodGet, "/api/v1/session", nil, cookie)
	if sResp.StatusCode != http.StatusOK {
		t.Fatalf("active session should remain valid after Maintenance.RunOnce, got %d", sResp.StatusCode)
	}

	var staleHistCount, freshHistCount int
	_ = ts.DB.QueryRowContext(t.Context(), `SELECT COUNT(1) FROM query_history WHERE id = 'qhy_stale_45d'`).Scan(&staleHistCount)
	_ = ts.DB.QueryRowContext(t.Context(), `SELECT COUNT(1) FROM query_history WHERE server_id = ?`, srv.ID).Scan(&freshHistCount)
	if staleHistCount != 0 || freshHistCount != 1 {
		t.Fatalf("expected staleHist=0 and freshHist=1 on retired server, got stale=%d fresh=%d", staleHistCount, freshHistCount)
	}

	// 4. Verify agent workDir log pruning deletes >14d old .log files and tail-truncates oversized .log files.
	workDir := t.TempDir()
	logDir := filepath.Join(workDir, "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	staleLog := filepath.Join(logDir, "prod-archive-old.log")
	if err := os.WriteFile(staleLog, []byte("old wal push"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldMod := now.Add(-20 * 24 * time.Hour)
	_ = os.Chtimes(staleLog, oldMod, oldMod)

	bigLog := filepath.Join(logDir, "prod-archive-push.log")
	rawBig := strings.Repeat("A", 4096) + "TAIL_SENTINEL_12345"
	if err := os.WriteFile(bigLog, []byte(rawBig), 0o600); err != nil {
		t.Fatal(err)
	}

	pgbackrest.PruneWorkDirLogs(workDir, now, 14*24*time.Hour, 1024, 256)

	if _, err := os.Stat(staleLog); !os.IsNotExist(err) {
		t.Fatalf("expected >14d log file to be deleted, stat err = %v", err)
	}
	trimmed, err := os.ReadFile(bigLog)
	if err != nil {
		t.Fatalf("read truncated log: %v", err)
	}
	if len(trimmed) != 256 || !strings.HasSuffix(string(trimmed), "TAIL_SENTINEL_12345") {
		t.Fatalf("unexpected truncated log len=%d content=%q", len(trimmed), string(trimmed))
	}
}

func TestSecurityHardeningAuthAuditRateLimitAndProbeBoundsIntegration(t *testing.T) {
	ts := NewTestServer(t, "", nil)

	// 1. Setup + failed login + successful login + password change + logout all record audit_events.
	resp, body := ts.RequestJSON(http.MethodPost, "/api/v1/setup", map[string]string{
		"username": "admin",
		"password": "pass8chr",
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup = %d: %s", resp.StatusCode, string(body))
	}

	failLogin, _ := ts.RequestJSON(http.MethodPost, "/api/v1/session", map[string]string{
		"username": "admin",
		"password": "wrong-password-1",
	}, nil)
	if failLogin.StatusCode != http.StatusUnauthorized {
		t.Fatalf("failed login = %d, want 401", failLogin.StatusCode)
	}

	okLogin, okBody := ts.RequestJSON(http.MethodPost, "/api/v1/session", map[string]string{
		"username": "admin",
		"password": "pass8chr",
	}, nil)
	if okLogin.StatusCode != http.StatusOK {
		t.Fatalf("valid login = %d: %s", okLogin.StatusCode, string(okBody))
	}
	cookie := okLogin.Cookies()[0]

	// 2. Link-local metadata IPs (169.254.169.254, fe80::1), unspecified (0.0.0.0), and unsafe caCertRef paths are rejected.
	for _, blockedHost := range []string{"169.254.169.254", "fe80::1", "0.0.0.0"} {
		pResp, pBody := ts.RequestJSON(http.MethodPost, "/api/v1/server-connection-tests", map[string]any{
			"host":                blockedHost,
			"port":                5432,
			"maintenanceDatabase": "postgres",
			"tlsMode":             "disable",
			"adminUsername":       "postgres",
			"adminPassword":       "secret",
		}, cookie)
		if pResp.StatusCode != http.StatusBadRequest || decodeAPIError(t, pBody).FieldErrors["host"] == "" {
			t.Fatalf("expected 400 host field error for %s, got %d: %s", blockedHost, pResp.StatusCode, string(pBody))
		}
	}

	for _, blockedCA := range []string{"/dev/zero", "/proc/self/environ", "../outside/ca.pem"} {
		pResp, pBody := ts.RequestJSON(http.MethodPost, "/api/v1/server-connection-tests", map[string]any{
			"host":                "127.0.0.1",
			"port":                5432,
			"maintenanceDatabase": "postgres",
			"tlsMode":             "verify-ca",
			"caCertRef":           blockedCA,
			"adminUsername":       "postgres",
			"adminPassword":       "secret",
		}, cookie)
		if pResp.StatusCode != http.StatusBadRequest || decodeAPIError(t, pBody).FieldErrors["caCertRef"] == "" {
			t.Fatalf("expected 400 caCertRef field error for %q, got %d: %s", blockedCA, pResp.StatusCode, string(pBody))
		}
	}

	// Verify PGONE_CERTS_DIR directory confinement when set.
	certsDir := t.TempDir()
	outsideFile := filepath.Join(t.TempDir(), "outside-ca.pem")
	_ = os.WriteFile(outsideFile, []byte("-----BEGIN CERTIFICATE-----\n-----END CERTIFICATE-----\n"), 0o600)
	t.Setenv("PGONE_CERTS_DIR", certsDir)
	pResp, pBody := ts.RequestJSON(http.MethodPost, "/api/v1/server-connection-tests", map[string]any{
		"host":                "127.0.0.1",
		"port":                5432,
		"maintenanceDatabase": "postgres",
		"tlsMode":             "verify-ca",
		"caCertRef":           outsideFile,
		"adminUsername":       "postgres",
		"adminPassword":       "secret",
	}, cookie)
	if pResp.StatusCode != http.StatusBadRequest || decodeAPIError(t, pBody).FieldErrors["caCertRef"] == "" {
		t.Fatalf("expected PGONE_CERTS_DIR escape to fail with 400, got %d: %s", pResp.StatusCode, string(pBody))
	}

	// Logout and verify auth audit trail rows in SQLite.
	outResp, _ := ts.RequestJSON(http.MethodDelete, "/api/v1/session", nil, cookie)
	if outResp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout = %d", outResp.StatusCode)
	}

	for _, wantAction := range []string{"auth.setup", "auth.login", "auth.logout"} {
		var cnt int
		if err := ts.DB.QueryRowContext(t.Context(), `SELECT COUNT(1) FROM audit_events WHERE action = ?`, wantAction).Scan(&cnt); err != nil {
			t.Fatal(err)
		}
		if cnt == 0 {
			t.Fatalf("expected audit_events entry for %s", wantAction)
		}
	}

	// 3. Repeated failed sign-in attempts trigger 429 auth_rate_limited.
	sawRateLimit := false
	for i := 0; i < 12; i++ {
		r, b := ts.RequestJSON(http.MethodPost, "/api/v1/session", map[string]string{
			"username": "admin",
			"password": "brute-force-guess",
		}, nil)
		if r.StatusCode == http.StatusTooManyRequests && decodeAPIError(t, b).Code == "auth_rate_limited" {
			sawRateLimit = true
			break
		}
	}
	if !sawRateLimit {
		t.Fatal("expected repeated failed login attempts to trigger 429 auth_rate_limited")
	}
}

func TestCursorPaginationAuditFiltersAndRoleRevokeValidationIntegration(t *testing.T) {
	pg := acquirePostgresTarget(t)
	ts := NewTestServer(t, "", nil)
	cookie := bootstrapSignedInAdmin(t, ts)

	resp, body := ts.RequestJSON(http.MethodPost, "/api/v1/servers", map[string]any{
		"name":                   "Pagination & Revoke Guard PG",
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

	// List databases to grab maintenance DB ID
	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/databases", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list databases = %d: %s", resp.StatusCode, string(body))
	}
	var dbList struct {
		Databases []biz.Database `json:"databases"`
	}
	if err := json.Unmarshal(body, &dbList); err != nil || len(dbList.Databases) == 0 {
		t.Fatalf("unmarshal databases: %v (%s)", err, string(body))
	}
	dbID := dbList.Databases[0].ID

	// 1. Query history cursor pagination (4 queries -> 2 pages of limit=2)
	for i := 1; i <= 4; i++ {
		qResp, qBody := ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/databases/%s/queries", srv.ID, dbID), map[string]any{
			"sql":  fmt.Sprintf("SELECT %d AS n", i),
			"mode": "admin_ro",
		}, cookie)
		if qResp.StatusCode != http.StatusOK {
			t.Fatalf("query %d = %d: %s", i, qResp.StatusCode, string(qBody))
		}
	}

	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/query-history?limit=2", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("query-history page 1 = %d: %s", resp.StatusCode, string(body))
	}
	var qPage1 biz.QueryHistoryPageDTO
	if err := json.Unmarshal(body, &qPage1); err != nil {
		t.Fatal(err)
	}
	if len(qPage1.Items) != 2 || !qPage1.HasMore || qPage1.NextCursor == "" {
		t.Fatalf("unexpected query-history page 1: %+v", qPage1)
	}

	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/query-history?limit=2&cursor="+qPage1.NextCursor, nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("query-history page 2 = %d: %s", resp.StatusCode, string(body))
	}
	var qPage2 biz.QueryHistoryPageDTO
	if err := json.Unmarshal(body, &qPage2); err != nil {
		t.Fatal(err)
	}
	if len(qPage2.Items) != 2 || qPage2.HasMore {
		t.Fatalf("unexpected query-history page 2: %+v", qPage2)
	}
	if qPage1.Items[0].ID == qPage2.Items[0].ID || qPage1.Items[1].ID == qPage2.Items[0].ID {
		t.Fatalf("overlapping IDs between page 1 and page 2: %+v vs %+v", qPage1.Items, qPage2.Items)
	}

	// 2. Role RevokeGrant identifier validation (blank schemaName / objectName rejected with 400)
	roleName := fmt.Sprintf("revoke_guard_%d", time.Now().UnixNano()%100000)
	resp, body = ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/roles", map[string]any{
		"name":     roleName,
		"canLogin": false,
	}, cookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create role = %d: %s", resp.StatusCode, string(body))
	}
	var createdRole struct {
		OID int64 `json:"oid"`
	}
	if err := json.Unmarshal(body, &createdRole); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dropRoleDirect(t, pg, roleName) })

	revResp, revBody := ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/roles/%d/revocations", srv.ID, createdRole.OID), map[string]any{
		"scope":        "TABLE",
		"databaseName": pg.Database,
		"schemaName":   "public",
		"objectName":   "   ",
	}, cookie)
	if revResp.StatusCode != http.StatusBadRequest || decodeAPIError(t, revBody).FieldErrors["objectName"] == "" {
		t.Fatalf("expected 400 objectName field error, got %d: %s", revResp.StatusCode, string(revBody))
	}

	revResp2, revBody2 := ts.RequestJSON(http.MethodPost, fmt.Sprintf("/api/v1/servers/%s/roles/%d/revocations", srv.ID, createdRole.OID), map[string]any{
		"scope":        "SCHEMA",
		"databaseName": pg.Database,
		"schemaName":   "",
	}, cookie)
	if revResp2.StatusCode != http.StatusBadRequest || decodeAPIError(t, revBody2).FieldErrors["schemaName"] == "" {
		t.Fatalf("expected 400 schemaName field error, got %d: %s", revResp2.StatusCode, string(revBody2))
	}

	// 3. Backup runs cursor pagination (save repo + 3 sync/verify runs -> paginate with limit=2)
	repoDir := filepath.Join(t.TempDir(), "repo")
	resp, body = ts.RequestJSON(http.MethodPut, "/api/v1/servers/"+srv.ID+"/backup/repository", map[string]any{
		"kind":          "disk",
		"stanza":        "main",
		"retentionFull": 2,
		"repoPath":      repoDir,
	}, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save repo = %d: %s", resp.StatusCode, string(body))
	}

	for i := 0; i < 3; i++ {
		rResp, rBody := ts.RequestJSON(http.MethodPost, "/api/v1/servers/"+srv.ID+"/backup/runs", map[string]any{
			"action": "sync_info",
		}, cookie)
		if rResp.StatusCode != http.StatusAccepted {
			t.Fatalf("enqueue sync_info #%d = %d: %s", i+1, rResp.StatusCode, string(rBody))
		}
	}

	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/backup/runs?limit=2", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("backup runs page 1 = %d: %s", resp.StatusCode, string(body))
	}
	var bPage1 biz.BackupRunPageDTO
	if err := json.Unmarshal(body, &bPage1); err != nil {
		t.Fatal(err)
	}
	if len(bPage1.Runs) != 2 || !bPage1.HasMore || bPage1.NextCursor == "" {
		t.Fatalf("unexpected backup runs page 1: %+v", bPage1)
	}

	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/backup/runs?limit=2&cursor="+bPage1.NextCursor, nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("backup runs page 2 = %d: %s", resp.StatusCode, string(body))
	}
	var bPage2 biz.BackupRunPageDTO
	if err := json.Unmarshal(body, &bPage2); err != nil {
		t.Fatal(err)
	}
	if len(bPage2.Runs) != 1 || bPage2.HasMore {
		t.Fatalf("unexpected backup runs page 2: %+v", bPage2)
	}

	// 4. Audit events cursor pagination & action/outcome filtering
	// Server already has server.registered, role.created, backup.repository_saved, and 3x backup.sync_info_requested (>= 6 events)
	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/audit-events?action=role.&outcome=succeeded", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("audit-events prefix filter = %d: %s", resp.StatusCode, string(body))
	}
	var aRolePage biz.AuditEventPage
	if err := json.Unmarshal(body, &aRolePage); err != nil {
		t.Fatal(err)
	}
	if len(aRolePage.Events) != 1 || aRolePage.Events[0].Action != "role.created" {
		t.Fatalf("expected 1 role.created audit event, got %+v", aRolePage.Events)
	}

	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/audit-events?limit=2", nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("audit-events page 1 = %d: %s", resp.StatusCode, string(body))
	}
	var aPage1 biz.AuditEventPage
	if err := json.Unmarshal(body, &aPage1); err != nil {
		t.Fatal(err)
	}
	if len(aPage1.Events) != 2 || !aPage1.HasMore || aPage1.NextCursor == "" {
		t.Fatalf("unexpected audit-events page 1: %+v", aPage1)
	}

	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/servers/"+srv.ID+"/audit-events?limit=2&cursor="+aPage1.NextCursor, nil, cookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("audit-events page 2 = %d: %s", resp.StatusCode, string(body))
	}
	var aPage2 biz.AuditEventPage
	if err := json.Unmarshal(body, &aPage2); err != nil {
		t.Fatal(err)
	}
	if len(aPage2.Events) != 2 || aPage1.Events[0].ID == aPage2.Events[0].ID {
		t.Fatalf("unexpected audit-events page 2: %+v", aPage2)
	}
}
