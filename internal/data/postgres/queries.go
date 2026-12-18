package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	DefaultQueryTimeout  = 30 * time.Second
	DefaultMaxRows       = 1000
	DefaultMaxResultByte = 10 * 1024 * 1024 // 10 MiB
)

type QueryColumn struct {
	Name    string `json:"name"`
	TypeOID uint32 `json:"typeOid"`
}

type QueryExecutionResult struct {
	Columns         []QueryColumn `json:"columns"`
	Rows            [][]any       `json:"rows"`
	DurationMs      int64         `json:"durationMs"`
	ReturnedRows    int           `json:"returnedRows"`
	Truncated       bool          `json:"truncated"`
	TruncatedReason string        `json:"truncatedReason,omitempty"` // "row_limit" | "byte_limit"
	ExecutedRole    string        `json:"executedRole"`
}

type QueryErrorDetail struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	Detail   string `json:"detail,omitempty"`
	Hint     string `json:"hint,omitempty"`
	Position int32  `json:"position,omitempty"`
}

type QueryRunner struct {
	DialTimeout   time.Duration
	StmtTimeout   time.Duration
	MaxRows       int
	MaxResultByte int
}

func NewQueryRunner() *QueryRunner {
	return &QueryRunner{
		DialTimeout:   3 * time.Second,
		StmtTimeout:   DefaultQueryTimeout,
		MaxRows:       DefaultMaxRows,
		MaxResultByte: DefaultMaxResultByte,
	}
}

func (r *QueryRunner) ExecuteReadOnly(
	ctx context.Context,
	ep Endpoint,
	expectedDatabaseOID int64,
	cleanedSQL string,
) (QueryExecutionResult, *QueryErrorDetail, error) {
	maxRows := r.MaxRows
	if maxRows <= 0 {
		maxRows = DefaultMaxRows
	}
	maxBytes := r.MaxResultByte
	if maxBytes <= 0 {
		maxBytes = DefaultMaxResultByte
	}
	stmtTimeout := r.StmtTimeout
	if stmtTimeout <= 0 {
		stmtTimeout = DefaultQueryTimeout
	}

	execCtx, cancel := context.WithTimeout(ctx, stmtTimeout+5*time.Second)
	defer cancel()

	tlsCfg, fallbackCfg, err := buildTLSConfigs(ep.Host, ep.TLSMode, ep.CARef)
	if err != nil {
		return QueryExecutionResult{}, nil, err
	}
	connCfg, err := makeConnConfig(ep.Host, ep.Port, ep.Database, ep.Username, ep.Password, tlsCfg, fallbackCfg, r.DialTimeout)
	if err != nil {
		return QueryExecutionResult{}, nil, err
	}
	connCfg.RuntimeParams["application_name"] = "pg-one-sql-workbench"

	start := time.Now()
	conn, err := pgx.ConnectConfig(execCtx, connCfg)
	if err != nil {
		return QueryExecutionResult{}, extractQueryError(err), err
	}
	defer conn.Close(context.Background())

	tx, err := conn.BeginTx(execCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return QueryExecutionResult{}, extractQueryError(err), err
	}
	defer tx.Rollback(context.Background())

	timeoutMs := max(100, stmtTimeout.Milliseconds())
	if _, err := tx.Exec(execCtx, fmt.Sprintf("SET LOCAL statement_timeout = '%dms'", timeoutMs)); err != nil {
		return QueryExecutionResult{}, extractQueryError(err), err
	}
	var databaseOID int64
	if err := tx.QueryRow(execCtx, `SELECT oid::bigint FROM pg_catalog.pg_database WHERE datname = current_database()`).Scan(&databaseOID); err != nil {
		return QueryExecutionResult{}, extractQueryError(err), err
	}
	if databaseOID != expectedDatabaseOID {
		err := fmt.Errorf("database %q was replaced; select the target database again", ep.Database)
		return QueryExecutionResult{}, &QueryErrorDetail{Code: "target_changed", Message: err.Error()}, err
	}

	// Use SimpleProtocol so user SQL without $1 placeholders executes cleanly including multi-column expressions
	rows, err := tx.Query(execCtx, cleanedSQL, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		return QueryExecutionResult{}, extractQueryError(err), err
	}
	defer rows.Close()

	fieldDescs := rows.FieldDescriptions()
	cols := make([]QueryColumn, len(fieldDescs))
	for i, fd := range fieldDescs {
		cols[i] = QueryColumn{
			Name:    fd.Name,
			TypeOID: fd.DataTypeOID,
		}
	}

	matrix := make([][]any, 0, min(64, maxRows))
	totalBytes := 0
	truncated := false
	truncatedReason := ""

	for rows.Next() {
		rawVals, valErr := rows.Values()
		if valErr != nil {
			return QueryExecutionResult{}, extractQueryError(valErr), valErr
		}
		if len(matrix) >= maxRows {
			truncated = true
			truncatedReason = "row_limit"
			break
		}

		rowOut := make([]any, len(cols))
		rowBytes := 0
		for i := range cols {
			if i < len(rawVals) {
				norm := normalizePreviewValue(rawVals[i])
				rowOut[i] = norm
				rowBytes += estimateCellBytes(norm)
			}
		}

		if len(matrix) > 0 && totalBytes+rowBytes > maxBytes {
			truncated = true
			truncatedReason = "byte_limit"
			break
		}
		totalBytes += rowBytes
		matrix = append(matrix, rowOut)
	}

	rows.Close()
	if err := rows.Err(); err != nil {
		return QueryExecutionResult{}, extractQueryError(err), err
	}
	_ = tx.Rollback(context.Background())

	return QueryExecutionResult{
		Columns:         cols,
		Rows:            matrix,
		DurationMs:      max(1, time.Since(start).Milliseconds()),
		ReturnedRows:    len(matrix),
		Truncated:       truncated,
		TruncatedReason: truncatedReason,
		ExecutedRole:    ep.Username,
	}, nil, nil
}

func estimateCellBytes(v any) int {
	if v == nil {
		return 4
	}
	switch s := v.(type) {
	case string:
		return len(s)
	case bool, int, int32, int64, uint32, uint64, float32, float64:
		return 16
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return 32
		}
		return len(raw)
	}
}

func extractQueryError(err error) *QueryErrorDetail {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return &QueryErrorDetail{
			Code:     pgErr.Code,
			Message:  pgErr.Message,
			Detail:   pgErr.Detail,
			Hint:     pgErr.Hint,
			Position: pgErr.Position,
		}
	}
	if errors.Is(err, context.Canceled) {
		return &QueryErrorDetail{
			Code:    "57014",
			Message: "Query cancelled by user.",
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &QueryErrorDetail{
			Code:    "57014",
			Message: "Query timed out after exceeding the 30s workbench limit.",
		}
	}
	return nil
}
