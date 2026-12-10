package routes

import (
	"net/http"
	"strconv"

	"github.com/hstarorg/pg-one/internal/biz"
	"github.com/hstarorg/pg-one/internal/httpapi/reply"
	"github.com/labstack/echo/v5"
)

type roleRoutes struct {
	roles *biz.Roles
}

func MountRoles(api *echo.Group, roles *biz.Roles, protect func(SessionHandler) echo.HandlerFunc) {
	if roles == nil {
		return
	}
	r := roleRoutes{roles: roles}
	api.GET("/servers/:serverId/roles", protect(r.list))
	api.POST("/servers/:serverId/roles", protect(r.create))
	api.GET("/servers/:serverId/roles/:oid", protect(r.get))
	api.PATCH("/servers/:serverId/roles/:oid", protect(r.update))
	api.POST("/servers/:serverId/roles/:oid/password-reset", protect(r.resetPassword))
	api.POST("/servers/:serverId/roles/:oid/memberships", protect(r.grantMembership))
	api.DELETE("/servers/:serverId/roles/:oid/memberships/:groupRole", protect(r.revokeMembership))
	api.POST("/servers/:serverId/roles/:oid/grant-templates", protect(r.applyGrantTemplate))
	api.POST("/servers/:serverId/roles/:oid/revocations", protect(r.revokeGrant))
}

func (r roleRoutes) list(c *echo.Context, _ biz.Session) error {
	items, err := r.roles.List(c.Request().Context(), c.Param("serverId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"roles": items})
}

func (r roleRoutes) create(c *echo.Context, session biz.Session) error {
	var input biz.CreateRoleRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	created, err := r.roles.Create(c.Request().Context(), session.Username(), c.Param("serverId"), input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, created)
}

func (r roleRoutes) get(c *echo.Context, _ biz.Session) error {
	oid, err := parseRoleOID(c)
	if err != nil {
		return err
	}
	detail, err := r.roles.Get(c.Request().Context(), c.Param("serverId"), oid)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, detail)
}

func (r roleRoutes) update(c *echo.Context, session biz.Session) error {
	oid, err := parseRoleOID(c)
	if err != nil {
		return err
	}
	var input biz.UpdateRoleRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	detail, err := r.roles.Update(c.Request().Context(), session.Username(), c.Param("serverId"), oid, input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, detail)
}

func (r roleRoutes) resetPassword(c *echo.Context, session biz.Session) error {
	oid, err := parseRoleOID(c)
	if err != nil {
		return err
	}
	var input biz.ResetRolePasswordRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	res, err := r.roles.ResetPassword(c.Request().Context(), session.Username(), c.Param("serverId"), oid, input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, res)
}

func (r roleRoutes) grantMembership(c *echo.Context, session biz.Session) error {
	oid, err := parseRoleOID(c)
	if err != nil {
		return err
	}
	var input biz.RoleMembershipRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	detail, err := r.roles.GrantMembership(c.Request().Context(), session.Username(), c.Param("serverId"), oid, input.GroupRole)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, detail)
}

func (r roleRoutes) revokeMembership(c *echo.Context, session biz.Session) error {
	oid, err := parseRoleOID(c)
	if err != nil {
		return err
	}
	detail, err := r.roles.RevokeMembership(c.Request().Context(), session.Username(), c.Param("serverId"), oid, c.Param("groupRole"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, detail)
}

func (r roleRoutes) applyGrantTemplate(c *echo.Context, session biz.Session) error {
	oid, err := parseRoleOID(c)
	if err != nil {
		return err
	}
	var input biz.ApplyGrantTemplateRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	detail, err := r.roles.ApplyGrantTemplate(c.Request().Context(), session.Username(), c.Param("serverId"), oid, input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, detail)
}

func (r roleRoutes) revokeGrant(c *echo.Context, session biz.Session) error {
	oid, err := parseRoleOID(c)
	if err != nil {
		return err
	}
	var input biz.RevokeRoleGrantRequest
	if err := reply.DecodeJSON(c, &input); err != nil {
		return err
	}
	detail, err := r.roles.RevokeGrant(c.Request().Context(), session.Username(), c.Param("serverId"), oid, input)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, detail)
}

func parseRoleOID(c *echo.Context) (int64, error) {
	oid, err := strconv.ParseInt(c.Param("oid"), 10, 64)
	if err != nil || oid <= 0 {
		return 0, biz.ErrRoleNotFound
	}
	return oid, nil
}
