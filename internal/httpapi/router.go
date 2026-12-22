package httpapi

import (
	"context"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/httpapi/reply"
	"github.com/hstarorg/pg-one/internal/httpapi/routes"
	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
)

func New(
	auth *biz.Auth,
	servers *biz.Servers,
	catalog *biz.Catalog,
	queries *biz.Queries,
	roles *biz.Roles,
	tickets *biz.Tickets,
	backups *biz.Backups,
	ping func(context.Context) error,
	assets fs.FS,
	publicOrigin string,
) *echo.Echo {
	e := echo.New()
	e.HTTPErrorHandler = reply.HandleError
	e.Use(
		middleware.RequestID(),
		middleware.Recover(),
		writeDeadline,
		securityHeaders,
		middleware.GzipWithConfig(middleware.GzipConfig{
			MinLength: 1024,
			Skipper: func(c *echo.Context) bool {
				p := c.Request().URL.Path
				return p == "/healthz" || strings.HasPrefix(p, "/api/v1/agent/")
			},
		}),
	)
	e.GET("/healthz", func(c *echo.Context) error {
		ctx, cancel := context.WithTimeout(c.Request().Context(), time.Second)
		defer cancel()
		if err := ping(ctx); err != nil {
			return reply.NewError(http.StatusServiceUnavailable, "database_unavailable", "The application database is unavailable.")
		}
		return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
	})

	api := e.Group("/api/v1", browserAPI(publicOrigin))
	protect := func(next routes.SessionHandler) echo.HandlerFunc {
		return protectSession(auth, next)
	}
	routes.MountAuth(api, auth, strings.HasPrefix(publicOrigin, "https://"), protect)
	routes.MountServers(api, servers, protect)
	routes.MountCatalog(api, catalog, protect)
	routes.MountQueries(api, queries, protect)
	routes.MountRoles(api, roles, protect)
	routes.MountTickets(api, tickets, protect)

	agentAPI := e.Group("/api/v1/agent", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			c.Response().Header().Set("Cache-Control", "no-store")
			return next(c)
		}
	})
	routes.MountBackups(api, agentAPI, backups, protect)
	if assets != nil {
		e.GET("/*", staticHandler(assets))
		e.HEAD("/*", staticHandler(assets))
	}
	return e
}
