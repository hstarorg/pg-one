package routes

import (
	"net/http"
	"strconv"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/httpapi/reply"
	"github.com/labstack/echo/v5"
)

type queryRoutes struct {
	queries *biz.Queries
}

func MountQueries(api *echo.Group, queries *biz.Queries, protect func(SessionHandler) echo.HandlerFunc) {
	if queries == nil {
		return
	}
	r := queryRoutes{queries: queries}
	api.POST("/servers/:serverId/databases/:databaseId/queries", protect(r.execute))
	api.POST("/servers/:serverId/databases/:databaseId/queries/:queryId/cancel", protect(r.cancel))
	api.GET("/servers/:serverId/query-history", protect(r.history))
}

func (r queryRoutes) execute(c *echo.Context, session biz.Session) error {
	var input biz.RunQueryRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	res, err := r.queries.Execute(
		c.Request().Context(),
		session,
		c.Param("serverId"),
		c.Param("databaseId"),
		input,
	)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, res)
}

func (r queryRoutes) cancel(c *echo.Context, session biz.Session) error {
	cancelled, err := r.queries.Cancel(
		c.Request().Context(),
		session,
		c.Param("serverId"),
		c.Param("databaseId"),
		c.Param("queryId"),
	)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"cancelled": cancelled})
}

func (r queryRoutes) history(c *echo.Context, _ biz.Session) error {
	limit := 30
	if rawLimit := c.QueryParam("limit"); rawLimit != "" {
		if parsed, err := strconv.Atoi(rawLimit); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	items, err := r.queries.ListHistory(
		c.Request().Context(),
		c.Param("serverId"),
		c.QueryParam("databaseId"),
		limit,
	)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items})
}
