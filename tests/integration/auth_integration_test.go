package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
)

type sessionPayload struct {
	Initialized   bool   `json:"initialized"`
	Authenticated bool   `json:"authenticated"`
	Username      string `json:"username"`
}

func decodeSession(t *testing.T, body []byte) sessionPayload {
	t.Helper()
	var state sessionPayload
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode session JSON %q: %v", string(body), err)
	}
	return state
}

func TestAdministratorAuthAndSessionIntegration(t *testing.T) {
	ts := NewTestServer(t, "", nil)

	// 1. Fresh SQLite database reports uninitialized
	resp, body := ts.RequestJSON(http.MethodGet, "/api/v1/session", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /session status = %d", resp.StatusCode)
	}
	if state := decodeSession(t, body); state.Initialized || state.Authenticated {
		t.Fatalf("expected uninitialized state, got %+v", state)
	}

	// 2. Reject password shorter than 8 characters
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/setup", map[string]string{
		"username": "admin",
		"password": "short77",
	}, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("short password status = %d, want 400", resp.StatusCode)
	}

	// 3. Reject cross-origin setup attempt
	foreignReq, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.Server.URL+"/api/v1/setup",
		strings.NewReader(`{"username":"admin","password":"pass8chr"}`))
	foreignReq.Header.Set("Content-Type", "application/json")
	foreignReq.Header.Set("Origin", "https://evil.example")
	foreignResp, err := ts.Client.Do(foreignReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = foreignResp.Body.Close()
	if foreignResp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign origin setup status = %d, want 403", foreignResp.StatusCode)
	}

	// 4. Initialize single administrator with 8-char password; second setup returns 409 Conflict
	setupBody := map[string]string{"username": "admin", "password": "pass8chr"}
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/setup", setupBody, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /setup status = %d, want 201", resp.StatusCode)
	}
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/setup", setupBody, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate POST /setup status = %d, want 409", resp.StatusCode)
	}

	// 5. Invalid credentials return 401
	resp, _ = ts.RequestJSON(http.MethodPost, "/api/v1/session", map[string]string{
		"username": "admin",
		"password": "wrongpassword",
	}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("invalid login status = %d, want 401", resp.StatusCode)
	}

	login := func(password string) *http.Cookie {
		t.Helper()
		res, raw := ts.RequestJSON(http.MethodPost, "/api/v1/session", map[string]string{
			"username": "admin",
			"password": password,
		}, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("login status = %d: %s", res.StatusCode, string(raw))
		}
		cookies := res.Cookies()
		if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode {
			t.Fatalf("unexpected session cookie attributes: %+v", cookies)
		}
		if st := decodeSession(t, raw); !st.Authenticated || st.Username != "admin" {
			t.Fatalf("unexpected login session payload: %+v", st)
		}
		return cookies[0]
	}

	cookie1 := login("pass8chr")
	cookie2 := login("pass8chr")

	// 6. Session restoration via cookie
	resp, body = ts.RequestJSON(http.MethodGet, "/api/v1/session", nil, cookie1)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /session with cookie status = %d", resp.StatusCode)
	}
	if st := decodeSession(t, body); !st.Authenticated || st.Username != "admin" {
		t.Fatalf("session not restored: %+v", st)
	}

	// 7. Origin CSRF validation on authenticated write endpoints
	for _, tc := range []struct {
		name    string
		origins []string
	}{
		{name: "missing Origin"},
		{name: "null Origin", origins: []string{"null"}},
		{name: "foreign Origin", origins: []string{"https://another.example"}},
		{name: "duplicate Origin", origins: []string{ts.Origin, ts.Origin}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodDelete, ts.Server.URL+"/api/v1/session", nil)
			for _, value := range tc.origins {
				req.Header.Add("Origin", value)
			}
			req.AddCookie(cookie1)
			res, doErr := ts.Client.Do(req)
			if doErr != nil {
				t.Fatal(doErr)
			}
			_ = res.Body.Close()
			if res.StatusCode != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", res.StatusCode)
			}
		})
	}

	// 8. Password rotation revokes all active sessions for that administrator
	resp, _ = ts.RequestJSON(http.MethodPut, "/api/v1/account/password", map[string]string{
		"currentPassword": "pass8chr",
		"newPassword":     "new8pass",
	}, cookie1)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("PUT /account/password status = %d, want 204", resp.StatusCode)
	}
	for _, old := range []*http.Cookie{cookie1, cookie2} {
		_, raw := ts.RequestJSON(http.MethodGet, "/api/v1/session", nil, old)
		if st := decodeSession(t, raw); st.Authenticated || !st.Initialized {
			t.Fatalf("expected revoked session after password rotation, got %+v", st)
		}
	}

	// 9. Re-login with rotated password and explicit logout
	activeCookie := login("new8pass")
	resp, _ = ts.RequestJSON(http.MethodDelete, "/api/v1/session", nil, activeCookie)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /session status = %d, want 204", resp.StatusCode)
	}
	_, body = ts.RequestJSON(http.MethodGet, "/api/v1/session", nil, activeCookie)
	if st := decodeSession(t, body); st.Authenticated {
		t.Fatalf("expected unauthenticated after logout, got %+v", st)
	}
}

func TestHealthAndSPAStaticRoutingIntegration(t *testing.T) {
	assets := fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><title>PGOne</title>")},
		"assets/app.js": {Data: []byte("const pgone = true;")},
	}
	ts := NewTestServer(t, "", assets)

	cases := []struct {
		path     string
		wantType string
		status   int
	}{
		{"/healthz", "application/json", http.StatusOK},
		{"/api/v1/session", "application/json", http.StatusOK},
		{"/api/v1/unknown", "application/json", http.StatusNotFound},
		{"/api/missing", "application/json", http.StatusNotFound},
		{"/account", "text/html", http.StatusOK},
		{"/servers/123/databases", "text/html", http.StatusOK},
		{"/assets/nonexistent.js", "application/json", http.StatusNotFound},
		{"/assets/app.js", "text/javascript", http.StatusOK},
	}

	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.Server.URL+tc.path, nil)
			req.Header.Set("Accept", "text/html")
			resp, err := ts.Client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tc.status {
				t.Fatalf("GET %s status = %d, want %d", tc.path, resp.StatusCode, tc.status)
			}
			if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, tc.wantType) {
				t.Fatalf("GET %s Content-Type = %q, want prefix %q", tc.path, ct, tc.wantType)
			}
		})
	}
}
