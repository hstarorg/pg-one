package biz

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/hstarorg/pg-one/internal/data"
	"github.com/hstarorg/pg-one/internal/data/postgres"
	"github.com/hstarorg/pg-one/internal/infra/secretbox"
	"github.com/hstarorg/pg-one/internal/infra/sqlguard"
)

var (
	ErrQueryRoleRequired  = errors.New("query connection role is not configured on this server")
	ErrQueryNotFound      = errors.New("running query not found")
	ErrSavedQueryNotFound = errors.New("saved query not found")
)

type PostgresQueryRunner interface {
	ExecuteReadOnly(ctx context.Context, ep postgres.Endpoint, expectedDatabaseOID int64, cleanedSQL string) (postgres.QueryExecutionResult, *postgres.QueryErrorDetail, error)
}

type RunQueryRequest struct {
	QueryID string `json:"queryId,omitempty"`
	SQL     string `json:"sql"`
	Explain bool   `json:"explain,omitempty"`
	Mode    string `json:"mode,omitempty"` // "admin_ro" | "query_role" (empty defaults to query_role when configured, else admin_ro; frontend explicitly sends "admin_ro" as recommended default)
}

type QueryResponse struct {
	QueryID         string                     `json:"queryId"`
	Status          string                     `json:"status"` // "succeeded" | "rejected" | "failed" | "cancelled"
	Columns         []postgres.QueryColumn     `json:"columns,omitempty"`
	Rows            [][]any                    `json:"rows,omitempty"`
	DurationMs      int64                      `json:"durationMs"`
	ReturnedRows    int                        `json:"returnedRows"`
	Truncated       bool                       `json:"truncated"`
	TruncatedReason string                     `json:"truncatedReason,omitempty"`
	ExecutedRole    string                     `json:"executedRole,omitempty"`
	Error           *postgres.QueryErrorDetail `json:"error,omitempty"`
}

type QueryHistoryItem struct {
	ID           string `json:"id"`
	DatabaseID   string `json:"databaseId"`
	DatabaseName string `json:"databaseName"`
	Kind         string `json:"kind"`
	Explained    bool   `json:"explained,omitempty"`
	SQLText      string `json:"sqlText"`
	Status       string `json:"status"`
	DurationMs   int64  `json:"durationMs"`
	ReturnedRows int    `json:"returnedRows"`
	Truncated    bool   `json:"truncated"`
	ErrorCode    string `json:"errorCode,omitempty"`
	ErrorMessage string `json:"errorMessage,omitempty"`
	CreatedAt    string `json:"createdAt"`
}

type runningQuery struct {
	cancel    context.CancelFunc
	requested atomic.Bool
}

type Queries struct {
	servers *data.ServerStore
	dbRefs  *data.DatabaseRefStore
	history *data.QueryHistoryStore
	saved   *data.SavedQueryStore
	runner  PostgresQueryRunner
	box     *secretbox.Box

	mu      sync.Mutex
	running map[string]*runningQuery // key: sessionUser + "|" + serverID + "|" + databaseID + "|" + queryID
}

func NewQueries(
	servers *data.ServerStore,
	dbRefs *data.DatabaseRefStore,
	history *data.QueryHistoryStore,
	saved *data.SavedQueryStore,
	runner PostgresQueryRunner,
	box *secretbox.Box,
) *Queries {
	return &Queries{
		servers: servers,
		dbRefs:  dbRefs,
		history: history,
		saved:   saved,
		runner:  runner,
		box:     box,
		running: make(map[string]*runningQuery),
	}
}

type SaveQueryRequest struct {
	DatabaseID string `json:"databaseId"`
	Name       string `json:"name"`
	SQL        string `json:"sql"`
}

type SavedQuery struct {
	ID           string `json:"id"`
	DatabaseID   string `json:"databaseId"`
	DatabaseName string `json:"databaseName"`
	Name         string `json:"name"`
	SQL          string `json:"sql"`
}

func (q *Queries) SaveQuery(ctx context.Context, serverID string, req SaveQueryRequest) (SavedQuery, error) {
	srv, ref, err := q.requireTarget(ctx, serverID, req.DatabaseID)
	if err != nil {
		return SavedQuery{}, err
	}
	name, statement := strings.TrimSpace(req.Name), strings.TrimSpace(req.SQL)
	if name == "" || utf8.RuneCountInString(name) > 120 {
		return SavedQuery{}, &FieldError{Field: "name", Message: "Enter a name of 1 to 120 characters."}
	}
	if len(statement) > 64*1024 {
		return SavedQuery{}, &FieldError{Field: "sql", Message: "SQL query text must be at most 64 KiB."}
	}
	if sqlguard.ContainsSensitiveCredential(statement) {
		return SavedQuery{}, &FieldError{Field: "sql", Message: "SQL containing role passwords cannot be saved."}
	}
	if verdict := sqlguard.ValidateReadOnlySelect(statement); !verdict.Allowed {
		return SavedQuery{}, &FieldError{Field: "sql", Message: verdict.RejectMessage}
	}
	id, err := newEntityID("fav_")
	if err != nil {
		return SavedQuery{}, err
	}
	record := data.SavedQuery{
		ID: id, ServerID: srv.ID, DatabaseID: ref.ID, DatabaseName: ref.Name,
		Name: name, SQLText: statement, CreatedAt: time.Now().UTC(),
	}
	if err := q.saved.Create(ctx, record); err != nil {
		return SavedQuery{}, err
	}
	return toSavedQuery(record), nil
}

func (q *Queries) ListSavedQueries(ctx context.Context, serverID string) ([]SavedQuery, error) {
	items, err := q.saved.ListByServer(ctx, serverID)
	if err != nil {
		return nil, err
	}
	queries := make([]SavedQuery, 0, len(items))
	for _, item := range items {
		queries = append(queries, toSavedQuery(item))
	}
	return queries, nil
}

func (q *Queries) DeleteSavedQuery(ctx context.Context, serverID, queryID string) error {
	deleted, err := q.saved.Delete(ctx, serverID, queryID)
	if err != nil {
		return err
	}
	if !deleted {
		return ErrSavedQueryNotFound
	}
	return nil
}

func toSavedQuery(item data.SavedQuery) SavedQuery {
	return SavedQuery{
		ID: item.ID, DatabaseID: item.DatabaseID, DatabaseName: item.DatabaseName,
		Name: item.Name, SQL: item.SQLText,
	}
}

func (q *Queries) Execute(
	ctx context.Context,
	session Session,
	serverID, databaseID string,
	req RunQueryRequest,
) (QueryResponse, error) {
	srv, dbRef, err := q.requireTarget(ctx, serverID, databaseID)
	if err != nil {
		return QueryResponse{}, err
	}

	rawSQL := strings.TrimSpace(req.SQL)
	if len(rawSQL) > 64*1024 {
		return QueryResponse{}, &FieldError{
			Field:   "sql",
			Message: "SQL query text must be at most 64 KiB.",
		}
	}

	queryID := strings.TrimSpace(req.QueryID)
	if queryID == "" {
		queryID, _ = newEntityID("qry_")
	}

	// Refuse credential-bearing statements before persisting anything to query_history
	if sqlguard.ContainsSensitiveCredential(rawSQL) {
		return QueryResponse{}, &FieldError{
			Field:   "sql",
			Message: "Statements containing role passwords cannot be executed or persisted in SQL workbench. Use Roles & Grants to set or rotate role passwords.",
		}
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "" && mode != "admin_ro" && mode != "query_role" {
		return QueryResponse{}, &FieldError{
			Field:   "mode",
			Message: "Query session mode must be either 'admin_ro' or 'query_role'.",
		}
	}

	hasDedicatedQueryRole := srv.QueryConn != nil && strings.TrimSpace(srv.QueryConn.Username) != ""
	useDedicatedQueryRole := false
	switch mode {
	case "query_role":
		if !hasDedicatedQueryRole {
			return QueryResponse{}, ErrQueryRoleRequired
		}
		useDedicatedQueryRole = true
	case "admin_ro":
		useDedicatedQueryRole = false
	default:
		// Backwards-compatible default when Mode is omitted
		useDedicatedQueryRole = hasDedicatedQueryRole
	}

	startedAt := time.Now().UTC()
	roleName := srv.AdminConn.Username
	if useDedicatedQueryRole {
		roleName = srv.QueryConn.Username
	}
	snapshotBytes, _ := json.Marshal(map[string]any{
		"serverId":       srv.ID,
		"serverName":     srv.Name,
		"targetRevision": srv.TargetRevision,
		"databaseId":     dbRef.ID,
		"databaseOid":    dbRef.PostgresOID,
		"databaseName":   dbRef.Name,
		"role":           roleName,
		"explain":        req.Explain,
	})
	snapshotJSON := string(snapshotBytes)

	// 1. Static Read-Only SQL AST/Lexer Guard (runs even before opening PG connection so Carry into Ticket works cleanly)
	guardRes := sqlguard.ValidateReadOnlySelect(rawSQL)
	if !guardRes.Allowed {
		if guardRes.RejectCode == "empty_query" {
			return QueryResponse{}, &FieldError{Field: "sql", Message: guardRes.RejectMessage}
		}
		_, _ = q.history.Record(ctx, data.QueryHistoryRecord{
			ServerID:       srv.ID,
			DatabaseID:     dbRef.ID,
			DatabaseName:   dbRef.Name,
			AdminID:        1,
			Kind:           "sql",
			SQLText:        rawSQL,
			TargetSnapshot: snapshotJSON,
			Status:         "rejected",
			DurationMs:     1,
			ErrorCode:      guardRes.RejectCode,
			ErrorMessage:   guardRes.RejectMessage,
			CreatedAt:      startedAt,
			FinishedAt:     time.Now().UTC(),
		})
		return QueryResponse{
			QueryID:    queryID,
			Status:     "rejected",
			DurationMs: 1,
			Error: &postgres.QueryErrorDetail{
				Code:    guardRes.RejectCode,
				Message: guardRes.RejectMessage,
			},
		}, nil
	}

	// 2. Resolve read-only query endpoint based on selected session mode ("admin_ro" vs "query_role")
	var ep postgres.Endpoint
	if useDedicatedQueryRole {
		queryPass, err := q.box.Open(srv.QueryConn.CredentialCiphertext, srv.ID+":query")
		if err != nil {
			return QueryResponse{}, err
		}
		ep = postgres.Endpoint{
			ServerID:       srv.ID,
			Purpose:        "query",
			TargetRevision: srv.TargetRevision,
			ConnRevision:   srv.QueryConn.Revision,
			Host:           srv.Host,
			Port:           srv.Port,
			Database:       dbRef.Name,
			TLSMode:        srv.TLSMode,
			CARef:          srv.CARef,
			Username:       srv.QueryConn.Username,
			Password:       queryPass,
		}
	} else {
		adminPass, err := q.box.Open(srv.AdminConn.CredentialCiphertext, srv.ID+":admin")
		if err != nil {
			return QueryResponse{}, err
		}
		ep = postgres.Endpoint{
			ServerID:       srv.ID,
			Purpose:        "admin",
			TargetRevision: srv.TargetRevision,
			ConnRevision:   srv.AdminConn.Revision,
			Host:           srv.Host,
			Port:           srv.Port,
			Database:       dbRef.Name,
			TLSMode:        srv.TLSMode,
			CARef:          srv.CARef,
			Username:       srv.AdminConn.Username,
			Password:       adminPass,
		}
	}

	// 3. Register running query for explicit cancellation
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	runKey := q.runningKey(session.Username(), srv.ID, dbRef.ID, queryID)
	entry := &runningQuery{cancel: cancel}
	q.mu.Lock()
	if prev, exists := q.running[runKey]; exists {
		prev.cancel()
	}
	q.running[runKey] = entry
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		if q.running[runKey] == entry {
			delete(q.running, runKey)
		}
		q.mu.Unlock()
	}()

	// 4. Execute inside PostgreSQL READ ONLY transaction
	executionSQL := guardRes.CleanedSQL
	if req.Explain {
		executionSQL = "EXPLAIN (FORMAT JSON) " + executionSQL
	}
	execRes, errDetail, execErr := q.runner.ExecuteReadOnly(runCtx, ep, dbRef.PostgresOID, executionSQL)
	finishedAt := time.Now().UTC()
	durationMs := max(1, finishedAt.Sub(startedAt).Milliseconds())

	if execErr != nil {
		status := "failed"
		if entry.requested.Load() || errors.Is(execErr, context.Canceled) {
			status = "cancelled"
		}
		if errDetail == nil {
			errDetail = &postgres.QueryErrorDetail{
				Code:    "query_failed",
				Message: "PostgreSQL could not complete the query.",
			}
		} else if status == "cancelled" {
			errDetail.Message = "Query cancelled."
		}

		// Persist to query_history using background context in case HTTP request disconnected
		_, _ = q.history.Record(context.Background(), data.QueryHistoryRecord{
			ServerID:       srv.ID,
			DatabaseID:     dbRef.ID,
			DatabaseName:   dbRef.Name,
			AdminID:        1,
			Kind:           "sql",
			SQLText:        rawSQL,
			TargetSnapshot: snapshotJSON,
			Status:         status,
			DurationMs:     durationMs,
			ErrorCode:      errDetail.Code,
			ErrorMessage:   errDetail.Message,
			CreatedAt:      startedAt,
			FinishedAt:     finishedAt,
		})

		return QueryResponse{
			QueryID:      queryID,
			Status:       status,
			DurationMs:   durationMs,
			ExecutedRole: ep.Username,
			Error:        errDetail,
		}, nil
	}

	_, _ = q.history.Record(context.Background(), data.QueryHistoryRecord{
		ServerID:       srv.ID,
		DatabaseID:     dbRef.ID,
		DatabaseName:   dbRef.Name,
		AdminID:        1,
		Kind:           "sql",
		SQLText:        rawSQL,
		TargetSnapshot: snapshotJSON,
		Status:         "succeeded",
		DurationMs:     execRes.DurationMs,
		ReturnedRows:   execRes.ReturnedRows,
		Truncated:      execRes.Truncated,
		CreatedAt:      startedAt,
		FinishedAt:     finishedAt,
	})

	return QueryResponse{
		QueryID:         queryID,
		Status:          "succeeded",
		Columns:         execRes.Columns,
		Rows:            execRes.Rows,
		DurationMs:      execRes.DurationMs,
		ReturnedRows:    execRes.ReturnedRows,
		Truncated:       execRes.Truncated,
		TruncatedReason: execRes.TruncatedReason,
		ExecutedRole:    execRes.ExecutedRole,
	}, nil
}

func (q *Queries) Cancel(
	ctx context.Context,
	session Session,
	serverID, databaseID, queryID string,
) (bool, error) {
	srv, dbRef, err := q.requireTarget(ctx, serverID, databaseID)
	if err != nil {
		return false, err
	}
	runKey := q.runningKey(session.Username(), srv.ID, dbRef.ID, strings.TrimSpace(queryID))
	q.mu.Lock()
	entry, ok := q.running[runKey]
	q.mu.Unlock()
	if !ok {
		return false, nil
	}
	entry.requested.Store(true)
	entry.cancel()
	return true, nil
}

func (q *Queries) ListHistory(
	ctx context.Context,
	serverID, databaseID string,
	limit int,
) ([]QueryHistoryItem, error) {
	srv, found, err := q.servers.GetAny(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrServerNotFound
	}

	recs, err := q.history.ListByServer(ctx, srv.ID, strings.TrimSpace(databaseID), limit)
	if err != nil {
		return nil, err
	}

	out := make([]QueryHistoryItem, 0, len(recs))
	for _, r := range recs {
		var snapshot struct {
			Explain bool `json:"explain"`
		}
		_ = json.Unmarshal([]byte(r.TargetSnapshot), &snapshot)
		out = append(out, QueryHistoryItem{
			ID:           r.ID,
			DatabaseID:   r.DatabaseID,
			DatabaseName: r.DatabaseName,
			Kind:         r.Kind,
			Explained:    snapshot.Explain,
			SQLText:      r.SQLText,
			Status:       r.Status,
			DurationMs:   r.DurationMs,
			ReturnedRows: r.ReturnedRows,
			Truncated:    r.Truncated,
			ErrorCode:    r.ErrorCode,
			ErrorMessage: r.ErrorMessage,
			CreatedAt:    r.CreatedAt.Format(time.RFC3339),
		})
	}
	return out, nil
}

// RecordPreviewHistory records a table data preview event in query_history.
func (q *Queries) RecordPreviewHistory(
	ctx context.Context,
	serverID, databaseID, databaseName, sqlText string,
	durationMs int64,
	returnedRows int,
	truncated bool,
) {
	now := time.Now().UTC()
	snap, _ := json.Marshal(map[string]any{
		"serverId":     serverID,
		"databaseId":   databaseID,
		"databaseName": databaseName,
	})
	_, _ = q.history.Record(ctx, data.QueryHistoryRecord{
		ServerID:       serverID,
		DatabaseID:     databaseID,
		DatabaseName:   databaseName,
		AdminID:        1,
		Kind:           "preview",
		SQLText:        sqlText,
		TargetSnapshot: string(snap),
		Status:         "succeeded",
		DurationMs:     durationMs,
		ReturnedRows:   returnedRows,
		Truncated:      truncated,
		CreatedAt:      now,
		FinishedAt:     now,
	})
}

func (q *Queries) requireTarget(ctx context.Context, serverID, databaseID string) (data.ServerRecord, data.DatabaseRefRecord, error) {
	srv, found, err := q.servers.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return data.ServerRecord{}, data.DatabaseRefRecord{}, err
	}
	if !found {
		return data.ServerRecord{}, data.DatabaseRefRecord{}, ErrServerNotFound
	}
	dbRef, found, err := q.dbRefs.GetActive(ctx, srv.ID, strings.TrimSpace(databaseID))
	if err != nil {
		return data.ServerRecord{}, data.DatabaseRefRecord{}, err
	}
	if !found {
		return data.ServerRecord{}, data.DatabaseRefRecord{}, ErrDatabaseNotFound
	}
	return srv, dbRef, nil
}

func (q *Queries) runningKey(username, serverID, databaseID, queryID string) string {
	return username + "|" + serverID + "|" + databaseID + "|" + queryID
}
