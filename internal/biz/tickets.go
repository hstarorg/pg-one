package biz

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/hstarorg/pg-one/internal/data"
	"github.com/hstarorg/pg-one/internal/data/postgres"
	"github.com/hstarorg/pg-one/internal/infra/secretbox"
	"github.com/hstarorg/pg-one/internal/infra/sqlguard"
)

var (
	ErrTicketNotFound      = errors.New("ticket not found")
	ErrJobNotFound         = errors.New("job not found")
	ErrTicketImmutable     = errors.New("ticket is already submitted and immutable")
	ErrRevisionConflict    = errors.New("ticket draft revision conflict")
	ErrIdempotencyConflict = errors.New("idempotency key conflict")
	ErrRiskConfirmRequired = errors.New("explicit risk confirmation required for SQL review warnings")
	ErrSQLPolicyBlocked    = errors.New("ticket SQL blocked by policy review")
	ErrTargetChanged       = errors.New("ticket target snapshot changed")
	ErrInvalidJobState     = errors.New("job state does not allow this operation")
)

type PostgresTicketExecutor interface {
	Execute(ctx context.Context, ep postgres.Endpoint, plan postgres.TicketExecutionPlan) postgres.TicketExecutionOutcome
}

type TicketConfig struct {
	DefaultSchema         string `json:"defaultSchema,omitempty"`
	Timing                string `json:"timing"` // "immediate" | "scheduled" | "manual"
	ScheduledAt           string `json:"scheduledAt,omitempty"`
	TransactionMode       string `json:"transactionMode"`     // "single_tx" | "autocommit"
	StatementTimeoutSec   int    `json:"statementTimeoutSec"` // default 300
	LockTimeoutSec        int    `json:"lockTimeoutSec"`      // default 5
	SkipSQLReviewWarnings bool   `json:"skipSqlReviewWarnings,omitempty"`
}

type TicketTargetSnapshot struct {
	ServerID         string `json:"serverId"`
	ServerName       string `json:"serverName"`
	TargetRevision   int64  `json:"targetRevision"`
	SystemIdentifier string `json:"systemIdentifier,omitempty"`
	DatabaseID       string `json:"databaseId"`
	DatabaseOID      int64  `json:"databaseOid"`
	DatabaseName     string `json:"databaseName"`
	DefaultSchema    string `json:"defaultSchema,omitempty"`
	AdminRole        string `json:"adminRole,omitempty"`
	ExecutionRole    string `json:"executionRole"`
}

const EphemeralSecretPlaceholder = "{{PGONE_EPHEMERAL_SECRET_LITERAL}}"

const (
	TicketSourceManual    = "manual"
	TicketSourceUICatalog = "ui_catalog"
	TicketSourceUIRole    = "ui_role"
)

type TicketJobPayload struct {
	TicketID   string       `json:"ticketId"`
	TicketNum  int64        `json:"ticketNumber"`
	Kind       string       `json:"kind"`
	Statements []string     `json:"statements"`
	Config     TicketConfig `json:"config"`
}

type TicketJobResult struct {
	FailedStage       string                           `json:"failedStage,omitempty"`
	ConfirmedRollback bool                             `json:"confirmedRollback,omitempty"`
	ObservedDBOID     int64                            `json:"observedDbOid,omitempty"`
	Statements        []postgres.TicketStatementResult `json:"statements"`
}

type JobDTO struct {
	ID                 string                           `json:"id"`
	ServerID           string                           `json:"serverId"`
	DatabaseID         string                           `json:"databaseId,omitempty"`
	Kind               string                           `json:"kind"`
	Status             string                           `json:"status"`
	AvailableAt        string                           `json:"availableAt"`
	ClaimedAt          string                           `json:"claimedAt,omitempty"`
	CancelRequestedAt  string                           `json:"cancelRequestedAt,omitempty"`
	FinishedAt         string                           `json:"finishedAt,omitempty"`
	DurationMs         *int64                           `json:"durationMs,omitempty"`
	ErrorCode          string                           `json:"errorCode,omitempty"`
	ErrorMessage       string                           `json:"errorMessage,omitempty"`
	FailedStage        string                           `json:"failedStage,omitempty"`
	ConfirmedRollback  bool                             `json:"confirmedRollback,omitempty"`
	Statements         []postgres.TicketStatementResult `json:"statements,omitempty"`
	ReconciledBy       string                           `json:"reconciledBy,omitempty"`
	ReconciledAt       string                           `json:"reconciledAt,omitempty"`
	ReconciliationNote string                           `json:"reconciliationNote,omitempty"`
	CreatedAt          string                           `json:"createdAt"`
}

type TicketDTO struct {
	ID                 string                   `json:"id"`
	Number             int64                    `json:"number"`
	ServerID           string                   `json:"serverId"`
	DatabaseID         string                   `json:"databaseId"`
	DatabaseName       string                   `json:"databaseName"`
	Kind               string                   `json:"kind"`
	Source             string                   `json:"source"`
	ActionTag          string                   `json:"actionTag,omitempty"`
	Status             string                   `json:"status"`
	Title              string                   `json:"title"`
	Reason             string                   `json:"reason"`
	SQLText            string                   `json:"sqlText"`
	RollbackSQL        string                   `json:"rollbackSql,omitempty"`
	ParentTicketNumber *int64                   `json:"parentTicketNumber,omitempty"`
	Config             TicketConfig             `json:"config"`
	ReviewFindings     []sqlguard.ReviewFinding `json:"reviewFindings"`
	Revision           int64                    `json:"revision"`
	SubmittedAt        string                   `json:"submittedAt,omitempty"`
	JobID              string                   `json:"jobId,omitempty"`
	TargetSnapshot     *TicketTargetSnapshot    `json:"targetSnapshot,omitempty"`
	ExecutionRole      string                   `json:"executionRole"`
	CreatedBy          string                   `json:"createdBy"`
	CreatedAt          string                   `json:"createdAt"`
	UpdatedAt          string                   `json:"updatedAt"`
	DurationMs         *int64                   `json:"durationMs,omitempty"`
	ErrorCode          string                   `json:"errorCode,omitempty"`
	ErrorMessage       string                   `json:"errorMessage,omitempty"`
	FailedStage        string                   `json:"failedStage,omitempty"`
	Statements         []postgres.TicketStatementResult `json:"statements,omitempty"`
	ReconciledBy       string                   `json:"reconciledBy,omitempty"`
	ReconciledAt       string                   `json:"reconciledAt,omitempty"`
	ReconciliationNote string                   `json:"reconciliationNote,omitempty"`
	Timeline           []AuditEvent             `json:"timeline,omitempty"`
}

type ReviewTicketSQLRequest struct {
	DatabaseID      string `json:"databaseId,omitempty"`
	Kind            string `json:"kind"`
	TransactionMode string `json:"transactionMode"`
	SQLText         string `json:"sqlText"`
}

type CreateTicketRequest struct {
	DatabaseID         string       `json:"databaseId"`
	ExecutionRole      string       `json:"executionRole,omitempty"`
	Kind               string       `json:"kind"`
	Title              string       `json:"title"`
	Reason             string       `json:"reason"`
	SQLText            string       `json:"sqlText"`
	RollbackSQL        string       `json:"rollbackSql,omitempty"`
	ParentTicketNumber *int64       `json:"parentTicketNumber,omitempty"`
	Config             TicketConfig `json:"config"`
	AsDraft            bool         `json:"asDraft"`
	ConfirmWarnings    bool         `json:"confirmWarnings"`
}

type UpdateDraftTicketRequest struct {
	DatabaseID    string       `json:"databaseId"`
	ExecutionRole string       `json:"executionRole,omitempty"`
	Kind          string       `json:"kind"`
	Title         string       `json:"title"`
	Reason        string       `json:"reason"`
	SQLText       string       `json:"sqlText"`
	RollbackSQL   string       `json:"rollbackSql,omitempty"`
	Config        TicketConfig `json:"config"`
	Revision      int64        `json:"revision"`
}

type ExecuteTicketRequest struct {
	Revision        int64         `json:"revision,omitempty"`
	ConfirmWarnings bool          `json:"confirmWarnings,omitempty"`
	Config          *TicketConfig `json:"config,omitempty"`
}

type ReconcileJobRequest struct {
	Outcome string `json:"outcome"` // "succeeded" | "failed"
	Note    string `json:"note"`
}

type SystemTicketActionRequest struct {
	DatabaseName    string   // target database name to connect to (defaults to server maintenance database)
	Source          string   // "ui_catalog" | "ui_role"
	ActionTag       string   // e.g. "database.create", "role.grant_template"
	Title           string
	Reason          string
	RedactedSQLText string   // persisted permanently in tickets.sql_text (passwords masked as '********')
	Statements      []string // executed on PostgreSQL; may include EphemeralSecretPlaceholder
	EphemeralSecret string   // optional secret (e.g. SCRAM-SHA-256 verifier) encrypted at rest and wiped on completion
	TransactionMode string   // "single_tx" (default) | "autocommit" (e.g. CREATE DATABASE)
	AuditAction     string
	AuditTarget     string
	AuditDetail     string
}

type Tickets struct {
	servers  *data.ServerStore
	dbRefs   *data.DatabaseRefStore
	store    *data.TicketStore
	audit    *data.AuditStore
	pgCat    PostgresCatalog
	executor PostgresTicketExecutor
	box      *secretbox.Box

	workerOwner string
	wakeCh      chan struct{}

	mu         sync.Mutex
	runningCtx map[string]context.CancelFunc // jobID -> cancelFunc
	jobWaiters map[string]chan struct{}      // jobID -> closed when job reaches terminal state
	wg         sync.WaitGroup
}

func NewTickets(
	servers *data.ServerStore,
	dbRefs *data.DatabaseRefStore,
	store *data.TicketStore,
	audit *data.AuditStore,
	pgCat PostgresCatalog,
	executor PostgresTicketExecutor,
	box *secretbox.Box,
) *Tickets {
	ownerID, _ := newWorkerOwnerID()
	return &Tickets{
		servers:     servers,
		dbRefs:      dbRefs,
		store:       store,
		audit:       audit,
		pgCat:       pgCat,
		executor:    executor,
		box:         box,
		workerOwner: ownerID,
		wakeCh:      make(chan struct{}, 1),
		runningCtx:  make(map[string]context.CancelFunc),
		jobWaiters:  make(map[string]chan struct{}),
	}
}

// StartWorker recovers any orphaned running jobs from a previous crash into needs_reconciliation
// (without auto-replaying them) and runs the persistent job queue dispatcher until ctx is cancelled.
func (t *Tickets) StartWorker(ctx context.Context) {
	if n, err := t.store.RecoverOrphanedRunningJobs(ctx, t.workerOwner, time.Now().UTC()); err != nil {
		slog.Error("recover orphaned jobs failed", "error", err)
	} else if n > 0 {
		slog.Warn("marked orphaned running jobs as needs_reconciliation", "count", n)
	}

	t.wg.Add(1)
	go func() {
		defer t.wg.Done()
		t.workerLoop(ctx)
	}()
}

// Wait blocks until the ticket dispatcher and all in-flight claimed job goroutines exit.
func (t *Tickets) Wait() {
	t.wg.Wait()
}

func (t *Tickets) notifyWorker() {
	select {
	case t.wakeCh <- struct{}{}:
	default:
	}
}

const maxTicketSQLBytes = 256 * 1024

func (t *Tickets) ReviewSQL(ctx context.Context, serverID string, req ReviewTicketSQLRequest) (sqlguard.TicketBatchAnalysis, error) {
	_, found, err := t.servers.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return sqlguard.TicketBatchAnalysis{}, err
	}
	if !found {
		return sqlguard.TicketBatchAnalysis{}, ErrServerNotFound
	}
	if len(strings.TrimSpace(req.SQLText)) > maxTicketSQLBytes {
		return sqlguard.TicketBatchAnalysis{}, &FieldError{
			Field:   "sqlText",
			Message: "Ticket SQL must be at most 256 KiB.",
		}
	}
	kind := normalizeTicketKind(req.Kind)
	txMode := normalizeTxMode(req.TransactionMode)
	return sqlguard.SplitAndReviewTicketSQL(req.SQLText, kind, txMode), nil
}

type TicketListResult struct {
	Tickets    []TicketDTO `json:"tickets"`
	TotalCount int         `json:"totalCount"`
	HasMore    bool        `json:"hasMore"`
	NextCursor string      `json:"nextCursor,omitempty"`
}

func (t *Tickets) List(ctx context.Context, serverID string, filter data.TicketFilter) (TicketListResult, error) {
	// Allow listing historical tickets even after a server is retired (spec 3.1 / PRD 7.3)
	_, found, err := t.servers.GetAny(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return TicketListResult{}, err
	}
	if !found {
		return TicketListResult{}, ErrServerNotFound
	}
	page, err := t.store.ListTickets(ctx, strings.TrimSpace(serverID), filter)
	if err != nil {
		return TicketListResult{}, err
	}
	out := make([]TicketDTO, 0, len(page.Tickets))
	for _, rec := range page.Tickets {
		out = append(out, toTicketDTO(rec, nil))
	}
	return TicketListResult{
		Tickets:    out,
		TotalCount: page.TotalCount,
		HasMore:    page.HasMore,
		NextCursor: page.NextCursor,
	}, nil
}

func (t *Tickets) Get(ctx context.Context, serverID, ticketID string) (TicketDTO, error) {
	_, found, err := t.servers.GetAny(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return TicketDTO{}, err
	}
	if !found {
		return TicketDTO{}, ErrServerNotFound
	}
	rec, found, err := t.store.GetTicket(ctx, strings.TrimSpace(serverID), strings.TrimSpace(ticketID))
	if err != nil {
		return TicketDTO{}, err
	}
	if !found {
		return TicketDTO{}, ErrTicketNotFound
	}

	var timeline []AuditEvent
	if rec.JobID != "" && t.audit != nil {
		events, aErr := t.audit.ListByJob(ctx, rec.ServerID, rec.JobID)
		if aErr == nil {
			timeline = make([]AuditEvent, 0, len(events))
			for _, e := range events {
				timeline = append(timeline, AuditEvent{
					ID:        e.ID,
					ActorType: e.ActorType,
					Actor:     e.ActorName,
					Action:    e.Action,
					Outcome:   e.Outcome,
					Target:    e.Target,
					Detail:    e.Detail,
					CreatedAt: e.CreatedAt.UTC().Format(time.RFC3339),
				})
			}
		}
	}
	return toTicketDTO(rec, timeline), nil
}

func (t *Tickets) GetJob(ctx context.Context, serverID, jobID string) (JobDTO, error) {
	_, found, err := t.servers.GetAny(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return JobDTO{}, err
	}
	if !found {
		return JobDTO{}, ErrServerNotFound
	}
	job, found, err := t.store.GetJob(ctx, strings.TrimSpace(serverID), strings.TrimSpace(jobID))
	if err != nil {
		return JobDTO{}, err
	}
	if !found {
		return JobDTO{}, ErrJobNotFound
	}
	return toJobDTO(job), nil
}

func (t *Tickets) Create(
	ctx context.Context,
	actor, serverID, idempotencyKey string,
	req CreateTicketRequest,
) (TicketDTO, bool, error) {
	srv, dbRef, err := t.resolveActiveTarget(ctx, serverID, req.DatabaseID)
	if err != nil {
		return TicketDTO{}, false, err
	}

	execRole, err := resolveExecutionRole(req.ExecutionRole, srv.AdminConn.Username)
	if err != nil {
		return TicketDTO{}, false, err
	}

	kind, title, reason, sqlText, cfg, analysis, err := validateTicketFields(
		req.Kind, req.Title, req.Reason, req.SQLText, req.Config, req.AsDraft, req.ConfirmWarnings,
	)
	if err != nil {
		return TicketDTO{}, false, err
	}

	if len(strings.TrimSpace(req.RollbackSQL)) > maxTicketSQLBytes {
		return TicketDTO{}, false, &FieldError{
			Field:   "rollbackSql",
			Message: "Rollback SQL must be at most 256 KiB.",
		}
	}

	cfgBytes, _ := json.Marshal(cfg)
	revBytes, _ := json.Marshal(analysis.Findings)

	if req.AsDraft {
		draft, err := t.store.CreateDraft(ctx, data.TicketRecord{
			ServerID:           srv.ID,
			DatabaseID:         dbRef.ID,
			DatabaseName:       dbRef.Name,
			Kind:               kind,
			Title:              title,
			Reason:             reason,
			SQLText:            sqlText,
			RollbackSQL:        strings.TrimSpace(req.RollbackSQL),
			ParentTicketNumber: req.ParentTicketNumber,
			ConfigJSON:         string(cfgBytes),
			ReviewJSON:         string(revBytes),
			ExecutionRole:      execRole,
			CreatedBy:          actor,
		})
		if err != nil {
			return TicketDTO{}, false, err
		}
		return toTicketDTO(draft, nil), false, nil
	}

	snapshot := TicketTargetSnapshot{
		ServerID:         srv.ID,
		ServerName:       srv.Name,
		TargetRevision:   int64(srv.TargetRevision),
		SystemIdentifier: srv.SystemIdentifier,
		DatabaseID:       dbRef.ID,
		DatabaseOID:      dbRef.PostgresOID,
		DatabaseName:     dbRef.Name,
		DefaultSchema:    cfg.DefaultSchema,
		AdminRole:        srv.AdminConn.Username,
		ExecutionRole:    execRole,
	}
	snapBytes, _ := json.Marshal(snapshot)

	availAt, err := computeAvailableAt(cfg, time.Now().UTC())
	if err != nil {
		return TicketDTO{}, false, err
	}

	opKey := strings.TrimSpace(idempotencyKey)
	if opKey == "" {
		opKey, _ = newWorkerOwnerID()
	}
	reqHash := hashTicketRequest(srv.ID, dbRef.ID, execRole, kind, title, reason, sqlText, cfg)

	payloadBytes, _ := json.Marshal(TicketJobPayload{
		Kind:       kind,
		Statements: analysis.Statements,
		Config:     cfg,
	})

	job := data.JobRecord{
		ServerID:       srv.ID,
		DatabaseID:     dbRef.ID,
		Kind:           "ticket",
		Status:         "queued",
		ActorType:      "admin",
		ActorName:      actor,
		OperationKey:   opKey,
		RequestHash:    reqHash,
		Payload:        string(payloadBytes),
		TargetSnapshot: string(snapBytes),
		AvailableAt:    availAt,
	}

	auditEvt := data.AuditEventRecord{
		ServerID:       srv.ID,
		DatabaseID:     dbRef.ID,
		ActorType:      "admin",
		ActorName:      actor,
		Action:         "ticket.submitted",
		Outcome:        "succeeded",
		Target:         fmt.Sprintf("%s/%s", srv.Name, dbRef.Name),
		TargetSnapshot: string(snapBytes),
		Detail:         fmt.Sprintf("Submitted %s ticket %q as role %q (%d statement(s), mode=%s, timing=%s)", kind, title, execRole, len(analysis.Statements), cfg.TransactionMode, cfg.Timing),
	}

	created, dedup, err := t.store.CreateAndSubmit(ctx, data.TicketRecord{
		ServerID:           srv.ID,
		DatabaseID:         dbRef.ID,
		DatabaseName:       dbRef.Name,
		Kind:               kind,
		Title:              title,
		Reason:             reason,
		SQLText:            sqlText,
		RollbackSQL:        strings.TrimSpace(req.RollbackSQL),
		ParentTicketNumber: req.ParentTicketNumber,
		ConfigJSON:         string(cfgBytes),
		ReviewJSON:         string(revBytes),
		TargetSnapshot:     string(snapBytes),
		ExecutionRole:      execRole,
		CreatedBy:          actor,
	}, job, auditEvt)
	if errors.Is(err, data.ErrIdempotencyConflict) {
		return TicketDTO{}, false, ErrIdempotencyConflict
	}
	if err != nil {
		return TicketDTO{}, false, err
	}

	if cfg.Timing == "immediate" {
		t.notifyWorker()
	}
	dto, err := t.Get(ctx, srv.ID, created.ID)
	if err != nil {
		return toTicketDTO(created, nil), dedup, nil
	}
	return dto, dedup, nil
}

func (t *Tickets) UpdateDraft(
	ctx context.Context,
	serverID, ticketID string,
	req UpdateDraftTicketRequest,
) (TicketDTO, error) {
	srv, dbRef, err := t.resolveActiveTarget(ctx, serverID, req.DatabaseID)
	if err != nil {
		return TicketDTO{}, err
	}
	execRole, err := resolveExecutionRole(req.ExecutionRole, srv.AdminConn.Username)
	if err != nil {
		return TicketDTO{}, err
	}
	kind, title, reason, sqlText, cfg, analysis, err := validateTicketFields(
		req.Kind, req.Title, req.Reason, req.SQLText, req.Config, true, true,
	)
	if err != nil {
		return TicketDTO{}, err
	}

	cfgBytes, _ := json.Marshal(cfg)
	revBytes, _ := json.Marshal(analysis.Findings)

	if len(strings.TrimSpace(req.RollbackSQL)) > maxTicketSQLBytes {
		return TicketDTO{}, &FieldError{
			Field:   "rollbackSql",
			Message: "Rollback SQL must be at most 256 KiB.",
		}
	}

	updated, err := t.store.UpdateDraft(ctx, data.TicketRecord{
		ID:            strings.TrimSpace(ticketID),
		ServerID:      srv.ID,
		DatabaseID:    dbRef.ID,
		DatabaseName:  dbRef.Name,
		Kind:          kind,
		Title:         title,
		Reason:        reason,
		SQLText:       sqlText,
		RollbackSQL:   strings.TrimSpace(req.RollbackSQL),
		ConfigJSON:    string(cfgBytes),
		ReviewJSON:    string(revBytes),
		ExecutionRole: execRole,
	}, req.Revision)
	if errors.Is(err, data.ErrTicketAlreadySubmitted) {
		return TicketDTO{}, ErrTicketImmutable
	}
	if errors.Is(err, data.ErrTicketRevisionMismatch) {
		return TicketDTO{}, ErrRevisionConflict
	}
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			return TicketDTO{}, ErrTicketNotFound
		}
		return TicketDTO{}, err
	}
	return toTicketDTO(updated, nil), nil
}

// Execute either submits a saved draft ticket into the job queue OR promotes a staged/scheduled
// queued ticket to run immediately.
func (t *Tickets) Execute(
	ctx context.Context,
	actor, serverID, ticketID, idempotencyKey string,
	req ExecuteTicketRequest,
) (TicketDTO, error) {
	srv, found, err := t.servers.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return TicketDTO{}, err
	}
	if !found {
		return TicketDTO{}, ErrServerNotFound
	}

	existing, found, err := t.store.GetTicket(ctx, srv.ID, strings.TrimSpace(ticketID))
	if err != nil {
		return TicketDTO{}, err
	}
	if !found {
		return TicketDTO{}, ErrTicketNotFound
	}

	// Case A: Already submitted & queued (e.g. manual stage or future scheduled window) -> promote to immediate execution
	if existing.SubmittedAt != nil {
		if existing.Job == nil {
			return TicketDTO{}, ErrInvalidJobState
		}
		if strings.TrimSpace(idempotencyKey) != "" && existing.Job.OperationKey == strings.TrimSpace(idempotencyKey) {
			return t.Get(ctx, srv.ID, existing.ID)
		}
		if existing.Job.Status == "queued" {
			_, err := t.store.PromoteQueuedJobNow(ctx, srv.ID, existing.Job.ID, time.Now().UTC())
			if err != nil {
				return TicketDTO{}, err
			}
			t.notifyWorker()
			return t.Get(ctx, srv.ID, existing.ID)
		}
		return TicketDTO{}, ErrTicketImmutable
	}

	// Case B: Draft ticket -> validate policies, snapshot target, and enqueue job
	dbRef, found, err := t.dbRefs.GetActive(ctx, srv.ID, existing.DatabaseID)
	if err != nil {
		return TicketDTO{}, err
	}
	if !found {
		return TicketDTO{}, ErrDatabaseNotFound
	}

	var cfg TicketConfig
	_ = json.Unmarshal([]byte(existing.ConfigJSON), &cfg)
	savedDefaultSchema := cfg.DefaultSchema
	if req.Config != nil {
		cfg = *req.Config
		if strings.TrimSpace(cfg.DefaultSchema) == "" {
			cfg.DefaultSchema = savedDefaultSchema
		}
	}
	confirmWarnings := req.ConfirmWarnings || cfg.SkipSQLReviewWarnings

	kind, title, reason, sqlText, normCfg, analysis, err := validateTicketFields(
		existing.Kind, existing.Title, existing.Reason, existing.SQLText, cfg, false, confirmWarnings,
	)
	if err != nil {
		return TicketDTO{}, err
	}

	availAt, err := computeAvailableAt(normCfg, time.Now().UTC())
	if err != nil {
		return TicketDTO{}, err
	}

	execRole, err := resolveExecutionRole(existing.ExecutionRole, srv.AdminConn.Username)
	if err != nil {
		return TicketDTO{}, err
	}

	snapshot := TicketTargetSnapshot{
		ServerID:         srv.ID,
		ServerName:       srv.Name,
		TargetRevision:   int64(srv.TargetRevision),
		SystemIdentifier: srv.SystemIdentifier,
		DatabaseID:       dbRef.ID,
		DatabaseOID:      dbRef.PostgresOID,
		DatabaseName:     dbRef.Name,
		DefaultSchema:    cfg.DefaultSchema,
		AdminRole:        srv.AdminConn.Username,
		ExecutionRole:    execRole,
	}
	snapBytes, _ := json.Marshal(snapshot)
	cfgBytes, _ := json.Marshal(normCfg)
	revBytes, _ := json.Marshal(analysis.Findings)

	opKey := strings.TrimSpace(idempotencyKey)
	if opKey == "" {
		opKey = "exec_" + existing.ID
	}
	reqHash := hashTicketRequest(srv.ID, dbRef.ID, execRole, kind, title, reason, sqlText, normCfg)

	payloadBytes, _ := json.Marshal(TicketJobPayload{
		TicketID:   existing.ID,
		TicketNum:  existing.Number,
		Kind:       kind,
		Statements: analysis.Statements,
		Config:     normCfg,
	})

	job := data.JobRecord{
		ServerID:       srv.ID,
		DatabaseID:     dbRef.ID,
		Kind:           "ticket",
		Status:         "queued",
		ActorType:      "admin",
		ActorName:      actor,
		OperationKey:   opKey,
		RequestHash:    reqHash,
		Payload:        string(payloadBytes),
		TargetSnapshot: string(snapBytes),
		AvailableAt:    availAt,
	}
	auditEvt := data.AuditEventRecord{
		ServerID:       srv.ID,
		DatabaseID:     dbRef.ID,
		ActorType:      "admin",
		ActorName:      actor,
		Action:         "ticket.submitted",
		Outcome:        "succeeded",
		Target:         fmt.Sprintf("%s/%s", srv.Name, dbRef.Name),
		TargetSnapshot: string(snapBytes),
		Detail:         fmt.Sprintf("Submitted draft #%d %q as role %q for execution (%d statement(s))", existing.Number, title, execRole, len(analysis.Statements)),
	}

	_, _, err = t.store.SubmitDraft(
		ctx, srv.ID, existing.ID, req.Revision,
		string(snapBytes), execRole, string(cfgBytes), string(revBytes),
		job, auditEvt,
	)
	if errors.Is(err, data.ErrIdempotencyConflict) {
		return TicketDTO{}, ErrIdempotencyConflict
	}
	if errors.Is(err, data.ErrTicketRevisionMismatch) {
		return TicketDTO{}, ErrRevisionConflict
	}
	if errors.Is(err, data.ErrTicketAlreadySubmitted) {
		return TicketDTO{}, ErrTicketImmutable
	}
	if err != nil {
		return TicketDTO{}, err
	}

	if normCfg.Timing == "immediate" {
		t.notifyWorker()
	}
	return t.Get(ctx, srv.ID, existing.ID)
}

func (t *Tickets) CancelJob(ctx context.Context, actor, serverID, jobID string) (JobDTO, error) {
	_, found, err := t.servers.GetAny(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return JobDTO{}, err
	}
	if !found {
		return JobDTO{}, ErrServerNotFound
	}

	job, found, err := t.store.RequestCancelJob(ctx, strings.TrimSpace(serverID), strings.TrimSpace(jobID), actor, time.Now().UTC())
	if err != nil {
		return JobDTO{}, err
	}
	if !found {
		return JobDTO{}, ErrJobNotFound
	}

	// Signal live worker context immediately if job is currently executing in this process
	t.mu.Lock()
	cancelFn, running := t.runningCtx[job.ID]
	t.mu.Unlock()
	if running && cancelFn != nil {
		cancelFn()
	}

	return toJobDTO(job), nil
}

func (t *Tickets) ReconcileJob(
	ctx context.Context,
	actor, serverID, jobID string,
	req ReconcileJobRequest,
) (JobDTO, error) {
	_, found, err := t.servers.GetAny(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return JobDTO{}, err
	}
	if !found {
		return JobDTO{}, ErrServerNotFound
	}

	outcome := strings.TrimSpace(req.Outcome)
	if outcome != "succeeded" && outcome != "failed" {
		return JobDTO{}, &FieldError{
			Field:   "outcome",
			Message: "Select either 'succeeded' (confirmed committed) or 'failed' (confirmed rolled back).",
		}
	}
	note := strings.TrimSpace(req.Note)
	if note == "" {
		return JobDTO{}, &FieldError{
			Field:   "note",
			Message: "Enter your verification note explaining what you observed on the target database.",
		}
	}

	job, err := t.store.ReconcileJob(ctx, strings.TrimSpace(serverID), strings.TrimSpace(jobID), actor, outcome, note, time.Now().UTC())
	if err != nil {
		if strings.Contains(err.Error(), "not needs_reconciliation") {
			return JobDTO{}, ErrInvalidJobState
		}
		if strings.Contains(err.Error(), "no rows") {
			return JobDTO{}, ErrJobNotFound
		}
		return JobDTO{}, err
	}
	return toJobDTO(job), nil
}

// ============================================================================
// Persistent Background Worker Loop
// ============================================================================

const (
	workerPollInterval = 250 * time.Millisecond
	workerLeaseTTL     = 30 * time.Second
	workerRenewTick    = 5 * time.Second
)

func (t *Tickets) workerLoop(ctx context.Context) {
	ticker := time.NewTicker(workerPollInterval)
	defer ticker.Stop()

	for {
		// Drain all runnable jobs across distinct servers
		for {
			if ctx.Err() != nil {
				return
			}
			job, claimed, err := t.store.ClaimNextRunnable(ctx, t.workerOwner, workerLeaseTTL, time.Now().UTC())
			if err != nil {
				slog.Error("claim job failed", "error", err)
				break
			}
			if !claimed {
				break
			}
			// Run each claimed server's job in its own goroutine so independent servers don't block each other,
			// while ClaimNextRunnable guarantees at most 1 running job per server_id!
			t.wg.Add(1)
			go func(claimedJob data.JobRecord) {
				defer t.wg.Done()
				t.runClaimedJob(ctx, claimedJob)
			}(job)
		}

		select {
		case <-ctx.Done():
			return
		case <-t.wakeCh:
		case <-ticker.C:
		}
	}
}

func (t *Tickets) runClaimedJob(appCtx context.Context, job data.JobRecord) {
	defer t.notifyWorker() // check if another job on this server is waiting right after completion

	// Decouple execution context from appCtx for a short grace window so fast in-flight DDL/DML
	// commits cleanly on rolling SIGTERM rather than immediately aborting as a user cancellation.
	execCtx, execCancel := context.WithCancel(context.Background())
	defer execCancel()

	jobDone := make(chan struct{})
	defer close(jobDone)
	go func() {
		select {
		case <-jobDone:
			return
		case <-appCtx.Done():
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			select {
			case <-jobDone:
			case <-timer.C:
				execCancel()
			}
		}
	}()

	t.mu.Lock()
	t.runningCtx[job.ID] = execCancel
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.runningCtx, job.ID)
		t.mu.Unlock()
	}()

	// Start background lease renewal & external cancellation watcher
	stopRenew := make(chan struct{})
	defer close(stopRenew)
	go func() {
		renewTicker := time.NewTicker(workerRenewTick)
		defer renewTicker.Stop()
		for {
			select {
			case <-stopRenew:
				return
			case <-appCtx.Done():
				return
			case <-renewTicker.C:
				cancelReq, err := t.store.RenewLease(context.Background(), job.ID, job.LeaseID, workerLeaseTTL, time.Now().UTC())
				if err != nil {
					execCancel()
					return
				}
				if cancelReq {
					execCancel()
				}
			}
		}
	}()

	var snap TicketTargetSnapshot
	if err := json.Unmarshal([]byte(job.TargetSnapshot), &snap); err != nil {
		t.finishClaimedJob(job, "failed", 0, "", "invalid_snapshot", "Corrupted target snapshot JSON.", "ticket.failed")
		return
	}
	var payload TicketJobPayload
	if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
		t.finishClaimedJob(job, "failed", 0, "", "invalid_payload", "Corrupted ticket job payload JSON.", "ticket.failed")
		return
	}

	// Verify active server & target compatibility before dialing PostgreSQL (spec 3.3 & 4.2):
	// Password rotation is permitted, but server retirement, target_revision change, admin role change,
	// or database ref retirement/rename invalidates the queued snapshot!
	srv, found, err := t.servers.GetActive(context.Background(), job.ServerID)
	if err != nil || !found {
		t.finishClaimedJob(job, "failed", 0, "", "target_changed", "Target PostgreSQL server was retired or removed before execution.", "ticket.failed")
		return
	}
	if snap.TargetRevision > 0 && int64(srv.TargetRevision) != snap.TargetRevision {
		t.finishClaimedJob(job, "failed", 0, "", "target_changed", "Server endpoint or target revision changed since ticket submission; clone into a new ticket to re-confirm.", "ticket.failed")
		return
	}
	if snap.AdminRole != "" && srv.AdminConn.Username != snap.AdminRole {
		t.finishClaimedJob(job, "failed", 0, "", "target_changed", fmt.Sprintf("Server admin connection role changed from %q to %q since submission.", snap.AdminRole, srv.AdminConn.Username), "ticket.failed")
		return
	}
	if snap.AdminRole == "" && snap.ExecutionRole != "" && srv.AdminConn.Username != snap.ExecutionRole {
		t.finishClaimedJob(job, "failed", 0, "", "target_changed", fmt.Sprintf("Server admin execution role changed from %q to %q since submission.", snap.ExecutionRole, srv.AdminConn.Username), "ticket.failed")
		return
	}

	dbRef, found, err := t.dbRefs.GetActive(context.Background(), srv.ID, job.DatabaseID)
	if err != nil || !found {
		t.finishClaimedJob(job, "failed", 0, "", "target_changed", fmt.Sprintf("Target database %q is no longer active on this server.", snap.DatabaseName), "ticket.failed")
		return
	}
	if dbRef.PostgresOID != snap.DatabaseOID || dbRef.Name != snap.DatabaseName {
		t.finishClaimedJob(job, "failed", 0, "", "target_changed", fmt.Sprintf("Target database identity changed (expected %s/OID %d, current %s/OID %d).", snap.DatabaseName, snap.DatabaseOID, dbRef.Name, dbRef.PostgresOID), "ticket.failed")
		return
	}

	// Check if cancel was already requested right as we claimed the job
	if curJob, ok, _ := t.store.GetJob(context.Background(), job.ServerID, job.ID); ok && curJob.CancelRequestedAt != nil {
		t.finishClaimedJob(job, "cancelled", 0, "", "57014", "Cancelled before PostgreSQL connection opened.", "ticket.cancelled")
		return
	}

	adminSecret, err := t.box.Open(srv.AdminConn.CredentialCiphertext, srv.ID+":admin")
	if err != nil {
		t.finishClaimedJob(job, "failed", 0, "", "credential_error", "Failed to decrypt server admin credential.", "ticket.failed")
		return
	}

	ep := postgres.Endpoint{
		Host:     srv.Host,
		Port:     srv.Port,
		Database: dbRef.Name,
		Username: srv.AdminConn.Username,
		Password: adminSecret,
		TLSMode:  srv.TLSMode,
		CARef:    srv.CARef,
	}

	defaultSchema := snap.DefaultSchema
	if defaultSchema == "" {
		defaultSchema = payload.Config.DefaultSchema
	}

	execStatements := append([]string(nil), payload.Statements...)
	needsSecret := false
	for _, s := range execStatements {
		if strings.Contains(s, EphemeralSecretPlaceholder) {
			needsSecret = true
			break
		}
	}
	if needsSecret {
		if strings.TrimSpace(job.EphemeralSecretCiphertext) == "" {
			t.finishClaimedJob(job, "failed", 0, "", "credential_expired", "Ephemeral credential for this role action is no longer available; submit a new action.", "ticket.failed")
			return
		}
		ephemeralPlain, decErr := t.box.Open(job.EphemeralSecretCiphertext, job.ServerID+":job_secret")
		if decErr != nil {
			t.finishClaimedJob(job, "failed", 0, "", "credential_error", "Failed to decrypt ephemeral role credential.", "ticket.failed")
			return
		}
		quotedSecret := postgres.QuoteLiteralDisplay(ephemeralPlain)
		for i, s := range execStatements {
			execStatements[i] = strings.ReplaceAll(s, EphemeralSecretPlaceholder, quotedSecret)
		}
	}

	outcome := t.executor.Execute(execCtx, ep, postgres.TicketExecutionPlan{
		ExpectedDatabaseOID: snap.DatabaseOID,
		ExpectedSystemID:    snap.SystemIdentifier,
		ExecutionRole:       snap.ExecutionRole,
		DefaultSchema:       defaultSchema,
		TransactionMode:     payload.Config.TransactionMode,
		StatementTimeoutSec: payload.Config.StatementTimeoutSec,
		LockTimeoutSec:      payload.Config.LockTimeoutSec,
		Statements:          execStatements,
	})

	resBytes, _ := json.Marshal(TicketJobResult{
		FailedStage:       outcome.FailedStage,
		ConfirmedRollback: outcome.ConfirmedRollback,
		ObservedDBOID:     outcome.ObservedDBOID,
		Statements:        outcome.Statements,
	})

	switch outcome.Outcome {
	case "succeeded":
		t.finishClaimedJob(
			job, "succeeded", outcome.DurationMs, string(resBytes), "", "",
			"ticket.succeeded",
		)
	case "cancelled":
		t.finishClaimedJob(
			job, "cancelled", outcome.DurationMs, string(resBytes), outcome.ErrorCode, outcome.ErrorMessage,
			"ticket.cancelled",
		)
	case "needs_reconciliation":
		t.finishClaimedJob(
			job, "needs_reconciliation", outcome.DurationMs, string(resBytes), outcome.ErrorCode, outcome.ErrorMessage,
			"ticket.needs_reconciliation",
		)
	case "target_changed":
		t.finishClaimedJob(
			job, "failed", outcome.DurationMs, string(resBytes), "target_changed", outcome.ErrorMessage,
			"ticket.failed",
		)
	default:
		t.finishClaimedJob(
			job, "failed", outcome.DurationMs, string(resBytes), outcome.ErrorCode, outcome.ErrorMessage,
			"ticket.failed",
		)
	}
}

func (t *Tickets) finishClaimedJob(
	job data.JobRecord,
	finalStatus string,
	durationMs int64,
	resultJSON, errCode, errSummary, auditAction string,
) {
	auditOutcome := "succeeded"
	if finalStatus == "failed" || finalStatus == "needs_reconciliation" {
		auditOutcome = "failed"
	}
	detail := fmt.Sprintf("Job %s finished with status %s (%d ms)", job.ID, finalStatus, durationMs)
	if errSummary != "" {
		detail = fmt.Sprintf("Job %s %s: %s", job.ID, finalStatus, errSummary)
	}

	err := t.store.CompleteJob(
		context.Background(),
		job.ID,
		job.LeaseID,
		finalStatus,
		durationMs,
		resultJSON,
		errCode,
		errSummary,
		data.AuditEventRecord{
			ServerID:       job.ServerID,
			DatabaseID:     job.DatabaseID,
			JobID:          job.ID,
			ActorType:      "system",
			ActorName:      "worker",
			Action:         auditAction,
			Outcome:        auditOutcome,
			Target:         job.ServerID,
			TargetSnapshot: job.TargetSnapshot,
			Detail:         detail,
		},
		time.Now().UTC(),
	)
	if err != nil {
		slog.Error("complete job persistence failed", "jobId", job.ID, "status", finalStatus, "error", err)
	}
	t.notifyJobDone(job.ID)
}

func (t *Tickets) subscribeJobDone(jobID string) <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	ch, ok := t.jobWaiters[jobID]
	if !ok {
		ch = make(chan struct{})
		t.jobWaiters[jobID] = ch
	}
	return ch
}

func (t *Tickets) notifyJobDone(jobID string) {
	t.mu.Lock()
	if ch, ok := t.jobWaiters[jobID]; ok {
		close(ch)
		delete(t.jobWaiters, jobID)
	}
	t.mu.Unlock()
}

// RunSystemAction enqueues a UI-originated write action (Catalog / Roles & Grants) as a first-class
// change ticket (tagged with Source + ActionTag and redacted SQL) into the per-server serial job queue,
// waits for the worker to execute it, and returns the completed TicketDTO (or unwrapped PostgreSQL error).
func (t *Tickets) RunSystemAction(
	ctx context.Context,
	actor, serverID string,
	req SystemTicketActionRequest,
) (TicketDTO, error) {
	srv, found, err := t.servers.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return TicketDTO{}, err
	}
	if !found {
		return TicketDTO{}, ErrServerNotFound
	}

	targetDBName := strings.TrimSpace(req.DatabaseName)
	if targetDBName == "" {
		targetDBName = srv.MaintenanceDatabase
	}
	dbRef, err := t.resolveActiveDatabaseByName(ctx, srv, targetDBName)
	if err != nil {
		return TicketDTO{}, err
	}

	txMode := req.TransactionMode
	if txMode != "autocommit" {
		txMode = "single_tx"
	}
	cfg := normalizeTicketConfig(TicketConfig{
		Timing:              "immediate",
		TransactionMode:     txMode,
		StatementTimeoutSec: 60,
		LockTimeoutSec:      10,
	})
	cfgBytes, _ := json.Marshal(cfg)

	execRole := srv.AdminConn.Username
	snapshot := TicketTargetSnapshot{
		ServerID:         srv.ID,
		ServerName:       srv.Name,
		TargetRevision:   int64(srv.TargetRevision),
		SystemIdentifier: srv.SystemIdentifier,
		DatabaseID:       dbRef.ID,
		DatabaseOID:      dbRef.PostgresOID,
		DatabaseName:     dbRef.Name,
		AdminRole:        srv.AdminConn.Username,
		ExecutionRole:    execRole,
	}
	snapBytes, _ := json.Marshal(snapshot)

	var ephemeralCipher string
	if req.EphemeralSecret != "" {
		sealed, sealErr := t.box.Seal(req.EphemeralSecret, srv.ID+":job_secret")
		if sealErr != nil {
			return TicketDTO{}, fmt.Errorf("encrypt ephemeral credential: %w", sealErr)
		}
		ephemeralCipher = sealed
	}

	opKey, _ := newWorkerOwnerID()
	sqlText := strings.TrimSpace(req.RedactedSQLText)
	if sqlText == "" {
		sqlText = strings.Join(req.Statements, ";\n") + ";"
	}
	title := strings.TrimSpace(req.Title)
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = title
	}
	reqHash := hashTicketRequest(srv.ID, dbRef.ID, execRole, "DDL", title, reason, sqlText, cfg)

	payloadBytes, _ := json.Marshal(TicketJobPayload{
		Kind:       "DDL",
		Statements: req.Statements,
		Config:     cfg,
	})

	auditAction := strings.TrimSpace(req.AuditAction)
	if auditAction == "" {
		auditAction = "ticket.submitted"
	}
	auditTarget := strings.TrimSpace(req.AuditTarget)
	if auditTarget == "" {
		auditTarget = fmt.Sprintf("%s/%s", srv.Name, dbRef.Name)
	}
	auditDetail := strings.TrimSpace(req.AuditDetail)
	if auditDetail == "" {
		auditDetail = title
	}

	job := data.JobRecord{
		ServerID:                  srv.ID,
		DatabaseID:                dbRef.ID,
		Kind:                      "ticket",
		Status:                    "queued",
		ActorType:                 "admin",
		ActorName:                 actor,
		OperationKey:              opKey,
		RequestHash:               reqHash,
		Payload:                   string(payloadBytes),
		EphemeralSecretCiphertext: ephemeralCipher,
		TargetSnapshot:            string(snapBytes),
		AvailableAt:               time.Now().UTC(),
	}
	auditEvt := data.AuditEventRecord{
		ServerID:       srv.ID,
		DatabaseID:     dbRef.ID,
		ActorType:      "admin",
		ActorName:      actor,
		Action:         auditAction,
		Outcome:        "succeeded",
		Target:         auditTarget,
		TargetSnapshot: string(snapBytes),
		Detail:         auditDetail,
	}

	source := req.Source
	if source != TicketSourceUICatalog && source != TicketSourceUIRole {
		source = TicketSourceManual
	}

	created, _, err := t.store.CreateAndSubmit(ctx, data.TicketRecord{
		ServerID:       srv.ID,
		DatabaseID:     dbRef.ID,
		DatabaseName:   dbRef.Name,
		Kind:           "DDL",
		Source:         source,
		ActionTag:      req.ActionTag,
		Title:          title,
		Reason:         reason,
		SQLText:        sqlText,
		ConfigJSON:     string(cfgBytes),
		ReviewJSON:     "[]",
		TargetSnapshot: string(snapBytes),
		ExecutionRole:  execRole,
		CreatedBy:      actor,
	}, job, auditEvt)
	if err != nil {
		return TicketDTO{}, err
	}

	waitCh := t.subscribeJobDone(created.JobID)
	t.notifyWorker()

	// Wait for the serial per-server worker to finish executing this ticket job.
	// waitCh wakes immediately on in-process job completion; the 2s ticker is a safety fallback.
	poll := time.NewTicker(2 * time.Second)
	defer poll.Stop()
	for {
		cur, gErr := t.Get(ctx, srv.ID, created.ID)
		if gErr != nil {
			if ctx.Err() != nil {
				t.cancelQueuedActionOnDisconnect(srv.ID, created.JobID, actor)
				return TicketDTO{}, ctx.Err()
			}
			return TicketDTO{}, gErr
		}
		if cur.Status != "queued" && cur.Status != "running" {
			if cur.Status == "succeeded" {
				return cur, nil
			}
			return cur, mapFailedTicketToError(cur)
		}
		select {
		case <-ctx.Done():
			t.cancelQueuedActionOnDisconnect(srv.ID, created.JobID, actor)
			return TicketDTO{}, ctx.Err()
		case <-waitCh:
		case <-poll.C:
		}
	}
}

func (t *Tickets) cancelQueuedActionOnDisconnect(serverID, jobID, actor string) {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if cancelled, _ := t.store.CancelIfQueued(
		cleanupCtx,
		serverID,
		jobID,
		actor,
		"Cancelled queued UI action because the caller disconnected or timed out before execution started",
		time.Now().UTC(),
	); cancelled {
		t.notifyJobDone(jobID)
	}
}

func (t *Tickets) resolveActiveDatabaseByName(
	ctx context.Context,
	srv data.ServerRecord,
	dbName string,
) (data.DatabaseRefRecord, error) {
	if dbRef, found, err := t.dbRefs.GetActiveByName(ctx, srv.ID, dbName); err != nil {
		return data.DatabaseRefRecord{}, err
	} else if found {
		return dbRef, nil
	}

	if t.pgCat != nil {
		secret, err := t.box.Open(srv.AdminConn.CredentialCiphertext, srv.ID+":admin")
		if err != nil {
			return data.DatabaseRefRecord{}, err
		}
		ep := postgres.Endpoint{
			Host:     srv.Host,
			Port:     srv.Port,
			Database: srv.MaintenanceDatabase,
			Username: srv.AdminConn.Username,
			Password: secret,
			TLSMode:  srv.TLSMode,
			CARef:    srv.CARef,
		}
		metas, err := t.pgCat.ListDatabases(ctx, ep)
		if err != nil {
			return data.DatabaseRefRecord{}, wrapPgError(err)
		}
		obs := make([]data.ObservedDatabase, 0, len(metas))
		for _, m := range metas {
			obs = append(obs, data.ObservedDatabase{
				PostgresOID: m.OID,
				Name:        m.Name,
				OwnerName:   m.Owner,
			})
		}
		if _, err := t.dbRefs.SyncObserved(ctx, srv.ID, obs, time.Now().UTC()); err != nil {
			return data.DatabaseRefRecord{}, err
		}
		if dbRef, found, err := t.dbRefs.GetActiveByName(ctx, srv.ID, dbName); err != nil {
			return data.DatabaseRefRecord{}, err
		} else if found {
			return dbRef, nil
		}
	}
	return data.DatabaseRefRecord{}, ErrDatabaseNotFound
}

func mapFailedTicketToError(tkt TicketDTO) error {
	code := strings.TrimSpace(tkt.ErrorCode)
	msg := strings.TrimSpace(tkt.ErrorMessage)
	if len(tkt.Statements) > 0 {
		last := tkt.Statements[len(tkt.Statements)-1]
		if last.ErrorCode != "" {
			code = last.ErrorCode
		}
		if last.ErrorMessage != "" {
			msg = last.ErrorMessage
		}
	}
	if msg == "" {
		msg = "Database operation failed during ticket execution."
	}
	switch code {
	case "42P04":
		return &PostgresError{Status: 409, Code: "duplicate_database", Message: msg}
	case "42P06":
		return &PostgresError{Status: 409, Code: "duplicate_schema", Message: msg}
	case "42710", "23505":
		return &PostgresError{Status: 409, Code: "duplicate_role", Message: msg}
	case "42501", "28000", "28P01":
		return &PostgresError{Status: 403, Code: "insufficient_privilege", Message: msg}
	case "42704":
		return &PostgresError{Status: 400, Code: "undefined_object", Message: msg}
	case "3D000":
		return &PostgresError{Status: 404, Code: "database_not_found", Message: msg}
	case "42P01", "3F000":
		return &PostgresError{Status: 404, Code: "relation_not_found", Message: msg}
	case "target_changed":
		return ErrTargetChanged
	default:
		return &PostgresError{Status: 422, Code: "postgres_error", Message: msg}
	}
}

// ============================================================================
// Validation & Mapping Helpers
// ============================================================================

func (t *Tickets) resolveActiveTarget(ctx context.Context, serverID, databaseID string) (data.ServerRecord, data.DatabaseRefRecord, error) {
	srv, found, err := t.servers.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return data.ServerRecord{}, data.DatabaseRefRecord{}, err
	}
	if !found {
		return data.ServerRecord{}, data.DatabaseRefRecord{}, ErrServerNotFound
	}

	dbID := strings.TrimSpace(databaseID)
	if dbID == "" {
		return data.ServerRecord{}, data.DatabaseRefRecord{}, &FieldError{
			Field:   "databaseId",
			Message: "Select a target database.",
		}
	}

	dbRef, found, err := t.dbRefs.GetActive(ctx, srv.ID, dbID)
	if err != nil {
		return data.ServerRecord{}, data.DatabaseRefRecord{}, err
	}
	if !found {
		// Sync live databases once in case database_refs hasn't been populated yet
		if t.pgCat != nil {
			if secret, sErr := t.box.Open(srv.AdminConn.CredentialCiphertext, srv.ID+":admin"); sErr == nil {
				ep := postgres.Endpoint{
					Host:     srv.Host,
					Port:     srv.Port,
					Database: srv.MaintenanceDatabase,
					Username: srv.AdminConn.Username,
					Password: secret,
					TLSMode:  srv.TLSMode,
					CARef:    srv.CARef,
				}
				if metas, lErr := t.pgCat.ListDatabases(ctx, ep); lErr == nil {
					obs := make([]data.ObservedDatabase, 0, len(metas))
					for _, m := range metas {
						obs = append(obs, data.ObservedDatabase{
							PostgresOID: m.OID,
							Name:        m.Name,
							OwnerName:   m.Owner,
						})
					}
					_, _ = t.dbRefs.SyncObserved(ctx, srv.ID, obs, time.Now().UTC())
					dbRef, found, err = t.dbRefs.GetActive(ctx, srv.ID, dbID)
					if err != nil {
						return data.ServerRecord{}, data.DatabaseRefRecord{}, err
					}
				}
			}
		}
	}
	if !found {
		return data.ServerRecord{}, data.DatabaseRefRecord{}, ErrDatabaseNotFound
	}
	return srv, dbRef, nil
}

func validateTicketFields(
	rawKind, rawTitle, rawReason, rawSQL string,
	rawCfg TicketConfig,
	asDraft, confirmWarnings bool,
) (string, string, string, string, TicketConfig, sqlguard.TicketBatchAnalysis, error) {
	kind := normalizeTicketKind(rawKind)
	title := strings.TrimSpace(rawTitle)
	if title == "" {
		return "", "", "", "", TicketConfig{}, sqlguard.TicketBatchAnalysis{}, &FieldError{
			Field:   "title",
			Message: "Enter a concise ticket title.",
		}
	}
	if len(title) > 200 {
		return "", "", "", "", TicketConfig{}, sqlguard.TicketBatchAnalysis{}, &FieldError{
			Field:   "title",
			Message: "Ticket title must be 200 characters or fewer.",
		}
	}

	reason := strings.TrimSpace(rawReason)
	if reason == "" {
		return "", "", "", "", TicketConfig{}, sqlguard.TicketBatchAnalysis{}, &FieldError{
			Field:   "reason",
			Message: "Enter the business or incident reason for audit traceability.",
		}
	}
	if len(reason) > 1000 {
		return "", "", "", "", TicketConfig{}, sqlguard.TicketBatchAnalysis{}, &FieldError{
			Field:   "reason",
			Message: "Change reason must be 1,000 characters or fewer.",
		}
	}

	sqlText := strings.TrimSpace(rawSQL)
	if sqlText == "" {
		return "", "", "", "", TicketConfig{}, sqlguard.TicketBatchAnalysis{}, &FieldError{
			Field:   "sqlText",
			Message: "Enter at least one DDL or DML SQL statement.",
		}
	}
	if len(sqlText) > maxTicketSQLBytes {
		return "", "", "", "", TicketConfig{}, sqlguard.TicketBatchAnalysis{}, &FieldError{
			Field:   "sqlText",
			Message: "Ticket SQL must be at most 256 KiB.",
		}
	}

	cfg := normalizeTicketConfig(rawCfg)
	if confirmWarnings {
		cfg.SkipSQLReviewWarnings = true
	}

	analysis := sqlguard.SplitAndReviewTicketSQL(sqlText, kind, cfg.TransactionMode)

	// Credential-bearing SQL is ALWAYS blocked even for drafts (spec 3.3: never persist secrets in tickets!)
	if sqlguard.ContainsSensitiveCredential(sqlText) {
		return "", "", "", "", TicketConfig{}, analysis, fmt.Errorf("%w: credential-bearing SQL cannot be saved in tickets", ErrSQLPolicyBlocked)
	}

	if !asDraft {
		if analysis.HasErrors {
			firstMsg := "SQL policy check failed."
			for _, f := range analysis.Findings {
				if f.Level == "error" {
					firstMsg = f.Title + ": " + f.Detail
					break
				}
			}
			return "", "", "", "", TicketConfig{}, analysis, fmt.Errorf("%w: %s", ErrSQLPolicyBlocked, firstMsg)
		}
		if analysis.RequiresConfirm && !cfg.SkipSQLReviewWarnings {
			return "", "", "", "", TicketConfig{}, analysis, ErrRiskConfirmRequired
		}
	}

	return kind, title, reason, sqlText, cfg, analysis, nil
}

func normalizeTicketKind(k string) string {
	if strings.EqualFold(strings.TrimSpace(k), "DDL") {
		return "DDL"
	}
	return "DML"
}

func normalizeTxMode(m string) string {
	if strings.EqualFold(strings.TrimSpace(m), "autocommit") {
		return "autocommit"
	}
	return "single_tx"
}

func normalizeTicketConfig(cfg TicketConfig) TicketConfig {
	out := cfg
	out.DefaultSchema = strings.TrimSpace(out.DefaultSchema)
	if len(out.DefaultSchema) > 63 || strings.ContainsRune(out.DefaultSchema, 0) {
		out.DefaultSchema = ""
	}
	switch strings.TrimSpace(out.Timing) {
	case "scheduled", "manual":
	default:
		out.Timing = "immediate"
	}
	out.TransactionMode = normalizeTxMode(out.TransactionMode)
	if out.StatementTimeoutSec <= 0 {
		out.StatementTimeoutSec = 300
	} else if out.StatementTimeoutSec < 5 {
		out.StatementTimeoutSec = 5
	} else if out.StatementTimeoutSec > 3600 {
		out.StatementTimeoutSec = 3600
	}
	if out.LockTimeoutSec <= 0 {
		out.LockTimeoutSec = 5
	} else if out.LockTimeoutSec < 1 {
		out.LockTimeoutSec = 1
	} else if out.LockTimeoutSec > 300 {
		out.LockTimeoutSec = 300
	}
	return out
}

func computeAvailableAt(cfg TicketConfig, now time.Time) (time.Time, error) {
	switch cfg.Timing {
	case "manual":
		// Staged queued rollout awaits explicit manual trigger ("Rollout now")
		return time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC), nil
	case "scheduled":
		raw := strings.TrimSpace(cfg.ScheduledAt)
		if raw == "" {
			return time.Time{}, &FieldError{
				Field:   "scheduledAt",
				Message: "Specify a scheduled execution window.",
			}
		}
		if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
			return parsed.UTC(), nil
		}
		if parsed, err := time.ParseInLocation("2006-01-02T15:04", raw, time.Local); err == nil {
			return parsed.UTC(), nil
		}
		return time.Time{}, &FieldError{
			Field:   "scheduledAt",
			Message: "Scheduled time must be a valid ISO-8601 timestamp.",
		}
	default:
		return now.UTC(), nil
	}
}

func resolveExecutionRole(rawRole, defaultAdminRole string) (string, error) {
	role := strings.TrimSpace(rawRole)
	if role == "" {
		return defaultAdminRole, nil
	}
	if len(role) > 63 || strings.ContainsRune(role, 0) {
		return "", &FieldError{
			Field:   "executionRole",
			Message: "Execution role must be a valid PostgreSQL identifier (1–63 bytes).",
		}
	}
	return role, nil
}

func hashTicketRequest(serverID, dbID, execRole, kind, title, reason, sqlText string, cfg TicketConfig) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%d|%d",
		serverID, dbID, cfg.DefaultSchema, execRole, kind, title, reason, sqlText,
		cfg.Timing, cfg.TransactionMode, cfg.StatementTimeoutSec, cfg.LockTimeoutSec,
	)
	return hex.EncodeToString(h.Sum(nil))
}

func toJobDTO(job data.JobRecord) JobDTO {
	dto := JobDTO{
		ID:                 job.ID,
		ServerID:           job.ServerID,
		DatabaseID:         job.DatabaseID,
		Kind:               job.Kind,
		Status:             job.Status,
		AvailableAt:        job.AvailableAt.UTC().Format(time.RFC3339),
		DurationMs:         job.DurationMs,
		ErrorCode:          job.ErrorCode,
		ErrorMessage:       job.ErrorSummary,
		ReconciledBy:       job.ReconciledBy,
		ReconciliationNote: job.ReconciliationNote,
		CreatedAt:          job.CreatedAt.UTC().Format(time.RFC3339),
	}
	if job.ClaimedAt != nil {
		dto.ClaimedAt = job.ClaimedAt.UTC().Format(time.RFC3339)
	}
	if job.CancelRequestedAt != nil {
		dto.CancelRequestedAt = job.CancelRequestedAt.UTC().Format(time.RFC3339)
	}
	if job.FinishedAt != nil {
		dto.FinishedAt = job.FinishedAt.UTC().Format(time.RFC3339)
	}
	if job.ReconciledAt != nil {
		dto.ReconciledAt = job.ReconciledAt.UTC().Format(time.RFC3339)
	}
	if job.ResultJSON != "" {
		var res TicketJobResult
		if json.Unmarshal([]byte(job.ResultJSON), &res) == nil {
			dto.FailedStage = res.FailedStage
			dto.ConfirmedRollback = res.ConfirmedRollback
			dto.Statements = res.Statements
		}
	}
	return dto
}

func toTicketDTO(rec data.TicketRecord, timeline []AuditEvent) TicketDTO {
	status := "draft"
	if rec.SubmittedAt != nil {
		status = "queued"
	}
	if rec.Job != nil && rec.Job.Status != "" {
		status = rec.Job.Status
	}

	var cfg TicketConfig
	if rec.ConfigJSON != "" {
		_ = json.Unmarshal([]byte(rec.ConfigJSON), &cfg)
	}
	cfg = normalizeTicketConfig(cfg)

	findings := make([]sqlguard.ReviewFinding, 0)
	if rec.ReviewJSON != "" {
		_ = json.Unmarshal([]byte(rec.ReviewJSON), &findings)
	}

	var snap *TicketTargetSnapshot
	if rec.TargetSnapshot != "" {
		var s TicketTargetSnapshot
		if json.Unmarshal([]byte(rec.TargetSnapshot), &s) == nil {
			snap = &s
		}
	}

	source := rec.Source
	if source == "" {
		source = TicketSourceManual
	}

	dto := TicketDTO{
		ID:                 rec.ID,
		Number:             rec.Number,
		ServerID:           rec.ServerID,
		DatabaseID:         rec.DatabaseID,
		DatabaseName:       rec.DatabaseName,
		Kind:               rec.Kind,
		Source:             source,
		ActionTag:          rec.ActionTag,
		Status:             status,
		Title:              rec.Title,
		Reason:             rec.Reason,
		SQLText:            rec.SQLText,
		RollbackSQL:        rec.RollbackSQL,
		ParentTicketNumber: rec.ParentTicketNumber,
		Config:             cfg,
		ReviewFindings:     findings,
		Revision:           rec.Revision,
		JobID:              rec.JobID,
		TargetSnapshot:     snap,
		ExecutionRole:      rec.ExecutionRole,
		CreatedBy:          rec.CreatedBy,
		CreatedAt:          rec.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:          rec.UpdatedAt.UTC().Format(time.RFC3339),
		Timeline:           timeline,
	}
	if rec.SubmittedAt != nil {
		dto.SubmittedAt = rec.SubmittedAt.UTC().Format(time.RFC3339)
	}
	if rec.Job != nil {
		jDto := toJobDTO(*rec.Job)
		dto.DurationMs = jDto.DurationMs
		dto.ErrorCode = jDto.ErrorCode
		dto.ErrorMessage = jDto.ErrorMessage
		dto.FailedStage = jDto.FailedStage
		dto.Statements = jDto.Statements
		dto.ReconciledBy = jDto.ReconciledBy
		dto.ReconciledAt = jDto.ReconciledAt
		dto.ReconciliationNote = jDto.ReconciliationNote
	}
	return dto
}

func newWorkerOwnerID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "wrk_default", err
	}
	return "wrk_" + hex.EncodeToString(b[:]), nil
}
