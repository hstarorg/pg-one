package routes

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/httpapi/reply"
	"github.com/labstack/echo/v5"
)

type backupRoutes struct {
	backups *biz.Backups
}

func MountBackups(
	api *echo.Group,
	agentGroup *echo.Group,
	backups *biz.Backups,
	protect func(SessionHandler) echo.HandlerFunc,
) {
	if backups == nil {
		return
	}
	r := backupRoutes{backups: backups}

	// Browser admin endpoints (protected by session Cookie + Origin CSRF middleware).
	api.GET("/servers/:serverId/backup/overview", protect(r.getOverview))
	api.GET("/servers/:serverId/backup/agent-token", protect(r.getAgentStatus))
	api.POST("/servers/:serverId/backup/agent-token", protect(r.issueAgentToken))
	api.GET("/servers/:serverId/backup/repository", protect(r.getRepository))
	api.PUT("/servers/:serverId/backup/repository", protect(r.saveRepository))
	api.POST("/servers/:serverId/backup/repository/verify", protect(r.verifyRepository))
	api.GET("/servers/:serverId/backup/schedules", protect(r.getSchedules))
	api.PUT("/servers/:serverId/backup/schedules", protect(r.saveSchedules))
	api.GET("/servers/:serverId/backup/runs", protect(r.listRuns))
	api.POST("/servers/:serverId/backup/runs", protect(r.triggerRun))
	api.GET("/servers/:serverId/backup/sets", protect(r.listSets))
	api.POST("/servers/:serverId/backup/sets/:setId/drills", protect(r.recordRestoreDrill))

	// Outbound Agent Pull endpoints (authenticated via per-server Bearer token, no browser Origin required).
	if agentGroup != nil {
		agentGroup.POST("/jobs/claim", r.agentClaimJob)
		agentGroup.POST("/jobs/:jobId/heartbeat", r.agentHeartbeatJob)
		agentGroup.POST("/jobs/:jobId/complete", r.agentCompleteJob)
	}
}

func (r backupRoutes) getOverview(c *echo.Context, _ biz.Session) error {
	overview, err := r.backups.GetOverview(c.Request().Context(), c.Param("serverId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, overview)
}

func (r backupRoutes) getAgentStatus(c *echo.Context, _ biz.Session) error {
	agent, err := r.backups.GetAgentStatus(c.Request().Context(), c.Param("serverId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, agent)
}

func (r backupRoutes) issueAgentToken(c *echo.Context, session biz.Session) error {
	res, err := r.backups.IssueOrRotateAgentToken(c.Request().Context(), session.Username(), c.Param("serverId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, res)
}

func (r backupRoutes) getRepository(c *echo.Context, _ biz.Session) error {
	active, retired, err := r.backups.GetRepositories(c.Request().Context(), c.Param("serverId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{
		"repository":          active,
		"retiredRepositories": retired,
	})
}

func (r backupRoutes) saveRepository(c *echo.Context, session biz.Session) error {
	var input biz.SaveRepositoryRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	saved, err := r.backups.SaveRepository(c.Request().Context(), session.Username(), c.Param("serverId"), input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, saved)
}

func (r backupRoutes) verifyRepository(c *echo.Context, session biz.Session) error {
	serverID := c.Param("serverId")
	idempKey := c.Request().Header.Get("Idempotency-Key")
	run, err := r.backups.VerifyAndInitRepository(c.Request().Context(), session.Username(), serverID, idempKey)
	if err != nil {
		return err
	}
	c.Response().Header().Set("Location", fmt.Sprintf("/api/v1/servers/%s/jobs/%s", serverID, run.JobID))
	return c.JSON(http.StatusAccepted, run)
}

func (r backupRoutes) getSchedules(c *echo.Context, _ biz.Session) error {
	schedules, err := r.backups.GetSchedules(c.Request().Context(), c.Param("serverId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"schedules": schedules})
}

func (r backupRoutes) saveSchedules(c *echo.Context, session biz.Session) error {
	var input biz.SaveSchedulesRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	saved, err := r.backups.SaveSchedules(c.Request().Context(), session.Username(), c.Param("serverId"), input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"schedules": saved})
}

func (r backupRoutes) listRuns(c *echo.Context, _ biz.Session) error {
	limit := 30
	if raw := c.QueryParam("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	page, err := r.backups.ListRunsPage(
		c.Request().Context(),
		c.Param("serverId"),
		c.QueryParam("cursor"),
		limit,
	)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, page)
}

func (r backupRoutes) triggerRun(c *echo.Context, session biz.Session) error {
	var input biz.TriggerBackupRunRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	serverID := c.Param("serverId")
	idempKey := c.Request().Header.Get("Idempotency-Key")
	run, err := r.backups.TriggerManualRun(c.Request().Context(), session.Username(), serverID, idempKey, input)
	if err != nil {
		return err
	}
	c.Response().Header().Set("Location", fmt.Sprintf("/api/v1/servers/%s/jobs/%s", serverID, run.JobID))
	return c.JSON(http.StatusAccepted, run)
}

func (r backupRoutes) listSets(c *echo.Context, _ biz.Session) error {
	sets, err := r.backups.ListSets(c.Request().Context(), c.Param("serverId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"sets": sets})
}

func (r backupRoutes) recordRestoreDrill(c *echo.Context, session biz.Session) error {
	var input biz.RecordRestoreDrillRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	drill, err := r.backups.RecordRestoreDrill(
		c.Request().Context(),
		session.Username(),
		c.Param("serverId"),
		c.Param("setId"),
		input,
	)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, drill)
}

// Agent Pull handlers

func (r backupRoutes) agentClaimJob(c *echo.Context) error {
	token, err := extractBearerToken(c)
	if err != nil {
		return err
	}
	var input biz.AgentClaimRequest
	if c.Request().ContentLength != 0 {
		if err := reply.DecodeJSON(c, &input); err != nil {
			return err
		}
	}
	claimed, err := r.backups.AgentClaimJob(c.Request().Context(), token, input)
	if err != nil {
		if errors.Is(err, c.Request().Context().Err()) {
			return nil
		}
		return err
	}
	if claimed == nil {
		return c.NoContent(http.StatusNoContent)
	}
	return c.JSON(http.StatusOK, claimed)
}

func (r backupRoutes) agentHeartbeatJob(c *echo.Context) error {
	token, err := extractBearerToken(c)
	if err != nil {
		return err
	}
	var input biz.AgentHeartbeatRequest
	if err := reply.DecodeJSONWithLimit(c, &input, reply.MaxAgentHeartbeatBytes); err != nil {
		return err
	}
	res, err := r.backups.AgentHeartbeatJob(c.Request().Context(), token, c.Param("jobId"), input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, res)
}

func (r backupRoutes) agentCompleteJob(c *echo.Context) error {
	token, err := extractBearerToken(c)
	if err != nil {
		return err
	}
	var input biz.AgentCompleteRequest
	if err := reply.DecodeJSONWithLimit(c, &input, reply.MaxAgentReportJSONBytes); err != nil {
		return err
	}
	res, err := r.backups.AgentCompleteJob(c.Request().Context(), token, c.Param("jobId"), input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, res)
}

func extractBearerToken(c *echo.Context) (string, error) {
	raw := strings.TrimSpace(c.Request().Header.Get("Authorization"))
	if len(raw) < 8 || !strings.EqualFold(raw[:7], "Bearer ") {
		return "", biz.ErrAgentUnauthorized
	}
	return strings.TrimSpace(raw[7:]), nil
}
