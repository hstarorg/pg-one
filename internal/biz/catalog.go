package biz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hstarorg/pg-one/internal/data"
	"github.com/hstarorg/pg-one/internal/data/postgres"
	"github.com/hstarorg/pg-one/internal/infra/secretbox"
)

var (
	ErrDatabaseNotFound = errors.New("database not found")
	ErrRelationNotFound = errors.New("relation not found")
)

type PostgresError struct {
	Status  int
	Code    string
	Message string
}

func (e *PostgresError) Error() string { return e.Message }

type Database struct {
	ID string `json:"id"`
	postgres.DatabaseMeta
}

type DatabaseListResult struct {
	Databases []Database `json:"databases"`
	RoleNames []string   `json:"roleNames"`
}

type CreateDatabaseRequest struct {
	Name  string `json:"name"`
	Owner string `json:"owner,omitempty"`
}

type CreateSchemaRequest struct {
	Name  string `json:"name"`
	Owner string `json:"owner,omitempty"`
}

type RelationDetailDTO struct {
	DatabaseID string `json:"databaseId"`
	postgres.RelationDetail
}

type RelationSummaryDTO struct {
	DatabaseID string `json:"databaseId"`
	postgres.RelationSummary
}

type PreviewRelationRequest = postgres.PreviewRequest

type Catalog struct {
	servers *data.ServerStore
	dbRefs  *data.DatabaseRefStore
	history *data.QueryHistoryStore
	tickets *Tickets
	pg      *postgres.Catalog
	box     *secretbox.Box
}

func NewCatalog(
	servers *data.ServerStore,
	dbRefs *data.DatabaseRefStore,
	history *data.QueryHistoryStore,
	tickets *Tickets,
	pg *postgres.Catalog,
	box *secretbox.Box,
) *Catalog {
	return &Catalog{
		servers: servers,
		dbRefs:  dbRefs,
		history: history,
		tickets: tickets,
		pg:      pg,
		box:     box,
	}
}

func (c *Catalog) ListDatabases(ctx context.Context, serverID string) (DatabaseListResult, error) {
	srv, err := c.requireActiveServer(ctx, serverID)
	if err != nil {
		return DatabaseListResult{}, err
	}
	adminEP, err := c.adminEndpoint(srv, srv.MaintenanceDatabase)
	if err != nil {
		return DatabaseListResult{}, err
	}

	liveDBs, refs, err := syncObservedDatabases(ctx, c.pg, c.dbRefs, srv.ID, adminEP)
	if err != nil {
		var pgErr *PostgresError
		if errors.As(err, &pgErr) {
			return DatabaseListResult{}, err
		}
		return DatabaseListResult{}, wrapPgError(err)
	}
	refIDByOID := make(map[int64]string, len(refs))
	for _, ref := range refs {
		refIDByOID[ref.PostgresOID] = ref.ID
	}

	out := make([]Database, 0, len(liveDBs))
	for _, d := range liveDBs {
		out = append(out, Database{
			ID:           refIDByOID[d.OID],
			DatabaseMeta: d,
		})
	}

	roles, _ := c.pg.ListRoleNames(ctx, adminEP)
	if len(roles) == 0 {
		roles = []string{srv.AdminConn.Username}
	}

	return DatabaseListResult{
		Databases: out,
		RoleNames: roles,
	}, nil
}

func (c *Catalog) CreateDatabase(ctx context.Context, actor, serverID string, req CreateDatabaseRequest) (Database, error) {
	name, err := validatePGIdentifier("name", req.Name, "Enter a database name (1–63 bytes).")
	if err != nil {
		return Database{}, err
	}
	owner := strings.TrimSpace(req.Owner)
	if owner != "" {
		owner, err = validatePGIdentifier("owner", owner, "Enter a valid owner role name (1–63 bytes).")
		if err != nil {
			return Database{}, err
		}
	}

	srv, err := c.requireActiveServer(ctx, serverID)
	if err != nil {
		return Database{}, err
	}
	adminEP, err := c.adminEndpoint(srv, srv.MaintenanceDatabase)
	if err != nil {
		return Database{}, err
	}

	stmt := fmt.Sprintf("CREATE DATABASE %s", postgres.QuoteIdentifier(name))
	if owner != "" {
		stmt += fmt.Sprintf(" OWNER %s", postgres.QuoteIdentifier(owner))
	}
	stmt += " ENCODING 'UTF8'"

	ownerLabel := owner
	if ownerLabel == "" {
		ownerLabel = srv.AdminConn.Username
	}
	_, err = c.tickets.RunSystemAction(ctx, actor, srv.ID, SystemTicketActionRequest{
		DatabaseName:    srv.MaintenanceDatabase,
		Source:          TicketSourceUICatalog,
		ActionTag:       "database.create",
		Title:           fmt.Sprintf("Create database %q", name),
		Reason:          fmt.Sprintf("Create database %q (owner=%s, encoding=UTF8) from Databases workspace", name, ownerLabel),
		RedactedSQLText: stmt + ";",
		Statements:      []string{stmt},
		TransactionMode: "autocommit", // CREATE DATABASE cannot run inside a transaction block
		AuditAction:     "database.created",
		AuditTarget:     name,
		AuditDetail:     fmt.Sprintf("Created database %q (owner=%s, encoding=UTF8)", name, ownerLabel),
	})
	if err != nil {
		return Database{}, err
	}

	liveDBs, err := c.pg.ListDatabases(ctx, adminEP)
	if err != nil {
		return Database{}, wrapPgError(err)
	}
	var createdMeta postgres.DatabaseMeta
	foundCreated := false
	for _, d := range liveDBs {
		if d.Name == name {
			createdMeta = d
			foundCreated = true
			break
		}
	}
	if !foundCreated {
		return Database{}, ErrDatabaseNotFound
	}

	ref, err := c.dbRefs.UpsertSingle(ctx, srv.ID, data.ObservedDatabase{
		PostgresOID: createdMeta.OID,
		Name:        createdMeta.Name,
		OwnerName:   createdMeta.Owner,
	}, time.Now().UTC())
	if err != nil {
		return Database{}, err
	}

	return Database{
		ID:           ref.ID,
		DatabaseMeta: createdMeta,
	}, nil
}

func (c *Catalog) ListSchemas(ctx context.Context, serverID, databaseID string) ([]postgres.SchemaMeta, error) {
	srv, dbRef, err := c.requireActiveDatabase(ctx, serverID, databaseID)
	if err != nil {
		return nil, err
	}
	adminEP, err := c.adminEndpoint(srv, dbRef.Name)
	if err != nil {
		return nil, err
	}
	schemas, err := c.pg.ListSchemas(ctx, adminEP)
	if err != nil {
		return nil, wrapPgError(err)
	}
	return schemas, nil
}

func (c *Catalog) CreateSchema(ctx context.Context, actor, serverID, databaseID string, req CreateSchemaRequest) (postgres.SchemaMeta, error) {
	name, err := validatePGIdentifier("name", req.Name, "Enter a schema name (1–63 bytes).")
	if err != nil {
		return postgres.SchemaMeta{}, err
	}
	if strings.HasPrefix(strings.ToLower(name), "pg_") {
		return postgres.SchemaMeta{}, &FieldError{
			Field:   "name",
			Message: `Schema names starting with "pg_" are reserved for PostgreSQL system catalogs.`,
		}
	}
	owner := strings.TrimSpace(req.Owner)
	if owner != "" {
		owner, err = validatePGIdentifier("owner", owner, "Enter a valid owner role name (1–63 bytes).")
		if err != nil {
			return postgres.SchemaMeta{}, err
		}
	}

	srv, dbRef, err := c.requireActiveDatabase(ctx, serverID, databaseID)
	if err != nil {
		return postgres.SchemaMeta{}, err
	}
	adminEP, err := c.adminEndpoint(srv, dbRef.Name)
	if err != nil {
		return postgres.SchemaMeta{}, err
	}

	stmt := fmt.Sprintf("CREATE SCHEMA %s", postgres.QuoteIdentifier(name))
	if owner != "" {
		stmt += fmt.Sprintf(" AUTHORIZATION %s", postgres.QuoteIdentifier(owner))
	}
	ownerLabel := owner
	if ownerLabel == "" {
		ownerLabel = srv.AdminConn.Username
	}
	target := dbRef.Name + "." + name

	_, err = c.tickets.RunSystemAction(ctx, actor, srv.ID, SystemTicketActionRequest{
		DatabaseName:    dbRef.Name,
		Source:          TicketSourceUICatalog,
		ActionTag:       "schema.create",
		Title:           fmt.Sprintf("Create schema %q in %s", name, dbRef.Name),
		Reason:          fmt.Sprintf("Create schema %q in database %q (owner=%s) from Databases workspace", name, dbRef.Name, ownerLabel),
		RedactedSQLText: stmt + ";",
		Statements:      []string{stmt},
		TransactionMode: "single_tx",
		AuditAction:     "schema.created",
		AuditTarget:     target,
		AuditDetail:     fmt.Sprintf("Created schema %q in database %q (owner=%s)", name, dbRef.Name, ownerLabel),
	})
	if err != nil {
		return postgres.SchemaMeta{}, err
	}

	schemas, err := c.pg.ListSchemas(ctx, adminEP)
	if err != nil {
		return postgres.SchemaMeta{}, wrapPgError(err)
	}
	for _, s := range schemas {
		if s.Name == name {
			return s, nil
		}
	}
	return postgres.SchemaMeta{Name: name, Owner: ownerLabel}, nil
}

func (c *Catalog) ListRelations(ctx context.Context, serverID, databaseID string, includeColumns bool) ([]RelationSummaryDTO, error) {
	srv, dbRef, err := c.requireActiveDatabase(ctx, serverID, databaseID)
	if err != nil {
		return nil, err
	}
	adminEP, err := c.adminEndpoint(srv, dbRef.Name)
	if err != nil {
		return nil, err
	}
	rels, err := c.pg.ListRelations(ctx, adminEP, includeColumns)
	if err != nil {
		return nil, wrapPgError(err)
	}
	out := make([]RelationSummaryDTO, 0, len(rels))
	for _, r := range rels {
		out = append(out, RelationSummaryDTO{
			DatabaseID:      dbRef.ID,
			RelationSummary: r,
		})
	}
	return out, nil
}

func (c *Catalog) GetRelation(ctx context.Context, serverID, databaseID string, relationOID int64) (RelationDetailDTO, error) {
	if relationOID <= 0 {
		return RelationDetailDTO{}, ErrRelationNotFound
	}
	srv, dbRef, err := c.requireActiveDatabase(ctx, serverID, databaseID)
	if err != nil {
		return RelationDetailDTO{}, err
	}
	adminEP, err := c.adminEndpoint(srv, dbRef.Name)
	if err != nil {
		return RelationDetailDTO{}, err
	}
	detail, err := c.pg.GetRelationDetail(ctx, adminEP, relationOID)
	if errors.Is(err, postgres.ErrRelationNotFound) {
		return RelationDetailDTO{}, ErrRelationNotFound
	}
	if err != nil {
		return RelationDetailDTO{}, wrapPgError(err)
	}
	return RelationDetailDTO{
		DatabaseID:     dbRef.ID,
		RelationDetail: detail,
	}, nil
}

func (c *Catalog) PreviewRelation(
	ctx context.Context,
	serverID, databaseID string,
	relationOID int64,
	req PreviewRelationRequest,
) (postgres.PreviewResult, error) {
	if relationOID <= 0 {
		return postgres.PreviewResult{}, ErrRelationNotFound
	}
	switch req.FilterOperator {
	case "", "contains", "eq", "neq", "gt", "gte", "lt", "lte", "is_null", "not_null":
	default:
		return postgres.PreviewResult{}, &FieldError{
			Field:   "filterOperator",
			Message: "Unsupported filter operator.",
		}
	}
	if req.Limit < 0 || req.Limit > 200 {
		return postgres.PreviewResult{}, &FieldError{
			Field:   "limit",
			Message: "Preview batch limit must be between 1 and 200 rows.",
		}
	}

	srv, dbRef, err := c.requireActiveDatabase(ctx, serverID, databaseID)
	if err != nil {
		return postgres.PreviewResult{}, err
	}
	adminEP, err := c.adminEndpoint(srv, dbRef.Name)
	if err != nil {
		return postgres.PreviewResult{}, err
	}
	previewEP, err := c.previewEndpoint(srv, dbRef.Name)
	if err != nil {
		return postgres.PreviewResult{}, err
	}

	res, err := c.pg.PreviewRelation(ctx, adminEP, previewEP, relationOID, req)
	if errors.Is(err, postgres.ErrRelationNotFound) {
		return postgres.PreviewResult{}, ErrRelationNotFound
	}
	if err != nil {
		if strings.HasPrefix(err.Error(), "unknown filter column") {
			return postgres.PreviewResult{}, &FieldError{Field: "filterColumn", Message: err.Error()}
		}
		if strings.HasPrefix(err.Error(), "unknown sort column") {
			return postgres.PreviewResult{}, &FieldError{Field: "sortColumn", Message: err.Error()}
		}
		return postgres.PreviewResult{}, wrapPgError(err)
	}
	if c.history != nil {
		now := time.Now().UTC()
		snap, _ := json.Marshal(map[string]any{
			"serverId":     srv.ID,
			"databaseId":   dbRef.ID,
			"databaseName": dbRef.Name,
			"relationOid":  relationOID,
			"role":         res.ExecutedRole,
		})
		_, _ = c.history.Record(context.Background(), data.QueryHistoryRecord{
			ServerID:       srv.ID,
			DatabaseID:     dbRef.ID,
			DatabaseName:   dbRef.Name,
			AdminID:        1,
			Kind:           "preview",
			SQLText:        strings.ReplaceAll(res.GeneratedSQL, "\n", " "),
			TargetSnapshot: string(snap),
			Status:         "succeeded",
			DurationMs:     res.DurationMs,
			ReturnedRows:   len(res.Rows),
			Truncated:      res.HasMore,
			CreatedAt:      now,
			FinishedAt:     now,
		})
	}
	return res, nil
}

func (c *Catalog) requireActiveServer(ctx context.Context, serverID string) (data.ServerRecord, error) {
	rec, found, err := c.servers.GetActive(ctx, strings.TrimSpace(serverID))
	if err != nil {
		return data.ServerRecord{}, err
	}
	if !found {
		return data.ServerRecord{}, ErrServerNotFound
	}
	return rec, nil
}

func (c *Catalog) requireActiveDatabase(ctx context.Context, serverID, databaseID string) (data.ServerRecord, data.DatabaseRefRecord, error) {
	srv, err := c.requireActiveServer(ctx, serverID)
	if err != nil {
		return data.ServerRecord{}, data.DatabaseRefRecord{}, err
	}
	dbRef, found, err := c.dbRefs.GetActive(ctx, srv.ID, strings.TrimSpace(databaseID))
	if err != nil {
		return data.ServerRecord{}, data.DatabaseRefRecord{}, err
	}
	if !found {
		return data.ServerRecord{}, data.DatabaseRefRecord{}, ErrDatabaseNotFound
	}
	return srv, dbRef, nil
}

func (c *Catalog) adminEndpoint(srv data.ServerRecord, database string) (postgres.Endpoint, error) {
	return openAdminEndpoint(c.box, srv, database)
}

func (c *Catalog) previewEndpoint(srv data.ServerRecord, database string) (postgres.Endpoint, error) {
	if srv.QueryConn != nil {
		return openQueryEndpoint(c.box, srv, database)
	}
	return openAdminEndpoint(c.box, srv, database)
}

func validatePGIdentifier(field, raw, msg string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if utf8.RuneCountInString(trimmed) < 1 || len(trimmed) > 63 || strings.ContainsRune(trimmed, 0) {
		return "", &FieldError{Field: field, Message: msg}
	}
	return trimmed, nil
}

func wrapPgError(err error) error {
	if code, status, msg := postgres.DescribePgError(err); code != "" {
		return &PostgresError{Status: status, Code: code, Message: msg}
	}
	return &PostgresError{
		Status:  502,
		Code:    "connection_failed",
		Message: "Could not communicate with the target PostgreSQL cluster.",
	}
}
