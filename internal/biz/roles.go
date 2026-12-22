package biz

import (
	"context"
	"crypto/rand"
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
	GetRoleSummaryByOID(ctx context.Context, maintEP postgres.Endpoint, roleOID int64) (postgres.RoleSummary, error)
	GetRoleByOID(ctx context.Context, maintEP postgres.Endpoint, connectableDatabases []string, roleOID int64) (postgres.RoleDetail, error)
	PlanGrantTemplate(ctx context.Context, targetDBEP postgres.Endpoint, roleName string, input postgres.GrantTemplateInput) ([]string, error)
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
	tickets *Tickets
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

func (r *Roles) SetTicketRunner(tickets *Tickets) {
	r.tickets = tickets
}

func (r *Roles) List(ctx context.Context, serverID string) ([]postgres.RoleSummary, error) {
	_, adminEP, err := r.requireAdminEndpoint(ctx, serverID)
	if err != nil {
		return nil, err
	}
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

	loginAttr := "NOLOGIN"
	if req.CanLogin {
		loginAttr = "LOGIN"
	}

	baseCreate := fmt.Sprintf(
		"CREATE ROLE %s WITH %s NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS",
		postgres.QuoteIdentifier(name),
		loginAttr,
	)

	execStmt := baseCreate
	redactedStmt := baseCreate
	var ephemeralSecret string

	if req.CanLogin && req.Password != "" {
		scramVerifier, vErr := postgres.BuildSCRAMSHA256Verifier(req.Password)
		if vErr != nil {
			return postgres.RoleDetail{}, vErr
		}
		ephemeralSecret = scramVerifier
		execStmt += " PASSWORD " + EphemeralSecretPlaceholder
		redactedStmt += " PASSWORD '********'"
	}

	execStmts := []string{execStmt}
	redactedLines := []string{redactedStmt + ";"}

	if memberOf != "" {
		grantStmt := fmt.Sprintf("GRANT %s TO %s", postgres.QuoteIdentifier(memberOf), postgres.QuoteIdentifier(name))
		execStmts = append(execStmts, grantStmt)
		redactedLines = append(redactedLines, grantStmt+";")
	}

	attrLabel := "NOLOGIN"
	if req.CanLogin {
		attrLabel = "LOGIN (SCRAM-SHA-256 verifier set, password redacted)"
	}
	memberSuffix := ""
	if memberOf != "" {
		memberSuffix = fmt.Sprintf(", granted membership in %q", memberOf)
	}

	_, err = r.tickets.RunSystemAction(ctx, actor, srv.ID, SystemTicketActionRequest{
		DatabaseName:    srv.MaintenanceDatabase,
		Source:          TicketSourceUIRole,
		ActionTag:       "role.create",
		Title:           fmt.Sprintf("Create PostgreSQL role %q (%s)", name, loginAttr),
		Reason:          fmt.Sprintf("Create role %q with %s%s from Roles & Grants workspace", name, attrLabel, memberSuffix),
		RedactedSQLText: strings.Join(redactedLines, "\n"),
		Statements:      execStmts,
		EphemeralSecret: ephemeralSecret,
		TransactionMode: "single_tx",
		AuditAction:     "role.created",
		AuditTarget:     name,
		AuditDetail:     fmt.Sprintf("Created role %q with %s%s", name, attrLabel, memberSuffix),
	})
	if err != nil {
		return postgres.RoleDetail{}, err
	}

	roles, err := r.pgRoles.ListRoles(ctx, adminEP)
	if err != nil {
		return postgres.RoleDetail{}, wrapPgError(err)
	}
	for _, item := range roles {
		if item.Name == name {
			return r.Get(ctx, srv.ID, item.OID)
		}
	}
	return postgres.RoleDetail{}, ErrRoleNotFound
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

	roleSummary, err := r.getRoleSummary(ctx, adminEP, roleOID)
	if err != nil {
		return postgres.RoleDetail{}, err
	}
	if roleSummary.IsSuperuser {
		return postgres.RoleDetail{}, ErrSuperuserImmutable
	}

	attr := "NOLOGIN"
	auditAction := "role.login_disabled"
	detail := fmt.Sprintf("Disabled LOGIN attribute on role %q (existing active sessions remain open until terminated)", roleSummary.Name)
	if *req.CanLogin {
		attr = "LOGIN"
		auditAction = "role.login_enabled"
		detail = fmt.Sprintf("Enabled LOGIN attribute on role %q", roleSummary.Name)
	}
	stmt := fmt.Sprintf("ALTER ROLE %s WITH %s", postgres.QuoteIdentifier(roleSummary.Name), attr)

	_, err = r.tickets.RunSystemAction(ctx, actor, srv.ID, SystemTicketActionRequest{
		DatabaseName:    srv.MaintenanceDatabase,
		Source:          TicketSourceUIRole,
		ActionTag:       auditAction,
		Title:           fmt.Sprintf("Set %s on role %q", attr, roleSummary.Name),
		Reason:          detail,
		RedactedSQLText: stmt + ";",
		Statements:      []string{stmt},
		TransactionMode: "single_tx",
		AuditAction:     auditAction,
		AuditTarget:     roleSummary.Name,
		AuditDetail:     detail,
	})
	if err != nil {
		return postgres.RoleDetail{}, err
	}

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

	roleSummary, err := r.getRoleSummary(ctx, adminEP, roleOID)
	if err != nil {
		return ResetRolePasswordResponse{}, err
	}
	if roleSummary.IsSuperuser {
		return ResetRolePasswordResponse{}, ErrSuperuserImmutable
	}

	verifier, err := postgres.BuildSCRAMSHA256Verifier(newPass)
	if err != nil {
		return ResetRolePasswordResponse{}, err
	}

	qRole := postgres.QuoteIdentifier(roleSummary.Name)
	execStmt := fmt.Sprintf("ALTER ROLE %s WITH PASSWORD %s", qRole, EphemeralSecretPlaceholder)
	redactedStmt := fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '********';", qRole)
	detail := fmt.Sprintf("Reset password for role %q via SCRAM-SHA-256 verifier (secret redacted)", roleSummary.Name)

	_, err = r.tickets.RunSystemAction(ctx, actor, srv.ID, SystemTicketActionRequest{
		DatabaseName:    srv.MaintenanceDatabase,
		Source:          TicketSourceUIRole,
		ActionTag:       "role.password_reset",
		Title:           fmt.Sprintf("Rotate password for role %q", roleSummary.Name),
		Reason:          detail,
		RedactedSQLText: redactedStmt,
		Statements:      []string{execStmt},
		EphemeralSecret: verifier,
		TransactionMode: "single_tx",
		AuditAction:     "role.password_reset",
		AuditTarget:     roleSummary.Name,
		AuditDetail:     detail,
	})
	if err != nil {
		return ResetRolePasswordResponse{}, err
	}

	res := ResetRolePasswordResponse{RoleName: roleSummary.Name}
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

	allRoles, err := r.pgRoles.ListRoles(ctx, adminEP)
	if err != nil {
		return postgres.RoleDetail{}, wrapPgError(err)
	}
	var targetRole *postgres.RoleSummary
	var foundGroup *postgres.RoleSummary
	for i := range allRoles {
		if allRoles[i].OID == roleOID {
			targetRole = &allRoles[i]
		}
		if allRoles[i].Name == groupName {
			foundGroup = &allRoles[i]
		}
	}
	if targetRole == nil {
		return postgres.RoleDetail{}, ErrRoleNotFound
	}
	if targetRole.IsSuperuser {
		return postgres.RoleDetail{}, ErrSuperuserImmutable
	}
	if foundGroup == nil {
		return postgres.RoleDetail{}, &FieldError{Field: "groupRole", Message: fmt.Sprintf("group role %q does not exist", groupName)}
	}
	if foundGroup.IsSuperuser {
		return postgres.RoleDetail{}, ErrSuperuserImmutable
	}

	var stmt, auditAction, title, detail string
	if grant {
		stmt = fmt.Sprintf("GRANT %s TO %s", postgres.QuoteIdentifier(groupName), postgres.QuoteIdentifier(targetRole.Name))
		auditAction = "role.membership_granted"
		title = fmt.Sprintf("Grant group role %q to %q", groupName, targetRole.Name)
		detail = fmt.Sprintf("Granted group role %q to %q", groupName, targetRole.Name)
	} else {
		stmt = fmt.Sprintf("REVOKE %s FROM %s", postgres.QuoteIdentifier(groupName), postgres.QuoteIdentifier(targetRole.Name))
		auditAction = "role.membership_revoked"
		title = fmt.Sprintf("Revoke group role %q from %q", groupName, targetRole.Name)
		detail = fmt.Sprintf("Revoked group role %q from %q", groupName, targetRole.Name)
	}

	_, err = r.tickets.RunSystemAction(ctx, actor, srv.ID, SystemTicketActionRequest{
		DatabaseName:    srv.MaintenanceDatabase,
		Source:          TicketSourceUIRole,
		ActionTag:       auditAction,
		Title:           title,
		Reason:          detail,
		RedactedSQLText: stmt + ";",
		Statements:      []string{stmt},
		TransactionMode: "single_tx",
		AuditAction:     auditAction,
		AuditTarget:     targetRole.Name,
		AuditDetail:     detail,
	})
	if err != nil {
		return postgres.RoleDetail{}, err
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

	roleSummary, err := r.getRoleSummary(ctx, adminEP, roleOID)
	if err != nil {
		return postgres.RoleDetail{}, err
	}
	if roleSummary.IsSuperuser {
		return postgres.RoleDetail{}, ErrSuperuserImmutable
	}

	targetDBEP := adminEP
	targetDBEP.Database = dbName
	stmts, err := r.pgRoles.PlanGrantTemplate(ctx, targetDBEP, roleSummary.Name, postgres.GrantTemplateInput{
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
	detail := fmt.Sprintf("Applied %s template on %s to role %q%s", templateName, scopeTarget, roleSummary.Name, extraSuffix)

	_, err = r.tickets.RunSystemAction(ctx, actor, srv.ID, SystemTicketActionRequest{
		DatabaseName:    dbName,
		Source:          TicketSourceUIRole,
		ActionTag:       "role.grant_template_applied",
		Title:           fmt.Sprintf("Apply %s template to %q on %s", templateName, roleSummary.Name, scopeTarget),
		Reason:          detail,
		RedactedSQLText: strings.Join(stmts, ";\n") + ";",
		Statements:      stmts,
		TransactionMode: "single_tx",
		AuditAction:     "role.grant_template_applied",
		AuditTarget:     fmt.Sprintf("%s @ %s", roleSummary.Name, scopeTarget),
		AuditDetail:     detail,
	})
	if err != nil {
		return postgres.RoleDetail{}, err
	}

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
	var schemaName, objectName, creatorRole string
	switch req.Scope {
	case "DATABASE", "DATABASE_PUBLIC":
	case "SCHEMA", "SCHEMA_PUBLIC":
		schemaName, err = validatePGIdentifier("schemaName", req.SchemaName, "Target schema name is required.")
		if err != nil {
			return postgres.RoleDetail{}, err
		}
	case "TABLE", "VIEW", "SEQUENCE":
		schemaName, err = validatePGIdentifier("schemaName", req.SchemaName, "Target schema name is required.")
		if err != nil {
			return postgres.RoleDetail{}, err
		}
		objectName, err = validatePGIdentifier("objectName", req.ObjectName, "Target object name is required.")
		if err != nil {
			return postgres.RoleDetail{}, err
		}
	case "DEFAULT PRIVILEGES":
		if strings.TrimSpace(req.SchemaName) != "" {
			schemaName, err = validatePGIdentifier("schemaName", req.SchemaName, "Target schema name is invalid.")
			if err != nil {
				return postgres.RoleDetail{}, err
			}
		}
		if strings.TrimSpace(req.CreatorRole) != "" {
			creatorRole, err = validatePGIdentifier("creatorRole", req.CreatorRole, "Object creator role is invalid.")
			if err != nil {
				return postgres.RoleDetail{}, err
			}
		}
	default:
		return postgres.RoleDetail{}, &FieldError{Field: "scope", Message: "Unsupported grant scope for revocation."}
	}

	srv, adminEP, err := r.requireAdminEndpoint(ctx, serverID)
	if err != nil {
		return postgres.RoleDetail{}, err
	}

	roleSummary, err := r.getRoleSummary(ctx, adminEP, roleOID)
	if err != nil {
		return postgres.RoleDetail{}, err
	}
	if roleSummary.IsSuperuser {
		return postgres.RoleDetail{}, ErrSuperuserImmutable
	}

	stmt, err := postgres.BuildRevokeGrantStatement(roleSummary.Name, postgres.RevokeGrantInput{
		Scope:        req.Scope,
		DatabaseName: dbName,
		SchemaName:   schemaName,
		ObjectName:   objectName,
		CreatorRole:  creatorRole,
		ObjectKind:   strings.TrimSpace(req.ObjectKind),
		Privileges:   req.Privileges,
	})
	if err != nil {
		return postgres.RoleDetail{}, &FieldError{Field: "scope", Message: err.Error()}
	}

	detail := fmt.Sprintf(
		"Revoked direct %s privileges (%s) on %s from role %q",
		req.Scope, strings.Join(req.Privileges, ", "), dbName, roleSummary.Name,
	)

	_, err = r.tickets.RunSystemAction(ctx, actor, srv.ID, SystemTicketActionRequest{
		DatabaseName:    dbName,
		Source:          TicketSourceUIRole,
		ActionTag:       "role.grant_revoked",
		Title:           fmt.Sprintf("Revoke %s privileges on %s from %q", req.Scope, dbName, roleSummary.Name),
		Reason:          detail,
		RedactedSQLText: stmt + ";",
		Statements:      []string{stmt},
		TransactionMode: "single_tx",
		AuditAction:     "role.grant_revoked",
		AuditTarget:     fmt.Sprintf("%s @ %s", roleSummary.Name, dbName),
		AuditDetail:     detail,
	})
	if err != nil {
		return postgres.RoleDetail{}, err
	}

	return r.Get(ctx, srv.ID, roleOID)
}

func (r *Roles) getRoleSummary(ctx context.Context, maintEP postgres.Endpoint, roleOID int64) (postgres.RoleSummary, error) {
	summary, err := r.pgRoles.GetRoleSummaryByOID(ctx, maintEP, roleOID)
	if errors.Is(err, postgres.ErrRoleNotFound) {
		return postgres.RoleSummary{}, ErrRoleNotFound
	}
	if err != nil {
		return postgres.RoleSummary{}, wrapPgError(err)
	}
	return summary, nil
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
		ServerID:       srv.ID,
		Purpose:        "admin",
		TargetRevision: srv.TargetRevision,
		ConnRevision:   srv.AdminConn.Revision,
		Host:           srv.Host,
		Port:           srv.Port,
		Database:       srv.MaintenanceDatabase,
		TLSMode:        srv.TLSMode,
		CARef:          srv.CARef,
		Username: srv.AdminConn.Username,
		Password: pw,
	}, nil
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
