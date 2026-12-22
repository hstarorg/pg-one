package data

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type QueryHistoryRecord struct {
	ID             string
	ServerID       string
	DatabaseID     string
	DatabaseName   string
	AdminID        int
	Kind           string // "sql" | "preview"
	SQLText        string
	TargetSnapshot string
	Status         string // "succeeded" | "rejected" | "failed" | "cancelled"
	DurationMs     int64
	ReturnedRows   int
	Truncated      bool
	ErrorCode      string
	ErrorMessage   string
	CreatedAt      time.Time
	FinishedAt     time.Time
}

type QueryHistoryStore struct {
	db *sql.DB
}

func NewQueryHistoryStore(db *sql.DB) *QueryHistoryStore {
	return &QueryHistoryStore{db: db}
}

func (s *QueryHistoryStore) Record(ctx context.Context, rec QueryHistoryRecord) (QueryHistoryRecord, error) {
	if rec.ID == "" {
		id, err := newQueryHistoryID()
		if err != nil {
			return QueryHistoryRecord{}, err
		}
		rec.ID = id
	}
	if rec.AdminID == 0 {
		rec.AdminID = 1
	}
	truncInt := 0
	if rec.Truncated {
		truncInt = 1
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO query_history (
			id, server_id, database_id, database_name, admin_id,
			kind, sql_text, target_snapshot, status,
			duration_ms, returned_rows, truncated, error_code, error_message,
			created_at, finished_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		rec.ID, rec.ServerID, rec.DatabaseID, rec.DatabaseName, rec.AdminID,
		rec.Kind, rec.SQLText, rec.TargetSnapshot, rec.Status,
		rec.DurationMs, rec.ReturnedRows, truncInt,
		nullableString(rec.ErrorCode), nullableString(rec.ErrorMessage),
		rec.CreatedAt.UnixMilli(), rec.FinishedAt.UnixMilli(),
	)
	return rec, err
}

type QueryHistoryFilter struct {
	DatabaseID string
	Cursor     string
	Limit      int
}

type QueryHistoryPage struct {
	Items      []QueryHistoryRecord
	HasMore    bool
	NextCursor string
}

func (s *QueryHistoryStore) ListByServer(
	ctx context.Context,
	serverID, databaseID string,
	limit int,
) ([]QueryHistoryRecord, error) {
	page, err := s.ListByServerPage(ctx, serverID, QueryHistoryFilter{
		DatabaseID: databaseID,
		Limit:      limit,
	})
	if err != nil {
		return nil, err
	}
	return page.Items, nil
}

func (s *QueryHistoryStore) ListByServerPage(
	ctx context.Context,
	serverID string,
	filter QueryHistoryFilter,
) (QueryHistoryPage, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 30
	}

	clauses := []string{"server_id = ?"}
	args := []any{serverID}
	if dbID := strings.TrimSpace(filter.DatabaseID); dbID != "" {
		clauses = append(clauses, "database_id = ?")
		args = append(args, dbID)
	}
	if curMs, curID, ok := parseStringIDCursor(filter.Cursor); ok {
		clauses = append(clauses, "(created_at < ? OR (created_at = ? AND id < ?))")
		args = append(args, curMs, curMs, curID)
	}
	args = append(args, limit+1)

	query := `
		SELECT
			id, server_id, database_id, database_name, admin_id,
			kind, sql_text, target_snapshot, status,
			duration_ms, returned_rows, truncated,
			COALESCE(error_code, ''), COALESCE(error_message, ''),
			created_at, finished_at
		FROM query_history
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY created_at DESC, id DESC
		LIMIT ?
	`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return QueryHistoryPage{}, err
	}
	defer rows.Close()

	out := make([]QueryHistoryRecord, 0, limit+1)
	for rows.Next() {
		var rec QueryHistoryRecord
		var truncInt int
		var createdMs, finishedMs int64
		if err := rows.Scan(
			&rec.ID, &rec.ServerID, &rec.DatabaseID, &rec.DatabaseName, &rec.AdminID,
			&rec.Kind, &rec.SQLText, &rec.TargetSnapshot, &rec.Status,
			&rec.DurationMs, &rec.ReturnedRows, &truncInt,
			&rec.ErrorCode, &rec.ErrorMessage,
			&createdMs, &finishedMs,
		); err != nil {
			return QueryHistoryPage{}, err
		}
		rec.Truncated = truncInt == 1
		rec.CreatedAt = time.UnixMilli(createdMs).UTC()
		rec.FinishedAt = time.UnixMilli(finishedMs).UTC()
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return QueryHistoryPage{}, err
	}

	hasMore := false
	nextCursor := ""
	if len(out) > limit {
		hasMore = true
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = formatStringIDCursor(last.CreatedAt, last.ID)
	}
	return QueryHistoryPage{
		Items:      out,
		HasMore:    hasMore,
		NextCursor: nextCursor,
	}, nil
}

func parseStringIDCursor(raw string) (createdMs int64, id string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, "", false
	}
	parts := strings.SplitN(trimmed, ":", 2)
	if len(parts) != 2 {
		return 0, "", false
	}
	ms, err := strconv.ParseInt(parts[0], 10, 64)
	itemID := strings.TrimSpace(parts[1])
	if err != nil || ms <= 0 || itemID == "" {
		return 0, "", false
	}
	return ms, itemID, true
}

func formatStringIDCursor(createdAt time.Time, id string) string {
	return fmt.Sprintf("%d:%s", createdAt.UTC().UnixMilli(), id)
}

// PruneOlderThan deletes query_history rows across all servers (including retired/idle servers)
// whose created_at timestamp is strictly older than cutoff.
func (s *QueryHistoryStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM query_history WHERE created_at < ?`, cutoff.UTC().UnixMilli())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func newQueryHistoryID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate query history id: %w", err)
	}
	return "qhy_" + hex.EncodeToString(buf), nil
}
