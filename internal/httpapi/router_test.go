package httpapi_test

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/data"
	"github.com/hstarorg/pg-one/internal/httpapi"
)

func TestAdministratorLifecycle(t *testing.T) {
	const origin = "https://pg-one.example"
	handler := newTestApp(t, origin, nil)
	type sessionState struct {
		Initialized   bool   `json:"initialized"`
		Authenticated bool   `json:"authenticated"`
		Username      string `json:"username"`
	}
	session := func(response *httptest.ResponseRecorder) sessionState {
		t.Helper()
		var payload sessionState
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload
	}
	send := func(method, path, body string, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		return assertStatus(t, handler, req, want)
	}

	if state := session(send("GET", "/api/v1/session", "", nil, 200)); state.Initialized {
		t.Fatal("new installation is marked as initialized")
	}
	send("POST", "/api/v1/setup", `{"username":"admin","password":"short77"}`, nil, http.StatusBadRequest)
	setup := `{"username":"admin","password":"pass8chr"}`
	foreignSetup := httptest.NewRequest("POST", "/api/v1/setup", strings.NewReader(setup))
	foreignSetup.Header.Set("Content-Type", "application/json")
	foreignSetup.Header.Set("Origin", "https://another.example")
	assertStatus(t, handler, foreignSetup, http.StatusForbidden)
	send("POST", "/api/v1/setup", setup, nil, 201)
	send("POST", "/api/v1/setup", setup, nil, 409)
	send("POST", "/api/v1/session", `{"username":"admin","password":"invalid"}`, nil, 401)

	login := func(password string) *http.Cookie {
		t.Helper()
		response := send("POST", "/api/v1/session", `{"username":"admin","password":"`+password+`"}`, nil, 200)
		cookies := response.Result().Cookies()
		if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode {
			t.Fatal("login did not issue a secure session cookie")
		}
		state := session(response)
		if !state.Authenticated || state.Username != "admin" {
			t.Fatal("login did not return administrator session state")
		}
		return cookies[0]
	}
	cookie := login("pass8chr")
	secondCookie := login("pass8chr")
	reloaded := session(send("GET", "/api/v1/session", "", cookie, 200))
	if !reloaded.Authenticated || reloaded.Username != "admin" {
		t.Fatal("session was not restored on page reload")
	}
	for _, tc := range []struct {
		name    string
		origins []string
	}{
		{name: "missing Origin"},
		{name: "null Origin", origins: []string{"null"}},
		{name: "foreign Origin", origins: []string{"https://another.example"}},
		{name: "duplicate Origin", origins: []string{origin, origin}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("DELETE", "/api/v1/session", nil)
			for _, value := range tc.origins {
				req.Header.Add("Origin", value)
			}
			req.AddCookie(cookie)
			assertStatus(t, handler, req, http.StatusForbidden)
		})
	}

	send("PUT", "/api/v1/account/password",
		`{"currentPassword":"pass8chr","newPassword":"new8pass"}`, cookie, 204)
	for _, oldCookie := range []*http.Cookie{cookie, secondCookie} {
		if state := session(send("GET", "/api/v1/session", "", oldCookie, 200)); state.Authenticated || !state.Initialized {
			t.Fatal("password change did not revoke an existing session")
		}
	}
	cookie = login("new8pass")
	send("DELETE", "/api/v1/session", "", cookie, 204)
	if state := session(send("GET", "/api/v1/session", "", cookie, 200)); state.Authenticated {
		t.Fatal("logout did not revoke the session")
	}
}

func TestSPAFallbackDoesNotServeHTMLForUnknownAPIsOrAssets(t *testing.T) {
	assets := fstest.MapFS{
		"index.html":    {Data: []byte("<title>pg-one</title>")},
		"assets/app.js": {Data: []byte("const app = {};")},
	}
	handler := newTestApp(t, "", assets)
	for _, tc := range []struct {
		path, wantType string
		status         int
	}{
		{"/healthz", "application/json", 200},
		{"/api/v1/session", "application/json", 200},
		{"/api/v1/unknown", "application/json", 404},
		{"/api/missing", "application/json", 404},
		{"/account", "text/html", 200},
		{"/assets/nonexistent.js", "application/json", 404},
		{"/assets/app.js", "text/javascript", 200},
	} {
		t.Run(tc.path, func(t *testing.T) {
			req := httptest.NewRequest("GET", tc.path, nil)
			req.Header.Set("Accept", "text/html")
			response := assertStatus(t, handler, req, tc.status)
			if actual := response.Header().Get("Content-Type"); !strings.HasPrefix(actual, tc.wantType) {
				t.Fatalf("content type = %q, want %q", actual, tc.wantType)
			}
		})
	}
}

func newTestApp(t *testing.T, origin string, assets fs.FS) http.Handler {
	t.Helper()
	db, err := data.OpenSQLite(t.Context(), filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	auth := biz.NewAuth(data.NewAuthStore(db))
	return httpapi.New(auth, db.PingContext, assets, origin)
}

func assertStatus(t *testing.T, handler http.Handler, req *http.Request, want int) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != want {
		t.Fatalf("%s %s: status = %d, want %d, response = %q", req.Method, req.URL, response.Code, want, response.Body.String())
	}
	return response
}
