package sqlguard

import (
	"fmt"
	"strings"
	"unicode"
)

type TokenKind int

const (
	TokenWord TokenKind = iota + 1
	TokenQuotedIdent
	TokenString
	TokenNumber
	TokenLParen
	TokenRParen
	TokenSemicolon
	TokenSymbol
)

type Token struct {
	Kind  TokenKind
	Value string // raw or uppercased for TokenWord
	Pos   int
}

type ValidationResult struct {
	Allowed       bool
	CleanedSQL    string
	RejectCode    string
	RejectMessage string
}

// ValidateReadOnlySelect verifies that rawSQL contains exactly one non-empty
// read-only query statement (SELECT / VALUES / TABLE / read-only WITH ... SELECT),
// rejecting multi-statement batches, DDL/DML/session/tx control, writable CTEs,
// row-locking clauses (FOR UPDATE/SHARE/NO KEY UPDATE/KEY SHARE), SELECT INTO,
// and credential-bearing statements.
func ValidateReadOnlySelect(rawSQL string) ValidationResult {
	tokens, err := Tokenize(rawSQL)
	if err != nil {
		return ValidationResult{
			Allowed:       false,
			RejectCode:    "syntax_error",
			RejectMessage: err.Error(),
		}
	}

	// Split by top-level semicolons (and check no inner trailing statements)
	var statements [][]Token
	var cur []Token
	for _, tok := range tokens {
		if tok.Kind == TokenSemicolon {
			if len(cur) > 0 {
				statements = append(statements, cur)
				cur = nil
			}
			continue
		}
		cur = append(cur, tok)
	}
	if len(cur) > 0 {
		statements = append(statements, cur)
	}

	if len(statements) == 0 {
		return ValidationResult{
			Allowed:       false,
			RejectCode:    "empty_query",
			RejectMessage: "Enter a read-only SELECT query to execute.",
		}
	}
	if len(statements) > 1 {
		return ValidationResult{
			Allowed:       false,
			RejectCode:    "multiple_statements",
			RejectMessage: "SQL workbench executes a single read-only SELECT / WITH … SELECT statement per run.",
		}
	}

	stmt := statements[0]
	leadIdx := 0
	for leadIdx < len(stmt) && stmt[leadIdx].Kind == TokenLParen {
		leadIdx++
	}
	if leadIdx >= len(stmt) || stmt[leadIdx].Kind != TokenWord {
		return ValidationResult{
			Allowed:       false,
			RejectCode:    "read_only_violation",
			RejectMessage: "Rejected by read-only SQL guard: SQL workbench only runs SELECT or WITH … SELECT statements. Carry DDL/DML changes into a Ticket.",
		}
	}

	first := stmt[leadIdx]
	switch first.Value {
	case "SELECT", "VALUES", "TABLE", "WITH":
	default:
		return ValidationResult{
			Allowed:    false,
			RejectCode: "read_only_violation",
			RejectMessage: fmt.Sprintf(
				"Rejected by read-only SQL guard: %s statements are blocked in the read-only workbench. Carry DDL/DML changes into an audited Ticket.",
				first.Value,
			),
		}
	}

	for i := 0; i < len(stmt); i++ {
		if stmt[i].Kind == TokenWord && stmt[i].Value == "WITH" {
			// Ignore `TIMESTAMP WITH TIME ZONE` / `TIME WITH TIME ZONE` type expressions
			if i > 0 && stmt[i-1].Kind == TokenWord && (stmt[i-1].Value == "TIMESTAMP" || stmt[i-1].Value == "TIME") {
				continue
			}
			// Ignore `WITH ORDINALITY` in FROM function() WITH ORDINALITY
			if i+1 < len(stmt) && stmt[i+1].Kind == TokenWord && stmt[i+1].Value == "ORDINALITY" {
				continue
			}
			if code, msg := checkWithCTEAt(stmt, i); code != "" {
				return ValidationResult{
					Allowed:       false,
					RejectCode:    code,
					RejectMessage: msg,
				}
			}
		}
	}

	if code, msg := checkForbiddenConstructs(stmt); code != "" {
		return ValidationResult{
			Allowed:       false,
			RejectCode:    code,
			RejectMessage: msg,
		}
	}

	// Trim trailing semicolons / whitespace for clean execution
	cleaned := strings.TrimSpace(rawSQL)
	for strings.HasSuffix(cleaned, ";") {
		cleaned = strings.TrimSpace(strings.TrimSuffix(cleaned, ";"))
	}

	return ValidationResult{
		Allowed:    true,
		CleanedSQL: cleaned,
	}
}

// ContainsSensitiveCredential returns true if a statement appears to set or embed
// role or foreign-server passwords (e.g. PASSWORD '...' or OPTIONS ("password" '...')),
// including inside DO $$ ... $$ blocks, so query_history and tickets never persist plaintext secrets.
func ContainsSensitiveCredential(rawSQL string) bool {
	tokens, err := Tokenize(rawSQL)
	if err != nil {
		lower := strings.ToLower(rawSQL)
		return strings.Contains(lower, "password")
	}
	return tokensContainSensitiveCredential(tokens, 0)
}

func tokensContainSensitiveCredential(tokens []Token, depth int) bool {
	if depth > 3 {
		return false
	}
	for i := 0; i < len(tokens); i++ {
		if ident, ok := identUpper(tokens[i]); ok && ident == "PASSWORD" {
			if i+1 < len(tokens) && (tokens[i+1].Kind == TokenString || (tokens[i+1].Kind == TokenWord && tokens[i+1].Value == "NULL")) {
				return true
			}
		}
		if tokens[i].Kind == TokenString && depth < 2 {
			if inner, ok := unquoteStringLiteral(tokens[i]); ok && strings.Contains(strings.ToLower(inner), "password") {
				// Only inspect string bodies of DO / EXECUTE dynamic SQL statements so literal text data isn't falsely rejected.
				if i > 0 && hasPrecedingDynamicExecKeyword(tokens[:i]) {
					innerToks, lErr := Tokenize(inner)
					if lErr != nil || tokensContainSensitiveCredential(innerToks, depth+1) {
						return true
					}
				}
			}
		}
	}
	return false
}

func hasPrecedingDynamicExecKeyword(prefix []Token) bool {
	for j := len(prefix) - 1; j >= 0; j-- {
		if prefix[j].Kind == TokenSemicolon {
			break
		}
		if prefix[j].Kind == TokenWord && (prefix[j].Value == "DO" || prefix[j].Value == "EXECUTE") {
			return true
		}
	}
	return false
}

func checkWithCTEAt(stmt []Token, withIdx int) (string, string) {
	// Walk CTE definitions starting at stmt[withIdx] == "WITH":
	// WITH [RECURSIVE] name [(cols)] AS [[NOT] MATERIALIZED] ( cte_body )
	//                  [SEARCH ...] [CYCLE ...] [, name [(cols)] AS (...) ...]
	// main_query
	depth := 0
	expectCTEBody := false
	afterCTEBody := false
	inSearchOrCycle := false
	sawMainQuery := false

	for i := withIdx + 1; i < len(stmt); i++ {
		tok := stmt[i]

		if depth == 0 && !afterCTEBody && tok.Kind == TokenWord && tok.Value == "AS" {
			expectCTEBody = true
			inSearchOrCycle = false
			continue
		}

		if tok.Kind == TokenLParen {
			if depth == 0 && expectCTEBody {
				// Entering a CTE body `AS (` (possibly wrapped in extra parens `AS ((...))`)
				j := i + 1
				for j < len(stmt) && stmt[j].Kind == TokenLParen {
					j++
				}
				if j >= len(stmt) || stmt[j].Kind != TokenWord {
					return "syntax_error", "Invalid CTE definition inside WITH clause."
				}
				lead := stmt[j].Value
				if isWriteKeyword(lead) {
					return "writable_cte_blocked", fmt.Sprintf(
						"Rejected by read-only SQL guard: data-modifying CTE (%s inside WITH) is blocked in read-only workbench. Carry changes into a Ticket.",
						lead,
					)
				}
				switch lead {
				case "SELECT", "VALUES", "TABLE", "WITH":
				default:
					return "read_only_violation", fmt.Sprintf(
						"Rejected by read-only SQL guard: %s inside WITH is blocked in read-only workbench.",
						lead,
					)
				}
			} else if depth == 0 && afterCTEBody && !inSearchOrCycle {
				// Main query starts with parenthesized `(SELECT ...)`
				j := i + 1
				for j < len(stmt) && stmt[j].Kind == TokenLParen {
					j++
				}
				if j < len(stmt) && stmt[j].Kind == TokenWord {
					switch stmt[j].Value {
					case "SELECT", "VALUES", "TABLE", "WITH":
						return "", ""
					default:
						return "read_only_violation", fmt.Sprintf(
							"Rejected by read-only SQL guard: WITH … %s is blocked in read-only workbench. Carry DDL/DML changes into a Ticket.",
							stmt[j].Value,
						)
					}
				}
			}
			depth++
			continue
		}

		if tok.Kind == TokenRParen {
			if depth == 0 {
				// Exited enclosing subquery before seeing main query
				break
			}
			depth--
			if depth == 0 && expectCTEBody {
				expectCTEBody = false
				afterCTEBody = true
				inSearchOrCycle = false
			}
			continue
		}

		if depth == 0 && afterCTEBody {
			if tok.Kind == TokenSymbol && tok.Value == "," {
				afterCTEBody = false
				inSearchOrCycle = false
				continue
			}
			if tok.Kind == TokenWord {
				if tok.Value == "SEARCH" || tok.Value == "CYCLE" {
					inSearchOrCycle = true
					continue
				}
				if inSearchOrCycle {
					if tok.Value != "SELECT" && tok.Value != "VALUES" && tok.Value != "TABLE" && tok.Value != "WITH" && !isWriteKeyword(tok.Value) {
						continue
					}
					inSearchOrCycle = false
				}
				sawMainQuery = true
				switch tok.Value {
				case "SELECT", "VALUES", "TABLE", "WITH":
					return "", ""
				default:
					return "read_only_violation", fmt.Sprintf(
						"Rejected by read-only SQL guard: WITH … %s is blocked in read-only workbench. Carry DDL/DML changes into a Ticket.",
						tok.Value,
					)
				}
			}
		}
	}

	if !sawMainQuery {
		return "syntax_error", "Incomplete WITH query: expected a trailing SELECT statement."
	}
	return "", ""
}

func checkForbiddenConstructs(stmt []Token) (string, string) {
	depth := 0
	sawTopFrom := false
	// Ignore leading outer parens for top-level SELECT ... INTO detection
	topDepth := 0
	if len(stmt) > 0 && stmt[0].Kind == TokenLParen {
		for topDepth < len(stmt) && stmt[topDepth].Kind == TokenLParen {
			topDepth++
		}
	}

	for i := 0; i < len(stmt); i++ {
		tok := stmt[i]
		switch tok.Kind {
		case TokenLParen:
			depth++
			// Guard against raw parenthesized DML sub-statements such as `(INSERT INTO ...)` or `(UPDATE t SET ...)`
			if code, msg := checkSubqueryDMLHead(stmt, i+1); code != "" {
				return code, msg
			}
			continue
		case TokenRParen:
			if depth > 0 {
				depth--
			}
			if depth < topDepth {
				topDepth = depth
			}
			continue
		}

		// Block side-effecting, signaling, locking, and filesystem functions (unquoted OR double-quoted!)
		if fnName, ok := identUpper(tok); ok && isBlockedReadOnlyFunction(fnName) {
			if i+1 < len(stmt) && stmt[i+1].Kind == TokenLParen {
				// Confirm it is not `FROM table_name (col_alias)` by checking preceding token isn't FROM/JOIN/AS
				prevWord := ""
				if i > 0 && stmt[i-1].Kind == TokenWord {
					prevWord = stmt[i-1].Value
				}
				if prevWord != "AS" {
					return "volatile_function_blocked", fmt.Sprintf(
						"Rejected by read-only SQL guard: side-effecting function %s() is blocked in read-only workbench.",
						strings.ToLower(fnName),
					)
				}
			}
		}

		if tok.Kind != TokenWord {
			continue
		}

		if depth == topDepth && (tok.Value == "UNION" || tok.Value == "INTERSECT" || tok.Value == "EXCEPT") {
			sawTopFrom = false
		}
		if depth == topDepth && tok.Value == "FROM" {
			sawTopFrom = true
		}

		// Block SELECT ... INTO <new_table> (top-level INTO before FROM)
		if depth == topDepth && tok.Value == "INTO" && !sawTopFrom {
			return "select_into_blocked", "Rejected by read-only SQL guard: SELECT … INTO creates a new table and is blocked in read-only workbench."
		}

		// Block row-level locking clauses: FOR UPDATE | FOR NO KEY UPDATE | FOR SHARE | FOR KEY SHARE
		// Note: ignore `SUBSTRING(x FROM a FOR b)` where token after FOR is an expression, not UPDATE/SHARE/NO/KEY.
		if tok.Value == "FOR" && i+1 < len(stmt) && stmt[i+1].Kind == TokenWord {
			next := stmt[i+1].Value
			if next == "UPDATE" || next == "SHARE" {
				return "locking_clause_blocked", fmt.Sprintf(
					"Rejected by read-only SQL guard: row-locking clause FOR %s is blocked in read-only workbench.",
					next,
				)
			}
			if next == "NO" && i+3 < len(stmt) &&
				stmt[i+2].Kind == TokenWord && stmt[i+2].Value == "KEY" &&
				stmt[i+3].Kind == TokenWord && stmt[i+3].Value == "UPDATE" {
				return "locking_clause_blocked", "Rejected by read-only SQL guard: row-locking clause FOR NO KEY UPDATE is blocked in read-only workbench."
			}
			if next == "KEY" && i+2 < len(stmt) &&
				stmt[i+2].Kind == TokenWord && stmt[i+2].Value == "SHARE" {
				return "locking_clause_blocked", "Rejected by read-only SQL guard: row-locking clause FOR KEY SHARE is blocked in read-only workbench."
			}
		}
	}

	return "", ""
}

func checkSubqueryDMLHead(stmt []Token, idx int) (string, string) {
	for idx < len(stmt) && stmt[idx].Kind == TokenLParen {
		idx++
	}
	if idx+1 >= len(stmt) || stmt[idx].Kind != TokenWord {
		return "", ""
	}
	w1 := stmt[idx].Value
	next := stmt[idx+1]
	switch w1 {
	case "INSERT", "MERGE":
		if next.Kind == TokenWord && next.Value == "INTO" {
			return "read_only_violation", fmt.Sprintf("Rejected by read-only SQL guard: %s is not allowed in read-only queries.", w1)
		}
	case "DELETE":
		if next.Kind == TokenWord && (next.Value == "FROM" || next.Value == "ONLY") {
			return "read_only_violation", "Rejected by read-only SQL guard: DELETE is not allowed in read-only queries."
		}
	case "UPDATE":
		if _, isIdent := identUpper(next); isIdent {
			// Scan ahead inside this paren level for `SET` before `)`
			d := 0
			for k := idx + 2; k < len(stmt); k++ {
				if stmt[k].Kind == TokenLParen {
					d++
				} else if stmt[k].Kind == TokenRParen {
					if d == 0 {
						break
					}
					d--
				} else if d == 0 && stmt[k].Kind == TokenWord && stmt[k].Value == "SET" {
					return "read_only_violation", "Rejected by read-only SQL guard: UPDATE is not allowed in read-only queries."
				}
			}
		}
	}
	return "", ""
}

func isWriteKeyword(kw string) bool {
	switch kw {
	case "INSERT", "UPDATE", "DELETE", "MERGE", "CREATE", "ALTER", "DROP", "TRUNCATE",
		"GRANT", "REVOKE", "COPY", "CALL", "DO", "VACUUM", "ANALYZE", "REINDEX", "CLUSTER",
		"REFRESH", "LOCK", "SECURITY", "COMMENT":
		return true
	default:
		return false
	}
}

func isBlockedReadOnlyFunction(upperName string) bool {
	switch upperName {
	case "NEXTVAL", "SETVAL", "SET_CONFIG", "PG_NOTIFY",
		"PG_TERMINATE_BACKEND", "PG_CANCEL_BACKEND", "PG_RELOAD_CONF", "PG_ROTATE_LOGFILE", "PG_PROMOTE",
		"PG_LOG_BACKEND_MEMORY_CONTEXTS", "PG_EXPORT_SNAPSHOT",
		"PG_ADVISORY_LOCK", "PG_ADVISORY_LOCK_SHARED",
		"PG_ADVISORY_XACT_LOCK", "PG_ADVISORY_XACT_LOCK_SHARED",
		"PG_TRY_ADVISORY_LOCK", "PG_TRY_ADVISORY_LOCK_SHARED",
		"PG_TRY_ADVISORY_XACT_LOCK", "PG_TRY_ADVISORY_XACT_LOCK_SHARED",
		"PG_ADVISORY_UNLOCK", "PG_ADVISORY_UNLOCK_SHARED", "PG_ADVISORY_UNLOCK_ALL",
		"LO_IMPORT", "LO_EXPORT", "LO_UNLINK", "LO_CREATE", "LO_CREAT", "LO_FROM_BYTEA", "LO_PUT",
		"PG_READ_FILE", "PG_READ_BINARY_FILE", "PG_STAT_FILE",
		"PG_LS_DIR", "PG_LS_LOGDIR", "PG_LS_WALDIR", "PG_LS_TMPDIR", "PG_LS_ARCHIVE_STATUSDIR",
		"PG_SWITCH_WAL", "PG_CREATE_RESTORE_POINT", "PG_BACKUP_START", "PG_BACKUP_STOP",
		"PG_START_BACKUP", "PG_STOP_BACKUP",
		"PG_CREATE_LOGICAL_REPLICATION_SLOT", "PG_CREATE_PHYSICAL_REPLICATION_SLOT", "PG_DROP_REPLICATION_SLOT",
		"PG_REPLICATION_ORIGIN_CREATE", "PG_REPLICATION_ORIGIN_DROP",
		"DBLINK", "DBLINK_EXEC", "DBLINK_CONNECT", "DBLINK_CONNECT_U":
		return true
	default:
		return false
	}
}

func identUpper(tok Token) (string, bool) {
	switch tok.Kind {
	case TokenWord:
		return tok.Value, true
	case TokenQuotedIdent:
		if len(tok.Value) >= 2 && tok.Value[0] == '"' && tok.Value[len(tok.Value)-1] == '"' {
			inner := strings.ReplaceAll(tok.Value[1:len(tok.Value)-1], `""`, `"`)
			return strings.ToUpper(inner), true
		}
	}
	return "", false
}

func unquoteStringLiteral(tok Token) (string, bool) {
	if tok.Kind != TokenString || len(tok.Value) < 2 {
		return "", false
	}
	raw := tok.Value
	if (raw[0] == 'E' || raw[0] == 'e') && len(raw) >= 3 && raw[1] == '\'' && raw[len(raw)-1] == '\'' {
		body := raw[2 : len(raw)-1]
		body = strings.ReplaceAll(body, `''`, `'`)
		body = strings.ReplaceAll(body, `\'`, `'`)
		return body, true
	}
	if raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		return strings.ReplaceAll(raw[1:len(raw)-1], `''`, `'`), true
	}
	if raw[0] == '$' {
		if tag, ok := matchDollarTag(raw); ok && len(raw) >= 2*len(tag) && strings.HasSuffix(raw, tag) {
			return raw[len(tag) : len(raw)-len(tag)], true
		}
	}
	return "", false
}

// Tokenize lexes PostgreSQL SQL handling `--` line comments, nested `/* ... */`
// block comments, single-quoted strings (`''` and `E'\''`), double-quoted
// identifiers (`""`), and `$tag$...$tag$` dollar-quoted strings.
func Tokenize(sql string) ([]Token, error) {
	var tokens []Token
	n := len(sql)
	i := 0

	for i < n {
		ch := sql[i]

		// Whitespace
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' || ch == '\f' {
			i++
			continue
		}

		// Line comment --
		if ch == '-' && i+1 < n && sql[i+1] == '-' {
			i += 2
			for i < n && sql[i] != '\n' {
				i++
			}
			continue
		}

		// Nested block comment /* ... */
		if ch == '/' && i+1 < n && sql[i+1] == '*' {
			depth := 1
			i += 2
			for i < n && depth > 0 {
				if sql[i] == '/' && i+1 < n && sql[i+1] == '*' {
					depth++
					i += 2
				} else if sql[i] == '*' && i+1 < n && sql[i+1] == '/' {
					depth--
					i += 2
				} else {
					i++
				}
			}
			if depth > 0 {
				return nil, fmt.Errorf("unterminated /* block comment")
			}
			continue
		}

		// Escape string E'...' or e'...'
		if (ch == 'E' || ch == 'e') && i+1 < n && sql[i+1] == '\'' {
			start := i
			i += 2
			closed := false
			for i < n {
				if sql[i] == '\\' {
					i += 2
					continue
				}
				if sql[i] == '\'' {
					if i+1 < n && sql[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated escape string literal")
			}
			tokens = append(tokens, Token{Kind: TokenString, Value: sql[start:i], Pos: start})
			continue
		}

		// Standard single-quoted string '...'
		if ch == '\'' {
			start := i
			i++
			closed := false
			for i < n {
				if sql[i] == '\'' {
					if i+1 < n && sql[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated string literal")
			}
			tokens = append(tokens, Token{Kind: TokenString, Value: sql[start:i], Pos: start})
			continue
		}

		// Double-quoted identifier "..."
		if ch == '"' {
			start := i
			i++
			closed := false
			for i < n {
				if sql[i] == '"' {
					if i+1 < n && sql[i+1] == '"' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated quoted identifier")
			}
			tokens = append(tokens, Token{Kind: TokenQuotedIdent, Value: sql[start:i], Pos: start})
			continue
		}

		// Dollar-quoted string $tag$...$tag$ or positional param $1
		if ch == '$' {
			if i+1 < n && sql[i+1] >= '0' && sql[i+1] <= '9' {
				start := i
				i++
				for i < n && sql[i] >= '0' && sql[i] <= '9' {
					i++
				}
				tokens = append(tokens, Token{Kind: TokenSymbol, Value: sql[start:i], Pos: start})
				continue
			}
			if tag, ok := matchDollarTag(sql[i:]); ok {
				start := i
				i += len(tag)
				endIdx := strings.Index(sql[i:], tag)
				if endIdx < 0 {
					return nil, fmt.Errorf("unterminated dollar-quoted string %s", tag)
				}
				i += endIdx + len(tag)
				tokens = append(tokens, Token{Kind: TokenString, Value: sql[start:i], Pos: start})
				continue
			}
		}

		switch ch {
		case '(':
			tokens = append(tokens, Token{Kind: TokenLParen, Value: "(", Pos: i})
			i++
			continue
		case ')':
			tokens = append(tokens, Token{Kind: TokenRParen, Value: ")", Pos: i})
			i++
			continue
		case ';':
			tokens = append(tokens, Token{Kind: TokenSemicolon, Value: ";", Pos: i})
			i++
			continue
		}

		// Numeric literal
		if ch >= '0' && ch <= '9' {
			start := i
			for i < n && ((sql[i] >= '0' && sql[i] <= '9') || sql[i] == '.') {
				i++
			}
			tokens = append(tokens, Token{Kind: TokenNumber, Value: sql[start:i], Pos: start})
			continue
		}

		// Identifier / Keyword
		if isIdentStart(ch) {
			start := i
			i++
			for i < n && isIdentCont(sql[i]) {
				i++
			}
			tokens = append(tokens, Token{
				Kind:  TokenWord,
				Value: strings.ToUpper(sql[start:i]),
				Pos:   start,
			})
			continue
		}

		// Other operator / punctuation
		tokens = append(tokens, Token{Kind: TokenSymbol, Value: sql[i : i+1], Pos: i})
		i++
	}

	return tokens, nil
}

func matchDollarTag(s string) (string, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", false
	}
	if s[1] == '$' {
		return "$$", true
	}
	if !isIdentStart(s[1]) {
		return "", false
	}
	for j := 2; j < len(s); j++ {
		if s[j] == '$' {
			return s[:j+1], true
		}
		if !isIdentCont(s[j]) {
			return "", false
		}
	}
	return "", false
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b >= 0x80
}

func isIdentCont(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9') || b == '$' || unicode.IsLetter(rune(b))
}
