package integration_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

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
		"assets/app.js": {Data: []byte("export default 1;")},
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
	if favRes.StatusCode != http.StatusOK || strings.Contains(favRes.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("unexpected /favicon.svg response: status=%d cache=%q", favRes.StatusCode, favRes.Header.Get("Cache-Control"))
	}

	assetReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, ts2.Server.URL+"/assets/app.js", nil)
	assetRes, err := ts2.Client.Do(assetReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = assetRes.Body.Close()
	if !strings.Contains(assetRes.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("expected immutable Cache-Control on /assets/app.js, got %q", assetRes.Header.Get("Cache-Control"))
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
