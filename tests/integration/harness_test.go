package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/data"
	"github.com/hstarorg/pg-one/internal/data/postgres"
	"github.com/hstarorg/pg-one/internal/httpapi"
	"github.com/hstarorg/pg-one/internal/infra/secretbox"
)

type TestServer struct {
	T        *testing.T
	DBPath   string
	DB       *sql.DB
	Origin   string
	Server   *httptest.Server
	Client   *http.Client
	Executor *postgres.TicketExecutor
	Backups  *biz.Backups
}

func NewTestServer(t *testing.T, publicOrigin string, assets fs.FS) *TestServer {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "pg-one-integration.sqlite")
	return NewTestServerWithDBPath(t, dbPath, publicOrigin, assets, false)
}

func NewTestServerWithDBPath(t *testing.T, dbPath, publicOrigin string, assets fs.FS, useTLS bool) *TestServer {
	t.Helper()
	db, err := data.OpenSQLite(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	key, err := secretbox.ParseOrLoadKey("", filepath.Dir(dbPath))
	if err != nil {
		t.Fatalf("load secret key: %v", err)
	}
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatalf("new secretbox: %v", err)
	}

	auth := biz.NewAuth(data.NewAuthStore(db))
	serverStore := data.NewServerStore(db)
	dbRefStore := data.NewDatabaseRefStore(db)
	historyStore := data.NewQueryHistoryStore(db)
	auditStore := data.NewAuditStore(db)
	ticketStore := data.NewTicketStore(db)
	pgCatalog := postgres.NewCatalog()
	servers := biz.NewServers(serverStore, auditStore, postgres.NewProber(), box)
	servers.SetActiveJobCounter(ticketStore)
	catalog := biz.NewCatalog(serverStore, dbRefStore, historyStore, auditStore, pgCatalog, box)
	queries := biz.NewQueries(serverStore, dbRefStore, historyStore, postgres.NewQueryRunner(), box)
	roles := biz.NewRoles(serverStore, auditStore, pgCatalog, postgres.NewRolesManager(), box)
	ticketExecutor := postgres.NewTicketExecutor()
	tickets := biz.NewTickets(serverStore, dbRefStore, ticketStore, auditStore, pgCatalog, ticketExecutor, box)
	catalog.SetTicketRunner(tickets)
	roles.SetTicketRunner(tickets)
	workerCtx, cancelWorker := context.WithCancel(context.Background())
	t.Cleanup(cancelWorker)
	tickets.StartWorker(workerCtx)
	backupStore := data.NewBackupStore(db)
	ts := httptest.NewUnstartedServer(nil)
	start := ts.Start
	if useTLS {
		start = ts.StartTLS
	}

	var backups *biz.Backups
	origin := publicOrigin
	if origin == "" {
		start()
		origin = ts.URL
		backups = biz.NewBackups(backupStore, serverStore, origin)
		if err := backups.StartScheduler(workerCtx); err != nil {
			t.Fatalf("start backup scheduler: %v", err)
		}
		ts.Config.Handler = httpapi.New(auth, servers, catalog, queries, roles, tickets, backups, db.PingContext, assets, origin)
	} else {
		backups = biz.NewBackups(backupStore, serverStore, origin)
		if err := backups.StartScheduler(workerCtx); err != nil {
			t.Fatalf("start backup scheduler: %v", err)
		}
		ts.Config.Handler = httpapi.New(auth, servers, catalog, queries, roles, tickets, backups, db.PingContext, assets, "")
		start()
	}
	t.Cleanup(ts.Close)

	return &TestServer{
		T:        t,
		DBPath:   dbPath,
		DB:       db,
		Origin:   origin,
		Server:   ts,
		Client:   ts.Client(),
		Executor: ticketExecutor,
		Backups:  backups,
	}
}

func (s *TestServer) RequestJSON(method, path string, payload any, cookie *http.Cookie) (*http.Response, []byte) {
	s.T.Helper()
	var bodyReader *bytes.Reader
	if payload == nil {
		bodyReader = bytes.NewReader(nil)
	} else {
		raw, err := json.Marshal(payload)
		if err != nil {
			s.T.Fatalf("marshal payload: %v", err)
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(s.T.Context(), method, s.Server.URL+path, bodyReader)
	if err != nil {
		s.T.Fatalf("new request: %v", err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Origin", s.Origin)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}

	resp, err := s.Client.Do(req)
	if err != nil {
		s.T.Fatalf("%s %s failed: %v", method, path, err)
	}
	defer resp.Body.Close()

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return resp, buf.Bytes()
}
