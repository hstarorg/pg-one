package httpapi

import (
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/labstack/echo/v5"
)

func staticHandler(assets fs.FS) echo.HandlerFunc {
	files := http.FileServerFS(assets)
	return func(c *echo.Context) error {
		req := c.Request()
		name := strings.TrimPrefix(req.URL.Path, "/")
		if name == "api" || strings.HasPrefix(name, "api/") {
			return echo.ErrNotFound
		}

		if fs.ValidPath(name) && name != "index.html" {
			info, err := fs.Stat(assets, name)
			switch {
			case err == nil && info.Mode().IsRegular():
				if strings.HasPrefix(name, "assets/") {
					c.Response().Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					c.Response().Header().Set("Cache-Control", "public, max-age=86400")
				}
				files.ServeHTTP(c.Response(), req)
				return nil
			case err != nil && !errors.Is(err, fs.ErrNotExist):
				return err
			}
		}
		if name != "" && name != "index.html" &&
			(strings.HasPrefix(name, "assets/") || path.Ext(name) != "" || !strings.Contains(req.Header.Get("Accept"), "text/html")) {
			return echo.ErrNotFound
		}
		index, err := fs.ReadFile(assets, "index.html")
		if err != nil {
			return err
		}
		c.Response().Header().Set("Cache-Control", "no-cache")
		c.Response().Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		if req.Method == http.MethodHead {
			c.Response().Header().Set("Content-Type", "text/html; charset=UTF-8")
			return c.NoContent(http.StatusOK)
		}
		return c.HTMLBlob(http.StatusOK, index)
	}
}
