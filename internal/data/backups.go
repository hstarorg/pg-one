package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrAgentUnauthorized = errors.New("backup agent token invalid")
	ErrBackupSetNotFound = errors.New("backup set not found")
)

type BackupAgentRecord struct {
	ID                string
	ServerID          string
	TokenPrefix       string
	TokenHash         string
	Hostname          string
	PGBackRestVersion string
	PGDataPath        string
	SystemIdentifier  string
	LastSeenAt        *time.Time
	RotatedAt         time.Time
	CreatedAt         time.Time
}

type BackupRepositoryRecord struct {
	ID            string
	ServerID      string
	Stanza        string
	RepoNumber    int
	Kind          string
	ConfigJSON    string
	CredentialRef string
	RetentionFull int
	WALArchiveOK  bool
	Status        string
	VerifiedAt    *time.Time
	LastInfoAt    *time.Time
	LastError     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	RetiredAt     *time.Time
}

type BackupScheduleRecord struct {
	ID               string
	ServerID         string
	RepositoryID     string
	BackupType       string
	WeekDays         []int
	LocalTime        string
	Timezone         string
	Enabled          bool
	NextRunAt        *time.Time
	LastTriggeredFor *time.Time
	UpdatedAt        time.Time
}

type RestoreDrillRecord struct {
	ID          string
	ServerID    string
	BackupSetID string
	VerifiedBy  string
	VerifiedAt  time.Time
	Outcome     string
	Notes       string
	CreatedAt   time.Time
}

type BackupSetRecord struct {
	ID            string
	ServerID      string
	RepositoryID  string
	Label         string
	BackupType    string
	ParentLabel   string
	StartedAt     time.Time
	StoppedAt     *time.Time
	SizeBytes     int64
	RepoSizeBytes int64
	ArchiveStart  string
	ArchiveStop   string
	Availability  string
	ObservedAt    time.Time
	LatestDrill   *RestoreDrillRecord
}

type BackupRunRecord struct {
	ID                 string
	ServerID           string
	RepositoryID       string
	JobID              string
	ScheduleID         string
	ScheduledFor       *time.Time
	Source             string
	Action             string
	RequestedType      string
	ActualType         string
	BackupSetID        string
	BackupSetLabel     string
	RepositorySnapshot string
	LogExcerpt         string
	SkipReason         string
	CreatedAt          time.Time
	Job                JobRecord
}

type AgentPresenceUpdate struct {
	Hostname          string
	PGBackRestVersion string
	PGDataPath        string
	SystemIdentifier  string
}

type ObservedSetInput struct {
	Label         string
	BackupType    string
	ParentLabel   string
	StartedAtMs   int64
	StoppedAtMs   int64
	SizeBytes     int64
	RepoSizeBytes int64
	ArchiveStart  string
	ArchiveStop   string
	Error         bool
}

type CompleteBackupJobParams struct {
	ServerID       string
	JobID          string
	LeaseID        string
	CommandOK      bool
	WALArchiveOK   bool
	ErrorCode      string
	ErrorSummary   string
	LogExcerpt     string
	ResultJSON     string
	HasSnapshot    bool
	SnapshotSets   []ObservedSetInput
	ProducedLabel  string
	CancelledByReq bool
	Now            time.Time
}

type DueScheduleSlot struct {
	Schedule   BackupScheduleRecord
	Repository BackupRepositoryRecord
	DueAt      time.Time
}

type BackupStore struct {
	db *sql.DB
}

func NewBackupStore(db *sql.DB) *BackupStore {
	return &BackupStore{db: db}
}

// ============================================================================
// Agent Token & Presence
// ============================================================================

func (s *BackupStore) GetAgentByServer(ctx context.Context, serverID string) (BackupAgentRecord, bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT
			id, server_id, token_prefix, token_hash,
			COALESCE(hostname, ''), COALESCE(pgbackrest_version, ''),
			COALESCE(pg_data_path, ''), COALESCE(system_identifier, ''),
			last_seen_at, rotated_at, created_at
		FROM backup_agents
		WHERE server_id = ?
	`, serverID)
	rec, err := scanBackupAgent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return BackupAgentRecord{}, false, nil
	}
	if err != nil {
		return BackupAgentRecord{}, false, err
	}
	return rec, true, nil
}

func (s *BackupStore) UpsertAgentToken(
	ctx context.Context,
	serverID, tokenPrefix, tokenHash string,
	auditEvt AuditEventRecord,
	now time.Time,
) (BackupAgentRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BackupAgentRecord{}, err
	}
	defer tx.Rollback()

	nowMs := now.UTC().UnixMilli()
	var existingID string
	err = tx.QueryRowContext(ctx, `SELECT id FROM backup_agents WHERE server_id = ?`, serverID).Scan(&existingID)
	if errors.Is(err, sql.ErrNoRows) {
		newID, idErr := newRandomPrefixedID("agt_")
		if idErr != nil {
			return BackupAgentRecord{}, idErr
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO backup_agents (
				id, server_id, token_prefix, token_hash, rotated_at, created_at
			) VALUES (?, ?, ?, ?, ?, ?)
		`, newID, serverID, tokenPrefix, tokenHash, nowMs, nowMs)
		if err != nil {
			return BackupAgentRecord{}, err
		}
	} else if err != nil {
		return BackupAgentRecord{}, err
	} else {
		_, err = tx.ExecContext(ctx, `
			UPDATE backup_agents
			SET token_prefix = ?, token_hash = ?, rotated_at = ?
			WHERE server_id = ?
		`, tokenPrefix, tokenHash, nowMs, serverID)
		if err != nil {
			return BackupAgentRecord{}, err
		}
	}

	auditEvt.CreatedAt = now.UTC()
	if err := insertAuditTx(ctx, tx, auditEvt); err != nil {
		return BackupAgentRecord{}, err
	}

	row := tx.QueryRowContext(ctx, `
		SELECT
			id, server_id, token_prefix, token_hash,
			COALESCE(hostname, ''), COALESCE(pgbackrest_version, ''),
			COALESCE(pg_data_path, ''), COALESCE(system_identifier, ''),
			last_seen_at, rotated_at, created_at
		FROM backup_agents
		WHERE server_id = ?
	`, serverID)
	rec, err := scanBackupAgent(row)
	if err != nil {
		return BackupAgentRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return BackupAgentRecord{}, err
	}
	return rec, nil
}

func (s *BackupStore) AuthenticateAndTouchAgent(
	ctx context.Context,
	tokenHash string,
	presence AgentPresenceUpdate,
	now time.Time,
) (BackupAgentRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BackupAgentRecord{}, err
	}
	defer tx.Rollback()

	row := tx.QueryRowContext(ctx, `
		SELECT
			id, server_id, token_prefix, token_hash,
			COALESCE(hostname, ''), COALESCE(pgbackrest_version, ''),
			COALESCE(pg_data_path, ''), COALESCE(system_identifier, ''),
			last_seen_at, rotated_at, created_at
		FROM backup_agents
		WHERE token_hash = ?
	`, tokenHash)
	rec, err := scanBackupAgent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return BackupAgentRecord{}, ErrAgentUnauthorized
	}
	if err != nil {
		return BackupAgentRecord{}, err
	}

	// Reject agent tokens bound to a retired server.
	var retiredMs sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT retired_at FROM servers WHERE id = ?`, rec.ServerID).Scan(&retiredMs); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return BackupAgentRecord{}, ErrAgentUnauthorized
		}
		return BackupAgentRecord{}, err
	}
	if retiredMs.Valid {
		return BackupAgentRecord{}, ErrAgentUnauthorized
	}

	host := firstNonEmptyStr(presence.Hostname, rec.Hostname)
	ver := firstNonEmptyStr(presence.PGBackRestVersion, rec.PGBackRestVersion)
	pgData := firstNonEmptyStr(presence.PGDataPath, rec.PGDataPath)
	sysID := firstNonEmptyStr(presence.SystemIdentifier, rec.SystemIdentifier)
	nowMs := now.UTC().UnixMilli()

	_, err = tx.ExecContext(ctx, `
		UPDATE backup_agents
		SET hostname = ?,
		    pgbackrest_version = ?,
		    pg_data_path = ?,
		    system_identifier = ?,
		    last_seen_at = ?
		WHERE id = ?
	`, nullableString(host), nullableString(ver), nullableString(pgData), nullableString(sysID), nowMs, rec.ID)
	if err != nil {
		return BackupAgentRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return BackupAgentRecord{}, err
	}
	rec.Hostname = host
	rec.PGBackRestVersion = ver
	rec.PGDataPath = pgData
	rec.SystemIdentifier = sysID
	seen := now.UTC()
	rec.LastSeenAt = &seen
	return rec, nil
}

// ============================================================================
// Repositories & Schedules
// ============================================================================

func (s *BackupStore) GetActiveRepository(ctx context.Context, serverID string) (BackupRepositoryRecord, bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT
			id, server_id, stanza, repo_number, kind, config_json,
			COALESCE(credential_ref, ''), retention_full, wal_archive_ok,
			status, verified_at, last_info_at, COALESCE(last_error, ''),
			created_at, updated_at, retired_at
		FROM backup_repositories
		WHERE server_id = ? AND retired_at IS NULL
	`, serverID)
	rec, err := scanBackupRepository(row)
	if errors.Is(err, sql.ErrNoRows) {
		return BackupRepositoryRecord{}, false, nil
	}
	if err != nil {
		return BackupRepositoryRecord{}, false, err
	}
	return rec, true, nil
}

func (s *BackupStore) ListRetiredRepositories(ctx context.Context, serverID string) ([]BackupRepositoryRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			id, server_id, stanza, repo_number, kind, config_json,
			COALESCE(credential_ref, ''), retention_full, wal_archive_ok,
			status, verified_at, last_info_at, COALESCE(last_error, ''),
			created_at, updated_at, retired_at
		FROM backup_repositories
		WHERE server_id = ? AND retired_at IS NOT NULL
		ORDER BY retired_at DESC
	`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []BackupRepositoryRecord
	for rows.Next() {
		rec, err := scanBackupRepository(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// SaveRepository updates the active repository in place when replaceActive is false
// (e.g. retention adjustment on the same storage target), or retires the existing
// repository (marking any queued jobs targeting the old repository as skipped) and
// creates a fresh `unconfigured` repository row when replaceActive is true.
func (s *BackupStore) SaveRepository(
	ctx context.Context,
	rec BackupRepositoryRecord,
	replaceActive bool,
	auditEvt AuditEventRecord,
	now time.Time,
) (BackupRepositoryRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BackupRepositoryRecord{}, err
	}
	defer tx.Rollback()

	nowMs := now.UTC().UnixMilli()
	var curID string
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM backup_repositories WHERE server_id = ? AND retired_at IS NULL
	`, rec.ServerID).Scan(&curID)
	hasExisting := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return BackupRepositoryRecord{}, err
	}

	if hasExisting && !replaceActive {
		_, err = tx.ExecContext(ctx, `
			UPDATE backup_repositories
			SET config_json = ?,
			    credential_ref = ?,
			    retention_full = ?,
			    updated_at = ?
			WHERE id = ? AND server_id = ?
		`, rec.ConfigJSON, nullableString(rec.CredentialRef), rec.RetentionFull, nowMs, curID, rec.ServerID)
		if err != nil {
			return BackupRepositoryRecord{}, err
		}
		rec.ID = curID
	} else {
		if hasExisting {
			// Retire previous active repository, disable its schedules, and skip any queued backup runs targeting it.
			if _, err := tx.ExecContext(ctx, `
				UPDATE backup_repositories SET retired_at = ?, updated_at = ? WHERE id = ?
			`, nowMs, nowMs, curID); err != nil {
				return BackupRepositoryRecord{}, err
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE backup_schedules SET enabled = 0, next_run_at = NULL, updated_at = ? WHERE repository_id = ?
			`, nowMs, curID); err != nil {
				return BackupRepositoryRecord{}, err
			}
			if err := skipQueuedRunsForRetiredRepoTx(ctx, tx, rec.ServerID, curID, nowMs); err != nil {
				return BackupRepositoryRecord{}, err
			}
		}

		newID, idErr := newRandomPrefixedID("rep_")
		if idErr != nil {
			return BackupRepositoryRecord{}, idErr
		}
		rec.ID = newID
		if rec.RepoNumber <= 0 {
			rec.RepoNumber = 1
		}
		rec.Status = "unconfigured"
		_, err = tx.ExecContext(ctx, `
			INSERT INTO backup_repositories (
				id, server_id, stanza, repo_number, kind, config_json,
				credential_ref, retention_full, wal_archive_ok, status,
				created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 'unconfigured', ?, ?)
		`,
			rec.ID, rec.ServerID, rec.Stanza, rec.RepoNumber, rec.Kind, rec.ConfigJSON,
			nullableString(rec.CredentialRef), rec.RetentionFull, nowMs, nowMs,
		)
		if err != nil {
			return BackupRepositoryRecord{}, err
		}
	}

	auditEvt.CreatedAt = now.UTC()
	if err := insertAuditTx(ctx, tx, auditEvt); err != nil {
		return BackupRepositoryRecord{}, err
	}

	row := tx.QueryRowContext(ctx, `
		SELECT
			id, server_id, stanza, repo_number, kind, config_json,
			COALESCE(credential_ref, ''), retention_full, wal_archive_ok,
			status, verified_at, last_info_at, COALESCE(last_error, ''),
			created_at, updated_at, retired_at
		FROM backup_repositories
		WHERE id = ?
	`, rec.ID)
	saved, err := scanBackupRepository(row)
	if err != nil {
		return BackupRepositoryRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return BackupRepositoryRecord{}, err
	}
	return saved, nil
}

func skipQueuedRunsForRetiredRepoTx(ctx context.Context, tx *sql.Tx, serverID, repoID string, nowMs int64) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT br.id, br.job_id, j.status, j.target_snapshot
		FROM backup_runs br
		JOIN jobs j ON j.id = br.job_id
		WHERE br.server_id = ? AND br.repository_id = ? AND j.status IN ('queued', 'needs_reconciliation')
	`, serverID, repoID)
	if err != nil {
		return err
	}
	type pendingItem struct {
		runID, jobID, status, snapshot string
	}
	var pending []pendingItem
	for rows.Next() {
		var p pendingItem
		if err := rows.Scan(&p.runID, &p.jobID, &p.status, &p.snapshot); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, p)
	}
	rows.Close()

	skipReason := "Target backup repository was replaced before this queued run started."
	reconNote := "Closed because the target backup repository was replaced by an administrator."
	for _, p := range pending {
		if p.status == "queued" {
			if _, err := tx.ExecContext(ctx, `
				UPDATE jobs
				SET status = 'skipped', finished_at = ?, error_code = 'repository_replaced', error_summary = ?
				WHERE id = ? AND status = 'queued'
			`, nowMs, skipReason, p.jobID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE backup_runs SET skip_reason = ? WHERE id = ?
			`, skipReason, p.runID); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `
				UPDATE jobs
				SET status = 'failed',
				    reconciled_by = 'system',
				    reconciled_at = ?,
				    reconciliation_note = ?
				WHERE id = ? AND status = 'needs_reconciliation'
			`, nowMs, reconNote, p.jobID); err != nil {
				return err
			}
			_ = insertAuditTx(ctx, tx, AuditEventRecord{
				ServerID:       serverID,
				JobID:          p.jobID,
				ActorType:      "system",
				ActorName:      "system",
				Action:         "backup.reconciled",
				Outcome:        "failed",
				Target:         serverID,
				TargetSnapshot: p.snapshot,
				Detail:         reconNote,
				CreatedAt:      time.UnixMilli(nowMs).UTC(),
			})
		}
	}
	return nil
}

func (s *BackupStore) ListSchedules(ctx context.Context, serverID, repositoryID string) ([]BackupScheduleRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			id, server_id, repository_id, backup_type, week_days_json,
			local_time, timezone, enabled, next_run_at, last_triggered_for, updated_at
		FROM backup_schedules
		WHERE server_id = ? AND repository_id = ?
		ORDER BY CASE backup_type WHEN 'full' THEN 0 ELSE 1 END
	`, serverID, repositoryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []BackupScheduleRecord
	for rows.Next() {
		rec, err := scanBackupSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *BackupStore) SaveSchedules(
	ctx context.Context,
	serverID, repositoryID string,
	schedules []BackupScheduleRecord,
	auditEvt AuditEventRecord,
	now time.Time,
) ([]BackupScheduleRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	nowMs := now.UTC().UnixMilli()
	keepTypes := make(map[string]bool, len(schedules))
	for _, item := range schedules {
		keepTypes[item.BackupType] = true
		daysBytes, _ := json.Marshal(item.WeekDays)
		var nextMs any
		if item.Enabled && item.NextRunAt != nil {
			nextMs = item.NextRunAt.UTC().UnixMilli()
		}
		enabledInt := 0
		if item.Enabled {
			enabledInt = 1
		}

		var existingID string
		err := tx.QueryRowContext(ctx, `
			SELECT id FROM backup_schedules WHERE repository_id = ? AND backup_type = ?
		`, repositoryID, item.BackupType).Scan(&existingID)
		if errors.Is(err, sql.ErrNoRows) {
			newID, idErr := newRandomPrefixedID("sch_")
			if idErr != nil {
				return nil, idErr
			}
			_, err = tx.ExecContext(ctx, `
				INSERT INTO backup_schedules (
					id, server_id, repository_id, backup_type, week_days_json,
					local_time, timezone, enabled, next_run_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, newID, serverID, repositoryID, item.BackupType, string(daysBytes),
				item.LocalTime, item.Timezone, enabledInt, nextMs, nowMs)
			if err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		} else {
			_, err = tx.ExecContext(ctx, `
				UPDATE backup_schedules
				SET week_days_json = ?,
				    local_time = ?,
				    timezone = ?,
				    enabled = ?,
				    next_run_at = ?,
				    updated_at = ?
				WHERE id = ? AND server_id = ?
			`, string(daysBytes), item.LocalTime, item.Timezone, enabledInt, nextMs, nowMs, existingID, serverID)
			if err != nil {
				return nil, err
			}
		}
	}

	for _, bt := range []string{"full", "diff"} {
		if !keepTypes[bt] {
			_, err := tx.ExecContext(ctx, `
				UPDATE backup_schedules SET enabled = 0, next_run_at = NULL, updated_at = ?
				WHERE repository_id = ? AND backup_type = ?
			`, nowMs, repositoryID, bt)
			if err != nil {
				return nil, err
			}
		}
	}

	auditEvt.CreatedAt = now.UTC()
	if err := insertAuditTx(ctx, tx, auditEvt); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.ListSchedules(ctx, serverID, repositoryID)
}

// ============================================================================
// Enqueueing Backup Runs & Scheduler Operations
// ============================================================================

func (s *BackupStore) EnqueueRun(
	ctx context.Context,
	run BackupRunRecord,
	job JobRecord,
	markRepoVerifying bool,
	auditEvt AuditEventRecord,
	now time.Time,
) (BackupRunRecord, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BackupRunRecord{}, false, err
	}
	defer tx.Rollback()

	existingJob, found, err := getJobByOperationKeyTx(ctx, tx, job.ServerID, "backup", job.OperationKey)
	if err != nil {
		return BackupRunRecord{}, false, err
	}
	if found {
		if existingJob.RequestHash != job.RequestHash {
			return BackupRunRecord{}, false, ErrIdempotencyConflict
		}
		existingRun, runFound, runErr := getRunByJobIDTx(ctx, tx, job.ServerID, existingJob.ID)
		if runErr != nil || !runFound {
			return BackupRunRecord{}, false, runErr
		}
		return existingRun, true, nil
	}

	jobID, err := newRandomPrefixedID("job_")
	if err != nil {
		return BackupRunRecord{}, false, err
	}
	runID, err := newRandomPrefixedID("bkr_")
	if err != nil {
		return BackupRunRecord{}, false, err
	}

	nowUTC := now.UTC()
	job.ID = jobID
	job.Kind = "backup"
	if job.Status == "" {
		job.Status = "queued"
	}
	if job.AvailableAt.IsZero() {
		job.AvailableAt = nowUTC
	}
	job.CreatedAt = nowUTC

	if err := insertJobTx(ctx, tx, job); err != nil {
		return BackupRunRecord{}, false, err
	}
	if job.Status == "skipped" {
		nowMs := nowUTC.UnixMilli()
		if _, err := tx.ExecContext(ctx, `
			UPDATE jobs SET finished_at = ?, error_code = ?, error_summary = ? WHERE id = ?
		`, nowMs, nullableString(job.ErrorCode), nullableString(job.ErrorSummary), job.ID); err != nil {
			return BackupRunRecord{}, false, err
		}
	}

	run.ID = runID
	run.JobID = jobID
	run.CreatedAt = nowUTC
	var schedForMs any
	if run.ScheduledFor != nil {
		schedForMs = run.ScheduledFor.UTC().UnixMilli()
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO backup_runs (
			id, server_id, repository_id, job_id, schedule_id, scheduled_for,
			source, action, requested_type, actual_type, backup_set_id, repository_snapshot,
			skip_reason, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		run.ID, run.ServerID, run.RepositoryID, run.JobID,
		nullableString(run.ScheduleID), schedForMs,
		run.Source, run.Action, nullableString(run.RequestedType), nullableString(run.ActualType),
		nullableString(run.BackupSetID), run.RepositorySnapshot, nullableString(run.SkipReason), nowUTC.UnixMilli(),
	)
	if err != nil {
		return BackupRunRecord{}, false, err
	}

	if markRepoVerifying {
		_, err = tx.ExecContext(ctx, `
			UPDATE backup_repositories
			SET status = CASE WHEN status = 'active' THEN 'active' ELSE 'verifying' END,
			    updated_at = ?
			WHERE id = ? AND server_id = ?
		`, nowUTC.UnixMilli(), run.RepositoryID, run.ServerID)
		if err != nil {
			return BackupRunRecord{}, false, err
		}
	}

	auditEvt.JobID = jobID
	auditEvt.CreatedAt = nowUTC
	if err := insertAuditTx(ctx, tx, auditEvt); err != nil {
		return BackupRunRecord{}, false, err
	}

	created, _, err := getRunByJobIDTx(ctx, tx, run.ServerID, jobID)
	if err != nil {
		return BackupRunRecord{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return BackupRunRecord{}, false, err
	}
	return created, false, nil
}

// ListDueSchedules returns enabled schedules on non-retired repositories/servers whose next_run_at <= now.
// Ordered so 'full' runs come before 'diff' runs on the same repository and timestamp (Full wins same-slot conflict).
func (s *BackupStore) ListDueSchedules(ctx context.Context, now time.Time) ([]DueScheduleSlot, error) {
	nowMs := now.UTC().UnixMilli()
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			sc.id, sc.server_id, sc.repository_id, sc.backup_type, sc.week_days_json,
			sc.local_time, sc.timezone, sc.enabled, sc.next_run_at, sc.last_triggered_for, sc.updated_at,
			rp.id, rp.server_id, rp.stanza, rp.repo_number, rp.kind, rp.config_json,
			COALESCE(rp.credential_ref, ''), rp.retention_full, rp.wal_archive_ok,
			rp.status, rp.verified_at, rp.last_info_at, COALESCE(rp.last_error, ''),
			rp.created_at, rp.updated_at, rp.retired_at
		FROM backup_schedules sc
		JOIN backup_repositories rp ON rp.id = sc.repository_id AND rp.server_id = sc.server_id
		JOIN servers sv ON sv.id = sc.server_id
		WHERE sc.enabled = 1
		  AND sc.next_run_at IS NOT NULL
		  AND sc.next_run_at <= ?
		  AND rp.retired_at IS NULL
		  AND sv.retired_at IS NULL
		ORDER BY sc.next_run_at ASC, CASE sc.backup_type WHEN 'full' THEN 0 ELSE 1 END
	`, nowMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DueScheduleSlot
	for rows.Next() {
		var sc BackupScheduleRecord
		var daysJSON string
		var enabledInt int
		var nextMs, lastTrigMs sql.NullInt64
		var scUpdatedMs int64

		var rp BackupRepositoryRecord
		var walOK int
		var verMs, infoMs, retMs sql.NullInt64
		var rpCreatedMs, rpUpdatedMs int64

		if err := rows.Scan(
			&sc.ID, &sc.ServerID, &sc.RepositoryID, &sc.BackupType, &daysJSON,
			&sc.LocalTime, &sc.Timezone, &enabledInt, &nextMs, &lastTrigMs, &scUpdatedMs,
			&rp.ID, &rp.ServerID, &rp.Stanza, &rp.RepoNumber, &rp.Kind, &rp.ConfigJSON,
			&rp.CredentialRef, &rp.RetentionFull, &walOK,
			&rp.Status, &verMs, &infoMs, &rp.LastError,
			&rpCreatedMs, &rpUpdatedMs, &retMs,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(daysJSON), &sc.WeekDays)
		sc.Enabled = enabledInt == 1
		sc.UpdatedAt = time.UnixMilli(scUpdatedMs).UTC()
		var dueAt time.Time
		if nextMs.Valid {
			t := time.UnixMilli(nextMs.Int64).UTC()
			sc.NextRunAt = &t
			dueAt = t
		}
		if lastTrigMs.Valid {
			t := time.UnixMilli(lastTrigMs.Int64).UTC()
			sc.LastTriggeredFor = &t
		}
		rp.WALArchiveOK = walOK == 1
		rp.CreatedAt = time.UnixMilli(rpCreatedMs).UTC()
		rp.UpdatedAt = time.UnixMilli(rpUpdatedMs).UTC()
		if verMs.Valid {
			t := time.UnixMilli(verMs.Int64).UTC()
			rp.VerifiedAt = &t
		}
		if infoMs.Valid {
			t := time.UnixMilli(infoMs.Int64).UTC()
			rp.LastInfoAt = &t
		}
		out = append(out, DueScheduleSlot{
			Schedule:   sc,
			Repository: rp,
			DueAt:      dueAt,
		})
	}
	return out, rows.Err()
}

// AdvanceScheduleMissedWindow updates next_run_at to a future instant without enqueueing catch-up runs
// (used on process startup when next_run_at fell behind during downtime) and records a single audit summary.
func (s *BackupStore) AdvanceScheduleMissedWindow(
	ctx context.Context,
	scheduleID string,
	missedFrom, nextRunAt time.Time,
	auditEvt AuditEventRecord,
	now time.Time,
) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		UPDATE backup_schedules
		SET next_run_at = ?, updated_at = ?
		WHERE id = ?
	`, nextRunAt.UTC().UnixMilli(), now.UTC().UnixMilli(), scheduleID)
	if err != nil {
		return err
	}
	_ = missedFrom
	auditEvt.CreatedAt = now.UTC()
	if err := insertAuditTx(ctx, tx, auditEvt); err != nil {
		return err
	}
	return tx.Commit()
}

// TriggerScheduledSlot atomically advances schedule.next_run_at and inserts either a `queued` backup run
// or a `skipped` backup run (when the repository is not active, another backup/write job is already running
// or queued on this server, a Full backup already claimed the exact same schedule slot, or an earlier backup
// is awaiting reconciliation).
func (s *BackupStore) TriggerScheduledSlot(
	ctx context.Context,
	slot DueScheduleSlot,
	nextRunAt time.Time,
	payloadJSON, targetSnapshotJSON string,
	now time.Time,
) (queued bool, run BackupRunRecord, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, BackupRunRecord{}, err
	}
	defer tx.Rollback()

	dueMs := slot.DueAt.UTC().UnixMilli()
	nowMs := now.UTC().UnixMilli()

	// Guard against duplicate firing if schedule was already advanced concurrently.
	res, err := tx.ExecContext(ctx, `
		UPDATE backup_schedules
		SET next_run_at = ?, last_triggered_for = ?, updated_at = ?
		WHERE id = ? AND enabled = 1 AND next_run_at = ?
	`, nextRunAt.UTC().UnixMilli(), dueMs, nowMs, slot.Schedule.ID, dueMs)
	if err != nil {
		return false, BackupRunRecord{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, BackupRunRecord{}, nil
	}

	// Determine whether this scheduled slot can run or must be recorded as skipped.
	var skipReason, skipCode string
	if slot.Repository.Status != "active" {
		skipCode = "repository_not_ready"
		skipReason = fmt.Sprintf("Scheduled %s backup skipped because repository status is %q.", slot.Schedule.BackupType, slot.Repository.Status)
	}
	if skipReason == "" && slot.Schedule.BackupType == "diff" {
		// Same-slot Full priority: if a Full schedule already triggered for this exact timestamp, skip Diff.
		var sameSlotFull int
		_ = tx.QueryRowContext(ctx, `
			SELECT COUNT(1)
			FROM backup_runs
			WHERE repository_id = ? AND scheduled_for = ? AND requested_type = 'full'
		`, slot.Repository.ID, dueMs).Scan(&sameSlotFull)
		if sameSlotFull > 0 {
			skipCode = "superseded_by_full"
			skipReason = "Differential schedule coincided with a scheduled Full backup slot; Full backup takes precedence."
		}
	}
	if skipReason == "" {
		var reconCount int
		_ = tx.QueryRowContext(ctx, `
			SELECT COUNT(1)
			FROM jobs j
			JOIN backup_runs br ON br.job_id = j.id
			JOIN backup_repositories rp ON rp.id = br.repository_id
			WHERE j.server_id = ? AND j.kind = 'backup' AND j.status = 'needs_reconciliation' AND rp.retired_at IS NULL
		`, slot.Schedule.ServerID).Scan(&reconCount)
		if reconCount > 0 {
			skipCode = "awaiting_reconciliation"
			skipReason = "Previous backup outcome is awaiting reconciliation; scheduled backups are paused until reconciled."
		}
	}
	if skipReason == "" {
		var activeBackupCount int
		_ = tx.QueryRowContext(ctx, `
			SELECT COUNT(1)
			FROM jobs
			WHERE server_id = ? AND (status = 'running' OR (kind = 'backup' AND status = 'queued'))
		`, slot.Schedule.ServerID).Scan(&activeBackupCount)
		if activeBackupCount > 0 {
			skipCode = "server_busy"
			skipReason = "Another backup or side-effecting job is already active on this server."
		}
	}

	jobID, err := newRandomPrefixedID("job_")
	if err != nil {
		return false, BackupRunRecord{}, err
	}
	runID, err := newRandomPrefixedID("bkr_")
	if err != nil {
		return false, BackupRunRecord{}, err
	}

	jobStatus := "queued"
	if skipReason != "" {
		jobStatus = "skipped"
	}
	opKey := fmt.Sprintf("sched_%s_%d", slot.Schedule.ID, dueMs)
	jobRec := JobRecord{
		ID:             jobID,
		ServerID:       slot.Schedule.ServerID,
		Kind:           "backup",
		Status:         jobStatus,
		ActorType:      "scheduler",
		ActorName:      "scheduler",
		OperationKey:   opKey,
		RequestHash:    opKey,
		Payload:        payloadJSON,
		TargetSnapshot: targetSnapshotJSON,
		AvailableAt:    now.UTC(),
		CreatedAt:      now.UTC(),
	}
	if err := insertJobTx(ctx, tx, jobRec); err != nil {
		return false, BackupRunRecord{}, err
	}
	if skipReason != "" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE jobs SET finished_at = ?, error_code = ?, error_summary = ? WHERE id = ?
		`, nowMs, skipCode, skipReason, jobID); err != nil {
			return false, BackupRunRecord{}, err
		}
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO backup_runs (
			id, server_id, repository_id, job_id, schedule_id, scheduled_for,
			source, action, requested_type, repository_snapshot, skip_reason, created_at
		) VALUES (?, ?, ?, ?, ?, ?, 'schedule', 'backup', ?, ?, ?, ?)
	`,
		runID, slot.Schedule.ServerID, slot.Repository.ID, jobID,
		slot.Schedule.ID, dueMs, slot.Schedule.BackupType,
		slot.Repository.ConfigJSON, nullableString(skipReason), nowMs,
	)
	if err != nil {
		return false, BackupRunRecord{}, err
	}

	evtOutcome := "succeeded"
	evtAction := "backup.scheduled"
	evtDetail := fmt.Sprintf("Enqueued scheduled %s backup for stanza %q", slot.Schedule.BackupType, slot.Repository.Stanza)
	if skipReason != "" {
		evtAction = "backup.schedule_skipped"
		evtDetail = skipReason
	}
	if err := insertAuditTx(ctx, tx, AuditEventRecord{
		ServerID:       slot.Schedule.ServerID,
		JobID:          jobID,
		ActorType:      "scheduler",
		ActorName:      "scheduler",
		Action:         evtAction,
		Outcome:        evtOutcome,
		Target:         slot.Repository.Stanza,
		TargetSnapshot: targetSnapshotJSON,
		Detail:         evtDetail,
		CreatedAt:      now.UTC(),
	}); err != nil {
		return false, BackupRunRecord{}, err
	}

	created, _, err := getRunByJobIDTx(ctx, tx, slot.Schedule.ServerID, jobID)
	if err != nil {
		return false, BackupRunRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return false, BackupRunRecord{}, err
	}
	return skipReason == "", created, nil
}

// ============================================================================
// Agent Pull Lifecycle: Claim, Heartbeat, Complete & Lease Expiry
// ============================================================================

func (s *BackupStore) ClaimNextBackupJobForServer(
	ctx context.Context,
	serverID, leaseOwner string,
	leaseTTL time.Duration,
	now time.Time,
) (BackupRunRecord, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BackupRunRecord{}, false, err
	}
	defer tx.Rollback()

	nowMs := now.UTC().UnixMilli()

	// Do not dispatch new backup actions (except sync_info which resolves reconciliation!)
	// while a previous backup job on this server is in `needs_reconciliation`.
	var candidateJobID, candidateAction, candidateRepoRetired string
	err = tx.QueryRowContext(ctx, `
		SELECT j.id, br.action, COALESCE(CAST(rp.retired_at AS TEXT), '')
		FROM jobs j
		JOIN backup_runs br ON br.job_id = j.id
		JOIN backup_repositories rp ON rp.id = br.repository_id
		WHERE j.server_id = ?
		  AND j.kind = 'backup'
		  AND j.status = 'queued'
		  AND j.available_at <= ?
		  AND NOT EXISTS (
		      SELECT 1 FROM jobs r
		      WHERE r.server_id = j.server_id
		        AND r.status = 'running'
		  )
		  AND (
		      br.action = 'sync_info'
		      OR NOT EXISTS (
		          SELECT 1
		          FROM jobs u
		          JOIN backup_runs ubr ON ubr.job_id = u.id
		          JOIN backup_repositories urp ON urp.id = ubr.repository_id
		          WHERE u.server_id = j.server_id
		            AND u.kind = 'backup'
		            AND u.status = 'needs_reconciliation'
		            AND urp.retired_at IS NULL
		      )
		  )
		ORDER BY j.available_at ASC, j.created_at ASC
		LIMIT 1
	`, serverID, nowMs).Scan(&candidateJobID, &candidateAction, &candidateRepoRetired)
	if errors.Is(err, sql.ErrNoRows) {
		return BackupRunRecord{}, false, nil
	}
	if err != nil {
		return BackupRunRecord{}, false, err
	}
	_ = candidateAction

	if candidateRepoRetired != "" {
		// Target repository was retired after this run was queued; mark skipped immediately.
		reason := "Target backup repository was retired before execution."
		_, _ = tx.ExecContext(ctx, `
			UPDATE jobs SET status = 'skipped', finished_at = ?, error_code = 'repository_replaced', error_summary = ?
			WHERE id = ?
		`, nowMs, reason, candidateJobID)
		_, _ = tx.ExecContext(ctx, `UPDATE backup_runs SET skip_reason = ? WHERE job_id = ?`, reason, candidateJobID)
		_ = tx.Commit()
		return BackupRunRecord{}, false, nil
	}

	leaseID, err := newRandomPrefixedID("lse_")
	if err != nil {
		return BackupRunRecord{}, false, err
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
	`, nowMs, leaseID, leaseOwner, expiresMs, candidateJobID)
	if err != nil {
		return BackupRunRecord{}, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return BackupRunRecord{}, false, nil
	}

	claimedRun, found, err := getRunByJobIDTx(ctx, tx, serverID, candidateJobID)
	if err != nil || !found {
		return BackupRunRecord{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return BackupRunRecord{}, false, err
	}
	return claimedRun, true, nil
}

func (s *BackupStore) HeartbeatBackupJob(
	ctx context.Context,
	serverID, jobID, leaseID, progressExcerpt string,
	leaseTTL time.Duration,
	now time.Time,
) (cancelRequested bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	expiresMs := now.UTC().Add(leaseTTL).UnixMilli()
	res, err := tx.ExecContext(ctx, `
		UPDATE jobs
		SET lease_expires_at = ?
		WHERE id = ? AND server_id = ? AND kind = 'backup' AND status = 'running' AND lease_id = ?
	`, expiresMs, jobID, serverID, leaseID)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, ErrJobLeaseLost
	}

	if strings.TrimSpace(progressExcerpt) != "" {
		_, _ = tx.ExecContext(ctx, `
			UPDATE backup_runs SET log_excerpt = ? WHERE job_id = ? AND server_id = ?
		`, strings.TrimSpace(progressExcerpt), jobID, serverID)
	}

	var cancelMs sql.NullInt64
	if err := tx.QueryRowContext(ctx, `
		SELECT cancel_requested_at FROM jobs WHERE id = ? AND server_id = ?
	`, jobID, serverID).Scan(&cancelMs); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return cancelMs.Valid, nil
}

func (s *BackupStore) CompleteBackupJob(ctx context.Context, p CompleteBackupJobParams) (BackupRunRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BackupRunRecord{}, err
	}
	defer tx.Rollback()

	run, found, err := getRunByJobIDTx(ctx, tx, p.ServerID, p.JobID)
	if err != nil {
		return BackupRunRecord{}, err
	}
	if !found {
		return BackupRunRecord{}, sql.ErrNoRows
	}
	if run.Job.LeaseID == p.LeaseID && run.Job.Status != "running" && run.Job.Status != "queued" {
		// Idempotent retry of an already-recorded completion for the same lease.
		return run, nil
	}
	if run.Job.Status != "running" || run.Job.LeaseID != p.LeaseID {
		return BackupRunRecord{}, ErrJobLeaseLost
	}

	nowUTC := p.Now.UTC()
	nowMs := nowUTC.UnixMilli()

	// 1. Align observed backup_sets when a full pgbackrest info snapshot was returned.
	labelToSetID := make(map[string]string)
	labelToType := make(map[string]string)
	if p.HasSnapshot {
		seenLabels := make(map[string]bool, len(p.SnapshotSets))
		for _, item := range p.SnapshotSets {
			lbl := strings.TrimSpace(item.Label)
			if lbl == "" {
				continue
			}
			seenLabels[lbl] = true
			avail := "available"
			if item.Error {
				avail = "missing"
			}
			var stopMs any
			if item.StoppedAtMs > 0 {
				stopMs = item.StoppedAtMs
			}
			startMs := item.StartedAtMs
			if startMs <= 0 {
				startMs = nowMs
			}

			var setID string
			scanErr := tx.QueryRowContext(ctx, `
				SELECT id FROM backup_sets WHERE repository_id = ? AND label = ?
			`, run.RepositoryID, lbl).Scan(&setID)
			if errors.Is(scanErr, sql.ErrNoRows) {
				newSetID, idErr := newRandomPrefixedID("bks_")
				if idErr != nil {
					return BackupRunRecord{}, idErr
				}
				setID = newSetID
				_, err = tx.ExecContext(ctx, `
					INSERT INTO backup_sets (
						id, server_id, repository_id, label, backup_type, parent_label,
						started_at, stopped_at, size_bytes, repo_size_bytes,
						archive_start, archive_stop, availability, observed_at
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				`,
					setID, p.ServerID, run.RepositoryID, lbl, item.BackupType, nullableString(item.ParentLabel),
					startMs, stopMs, item.SizeBytes, item.RepoSizeBytes,
					nullableString(item.ArchiveStart), nullableString(item.ArchiveStop), avail, nowMs,
				)
				if err != nil {
					return BackupRunRecord{}, err
				}
			} else if scanErr != nil {
				return BackupRunRecord{}, scanErr
			} else {
				_, err = tx.ExecContext(ctx, `
					UPDATE backup_sets
					SET backup_type = ?,
					    parent_label = ?,
					    started_at = ?,
					    stopped_at = ?,
					    size_bytes = ?,
					    repo_size_bytes = ?,
					    archive_start = ?,
					    archive_stop = ?,
					    availability = ?,
					    observed_at = ?
					WHERE id = ?
				`,
					item.BackupType, nullableString(item.ParentLabel),
					startMs, stopMs, item.SizeBytes, item.RepoSizeBytes,
					nullableString(item.ArchiveStart), nullableString(item.ArchiveStop), avail, nowMs,
					setID,
				)
				if err != nil {
					return BackupRunRecord{}, err
				}
			}
			labelToSetID[lbl] = setID
			labelToType[lbl] = item.BackupType
		}

		// Mark previously available sets on this repository that were omitted from a complete info snapshot as expired.
		existingRows, qErr := tx.QueryContext(ctx, `
			SELECT id, label FROM backup_sets WHERE repository_id = ? AND availability = 'available'
		`, run.RepositoryID)
		if qErr != nil {
			return BackupRunRecord{}, qErr
		}
		var expiredIDs []string
		for existingRows.Next() {
			var id, lbl string
			if err := existingRows.Scan(&id, &lbl); err != nil {
				existingRows.Close()
				return BackupRunRecord{}, err
			}
			if !seenLabels[lbl] {
				expiredIDs = append(expiredIDs, id)
			}
		}
		existingRows.Close()
		for _, expID := range expiredIDs {
			if _, err := tx.ExecContext(ctx, `
				UPDATE backup_sets SET availability = 'expired', observed_at = ? WHERE id = ?
			`, nowMs, expID); err != nil {
				return BackupRunRecord{}, err
			}
		}
	}

	// 2. Determine final job status and enforce PRD rule:
	//    A `backup` action ONLY succeeds if BOTH the command exited 0 AND the repository info snapshot confirms the backup set exists!
	finalStatus := "failed"
	errCode := strings.TrimSpace(p.ErrorCode)
	errSummary := strings.TrimSpace(p.ErrorSummary)
	var producedSetID, actualType string

	if p.CancelledByReq {
		finalStatus = "cancelled"
		if errCode == "" {
			errCode = "cancelled"
		}
		if errSummary == "" {
			errSummary = "Backup cancelled by administrator request."
		}
	} else if p.CommandOK {
		switch run.Action {
		case "backup":
			chosenLabel := strings.TrimSpace(p.ProducedLabel)
			if chosenLabel == "" && len(p.SnapshotSets) > 0 {
				// Pick newest non-error backup set whose stopped_at or started_at >= claimed_at - 2s
				claimedSec := int64(0)
				if run.Job.ClaimedAt != nil {
					claimedSec = run.Job.ClaimedAt.Add(-2 * time.Second).UnixMilli()
				}
				var newestMs int64 = -1
				for _, s := range p.SnapshotSets {
					if s.Error {
						continue
					}
					ts := s.StoppedAtMs
					if ts <= 0 {
						ts = s.StartedAtMs
					}
					if ts >= claimedSec && ts >= newestMs {
						newestMs = ts
						chosenLabel = s.Label
					}
				}
			}
			if setID, ok := labelToSetID[chosenLabel]; ok && setID != "" {
				finalStatus = "succeeded"
				producedSetID = setID
				actualType = labelToType[chosenLabel]
				errCode = ""
				errSummary = ""
			} else {
				finalStatus = "failed"
				if errCode == "" {
					errCode = "backup_set_unconfirmed"
				}
				if errSummary == "" {
					errSummary = "pgBackRest backup command exited cleanly, but the resulting backup set could not be confirmed in repository info."
				}
			}

		case "verify_and_init", "sync_info":
			if p.HasSnapshot {
				finalStatus = "succeeded"
				if run.Action == "verify_and_init" || p.WALArchiveOK {
					errCode = ""
					errSummary = ""
				}
			} else {
				finalStatus = "failed"
				if errCode == "" {
					errCode = "info_missing"
				}
				if errSummary == "" {
					errSummary = "Repository info snapshot was not returned by the backup agent."
				}
			}
		case "restore_drill":
			finalStatus = "succeeded"
			errCode = ""
			errSummary = ""
		}
	} else {
		if errCode == "" {
			errCode = "backup_command_failed"
		}
		if errSummary == "" {
			errSummary = "pgBackRest execution failed on the database host."
		}
	}

	// 3. Update backup_repositories readiness state.
	walInt := 0
	if p.WALArchiveOK {
		walInt = 1
	}
	switch run.Action {
	case "verify_and_init":
		if finalStatus == "succeeded" {
			_, err = tx.ExecContext(ctx, `
				UPDATE backup_repositories
				SET status = 'active',
				    wal_archive_ok = ?,
				    verified_at = ?,
				    last_info_at = ?,
				    last_error = NULL,
				    updated_at = ?
				WHERE id = ?
			`, walInt, nowMs, nowMs, nowMs, run.RepositoryID)
		} else {
			_, err = tx.ExecContext(ctx, `
				UPDATE backup_repositories
				SET status = 'check_failed',
				    wal_archive_ok = ?,
				    last_error = ?,
				    updated_at = ?
				WHERE id = ?
			`, walInt, nullableString(errSummary), nowMs, run.RepositoryID)
		}
		if err != nil {
			return BackupRunRecord{}, err
		}

	case "sync_info":
		if !p.CancelledByReq && p.HasSnapshot {
			var repoLastErr any
			if walInt == 0 && errSummary != "" {
				repoLastErr = errSummary
			}
			_, err = tx.ExecContext(ctx, `
				UPDATE backup_repositories
				SET last_info_at = ?,
				    wal_archive_ok = ?,
				    last_error = ?,
				    updated_at = ?
				WHERE id = ?
			`, nowMs, walInt, repoLastErr, nowMs, run.RepositoryID)
		} else if finalStatus == "failed" {
			_, err = tx.ExecContext(ctx, `
				UPDATE backup_repositories
				SET last_error = ?,
				    wal_archive_ok = CASE WHEN ? = 'archive_check_failed' THEN 0 ELSE wal_archive_ok END,
				    updated_at = ?
				WHERE id = ?
			`, nullableString(errSummary), errCode, nowMs, run.RepositoryID)
		}
		if err != nil {
			return BackupRunRecord{}, err
		}

		// If sync_info succeeded after an agent disconnect, automatically reconcile any uncertain backup jobs
		// on this repository by checking whether a backup set was created during their execution window!
		if finalStatus == "succeeded" && p.HasSnapshot {
			if err := autoReconcileFromInfoTx(ctx, tx, p.ServerID, run.RepositoryID, nowMs); err != nil {
				return BackupRunRecord{}, err
			}
			// Clear sync_info's job-level errCode/errSummary if info sync itself succeeded while archive check warned on repo.
			if walInt == 0 {
				errCode = ""
			}
		}

	case "backup":
		if !p.CancelledByReq {
			if finalStatus == "succeeded" {
				_, err = tx.ExecContext(ctx, `
					UPDATE backup_repositories
					SET last_info_at = CASE WHEN ? = 1 THEN ? ELSE last_info_at END,
					    wal_archive_ok = ?,
					    last_error = NULL,
					    updated_at = ?
					WHERE id = ?
				`, boolToInt(p.HasSnapshot), nowMs, walInt, nowMs, run.RepositoryID)
			} else {
				_, err = tx.ExecContext(ctx, `
					UPDATE backup_repositories
					SET last_info_at = CASE WHEN ? = 1 THEN ? ELSE last_info_at END,
					    wal_archive_ok = CASE WHEN ? = 'archive_check_failed' THEN 0 ELSE wal_archive_ok END,
					    last_error = COALESCE(?, last_error),
					    updated_at = ?
					WHERE id = ?
				`, boolToInt(p.HasSnapshot), nowMs, errCode, nullableString(errSummary), nowMs, run.RepositoryID)
			}
			if err != nil {
				return BackupRunRecord{}, err
			}
		}
	}

	// 4. Update backup_runs & jobs + write audit event.
	if run.Action == "restore_drill" && finalStatus != "cancelled" {
		drillID, err := newRandomPrefixedID("drl_")
		if err != nil {
			return BackupRunRecord{}, err
		}
		notes := errSummary
		if finalStatus == "succeeded" {
			notes = "PGOne restored the selected backup and queried the recovered instance through a private socket."
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO restore_drills (id, server_id, backup_set_id, verified_by, verified_at, outcome, notes, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`, drillID, run.ServerID, run.BackupSetID, run.Job.ActorName, nowMs, finalStatus, notes, nowMs)
		if err != nil {
			return BackupRunRecord{}, err
		}
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE backup_runs
		SET actual_type = COALESCE(?, actual_type),
		    backup_set_id = COALESCE(?, backup_set_id),
		    log_excerpt = COALESCE(?, log_excerpt)
		WHERE id = ?
	`, nullableString(actualType), nullableString(producedSetID), nullableString(p.LogExcerpt), run.ID)
	if err != nil {
		return BackupRunRecord{}, err
	}

	var durMs int64
	if run.Job.ClaimedAt != nil {
		durMs = nowUTC.Sub(*run.Job.ClaimedAt).Milliseconds()
		if durMs < 0 {
			durMs = 0
		}
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE jobs
		SET status = ?,
		    finished_at = ?,
		    duration_ms = ?,
		    result_json = ?,
		    error_code = ?,
		    error_summary = ?
		WHERE id = ? AND lease_id = ?
	`, finalStatus, nowMs, durMs, nullableString(p.ResultJSON), nullableString(errCode), nullableString(errSummary), p.JobID, p.LeaseID)
	if err != nil {
		return BackupRunRecord{}, err
	}

	evtOutcome := "succeeded"
	if finalStatus != "succeeded" {
		evtOutcome = "failed"
	}
	detail := fmt.Sprintf("Backup action %q finished with status %s", run.Action, finalStatus)
	if errSummary != "" {
		detail = fmt.Sprintf("Backup action %q %s: %s", run.Action, finalStatus, errSummary)
	}
	if err := insertAuditTx(ctx, tx, AuditEventRecord{
		ServerID:       p.ServerID,
		JobID:          p.JobID,
		ActorType:      "system",
		ActorName:      "pg-one-agent",
		Action:         "backup." + run.Action + "." + finalStatus,
		Outcome:        evtOutcome,
		Target:         p.ServerID,
		TargetSnapshot: run.Job.TargetSnapshot,
		Detail:         detail,
		CreatedAt:      nowUTC,
	}); err != nil {
		return BackupRunRecord{}, err
	}

	updated, _, err := getRunByJobIDTx(ctx, tx, p.ServerID, p.JobID)
	if err != nil {
		return BackupRunRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return BackupRunRecord{}, err
	}
	return updated, nil
}

func autoReconcileFromInfoTx(ctx context.Context, tx *sql.Tx, serverID, repoID string, nowMs int64) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT j.id, COALESCE(j.claimed_at, j.created_at), j.target_snapshot, br.id, br.action
		FROM jobs j
		JOIN backup_runs br ON br.job_id = j.id
		WHERE j.server_id = ? AND br.repository_id = ? AND j.kind = 'backup' AND j.status = 'needs_reconciliation'
		ORDER BY COALESCE(j.claimed_at, j.created_at) ASC
	`, serverID, repoID)
	if err != nil {
		return err
	}
	type uncertain struct {
		jobID    string
		claimed  int64
		snapshot string
		runID    string
		action   string
	}
	var items []uncertain
	for rows.Next() {
		var u uncertain
		if err := rows.Scan(&u.jobID, &u.claimed, &u.snapshot, &u.runID, &u.action); err != nil {
			rows.Close()
			return err
		}
		items = append(items, u)
	}
	rows.Close()

	nowUTC := time.UnixMilli(nowMs).UTC()
	for _, u := range items {
		if u.action != "backup" {
			note := "Agent reconnected and synchronized pgBackRest repository info."
			_, _ = tx.ExecContext(ctx, `
				UPDATE jobs
				SET status = 'succeeded', error_code = NULL, error_summary = NULL,
				    reconciled_by = 'pg-one-agent', reconciled_at = ?, reconciliation_note = ?
				WHERE id = ?
			`, nowMs, note, u.jobID)
			if u.action == "verify_and_init" {
				_, _ = tx.ExecContext(ctx, `
					UPDATE backup_repositories
					SET status = 'active', verified_at = COALESCE(verified_at, ?), last_error = NULL, updated_at = ?
					WHERE id = ? AND status = 'verifying'
				`, nowMs, nowMs, repoID)
			}
			_ = insertAuditTx(ctx, tx, AuditEventRecord{
				ServerID:       serverID,
				JobID:          u.jobID,
				ActorType:      "system",
				ActorName:      "pg-one-agent",
				Action:         "backup.auto_reconciled",
				Outcome:        "succeeded",
				Target:         serverID,
				TargetSnapshot: u.snapshot,
				Detail:         note,
				CreatedAt:      nowUTC,
			})
			continue
		}

		var matchedSetID, matchedLabel, matchedType string
		err := tx.QueryRowContext(ctx, `
			SELECT bs.id, bs.label, bs.backup_type
			FROM backup_sets bs
			WHERE bs.repository_id = ?
			  AND bs.availability = 'available'
			  AND bs.started_at >= ?
			  AND NOT EXISTS (
			      SELECT 1 FROM backup_runs x WHERE x.backup_set_id = bs.id
			  )
			ORDER BY bs.started_at ASC
			LIMIT 1
		`, repoID, u.claimed-5000).Scan(&matchedSetID, &matchedLabel, &matchedType)
		if err == nil && matchedSetID != "" {
			note := fmt.Sprintf("Confirmed backup set %s in pgBackRest repository info after agent reconnection.", matchedLabel)
			_, _ = tx.ExecContext(ctx, `
				UPDATE backup_runs SET backup_set_id = ?, actual_type = ? WHERE id = ?
			`, matchedSetID, matchedType, u.runID)
			_, _ = tx.ExecContext(ctx, `
				UPDATE jobs
				SET status = 'succeeded', error_code = NULL, error_summary = NULL,
				    reconciled_by = 'pg-one-agent', reconciled_at = ?, reconciliation_note = ?
				WHERE id = ?
			`, nowMs, note, u.jobID)
			_ = insertAuditTx(ctx, tx, AuditEventRecord{
				ServerID:       serverID,
				JobID:          u.jobID,
				ActorType:      "system",
				ActorName:      "pg-one-agent",
				Action:         "backup.auto_reconciled",
				Outcome:        "succeeded",
				Target:         serverID,
				TargetSnapshot: u.snapshot,
				Detail:         note,
				CreatedAt:      nowUTC,
			})
		} else if errors.Is(err, sql.ErrNoRows) {
			note := "Agent reconnected and synchronized pgBackRest repository info; no backup set was created during the interrupted run."
			_, _ = tx.ExecContext(ctx, `
				UPDATE jobs
				SET status = 'failed',
				    reconciled_by = 'pg-one-agent', reconciled_at = ?, reconciliation_note = ?
				WHERE id = ?
			`, nowMs, note, u.jobID)
			_ = insertAuditTx(ctx, tx, AuditEventRecord{
				ServerID:       serverID,
				JobID:          u.jobID,
				ActorType:      "system",
				ActorName:      "pg-one-agent",
				Action:         "backup.auto_reconciled",
				Outcome:        "failed",
				Target:         serverID,
				TargetSnapshot: u.snapshot,
				Detail:         note,
				CreatedAt:      nowUTC,
			})
		}
	}
	return nil
}

// ExpireStaleBackupLeases transitions running backup jobs whose agent lease has expired into
// `needs_reconciliation` without auto-replaying them.
func (s *BackupStore) ExpireStaleBackupLeases(ctx context.Context, now time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	nowMs := now.UTC().UnixMilli()
	rows, err := tx.QueryContext(ctx, `
		SELECT j.id, j.server_id, j.target_snapshot, br.action
		FROM jobs j JOIN backup_runs br ON br.job_id = j.id
		WHERE j.kind = 'backup'
		  AND j.status = 'running'
		  AND (j.lease_expires_at IS NULL OR j.lease_expires_at < ?)
	`, nowMs)
	if err != nil {
		return 0, err
	}
	type stale struct {
		id, serverID, snapshot, action string
	}
	var expired []stale
	for rows.Next() {
		var item stale
		if err := rows.Scan(&item.id, &item.serverID, &item.snapshot, &item.action); err != nil {
			rows.Close()
			return 0, err
		}
		expired = append(expired, item)
	}
	rows.Close()

	for _, item := range expired {
		status := "needs_reconciliation"
		msg := "Backup agent lease expired while command was running. Automatic backups on this server are paused until repository info is synchronized or an administrator reconciles the outcome."
		if item.action == "restore_drill" {
			status = "failed"
			msg = "The agent disconnected before reporting the isolated restore result."
		}
		_, err := tx.ExecContext(ctx, `
			UPDATE jobs
			SET status = ?,
			    finished_at = COALESCE(finished_at, ?),
			    error_code = 'agent_lease_expired',
			    error_summary = ?
			WHERE id = ? AND status = 'running'
		`, status, nowMs, msg, item.id)
		if err != nil {
			return 0, err
		}
		_ = insertAuditTx(ctx, tx, AuditEventRecord{
			ServerID:       item.serverID,
			JobID:          item.id,
			ActorType:      "system",
			ActorName:      "lease-monitor",
			Action:         "backup." + status,
			Outcome:        "failed",
			Target:         item.serverID,
			TargetSnapshot: item.snapshot,
			Detail:         msg,
			CreatedAt:      now.UTC(),
		})
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(expired), nil
}

// ============================================================================
// Queries: Backup Runs, Backup Sets & Restore Drills
// ============================================================================

type BackupRunPage struct {
	Runs       []BackupRunRecord
	HasMore    bool
	NextCursor string
}

func (s *BackupStore) ListRuns(ctx context.Context, serverID string, limit int) ([]BackupRunRecord, error) {
	page, err := s.ListRunsPage(ctx, serverID, "", limit)
	if err != nil {
		return nil, err
	}
	return page.Runs, nil
}

func (s *BackupStore) ListRunsPage(
	ctx context.Context,
	serverID, cursor string,
	limit int,
) (BackupRunPage, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}

	clauses := []string{"br.server_id = ?"}
	args := []any{serverID}
	hasCursor := false
	if curMs, curID, ok := parseStringIDCursor(cursor); ok {
		hasCursor = true
		clauses = append(clauses, "(br.created_at < ? OR (br.created_at = ? AND br.id < ?))")
		args = append(args, curMs, curMs, curID)
	}
	args = append(args, limit+1)

	rows, err := s.db.QueryContext(
		ctx,
		backupRunSelectSQL+" WHERE "+strings.Join(clauses, " AND ")+" ORDER BY br.created_at DESC, br.id DESC LIMIT ?",
		args...,
	)
	if err != nil {
		return BackupRunPage{}, err
	}
	defer rows.Close()

	out := make([]BackupRunRecord, 0, limit+1)
	for rows.Next() {
		rec, err := scanBackupRun(rows)
		if err != nil {
			return BackupRunPage{}, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return BackupRunPage{}, err
	}

	hasMore := false
	nextCursor := ""
	if len(out) > limit {
		hasMore = true
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = formatStringIDCursor(last.CreatedAt, last.ID)
	}

	// On the initial page, ensure unresolved needs_reconciliation / running runs on active repositories
	// are never hidden behind >limit newer skipped rows.
	if !hasCursor {
		seenIDs := make(map[string]bool, len(out))
		for _, r := range out {
			seenIDs[r.ID] = true
		}
		extraRows, err := s.db.QueryContext(ctx, backupRunSelectSQL+`
			JOIN backup_repositories rp ON rp.id = br.repository_id
			WHERE br.server_id = ?
			  AND rp.retired_at IS NULL
			  AND j.status IN ('needs_reconciliation', 'running')
			ORDER BY br.created_at DESC, br.id DESC
		`, serverID)
		if err == nil {
			defer extraRows.Close()
			for extraRows.Next() {
				rec, sErr := scanBackupRun(extraRows)
				if sErr == nil && !seenIDs[rec.ID] {
					seenIDs[rec.ID] = true
					out = append(out, rec)
				}
			}
		}
	}

	return BackupRunPage{
		Runs:       out,
		HasMore:    hasMore,
		NextCursor: nextCursor,
	}, nil
}

func (s *BackupStore) HasAvailableFullBackup(ctx context.Context, serverID, repositoryID string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(1)
		FROM backup_sets
		WHERE server_id = ? AND repository_id = ? AND backup_type = 'full' AND availability = 'available'
	`, serverID, repositoryID).Scan(&count)
	return count > 0, err
}

func (s *BackupStore) HasNeedsReconciliationBackup(ctx context.Context, serverID string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(1)
		FROM jobs j
		JOIN backup_runs br ON br.job_id = j.id
		JOIN backup_repositories rp ON rp.id = br.repository_id
		WHERE j.server_id = ?
		  AND j.kind = 'backup'
		  AND j.status = 'needs_reconciliation'
		  AND rp.retired_at IS NULL
	`, serverID).Scan(&count)
	return count > 0, err
}

// EnsureAutoSyncInfoForReconciliation atomically enqueues at most one system sync_info job per 60s
// when an agent polls /jobs/claim while an active repository has a backup job awaiting reconciliation.
func (s *BackupStore) EnsureAutoSyncInfoForReconciliation(
	ctx context.Context,
	serverID, repositoryID, stanza, repoCfgJSON, payloadJSON, targetSnapshotJSON string,
	now time.Time,
) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	nowMs := now.UTC().UnixMilli()
	var reconCount int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(1)
		FROM jobs j
		JOIN backup_runs br ON br.job_id = j.id
		JOIN backup_repositories rp ON rp.id = br.repository_id
		WHERE j.server_id = ?
		  AND br.repository_id = ?
		  AND rp.retired_at IS NULL
		  AND j.kind = 'backup'
		  AND j.status = 'needs_reconciliation'
	`, serverID, repositoryID).Scan(&reconCount); err != nil || reconCount == 0 {
		return false, err
	}

	var runningOrRecentSync int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(1)
		FROM jobs j
		LEFT JOIN backup_runs br ON br.job_id = j.id
		WHERE j.server_id = ?
		  AND (
		      j.status = 'running'
		      OR (br.repository_id = ? AND br.action = 'sync_info' AND (j.status = 'queued' OR br.created_at > ?))
		  )
	`, serverID, repositoryID, nowMs-60_000).Scan(&runningOrRecentSync); err != nil || runningOrRecentSync > 0 {
		return false, err
	}

	jobID, err := newRandomPrefixedID("job_")
	if err != nil {
		return false, err
	}
	runID, err := newRandomPrefixedID("bkr_")
	if err != nil {
		return false, err
	}
	opKey := fmt.Sprintf("autosync_%s_%d", repositoryID, nowMs)
	if err := insertJobTx(ctx, tx, JobRecord{
		ID:             jobID,
		ServerID:       serverID,
		Kind:           "backup",
		Status:         "queued",
		ActorType:      "system",
		ActorName:      "pg-one-agent",
		OperationKey:   opKey,
		RequestHash:    opKey,
		Payload:        payloadJSON,
		TargetSnapshot: targetSnapshotJSON,
		AvailableAt:    now.UTC(),
		CreatedAt:      now.UTC(),
	}); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO backup_runs (
			id, server_id, repository_id, job_id, source, action, repository_snapshot, created_at
		) VALUES (?, ?, ?, ?, 'system', 'sync_info', ?, ?)
	`, runID, serverID, repositoryID, jobID, repoCfgJSON, nowMs); err != nil {
		return false, err
	}
	_ = insertAuditTx(ctx, tx, AuditEventRecord{
		ServerID:       serverID,
		JobID:          jobID,
		ActorType:      "system",
		ActorName:      "pg-one-agent",
		Action:         "backup.auto_sync_enqueued",
		Outcome:        "succeeded",
		Target:         stanza,
		TargetSnapshot: targetSnapshotJSON,
		Detail:         "Enqueued automatic pgBackRest info synchronization after agent reconnection to reconcile uncertain backup state.",
		CreatedAt:      now.UTC(),
	})
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *BackupStore) ListSets(ctx context.Context, serverID, repositoryID string) ([]BackupSetRecord, error) {
	query := `
		SELECT
			bs.id, bs.server_id, bs.repository_id, bs.label, bs.backup_type,
			COALESCE(bs.parent_label, ''), bs.started_at, bs.stopped_at,
			bs.size_bytes, bs.repo_size_bytes,
			COALESCE(bs.archive_start, ''), COALESCE(bs.archive_stop, ''),
			bs.availability, bs.observed_at
		FROM backup_sets bs
		WHERE bs.server_id = ?
	`
	args := []any{serverID}
	if strings.TrimSpace(repositoryID) != "" {
		query += ` AND bs.repository_id = ?`
		args = append(args, repositoryID)
	}
	query += ` ORDER BY bs.started_at DESC, bs.label DESC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sets []BackupSetRecord
	for rows.Next() {
		var rec BackupSetRecord
		var startMs, obsMs int64
		var stopMs sql.NullInt64
		if err := rows.Scan(
			&rec.ID, &rec.ServerID, &rec.RepositoryID, &rec.Label, &rec.BackupType,
			&rec.ParentLabel, &startMs, &stopMs,
			&rec.SizeBytes, &rec.RepoSizeBytes,
			&rec.ArchiveStart, &rec.ArchiveStop,
			&rec.Availability, &obsMs,
		); err != nil {
			return nil, err
		}
		rec.StartedAt = time.UnixMilli(startMs).UTC()
		rec.ObservedAt = time.UnixMilli(obsMs).UTC()
		if stopMs.Valid {
			t := time.UnixMilli(stopMs.Int64).UTC()
			rec.StoppedAt = &t
		}
		sets = append(sets, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Load latest restore drill per backup set on this server.
	drillRows, err := s.db.QueryContext(ctx, `
		SELECT id, server_id, backup_set_id, verified_by, verified_at, outcome, notes, created_at
		FROM restore_drills
		WHERE server_id = ?
		ORDER BY verified_at DESC, created_at DESC
	`, serverID)
	if err != nil {
		return nil, err
	}
	defer drillRows.Close()

	latestBySet := make(map[string]RestoreDrillRecord)
	for drillRows.Next() {
		var d RestoreDrillRecord
		var verMs, crMs int64
		if err := drillRows.Scan(
			&d.ID, &d.ServerID, &d.BackupSetID, &d.VerifiedBy, &verMs, &d.Outcome, &d.Notes, &crMs,
		); err != nil {
			return nil, err
		}
		d.VerifiedAt = time.UnixMilli(verMs).UTC()
		d.CreatedAt = time.UnixMilli(crMs).UTC()
		if _, exists := latestBySet[d.BackupSetID]; !exists {
			latestBySet[d.BackupSetID] = d
		}
	}
	for i := range sets {
		if d, ok := latestBySet[sets[i].ID]; ok {
			drillCopy := d
			sets[i].LatestDrill = &drillCopy
		}
	}
	return sets, nil
}

func (s *BackupStore) AvailableSetLabel(ctx context.Context, serverID, repositoryID, setID string) (string, error) {
	var label string
	err := s.db.QueryRowContext(ctx, `
		SELECT label FROM backup_sets
		WHERE server_id = ? AND repository_id = ? AND id = ? AND availability = 'available'
	`, serverID, repositoryID, setID).Scan(&label)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrBackupSetNotFound
	}
	return label, err
}

func (s *BackupStore) RecordRestoreDrill(
	ctx context.Context,
	drill RestoreDrillRecord,
	auditEvt AuditEventRecord,
	now time.Time,
) (RestoreDrillRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RestoreDrillRecord{}, err
	}
	defer tx.Rollback()

	var setLabel string
	err = tx.QueryRowContext(ctx, `
		SELECT label FROM backup_sets WHERE id = ? AND server_id = ?
	`, drill.BackupSetID, drill.ServerID).Scan(&setLabel)
	if errors.Is(err, sql.ErrNoRows) {
		return RestoreDrillRecord{}, ErrBackupSetNotFound
	}
	if err != nil {
		return RestoreDrillRecord{}, err
	}

	drillID, err := newRandomPrefixedID("drl_")
	if err != nil {
		return RestoreDrillRecord{}, err
	}
	drill.ID = drillID
	drill.CreatedAt = now.UTC()
	if drill.VerifiedAt.IsZero() {
		drill.VerifiedAt = drill.CreatedAt
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO restore_drills (
			id, server_id, backup_set_id, verified_by, verified_at, outcome, notes, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`,
		drill.ID, drill.ServerID, drill.BackupSetID, drill.VerifiedBy,
		drill.VerifiedAt.UTC().UnixMilli(), drill.Outcome, drill.Notes, drill.CreatedAt.UTC().UnixMilli(),
	)
	if err != nil {
		return RestoreDrillRecord{}, err
	}

	auditEvt.Target = setLabel
	auditEvt.CreatedAt = now.UTC()
	if err := insertAuditTx(ctx, tx, auditEvt); err != nil {
		return RestoreDrillRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return RestoreDrillRecord{}, err
	}
	return drill, nil
}

// ============================================================================
// Scanners & Helpers
// ============================================================================

const backupRunSelectSQL = `
	SELECT
		br.id, br.server_id, br.repository_id, br.job_id,
		COALESCE(br.schedule_id, ''), br.scheduled_for,
		br.source, br.action, COALESCE(br.requested_type, ''), COALESCE(br.actual_type, ''),
		COALESCE(br.backup_set_id, ''), COALESCE(bs.label, ''),
		br.repository_snapshot, COALESCE(br.log_excerpt, ''), COALESCE(br.skip_reason, ''), br.created_at,
		j.id, j.status, j.actor_type, j.actor_name, j.operation_key, j.request_hash,
		j.payload, j.target_snapshot, j.available_at, j.claimed_at,
		COALESCE(j.lease_id, ''), COALESCE(j.lease_owner, ''), j.lease_expires_at,
		j.cancel_requested_at, j.finished_at, j.duration_ms, COALESCE(j.result_json, ''),
		COALESCE(j.error_code, ''), COALESCE(j.error_summary, ''),
		COALESCE(j.reconciled_by, ''), j.reconciled_at, COALESCE(j.reconciliation_note, ''), j.created_at
	FROM backup_runs br
	JOIN jobs j ON j.id = br.job_id
	LEFT JOIN backup_sets bs ON bs.id = br.backup_set_id
`

func getRunByJobIDTx(ctx context.Context, tx *sql.Tx, serverID, jobID string) (BackupRunRecord, bool, error) {
	row := tx.QueryRowContext(ctx, backupRunSelectSQL+` WHERE br.server_id = ? AND br.job_id = ?`, serverID, jobID)
	rec, err := scanBackupRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return BackupRunRecord{}, false, nil
	}
	if err != nil {
		return BackupRunRecord{}, false, err
	}
	return rec, true, nil
}

func scanBackupAgent(r rowScanner) (BackupAgentRecord, error) {
	var rec BackupAgentRecord
	var seenMs sql.NullInt64
	var rotMs, crMs int64
	err := r.Scan(
		&rec.ID, &rec.ServerID, &rec.TokenPrefix, &rec.TokenHash,
		&rec.Hostname, &rec.PGBackRestVersion, &rec.PGDataPath, &rec.SystemIdentifier,
		&seenMs, &rotMs, &crMs,
	)
	if err != nil {
		return BackupAgentRecord{}, err
	}
	if seenMs.Valid {
		t := time.UnixMilli(seenMs.Int64).UTC()
		rec.LastSeenAt = &t
	}
	rec.RotatedAt = time.UnixMilli(rotMs).UTC()
	rec.CreatedAt = time.UnixMilli(crMs).UTC()
	return rec, nil
}

func scanBackupRepository(r rowScanner) (BackupRepositoryRecord, error) {
	var rec BackupRepositoryRecord
	var walInt int
	var verMs, infoMs, retMs sql.NullInt64
	var crMs, upMs int64
	err := r.Scan(
		&rec.ID, &rec.ServerID, &rec.Stanza, &rec.RepoNumber, &rec.Kind, &rec.ConfigJSON,
		&rec.CredentialRef, &rec.RetentionFull, &walInt,
		&rec.Status, &verMs, &infoMs, &rec.LastError,
		&crMs, &upMs, &retMs,
	)
	if err != nil {
		return BackupRepositoryRecord{}, err
	}
	rec.WALArchiveOK = walInt == 1
	rec.CreatedAt = time.UnixMilli(crMs).UTC()
	rec.UpdatedAt = time.UnixMilli(upMs).UTC()
	if verMs.Valid {
		t := time.UnixMilli(verMs.Int64).UTC()
		rec.VerifiedAt = &t
	}
	if infoMs.Valid {
		t := time.UnixMilli(infoMs.Int64).UTC()
		rec.LastInfoAt = &t
	}
	if retMs.Valid {
		t := time.UnixMilli(retMs.Int64).UTC()
		rec.RetiredAt = &t
	}
	return rec, nil
}

func scanBackupSchedule(r rowScanner) (BackupScheduleRecord, error) {
	var rec BackupScheduleRecord
	var daysJSON string
	var enabledInt int
	var nextMs, trigMs sql.NullInt64
	var upMs int64
	err := r.Scan(
		&rec.ID, &rec.ServerID, &rec.RepositoryID, &rec.BackupType, &daysJSON,
		&rec.LocalTime, &rec.Timezone, &enabledInt, &nextMs, &trigMs, &upMs,
	)
	if err != nil {
		return BackupScheduleRecord{}, err
	}
	_ = json.Unmarshal([]byte(daysJSON), &rec.WeekDays)
	rec.Enabled = enabledInt == 1
	rec.UpdatedAt = time.UnixMilli(upMs).UTC()
	if nextMs.Valid {
		t := time.UnixMilli(nextMs.Int64).UTC()
		rec.NextRunAt = &t
	}
	if trigMs.Valid {
		t := time.UnixMilli(trigMs.Int64).UTC()
		rec.LastTriggeredFor = &t
	}
	return rec, nil
}

func scanBackupRun(r rowScanner) (BackupRunRecord, error) {
	var rec BackupRunRecord
	var schedForMs sql.NullInt64
	var crMs int64

	var j JobRecord
	var jAvailMs, jCreatedMs int64
	var jClaimMs, jExpMs, jCancelMs, jFinMs, jDurMs, jReconMs sql.NullInt64

	err := r.Scan(
		&rec.ID, &rec.ServerID, &rec.RepositoryID, &rec.JobID,
		&rec.ScheduleID, &schedForMs,
		&rec.Source, &rec.Action, &rec.RequestedType, &rec.ActualType,
		&rec.BackupSetID, &rec.BackupSetLabel,
		&rec.RepositorySnapshot, &rec.LogExcerpt, &rec.SkipReason, &crMs,
		&j.ID, &j.Status, &j.ActorType, &j.ActorName, &j.OperationKey, &j.RequestHash,
		&j.Payload, &j.TargetSnapshot, &jAvailMs, &jClaimMs,
		&j.LeaseID, &j.LeaseOwner, &jExpMs,
		&jCancelMs, &jFinMs, &jDurMs, &j.ResultJSON,
		&j.ErrorCode, &j.ErrorSummary,
		&j.ReconciledBy, &jReconMs, &j.ReconciliationNote, &jCreatedMs,
	)
	if err != nil {
		return BackupRunRecord{}, err
	}
	rec.CreatedAt = time.UnixMilli(crMs).UTC()
	if schedForMs.Valid {
		t := time.UnixMilli(schedForMs.Int64).UTC()
		rec.ScheduledFor = &t
	}

	j.ServerID = rec.ServerID
	j.Kind = "backup"
	j.AvailableAt = time.UnixMilli(jAvailMs).UTC()
	j.CreatedAt = time.UnixMilli(jCreatedMs).UTC()
	if jClaimMs.Valid {
		t := time.UnixMilli(jClaimMs.Int64).UTC()
		j.ClaimedAt = &t
	}
	if jExpMs.Valid {
		t := time.UnixMilli(jExpMs.Int64).UTC()
		j.LeaseExpiresAt = &t
	}
	if jCancelMs.Valid {
		t := time.UnixMilli(jCancelMs.Int64).UTC()
		j.CancelRequestedAt = &t
	}
	if jFinMs.Valid {
		t := time.UnixMilli(jFinMs.Int64).UTC()
		j.FinishedAt = &t
	}
	if jDurMs.Valid {
		v := jDurMs.Int64
		j.DurationMs = &v
	}
	if jReconMs.Valid {
		t := time.UnixMilli(jReconMs.Int64).UTC()
		j.ReconciledAt = &t
	}
	rec.Job = j
	return rec, nil
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
