package data

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

var (
	ErrTicketRevisionMismatch = errors.New("ticket draft revision mismatch")
	ErrTicketAlreadySubmitted = errors.New("ticket is already submitted and immutable")
	ErrIdempotencyConflict    = errors.New("idempotency key reused with a different request payload")
	ErrJobLeaseLost           = errors.New("job lease lost or superseded")
)

type JobRecord struct {
	ID                 string
	ServerID           string
	DatabaseID         string
	Kind               string // "ticket" | "admin_action" | "backup"
	Status             string // "queued" | "running" | "succeeded" | "failed" | "cancelled" | "skipped" | "needs_reconciliation"
	ActorType          string // "admin" | "scheduler" | "system"
	ActorName          string
	OperationKey              string
	RequestHash               string
	Payload                   string
	EphemeralSecretCiphertext string
	TargetSnapshot            string
	AvailableAt        time.Time
	ClaimedAt          *time.Time
	LeaseID            string
	LeaseOwner         string
	LeaseExpiresAt     *time.Time
	CancelRequestedAt  *time.Time
	FinishedAt         *time.Time
	DurationMs         *int64
	ResultJSON         string
	ErrorCode          string
	ErrorSummary       string
	ReconciledBy       string
	ReconciledAt       *time.Time
	ReconciliationNote string
	CreatedAt          time.Time
}

type TicketRecord struct {
	ID                 string
	Number             int64
	ServerID           string
	DatabaseID         string
	DatabaseName       string
	Kind               string // "DDL" | "DML"
	Source             string // "manual" | "ui_catalog" | "ui_role"
	ActionTag          string // e.g. "database.create" | "role.grant_template"
	Title              string
	Reason             string
	SQLText            string
	RollbackSQL        string
	ParentTicketNumber *int64
	ConfigJSON         string
	ReviewJSON         string
	Revision           int64
	SubmittedAt        *time.Time
	JobID              string
	TargetSnapshot     string
	ExecutionRole      string
	CreatedBy          string
	CreatedAt          time.Time
	UpdatedAt          time.Time
	Job                *JobRecord
}

type TicketStore struct {
	db *sql.DB
}

func NewTicketStore(db *sql.DB) *TicketStore {
	return &TicketStore{db: db}
}

// CreateDraft persists an editable ticket draft without enqueuing a job.
func (s *TicketStore) CreateDraft(ctx context.Context, rec TicketRecord) (TicketRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TicketRecord{}, err
	}
	defer tx.Rollback()

	if rec.ID == "" {
		id, err := newRandomPrefixedID("tkt_")
		if err != nil {
			return TicketRecord{}, err
		}
		rec.ID = id
	}
	nextNum, err := nextTicketNumberTx(ctx, tx)
	if err != nil {
		return TicketRecord{}, err
	}
	rec.Number = nextNum
	rec.Revision = 1
	now := time.Now().UTC()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = rec.CreatedAt
	if rec.Source == "" {
		rec.Source = "manual"
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO tickets (
			id, number, server_id, database_id, database_name, kind, source, action_tag,
			title, reason, sql_text, rollback_sql, parent_ticket_number,
			config_json, review_json, revision, submitted_at, job_id,
			target_snapshot, execution_role, created_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, NULL, ?, ?, ?, ?)
	`,
		rec.ID, rec.Number, rec.ServerID, rec.DatabaseID, rec.DatabaseName, rec.Kind, rec.Source, nullableString(rec.ActionTag),
		rec.Title, rec.Reason, rec.SQLText, nullableString(rec.RollbackSQL), nullableInt64Ptr(rec.ParentTicketNumber),
		rec.ConfigJSON, rec.ReviewJSON, rec.Revision,
		rec.ExecutionRole, rec.CreatedBy, rec.CreatedAt.UnixMilli(), rec.UpdatedAt.UnixMilli(),
	)
	if err != nil {
		return TicketRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return TicketRecord{}, err
	}
	return rec, nil
}

// UpdateDraft updates an unsubmitted ticket draft using optimistic revision concurrency control.
func (s *TicketStore) UpdateDraft(ctx context.Context, rec TicketRecord, expectedRevision int64) (TicketRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TicketRecord{}, err
	}
	defer tx.Rollback()

	var curRev int64
	var submittedMs sql.NullInt64
	err = tx.QueryRowContext(ctx, `
		SELECT revision, submitted_at
		FROM tickets
		WHERE id = ? AND server_id = ?
	`, rec.ID, rec.ServerID).Scan(&curRev, &submittedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return TicketRecord{}, sql.ErrNoRows
	}
	if err != nil {
		return TicketRecord{}, err
	}
	if submittedMs.Valid {
		return TicketRecord{}, ErrTicketAlreadySubmitted
	}
	if expectedRevision > 0 && curRev != expectedRevision {
		return TicketRecord{}, ErrTicketRevisionMismatch
	}

	nextRev := curRev + 1
	now := time.Now().UTC()
	_, err = tx.ExecContext(ctx, `
		UPDATE tickets
		SET database_id = ?, database_name = ?, kind = ?, title = ?, reason = ?,
		    sql_text = ?, rollback_sql = ?, config_json = ?, review_json = ?,
		    execution_role = ?, revision = ?, updated_at = ?
		WHERE id = ? AND server_id = ? AND submitted_at IS NULL
	`,
		rec.DatabaseID, rec.DatabaseName, rec.Kind, rec.Title, rec.Reason,
		rec.SQLText, nullableString(rec.RollbackSQL), rec.ConfigJSON, rec.ReviewJSON,
		rec.ExecutionRole, nextRev, now.UnixMilli(),
		rec.ID, rec.ServerID,
	)
	if err != nil {
		return TicketRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return TicketRecord{}, err
	}
	updated, found, err := s.GetTicket(ctx, rec.ServerID, rec.ID)
	if err != nil {
		return TicketRecord{}, err
	}
	if !found {
		return TicketRecord{}, sql.ErrNoRows
	}
	return updated, nil
}

// CreateAndSubmit atomically inserts a submitted ticket, its queued job, and an audit_events row.
// If operationKey matches an existing ticket job on the same server:
//   - identical requestHash returns the existing TicketRecord idempotently (deduplicated=true)
//   - mismatched requestHash returns ErrIdempotencyConflict (HTTP 409)
func (s *TicketStore) CreateAndSubmit(
	ctx context.Context,
	ticket TicketRecord,
	job JobRecord,
	auditEvt AuditEventRecord,
) (TicketRecord, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TicketRecord{}, false, err
	}
	defer tx.Rollback()

	// Check idempotency key first
	existingJob, foundJob, err := getJobByOperationKeyTx(ctx, tx, ticket.ServerID, "ticket", job.OperationKey)
	if err != nil {
		return TicketRecord{}, false, err
	}
	if foundJob {
		if existingJob.RequestHash != job.RequestHash {
			return TicketRecord{}, false, ErrIdempotencyConflict
		}
		existingTkt, foundTkt, err := getTicketByJobIDTx(ctx, tx, ticket.ServerID, existingJob.ID)
		if err != nil {
			return TicketRecord{}, false, err
		}
		if foundTkt {
			_ = tx.Commit()
			existingTkt.Job = &existingJob
			return existingTkt, true, nil
		}
	}

	now := time.Now().UTC()
	if ticket.ID == "" {
		id, err := newRandomPrefixedID("tkt_")
		if err != nil {
			return TicketRecord{}, false, err
		}
		ticket.ID = id
	}
	if job.ID == "" {
		id, err := newRandomPrefixedID("job_")
		if err != nil {
			return TicketRecord{}, false, err
		}
		job.ID = id
	}
	nextNum, err := nextTicketNumberTx(ctx, tx)
	if err != nil {
		return TicketRecord{}, false, err
	}
	ticket.Number = nextNum
	ticket.Revision = 1
	ticket.SubmittedAt = &now
	ticket.JobID = job.ID
	ticket.CreatedAt = now
	ticket.UpdatedAt = now
	job.CreatedAt = now
	if job.AvailableAt.IsZero() {
		job.AvailableAt = now
	}
	if ticket.Source == "" {
		ticket.Source = "manual"
	}

	if err := insertJobTx(ctx, tx, job); err != nil {
		return TicketRecord{}, false, err
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO tickets (
			id, number, server_id, database_id, database_name, kind, source, action_tag,
			title, reason, sql_text, rollback_sql, parent_ticket_number,
			config_json, review_json, revision, submitted_at, job_id,
			target_snapshot, execution_role, created_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		ticket.ID, ticket.Number, ticket.ServerID, ticket.DatabaseID, ticket.DatabaseName, ticket.Kind, ticket.Source, nullableString(ticket.ActionTag),
		ticket.Title, ticket.Reason, ticket.SQLText, nullableString(ticket.RollbackSQL), nullableInt64Ptr(ticket.ParentTicketNumber),
		ticket.ConfigJSON, ticket.ReviewJSON, ticket.Revision, now.UnixMilli(), job.ID,
		ticket.TargetSnapshot, ticket.ExecutionRole, ticket.CreatedBy, now.UnixMilli(), now.UnixMilli(),
	)
	if err != nil {
		return TicketRecord{}, false, err
	}

	auditEvt.JobID = job.ID
	auditEvt.CreatedAt = now
	if err := insertAuditTx(ctx, tx, auditEvt); err != nil {
		return TicketRecord{}, false, err
	}

	if err := tx.Commit(); err != nil {
		return TicketRecord{}, false, err
	}
	ticket.Job = &job
	return ticket, false, nil
}

// SubmitDraft freezes an existing draft ticket, inserts a queued job, and writes an audit event atomically.
func (s *TicketStore) SubmitDraft(
	ctx context.Context,
	serverID, ticketID string,
	expectedRevision int64,
	targetSnapshot, executionRole, configJSON, reviewJSON string,
	job JobRecord,
	auditEvt AuditEventRecord,
) (TicketRecord, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TicketRecord{}, false, err
	}
	defer tx.Rollback()

	existingJob, foundJob, err := getJobByOperationKeyTx(ctx, tx, serverID, "ticket", job.OperationKey)
	if err != nil {
		return TicketRecord{}, false, err
	}
	if foundJob {
		if existingJob.RequestHash != job.RequestHash {
			return TicketRecord{}, false, ErrIdempotencyConflict
		}
		existingTkt, foundTkt, err := getTicketByJobIDTx(ctx, tx, serverID, existingJob.ID)
		if err != nil {
			return TicketRecord{}, false, err
		}
		if foundTkt {
			_ = tx.Commit()
			existingTkt.Job = &existingJob
			return existingTkt, true, nil
		}
	}

	var curRev int64
	var submittedMs sql.NullInt64
	err = tx.QueryRowContext(ctx, `
		SELECT revision, submitted_at
		FROM tickets
		WHERE id = ? AND server_id = ?
	`, ticketID, serverID).Scan(&curRev, &submittedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return TicketRecord{}, false, sql.ErrNoRows
	}
	if err != nil {
		return TicketRecord{}, false, err
	}
	if submittedMs.Valid {
		return TicketRecord{}, false, ErrTicketAlreadySubmitted
	}
	if expectedRevision > 0 && curRev != expectedRevision {
		return TicketRecord{}, false, ErrTicketRevisionMismatch
	}

	now := time.Now().UTC()
	if job.ID == "" {
		id, err := newRandomPrefixedID("job_")
		if err != nil {
			return TicketRecord{}, false, err
		}
		job.ID = id
	}
	job.CreatedAt = now
	if job.AvailableAt.IsZero() {
		job.AvailableAt = now
	}
	if err := insertJobTx(ctx, tx, job); err != nil {
		return TicketRecord{}, false, err
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE tickets
		SET config_json = ?, review_json = ?, revision = ?, submitted_at = ?,
		    job_id = ?, target_snapshot = ?, execution_role = ?, updated_at = ?
		WHERE id = ? AND server_id = ? AND submitted_at IS NULL
	`,
		configJSON, reviewJSON, curRev+1, now.UnixMilli(),
		job.ID, targetSnapshot, executionRole, now.UnixMilli(),
		ticketID, serverID,
	)
	if err != nil {
		return TicketRecord{}, false, err
	}

	auditEvt.JobID = job.ID
	auditEvt.CreatedAt = now
	if err := insertAuditTx(ctx, tx, auditEvt); err != nil {
		return TicketRecord{}, false, err
	}

	if err := tx.Commit(); err != nil {
		return TicketRecord{}, false, err
	}
	out, _, err := s.GetTicket(ctx, serverID, ticketID)
	return out, false, err
}

// PromoteQueuedJobNow sets available_at = now on a queued job (manual trigger or early run of scheduled rollout).
func (s *TicketStore) PromoteQueuedJobNow(ctx context.Context, serverID, jobID string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE jobs
		SET available_at = ?
		WHERE id = ? AND server_id = ? AND status = 'queued'
	`, now.UTC().UnixMilli(), jobID, serverID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RequestCancelJob handles cancellation according to spec 4.2:
// - If status == 'queued', transitions immediately to 'cancelled' and appends an audit event.
// - If status == 'running', sets cancel_requested_at = now so the active worker aborts the tx and confirms rollback.
func (s *TicketStore) RequestCancelJob(
	ctx context.Context,
	serverID, jobID, actor string,
	now time.Time,
) (JobRecord, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return JobRecord{}, false, err
	}
	defer tx.Rollback()

	job, found, err := getJobByIDTx(ctx, tx, serverID, jobID)
	if err != nil || !found {
		return JobRecord{}, found, err
	}

	nowMs := now.UTC().UnixMilli()
	switch job.Status {
	case "queued":
		_, err = tx.ExecContext(ctx, `
			UPDATE jobs
			SET status = 'cancelled',
			    cancel_requested_at = ?,
			    finished_at = ?,
			    duration_ms = 0,
			    ephemeral_secret_ciphertext = NULL
			WHERE id = ? AND server_id = ? AND status = 'queued'
		`, nowMs, nowMs, jobID, serverID)
		if err != nil {
			return JobRecord{}, false, err
		}
		_ = insertAuditTx(ctx, tx, AuditEventRecord{
			ServerID:       serverID,
			DatabaseID:     job.DatabaseID,
			JobID:          job.ID,
			ActorType:      "admin",
			ActorName:      actor,
			Action:         "ticket.cancelled",
			Outcome:        "succeeded",
			Target:         serverID,
			TargetSnapshot: job.TargetSnapshot,
			Detail:         fmt.Sprintf("Cancelled queued job %s before execution started", job.ID),
			CreatedAt:      now.UTC(),
		})
	case "running":
		if job.CancelRequestedAt == nil {
			_, err = tx.ExecContext(ctx, `
				UPDATE jobs
				SET cancel_requested_at = ?
				WHERE id = ? AND server_id = ? AND status = 'running'
			`, nowMs, jobID, serverID)
			if err != nil {
				return JobRecord{}, false, err
			}
		}
	}

	updated, _, err := getJobByIDTx(ctx, tx, serverID, jobID)
	if err != nil {
		return JobRecord{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return JobRecord{}, false, err
	}
	return updated, true, nil
}

// CancelIfQueued cancels a job strictly if it has not yet been claimed (status = 'queued'),
// wiping any ephemeral secret ciphertext. If the job is already running or finished, it is left untouched.
func (s *TicketStore) CancelIfQueued(
	ctx context.Context,
	serverID, jobID, actor, detail string,
	now time.Time,
) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	job, found, err := getJobByIDTx(ctx, tx, serverID, jobID)
	if err != nil || !found || job.Status != "queued" {
		return false, err
	}

	nowMs := now.UTC().UnixMilli()
	res, err := tx.ExecContext(ctx, `
		UPDATE jobs
		SET status = 'cancelled',
		    cancel_requested_at = ?,
		    finished_at = ?,
		    duration_ms = 0,
		    ephemeral_secret_ciphertext = NULL
		WHERE id = ? AND server_id = ? AND status = 'queued'
	`, nowMs, nowMs, jobID, serverID)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return false, nil
	}
	if strings.TrimSpace(detail) == "" {
		detail = fmt.Sprintf("Cancelled queued job %s before execution started", job.ID)
	}
	_ = insertAuditTx(ctx, tx, AuditEventRecord{
		ServerID:       serverID,
		DatabaseID:     job.DatabaseID,
		JobID:          job.ID,
		ActorType:      "admin",
		ActorName:      actor,
		Action:         "ticket.cancelled",
		Outcome:        "succeeded",
		Target:         serverID,
		TargetSnapshot: job.TargetSnapshot,
		Detail:         detail,
		CreatedAt:      now.UTC(),
	})
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// ReconcileJob records the administrator's manual verification note on a job in needs_reconciliation
// and transitions its status to 'succeeded' (confirmed committed) or 'failed' (confirmed rolled back / not applied).
func (s *TicketStore) ReconcileJob(
	ctx context.Context,
	serverID, jobID, actor, resolvedStatus, note string,
	now time.Time,
) (JobRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return JobRecord{}, err
	}
	defer tx.Rollback()

	job, found, err := getJobByIDTx(ctx, tx, serverID, jobID)
	if err != nil {
		return JobRecord{}, err
	}
	if !found {
		return JobRecord{}, sql.ErrNoRows
	}
	if job.Status != "needs_reconciliation" {
		return JobRecord{}, fmt.Errorf("job %s is in status %q, not needs_reconciliation", jobID, job.Status)
	}

	nowMs := now.UTC().UnixMilli()
	res, err := tx.ExecContext(ctx, `
		UPDATE jobs
		SET status = ?, reconciled_by = ?, reconciled_at = ?, reconciliation_note = ?,
		    finished_at = COALESCE(finished_at, ?),
		    ephemeral_secret_ciphertext = NULL
		WHERE id = ? AND server_id = ? AND status = 'needs_reconciliation'
	`, resolvedStatus, actor, nowMs, note, nowMs, jobID, serverID)
	if err != nil {
		return JobRecord{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return JobRecord{}, sql.ErrNoRows
	}

	outcome := "succeeded"
	if resolvedStatus != "succeeded" {
		outcome = "failed"
	}
	auditAction := "ticket.reconciled"
	if job.Kind == "backup" {
		auditAction = "backup.reconciled"
		// If a repository initialization/verification job expired into needs_reconciliation while the
		// repository was still in 'verifying', advance the repository status to match the reconciled outcome.
		var repoID, backupAction string
		if scanErr := tx.QueryRowContext(ctx, `
			SELECT repository_id, action FROM backup_runs WHERE job_id = ? AND server_id = ?
		`, job.ID, serverID).Scan(&repoID, &backupAction); scanErr == nil && backupAction == "verify_and_init" {
			if resolvedStatus == "succeeded" {
				_, _ = tx.ExecContext(ctx, `
					UPDATE backup_repositories
					SET status = 'active', verified_at = COALESCE(verified_at, ?), last_error = NULL, updated_at = ?
					WHERE id = ? AND server_id = ? AND status = 'verifying'
				`, nowMs, nowMs, repoID, serverID)
			} else {
				_, _ = tx.ExecContext(ctx, `
					UPDATE backup_repositories
					SET status = 'check_failed', last_error = ?, updated_at = ?
					WHERE id = ? AND server_id = ? AND status = 'verifying'
				`, note, nowMs, repoID, serverID)
			}
		}
	}
	if err := insertAuditTx(ctx, tx, AuditEventRecord{
		ServerID:       serverID,
		DatabaseID:     job.DatabaseID,
		JobID:          job.ID,
		ActorType:      "admin",
		ActorName:      actor,
		Action:         auditAction,
		Outcome:        outcome,
		Target:         serverID,
		TargetSnapshot: job.TargetSnapshot,
		Detail:         fmt.Sprintf("Manually reconciled job %s as %s: %s", job.ID, resolvedStatus, note),
		CreatedAt:      now.UTC(),
	}); err != nil {
		return JobRecord{}, err
	}

	updated, _, err := getJobByIDTx(ctx, tx, serverID, jobID)
	if err != nil {
		return JobRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return JobRecord{}, err
	}
	return updated, nil
}

// RecoverOrphanedRunningJobs marks any previously claimed 'running' write jobs whose lease
// belonged to a crashed process (or expired lease) as 'needs_reconciliation' (never auto-replayed!).
func (s *TicketStore) RecoverOrphanedRunningJobs(ctx context.Context, currentOwner string, now time.Time) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	nowMs := now.UTC().UnixMilli()
	rows, err := tx.QueryContext(ctx, `
		SELECT id, server_id, COALESCE(database_id, ''), target_snapshot
		FROM jobs
		WHERE kind = 'ticket'
		  AND status = 'running'
		  AND (lease_owner IS NULL OR lease_owner <> ? OR lease_expires_at < ?)
	`, currentOwner, nowMs)
	if err != nil {
		return 0, err
	}
	type orphan struct {
		id, serverID, dbID, snapshot string
	}
	var orphans []orphan
	for rows.Next() {
		var o orphan
		if err := rows.Scan(&o.id, &o.serverID, &o.dbID, &o.snapshot); err != nil {
			rows.Close()
			return 0, err
		}
		orphans = append(orphans, o)
	}
	rows.Close()

	for _, o := range orphans {
		_, err := tx.ExecContext(ctx, `
			UPDATE jobs
			SET status = 'needs_reconciliation',
			    finished_at = COALESCE(finished_at, ?),
			    error_code = COALESCE(error_code, 'outcome_uncertain'),
			    error_summary = COALESCE(error_summary, 'Execution interrupted or commit acknowledgement lost; inspect target database before reconciling.'),
			    ephemeral_secret_ciphertext = NULL
			WHERE id = ? AND status = 'running'
		`, nowMs, o.id)
		if err != nil {
			return 0, err
		}
		_ = insertAuditTx(ctx, tx, AuditEventRecord{
			ServerID:       o.serverID,
			DatabaseID:     o.dbID,
			JobID:          o.id,
			ActorType:      "system",
			ActorName:      "recovery",
			Action:         "ticket.needs_reconciliation",
			Outcome:        "failed",
			Target:         o.serverID,
			TargetSnapshot: o.snapshot,
			Detail:         fmt.Sprintf("Marked interrupted running job %s as needs_reconciliation without auto-replay", o.id),
			CreatedAt:      now.UTC(),
		})
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int64(len(orphans)), nil
}

// ClaimNextRunnable atomically claims the oldest runnable queued job whose server has NO other
// currently running side-effecting job (enforcing per-server serial write execution).
func (s *TicketStore) ClaimNextRunnable(
	ctx context.Context,
	leaseOwner string,
	leaseTTL time.Duration,
	now time.Time,
) (JobRecord, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return JobRecord{}, false, err
	}
	defer tx.Rollback()

	nowMs := now.UTC().UnixMilli()
	var candidateID, candidateServerID string
	err = tx.QueryRowContext(ctx, `
		SELECT j.id, j.server_id
		FROM jobs j
		WHERE j.kind = 'ticket'
		  AND j.status = 'queued'
		  AND j.available_at <= ?
		  AND NOT EXISTS (
		      SELECT 1 FROM jobs r
		      WHERE r.server_id = j.server_id
		        AND r.status = 'running'
		  )
		ORDER BY j.available_at ASC, j.created_at ASC
		LIMIT 1
	`, nowMs).Scan(&candidateID, &candidateServerID)
	if errors.Is(err, sql.ErrNoRows) {
		return JobRecord{}, false, nil
	}
	if err != nil {
		return JobRecord{}, false, err
	}

	leaseID, err := newRandomPrefixedID("lse_")
	if err != nil {
		return JobRecord{}, false, err
	}
	expiresMs := now.UTC().Add(leaseTTL).UnixMilli()

	res, err := tx.ExecContext(ctx, `
		UPDATE jobs
		SET status = 'running',
		    claimed_at = ?,
		    lease_id = ?,
		    lease_owner = ?,
		    lease_expires_at = ?
		WHERE id = ? AND status = 'queued'
	`, nowMs, leaseID, leaseOwner, expiresMs, candidateID)
	if err != nil {
		return JobRecord{}, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return JobRecord{}, false, nil
	}

	claimed, found, err := getJobByIDTx(ctx, tx, candidateServerID, candidateID)
	if err != nil || !found {
		return JobRecord{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return JobRecord{}, false, err
	}
	return claimed, true, nil
}

// RenewLease extends lease_expires_at while checking lease_id ownership and returning whether
// cancel_requested_at has been set on this job.
func (s *TicketStore) RenewLease(
	ctx context.Context,
	jobID, leaseID string,
	leaseTTL time.Duration,
	now time.Time,
) (cancelRequested bool, err error) {
	expiresMs := now.UTC().Add(leaseTTL).UnixMilli()
	res, err := s.db.ExecContext(ctx, `
		UPDATE jobs
		SET lease_expires_at = ?
		WHERE id = ? AND status = 'running' AND lease_id = ?
	`, expiresMs, jobID, leaseID)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, ErrJobLeaseLost
	}

	var cancelMs sql.NullInt64
	err = s.db.QueryRowContext(ctx, `SELECT cancel_requested_at FROM jobs WHERE id = ?`, jobID).Scan(&cancelMs)
	if err != nil {
		return false, err
	}
	return cancelMs.Valid, nil
}

// CompleteJob records the terminal outcome of a claimed job after validating lease_id,
// and appends an audit event in the same SQLite transaction.
func (s *TicketStore) CompleteJob(
	ctx context.Context,
	jobID, leaseID, finalStatus string,
	durationMs int64,
	resultJSON, errorCode, errorSummary string,
	auditEvt AuditEventRecord,
	now time.Time,
) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		UPDATE jobs
		SET status = ?,
		    finished_at = ?,
		    duration_ms = ?,
		    result_json = ?,
		    error_code = ?,
		    error_summary = ?,
		    ephemeral_secret_ciphertext = NULL
		WHERE id = ? AND status = 'running' AND lease_id = ?
	`,
		finalStatus,
		now.UTC().UnixMilli(),
		durationMs,
		nullableString(resultJSON),
		nullableString(errorCode),
		nullableString(errorSummary),
		jobID,
		leaseID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrJobLeaseLost
	}

	auditEvt.JobID = jobID
	auditEvt.CreatedAt = now.UTC()
	if err := insertAuditTx(ctx, tx, auditEvt); err != nil {
		return err
	}

	return tx.Commit()
}

// CountActiveJobsByServer returns the number of queued or running jobs for a server (used to guard server retirement).
func (s *TicketStore) CountActiveJobsByServer(ctx context.Context, serverID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(1)
		FROM jobs
		WHERE server_id = ? AND status IN ('queued', 'running')
	`, serverID).Scan(&count)
	return count, err
}

func (s *TicketStore) GetJob(ctx context.Context, serverID, jobID string) (JobRecord, bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return JobRecord{}, false, err
	}
	defer tx.Rollback()
	return getJobByIDTx(ctx, tx, serverID, jobID)
}

func (s *TicketStore) GetTicket(ctx context.Context, serverID, ticketID string) (TicketRecord, bool, error) {
	row := s.db.QueryRowContext(ctx, ticketSelectSQL+` WHERE t.server_id = ? AND t.id = ?`, serverID, ticketID)
	rec, err := scanTicketWithJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return TicketRecord{}, false, nil
	}
	if err != nil {
		return TicketRecord{}, false, err
	}
	return rec, true, nil
}

type TicketFilter struct {
	DatabaseID string
	Kind       string
	Source     string
	Status     string
	Query      string
	Cursor     string // optional keyset cursor "<createdAtMs>:<number>"
	Limit      int
}

type TicketPage struct {
	Tickets    []TicketRecord
	TotalCount int
	HasMore    bool
	NextCursor string
}

func (s *TicketStore) ListTickets(ctx context.Context, serverID string, filter TicketFilter) (TicketPage, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 20
	} else if limit > 100 {
		limit = 100
	}

	var baseClauses []string
	var baseArgs []any
	baseClauses = append(baseClauses, "t.server_id = ?")
	baseArgs = append(baseArgs, serverID)

	if filter.DatabaseID != "" && filter.DatabaseID != "all" {
		baseClauses = append(baseClauses, "t.database_id = ?")
		baseArgs = append(baseArgs, filter.DatabaseID)
	}
	if filter.Kind != "" && filter.Kind != "all" {
		baseClauses = append(baseClauses, "t.kind = ?")
		baseArgs = append(baseArgs, filter.Kind)
	}
	if filter.Source != "" && filter.Source != "all" {
		baseClauses = append(baseClauses, "t.source = ?")
		baseArgs = append(baseArgs, filter.Source)
	}
	if filter.Status != "" && filter.Status != "all" {
		if filter.Status == "draft" {
			baseClauses = append(baseClauses, "t.submitted_at IS NULL")
		} else {
			baseClauses = append(baseClauses, "j.status = ?")
			baseArgs = append(baseArgs, filter.Status)
		}
	}
	if q := strings.TrimSpace(filter.Query); q != "" {
		like := "%" + q + "%"
		baseClauses = append(baseClauses, "(t.title LIKE ? OR t.reason LIKE ? OR CAST(t.number AS TEXT) = ?)")
		baseArgs = append(baseArgs, like, like, strings.TrimPrefix(q, "#"))
	}

	// Total matching ticket count (across all pages for the active filters)
	countSQL := `
		SELECT COUNT(1)
		FROM tickets t
		LEFT JOIN jobs j ON j.id = t.job_id
		WHERE ` + strings.Join(baseClauses, " AND ")
	var totalCount int
	if err := s.db.QueryRowContext(ctx, countSQL, baseArgs...).Scan(&totalCount); err != nil {
		return TicketPage{}, err
	}

	pageClauses := append([]string{}, baseClauses...)
	pageArgs := append([]any{}, baseArgs...)
	if curCreatedMs, curNumber, ok := parseTicketCursor(filter.Cursor); ok {
		pageClauses = append(pageClauses, "(t.created_at < ? OR (t.created_at = ? AND t.number < ?))")
		pageArgs = append(pageArgs, curCreatedMs, curCreatedMs, curNumber)
	}

	// Fetch limit + 1 rows to compute HasMore accurately without an extra query
	pageArgs = append(pageArgs, limit+1)
	query := ticketSelectSQL + " WHERE " + strings.Join(pageClauses, " AND ") + " ORDER BY t.created_at DESC, t.number DESC LIMIT ?"

	rows, err := s.db.QueryContext(ctx, query, pageArgs...)
	if err != nil {
		return TicketPage{}, err
	}
	defer rows.Close()

	out := make([]TicketRecord, 0, limit+1)
	for rows.Next() {
		rec, err := scanTicketWithJob(rows)
		if err != nil {
			return TicketPage{}, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return TicketPage{}, err
	}

	hasMore := false
	nextCursor := ""
	if len(out) > limit {
		hasMore = true
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = fmt.Sprintf("%d:%d", last.CreatedAt.UTC().UnixMilli(), last.Number)
	}

	return TicketPage{
		Tickets:    out,
		TotalCount: totalCount,
		HasMore:    hasMore,
		NextCursor: nextCursor,
	}, nil
}

func parseTicketCursor(raw string) (createdMs int64, number int64, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, 0, false
	}
	parts := strings.SplitN(trimmed, ":", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	ms, err1 := strconv.ParseInt(parts[0], 10, 64)
	num, err2 := strconv.ParseInt(parts[1], 10, 64)
	if err1 != nil || err2 != nil || ms <= 0 || num <= 0 {
		return 0, 0, false
	}
	return ms, num, true
}

const ticketSelectSQL = `
	SELECT
		t.id, t.number, t.server_id, t.database_id, t.database_name, t.kind, t.source, COALESCE(t.action_tag, ''),
		t.title, t.reason, t.sql_text, COALESCE(t.rollback_sql, ''), t.parent_ticket_number,
		t.config_json, t.review_json, t.revision, t.submitted_at, COALESCE(t.job_id, ''),
		COALESCE(t.target_snapshot, ''), t.execution_role, t.created_by, t.created_at, t.updated_at,
		j.id, j.status, j.available_at, j.claimed_at, j.cancel_requested_at, j.finished_at,
		j.duration_ms, COALESCE(j.result_json, ''), COALESCE(j.error_code, ''), COALESCE(j.error_summary, ''),
		COALESCE(j.reconciled_by, ''), j.reconciled_at, COALESCE(j.reconciliation_note, ''), j.created_at
	FROM tickets t
	LEFT JOIN jobs j ON j.id = t.job_id
`

func scanTicketWithJob(r rowScanner) (TicketRecord, error) {
	var rec TicketRecord
	var parentNum, submittedMs sql.NullInt64
	var createdMs, updatedMs int64

	var jID, jStatus sql.NullString
	var jAvailMs, jClaimMs, jCancelMs, jFinMs, jDurMs, jReconMs, jCreatedMs sql.NullInt64
	var jRes, jErrCode, jErrSum, jReconBy, jReconNote sql.NullString

	err := r.Scan(
		&rec.ID, &rec.Number, &rec.ServerID, &rec.DatabaseID, &rec.DatabaseName, &rec.Kind, &rec.Source, &rec.ActionTag,
		&rec.Title, &rec.Reason, &rec.SQLText, &rec.RollbackSQL, &parentNum,
		&rec.ConfigJSON, &rec.ReviewJSON, &rec.Revision, &submittedMs, &rec.JobID,
		&rec.TargetSnapshot, &rec.ExecutionRole, &rec.CreatedBy, &createdMs, &updatedMs,
		&jID, &jStatus, &jAvailMs, &jClaimMs, &jCancelMs, &jFinMs,
		&jDurMs, &jRes, &jErrCode, &jErrSum,
		&jReconBy, &jReconMs, &jReconNote, &jCreatedMs,
	)
	if err != nil {
		return TicketRecord{}, err
	}
	if parentNum.Valid {
		v := parentNum.Int64
		rec.ParentTicketNumber = &v
	}
	if submittedMs.Valid {
		t := time.UnixMilli(submittedMs.Int64).UTC()
		rec.SubmittedAt = &t
	}
	rec.CreatedAt = time.UnixMilli(createdMs).UTC()
	rec.UpdatedAt = time.UnixMilli(updatedMs).UTC()

	if jID.Valid && jID.String != "" {
		job := JobRecord{
			ID:                 jID.String,
			ServerID:           rec.ServerID,
			DatabaseID:         rec.DatabaseID,
			Kind:               "ticket",
			Status:             jStatus.String,
			TargetSnapshot:     rec.TargetSnapshot,
			ResultJSON:         jRes.String,
			ErrorCode:          jErrCode.String,
			ErrorSummary:       jErrSum.String,
			ReconciledBy:       jReconBy.String,
			ReconciliationNote: jReconNote.String,
		}
		if jAvailMs.Valid {
			job.AvailableAt = time.UnixMilli(jAvailMs.Int64).UTC()
		}
		if jClaimMs.Valid {
			t := time.UnixMilli(jClaimMs.Int64).UTC()
			job.ClaimedAt = &t
		}
		if jCancelMs.Valid {
			t := time.UnixMilli(jCancelMs.Int64).UTC()
			job.CancelRequestedAt = &t
		}
		if jFinMs.Valid {
			t := time.UnixMilli(jFinMs.Int64).UTC()
			job.FinishedAt = &t
		}
		if jDurMs.Valid {
			v := jDurMs.Int64
			job.DurationMs = &v
		}
		if jReconMs.Valid {
			t := time.UnixMilli(jReconMs.Int64).UTC()
			job.ReconciledAt = &t
		}
		if jCreatedMs.Valid {
			job.CreatedAt = time.UnixMilli(jCreatedMs.Int64).UTC()
		}
		rec.Job = &job
	}
	return rec, nil
}

func nextTicketNumberTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	var maxNum sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(number) FROM tickets`).Scan(&maxNum); err != nil {
		return 0, err
	}
	if !maxNum.Valid || maxNum.Int64 < 100 {
		return 101, nil
	}
	return maxNum.Int64 + 1, nil
}

func insertJobTx(ctx context.Context, tx *sql.Tx, job JobRecord) error {
	if job.ActorType == "" {
		job.ActorType = "admin"
	}
	if job.Status == "" {
		job.Status = "queued"
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO jobs (
			id, server_id, database_id, kind, status, actor_type, actor_name,
			operation_key, request_hash, payload, ephemeral_secret_ciphertext,
			target_snapshot, available_at, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		job.ID, job.ServerID, nullableString(job.DatabaseID), job.Kind, job.Status,
		job.ActorType, job.ActorName, job.OperationKey, job.RequestHash,
		job.Payload, nullableString(job.EphemeralSecretCiphertext),
		job.TargetSnapshot, job.AvailableAt.UTC().UnixMilli(), job.CreatedAt.UTC().UnixMilli(),
	)
	return err
}

func insertAuditTx(ctx context.Context, tx *sql.Tx, evt AuditEventRecord) error {
	if evt.ID == "" {
		id, err := newAuditEventID()
		if err != nil {
			return err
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
	_, err := tx.ExecContext(ctx, `
		INSERT INTO audit_events (
			id, server_id, database_id, job_id,
			actor_type, actor_name, action, outcome,
			target, target_snapshot, detail, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		evt.ID, nullableString(evt.ServerID), nullableString(evt.DatabaseID), nullableString(evt.JobID),
		evt.ActorType, evt.ActorName, evt.Action, evt.Outcome,
		evt.Target, nullableString(evt.TargetSnapshot), evt.Detail, evt.CreatedAt.UTC().UnixMilli(),
	)
	return err
}

func getJobByOperationKeyTx(ctx context.Context, tx *sql.Tx, serverID, kind, opKey string) (JobRecord, bool, error) {
	if strings.TrimSpace(opKey) == "" {
		return JobRecord{}, false, nil
	}
	var id string
	err := tx.QueryRowContext(ctx, `
		SELECT id FROM jobs WHERE server_id = ? AND kind = ? AND operation_key = ?
	`, serverID, kind, opKey).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return JobRecord{}, false, nil
	}
	if err != nil {
		return JobRecord{}, false, err
	}
	return getJobByIDTx(ctx, tx, serverID, id)
}

func getTicketByJobIDTx(ctx context.Context, tx *sql.Tx, serverID, jobID string) (TicketRecord, bool, error) {
	row := tx.QueryRowContext(ctx, ticketSelectSQL+` WHERE t.server_id = ? AND t.job_id = ?`, serverID, jobID)
	rec, err := scanTicketWithJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return TicketRecord{}, false, nil
	}
	if err != nil {
		return TicketRecord{}, false, err
	}
	return rec, true, nil
}

func getJobByIDTx(ctx context.Context, tx *sql.Tx, serverID, jobID string) (JobRecord, bool, error) {
	var job JobRecord
	var availMs, createdMs int64
	var claimMs, expMs, cancelMs, finMs, durMs, reconMs sql.NullInt64
	err := tx.QueryRowContext(ctx, `
		SELECT
			id, server_id, COALESCE(database_id, ''), kind, status, actor_type, actor_name,
			operation_key, request_hash, payload, COALESCE(ephemeral_secret_ciphertext, ''), target_snapshot, available_at,
			claimed_at, COALESCE(lease_id, ''), COALESCE(lease_owner, ''), lease_expires_at,
			cancel_requested_at, finished_at, duration_ms, COALESCE(result_json, ''),
			COALESCE(error_code, ''), COALESCE(error_summary, ''),
			COALESCE(reconciled_by, ''), reconciled_at, COALESCE(reconciliation_note, ''), created_at
		FROM jobs
		WHERE id = ? AND (? = '' OR server_id = ?)
	`, jobID, serverID, serverID).Scan(
		&job.ID, &job.ServerID, &job.DatabaseID, &job.Kind, &job.Status, &job.ActorType, &job.ActorName,
		&job.OperationKey, &job.RequestHash, &job.Payload, &job.EphemeralSecretCiphertext, &job.TargetSnapshot, &availMs,
		&claimMs, &job.LeaseID, &job.LeaseOwner, &expMs,
		&cancelMs, &finMs, &durMs, &job.ResultJSON,
		&job.ErrorCode, &job.ErrorSummary,
		&job.ReconciledBy, &reconMs, &job.ReconciliationNote, &createdMs,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return JobRecord{}, false, nil
	}
	if err != nil {
		return JobRecord{}, false, err
	}
	job.AvailableAt = time.UnixMilli(availMs).UTC()
	job.CreatedAt = time.UnixMilli(createdMs).UTC()
	if claimMs.Valid {
		t := time.UnixMilli(claimMs.Int64).UTC()
		job.ClaimedAt = &t
	}
	if expMs.Valid {
		t := time.UnixMilli(expMs.Int64).UTC()
		job.LeaseExpiresAt = &t
	}
	if cancelMs.Valid {
		t := time.UnixMilli(cancelMs.Int64).UTC()
		job.CancelRequestedAt = &t
	}
	if finMs.Valid {
		t := time.UnixMilli(finMs.Int64).UTC()
		job.FinishedAt = &t
	}
	if durMs.Valid {
		v := durMs.Int64
		job.DurationMs = &v
	}
	if reconMs.Valid {
		t := time.UnixMilli(reconMs.Int64).UTC()
		job.ReconciledAt = &t
	}
	return job, true, nil
}

func nullableInt64Ptr(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func newRandomPrefixedID(prefix string) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate %s id: %w", prefix, err)
	}
	return prefix + hex.EncodeToString(raw[:]), nil
}
