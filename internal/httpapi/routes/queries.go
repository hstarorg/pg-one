package routes

import (
	"net/http"
	"strconv"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/data"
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
	api.GET("/servers/:serverId/saved-queries", protect(r.listSaved))
	api.POST("/servers/:serverId/saved-queries", protect(r.save))
	api.DELETE("/servers/:serverId/saved-queries/:queryId", protect(r.deleteSaved))
}

func (r queryRoutes) listSaved(c *echo.Context, _ biz.Session) error {
	items, err := r.queries.ListSavedQueries(c.Request().Context(), c.Param("serverId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"queries": items})
}

func (r queryRoutes) save(c *echo.Context, _ biz.Session) error {
	var input biz.SaveQueryRequest
	if err := reply.DecodeJSONWithLimit(c, &input, reply.MaxSQLJSONBytes); err != nil {
		return err
	}
	item, err := r.queries.SaveQuery(c.Request().Context(), c.Param("serverId"), input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, item)
}

func (r queryRoutes) deleteSaved(c *echo.Context, _ biz.Session) error {
	if err := r.queries.DeleteSavedQuery(c.Request().Context(), c.Param("serverId"), c.Param("queryId")); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (r queryRoutes) execute(c *echo.Context, session biz.Session) error {
	var input biz.RunQueryRequest
	if err := reply.DecodeJSONWithLimit(c, &input, reply.MaxSQLJSONBytes); err != nil {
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
	page, err := r.queries.ListHistoryPage(
		c.Request().Context(),
		c.Param("serverId"),
		data.QueryHistoryFilter{
			DatabaseID: c.QueryParam("databaseId"),
			Cursor:     c.QueryParam("cursor"),
			Limit:      limit,
		},
	)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, page)
}
