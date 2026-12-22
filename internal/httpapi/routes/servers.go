package routes

import (
	"net/http"
	"strconv"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/data"
	"github.com/hstarorg/pg-one/internal/httpapi/reply"
	"github.com/labstack/echo/v5"
)

type serverRoutes struct {
	servers *biz.Servers
}

func MountServers(api *echo.Group, servers *biz.Servers, protect func(SessionHandler) echo.HandlerFunc) {
	if servers == nil {
		return
	}
	r := serverRoutes{servers: servers}
	api.POST("/server-connection-tests", protect(r.testConnection))
	api.GET("/servers", protect(r.list))
	api.GET("/servers/retired", protect(r.listRetired))
	api.POST("/servers", protect(r.register))
	api.GET("/servers/:serverId", protect(r.get))
	api.PATCH("/servers/:serverId", protect(r.update))
	api.DELETE("/servers/:serverId", protect(r.retire))
	api.GET("/servers/:serverId/audit-events", protect(r.auditEvents))
}

func (r serverRoutes) testConnection(c *echo.Context, _ biz.Session) error {
	var input biz.ConnectionTestRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	diag, err := r.servers.TestConnection(c.Request().Context(), input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, diag)
}

func (r serverRoutes) list(c *echo.Context, _ biz.Session) error {
	items, err := r.servers.List(c.Request().Context())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"servers": items})
}

func (r serverRoutes) listRetired(c *echo.Context, _ biz.Session) error {
	items, err := r.servers.ListRetired(c.Request().Context())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"servers": items})
}

func (r serverRoutes) register(c *echo.Context, session biz.Session) error {
	var input biz.CreateServerRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	created, err := r.servers.Register(c.Request().Context(), session.Username(), input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, created)
}

func (r serverRoutes) get(c *echo.Context, _ biz.Session) error {
	srv, err := r.servers.Get(c.Request().Context(), c.Param("serverId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, srv)
}

func (r serverRoutes) update(c *echo.Context, session biz.Session) error {
	var input biz.UpdateServerRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	updated, err := r.servers.Update(c.Request().Context(), session.Username(), c.Param("serverId"), input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, updated)
}

func (r serverRoutes) retire(c *echo.Context, session biz.Session) error {
	if err := r.servers.Retire(c.Request().Context(), session.Username(), c.Param("serverId")); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (r serverRoutes) auditEvents(c *echo.Context, _ biz.Session) error {
	limit := 40
	if raw := c.QueryParam("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	page, err := r.servers.ListAuditEventsPage(
		c.Request().Context(),
		c.Param("serverId"),
		data.AuditEventFilter{
			Action:  c.QueryParam("action"),
			Outcome: c.QueryParam("outcome"),
			Cursor:  c.QueryParam("cursor"),
			Limit:   limit,
		},
	)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, page)
}
