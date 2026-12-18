package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type TicketStatementResult struct {
	Index        int    `json:"index"`
	Tag          string `json:"tag"`
	AffectedRows *int64 `json:"affectedRows,omitempty"`
	Uncommitted  bool   `json:"uncommitted,omitempty"`
	ErrorCode    string `json:"errorCode,omitempty"`
	ErrorMessage string `json:"errorMessage,omitempty"`
}

type TicketExecutionPlan struct {
	ExpectedDatabaseOID int64
	ExpectedSystemID    string
	ExecutionRole       string // optional target PostgreSQL role; when distinct from connection Username, switched via SET [LOCAL] ROLE
	DefaultSchema       string // optional default schema bound via SET [LOCAL] search_path = "<schema>", pg_catalog
	TransactionMode     string // "single_tx" | "autocommit"
	StatementTimeoutSec int
	LockTimeoutSec      int
	Statements          []string
	// CommitFailureHook is used strictly in tests to simulate a lost PostgreSQL commit acknowledgement.
	CommitFailureHook func() error
}

type TicketExecutionOutcome struct {
	Outcome           string                  `json:"outcome"` // "succeeded" | "failed" | "cancelled" | "needs_reconciliation" | "target_changed"
	DurationMs        int64                   `json:"durationMs"`
	FailedStage       string                  `json:"failedStage,omitempty"` // "connect" | "target_verify" | "statement_N" | "commit"
	ErrorCode         string                  `json:"errorCode,omitempty"`
	ErrorMessage      string                  `json:"errorMessage,omitempty"`
	Statements        []TicketStatementResult `json:"statements"`
	ObservedDBOID     int64                   `json:"observedDbOid,omitempty"`
	ObservedSystemID  string                  `json:"observedSystemId,omitempty"`
	ConfirmedRollback bool                    `json:"confirmedRollback,omitempty"`
}

type TicketExecutor struct {
	DialTimeout time.Duration
	// TestCommitHook, when non-nil, is invoked right after BEGIN...Statements before/during COMMIT
	// to test lost commit acknowledgements -> needs_reconciliation.
	TestCommitHook func(jobEndpointDatabase string) error
}

func NewTicketExecutor() *TicketExecutor {
	return &TicketExecutor{
		DialTimeout: 5 * time.Second,
	}
}

func (e *TicketExecutor) Execute(
	ctx context.Context,
	ep Endpoint,
	plan TicketExecutionPlan,
) TicketExecutionOutcome {
	stmtTimeout := time.Duration(max(5, plan.StatementTimeoutSec)) * time.Second
	lockTimeout := time.Duration(max(1, plan.LockTimeoutSec)) * time.Second
	txMode := plan.TransactionMode
	if txMode == "" {
		txMode = "single_tx"
	}

	start := time.Now()

	tlsCfg, fallbackCfg, err := buildTLSConfigs(ep.Host, ep.TLSMode, ep.CARef)
	if err != nil {
		return TicketExecutionOutcome{
			Outcome:      "failed",
			DurationMs:   time.Since(start).Milliseconds(),
			FailedStage:  "connect",
			ErrorCode:    "tls_config_error",
			ErrorMessage: err.Error(),
		}
	}
	connCfg, err := makeConnConfig(ep.Host, ep.Port, ep.Database, ep.Username, ep.Password, tlsCfg, fallbackCfg, e.DialTimeout)
	if err != nil {
		return TicketExecutionOutcome{
			Outcome:      "failed",
			DurationMs:   time.Since(start).Milliseconds(),
			FailedStage:  "connect",
			ErrorCode:    "conn_config_error",
			ErrorMessage: err.Error(),
		}
	}
	connCfg.RuntimeParams["application_name"] = "pg-one-ticket-worker"

	conn, err := pgx.ConnectConfig(ctx, connCfg)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return TicketExecutionOutcome{
				Outcome:           "cancelled",
				DurationMs:        time.Since(start).Milliseconds(),
				FailedStage:       "connect",
				ErrorCode:         "57014",
				ErrorMessage:      "Cancelled before database session opened.",
				ConfirmedRollback: true,
			}
		}
		code, msg := describeTicketPgErr(err)
		return TicketExecutionOutcome{
			Outcome:      "failed",
			DurationMs:   time.Since(start).Milliseconds(),
			FailedStage:  "connect",
			ErrorCode:    code,
			ErrorMessage: msg,
		}
	}
	defer conn.Close(context.Background())

	// Re-verify live PostgreSQL database OID (and system identifier if snapshot recorded one)
	// so dropped-and-recreated same-name databases are rejected as target_changed!
	verifyCtx, verifyCancel := context.WithTimeout(ctx, 5*time.Second)
	var liveDBOID int64
	err = conn.QueryRow(verifyCtx, `SELECT oid::bigint FROM pg_database WHERE datname = current_database()`).Scan(&liveDBOID)
	verifyCancel()
	if err != nil {
		code, msg := describeTicketPgErr(err)
		return TicketExecutionOutcome{
			Outcome:      "failed",
			DurationMs:   time.Since(start).Milliseconds(),
			FailedStage:  "target_verify",
			ErrorCode:    code,
			ErrorMessage: msg,
		}
	}
	if plan.ExpectedDatabaseOID > 0 && liveDBOID != plan.ExpectedDatabaseOID {
		return TicketExecutionOutcome{
			Outcome:       "target_changed",
			DurationMs:    time.Since(start).Milliseconds(),
			FailedStage:   "target_verify",
			ErrorCode:     "target_changed",
			ErrorMessage:  fmt.Sprintf("Target database %q OID changed (expected %d, observed %d); database may have been dropped and recreated.", ep.Database, plan.ExpectedDatabaseOID, liveDBOID),
			ObservedDBOID: liveDBOID,
		}
	}

	if plan.ExpectedSystemID != "" {
		sysCtx, sysCancel := context.WithTimeout(ctx, 3*time.Second)
		var liveSysID string
		sysErr := conn.QueryRow(sysCtx, `SELECT system_identifier::text FROM pg_control_system()`).Scan(&liveSysID)
		sysCancel()
		if sysErr == nil && liveSysID != "" && liveSysID != plan.ExpectedSystemID {
			return TicketExecutionOutcome{
				Outcome:          "target_changed",
				DurationMs:       time.Since(start).Milliseconds(),
				FailedStage:      "target_verify",
				ErrorCode:        "target_changed",
				ErrorMessage:     fmt.Sprintf("Target PostgreSQL cluster system_identifier changed (expected %s, observed %s).", plan.ExpectedSystemID, liveSysID),
				ObservedDBOID:    liveDBOID,
				ObservedSystemID: liveSysID,
			}
		}
	}

	if txMode == "autocommit" {
		return e.executeAutocommit(ctx, conn, ep.Username, plan, stmtTimeout, lockTimeout, start, liveDBOID)
	}
	return e.executeSingleTx(ctx, conn, ep.Database, ep.Username, plan, stmtTimeout, lockTimeout, start, liveDBOID)
}

func (e *TicketExecutor) executeSingleTx(
	ctx context.Context,
	conn *pgx.Conn,
	dbName, sessionRole string,
	plan TicketExecutionPlan,
	stmtTimeout, lockTimeout time.Duration,
	start time.Time,
	liveDBOID int64,
) TicketExecutionOutcome {
	tx, err := conn.Begin(ctx)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return TicketExecutionOutcome{
				Outcome:           "cancelled",
				DurationMs:        time.Since(start).Milliseconds(),
				FailedStage:       "begin",
				ErrorCode:         "57014",
				ErrorMessage:      "Cancelled before transaction started.",
				ConfirmedRollback: true,
			}
		}
		code, msg := describeTicketPgErr(err)
		return TicketExecutionOutcome{
			Outcome:      "failed",
			DurationMs:   time.Since(start).Milliseconds(),
			FailedStage:  "begin",
			ErrorCode:    code,
			ErrorMessage: msg,
		}
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout = '%dms'", stmtTimeout.Milliseconds())); err != nil {
		_ = tx.Rollback(context.Background())
		code, msg := describeTicketPgErr(err)
		return TicketExecutionOutcome{
			Outcome:      "failed",
			DurationMs:   time.Since(start).Milliseconds(),
			FailedStage:  "configure_timeouts",
			ErrorCode:    code,
			ErrorMessage: msg,
		}
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = '%dms'", lockTimeout.Milliseconds())); err != nil {
		_ = tx.Rollback(context.Background())
		code, msg := describeTicketPgErr(err)
		return TicketExecutionOutcome{
			Outcome:      "failed",
			DurationMs:   time.Since(start).Milliseconds(),
			FailedStage:  "configure_timeouts",
			ErrorCode:    code,
			ErrorMessage: msg,
		}
	}

	if targetRole := strings.TrimSpace(plan.ExecutionRole); targetRole != "" && targetRole != sessionRole {
		roleSQL := fmt.Sprintf("SET LOCAL ROLE %s", pgx.Identifier{targetRole}.Sanitize())
		if _, err := tx.Exec(ctx, roleSQL); err != nil {
			_ = tx.Rollback(context.Background())
			code, msg := describeTicketPgErr(err)
			return TicketExecutionOutcome{
				Outcome:           "failed",
				DurationMs:        time.Since(start).Milliseconds(),
				FailedStage:       "set_role",
				ErrorCode:         code,
				ErrorMessage:      fmt.Sprintf("Cannot switch execution role to %q (%s): %s", targetRole, code, msg),
				ObservedDBOID:     liveDBOID,
				ConfirmedRollback: true,
			}
		}
	}

	if targetSchema := strings.TrimSpace(plan.DefaultSchema); targetSchema != "" {
		spSQL := fmt.Sprintf("SET LOCAL search_path = %s, pg_catalog", pgx.Identifier{targetSchema}.Sanitize())
		if _, err := tx.Exec(ctx, spSQL); err != nil {
			_ = tx.Rollback(context.Background())
			code, msg := describeTicketPgErr(err)
			return TicketExecutionOutcome{
				Outcome:           "failed",
				DurationMs:        time.Since(start).Milliseconds(),
				FailedStage:       "set_search_path",
				ErrorCode:         code,
				ErrorMessage:      fmt.Sprintf("Cannot bind search_path to schema %q (%s): %s", targetSchema, code, msg),
				ObservedDBOID:     liveDBOID,
				ConfirmedRollback: true,
			}
		}
	}

	results := make([]TicketStatementResult, 0, len(plan.Statements))
	backendPID := conn.PgConn().PID()

	// Watch for user cancellation during statement execution: send PostgreSQL Protocol CancelRequest
	// (`conn.PgConn().CancelRequest`) first so PostgreSQL interrupts the active statement with SQLSTATE 57014
	// while keeping the TCP session open for explicit `tx.Rollback()` confirmation!
	stopCancelWatch := make(chan struct{})
	defer close(stopCancelWatch)
	go func() {
		select {
		case <-stopCancelWatch:
			return
		case <-ctx.Done():
			cancelReqCtx, cancelReqStop := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancelReqStop()
			_ = conn.PgConn().CancelRequest(cancelReqCtx)
		}
	}()
	_ = backendPID

	for idx, stmt := range plan.Statements {
		stmtNo := idx + 1
		if errors.Is(ctx.Err(), context.Canceled) {
			for i := range results {
				results[i].Uncommitted = true
			}
			rbCtx, rbCancel := context.WithTimeout(context.Background(), 5*time.Second)
			rbErr := tx.Rollback(rbCtx)
			rbCancel()
			if rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
				return TicketExecutionOutcome{
					Outcome:       "needs_reconciliation",
					DurationMs:    time.Since(start).Milliseconds(),
					FailedStage:   fmt.Sprintf("statement_%d_rollback", stmtNo),
					ErrorCode:     "rollback_unconfirmed",
					ErrorMessage:  fmt.Sprintf("Cancelled before statement #%d, and rollback confirmation failed: %v", stmtNo, rbErr),
					Statements:    results,
					ObservedDBOID: liveDBOID,
				}
			}
			return TicketExecutionOutcome{
				Outcome:           "cancelled",
				DurationMs:        time.Since(start).Milliseconds(),
				FailedStage:       fmt.Sprintf("statement_%d", stmtNo),
				ErrorCode:         "57014",
				ErrorMessage:      fmt.Sprintf("Cancelled before statement #%d; transaction rolled back cleanly.", stmtNo),
				Statements:        results,
				ObservedDBOID:     liveDBOID,
				ConfirmedRollback: true,
			}
		}

		// Use an independent timeout context (not directly bound to ctx) so CancelRequest interrupts
		// the statement gracefully via PostgreSQL protocol without tearing down the TCP socket prematurely.
		stmtCtx, stmtCancel := context.WithTimeout(context.Background(), stmtTimeout+5*time.Second)
		tag, execErr := tx.Exec(stmtCtx, stmt, pgx.QueryExecModeSimpleProtocol)
		stmtCancel()

		if execErr != nil {
			// Mark all previously executed statements in this single transaction as Uncommitted!
			for i := range results {
				results[i].Uncommitted = true
			}
			code, msg := describeTicketPgErr(execErr)
			results = append(results, TicketStatementResult{
				Index:        stmtNo,
				Tag:          fmt.Sprintf("FAILED (%s)", code),
				ErrorCode:    code,
				ErrorMessage: msg,
			})

			rbCtx, rbCancel := context.WithTimeout(context.Background(), 5*time.Second)
			rbErr := tx.Rollback(rbCtx)
			rbCancel()

			wasCancel := errors.Is(ctx.Err(), context.Canceled) || code == "57014" && errors.Is(ctx.Err(), context.Canceled)
			if wasCancel {
				if rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
					return TicketExecutionOutcome{
						Outcome:       "needs_reconciliation",
						DurationMs:    time.Since(start).Milliseconds(),
						FailedStage:   fmt.Sprintf("statement_%d_rollback", stmtNo),
						ErrorCode:     "rollback_unconfirmed",
						ErrorMessage:  fmt.Sprintf("Cancellation requested during statement #%d, and rollback confirmation failed: %v", stmtNo, rbErr),
						Statements:    results,
						ObservedDBOID: liveDBOID,
					}
				}
				return TicketExecutionOutcome{
					Outcome:           "cancelled",
					DurationMs:        time.Since(start).Milliseconds(),
					FailedStage:       fmt.Sprintf("statement_%d", stmtNo),
					ErrorCode:         "57014",
					ErrorMessage:      fmt.Sprintf("Cancelled at statement #%d; transaction rolled back cleanly.", stmtNo),
					Statements:        results,
					ObservedDBOID:     liveDBOID,
					ConfirmedRollback: true,
				}
			}

			return TicketExecutionOutcome{
				Outcome:           "failed",
				DurationMs:        time.Since(start).Milliseconds(),
				FailedStage:       fmt.Sprintf("statement_%d", stmtNo),
				ErrorCode:         code,
				ErrorMessage:      fmt.Sprintf("Statement #%d failed (%s): %s. Entire transaction rolled back.", stmtNo, code, msg),
				Statements:        results,
				ObservedDBOID:     liveDBOID,
				ConfirmedRollback: rbErr == nil || errors.Is(rbErr, pgx.ErrTxClosed),
			}
		}

		rows := tag.RowsAffected()
		cmdTag := strings.TrimSpace(tag.String())
		if cmdTag == "" {
			cmdTag = "OK"
		}
		results = append(results, TicketStatementResult{
			Index:        stmtNo,
			Tag:          cmdTag,
			AffectedRows: &rows,
		})
	}

	// If cancel was requested right before COMMIT, roll back cleanly instead of committing!
	if errors.Is(ctx.Err(), context.Canceled) {
		for i := range results {
			results[i].Uncommitted = true
		}
		rbCtx, rbCancel := context.WithTimeout(context.Background(), 5*time.Second)
		rbErr := tx.Rollback(rbCtx)
		rbCancel()
		if rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			return TicketExecutionOutcome{
				Outcome:       "needs_reconciliation",
				DurationMs:    time.Since(start).Milliseconds(),
				FailedStage:   "pre_commit_cancel",
				ErrorCode:     "rollback_unconfirmed",
				ErrorMessage:  fmt.Sprintf("Cancel requested before commit, but rollback confirmation failed: %v", rbErr),
				Statements:    results,
				ObservedDBOID: liveDBOID,
			}
		}
		return TicketExecutionOutcome{
			Outcome:           "cancelled",
			DurationMs:        time.Since(start).Milliseconds(),
			FailedStage:       "pre_commit_cancel",
			ErrorCode:         "57014",
			ErrorMessage:      "Cancelled before transaction commit; all statements rolled back.",
			Statements:        results,
			ObservedDBOID:     liveDBOID,
			ConfirmedRollback: true,
		}
	}

	// Commit with an independent short context so a network/commit error is properly classified
	commitCtx, commitCancel := context.WithTimeout(context.Background(), 15*time.Second)
	commitErr := tx.Commit(commitCtx)
	commitCancel()

	if commitErr == nil && plan.CommitFailureHook != nil {
		commitErr = plan.CommitFailureHook()
	}
	if commitErr == nil && e.TestCommitHook != nil {
		commitErr = e.TestCommitHook(dbName)
	}

	if commitErr != nil {
		// Check if PostgreSQL explicitly reported a transaction rollback error (SQLSTATE Class 40 or 23 deferred constraint)
		var pgErr *pgconn.PgError
		if errors.As(commitErr, &pgErr) && (strings.HasPrefix(pgErr.Code, "40") || strings.HasPrefix(pgErr.Code, "23") || pgErr.Code == "25P02") {
			for i := range results {
				results[i].Uncommitted = true
			}
			return TicketExecutionOutcome{
				Outcome:           "failed",
				DurationMs:        time.Since(start).Milliseconds(),
				FailedStage:       "commit",
				ErrorCode:         pgErr.Code,
				ErrorMessage:      fmt.Sprintf("Transaction rolled back during COMMIT (%s): %s", pgErr.Code, pgErr.Message),
				Statements:        results,
				ObservedDBOID:     liveDBOID,
				ConfirmedRollback: true,
			}
		}

		// Lost commit response / broken socket during COMMIT -> MUST enter needs_reconciliation (never infer rollback or auto-replay!)
		return TicketExecutionOutcome{
			Outcome:       "needs_reconciliation",
			DurationMs:    time.Since(start).Milliseconds(),
			FailedStage:   "commit",
			ErrorCode:     "commit_ack_lost",
			ErrorMessage:  fmt.Sprintf("PostgreSQL COMMIT acknowledgement lost (%v). Changes may or may not have committed; verify target database state before reconciling.", commitErr),
			Statements:    results,
			ObservedDBOID: liveDBOID,
		}
	}

	return TicketExecutionOutcome{
		Outcome:       "succeeded",
		DurationMs:    time.Since(start).Milliseconds(),
		Statements:    results,
		ObservedDBOID: liveDBOID,
	}
}

func (e *TicketExecutor) executeAutocommit(
	ctx context.Context,
	conn *pgx.Conn,
	sessionRole string,
	plan TicketExecutionPlan,
	stmtTimeout, lockTimeout time.Duration,
	start time.Time,
	liveDBOID int64,
) TicketExecutionOutcome {
	// Set session-level timeouts for autocommit statements (such as CREATE INDEX CONCURRENTLY)
	_, _ = conn.Exec(ctx, fmt.Sprintf("SET statement_timeout = '%dms'", stmtTimeout.Milliseconds()))
	_, _ = conn.Exec(ctx, fmt.Sprintf("SET lock_timeout = '%dms'", lockTimeout.Milliseconds()))

	if targetRole := strings.TrimSpace(plan.ExecutionRole); targetRole != "" && targetRole != sessionRole {
		roleSQL := fmt.Sprintf("SET ROLE %s", pgx.Identifier{targetRole}.Sanitize())
		if _, err := conn.Exec(ctx, roleSQL); err != nil {
			code, msg := describeTicketPgErr(err)
			return TicketExecutionOutcome{
				Outcome:           "failed",
				DurationMs:        time.Since(start).Milliseconds(),
				FailedStage:       "set_role",
				ErrorCode:         code,
				ErrorMessage:      fmt.Sprintf("Cannot switch execution role to %q (%s): %s", targetRole, code, msg),
				ObservedDBOID:     liveDBOID,
				ConfirmedRollback: true,
			}
		}
	}

	if targetSchema := strings.TrimSpace(plan.DefaultSchema); targetSchema != "" {
		spSQL := fmt.Sprintf("SET search_path = %s, pg_catalog", pgx.Identifier{targetSchema}.Sanitize())
		if _, err := conn.Exec(ctx, spSQL); err != nil {
			code, msg := describeTicketPgErr(err)
			return TicketExecutionOutcome{
				Outcome:           "failed",
				DurationMs:        time.Since(start).Milliseconds(),
				FailedStage:       "set_search_path",
				ErrorCode:         code,
				ErrorMessage:      fmt.Sprintf("Cannot bind search_path to schema %q (%s): %s", targetSchema, code, msg),
				ObservedDBOID:     liveDBOID,
				ConfirmedRollback: true,
			}
		}
	}

	results := make([]TicketStatementResult, 0, len(plan.Statements))

	for idx, stmt := range plan.Statements {
		stmtNo := idx + 1
		if errors.Is(ctx.Err(), context.Canceled) {
			if stmtNo == 1 {
				return TicketExecutionOutcome{
					Outcome:           "cancelled",
					DurationMs:        time.Since(start).Milliseconds(),
					FailedStage:       "statement_1",
					ErrorCode:         "57014",
					ErrorMessage:      "Cancelled before first autocommit statement started.",
					Statements:        results,
					ObservedDBOID:     liveDBOID,
					ConfirmedRollback: true,
				}
			}
			return TicketExecutionOutcome{
				Outcome:       "failed",
				DurationMs:    time.Since(start).Milliseconds(),
				FailedStage:   fmt.Sprintf("statement_%d", stmtNo),
				ErrorCode:     "57014",
				ErrorMessage:  fmt.Sprintf("Cancelled before statement #%d in autocommit mode (%d earlier statement(s) already committed).", stmtNo, stmtNo-1),
				Statements:    results,
				ObservedDBOID: liveDBOID,
			}
		}

		stmtCtx, stmtCancel := context.WithTimeout(ctx, stmtTimeout+5*time.Second)
		tag, execErr := conn.Exec(stmtCtx, stmt, pgx.QueryExecModeSimpleProtocol)
		stmtCancel()

		if execErr != nil {
			code, msg := describeTicketPgErr(execErr)
			results = append(results, TicketStatementResult{
				Index:        stmtNo,
				Tag:          fmt.Sprintf("FAILED (%s)", code),
				ErrorCode:    code,
				ErrorMessage: msg,
			})
			if stmtNo == 1 && errors.Is(ctx.Err(), context.Canceled) {
				return TicketExecutionOutcome{
					Outcome:       "needs_reconciliation",
					DurationMs:    time.Since(start).Milliseconds(),
					FailedStage:   "statement_1",
					ErrorCode:     code,
					ErrorMessage:  fmt.Sprintf("Autocommit statement #1 interrupted (%s): %s. Verify target object state.", code, msg),
					Statements:    results,
					ObservedDBOID: liveDBOID,
				}
			}
			suffix := ""
			if stmtNo > 1 {
				suffix = fmt.Sprintf(" (%d earlier statement(s) remain committed in autocommit mode.)", stmtNo-1)
			}
			return TicketExecutionOutcome{
				Outcome:       "failed",
				DurationMs:    time.Since(start).Milliseconds(),
				FailedStage:   fmt.Sprintf("statement_%d", stmtNo),
				ErrorCode:     code,
				ErrorMessage:  fmt.Sprintf("Statement #%d failed (%s): %s.%s", stmtNo, code, msg, suffix),
				Statements:    results,
				ObservedDBOID: liveDBOID,
			}
		}

		rows := tag.RowsAffected()
		cmdTag := strings.TrimSpace(tag.String())
		if cmdTag == "" {
			cmdTag = "OK"
		}
		results = append(results, TicketStatementResult{
			Index:        stmtNo,
			Tag:          cmdTag,
			AffectedRows: &rows,
		})
	}

	return TicketExecutionOutcome{
		Outcome:       "succeeded",
		DurationMs:    time.Since(start).Milliseconds(),
		Statements:    results,
		ObservedDBOID: liveDBOID,
	}
}

func describeTicketPgErr(err error) (string, string) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		msg := pgErr.Message
		if pgErr.Detail != "" {
			msg += " — " + pgErr.Detail
		}
		return pgErr.Code, msg
	}
	return "execution_error", err.Error()
}
