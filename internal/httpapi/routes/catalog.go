package routes

import (
	"net/http"
	"strconv"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/httpapi/reply"
	"github.com/labstack/echo/v5"
)

type catalogRoutes struct {
	catalog *biz.Catalog
}

func MountCatalog(api *echo.Group, catalog *biz.Catalog, protect func(SessionHandler) echo.HandlerFunc) {
	if catalog == nil {
		return
	}
	r := catalogRoutes{catalog: catalog}
	api.GET("/servers/:serverId/databases", protect(r.listDatabases))
	api.POST("/servers/:serverId/databases", protect(r.createDatabase))
	api.GET("/servers/:serverId/databases/:databaseId/schemas", protect(r.listSchemas))
	api.POST("/servers/:serverId/databases/:databaseId/schemas", protect(r.createSchema))
	api.GET("/servers/:serverId/databases/:databaseId/relations", protect(r.listRelations))
	api.GET("/servers/:serverId/databases/:databaseId/relations/:oid", protect(r.getRelation))
	api.POST("/servers/:serverId/databases/:databaseId/relations/:oid/preview", protect(r.previewRelation))
}

func (r catalogRoutes) listDatabases(c *echo.Context, _ biz.Session) error {
	res, err := r.catalog.ListDatabases(c.Request().Context(), c.Param("serverId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, res)
}

func (r catalogRoutes) createDatabase(c *echo.Context, session biz.Session) error {
	var input biz.CreateDatabaseRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	created, err := r.catalog.CreateDatabase(c.Request().Context(), session.Username(), c.Param("serverId"), input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, created)
}

func (r catalogRoutes) listSchemas(c *echo.Context, _ biz.Session) error {
	schemas, err := r.catalog.ListSchemas(c.Request().Context(), c.Param("serverId"), c.Param("databaseId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"schemas": schemas})
}

func (r catalogRoutes) createSchema(c *echo.Context, session biz.Session) error {
	var input biz.CreateSchemaRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	created, err := r.catalog.CreateSchema(c.Request().Context(), session.Username(), c.Param("serverId"), c.Param("databaseId"), input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, created)
}

func (r catalogRoutes) listRelations(c *echo.Context, _ biz.Session) error {
	rels, err := r.catalog.ListRelations(c.Request().Context(), c.Param("serverId"), c.Param("databaseId"), c.QueryParam("columns") == "true")
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"relations": rels})
}

func (r catalogRoutes) getRelation(c *echo.Context, _ biz.Session) error {
	oid, err := strconv.ParseInt(c.Param("oid"), 10, 64)
	if err != nil || oid <= 0 {
		return biz.ErrRelationNotFound
	}
	detail, err := r.catalog.GetRelation(c.Request().Context(), c.Param("serverId"), c.Param("databaseId"), oid)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, detail)
}

func (r catalogRoutes) previewRelation(c *echo.Context, _ biz.Session) error {
	oid, err := strconv.ParseInt(c.Param("oid"), 10, 64)
	if err != nil || oid <= 0 {
		return biz.ErrRelationNotFound
	}
	var input biz.PreviewRelationRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	res, err := r.catalog.PreviewRelation(c.Request().Context(), c.Param("serverId"), c.Param("databaseId"), oid, input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, res)
}
