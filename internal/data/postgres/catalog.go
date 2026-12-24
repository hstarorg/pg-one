package postgres

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

type Endpoint struct {
	ServerID       string
	Purpose        string // "admin" | "query"
	TargetRevision int
	ConnRevision   int
	Host           string
	Port           int
	Database       string
	TLSMode        string
	CARef          string
	Username       string
	Password       string
}

type DatabaseMeta struct {
	OID              int64  `json:"oid"`
	Name             string `json:"name"`
	Owner            string `json:"owner"`
	Encoding         string `json:"encoding"`
	SizeLabel        string `json:"sizeLabel"`
	IsTemplate       bool   `json:"isTemplate,omitempty"`
	Connectable      bool   `json:"connectable"`
	RestrictedReason string `json:"restrictedReason,omitempty"`
}

type SchemaMeta struct {
	OID      int64  `json:"oid"`
	Name     string `json:"name"`
	Owner    string `json:"owner"`
	IsSystem bool   `json:"isSystem,omitempty"`
}

type RelationSummary struct {
	OID           int64    `json:"oid"`
	Schema        string   `json:"schema"`
	Name          string   `json:"name"`
	Kind          string   `json:"kind"` // "table" | "view"
	Owner         string   `json:"owner"`
	EstimatedRows int64    `json:"estimatedRows"`
	SizeLabel     string   `json:"sizeLabel"`
	ColumnCount   int      `json:"columnCount"`
	ColumnNames   []string `json:"columnNames,omitempty"`
}

type ColumnMeta struct {
	Ordinal      int    `json:"ordinal"`
	Name         string `json:"name"`
	Type         string `json:"type"`
	Nullable     bool   `json:"nullable"`
	DefaultValue string `json:"defaultValue,omitempty"`
	Comment      string `json:"comment,omitempty"`
	IsPrimaryKey bool   `json:"isPrimaryKey,omitempty"`
}

type ConstraintMeta struct {
	Name                  string `json:"name"`
	Kind                  string `json:"kind"` // "PRIMARY KEY" | "UNIQUE" | "FOREIGN KEY" | "CHECK"
	Definition            string `json:"definition"`
	ReferencedRelationOID int64  `json:"referencedRelationOid,omitempty"`
	ReferencedLabel       string `json:"referencedLabel,omitempty"`
}

type IndexMeta struct {
	Name       string `json:"name"`
	Unique     bool   `json:"unique"`
	Method     string `json:"method"`
	Definition string `json:"definition"`
}

type RelationDetail struct {
	OID            int64            `json:"oid"`
	Schema         string           `json:"schema"`
	Name           string           `json:"name"`
	Kind           string           `json:"kind"`
	Owner          string           `json:"owner"`
	EstimatedRows  int64            `json:"estimatedRows"`
	SizeLabel      string           `json:"sizeLabel"`
	ViewDefinition string           `json:"viewDefinition,omitempty"`
	Columns        []ColumnMeta     `json:"columns"`
	Constraints    []ConstraintMeta `json:"constraints"`
	Indexes        []IndexMeta      `json:"indexes"`
}

type PreviewRequest struct {
	FilterColumn   string `json:"filterColumn,omitempty"`
	FilterOperator string `json:"filterOperator,omitempty"` // "contains" | "eq" | "neq" | "gt" | "gte" | "lt" | "lte" | "is_null" | "not_null"
	FilterValue    string `json:"filterValue,omitempty"`
	SortColumn     string `json:"sortColumn,omitempty"`    // "__pk__" or verified column name
	SortDirection  string `json:"sortDirection,omitempty"` // "ASC" | "DESC"
	Limit          int    `json:"limit,omitempty"`
	Offset         int    `json:"offset,omitempty"`
}

type PreviewResult struct {
	Columns      []ColumnMeta     `json:"columns"`
	Rows         []map[string]any `json:"rows"`
	HasMore      bool             `json:"hasMore"`
	HasStableKey bool             `json:"hasStableKey"`
	GeneratedSQL string           `json:"generatedSql"`
	ExecutedRole string           `json:"executedRole"`
	DurationMs   int64            `json:"durationMs"`
}

type Catalog struct {
	DialTimeout  time.Duration
	QueryTimeout time.Duration
	pools        *PoolManager
}

func NewCatalog(pools *PoolManager) *Catalog {
	return &Catalog{
		DialTimeout:  3 * time.Second,
		QueryTimeout: 10 * time.Second,
		pools:        pools,
	}
}

func (c *Catalog) acquireConn(ctx context.Context, ep Endpoint) (*PooledConn, error) {
	return c.pools.Acquire(ctx, ep, "pg-one-catalog", c.DialTimeout)
}

func (c *Catalog) ListDatabases(ctx context.Context, ep Endpoint) ([]DatabaseMeta, error) {
	qCtx, cancel := context.WithTimeout(ctx, c.QueryTimeout)
	defer cancel()

	pconn, err := c.acquireConn(qCtx, ep)
	if err != nil {
		return nil, err
	}
	defer pconn.Release()
	conn := pconn.Conn()

	rows, err := conn.Query(qCtx, `
		SELECT
			d.oid::bigint,
			d.datname,
			pg_catalog.pg_get_userbyid(d.datdba) AS owner_name,
			pg_catalog.pg_encoding_to_char(d.encoding) AS encoding,
			d.datistemplate,
			d.datallowconn,
			pg_catalog.has_database_privilege(current_user, d.oid, 'CONNECT') AS can_connect,
			CASE
				WHEN d.datallowconn AND pg_catalog.has_database_privilege(current_user, d.oid, 'CONNECT')
				THEN pg_catalog.pg_size_pretty(pg_catalog.pg_database_size(d.oid))
				ELSE '—'
			END AS size_label
		FROM pg_catalog.pg_database d
		ORDER BY d.datistemplate ASC, d.datname ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []DatabaseMeta
	for rows.Next() {
		var item DatabaseMeta
		var allowConn, canConnect bool
		if err := rows.Scan(
			&item.OID,
			&item.Name,
			&item.Owner,
			&item.Encoding,
			&item.IsTemplate,
			&allowConn,
			&canConnect,
			&item.SizeLabel,
		); err != nil {
			return nil, err
		}
		item.Connectable = allowConn && canConnect
		if !allowConn {
			item.RestrictedReason = "datallowconn=false (template / system freeze)"
		} else if !canConnect {
			item.RestrictedReason = fmt.Sprintf("CONNECT privilege not granted to %s", ep.Username)
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (c *Catalog) ListRoleNames(ctx context.Context, ep Endpoint) ([]string, error) {
	qCtx, cancel := context.WithTimeout(ctx, c.QueryTimeout)
	defer cancel()

	pconn, err := c.acquireConn(qCtx, ep)
	if err != nil {
		return nil, err
	}
	defer pconn.Release()
	conn := pconn.Conn()

	rows, err := conn.Query(qCtx, `
		SELECT rolname
		FROM pg_catalog.pg_roles
		WHERE rolname NOT LIKE 'pg\_%' ESCAPE '\'
		ORDER BY rolcanlogin DESC, rolname ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func (c *Catalog) ListSchemas(ctx context.Context, ep Endpoint) ([]SchemaMeta, error) {
	qCtx, cancel := context.WithTimeout(ctx, c.QueryTimeout)
	defer cancel()

	pconn, err := c.acquireConn(qCtx, ep)
	if err != nil {
		return nil, err
	}
	defer pconn.Release()
	conn := pconn.Conn()

	rows, err := conn.Query(qCtx, `
		SELECT
			n.oid::bigint,
			n.nspname,
			pg_catalog.pg_get_userbyid(n.nspowner) AS owner_name,
			(n.nspname IN ('pg_catalog', 'information_schema') OR n.nspname LIKE 'pg\_%' ESCAPE '\') AS is_system
		FROM pg_catalog.pg_namespace n
		WHERE n.nspname NOT LIKE 'pg\_temp\_%' ESCAPE '\'
		  AND n.nspname NOT LIKE 'pg\_toast\_temp\_%' ESCAPE '\'
		  AND n.nspname <> 'pg_toast'
		ORDER BY is_system ASC, (n.nspname = 'public') DESC, n.nspname ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []SchemaMeta
	for rows.Next() {
		var s SchemaMeta
		if err := rows.Scan(&s.OID, &s.Name, &s.Owner, &s.IsSystem); err != nil {
			return nil, err
		}
		result = append(result, s)
	}
	return result, rows.Err()
}

func (c *Catalog) ListRelations(ctx context.Context, ep Endpoint, includeColumns bool) ([]RelationSummary, error) {
	qCtx, cancel := context.WithTimeout(ctx, c.QueryTimeout)
	defer cancel()

	pconn, err := c.acquireConn(qCtx, ep)
	if err != nil {
		return nil, err
	}
	defer pconn.Release()
	conn := pconn.Conn()

	rows, err := conn.Query(qCtx, `
		SELECT
			c.oid::bigint,
			n.nspname,
			c.relname,
			CASE WHEN c.relkind IN ('v', 'm') THEN 'view' ELSE 'table' END AS kind,
			pg_catalog.pg_get_userbyid(c.relowner) AS owner_name,
			GREATEST(c.reltuples::bigint, 0) AS est_rows,
			CASE
				WHEN c.relkind = 'v' THEN '0 B'
				ELSE pg_catalog.pg_size_pretty(pg_catalog.pg_total_relation_size(c.oid))
			END AS size_label,
			(
				SELECT COUNT(*)::int
				FROM pg_catalog.pg_attribute a
				WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
			) AS col_count,
			CASE WHEN $1 THEN ARRAY(
				SELECT a.attname::text FROM pg_catalog.pg_attribute a
				WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
				ORDER BY a.attnum
			) END AS col_names
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p', 'v', 'm')
		  AND n.nspname NOT LIKE 'pg\_temp\_%' ESCAPE '\'
		  AND n.nspname NOT LIKE 'pg\_toast%' ESCAPE '\'
		ORDER BY
			(n.nspname IN ('pg_catalog', 'information_schema') OR n.nspname LIKE 'pg\_%' ESCAPE '\') ASC,
			n.nspname ASC,
			(c.relkind IN ('v', 'm')) ASC,
			c.relname ASC
	`, includeColumns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]RelationSummary, 0)
	for rows.Next() {
		var r RelationSummary
		if err := rows.Scan(
			&r.OID,
			&r.Schema,
			&r.Name,
			&r.Kind,
			&r.Owner,
			&r.EstimatedRows,
			&r.SizeLabel,
			&r.ColumnCount,
			&r.ColumnNames,
		); err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

var ErrRelationNotFound = errors.New("relation not found")

func (c *Catalog) GetRelationDetail(ctx context.Context, ep Endpoint, relationOID int64) (RelationDetail, error) {
	qCtx, cancel := context.WithTimeout(ctx, c.QueryTimeout)
	defer cancel()

	pconn, err := c.acquireConn(qCtx, ep)
	if err != nil {
		return RelationDetail{}, err
	}
	defer pconn.Release()

	return loadRelationDetailWithConn(qCtx, pconn.Conn(), relationOID)
}

func loadRelationDetailWithConn(ctx context.Context, conn *pgx.Conn, relationOID int64) (RelationDetail, error) {
	var detail RelationDetail
	err := conn.QueryRow(ctx, `
		SELECT
			c.oid::bigint,
			n.nspname,
			c.relname,
			CASE WHEN c.relkind IN ('v', 'm') THEN 'view' ELSE 'table' END AS kind,
			pg_catalog.pg_get_userbyid(c.relowner) AS owner_name,
			GREATEST(c.reltuples::bigint, 0) AS est_rows,
			CASE
				WHEN c.relkind = 'v' THEN '0 B'
				ELSE pg_catalog.pg_size_pretty(pg_catalog.pg_total_relation_size(c.oid))
			END AS size_label,
			CASE
				WHEN c.relkind IN ('v', 'm') THEN COALESCE(pg_catalog.pg_get_viewdef(c.oid, true), '')
				ELSE ''
			END AS view_def
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.oid = $1::oid AND c.relkind IN ('r', 'p', 'v', 'm')
	`, relationOID).Scan(
		&detail.OID,
		&detail.Schema,
		&detail.Name,
		&detail.Kind,
		&detail.Owner,
		&detail.EstimatedRows,
		&detail.SizeLabel,
		&detail.ViewDefinition,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return RelationDetail{}, ErrRelationNotFound
	}
	if err != nil {
		return RelationDetail{}, err
	}

	colRows, err := conn.Query(ctx, `
		SELECT
			ROW_NUMBER() OVER (ORDER BY a.attnum)::int AS ordinal,
			a.attname,
			pg_catalog.format_type(a.atttypid, a.atttypmod) AS data_type,
			NOT a.attnotnull AS is_nullable,
			COALESCE(pg_catalog.pg_get_expr(ad.adbin, ad.adrelid), '') AS default_expr,
			COALESCE(pg_catalog.col_description(a.attrelid, a.attnum), '') AS col_comment,
			EXISTS (
				SELECT 1
				FROM pg_catalog.pg_constraint con
				WHERE con.conrelid = a.attrelid
				  AND con.contype = 'p'
				  AND a.attnum = ANY(con.conkey)
			) AS is_pk
		FROM pg_catalog.pg_attribute a
		LEFT JOIN pg_catalog.pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
		WHERE a.attrelid = $1::oid
		  AND a.attnum > 0
		  AND NOT a.attisdropped
		ORDER BY a.attnum ASC
	`, relationOID)
	if err != nil {
		return RelationDetail{}, err
	}
	defer colRows.Close()

	detail.Columns = make([]ColumnMeta, 0)
	for colRows.Next() {
		var col ColumnMeta
		if err := colRows.Scan(
			&col.Ordinal,
			&col.Name,
			&col.Type,
			&col.Nullable,
			&col.DefaultValue,
			&col.Comment,
			&col.IsPrimaryKey,
		); err != nil {
			return RelationDetail{}, err
		}
		detail.Columns = append(detail.Columns, col)
	}
	if err := colRows.Err(); err != nil {
		return RelationDetail{}, err
	}

	conRows, err := conn.Query(ctx, `
		SELECT
			con.conname,
			CASE con.contype
				WHEN 'p' THEN 'PRIMARY KEY'
				WHEN 'u' THEN 'UNIQUE'
				WHEN 'f' THEN 'FOREIGN KEY'
				WHEN 'c' THEN 'CHECK'
			END AS kind,
			pg_catalog.pg_get_constraintdef(con.oid, true) AS def,
			COALESCE(con.confrelid::bigint, 0) AS ref_oid,
			CASE
				WHEN con.confrelid <> 0 THEN COALESCE(rn.nspname || '.' || rc.relname, '')
				ELSE ''
			END AS ref_label
		FROM pg_catalog.pg_constraint con
		LEFT JOIN pg_catalog.pg_class rc ON rc.oid = con.confrelid
		LEFT JOIN pg_catalog.pg_namespace rn ON rn.oid = rc.relnamespace
		WHERE con.conrelid = $1::oid
		  AND con.contype IN ('p', 'u', 'f', 'c')
		ORDER BY
			CASE con.contype WHEN 'p' THEN 1 WHEN 'f' THEN 2 WHEN 'u' THEN 3 ELSE 4 END,
			con.conname ASC
	`, relationOID)
	if err != nil {
		return RelationDetail{}, err
	}
	defer conRows.Close()

	detail.Constraints = make([]ConstraintMeta, 0)
	for conRows.Next() {
		var con ConstraintMeta
		if err := conRows.Scan(
			&con.Name,
			&con.Kind,
			&con.Definition,
			&con.ReferencedRelationOID,
			&con.ReferencedLabel,
		); err != nil {
			return RelationDetail{}, err
		}
		detail.Constraints = append(detail.Constraints, con)
	}
	if err := conRows.Err(); err != nil {
		return RelationDetail{}, err
	}

	idxRows, err := conn.Query(ctx, `
		SELECT
			ic.relname AS index_name,
			ix.indisunique,
			am.amname AS method,
			pg_catalog.pg_get_indexdef(ix.indexrelid) AS def
		FROM pg_catalog.pg_index ix
		JOIN pg_catalog.pg_class ic ON ic.oid = ix.indexrelid
		JOIN pg_catalog.pg_am am ON am.oid = ic.relam
		WHERE ix.indrelid = $1::oid
		ORDER BY ix.indisprimary DESC, ix.indisunique DESC, ic.relname ASC
	`, relationOID)
	if err != nil {
		return RelationDetail{}, err
	}
	defer idxRows.Close()

	detail.Indexes = make([]IndexMeta, 0)
	for idxRows.Next() {
		var idx IndexMeta
		if err := idxRows.Scan(&idx.Name, &idx.Unique, &idx.Method, &idx.Definition); err != nil {
			return RelationDetail{}, err
		}
		detail.Indexes = append(detail.Indexes, idx)
	}
	return detail, idxRows.Err()
}

// PreviewRelation loads verified relation metadata via adminEndpoint, constructs a safe
// identifier-escaped parameterized SELECT with stable primary-key ordering and limit+1 pagination,
// and executes it inside a READ ONLY transaction via previewEndpoint (the isolated query role when configured).
func (c *Catalog) PreviewRelation(
	ctx context.Context,
	adminEndpoint Endpoint,
	previewEndpoint Endpoint,
	relationOID int64,
	req PreviewRequest,
) (PreviewResult, error) {
	qCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	adminConn, err := c.acquireConn(qCtx, adminEndpoint)
	if err != nil {
		return PreviewResult{}, err
	}
	detail, err := loadRelationDetailWithConn(qCtx, adminConn.Conn(), relationOID)
	adminConn.Release()
	if err != nil {
		return PreviewResult{}, err
	}

	colSet := make(map[string]bool, len(detail.Columns))
	colTypes := make(map[string]string, len(detail.Columns))
	var pkCols []string
	for _, col := range detail.Columns {
		colSet[col.Name] = true
		colTypes[col.Name] = col.Type
		if col.IsPrimaryKey {
			pkCols = append(pkCols, col.Name)
		}
	}

	limit := req.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset := max(0, req.Offset)

	qualifiedRel := QuoteIdentifier(detail.Schema) + "." + QuoteIdentifier(detail.Name)
	displayRel := FormatIdentifierDisplay(detail.Schema) + "." + FormatIdentifierDisplay(detail.Name)

	var execWhere, displayWhere string
	var args []any

	filterCol := strings.TrimSpace(req.FilterColumn)
	if filterCol != "" && filterCol != "__all__" {
		if !colSet[filterCol] {
			return PreviewResult{}, fmt.Errorf("unknown filter column %q", filterCol)
		}
		qCol := QuoteIdentifier(filterCol)
		dCol := FormatIdentifierDisplay(filterCol)
		colType := colTypes[filterCol]

		switch req.FilterOperator {
		case "is_null":
			execWhere = fmt.Sprintf(" WHERE %s IS NULL", qCol)
			displayWhere = fmt.Sprintf("\n WHERE %s IS NULL", dCol)
		case "not_null":
			execWhere = fmt.Sprintf(" WHERE %s IS NOT NULL", qCol)
			displayWhere = fmt.Sprintf("\n WHERE %s IS NOT NULL", dCol)
		case "eq", "neq", "gt", "gte", "lt", "lte":
			if req.FilterValue != "" {
				sqlOp := sqlComparisonOperator(req.FilterOperator)
				args = append(args, req.FilterValue)
				if isTextLikePGType(colType) {
					execWhere = fmt.Sprintf(" WHERE %s %s $%d", qCol, sqlOp, len(args))
					displayWhere = fmt.Sprintf("\n WHERE %s %s %s", dCol, sqlOp, QuoteLiteralDisplay(req.FilterValue))
				} else if castType, ok := safeIndexablePGCastType(colType); ok {
					execWhere = fmt.Sprintf(" WHERE %s %s $%d::%s", qCol, sqlOp, len(args), castType)
					displayWhere = fmt.Sprintf("\n WHERE %s %s %s::%s", dCol, sqlOp, QuoteLiteralDisplay(req.FilterValue), castType)
				} else {
					execWhere = fmt.Sprintf(" WHERE %s::text %s $%d", qCol, sqlOp, len(args))
					displayWhere = fmt.Sprintf("\n WHERE %s::text %s %s", dCol, sqlOp, QuoteLiteralDisplay(req.FilterValue))
				}
			}
		default: // "contains"
			if strings.TrimSpace(req.FilterValue) != "" {
				args = append(args, "%"+strings.TrimSpace(req.FilterValue)+"%")
				if isTextLikePGType(colType) {
					execWhere = fmt.Sprintf(" WHERE %s ILIKE $%d", qCol, len(args))
					displayWhere = fmt.Sprintf("\n WHERE %s ILIKE %s", dCol, QuoteLiteralDisplay("%"+strings.TrimSpace(req.FilterValue)+"%"))
				} else {
					execWhere = fmt.Sprintf(" WHERE %s::text ILIKE $%d", qCol, len(args))
					displayWhere = fmt.Sprintf("\n WHERE %s::text ILIKE %s", dCol, QuoteLiteralDisplay("%"+strings.TrimSpace(req.FilterValue)+"%"))
				}
			}
		}
	}

	dir := "ASC"
	if strings.EqualFold(req.SortDirection, "DESC") {
		dir = "DESC"
	}

	var execOrderParts, displayOrderParts []string
	usedSortCols := make(map[string]bool)

	sortCol := strings.TrimSpace(req.SortColumn)
	if sortCol != "" && sortCol != "__pk__" {
		if !colSet[sortCol] {
			return PreviewResult{}, fmt.Errorf("unknown sort column %q", sortCol)
		}
		execOrderParts = append(execOrderParts, fmt.Sprintf("%s %s", QuoteIdentifier(sortCol), dir))
		displayOrderParts = append(displayOrderParts, fmt.Sprintf("%s %s", FormatIdentifierDisplay(sortCol), dir))
		usedSortCols[sortCol] = true
	}

	pkDir := "ASC"
	if sortCol == "" || sortCol == "__pk__" {
		pkDir = dir
	}
	for _, pk := range pkCols {
		if !usedSortCols[pk] {
			execOrderParts = append(execOrderParts, fmt.Sprintf("%s %s", QuoteIdentifier(pk), pkDir))
			displayOrderParts = append(displayOrderParts, fmt.Sprintf("%s %s", FormatIdentifierDisplay(pk), pkDir))
			usedSortCols[pk] = true
		}
	}

	var execOrder, displayOrder string
	if len(execOrderParts) > 0 {
		execOrder = " ORDER BY " + strings.Join(execOrderParts, ", ")
		displayOrder = "\n ORDER BY " + strings.Join(displayOrderParts, ", ")
	}

	args = append(args, limit+1, offset)
	execSQL := fmt.Sprintf(
		"SELECT * FROM %s%s%s LIMIT $%d OFFSET $%d",
		qualifiedRel, execWhere, execOrder, len(args)-1, len(args),
	)

	displayOffset := ""
	if offset > 0 {
		displayOffset = fmt.Sprintf(" OFFSET %d", offset)
	}
	generatedSQL := fmt.Sprintf(
		"SELECT *\n  FROM %s%s%s\n LIMIT %d%s;",
		displayRel, displayWhere, displayOrder, limit, displayOffset,
	)

	start := time.Now()
	previewPoolConn, err := c.acquireConn(qCtx, previewEndpoint)
	if err != nil {
		return PreviewResult{}, err
	}
	defer previewPoolConn.Release()
	previewConn := previewPoolConn.Conn()

	tx, err := previewConn.BeginTx(qCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return PreviewResult{}, err
	}
	defer tx.Rollback(context.Background())

	if _, err := tx.Exec(qCtx, "SET LOCAL statement_timeout = '10s'"); err != nil {
		return PreviewResult{}, err
	}

	rows, err := tx.Query(qCtx, execSQL, args...)
	if err != nil {
		return PreviewResult{}, err
	}
	defer rows.Close()

	fieldDescs := rows.FieldDescriptions()
	resultRows := make([]map[string]any, 0, limit)
	hasMore := false

	for rows.Next() {
		rawVals, err := rows.Values()
		if err != nil {
			return PreviewResult{}, err
		}
		if len(resultRows) >= limit {
			hasMore = true
			break
		}
		rowMap := make(map[string]any, len(fieldDescs))
		for i, fd := range fieldDescs {
			if i < len(rawVals) {
				rowMap[fd.Name] = normalizePreviewValue(rawVals[i])
			} else {
				rowMap[fd.Name] = nil
			}
		}
		resultRows = append(resultRows, rowMap)
	}
	if err := rows.Err(); err != nil {
		return PreviewResult{}, err
	}
	_ = tx.Commit(qCtx)

	return PreviewResult{
		Columns:      detail.Columns,
		Rows:         resultRows,
		HasMore:      hasMore,
		HasStableKey: len(pkCols) > 0,
		GeneratedSQL: generatedSQL,
		ExecutedRole: previewEndpoint.Username,
		DurationMs:   max(1, time.Since(start).Milliseconds()),
	}, nil
}

// QuoteIdentifier quotes a PostgreSQL identifier safely using double quotes.
func QuoteIdentifier(ident string) string {
	return pgx.Identifier{ident}.Sanitize()
}

// FormatIdentifierDisplay keeps simple lowercase identifiers unquoted for clean copyable SQL,
// while double-quoting mixed-case, whitespace, or special identifiers.
func FormatIdentifierDisplay(ident string) string {
	if ident == "" {
		return `""`
	}
	for i, r := range ident {
		if i == 0 {
			if !((r >= 'a' && r <= 'z') || r == '_') {
				return QuoteIdentifier(ident)
			}
		} else if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_') {
			return QuoteIdentifier(ident)
		}
	}
	return ident
}

func QuoteLiteralDisplay(val string) string {
	return "'" + strings.ReplaceAll(val, "'", "''") + "'"
}

const maxSafeJSInt = 9007199254740991 // 2^53 - 1

func normalizePreviewValue(v any) any {
	if v == nil {
		return nil
	}
	switch val := v.(type) {
	case bool:
		return val
	case int8, int16, int32:
		return val
	case int:
		if val > maxSafeJSInt || val < -maxSafeJSInt {
			return strconv.FormatInt(int64(val), 10)
		}
		return val
	case int64:
		if val > maxSafeJSInt || val < -maxSafeJSInt {
			return strconv.FormatInt(val, 10)
		}
		return val
	case uint8, uint16, uint32:
		return val
	case uint64:
		if val > uint64(maxSafeJSInt) {
			return strconv.FormatUint(val, 10)
		}
		return val
	case float32:
		if math.IsNaN(float64(val)) || math.IsInf(float64(val), 0) {
			return fmt.Sprint(val)
		}
		return val
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return fmt.Sprint(val)
		}
		return val
	case string:
		return val
	case time.Time:
		return val.Format(time.RFC3339Nano)
	case [16]byte:
		return fmt.Sprintf("%x-%x-%x-%x-%x", val[0:4], val[4:6], val[6:8], val[8:10], val[10:16])
	case pgtype.Numeric:
		if !val.Valid {
			return nil
		}
		if f, err := val.Float64Value(); err == nil && f.Valid {
			// Return exact decimal string representation to preserve financial precision
			if val.Int != nil {
				s := val.Int.String()
				if val.Exp == 0 {
					return s
				}
			}
		}
		if raw, err := val.MarshalJSON(); err == nil {
			return strings.Trim(string(raw), `"`)
		}
		return fmt.Sprint(val)
	case []byte:
		if utf8.Valid(val) {
			var parsed any
			trimmed := strings.TrimSpace(string(val))
			if (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
				(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) {
				if json.Unmarshal(val, &parsed) == nil {
					return parsed
				}
			}
		}
		previewHex := hex.EncodeToString(val[:min(16, len(val))])
		suffix := ""
		if len(val) > 16 {
			suffix = "…"
		}
		return fmt.Sprintf("\\x%s%s (%d bytes)", previewHex, suffix, len(val))
	case fmt.Stringer:
		return val.String()
	}

	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice {
		out := make([]any, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			out[i] = normalizePreviewValue(rv.Index(i).Interface())
		}
		return out
	}
	if rv.Kind() == reflect.Map {
		return v
	}
	return fmt.Sprint(v)
}

// DescribePgError turns a pgconn.PgError into a sanitized user-actionable diagnostic code and message.
func DescribePgError(err error) (code string, status int, message string) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "42P04": // duplicate_database
			return "duplicate_database", 409, fmt.Sprintf("Database already exists (%s).", pgErr.Message)
		case "42P06": // duplicate_schema
			return "duplicate_schema", 409, fmt.Sprintf("Schema already exists (%s).", pgErr.Message)
		case "42710": // duplicate_object (e.g. duplicate role)
			return "duplicate_role", 409, fmt.Sprintf("Role or object already exists (%s).", pgErr.Message)
		case "42501": // insufficient_privilege
			return "insufficient_privilege", 403, fmt.Sprintf("Insufficient PostgreSQL privileges: %s (SQLSTATE 42501).", pgErr.Message)
		case "42704": // undefined_object (e.g. missing owner role)
			return "undefined_object", 400, fmt.Sprintf("Referenced PostgreSQL role or object does not exist: %s.", pgErr.Message)
		case "3D000": // invalid_catalog_name
			return "database_not_found", 404, fmt.Sprintf("Target PostgreSQL database no longer exists (%s).", pgErr.Message)
		case "42P01": // undefined_table
			return "relation_not_found", 404, fmt.Sprintf("Target table or view no longer exists (%s).", pgErr.Message)
		case "57014": // query_canceled / statement_timeout
			return "query_timeout", 504, "Preview query timed out after exceeding statement_timeout."
		default:
			return "postgres_error", 422, fmt.Sprintf("PostgreSQL error (%s): %s", pgErr.Code, pgErr.Message)
		}
	}
	return "", 0, ""
}

func sqlComparisonOperator(op string) string {
	switch op {
	case "neq":
		return "<>"
	case "gt":
		return ">"
	case "gte":
		return ">="
	case "lt":
		return "<"
	case "lte":
		return "<="
	default:
		return "="
	}
}

func isTextLikePGType(pgType string) bool {
	norm := strings.ToLower(strings.TrimSpace(pgType))
	return norm == "text" ||
		norm == "name" ||
		norm == "citext" ||
		norm == "bpchar" ||
		norm == "varchar" ||
		strings.HasPrefix(norm, "character varying") ||
		strings.HasPrefix(norm, "character(") ||
		norm == "character"
}

// safeIndexablePGCastType validates that pgType (originating from pg_catalog.format_type)
// is a scalar B-tree-indexable PostgreSQL type with safe syntax so `$1::<type>` enables
// index scans without forcing `col::text`.
func safeIndexablePGCastType(pgType string) (string, bool) {
	norm := strings.ToLower(strings.TrimSpace(pgType))
	if norm == "" || strings.HasSuffix(norm, "[]") {
		return "", false
	}
	for _, r := range norm {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == ' ' || r == '(' || r == ')' || r == ',') {
			return "", false
		}
	}
	prefixes := []string{
		"smallint", "integer", "bigint", "int2", "int4", "int8",
		"numeric", "decimal", "real", "double precision", "float4", "float8",
		"uuid", "boolean", "bool",
		"date", "timestamp", "time", "inet", "cidr", "macaddr",
	}
	for _, p := range prefixes {
		if norm == p || strings.HasPrefix(norm, p+" ") || strings.HasPrefix(norm, p+"(") {
			return norm, true
		}
	}
	return "", false
}
