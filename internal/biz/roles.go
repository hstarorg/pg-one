package biz

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/hstarorg/pg-one/internal/data"
	"github.com/hstarorg/pg-one/internal/data/postgres"
	"github.com/hstarorg/pg-one/internal/infra/secretbox"
)

var (
	ErrRoleNotFound       = errors.New("postgresql role not found")
	ErrSuperuserImmutable = errors.New("superuser roles are read-only in PGOne")
)

type PostgresRolesManager interface {
	ListRoles(ctx context.Context, ep postgres.Endpoint) ([]postgres.RoleSummary, error)
	GetRoleByOID(ctx context.Context, maintEP postgres.Endpoint, connectableDatabases []string, roleOID int64) (postgres.RoleDetail, error)
	CreateRole(ctx context.Context, ep postgres.Endpoint, input postgres.CreateRoleInput) (postgres.RoleSummary, error)
	SetRoleLogin(ctx context.Context, ep postgres.Endpoint, roleOID int64, canLogin bool) (postgres.RoleSummary, error)
	ResetRolePassword(ctx context.Context, ep postgres.Endpoint, roleOID int64, newPassword string) (string, error)
	UpdateMembership(ctx context.Context, ep postgres.Endpoint, roleOID int64, groupRole string, grant bool) (postgres.RoleSummary, error)
	ApplyGrantTemplate(ctx context.Context, targetDBEP postgres.Endpoint, roleName string, input postgres.GrantTemplateInput) ([]string, error)
	RevokeDirectGrant(ctx context.Context, targetDBEP postgres.Endpoint, roleName string, input postgres.RevokeGrantInput) (string, error)
}

type CreateRoleRequest struct {
	Name     string `json:"name"`
	CanLogin bool   `json:"canLogin"`
	Password string `json:"password,omitempty"`
	MemberOf string `json:"memberOf,omitempty"`
}

type UpdateRoleRequest struct {
	CanLogin *bool `json:"canLogin,omitempty"`
}

type ResetRolePasswordRequest struct {
	Password string `json:"password,omitempty"` // if empty, generates a strong one-time password and returns it once
}

type ResetRolePasswordResponse struct {
	RoleName          string `json:"roleName"`
	GeneratedPassword string `json:"generatedPassword,omitempty"`
}

type RoleMembershipRequest struct {
	GroupRole string `json:"groupRole"`
}

type ApplyGrantTemplateRequest struct {
	DatabaseName             string `json:"databaseName"`
	Scope                    string `json:"scope,omitempty"`      // "schema" (default) | "database"
	SchemaName               string `json:"schemaName,omitempty"` // required when scope == "schema"
	CreateSchemaIfMissing    bool   `json:"createSchemaIfMissing,omitempty"`
	Template                 string `json:"template"` // "app_owner" | "app_rw" | "app_ro"
	IncludeDefaultPrivileges bool   `json:"includeDefaultPrivileges"`
	CreatorRole              string `json:"creatorRole,omitempty"`
	StrictIsolation          bool   `json:"strictIsolation,omitempty"`
	BindSearchPath           bool   `json:"bindSearchPath,omitempty"`
}

type RevokeRoleGrantRequest struct {
	Scope        string   `json:"scope"`
	DatabaseName string   `json:"databaseName"`
	SchemaName   string   `json:"schemaName,omitempty"`
	ObjectName   string   `json:"objectName,omitempty"`
	CreatorRole  string   `json:"creatorRole,omitempty"`
	ObjectKind   string   `json:"objectKind,omitempty"`
	Privileges   []string `json:"privileges,omitempty"`
}

type Roles struct {
	servers *data.ServerStore
	audit   *data.AuditStore
	catalog PostgresCatalog
	pgRoles PostgresRolesManager
	box     *secretbox.Box
}

func NewRoles(
	servers *data.ServerStore,
	audit *data.AuditStore,
	catalog PostgresCatalog,
	pgRoles PostgresRolesManager,
	box *secretbox.Box,
) *Roles {
	return &Roles{
		servers: servers,
		audit:   audit,
		catalog: catalog,
		pgRoles: pgRoles,
		box:     box,
	}
}

func (r *Roles) List(ctx context.Context, serverID string) ([]postgres.RoleSummary, error) {
	srv, adminEP, err := r.requireAdminEndpoint(ctx, serverID)
	if err != nil {
		return nil, err
	}
	_ = srv
	list, err := r.pgRoles.ListRoles(ctx, adminEP)
	if err != nil {
		return nil, wrapPgError(err)
	}
	return list, nil
}

func (r *Roles) Get(ctx context.Context, serverID string, roleOID int64) (postgres.RoleDetail, error) {
	if roleOID <= 0 {
		return postgres.RoleDetail{}, ErrRoleNotFound
	}
	_, adminEP, err := r.requireAdminEndpoint(ctx, serverID)
	if err != nil {
		return postgres.RoleDetail{}, err
	}

	dbs, err := r.catalog.ListDatabases(ctx, adminEP)
	if err != nil {
		return postgres.RoleDetail{}, wrapPgError(err)
	}
	var connectable []string
	for _, d := range dbs {
		if !d.IsTemplate && d.Connectable {
			connectable = append(connectable, d.Name)
		}
	}

	detail, err := r.pgRoles.GetRoleByOID(ctx, adminEP, connectable, roleOID)
	if errors.Is(err, postgres.ErrRoleNotFound) {
		return postgres.RoleDetail{}, ErrRoleNotFound
	}
	if err != nil {
		return postgres.RoleDetail{}, wrapPgError(err)
	}
	return detail, nil
}

func (r *Roles) Create(ctx context.Context, actor, serverID string, req CreateRoleRequest) (postgres.RoleDetail, error) {
	name, err := validatePGIdentifier("name", req.Name, "Enter a role name (1–63 bytes).")
	if err != nil {
		return postgres.RoleDetail{}, err
	}
	if strings.HasPrefix(strings.ToLower(name), "pg_") {
		return postgres.RoleDetail{}, &FieldError{
			Field:   "name",
			Message: `Role names starting with "pg_" are reserved for PostgreSQL system roles.`,
		}
	}

	if req.CanLogin {
		if len(req.Password) < 8 || len(req.Password) > 1024 {
			return postgres.RoleDetail{}, &FieldError{
				Field:   "password",
				Message: "Enter an initial password of at least 8 characters for a LOGIN role.",
			}
		}
	}

	memberOf := strings.TrimSpace(req.MemberOf)
	if memberOf != "" {
		memberOf, err = validatePGIdentifier("memberOf", memberOf, "Enter a valid group role name.")
		if err != nil {
			return postgres.RoleDetail{}, err
		}
	}

	srv, adminEP, err := r.requireAdminEndpoint(ctx, serverID)
	if err != nil {
		return postgres.RoleDetail{}, err
	}

	created, err := r.pgRoles.CreateRole(ctx, adminEP, postgres.CreateRoleInput{
		Name:     name,
		CanLogin: req.CanLogin,
		Password: req.Password,
		MemberOf: memberOf,
	})
	if err != nil {
		return postgres.RoleDetail{}, wrapPgError(err)
	}

	attrLabel := "NOLOGIN"
	if created.CanLogin {
		attrLabel = "LOGIN (SCRAM-SHA-256 verifier set)"
	}
	memberSuffix := ""
	if memberOf != "" {
		memberSuffix = fmt.Sprintf(", granted membership in %q", memberOf)
	}
	r.recordAudit(ctx, srv, actor, "role.created", created.Name, fmt.Sprintf(
		"Created role %q with %s%s",
		created.Name, attrLabel, memberSuffix,
	))

	return r.Get(ctx, srv.ID, created.OID)
}

func (r *Roles) Update(ctx context.Context, actor, serverID string, roleOID int64, req UpdateRoleRequest) (postgres.RoleDetail, error) {
	if roleOID <= 0 {
		return postgres.RoleDetail{}, ErrRoleNotFound
	}
	if req.CanLogin == nil {
		return r.Get(ctx, serverID, roleOID)
	}

	srv, adminEP, err := r.requireAdminEndpoint(ctx, serverID)
	if err != nil {
		return postgres.RoleDetail{}, err
	}

	updated, err := r.pgRoles.SetRoleLogin(ctx, adminEP, roleOID, *req.CanLogin)
	if errors.Is(err, postgres.ErrRoleNotFound) {
		return postgres.RoleDetail{}, ErrRoleNotFound
	}
	if err != nil {
		if strings.Contains(err.Error(), "superuser") {
			return postgres.RoleDetail{}, ErrSuperuserImmutable
		}
		return postgres.RoleDetail{}, wrapPgError(err)
	}

	action := "role.login_enabled"
	detail := fmt.Sprintf("Enabled LOGIN attribute on role %q", updated.Name)
	if !updated.CanLogin {
		action = "role.login_disabled"
		detail = fmt.Sprintf("Disabled LOGIN attribute on role %q (existing active sessions remain open until terminated)", updated.Name)
	}
	r.recordAudit(ctx, srv, actor, action, updated.Name, detail)

	return r.Get(ctx, srv.ID, roleOID)
}

func (r *Roles) ResetPassword(ctx context.Context, actor, serverID string, roleOID int64, req ResetRolePasswordRequest) (ResetRolePasswordResponse, error) {
	if roleOID <= 0 {
		return ResetRolePasswordResponse{}, ErrRoleNotFound
	}
	srv, adminEP, err := r.requireAdminEndpoint(ctx, serverID)
	if err != nil {
		return ResetRolePasswordResponse{}, err
	}

	newPass := req.Password
	generated := false
	if newPass == "" {
		gen, genErr := generateStrongRolePassword(20)
		if genErr != nil {
			return ResetRolePasswordResponse{}, genErr
		}
		newPass = gen
		generated = true
	} else if len(newPass) < 8 || len(newPass) > 1024 {
		return ResetRolePasswordResponse{}, &FieldError{
			Field:   "password",
			Message: "Password must be between 8 and 1,024 bytes.",
		}
	}

	roleName, err := r.pgRoles.ResetRolePassword(ctx, adminEP, roleOID, newPass)
	if errors.Is(err, postgres.ErrRoleNotFound) {
		return ResetRolePasswordResponse{}, ErrRoleNotFound
	}
	if err != nil {
		if strings.Contains(err.Error(), "superuser") {
			return ResetRolePasswordResponse{}, ErrSuperuserImmutable
		}
		return ResetRolePasswordResponse{}, wrapPgError(err)
	}

	// Audit event records ONLY role name and action (password is redacted)
	r.recordAudit(ctx, srv, actor, "role.password_reset", roleName, fmt.Sprintf(
		"Reset password for role %q via SCRAM-SHA-256 verifier (secret redacted)",
		roleName,
	))

	res := ResetRolePasswordResponse{RoleName: roleName}
	if generated {
		res.GeneratedPassword = newPass
	}
	return res, nil
}

func (r *Roles) GrantMembership(ctx context.Context, actor, serverID string, roleOID int64, groupRole string) (postgres.RoleDetail, error) {
	return r.changeMembership(ctx, actor, serverID, roleOID, groupRole, true)
}

func (r *Roles) RevokeMembership(ctx context.Context, actor, serverID string, roleOID int64, groupRole string) (postgres.RoleDetail, error) {
	return r.changeMembership(ctx, actor, serverID, roleOID, groupRole, false)
}

func (r *Roles) changeMembership(ctx context.Context, actor, serverID string, roleOID int64, rawGroup string, grant bool) (postgres.RoleDetail, error) {
	if roleOID <= 0 {
		return postgres.RoleDetail{}, ErrRoleNotFound
	}
	groupName, err := validatePGIdentifier("groupRole", rawGroup, "Select a valid group role.")
	if err != nil {
		return postgres.RoleDetail{}, err
	}

	srv, adminEP, err := r.requireAdminEndpoint(ctx, serverID)
	if err != nil {
		return postgres.RoleDetail{}, err
	}

	updated, err := r.pgRoles.UpdateMembership(ctx, adminEP, roleOID, groupName, grant)
	if errors.Is(err, postgres.ErrRoleNotFound) {
		return postgres.RoleDetail{}, ErrRoleNotFound
	}
	if err != nil {
		if strings.Contains(err.Error(), "superuser") {
			return postgres.RoleDetail{}, ErrSuperuserImmutable
		}
		if strings.Contains(err.Error(), "does not exist") {
			return postgres.RoleDetail{}, &FieldError{Field: "groupRole", Message: err.Error()}
		}
		return postgres.RoleDetail{}, wrapPgError(err)
	}

	if grant {
		r.recordAudit(ctx, srv, actor, "role.membership_granted", updated.Name, fmt.Sprintf(
			"Granted group role %q to %q", groupName, updated.Name,
		))
	} else {
		r.recordAudit(ctx, srv, actor, "role.membership_revoked", updated.Name, fmt.Sprintf(
			"Revoked group role %q from %q", groupName, updated.Name,
		))
	}

	return r.Get(ctx, srv.ID, roleOID)
}

func (r *Roles) ApplyGrantTemplate(ctx context.Context, actor, serverID string, roleOID int64, req ApplyGrantTemplateRequest) (postgres.RoleDetail, error) {
	if roleOID <= 0 {
		return postgres.RoleDetail{}, ErrRoleNotFound
	}
	dbName, err := validatePGIdentifier("databaseName", req.DatabaseName, "Select a target database.")
	if err != nil {
		return postgres.RoleDetail{}, err
	}

	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope == "" {
		scope = "schema"
	}
	if scope != "schema" && scope != "database" {
		return postgres.RoleDetail{}, &FieldError{Field: "scope", Message: "Scope must be either 'schema' or 'database'."}
	}

	var schemaName string
	if scope == "schema" {
		schemaName, err = validatePGIdentifier("schemaName", req.SchemaName, "Select or enter a target schema.")
		if err != nil {
			return postgres.RoleDetail{}, err
		}
		if strings.HasPrefix(strings.ToLower(schemaName), "pg_") || strings.EqualFold(schemaName, "information_schema") {
			return postgres.RoleDetail{}, &FieldError{
				Field:   "schemaName",
				Message: "System schemas cannot be targeted by application templates.",
			}
		}
	}

	templateName, ok := postgres.NormalizeGrantTemplate(req.Template)
	if !ok {
		return postgres.RoleDetail{}, &FieldError{
			Field:   "template",
			Message: "Choose a supported application role template (app_owner, app_rw, or app_ro).",
		}
	}

	creatorRole := strings.TrimSpace(req.CreatorRole)
	if creatorRole != "" {
		creatorRole, err = validatePGIdentifier("creatorRole", creatorRole, "Select a valid object creator role.")
		if err != nil {
			return postgres.RoleDetail{}, err
		}
	}

	srv, adminEP, err := r.requireAdminEndpoint(ctx, serverID)
	if err != nil {
		return postgres.RoleDetail{}, err
	}

	roleDetail, err := r.Get(ctx, srv.ID, roleOID)
	if err != nil {
		return postgres.RoleDetail{}, err
	}
	if roleDetail.IsSuperuser {
		return postgres.RoleDetail{}, ErrSuperuserImmutable
	}

	targetDBEP := adminEP
	targetDBEP.Database = dbName
	_, err = r.pgRoles.ApplyGrantTemplate(ctx, targetDBEP, roleDetail.Name, postgres.GrantTemplateInput{
		DatabaseName:             dbName,
		Scope:                    scope,
		SchemaName:               schemaName,
		CreateSchemaIfMissing:    req.CreateSchemaIfMissing,
		Template:                 templateName,
		IncludeDefaultPrivileges: req.IncludeDefaultPrivileges,
		CreatorRole:              creatorRole,
		StrictIsolation:          req.StrictIsolation,
		BindSearchPath:           scope == "schema" && req.BindSearchPath,
	})
	if err != nil {
		return postgres.RoleDetail{}, wrapPgError(err)
	}

	scopeTarget := dbName + ".*"
	if scope == "schema" {
		scopeTarget = dbName + "." + schemaName
	}

	var extras []string
	if req.StrictIsolation {
		extras = append(extras, "strict PUBLIC isolation")
	}
	if scope == "schema" && req.BindSearchPath {
		extras = append(extras, "bound search_path")
	}
	if templateName != "app_owner" && req.IncludeDefaultPrivileges {
		if creatorRole != "" {
			extras = append(extras, fmt.Sprintf("default privileges for %s", creatorRole))
		} else {
			extras = append(extras, "default privileges")
		}
	}
	extraSuffix := ""
	if len(extras) > 0 {
		extraSuffix = " (" + strings.Join(extras, ", ") + ")"
	}

	r.recordAudit(
		ctx,
		srv,
		actor,
		"role.grant_template_applied",
		fmt.Sprintf("%s @ %s", roleDetail.Name, scopeTarget),
		fmt.Sprintf("Applied %s template on %s to role %q%s", templateName, scopeTarget, roleDetail.Name, extraSuffix),
	)

	return r.Get(ctx, srv.ID, roleOID)
}

func (r *Roles) RevokeGrant(ctx context.Context, actor, serverID string, roleOID int64, req RevokeRoleGrantRequest) (postgres.RoleDetail, error) {
	if roleOID <= 0 {
		return postgres.RoleDetail{}, ErrRoleNotFound
	}
	dbName, err := validatePGIdentifier("databaseName", req.DatabaseName, "Target database name is required.")
	if err != nil {
		return postgres.RoleDetail{}, err
	}
	switch req.Scope {
	case "DATABASE", "SCHEMA", "TABLE", "VIEW", "SEQUENCE", "DEFAULT PRIVILEGES", "DATABASE_PUBLIC", "SCHEMA_PUBLIC":
	default:
		return postgres.RoleDetail{}, &FieldError{Field: "scope", Message: "Unsupported grant scope for revocation."}
	}

	srv, adminEP, err := r.requireAdminEndpoint(ctx, serverID)
	if err != nil {
		return postgres.RoleDetail{}, err
	}

	roleDetail, err := r.Get(ctx, srv.ID, roleOID)
	if err != nil {
		return postgres.RoleDetail{}, err
	}
	if roleDetail.IsSuperuser {
		return postgres.RoleDetail{}, ErrSuperuserImmutable
	}

	targetDBEP := adminEP
	targetDBEP.Database = dbName
	_, err = r.pgRoles.RevokeDirectGrant(ctx, targetDBEP, roleDetail.Name, postgres.RevokeGrantInput{
		Scope:        req.Scope,
		DatabaseName: dbName,
		SchemaName:   strings.TrimSpace(req.SchemaName),
		ObjectName:   strings.TrimSpace(req.ObjectName),
		CreatorRole:  strings.TrimSpace(req.CreatorRole),
		ObjectKind:   strings.TrimSpace(req.ObjectKind),
		Privileges:   req.Privileges,
	})
	if err != nil {
		return postgres.RoleDetail{}, wrapPgError(err)
	}

	r.recordAudit(ctx, srv, actor, "role.grant_revoked", fmt.Sprintf("%s @ %s", roleDetail.Name, dbName), fmt.Sprintf(
		"Revoked direct %s privileges (%s) on %s from role %q",
		req.Scope, strings.Join(req.Privileges, ", "), dbName, roleDetail.Name,
	))

	return r.Get(ctx, srv.ID, roleOID)
}

func (r *Roles) requireAdminEndpoint(ctx context.Context, serverID string) (data.ServerRecord, postgres.Endpoint, error) {
	srv, found, err := r.servers.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return data.ServerRecord{}, postgres.Endpoint{}, err
	}
	if !found {
		return data.ServerRecord{}, postgres.Endpoint{}, ErrServerNotFound
	}
	pw, err := r.box.Open(srv.AdminConn.CredentialCiphertext, srv.ID+":admin")
	if err != nil {
		return data.ServerRecord{}, postgres.Endpoint{}, err
	}
	return srv, postgres.Endpoint{
		Host:     srv.Host,
		Port:     srv.Port,
		Database: srv.MaintenanceDatabase,
		TLSMode:  srv.TLSMode,
		CARef:    srv.CARef,
		Username: srv.AdminConn.Username,
		Password: pw,
	}, nil
}

func (r *Roles) recordAudit(ctx context.Context, srv data.ServerRecord, actor, action, target, detail string) {
	if r.audit == nil {
		return
	}
	snap, _ := json.Marshal(map[string]any{
		"serverId":   srv.ID,
		"serverName": srv.Name,
		"target":     target,
	})
	_, _ = r.audit.Append(ctx, data.AuditEventRecord{
		ServerID:       srv.ID,
		ActorType:      "admin",
		ActorName:      actor,
		Action:         action,
		Outcome:        "succeeded",
		Target:         target,
		TargetSnapshot: string(snap),
		Detail:         detail,
	})
}

func generateStrongRolePassword(length int) (string, error) {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	var b strings.Builder
	b.WriteString("pg1_")
	for range length {
		idx, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", err
		}
		b.WriteByte(alphabet[idx.Int64()])
	}
	return b.String(), nil
}
