package httpapi

import (
	"net/http"
	"strings"
	"time"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/httpapi/reply"
	"github.com/hstarorg/pg-one/internal/httpapi/routes"
	"github.com/labstack/echo/v5"
)

func writeDeadline(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		deadline := 60 * time.Second
		p := c.Request().URL.Path
		if strings.HasPrefix(p, "/api/v1/servers/") || strings.HasPrefix(p, "/api/v1/agent/") {
			deadline = 3 * time.Minute
		}
		_ = http.NewResponseController(c.Response()).SetWriteDeadline(time.Now().Add(deadline))
		return next(c)
	}
}

func securityHeaders(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		header := c.Response().Header()
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("X-Frame-Options", "DENY")
		header.Set("Referrer-Policy", "same-origin")
		return next(c)
	}
}

func browserAPI(publicOrigin string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			c.Response().Header().Set("Cache-Control", "no-store")
			req := c.Request()
			if req.Method == http.MethodGet || req.Method == http.MethodHead {
				return next(c)
			}
			origin := publicOrigin
			if origin == "" {
				scheme := "http"
				if req.TLS != nil {
					scheme = "https"
				}
				origin = scheme + "://" + req.Host
			}
			origins := req.Header.Values("Origin")
			if len(origins) != 1 || origins[0] != origin {
				return reply.NewError(http.StatusForbidden, "invalid_origin", "The request origin does not match this pg-one instance.")
			}
			return next(c)
		}
	}
}

func protectSession(auth *biz.Auth, next routes.SessionHandler) echo.HandlerFunc {
	return func(c *echo.Context) error {
		session, err := auth.Authenticate(c.Request().Context(), routes.SessionToken(c))
		if err != nil {
			return err
		}
		return next(c, session)
	}
}
