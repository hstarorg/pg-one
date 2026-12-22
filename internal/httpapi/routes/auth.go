package routes

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/httpapi/reply"
	"github.com/labstack/echo/v5"
)

const sessionCookie = "pgone_session"

type SessionHandler func(*echo.Context, biz.Session) error

type authRoutes struct {
	auth   *biz.Auth
	secure bool
}

func MountAuth(api *echo.Group, auth *biz.Auth, secure bool, protect func(SessionHandler) echo.HandlerFunc) {
	r := authRoutes{auth: auth, secure: secure}
	api.POST("/setup", r.setup)
	api.POST("/session", r.login)
	api.GET("/session", r.session)
	api.DELETE("/session", protect(r.logout))
	api.PUT("/account/password", protect(r.changePassword))
}

type sessionState struct {
	Initialized   bool   `json:"initialized"`
	Authenticated bool   `json:"authenticated"`
	Username      string `json:"username,omitempty"`
	ExpiresAt     string `json:"expiresAt,omitempty"`
}

func (r authRoutes) setup(c *echo.Context) error {
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	if err := r.auth.Setup(withRequestIP(c), input.Username, input.Password); err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, sessionState{Initialized: true})
}

func (r authRoutes) login(c *echo.Context) error {
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	session, err := r.auth.Login(withRequestIP(c), input.Username, input.Password)
	if err != nil {
		return err
	}
	r.setSessionCookie(c, session.Token, session.ExpiresAt, int(biz.SessionLifetime.Seconds()))
	return c.JSON(http.StatusOK, stateFor(session.Username, session.ExpiresAt))
}

func (r authRoutes) session(c *echo.Context) error {
	ctx := c.Request().Context()
	token := SessionToken(c)
	session, err := r.auth.Authenticate(ctx, token)
	if err == nil {
		return c.JSON(http.StatusOK, stateFor(session.Username(), session.ExpiresAt))
	}
	if !errors.Is(err, biz.ErrSession) {
		return err
	}
	initialized, err := r.auth.Initialized(ctx)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, sessionState{Initialized: initialized})
}

func (r authRoutes) logout(c *echo.Context, session biz.Session) error {
	if err := r.auth.Logout(withRequestIP(c), session); err != nil {
		return err
	}
	r.clearSessionCookie(c)
	return c.NoContent(http.StatusNoContent)
}

func (r authRoutes) changePassword(c *echo.Context, session biz.Session) error {
	var input struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	err := r.auth.ChangePassword(withRequestIP(c), session, input.CurrentPassword, input.NewPassword)
	if errors.Is(err, biz.ErrCredentials) {
		return reply.NewError(http.StatusBadRequest, "incorrect_current_password", "The current password is incorrect.")
	}
	if err != nil {
		return err
	}
	r.clearSessionCookie(c)
	return c.NoContent(http.StatusNoContent)
}

func (r authRoutes) clearSessionCookie(c *echo.Context) {
	r.setSessionCookie(c, "", time.Unix(0, 0).UTC(), -1)
}

func (r authRoutes) setSessionCookie(c *echo.Context, value string, expiresAt time.Time, maxAge int) {
	c.SetCookie(&http.Cookie{
		Name: sessionCookie, Value: value, Path: "/api/v1",
		HttpOnly: true, Secure: r.secure || c.Request().TLS != nil, SameSite: http.SameSiteLaxMode,
		Expires: expiresAt, MaxAge: maxAge,
	})
}

func SessionToken(c *echo.Context) string {
	cookie, err := c.Request().Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func stateFor(username string, expiresAt time.Time) sessionState {
	return sessionState{
		Initialized: true, Authenticated: true, Username: username,
		ExpiresAt: expiresAt.UTC().Format(time.RFC3339),
	}
}

func withRequestIP(c *echo.Context) context.Context {
	remote := strings.TrimSpace(c.Request().RemoteAddr)
	if host, _, err := net.SplitHostPort(remote); err == nil && host != "" {
		remote = host
	}
	return biz.WithClientIP(c.Request().Context(), remote)
}
