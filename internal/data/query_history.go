package data

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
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

func (s *QueryHistoryStore) ListByServer(
	ctx context.Context,
	serverID, databaseID string,
	limit int,
) ([]QueryHistoryRecord, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}

	var (
		rows *sql.Rows
		err  error
	)
	if databaseID != "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT
				id, server_id, database_id, database_name, admin_id,
				kind, sql_text, target_snapshot, status,
				duration_ms, returned_rows, truncated,
				COALESCE(error_code, ''), COALESCE(error_message, ''),
				created_at, finished_at
			FROM query_history
			WHERE server_id = ? AND database_id = ?
			ORDER BY created_at DESC, id DESC
			LIMIT ?
		`, serverID, databaseID, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT
				id, server_id, database_id, database_name, admin_id,
				kind, sql_text, target_snapshot, status,
				duration_ms, returned_rows, truncated,
				COALESCE(error_code, ''), COALESCE(error_message, ''),
				created_at, finished_at
			FROM query_history
			WHERE server_id = ?
			ORDER BY created_at DESC, id DESC
			LIMIT ?
		`, serverID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]QueryHistoryRecord, 0)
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
			return nil, err
		}
		rec.Truncated = truncInt == 1
		rec.CreatedAt = time.UnixMilli(createdMs).UTC()
		rec.FinishedAt = time.UnixMilli(finishedMs).UTC()
		out = append(out, rec)
	}
	return out, rows.Err()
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
