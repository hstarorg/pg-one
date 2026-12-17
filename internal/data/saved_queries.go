package data

import (
	"context"
	"database/sql"
	"time"
)

type SavedQuery struct {
	ID           string
	ServerID     string
	DatabaseID   string
	DatabaseName string
	Name         string
	SQLText      string
	CreatedAt    time.Time
}

type SavedQueryStore struct {
	db *sql.DB
}

func NewSavedQueryStore(db *sql.DB) *SavedQueryStore {
	return &SavedQueryStore{db: db}
}

func (s *SavedQueryStore) Create(ctx context.Context, entry SavedQuery) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO saved_queries (id, server_id, database_id, name, sql_text, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, entry.ID, entry.ServerID, entry.DatabaseID, entry.Name, entry.SQLText, entry.CreatedAt.UnixMilli())
	return err
}

func (s *SavedQueryStore) ListByServer(ctx context.Context, serverID string) ([]SavedQuery, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT q.id, q.database_id, d.name, q.name, q.sql_text, q.created_at
		FROM saved_queries q
		JOIN database_refs d ON d.server_id = q.server_id AND d.id = q.database_id
		WHERE q.server_id = ?
		ORDER BY q.created_at DESC, q.id DESC
	`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []SavedQuery
	for rows.Next() {
		var entry SavedQuery
		var createdAt int64
		if err := rows.Scan(&entry.ID, &entry.DatabaseID, &entry.DatabaseName, &entry.Name, &entry.SQLText, &createdAt); err != nil {
			return nil, err
		}
		entry.ServerID = serverID
		entry.CreatedAt = time.UnixMilli(createdAt).UTC()
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (s *SavedQueryStore) Delete(ctx context.Context, serverID, queryID string) (bool, error) {
	return affected(s.db.ExecContext(ctx, "DELETE FROM saved_queries WHERE server_id = ? AND id = ?", serverID, queryID))
}
