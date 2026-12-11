package postgres

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/pbkdf2"
)

var ErrRoleNotFound = errors.New("role not found")

type RoleSummary struct {
	OID           int64    `json:"oid"`
	Name          string   `json:"name"`
	CanLogin      bool     `json:"canLogin"`
	IsSuperuser   bool     `json:"isSuperuser"`
	CanCreateDB   bool     `json:"canCreateDb"`
	CanCreateRole bool     `json:"canCreateRole"`
	Replication   bool     `json:"replication"`
	BypassRLS     bool     `json:"bypassRls"`
	MemberOf      []string `json:"memberOf"`
	Note          string   `json:"note,omitempty"`
}

type RoleGrantItem struct {
	ID           string   `json:"id"`
	Scope        string   `json:"scope"` // "DATABASE" | "SCHEMA" | "TABLE" | "VIEW" | "SEQUENCE" | "DEFAULT PRIVILEGES"
	DatabaseName string   `json:"databaseName"`
	SchemaName   string   `json:"schemaName,omitempty"`
	ObjectName   string   `json:"objectName,omitempty"`
	CreatorRole  string   `json:"creatorRole,omitempty"` // for DEFAULT PRIVILEGES
	ObjectKind   string   `json:"objectKind,omitempty"`  // "TABLES" | "SEQUENCES" for DEFAULT PRIVILEGES
	Target       string   `json:"target"`
	Privileges   []string `json:"privileges"`
	Source       string   `json:"source"` // "direct" | "inherited" | "owner" | "PUBLIC"
}

type RoleSetting struct {
	DatabaseName string `json:"databaseName,omitempty"`
	Setting      string `json:"setting"`
}

type RoleDetail struct {
	RoleSummary
	DatabaseSettings []RoleSetting   `json:"databaseSettings,omitempty"`
	Grants           []RoleGrantItem `json:"grants"`
}

type CreateRoleInput struct {
	Name     string
	CanLogin bool
	Password string
	MemberOf string
}

type GrantTemplateInput struct {
	DatabaseName             string
	Scope                    string // "schema" | "database"
	SchemaName               string // required when Scope == "schema"
	CreateSchemaIfMissing    bool
	Template                 string // "app_owner" | "app_rw" | "app_ro" (also accepts legacy "readonly" | "readwrite")
	IncludeDefaultPrivileges bool
	CreatorRole              string
	StrictIsolation          bool // REVOKE CONNECT ON DATABASE FROM PUBLIC & REVOKE CREATE, USAGE ON SCHEMA public FROM PUBLIC
	BindSearchPath           bool // ALTER ROLE <role> IN DATABASE <db> SET search_path = <schema>, pg_catalog
}

type RevokeGrantInput struct {
	Scope        string
	DatabaseName string
	SchemaName   string
	ObjectName   string
	CreatorRole  string
	ObjectKind   string
	Privileges   []string
}

type RolesManager struct {
	DialTimeout  time.Duration
	QueryTimeout time.Duration
}

func NewRolesManager() *RolesManager {
	return &RolesManager{
		DialTimeout:  3 * time.Second,
		QueryTimeout: 12 * time.Second,
	}
}

func (m *RolesManager) openConn(ctx context.Context, ep Endpoint) (*pgx.Conn, error) {
	tlsCfg, fallbackCfg, err := buildTLSConfigs(ep.Host, ep.TLSMode, ep.CARef)
	if err != nil {
		return nil, err
	}
	connCfg, err := makeConnConfig(ep.Host, ep.Port, ep.Database, ep.Username, ep.Password, tlsCfg, fallbackCfg, m.DialTimeout)
	if err != nil {
		return nil, err
	}
	connCfg.RuntimeParams["application_name"] = "pg-one-roles"
	return pgx.ConnectConfig(ctx, connCfg)
}

func (m *RolesManager) ListRoles(ctx context.Context, ep Endpoint) ([]RoleSummary, error) {
	qCtx, cancel := context.WithTimeout(ctx, m.QueryTimeout)
	defer cancel()

	conn, err := m.openConn(qCtx, ep)
	if err != nil {
		return nil, err
	}
	defer conn.Close(context.Background())

	rows, err := conn.Query(qCtx, `
		SELECT
			r.oid::bigint,
			r.rolname,
			r.rolcanlogin,
			r.rolsuper,
			r.rolcreatedb,
			r.rolcreaterole,
			r.rolreplication,
			r.rolbypassrls,
			COALESCE((
				SELECT array_agg(g.rolname ORDER BY g.rolname)
				FROM pg_catalog.pg_auth_members am
				JOIN pg_catalog.pg_roles g ON g.oid = am.roleid
				WHERE am.member = r.oid
			), '{}'::name[]) AS member_of,
			COALESCE(pg_catalog.shobj_description(r.oid, 'pg_authid'), '') AS note
		FROM pg_catalog.pg_roles r
		WHERE r.rolname NOT LIKE 'pg\_%' ESCAPE '\'
		ORDER BY r.rolsuper ASC, r.rolcanlogin DESC, r.rolname ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]RoleSummary, 0)
	for rows.Next() {
		var item RoleSummary
		if err := rows.Scan(
			&item.OID,
			&item.Name,
			&item.CanLogin,
			&item.IsSuperuser,
			&item.CanCreateDB,
			&item.CanCreateRole,
			&item.Replication,
			&item.BypassRLS,
			&item.MemberOf,
			&item.Note,
		); err != nil {
			return nil, err
		}
		if item.MemberOf == nil {
			item.MemberOf = []string{}
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (m *RolesManager) GetRoleByOID(ctx context.Context, maintEP Endpoint, connectableDatabases []string, roleOID int64) (RoleDetail, error) {
	qCtx, cancel := context.WithTimeout(ctx, m.QueryTimeout)
	defer cancel()

	conn, err := m.openConn(qCtx, maintEP)
	if err != nil {
		return RoleDetail{}, err
	}
	defer conn.Close(context.Background())

	summary, err := loadRoleSummaryByOID(qCtx, conn, roleOID)
	if err != nil {
		return RoleDetail{}, err
	}

	grants, err := m.collectRoleGrants(qCtx, conn, maintEP, connectableDatabases, summary)
	if err != nil {
		return RoleDetail{}, err
	}

	settings, _ := queryRoleDatabaseSettings(qCtx, conn, roleOID)

	return RoleDetail{
		RoleSummary:      summary,
		DatabaseSettings: settings,
		Grants:           grants,
	}, nil
}

func queryRoleDatabaseSettings(ctx context.Context, conn *pgx.Conn, roleOID int64) ([]RoleSetting, error) {
	rows, err := conn.Query(ctx, `
		SELECT
			COALESCE(d.datname, '') AS db_name,
			unnest(drs.setconfig) AS setting
		FROM pg_catalog.pg_db_role_setting drs
		LEFT JOIN pg_catalog.pg_database d ON d.oid = drs.setdatabase
		WHERE drs.setrole = $1::oid
		ORDER BY db_name ASC, setting ASC
	`, roleOID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []RoleSetting
	for rows.Next() {
		var item RoleSetting
		if err := rows.Scan(&item.DatabaseName, &item.Setting); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func loadRoleSummaryByOID(ctx context.Context, conn *pgx.Conn, roleOID int64) (RoleSummary, error) {
	var item RoleSummary
	err := conn.QueryRow(ctx, `
		SELECT
			r.oid::bigint,
			r.rolname,
			r.rolcanlogin,
			r.rolsuper,
			r.rolcreatedb,
			r.rolcreaterole,
			r.rolreplication,
			r.rolbypassrls,
			COALESCE((
				SELECT array_agg(g.rolname ORDER BY g.rolname)
				FROM pg_catalog.pg_auth_members am
				JOIN pg_catalog.pg_roles g ON g.oid = am.roleid
				WHERE am.member = r.oid
			), '{}'::name[]) AS member_of,
			COALESCE(pg_catalog.shobj_description(r.oid, 'pg_authid'), '') AS note
		FROM pg_catalog.pg_roles r
		WHERE r.oid = $1::oid AND r.rolname NOT LIKE 'pg\_%' ESCAPE '\'
	`, roleOID).Scan(
		&item.OID,
		&item.Name,
		&item.CanLogin,
		&item.IsSuperuser,
		&item.CanCreateDB,
		&item.CanCreateRole,
		&item.Replication,
		&item.BypassRLS,
		&item.MemberOf,
		&item.Note,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return RoleSummary{}, ErrRoleNotFound
	}
	if err != nil {
		return RoleSummary{}, err
	}
	if item.MemberOf == nil {
		item.MemberOf = []string{}
	}
	return item, nil
}

func (m *RolesManager) collectRoleGrants(
	ctx context.Context,
	maintConn *pgx.Conn,
	maintEP Endpoint,
	connectableDatabases []string,
	role RoleSummary,
) ([]RoleGrantItem, error) {
	if role.IsSuperuser {
		return []RoleGrantItem{}, nil
	}

	grants := make([]RoleGrantItem, 0)

	// 1. Cluster-level DATABASE grants (owner supersedes owner's implicit self-ACL; exclude non-CONNECT noise if unreachable)
	canConnectDB := make(map[string]bool)
	dbRows, err := maintConn.Query(ctx, `
		WITH target AS (
			SELECT $1::oid AS oid
		),
		inherited_roles AS (
			SELECT am.roleid AS oid
			FROM pg_catalog.pg_auth_members am, target t
			WHERE am.member = t.oid
		),
		db_acls AS (
			SELECT
				d.datname AS db_name,
				d.datdba AS owner_oid,
				(aclexplode(COALESCE(d.datacl, acldefault('d', d.datdba)))).*
			FROM pg_catalog.pg_database d
			WHERE NOT d.datistemplate
		)
		SELECT
			db_name,
			CASE
				WHEN grantee = (SELECT oid FROM target) THEN 'direct'
				WHEN grantee IN (SELECT oid FROM inherited_roles) THEN 'inherited'
				WHEN grantee = 0 THEN 'PUBLIC'
			END AS src,
			array_agg(DISTINCT privilege_type ORDER BY privilege_type) AS privs
		FROM db_acls
		WHERE privilege_type IN ('CONNECT', 'CREATE', 'TEMPORARY')
		  AND owner_oid <> (SELECT oid FROM target)
		  AND (
				grantee = (SELECT oid FROM target)
				OR grantee IN (SELECT oid FROM inherited_roles)
				OR (grantee = 0 AND privilege_type = 'CONNECT')
		  )
		GROUP BY db_name, src
		UNION ALL
		SELECT
			d.datname AS db_name,
			'owner' AS src,
			ARRAY['CONNECT', 'CREATE', 'TEMPORARY']::text[] AS privs
		FROM pg_catalog.pg_database d, target t
		WHERE NOT d.datistemplate AND d.datdba = t.oid
		ORDER BY db_name ASC, src ASC
	`, role.OID)
	if err != nil {
		return nil, err
	}
	for dbRows.Next() {
		var dbName, src string
		var privs []string
		if err := dbRows.Scan(&dbName, &src, &privs); err != nil {
			dbRows.Close()
			return nil, err
		}
		for _, p := range privs {
			if p == "CONNECT" {
				canConnectDB[dbName] = true
			}
		}
		grants = append(grants, RoleGrantItem{
			ID:           fmt.Sprintf("db:%s:%s", dbName, src),
			Scope:        "DATABASE",
			DatabaseName: dbName,
			Target:       dbName,
			Privileges:   privs,
			Source:       src,
		})
	}
	dbRows.Close()

	// 2. Per-database SCHEMA, TABLE/VIEW, SEQUENCE, and DEFAULT PRIVILEGES grants (only on databases the role can actually CONNECT to)
	for _, dbName := range connectableDatabases {
		if !canConnectDB[dbName] {
			continue
		}
		dbEP := maintEP
		dbEP.Database = dbName
		dbConn, connErr := m.openConn(ctx, dbEP)
		if connErr != nil {
			continue
		}
		dbGrants, qErr := queryPerDatabaseGrants(ctx, dbConn, dbName, role.OID)
		_ = dbConn.Close(context.Background())
		if qErr == nil {
			grants = append(grants, dbGrants...)
		}
	}

	return grants, nil
}

func queryPerDatabaseGrants(ctx context.Context, conn *pgx.Conn, dbName string, roleOID int64) ([]RoleGrantItem, error) {
	rows, err := conn.Query(ctx, `
		WITH target AS (
			SELECT $1::oid AS oid
		),
		inherited_roles AS (
			SELECT am.roleid AS oid
			FROM pg_catalog.pg_auth_members am, target t
			WHERE am.member = t.oid
		),
		-- 1. User schemas
		schema_acls AS (
			SELECT
				n.nspname AS schema_name,
				n.nspowner AS owner_oid,
				(aclexplode(COALESCE(n.nspacl, acldefault('n', n.nspowner)))).*
			FROM pg_catalog.pg_namespace n
			WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
			  AND n.nspname NOT LIKE 'pg\_%' ESCAPE '\'
		),
		schema_grants AS (
			SELECT
				'SCHEMA'::text AS scope,
				schema_name,
				''::text AS object_name,
				''::text AS creator_role,
				''::text AS object_kind,
				CASE
					WHEN grantee = (SELECT oid FROM target) THEN 'direct'
					WHEN grantee IN (SELECT oid FROM inherited_roles) THEN 'inherited'
					WHEN grantee = 0 THEN 'PUBLIC'
				END AS src,
				array_agg(DISTINCT privilege_type ORDER BY privilege_type) AS privs
			FROM schema_acls
			WHERE privilege_type IN ('USAGE', 'CREATE')
			  AND owner_oid <> (SELECT oid FROM target)
			  AND (
					grantee = (SELECT oid FROM target)
					OR grantee IN (SELECT oid FROM inherited_roles)
					OR grantee = 0
			  )
			GROUP BY schema_name, src
			UNION ALL
			SELECT
				'SCHEMA', n.nspname, '', '', '', 'owner', ARRAY['USAGE', 'CREATE']::text[]
			FROM pg_catalog.pg_namespace n, target t
			WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
			  AND n.nspname NOT LIKE 'pg\_%' ESCAPE '\'
			  AND n.nspowner = t.oid
		),
		-- 2. Tables, Views & Sequences in user schemas
		rel_acls AS (
			SELECT
				n.nspname AS schema_name,
				c.relname AS rel_name,
				c.relkind,
				c.relowner AS owner_oid,
				(aclexplode(COALESCE(c.relacl, acldefault(CASE WHEN c.relkind = 'S' THEN 's'::"char" ELSE 'r'::"char" END, c.relowner)))).*
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relkind IN ('r', 'p', 'v', 'm', 'S')
			  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
			  AND n.nspname NOT LIKE 'pg\_%' ESCAPE '\'
		),
		rel_grants AS (
			SELECT
				CASE
					WHEN relkind = 'S' THEN 'SEQUENCE'
					WHEN relkind IN ('v', 'm') THEN 'VIEW'
					ELSE 'TABLE'
				END AS scope,
				schema_name,
				rel_name AS object_name,
				''::text AS creator_role,
				''::text AS object_kind,
				CASE
					WHEN grantee = (SELECT oid FROM target) THEN 'direct'
					WHEN grantee IN (SELECT oid FROM inherited_roles) THEN 'inherited'
					WHEN grantee = 0 THEN 'PUBLIC'
				END AS src,
				array_agg(DISTINCT privilege_type ORDER BY privilege_type) AS privs
			FROM rel_acls
			WHERE (
					(relkind = 'S' AND privilege_type IN ('USAGE', 'SELECT'))
					OR (relkind IN ('v', 'm') AND privilege_type IN ('SELECT'))
					OR (relkind IN ('r', 'p') AND privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE'))
				  )
			  AND owner_oid <> (SELECT oid FROM target)
			  AND (
					grantee = (SELECT oid FROM target)
					OR grantee IN (SELECT oid FROM inherited_roles)
					OR grantee = 0
			  )
			GROUP BY relkind, schema_name, rel_name, src
			UNION ALL
			SELECT
				CASE
					WHEN c.relkind = 'S' THEN 'SEQUENCE'
					WHEN c.relkind IN ('v', 'm') THEN 'VIEW'
					ELSE 'TABLE'
				END,
				n.nspname,
				c.relname,
				'',
				'',
				'owner',
				CASE
					WHEN c.relkind = 'S' THEN ARRAY['SELECT', 'USAGE']::text[]
					WHEN c.relkind IN ('v', 'm') THEN ARRAY['SELECT']::text[]
					ELSE ARRAY['DELETE', 'INSERT', 'SELECT', 'UPDATE']::text[]
				END
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace, target t
			WHERE c.relkind IN ('r', 'p', 'v', 'm', 'S')
			  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
			  AND n.nspname NOT LIKE 'pg\_%' ESCAPE '\'
			  AND c.relowner = t.oid
		),
		-- 3. Default privileges (pg_default_acl)
		def_acls AS (
			SELECT
				COALESCE(n.nspname, '') AS schema_name,
				pg_catalog.pg_get_userbyid(d.defaclrole) AS creator_role,
				CASE d.defaclobjtype WHEN 'S' THEN 'SEQUENCES' ELSE 'TABLES' END AS object_kind,
				(aclexplode(d.defaclacl)).*
			FROM pg_catalog.pg_default_acl d
			LEFT JOIN pg_catalog.pg_namespace n ON n.oid = d.defaclnamespace
			WHERE d.defaclobjtype IN ('r', 'S')
		),
		def_grants AS (
			SELECT
				'DEFAULT PRIVILEGES'::text AS scope,
				schema_name,
				''::text AS object_name,
				creator_role,
				object_kind,
				CASE
					WHEN grantee = (SELECT oid FROM target) THEN 'direct'
					WHEN grantee IN (SELECT oid FROM inherited_roles) THEN 'inherited'
					ELSE 'PUBLIC'
				END AS src,
				array_agg(DISTINCT privilege_type ORDER BY privilege_type) AS privs
			FROM def_acls
			WHERE privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE', 'USAGE')
			  AND (
					grantee = (SELECT oid FROM target)
					OR grantee IN (SELECT oid FROM inherited_roles)
			  )
			GROUP BY schema_name, creator_role, object_kind, src
		)
		SELECT scope, schema_name, object_name, creator_role, object_kind, src, privs FROM schema_grants
		UNION ALL
		SELECT scope, schema_name, object_name, creator_role, object_kind, src, privs FROM rel_grants
		UNION ALL
		SELECT scope, schema_name, object_name, creator_role, object_kind, src, privs FROM def_grants
	`, roleOID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]RoleGrantItem, 0)
	for rows.Next() {
		var scope, schemaName, objName, creatorRole, objKind, src string
		var privs []string
		if err := rows.Scan(&scope, &schemaName, &objName, &creatorRole, &objKind, &src, &privs); err != nil {
			return nil, err
		}
		var target string
		switch scope {
		case "SCHEMA":
			target = fmt.Sprintf("%s.%s", dbName, schemaName)
		case "DEFAULT PRIVILEGES":
			if schemaName != "" {
				target = fmt.Sprintf("%s.%s (future %s by %s)", dbName, schemaName, strings.ToLower(objKind), creatorRole)
			} else {
				target = fmt.Sprintf("%s.* (future %s by %s)", dbName, strings.ToLower(objKind), creatorRole)
			}
		default:
			target = fmt.Sprintf("%s.%s.%s", dbName, schemaName, objName)
		}
		out = append(out, RoleGrantItem{
			ID:           fmt.Sprintf("%s:%s:%s:%s:%s:%s:%s", scope, dbName, schemaName, objName, creatorRole, objKind, src),
			Scope:        scope,
			DatabaseName: dbName,
			SchemaName:   schemaName,
			ObjectName:   objName,
			CreatorRole:  creatorRole,
			ObjectKind:   objKind,
			Target:       target,
			Privileges:   privs,
			Source:       src,
		})
	}
	return out, rows.Err()
}

// CreateRole creates a standard non-superuser role using SCRAM-SHA-256 pre-hashed password
// so plaintext secrets never appear in PostgreSQL server statement logs.
func (m *RolesManager) CreateRole(ctx context.Context, ep Endpoint, input CreateRoleInput) (RoleSummary, error) {
	qCtx, cancel := context.WithTimeout(ctx, m.QueryTimeout)
	defer cancel()

	conn, err := m.openConn(qCtx, ep)
	if err != nil {
		return RoleSummary{}, err
	}
	defer conn.Close(context.Background())

	loginAttr := "NOLOGIN"
	if input.CanLogin {
		loginAttr = "LOGIN"
	}

	stmt := fmt.Sprintf(
		"CREATE ROLE %s WITH %s NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS",
		QuoteIdentifier(input.Name),
		loginAttr,
	)

	if input.CanLogin && input.Password != "" {
		scramVerifier, err := BuildSCRAMSHA256Verifier(input.Password)
		if err != nil {
			return RoleSummary{}, err
		}
		stmt += fmt.Sprintf(" PASSWORD %s", QuoteLiteralDisplay(scramVerifier))
	}

	tx, err := conn.Begin(qCtx)
	if err != nil {
		return RoleSummary{}, err
	}
	defer tx.Rollback(context.Background())

	if _, err := tx.Exec(qCtx, stmt); err != nil {
		return RoleSummary{}, err
	}

	if strings.TrimSpace(input.MemberOf) != "" {
		grantMemberStmt := fmt.Sprintf(
			"GRANT %s TO %s",
			QuoteIdentifier(strings.TrimSpace(input.MemberOf)),
			QuoteIdentifier(input.Name),
		)
		if _, err := tx.Exec(qCtx, grantMemberStmt); err != nil {
			return RoleSummary{}, err
		}
	}

	if err := tx.Commit(qCtx); err != nil {
		return RoleSummary{}, err
	}

	var roleOID int64
	if err := conn.QueryRow(qCtx, "SELECT oid::bigint FROM pg_catalog.pg_roles WHERE rolname = $1", input.Name).Scan(&roleOID); err != nil {
		return RoleSummary{}, err
	}
	return loadRoleSummaryByOID(qCtx, conn, roleOID)
}

func (m *RolesManager) SetRoleLogin(ctx context.Context, ep Endpoint, roleOID int64, canLogin bool) (RoleSummary, error) {
	qCtx, cancel := context.WithTimeout(ctx, m.QueryTimeout)
	defer cancel()

	conn, err := m.openConn(qCtx, ep)
	if err != nil {
		return RoleSummary{}, err
	}
	defer conn.Close(context.Background())

	role, err := loadRoleSummaryByOID(qCtx, conn, roleOID)
	if err != nil {
		return RoleSummary{}, err
	}
	if role.IsSuperuser {
		return RoleSummary{}, errors.New("superuser attributes are read-only in PGOne")
	}

	attr := "NOLOGIN"
	if canLogin {
		attr = "LOGIN"
	}
	if _, err := conn.Exec(qCtx, fmt.Sprintf("ALTER ROLE %s WITH %s", QuoteIdentifier(role.Name), attr)); err != nil {
		return RoleSummary{}, err
	}
	return loadRoleSummaryByOID(qCtx, conn, roleOID)
}

func (m *RolesManager) ResetRolePassword(ctx context.Context, ep Endpoint, roleOID int64, newPassword string) (string, error) {
	qCtx, cancel := context.WithTimeout(ctx, m.QueryTimeout)
	defer cancel()

	conn, err := m.openConn(qCtx, ep)
	if err != nil {
		return "", err
	}
	defer conn.Close(context.Background())

	role, err := loadRoleSummaryByOID(qCtx, conn, roleOID)
	if err != nil {
		return "", err
	}
	if role.IsSuperuser {
		return "", errors.New("superuser passwords cannot be modified from PGOne")
	}

	verifier, err := BuildSCRAMSHA256Verifier(newPassword)
	if err != nil {
		return "", err
	}
	stmt := fmt.Sprintf("ALTER ROLE %s WITH PASSWORD %s", QuoteIdentifier(role.Name), QuoteLiteralDisplay(verifier))
	if _, err := conn.Exec(qCtx, stmt); err != nil {
		return "", err
	}
	return role.Name, nil
}

func (m *RolesManager) UpdateMembership(ctx context.Context, ep Endpoint, roleOID int64, groupRole string, grant bool) (RoleSummary, error) {
	qCtx, cancel := context.WithTimeout(ctx, m.QueryTimeout)
	defer cancel()

	conn, err := m.openConn(qCtx, ep)
	if err != nil {
		return RoleSummary{}, err
	}
	defer conn.Close(context.Background())

	role, err := loadRoleSummaryByOID(qCtx, conn, roleOID)
	if err != nil {
		return RoleSummary{}, err
	}
	if role.IsSuperuser {
		return RoleSummary{}, errors.New("superuser memberships are read-only in PGOne")
	}

	var groupIsSuper bool
	err = conn.QueryRow(qCtx, "SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = $1", groupRole).Scan(&groupIsSuper)
	if errors.Is(err, pgx.ErrNoRows) {
		return RoleSummary{}, fmt.Errorf("group role %q does not exist", groupRole)
	}
	if err != nil {
		return RoleSummary{}, err
	}
	if groupIsSuper {
		return RoleSummary{}, errors.New("granting superuser role membership is prohibited")
	}

	var stmt string
	if grant {
		stmt = fmt.Sprintf("GRANT %s TO %s", QuoteIdentifier(groupRole), QuoteIdentifier(role.Name))
	} else {
		stmt = fmt.Sprintf("REVOKE %s FROM %s", QuoteIdentifier(groupRole), QuoteIdentifier(role.Name))
	}
	if _, err := conn.Exec(qCtx, stmt); err != nil {
		return RoleSummary{}, err
	}
	return loadRoleSummaryByOID(qCtx, conn, roleOID)
}

func NormalizeGrantTemplate(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "app_owner":
		return "app_owner", true
	case "app_rw", "readwrite":
		return "app_rw", true
	case "app_ro", "readonly":
		return "app_ro", true
	default:
		return "", false
	}
}

// PlanGrantTemplate inspects existing user schemas on targetDBEP (read-only) and builds the deterministic
// ordered DDL/DCL statement manifest without executing any mutation.
func (m *RolesManager) PlanGrantTemplate(ctx context.Context, targetDBEP Endpoint, roleName string, input GrantTemplateInput) ([]string, error) {
	qCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	templateName, ok := NormalizeGrantTemplate(input.Template)
	if !ok {
		return nil, fmt.Errorf("unsupported grant template %q", input.Template)
	}

	scope := strings.ToLower(strings.TrimSpace(input.Scope))
	if scope == "" {
		scope = "schema"
	}
	if scope != "schema" && scope != "database" {
		return nil, fmt.Errorf("unsupported grant scope %q", input.Scope)
	}

	conn, err := m.openConn(qCtx, targetDBEP)
	if err != nil {
		return nil, err
	}
	defer conn.Close(context.Background())

	qDB := QuoteIdentifier(input.DatabaseName)
	qRole := QuoteIdentifier(roleName)

	var targetSchemas []string
	var hasPublicSchema bool
	rows, err := conn.Query(qCtx, `
		SELECT n.nspname
		FROM pg_catalog.pg_namespace n
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND n.nspname NOT LIKE 'pg\_%' ESCAPE '\'
		ORDER BY (n.nspname = 'public') DESC, n.nspname ASC
	`)
	if err != nil {
		return nil, err
	}
	var existingSchemas []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			rows.Close()
			return nil, err
		}
		if s == "public" {
			hasPublicSchema = true
		}
		existingSchemas = append(existingSchemas, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if scope == "database" {
		targetSchemas = existingSchemas
	} else {
		targetSchemas = []string{input.SchemaName}
	}

	var stmts []string
	if input.StrictIsolation {
		stmts = append(stmts, fmt.Sprintf("REVOKE CONNECT ON DATABASE %s FROM PUBLIC", qDB))
		if hasPublicSchema {
			stmts = append(stmts, `REVOKE CREATE, USAGE ON SCHEMA "public" FROM PUBLIC`)
		}
	}
	stmts = append(stmts, fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", qDB, qRole))

	switch templateName {
	case "app_owner":
		if scope == "database" {
			stmts = append(stmts,
				fmt.Sprintf("ALTER DATABASE %s OWNER TO %s", qDB, qRole),
				fmt.Sprintf("GRANT CREATE, TEMPORARY ON DATABASE %s TO %s", qDB, qRole),
			)
			for _, sch := range targetSchemas {
				qSch := QuoteIdentifier(sch)
				stmts = append(stmts,
					fmt.Sprintf("ALTER SCHEMA %s OWNER TO %s", qSch, qRole),
					fmt.Sprintf("GRANT USAGE, CREATE ON SCHEMA %s TO %s", qSch, qRole),
					fmt.Sprintf("GRANT ALL PRIVILEGES ON ALL TABLES IN SCHEMA %s TO %s", qSch, qRole),
					fmt.Sprintf("GRANT ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA %s TO %s", qSch, qRole),
				)
			}
		} else {
			qSch := QuoteIdentifier(input.SchemaName)
			schemaExists := false
			for _, existing := range existingSchemas {
				if existing == input.SchemaName {
					schemaExists = true
					break
				}
			}
			if !schemaExists || input.CreateSchemaIfMissing {
				stmts = append(stmts, fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %s AUTHORIZATION %s", qSch, qRole))
			}
			stmts = append(stmts,
				fmt.Sprintf("ALTER SCHEMA %s OWNER TO %s", qSch, qRole),
				fmt.Sprintf("GRANT USAGE, CREATE ON SCHEMA %s TO %s", qSch, qRole),
				fmt.Sprintf("GRANT ALL PRIVILEGES ON ALL TABLES IN SCHEMA %s TO %s", qSch, qRole),
				fmt.Sprintf("GRANT ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA %s TO %s", qSch, qRole),
			)
		}

	case "app_rw":
		for _, sch := range targetSchemas {
			qSch := QuoteIdentifier(sch)
			stmts = append(stmts,
				fmt.Sprintf("GRANT USAGE ON SCHEMA %s TO %s", qSch, qRole),
				fmt.Sprintf("GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA %s TO %s", qSch, qRole),
				fmt.Sprintf("GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA %s TO %s", qSch, qRole),
			)
		}
		if input.IncludeDefaultPrivileges {
			forRoleClause := ""
			if creator := strings.TrimSpace(input.CreatorRole); creator != "" {
				forRoleClause = fmt.Sprintf(" FOR ROLE %s", QuoteIdentifier(creator))
			}
			if scope == "database" {
				stmts = append(stmts,
					fmt.Sprintf("ALTER DEFAULT PRIVILEGES%s GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO %s", forRoleClause, qRole),
					fmt.Sprintf("ALTER DEFAULT PRIVILEGES%s GRANT USAGE, SELECT ON SEQUENCES TO %s", forRoleClause, qRole),
				)
			} else {
				qSch := QuoteIdentifier(input.SchemaName)
				stmts = append(stmts,
					fmt.Sprintf("ALTER DEFAULT PRIVILEGES%s IN SCHEMA %s GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO %s", forRoleClause, qSch, qRole),
					fmt.Sprintf("ALTER DEFAULT PRIVILEGES%s IN SCHEMA %s GRANT USAGE, SELECT ON SEQUENCES TO %s", forRoleClause, qSch, qRole),
				)
			}
		}

	case "app_ro":
		for _, sch := range targetSchemas {
			qSch := QuoteIdentifier(sch)
			stmts = append(stmts,
				fmt.Sprintf("GRANT USAGE ON SCHEMA %s TO %s", qSch, qRole),
				fmt.Sprintf("GRANT SELECT ON ALL TABLES IN SCHEMA %s TO %s", qSch, qRole),
				fmt.Sprintf("GRANT SELECT ON ALL SEQUENCES IN SCHEMA %s TO %s", qSch, qRole),
			)
		}
		if input.IncludeDefaultPrivileges {
			forRoleClause := ""
			if creator := strings.TrimSpace(input.CreatorRole); creator != "" {
				forRoleClause = fmt.Sprintf(" FOR ROLE %s", QuoteIdentifier(creator))
			}
			if scope == "database" {
				stmts = append(stmts,
					fmt.Sprintf("ALTER DEFAULT PRIVILEGES%s GRANT SELECT ON TABLES TO %s", forRoleClause, qRole),
					fmt.Sprintf("ALTER DEFAULT PRIVILEGES%s GRANT SELECT ON SEQUENCES TO %s", forRoleClause, qRole),
				)
			} else {
				qSch := QuoteIdentifier(input.SchemaName)
				stmts = append(stmts,
					fmt.Sprintf("ALTER DEFAULT PRIVILEGES%s IN SCHEMA %s GRANT SELECT ON TABLES TO %s", forRoleClause, qSch, qRole),
					fmt.Sprintf("ALTER DEFAULT PRIVILEGES%s IN SCHEMA %s GRANT SELECT ON SEQUENCES TO %s", forRoleClause, qSch, qRole),
				)
			}
		}
	}

	if scope == "schema" && input.BindSearchPath && strings.TrimSpace(input.SchemaName) != "" {
		stmts = append(stmts, fmt.Sprintf(
			"ALTER ROLE %s IN DATABASE %s SET search_path = %s, pg_catalog",
			qRole, qDB, QuoteIdentifier(input.SchemaName),
		))
	}
	return stmts, nil
}

func BuildRevokeGrantStatement(roleName string, input RevokeGrantInput) (string, error) {
	qRole := QuoteIdentifier(roleName)
	switch input.Scope {
	case "DATABASE_PUBLIC":
		return fmt.Sprintf("REVOKE CONNECT ON DATABASE %s FROM PUBLIC", QuoteIdentifier(input.DatabaseName)), nil
	case "SCHEMA_PUBLIC":
		return fmt.Sprintf("REVOKE CREATE, USAGE ON SCHEMA %s FROM PUBLIC", QuoteIdentifier(input.SchemaName)), nil
	case "DATABASE":
		privs := filterAllowedPrivileges(input.Privileges, "CONNECT", "CREATE", "TEMPORARY")
		if len(privs) == 0 {
			privs = []string{"CONNECT"}
		}
		return fmt.Sprintf("REVOKE %s ON DATABASE %s FROM %s", strings.Join(privs, ", "), QuoteIdentifier(input.DatabaseName), qRole), nil
	case "SCHEMA":
		privs := filterAllowedPrivileges(input.Privileges, "USAGE", "CREATE")
		if len(privs) == 0 {
			privs = []string{"USAGE", "CREATE"}
		}
		return fmt.Sprintf("REVOKE %s ON SCHEMA %s FROM %s", strings.Join(privs, ", "), QuoteIdentifier(input.SchemaName), qRole), nil
	case "TABLE", "VIEW":
		privs := filterAllowedPrivileges(input.Privileges, "SELECT", "INSERT", "UPDATE", "DELETE")
		if len(privs) == 0 {
			privs = []string{"SELECT", "INSERT", "UPDATE", "DELETE"}
		}
		return fmt.Sprintf("REVOKE %s ON TABLE %s.%s FROM %s", strings.Join(privs, ", "), QuoteIdentifier(input.SchemaName), QuoteIdentifier(input.ObjectName), qRole), nil
	case "SEQUENCE":
		privs := filterAllowedPrivileges(input.Privileges, "USAGE", "SELECT")
		if len(privs) == 0 {
			privs = []string{"USAGE", "SELECT"}
		}
		return fmt.Sprintf("REVOKE %s ON SEQUENCE %s.%s FROM %s", strings.Join(privs, ", "), QuoteIdentifier(input.SchemaName), QuoteIdentifier(input.ObjectName), qRole), nil
	case "DEFAULT PRIVILEGES":
		forRole := ""
		if strings.TrimSpace(input.CreatorRole) != "" {
			forRole = fmt.Sprintf(" FOR ROLE %s", QuoteIdentifier(strings.TrimSpace(input.CreatorRole)))
		}
		inSchema := ""
		if strings.TrimSpace(input.SchemaName) != "" {
			inSchema = fmt.Sprintf(" IN SCHEMA %s", QuoteIdentifier(strings.TrimSpace(input.SchemaName)))
		}
		if strings.EqualFold(input.ObjectKind, "SEQUENCES") {
			privs := filterAllowedPrivileges(input.Privileges, "USAGE", "SELECT")
			if len(privs) == 0 {
				privs = []string{"USAGE", "SELECT"}
			}
			return fmt.Sprintf("ALTER DEFAULT PRIVILEGES%s%s REVOKE %s ON SEQUENCES FROM %s", forRole, inSchema, strings.Join(privs, ", "), qRole), nil
		}
		privs := filterAllowedPrivileges(input.Privileges, "SELECT", "INSERT", "UPDATE", "DELETE")
		if len(privs) == 0 {
			privs = []string{"SELECT", "INSERT", "UPDATE", "DELETE"}
		}
		return fmt.Sprintf("ALTER DEFAULT PRIVILEGES%s%s REVOKE %s ON TABLES FROM %s", forRole, inSchema, strings.Join(privs, ", "), qRole), nil
	default:
		return "", fmt.Errorf("unsupported grant scope %q", input.Scope)
	}
}

func (m *RolesManager) ApplyGrantTemplate(ctx context.Context, targetDBEP Endpoint, roleName string, input GrantTemplateInput) ([]string, error) {
	stmts, err := m.PlanGrantTemplate(ctx, targetDBEP, roleName, input)
	if err != nil {
		return nil, err
	}
	qCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := m.openConn(qCtx, targetDBEP)
	if err != nil {
		return nil, err
	}
	defer conn.Close(context.Background())

	tx, err := conn.Begin(qCtx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())

	for _, stmt := range stmts {
		if _, err := tx.Exec(qCtx, stmt); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(qCtx); err != nil {
		return nil, err
	}
	return stmts, nil
}

func (m *RolesManager) RevokeDirectGrant(ctx context.Context, targetDBEP Endpoint, roleName string, input RevokeGrantInput) (string, error) {
	stmt, err := BuildRevokeGrantStatement(roleName, input)
	if err != nil {
		return "", err
	}
	qCtx, cancel := context.WithTimeout(ctx, m.QueryTimeout)
	defer cancel()

	conn, err := m.openConn(qCtx, targetDBEP)
	if err != nil {
		return "", err
	}
	defer conn.Close(context.Background())

	if _, err := conn.Exec(qCtx, stmt); err != nil {
		return "", err
	}
	return stmt, nil
}

func filterAllowedPrivileges(requested []string, allowed ...string) []string {
	allowMap := make(map[string]bool, len(allowed))
	for _, a := range allowed {
		allowMap[a] = true
	}
	var out []string
	seen := make(map[string]bool)
	for _, r := range requested {
		up := strings.ToUpper(strings.TrimSpace(r))
		if allowMap[up] && !seen[up] {
			seen[up] = true
			out = append(out, up)
		}
	}
	return out
}

// BuildSCRAMSHA256Verifier computes a PostgreSQL SCRAM-SHA-256 verifier string:
// SCRAM-SHA-256$<iterations>:<base64-salt>$<base64-StoredKey>:<base64-ServerKey>
// so PostgreSQL never sees or logs the raw password in CREATE/ALTER ROLE SQL text.
func BuildSCRAMSHA256Verifier(password string) (string, error) {
	const iterations = 4096
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate scram salt: %w", err)
	}
	saltedPassword := pbkdf2.Key([]byte(password), salt, iterations, 32, sha256.New)

	clientKey := hmacSHA256(saltedPassword, []byte("Client Key"))
	storedKey := sha256.Sum256(clientKey)
	serverKey := hmacSHA256(saltedPassword, []byte("Server Key"))

	return fmt.Sprintf(
		"SCRAM-SHA-256$%d:%s$%s:%s",
		iterations,
		base64.StdEncoding.EncodeToString(salt),
		base64.StdEncoding.EncodeToString(storedKey[:]),
		base64.StdEncoding.EncodeToString(serverKey),
	), nil
}

func hmacSHA256(key, data []byte) []byte {
	// RFC 2104 HMAC-SHA-256 using stdlib crypto/sha256
	const blockSize = 64
	if len(key) > blockSize {
		sum := sha256.Sum256(key)
		key = sum[:]
	}
	ipad := make([]byte, blockSize)
	opad := make([]byte, blockSize)
	copy(ipad, key)
	copy(opad, key)
	for i := range blockSize {
		ipad[i] ^= 0x36
		opad[i] ^= 0x5c
	}
	inner := sha256.New()
	inner.Write(ipad)
	inner.Write(data)
	innerSum := inner.Sum(nil)

	outer := sha256.New()
	outer.Write(opad)
	outer.Write(innerSum)
	return outer.Sum(nil)
}
