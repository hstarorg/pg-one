package routes

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/data"
	"github.com/hstarorg/pg-one/internal/httpapi/reply"
	"github.com/labstack/echo/v5"
)

type ticketRoutes struct {
	tickets *biz.Tickets
}

func MountTickets(api *echo.Group, tickets *biz.Tickets, protect func(SessionHandler) echo.HandlerFunc) {
	if tickets == nil {
		return
	}
	r := ticketRoutes{tickets: tickets}
	api.POST("/servers/:serverId/ticket-reviews", protect(r.reviewSQL))
	api.GET("/servers/:serverId/tickets", protect(r.listTickets))
	api.POST("/servers/:serverId/tickets", protect(r.createTicket))
	api.GET("/servers/:serverId/tickets/:ticketId", protect(r.getTicket))
	api.PATCH("/servers/:serverId/tickets/:ticketId", protect(r.updateDraft))
	api.POST("/servers/:serverId/tickets/:ticketId/execute", protect(r.executeTicket))
	api.GET("/servers/:serverId/jobs/:jobId", protect(r.getJob))
	api.POST("/servers/:serverId/jobs/:jobId/cancel", protect(r.cancelJob))
	api.POST("/servers/:serverId/jobs/:jobId/reconcile", protect(r.reconcileJob))
}

func (r ticketRoutes) reviewSQL(c *echo.Context, _ biz.Session) error {
	var input biz.ReviewTicketSQLRequest
	if err := reply.DecodeJSONWithLimit(c, &input, reply.MaxSQLJSONBytes); err != nil {
		return err
	}
	analysis, err := r.tickets.ReviewSQL(c.Request().Context(), c.Param("serverId"), input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, analysis)
}

func (r ticketRoutes) listTickets(c *echo.Context, _ biz.Session) error {
	limit := 20
	if raw := c.QueryParam("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	filter := data.TicketFilter{
		DatabaseID: c.QueryParam("databaseId"),
		Kind:       c.QueryParam("kind"),
		Source:     c.QueryParam("source"),
		Status:     c.QueryParam("status"),
		Query:      c.QueryParam("q"),
		Cursor:     c.QueryParam("cursor"),
		Limit:      limit,
	}
	result, err := r.tickets.List(c.Request().Context(), c.Param("serverId"), filter)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, result)
}

func (r ticketRoutes) createTicket(c *echo.Context, session biz.Session) error {
	var input biz.CreateTicketRequest
	if err := reply.DecodeJSONWithLimit(c, &input, reply.MaxSQLJSONBytes); err != nil {
		return err
	}
	idempKey := c.Request().Header.Get("Idempotency-Key")
	serverID := c.Param("serverId")

	created, _, err := r.tickets.Create(c.Request().Context(), session.Username(), serverID, idempKey, input)
	if err != nil {
		return err
	}

	if input.AsDraft {
		c.Response().Header().Set("Location", fmt.Sprintf("/api/v1/servers/%s/tickets/%s", serverID, created.ID))
		return c.JSON(http.StatusCreated, created)
	}

	if created.JobID != "" {
		c.Response().Header().Set("Location", fmt.Sprintf("/api/v1/servers/%s/jobs/%s", serverID, created.JobID))
	}
	return c.JSON(http.StatusAccepted, created)
}

func (r ticketRoutes) getTicket(c *echo.Context, _ biz.Session) error {
	item, err := r.tickets.Get(c.Request().Context(), c.Param("serverId"), c.Param("ticketId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, item)
}

func (r ticketRoutes) updateDraft(c *echo.Context, _ biz.Session) error {
	var input biz.UpdateDraftTicketRequest
	if err := reply.DecodeJSONWithLimit(c, &input, reply.MaxSQLJSONBytes); err != nil {
		return err
	}
	updated, err := r.tickets.UpdateDraft(c.Request().Context(), c.Param("serverId"), c.Param("ticketId"), input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, updated)
}

func (r ticketRoutes) executeTicket(c *echo.Context, session biz.Session) error {
	var input biz.ExecuteTicketRequest
	if c.Request().ContentLength != 0 {
		if err := reply.DecodeJSON(c, &input); err != nil {
			return err
		}
	}
	idempKey := c.Request().Header.Get("Idempotency-Key")
	serverID := c.Param("serverId")

	item, err := r.tickets.Execute(c.Request().Context(), session.Username(), serverID, c.Param("ticketId"), idempKey, input)
	if err != nil {
		return err
	}
	if item.JobID != "" {
		c.Response().Header().Set("Location", fmt.Sprintf("/api/v1/servers/%s/jobs/%s", serverID, item.JobID))
	}
	return c.JSON(http.StatusAccepted, item)
}

func (r ticketRoutes) getJob(c *echo.Context, _ biz.Session) error {
	job, err := r.tickets.GetJob(c.Request().Context(), c.Param("serverId"), c.Param("jobId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, job)
}

func (r ticketRoutes) cancelJob(c *echo.Context, session biz.Session) error {
	job, err := r.tickets.CancelJob(c.Request().Context(), session.Username(), c.Param("serverId"), c.Param("jobId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, job)
}

func (r ticketRoutes) reconcileJob(c *echo.Context, session biz.Session) error {
	var input biz.ReconcileJobRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	job, err := r.tickets.ReconcileJob(c.Request().Context(), session.Username(), c.Param("serverId"), c.Param("jobId"), input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, job)
}
