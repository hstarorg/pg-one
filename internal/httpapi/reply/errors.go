package reply

import (
	"errors"
	"net/http"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/labstack/echo/v5"
)

type Error struct {
	Status  int
	Code    string
	Message string
}

func NewError(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

func (e *Error) Error() string   { return e.Message }
func (e *Error) StatusCode() int { return e.Status }

type errorBody struct {
	Code        string            `json:"code"`
	Message     string            `json:"message"`
	RequestID   string            `json:"requestId,omitempty"`
	FieldErrors map[string]string `json:"fieldErrors,omitempty"`
	Probe       any               `json:"probe,omitempty"`
}

func HandleError(c *echo.Context, err error) {
	if response, _ := echo.UnwrapResponse(c.Response()); response != nil && response.Committed {
		return
	}

	status := echo.StatusCode(err)
	body := errorBody{RequestID: c.Response().Header().Get("X-Request-ID")}
	var apiErr *Error
	var fieldErr *biz.FieldError
	var probeErr *biz.ProbeFailureError
	var pgErr *biz.PostgresError

	switch {
	case errors.As(err, &apiErr):
		status, body.Code, body.Message = apiErr.Status, apiErr.Code, apiErr.Message
	case errors.As(err, &fieldErr):
		status, body.Code, body.Message = http.StatusBadRequest, "invalid_field", fieldErr.Message
		body.FieldErrors = map[string]string{fieldErr.Field: fieldErr.Message}
	case errors.As(err, &probeErr):
		status, body.Code, body.Message = http.StatusUnprocessableEntity, "connection_failed", probeErr.Error()
		body.Probe = probeErr.Probe
	case errors.As(err, &pgErr):
		status, body.Code, body.Message = pgErr.Status, pgErr.Code, pgErr.Message
	case errors.Is(err, biz.ErrServerNotFound):
		status, body.Code, body.Message = http.StatusNotFound, "server_not_found", "The requested PostgreSQL server does not exist or has been retired."
	case errors.Is(err, biz.ErrDatabaseNotFound):
		status, body.Code, body.Message = http.StatusNotFound, "database_not_found", "The requested database does not exist on this server."
	case errors.Is(err, biz.ErrSavedQueryNotFound):
		status, body.Code, body.Message = http.StatusNotFound, "saved_query_not_found", "The saved query does not exist on this server."
	case errors.Is(err, biz.ErrRelationNotFound):
		status, body.Code, body.Message = http.StatusNotFound, "relation_not_found", "The requested table or view does not exist in this database."
	case errors.Is(err, biz.ErrRoleNotFound):
		status, body.Code, body.Message = http.StatusNotFound, "role_not_found", "The requested PostgreSQL role does not exist on this server."
	case errors.Is(err, biz.ErrSuperuserImmutable):
		status, body.Code, body.Message = http.StatusForbidden, "superuser_immutable", "Superuser roles are read-only in PGOne."
	case errors.Is(err, biz.ErrTicketNotFound):
		status, body.Code, body.Message = http.StatusNotFound, "ticket_not_found", "The requested change ticket does not exist on this server."
	case errors.Is(err, biz.ErrJobNotFound):
		status, body.Code, body.Message = http.StatusNotFound, "job_not_found", "The requested background job does not exist on this server."
	case errors.Is(err, biz.ErrTicketImmutable):
		status, body.Code, body.Message = http.StatusConflict, "ticket_immutable", "Submitted tickets are immutable. Clone into a new draft to make further changes."
	case errors.Is(err, biz.ErrRevisionConflict):
		status, body.Code, body.Message = http.StatusConflict, "revision_conflict", "This ticket draft was modified in another tab. Reload before saving."
	case errors.Is(err, biz.ErrIdempotencyConflict):
		status, body.Code, body.Message = http.StatusConflict, "idempotency_conflict", "Idempotency-Key was already used with a different ticket payload."
	case errors.Is(err, biz.ErrRiskConfirmRequired):
		status, body.Code, body.Message = http.StatusUnprocessableEntity, "risk_confirmation_required", "Explicitly confirm the SQL Review warnings before submitting this rollout."
	case errors.Is(err, biz.ErrSQLPolicyBlocked):
		status, body.Code, body.Message = http.StatusUnprocessableEntity, "sql_policy_blocked", err.Error()
	case errors.Is(err, biz.ErrTargetChanged):
		status, body.Code, body.Message = http.StatusConflict, "target_changed", "The target database or server identity changed since this ticket was created."
	case errors.Is(err, biz.ErrInvalidJobState):
		status, body.Code, body.Message = http.StatusConflict, "invalid_job_state", err.Error()
	case errors.Is(err, biz.ErrActiveJobsRunning):
		status, body.Code, body.Message = http.StatusConflict, "active_jobs_running", "Wait for or cancel all queued and running jobs on this server before retiring it."
	case errors.Is(err, biz.ErrAgentUnauthorized):
		status, body.Code, body.Message = http.StatusUnauthorized, "agent_unauthorized", "Invalid or revoked pg-one agent token."
	case errors.Is(err, biz.ErrBackupRepoNotConfigured):
		status, body.Code, body.Message = http.StatusConflict, "backup_repository_not_configured", "Configure a pgBackRest backup repository on this server first."
	case errors.Is(err, biz.ErrBackupRepoNotReady):
		status, body.Code, body.Message = http.StatusConflict, "backup_repository_not_ready", "Run repository verification and stanza initialization before scheduling or running backups."
	case errors.Is(err, biz.ErrFullBackupRequiredFirst):
		status, body.Code, body.Message = http.StatusConflict, "full_backup_required", "No available Full backup exists in this repository yet. Run a Full backup before triggering a Differential backup."
	case errors.Is(err, biz.ErrBackupNeedsReconcile):
		status, body.Code, body.Message = http.StatusConflict, "backup_reconciliation_required", "A previous backup run awaits reconciliation after an agent disconnect. Sync repository info or reconcile the run before starting a new backup."
	case errors.Is(err, biz.ErrBackupSetNotFound):
		status, body.Code, body.Message = http.StatusNotFound, "backup_set_not_found", "The requested backup set does not exist on this server."
	case errors.Is(err, biz.ErrBackupLeaseConflict):
		status, body.Code, body.Message = http.StatusConflict, "lease_conflict", "This backup job lease is no longer active."
	case errors.Is(err, biz.ErrQueryRoleRequired):
		status, body.Code, body.Message = http.StatusConflict, "query_role_required", "Configure a dedicated read-only query role in Server Settings before running SQL workbench queries."
	case errors.Is(err, biz.ErrInitialized):
		status, body.Code, body.Message = http.StatusConflict, "already_initialized", "The administrator account has already been set up."
	case errors.Is(err, biz.ErrCredentials):
		status, body.Code, body.Message = http.StatusUnauthorized, "invalid_credentials", "Check your username and password and try again."
	case errors.Is(err, biz.ErrSession):
		status, body.Code, body.Message = http.StatusUnauthorized, "session_expired", "Sign in to continue."
	case errors.Is(err, biz.ErrAuthRateLimited):
		status, body.Code, body.Message = http.StatusTooManyRequests, "auth_rate_limited", "Too many failed sign-in attempts. Wait a moment before trying again."
	case errors.Is(err, biz.ErrAuthBusy):
		status, body.Code, body.Message = http.StatusTooManyRequests, "auth_busy", "Please wait a moment and try again."
	case status == http.StatusNotFound:
		body.Code, body.Message = "not_found", "That page or endpoint does not exist."
	case status >= 400 && status < 500:
		body.Code, body.Message = "request_rejected", http.StatusText(status)
	default:
		c.Logger().Error("request failed", "request_id", body.RequestID, "error", err)
		status, body.Code, body.Message = http.StatusInternalServerError, "internal_error", "pg-one could not complete this request."
	}

	c.Response().Header().Set("Cache-Control", "no-store")
	if c.Request().Method == http.MethodHead {
		_ = c.NoContent(status)
		return
	}
	_ = c.JSON(status, body)
}
