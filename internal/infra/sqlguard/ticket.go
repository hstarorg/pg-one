package sqlguard

import (
	"fmt"
	"strings"
)

type ReviewFinding struct {
	RuleID         string `json:"ruleId"`
	Level          string `json:"level"` // "error" | "warning" | "info"
	Title          string `json:"title"`
	Detail         string `json:"detail"`
	StatementIndex int    `json:"statementIndex,omitempty"`
}

type TicketBatchAnalysis struct {
	Statements      []string        `json:"statements"`
	Findings        []ReviewFinding `json:"findings"`
	HasErrors       bool            `json:"hasErrors"`
	HasWarnings     bool            `json:"hasWarnings"`
	RequiresConfirm bool            `json:"requiresConfirm"`
}

type stmtSlice struct {
	tokens []Token
	text   string
}

// SplitAndReviewTicketSQL splits a multi-statement PostgreSQL DDL/DML batch at
// top-level semicolons (respecting comments, quotes, and $tag$ dollar strings)
// and enforces PGOne ticket safety policies:
//   - Errors (blocking): empty SQL, syntax/unclosed quotes, explicit transaction
//     control (BEGIN/START TRANSACTION/COMMIT/ROLLBACK/SAVEPOINT/RELEASE),
//     cluster database lifecycle (CREATE/DROP/ALTER DATABASE), plaintext role
//     passwords (PASSWORD '...'), non-transactional VACUUM/CLUSTER inside
//     single_tx, or CONCURRENTLY inside single_tx.
//   - Warnings (require explicit risk confirmation): DROP / TRUNCATE, UPDATE or
//     DELETE without a top-level WHERE clause, DDL/DML ticket kind mismatch,
//     ALTER TABLE ... ADD COLUMN ... NOT NULL without DEFAULT.
//   - Info: standard CREATE INDEX without CONCURRENTLY.
func SplitAndReviewTicketSQL(rawSQL, ticketKind, txMode string) TicketBatchAnalysis {
	if txMode == "" {
		txMode = "single_tx"
	}
	tokens, err := Tokenize(rawSQL)
	if err != nil {
		return TicketBatchAnalysis{
			Statements: []string{},
			Findings: []ReviewFinding{
				{
					RuleID: "pg.syntax.lexer-error",
					Level:  "error",
					Title:  "SQL syntax / quoting error",
					Detail: err.Error(),
				},
			},
			HasErrors: true,
		}
	}

	slices := splitStatementSlices(rawSQL, tokens)
	if len(slices) == 0 {
		return TicketBatchAnalysis{
			Statements: []string{},
			Findings: []ReviewFinding{
				{
					RuleID: "pg.statement.empty",
					Level:  "error",
					Title:  "No executable SQL statement found",
					Detail: "Enter at least one DDL or DML statement to execute.",
				},
			},
			HasErrors: true,
		}
	}

	if ContainsSensitiveCredential(rawSQL) {
		return TicketBatchAnalysis{
			Statements: []string{},
			Findings: []ReviewFinding{
				{
					RuleID: "pg.security.credential-in-sql",
					Level:  "error",
					Title:  "Credential-bearing SQL is blocked in tickets",
					Detail: "Use Roles & Grants to create roles or rotate passwords via SCRAM-SHA-256 so plaintext secrets never enter ticket history.",
				},
			},
			HasErrors: true,
		}
	}

	stmts := make([]string, 0, len(slices))
	findings := make([]ReviewFinding, 0)

	for idx, sl := range slices {
		stmtNo := idx + 1
		stmts = append(stmts, sl.text)
		toks := sl.tokens
		if len(toks) == 0 {
			continue
		}

		first := toks[0]
		firstWord := ""
		if first.Kind == TokenWord {
			firstWord = first.Value
		}
		secondWord := ""
		if len(toks) > 1 && toks[1].Kind == TokenWord {
			secondWord = toks[1].Value
		}

		// Rule 1: Explicit transaction control is prohibited
		if isTxControlStatement(toks) {
			findings = append(findings, ReviewFinding{
				RuleID:         "pg.statement.no-explicit-tx",
				Level:          "error",
				StatementIndex: stmtNo,
				Title:          fmt.Sprintf("Statement #%d: Explicit transaction control is prohibited", stmtNo),
				Detail:         "PGOne manages transaction boundaries automatically based on Transaction Mode. Remove BEGIN, START TRANSACTION, COMMIT, ROLLBACK, or SAVEPOINT.",
			})
			continue
		}

		// Rule 1b: Session / role identity escape inside ticket SQL is prohibited
		if isSessionRoleEscapeStatement(toks) {
			findings = append(findings, ReviewFinding{
				RuleID:         "pg.security.no-inline-set-role",
				Level:          "error",
				StatementIndex: stmtNo,
				Title:          fmt.Sprintf("Statement #%d: Inline SET/RESET ROLE or SET SESSION AUTHORIZATION is prohibited", stmtNo),
				Detail:         "Select the desired PostgreSQL Execution role in the right-hand Rollout Configuration panel so PGOne enforces and audits the exact execution identity.",
			})
			continue
		}

		// Rule 2: Cluster-level CREATE/DROP/ALTER DATABASE belongs to Databases management
		if (firstWord == "CREATE" || firstWord == "DROP" || firstWord == "ALTER") && secondWord == "DATABASE" {
			findings = append(findings, ReviewFinding{
				RuleID:         "pg.cluster.no-database-ddl",
				Level:          "error",
				StatementIndex: stmtNo,
				Title:          fmt.Sprintf("Statement #%d: Cluster database lifecycle statement blocked", stmtNo),
				Detail:         "Use Databases -> Create database for cluster-level operations.",
			})
			continue
		}

		// Rule 3: Non-transactional maintenance statements (VACUUM / REINDEX CONCURRENTLY / CREATE|DROP INDEX CONCURRENTLY)
		if firstWord == "VACUUM" {
			findings = append(findings, ReviewFinding{
				RuleID:         "pg.statement.non-transactional",
				Level:          "error",
				StatementIndex: stmtNo,
				Title:          fmt.Sprintf("Statement #%d: VACUUM is not supported in change tickets", stmtNo),
				Detail:         "Tickets are scoped to DDL schema migrations and DML data changes.",
			})
			continue
		}

		if containsTopLevelWord(toks, "CONCURRENTLY") && txMode == "single_tx" {
			findings = append(findings, ReviewFinding{
				RuleID:         "pg.ddl.concurrently-requires-autocommit",
				Level:          "error",
				StatementIndex: stmtNo,
				Title:          fmt.Sprintf("Statement #%d: CONCURRENTLY cannot run inside a transaction block", stmtNo),
				Detail:         `PostgreSQL rejects CREATE/DROP/REINDEX CONCURRENTLY inside BEGIN...COMMIT. Switch Transaction Mode to "Autocommit per statement".`,
			})
		}

		// Rule 4: Category mismatch advisory
		isDDL := firstWord == "CREATE" || firstWord == "ALTER" || firstWord == "DROP" || firstWord == "TRUNCATE" || firstWord == "COMMENT" || firstWord == "REINDEX"
		isDML := firstWord == "INSERT" || firstWord == "UPDATE" || firstWord == "DELETE" || firstWord == "MERGE"
		if strings.EqualFold(ticketKind, "DML") && isDDL {
			findings = append(findings, ReviewFinding{
				RuleID:         "pg.ticket.kind-mismatch",
				Level:          "warning",
				StatementIndex: stmtNo,
				Title:          fmt.Sprintf("Statement #%d looks like DDL inside a DML ticket", stmtNo),
				Detail:         "Consider switching Change workflow to Schema Migration (DDL) so schema & index rules apply.",
			})
		} else if strings.EqualFold(ticketKind, "DDL") && isDML {
			findings = append(findings, ReviewFinding{
				RuleID:         "pg.ticket.kind-mismatch",
				Level:          "warning",
				StatementIndex: stmtNo,
				Title:          fmt.Sprintf("Statement #%d modifies row data inside a DDL ticket", stmtNo),
				Detail:         "Mixing DDL and DML in one migration holds table locks longer; split into a separate DML ticket if possible.",
			})
		}

		// Rule 5: Unscoped UPDATE / DELETE without top-level WHERE
		if (firstWord == "UPDATE" || firstWord == "DELETE") && !containsTopLevelWord(toks, "WHERE") {
			findings = append(findings, ReviewFinding{
				RuleID:         "pg.dml.require-where",
				Level:          "warning",
				StatementIndex: stmtNo,
				Title:          fmt.Sprintf("Statement #%d: %s without WHERE clause", stmtNo, firstWord),
				Detail:         "Will modify or delete every row in the target table. Explicit risk confirmation is required.",
			})
		}

		// Rule 6: Destructive DROP / TRUNCATE
		if firstWord == "TRUNCATE" || firstWord == "DROP" || (firstWord == "ALTER" && containsTopLevelWord(toks, "DROP")) {
			findings = append(findings, ReviewFinding{
				RuleID:         "pg.ddl.destructive-operation",
				Level:          "warning",
				StatementIndex: stmtNo,
				Title:          fmt.Sprintf("Statement #%d: Destructive DROP / TRUNCATE detected", stmtNo),
				Detail:         "Irreversible metadata or table data removal. Ensure Rollback SQL or a verified pgBackRest backup exists.",
			})
		}

		// Rule 7: Standard CREATE INDEX advisory
		if firstWord == "CREATE" && (secondWord == "INDEX" || (secondWord == "UNIQUE" && len(toks) > 2 && toks[2].Kind == TokenWord && toks[2].Value == "INDEX")) {
			if !containsTopLevelWord(toks, "CONCURRENTLY") {
				findings = append(findings, ReviewFinding{
					RuleID:         "pg.ddl.prefer-index-concurrently",
					Level:          "info",
					StatementIndex: stmtNo,
					Title:          fmt.Sprintf("Statement #%d: Standard CREATE INDEX blocks writes (SHARE lock)", stmtNo),
					Detail:         "On busy production tables, consider CREATE INDEX CONCURRENTLY with Autocommit transaction mode.",
				})
			}
		}

		// Rule 8: ALTER TABLE ... ADD [COLUMN] ... NOT NULL without DEFAULT
		if firstWord == "ALTER" && secondWord == "TABLE" &&
			containsTopLevelWord(toks, "ADD") &&
			containsWordSequence(toks, "NOT", "NULL") &&
			!containsTopLevelWord(toks, "DEFAULT") {
			findings = append(findings, ReviewFinding{
				RuleID:         "pg.ddl.not-null-without-default",
				Level:          "warning",
				StatementIndex: stmtNo,
				Title:          fmt.Sprintf("Statement #%d: ADD COLUMN NOT NULL without DEFAULT", stmtNo),
				Detail:         "Fails immediately if the target table already contains rows.",
			})
		}
	}

	hasErrors := false
	hasWarnings := false
	for _, f := range findings {
		if f.Level == "error" {
			hasErrors = true
		} else if f.Level == "warning" {
			hasWarnings = true
		}
	}

	return TicketBatchAnalysis{
		Statements:      stmts,
		Findings:        findings,
		HasErrors:       hasErrors,
		HasWarnings:     hasWarnings,
		RequiresConfirm: hasWarnings,
	}
}

func splitStatementSlices(rawSQL string, tokens []Token) []stmtSlice {
	var out []stmtSlice
	var cur []Token
	stmtStartOffset := 0

	for _, tok := range tokens {
		if tok.Kind == TokenSemicolon {
			if len(cur) > 0 {
				start := cur[0].Pos
				if stmtStartOffset > start {
					start = stmtStartOffset
				}
				text := strings.TrimSpace(rawSQL[cur[0].Pos:tok.Pos])
				if text != "" {
					out = append(out, stmtSlice{tokens: cur, text: text})
				}
				cur = nil
			}
			stmtStartOffset = tok.Pos + 1
			continue
		}
		cur = append(cur, tok)
	}
	if len(cur) > 0 {
		text := strings.TrimSpace(rawSQL[cur[0].Pos:])
		for strings.HasSuffix(text, ";") {
			text = strings.TrimSpace(strings.TrimSuffix(text, ";"))
		}
		if text != "" {
			out = append(out, stmtSlice{tokens: cur, text: text})
		}
	}
	_ = stmtStartOffset
	return out
}

func isTxControlStatement(toks []Token) bool {
	if len(toks) == 0 || toks[0].Kind != TokenWord {
		return false
	}
	switch toks[0].Value {
	case "BEGIN", "COMMIT", "ROLLBACK", "END", "ABORT", "SAVEPOINT", "RELEASE":
		return true
	case "START":
		if len(toks) > 1 && toks[1].Kind == TokenWord && toks[1].Value == "TRANSACTION" {
			return true
		}
	case "SET":
		if len(toks) > 1 && toks[1].Kind == TokenWord && toks[1].Value == "TRANSACTION" {
			return true
		}
	}
	return false
}

func isSessionRoleEscapeStatement(toks []Token) bool {
	return isSessionRoleEscapeDepth(toks, 0)
}

func isSessionRoleEscapeDepth(toks []Token, depth int) bool {
	if len(toks) == 0 || depth > 3 {
		return false
	}

	// 1. Scan entire statement for set_config('role' | 'session_authorization' | <dynamic>, ...)
	for i := 0; i < len(toks); i++ {
		if fn, ok := identUpper(toks[i]); ok && fn == "SET_CONFIG" && i+1 < len(toks) && toks[i+1].Kind == TokenLParen {
			if i+3 >= len(toks) || toks[i+3].Kind != TokenSymbol || toks[i+3].Value != "," {
				// Dynamic GUC name expression (e.g. set_config('ro'||'le', ...)) cannot be proven safe
				return true
			}
			gucStr, isConstStr := unquoteStringLiteral(toks[i+2])
			if !isConstStr {
				return true
			}
			gucNorm := strings.ToUpper(strings.TrimSpace(gucStr))
			if gucNorm == "ROLE" || gucNorm == "SESSION_AUTHORIZATION" {
				return true
			}
		}
	}

	if toks[0].Kind != TokenWord {
		return false
	}
	switch toks[0].Value {
	case "SET":
		idx := 1
		if idx < len(toks) && toks[idx].Kind == TokenWord && (toks[idx].Value == "LOCAL" || toks[idx].Value == "SESSION") {
			if idx+1 < len(toks) {
				if nextIdent, ok := identUpper(toks[idx+1]); ok && nextIdent == "AUTHORIZATION" {
					return true
				}
			}
			idx++
		}
		if idx < len(toks) {
			if gucIdent, ok := identUpper(toks[idx]); ok && (gucIdent == "ROLE" || gucIdent == "SESSION_AUTHORIZATION") {
				return true
			}
		}
	case "RESET":
		if len(toks) > 1 {
			if gucIdent, ok := identUpper(toks[1]); ok {
				if gucIdent == "ROLE" || gucIdent == "ALL" || gucIdent == "SESSION_AUTHORIZATION" {
					return true
				}
				if gucIdent == "SESSION" && len(toks) > 2 {
					if authIdent, ok2 := identUpper(toks[2]); ok2 && authIdent == "AUTHORIZATION" {
						return true
					}
				}
			}
		}
	case "DISCARD":
		return true
	case "DO", "EXECUTE":
		// Inspect PL/pgSQL / dynamic SQL string bodies for inline SET/RESET ROLE, SESSION AUTHORIZATION, or set_config('role', ...)
		for _, t := range toks[1:] {
			if body, ok := unquoteStringLiteral(t); ok {
				if plpgsqlBodyEscapesRole(body, depth+1) {
					return true
				}
			}
		}
	}
	return false
}

func plpgsqlBodyEscapesRole(body string, depth int) bool {
	if depth > 3 {
		return false
	}
	innerToks, err := Tokenize(body)
	if err != nil {
		lower := strings.ToLower(body)
		return strings.Contains(lower, "role") || strings.Contains(lower, "authorization") || strings.Contains(lower, "set_config") || strings.Contains(lower, "discard")
	}
	// Split on semicolons and also strip PL/pgSQL block headers (DECLARE / BEGIN / EXCEPTION / THEN / LOOP)
	var cur []Token
	checkChunk := func(chunk []Token) bool {
		for len(chunk) > 0 && chunk[0].Kind == TokenWord {
			switch chunk[0].Value {
			case "DECLARE", "BEGIN", "THEN", "ELSE", "LOOP":
				chunk = chunk[1:]
				continue
			}
			break
		}
		return isSessionRoleEscapeDepth(chunk, depth)
	}
	for _, tok := range innerToks {
		if tok.Kind == TokenSemicolon {
			if checkChunk(cur) {
				return true
			}
			cur = nil
			continue
		}
		cur = append(cur, tok)
	}
	return checkChunk(cur)
}

func containsTopLevelWord(toks []Token, word string) bool {
	depth := 0
	for _, t := range toks {
		switch t.Kind {
		case TokenLParen:
			depth++
		case TokenRParen:
			if depth > 0 {
				depth--
			}
		case TokenWord:
			if depth == 0 && t.Value == word {
				return true
			}
		}
	}
	return false
}

func containsWordSequence(toks []Token, w1, w2 string) bool {
	for i := 0; i+1 < len(toks); i++ {
		if toks[i].Kind == TokenWord && toks[i].Value == w1 &&
			toks[i+1].Kind == TokenWord && toks[i+1].Value == w2 {
			return true
		}
	}
	return false
}
