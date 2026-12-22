package data

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

type AuditEventRecord struct {
	ID             string
	ServerID       string
	DatabaseID     string
	JobID          string
	ActorType      string // "admin" | "scheduler" | "system"
	ActorName      string
	Action         string
	Outcome        string // "succeeded" | "failed"
	Target         string
	TargetSnapshot string
	Detail         string
	CreatedAt      time.Time
}

type AuditStore struct {
	db *sql.DB
}

func NewAuditStore(db *sql.DB) *AuditStore {
	return &AuditStore{db: db}
}

func (s *AuditStore) Append(ctx context.Context, evt AuditEventRecord) (AuditEventRecord, error) {
	if evt.ID == "" {
		id, err := newAuditEventID()
		if err != nil {
			return AuditEventRecord{}, err
		}
		evt.ID = id
	}
	if evt.ActorType == "" {
		evt.ActorType = "admin"
	}
	if evt.ActorName == "" {
		evt.ActorName = "admin"
	}
	if evt.Outcome == "" {
		evt.Outcome = "succeeded"
	}
	if evt.CreatedAt.IsZero() {
		evt.CreatedAt = time.Now().UTC()
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO audit_events (
			id, server_id, database_id, job_id,
			actor_type, actor_name, action, outcome,
			target, target_snapshot, detail, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		evt.ID,
		nullableString(evt.ServerID),
		nullableString(evt.DatabaseID),
		nullableString(evt.JobID),
		evt.ActorType,
		evt.ActorName,
		evt.Action,
		evt.Outcome,
		evt.Target,
		nullableString(evt.TargetSnapshot),
		evt.Detail,
		evt.CreatedAt.UnixMilli(),
	)
	return evt, err
}

type AuditEventFilter struct {
	Action  string
	Outcome string
	Cursor  string
	Limit   int
}

type AuditEventPage struct {
	Events     []AuditEventRecord
	HasMore    bool
	NextCursor string
}

func (s *AuditStore) ListByServer(ctx context.Context, serverID string, limit int) ([]AuditEventRecord, error) {
	page, err := s.ListByServerPage(ctx, serverID, AuditEventFilter{Limit: limit})
	if err != nil {
		return nil, err
	}
	return page.Events, nil
}

func (s *AuditStore) ListByServerPage(
	ctx context.Context,
	serverID string,
	filter AuditEventFilter,
) (AuditEventPage, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 40
	}

	clauses := []string{"server_id = ?"}
	args := []any{serverID}
	if act := strings.TrimSpace(filter.Action); act != "" {
		if strings.HasSuffix(act, ".") {
			clauses = append(clauses, "SUBSTR(action, 1, ?) = ?")
			args = append(args, utf8.RuneCountInString(act), act)
		} else {
			clauses = append(clauses, "action = ?")
			args = append(args, act)
		}
	}
	if outcome := strings.TrimSpace(filter.Outcome); outcome != "" {
		clauses = append(clauses, "outcome = ?")
		args = append(args, outcome)
	}
	if curMs, curID, ok := parseStringIDCursor(filter.Cursor); ok {
		clauses = append(clauses, "(created_at < ? OR (created_at = ? AND id < ?))")
		args = append(args, curMs, curMs, curID)
	}
	args = append(args, limit+1)

	query := `
		SELECT
			id, COALESCE(server_id, ''), COALESCE(database_id, ''), COALESCE(job_id, ''),
			actor_type, actor_name, action, outcome,
			target, COALESCE(target_snapshot, ''), detail, created_at
		FROM audit_events
		WHERE ` + strings.Join(clauses, " AND ") + `
		ORDER BY created_at DESC, id DESC
		LIMIT ?
	`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return AuditEventPage{}, err
	}
	defer rows.Close()

	out := make([]AuditEventRecord, 0, limit+1)
	for rows.Next() {
		var rec AuditEventRecord
		var createdMs int64
		if err := rows.Scan(
			&rec.ID,
			&rec.ServerID,
			&rec.DatabaseID,
			&rec.JobID,
			&rec.ActorType,
			&rec.ActorName,
			&rec.Action,
			&rec.Outcome,
			&rec.Target,
			&rec.TargetSnapshot,
			&rec.Detail,
			&createdMs,
		); err != nil {
			return AuditEventPage{}, err
		}
		rec.CreatedAt = time.UnixMilli(createdMs).UTC()
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return AuditEventPage{}, err
	}

	hasMore := false
	nextCursor := ""
	if len(out) > limit {
		hasMore = true
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = formatStringIDCursor(last.CreatedAt, last.ID)
	}
	return AuditEventPage{
		Events:     out,
		HasMore:    hasMore,
		NextCursor: nextCursor,
	}, nil
}

func (s *AuditStore) ListByJob(ctx context.Context, serverID, jobID string) ([]AuditEventRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			id, COALESCE(server_id, ''), COALESCE(database_id, ''), COALESCE(job_id, ''),
			actor_type, actor_name, action, outcome,
			target, COALESCE(target_snapshot, ''), detail, created_at
		FROM audit_events
		WHERE server_id = ? AND job_id = ?
		ORDER BY created_at ASC, id ASC
	`, serverID, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]AuditEventRecord, 0)
	for rows.Next() {
		var rec AuditEventRecord
		var createdMs int64
		if err := rows.Scan(
			&rec.ID,
			&rec.ServerID,
			&rec.DatabaseID,
			&rec.JobID,
			&rec.ActorType,
			&rec.ActorName,
			&rec.Action,
			&rec.Outcome,
			&rec.Target,
			&rec.TargetSnapshot,
			&rec.Detail,
			&createdMs,
		); err != nil {
			return nil, err
		}
		rec.CreatedAt = time.UnixMilli(createdMs).UTC()
		out = append(out, rec)
	}
	return out, rows.Err()
}

func newAuditEventID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate audit event id: %w", err)
	}
	return "aud_" + hex.EncodeToString(buf), nil
}
