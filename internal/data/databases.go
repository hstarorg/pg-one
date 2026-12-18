package data

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

type ObservedDatabase struct {
	PostgresOID int64
	Name        string
	OwnerName   string
}

type DatabaseRefRecord struct {
	ID          string
	ServerID    string
	PostgresOID int64
	Name        string
	OwnerName   string
	LastSeenAt  time.Time
	RetiredAt   *time.Time
}

type DatabaseRefStore struct {
	db *sql.DB
}

func NewDatabaseRefStore(db *sql.DB) *DatabaseRefStore {
	return &DatabaseRefStore{db: db}
}

// SyncObserved reconciles a full live pg_database snapshot for a server against SQLite:
// - matches active refs by postgres_oid, updating name/owner/last_seen_at;
// - creates new dbr_* IDs for newly discovered databases;
// - marks previously active databases not present in observed as retired.
func (s *DatabaseRefStore) SyncObserved(
	ctx context.Context,
	serverID string,
	observed []ObservedDatabase,
	now time.Time,
) ([]DatabaseRefRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT id, server_id, postgres_oid, name, owner_name, last_seen_at
		FROM database_refs
		WHERE server_id = ? AND retired_at IS NULL
	`, serverID)
	if err != nil {
		return nil, err
	}

	existingByOID := make(map[int64]DatabaseRefRecord)
	for rows.Next() {
		var rec DatabaseRefRecord
		var seenMs int64
		if err := rows.Scan(&rec.ID, &rec.ServerID, &rec.PostgresOID, &rec.Name, &rec.OwnerName, &seenMs); err != nil {
			rows.Close()
			return nil, err
		}
		rec.LastSeenAt = time.UnixMilli(seenMs).UTC()
		existingByOID[rec.PostgresOID] = rec
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	nowMs := now.UnixMilli()
	seenOIDs := make(map[int64]bool, len(observed))
	result := make([]DatabaseRefRecord, 0, len(observed))

	for _, obs := range observed {
		seenOIDs[obs.PostgresOID] = true
		if cur, ok := existingByOID[obs.PostgresOID]; ok {
			_, err := tx.ExecContext(ctx, `
				UPDATE database_refs
				SET name = ?, owner_name = ?, last_seen_at = ?
				WHERE id = ? AND server_id = ?
			`, obs.Name, obs.OwnerName, nowMs, cur.ID, serverID)
			if err != nil {
				return nil, err
			}
			cur.Name = obs.Name
			cur.OwnerName = obs.OwnerName
			cur.LastSeenAt = now.UTC()
			result = append(result, cur)
			continue
		}

		newID, err := newDatabaseRefID()
		if err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO database_refs (id, server_id, postgres_oid, name, owner_name, last_seen_at)
			VALUES (?, ?, ?, ?, ?, ?)
		`, newID, serverID, obs.PostgresOID, obs.Name, obs.OwnerName, nowMs)
		if err != nil {
			return nil, err
		}
		result = append(result, DatabaseRefRecord{
			ID:          newID,
			ServerID:    serverID,
			PostgresOID: obs.PostgresOID,
			Name:        obs.Name,
			OwnerName:   obs.OwnerName,
			LastSeenAt:  now.UTC(),
		})
	}

	for oid, cur := range existingByOID {
		if !seenOIDs[oid] {
			_, err := tx.ExecContext(ctx, `
				UPDATE database_refs
				SET retired_at = ?
				WHERE id = ? AND server_id = ? AND retired_at IS NULL
			`, nowMs, cur.ID, serverID)
			if err != nil {
				return nil, err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

// UpsertSingle inserts or updates one newly created or observed database without retiring siblings.
func (s *DatabaseRefStore) UpsertSingle(
	ctx context.Context,
	serverID string,
	obs ObservedDatabase,
	now time.Time,
) (DatabaseRefRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DatabaseRefRecord{}, err
	}
	defer tx.Rollback()

	nowMs := now.UnixMilli()
	var existingID string
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM database_refs
		WHERE server_id = ? AND postgres_oid = ? AND retired_at IS NULL
	`, serverID, obs.PostgresOID).Scan(&existingID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return DatabaseRefRecord{}, err
	}

	if existingID != "" {
		_, err = tx.ExecContext(ctx, `
			UPDATE database_refs
			SET name = ?, owner_name = ?, last_seen_at = ?
			WHERE id = ? AND server_id = ?
		`, obs.Name, obs.OwnerName, nowMs, existingID, serverID)
		if err != nil {
			return DatabaseRefRecord{}, err
		}
		if err := tx.Commit(); err != nil {
			return DatabaseRefRecord{}, err
		}
		return DatabaseRefRecord{
			ID:          existingID,
			ServerID:    serverID,
			PostgresOID: obs.PostgresOID,
			Name:        obs.Name,
			OwnerName:   obs.OwnerName,
			LastSeenAt:  now.UTC(),
		}, nil
	}

	newID, err := newDatabaseRefID()
	if err != nil {
		return DatabaseRefRecord{}, err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO database_refs (id, server_id, postgres_oid, name, owner_name, last_seen_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, newID, serverID, obs.PostgresOID, obs.Name, obs.OwnerName, nowMs)
	if err != nil {
		return DatabaseRefRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return DatabaseRefRecord{}, err
	}
	return DatabaseRefRecord{
		ID:          newID,
		ServerID:    serverID,
		PostgresOID: obs.PostgresOID,
		Name:        obs.Name,
		OwnerName:   obs.OwnerName,
		LastSeenAt:  now.UTC(),
	}, nil
}

func (s *DatabaseRefStore) GetActive(ctx context.Context, serverID, databaseID string) (DatabaseRefRecord, bool, error) {
	var rec DatabaseRefRecord
	var seenMs int64
	err := s.db.QueryRowContext(ctx, `
		SELECT id, server_id, postgres_oid, name, owner_name, last_seen_at
		FROM database_refs
		WHERE server_id = ? AND id = ? AND retired_at IS NULL
	`, serverID, databaseID).Scan(&rec.ID, &rec.ServerID, &rec.PostgresOID, &rec.Name, &rec.OwnerName, &seenMs)
	if errors.Is(err, sql.ErrNoRows) {
		return DatabaseRefRecord{}, false, nil
	}
	if err != nil {
		return DatabaseRefRecord{}, false, err
	}
	rec.LastSeenAt = time.UnixMilli(seenMs).UTC()
	return rec, true, nil
}

func (s *DatabaseRefStore) GetActiveByName(ctx context.Context, serverID, name string) (DatabaseRefRecord, bool, error) {
	var rec DatabaseRefRecord
	var seenMs int64
	err := s.db.QueryRowContext(ctx, `
		SELECT id, server_id, postgres_oid, name, owner_name, last_seen_at
		FROM database_refs
		WHERE server_id = ? AND name = ? AND retired_at IS NULL
		ORDER BY last_seen_at DESC
		LIMIT 1
	`, serverID, name).Scan(&rec.ID, &rec.ServerID, &rec.PostgresOID, &rec.Name, &rec.OwnerName, &seenMs)
	if errors.Is(err, sql.ErrNoRows) {
		return DatabaseRefRecord{}, false, nil
	}
	if err != nil {
		return DatabaseRefRecord{}, false, err
	}
	rec.LastSeenAt = time.UnixMilli(seenMs).UTC()
	return rec, true, nil
}

func (s *DatabaseRefStore) GetAny(ctx context.Context, serverID, databaseID string) (DatabaseRefRecord, bool, error) {
	var rec DatabaseRefRecord
	var seenMs int64
	var retiredMs sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT id, server_id, postgres_oid, name, owner_name, last_seen_at, retired_at
		FROM database_refs
		WHERE server_id = ? AND id = ?
	`, serverID, databaseID).Scan(&rec.ID, &rec.ServerID, &rec.PostgresOID, &rec.Name, &rec.OwnerName, &seenMs, &retiredMs)
	if errors.Is(err, sql.ErrNoRows) {
		return DatabaseRefRecord{}, false, nil
	}
	if err != nil {
		return DatabaseRefRecord{}, false, err
	}
	rec.LastSeenAt = time.UnixMilli(seenMs).UTC()
	if retiredMs.Valid {
		t := time.UnixMilli(retiredMs.Int64).UTC()
		rec.RetiredAt = &t
	}
	return rec, true, nil
}

func newDatabaseRefID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate database ref id: %w", err)
	}
	return "dbr_" + hex.EncodeToString(buf), nil
}
