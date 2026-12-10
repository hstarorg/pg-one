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
	first := stmt[0]
	if first.Kind != TokenWord {
		return ValidationResult{
			Allowed:       false,
			RejectCode:    "read_only_violation",
			RejectMessage: "Rejected by read-only SQL guard: SQL workbench only runs SELECT or WITH … SELECT statements. Carry DDL/DML changes into a Ticket.",
		}
	}

	switch first.Value {
	case "SELECT", "VALUES", "TABLE":
	case "WITH":
		if code, msg := checkWithCTE(stmt); code != "" {
			return ValidationResult{
				Allowed:       false,
				RejectCode:    code,
				RejectMessage: msg,
			}
		}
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
// role passwords (e.g. PASSWORD '...' or ENCRYPTED PASSWORD), so query_history
// never persists plaintext credentials.
func ContainsSensitiveCredential(rawSQL string) bool {
	tokens, err := Tokenize(rawSQL)
	if err != nil {
		lower := strings.ToLower(rawSQL)
		return strings.Contains(lower, "password")
	}
	for i := 0; i < len(tokens); i++ {
		if tokens[i].Kind == TokenWord && tokens[i].Value == "PASSWORD" {
			// CREATE/ALTER ROLE ... PASSWORD '...' or \password
			if i+1 < len(tokens) && (tokens[i+1].Kind == TokenString || (tokens[i+1].Kind == TokenWord && tokens[i+1].Value == "NULL")) {
				return true
			}
		}
	}
	return false
}

func checkWithCTE(stmt []Token) (string, string) {
	// Walk CTE definitions:
	// WITH [RECURSIVE] name [(cols)] AS [[NOT] MATERIALIZED] ( cte_body )
	//                  [SEARCH ...] [CYCLE ...] [, name [(cols)] AS (...) ...]
	// main_query
	depth := 0
	expectCTEBody := false
	afterCTEBody := false
	sawMainQuery := false

	for i := 1; i < len(stmt); i++ {
		tok := stmt[i]

		if depth == 0 && tok.Kind == TokenWord && tok.Value == "AS" {
			// Top-level AS inside WITH header introduces the CTE body `AS [[NOT] MATERIALIZED] (`
			expectCTEBody = true
			afterCTEBody = false
			continue
		}

		if tok.Kind == TokenLParen {
			if depth == 0 && expectCTEBody {
				// Entering a CTE body `AS (`: inspect the leading keyword of the CTE query
				if i+1 < len(stmt) && stmt[i+1].Kind == TokenWord && isWriteKeyword(stmt[i+1].Value) {
					return "writable_cte_blocked", fmt.Sprintf(
						"Rejected by read-only SQL guard: data-modifying CTE (%s inside WITH) is blocked in read-only workbench. Carry changes into a Ticket.",
						stmt[i+1].Value,
					)
				}
			}
			depth++
			continue
		}

		if tok.Kind == TokenRParen {
			if depth > 0 {
				depth--
				if depth == 0 && expectCTEBody {
					expectCTEBody = false
					afterCTEBody = true
				}
			}
			continue
		}

		if depth == 0 && afterCTEBody {
			if tok.Kind == TokenSymbol && tok.Value == "," {
				// Next CTE definition begins
				afterCTEBody = false
				continue
			}
			if tok.Kind == TokenWord {
				// Optional PostgreSQL 14+ SEARCH / CYCLE clauses on a recursive CTE before `,` or main query
				if tok.Value == "SEARCH" || tok.Value == "CYCLE" {
					afterCTEBody = false
					continue
				}
				sawMainQuery = true
				switch tok.Value {
				case "SELECT", "VALUES", "TABLE":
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

	for i := 0; i < len(stmt); i++ {
		tok := stmt[i]
		switch tok.Kind {
		case TokenLParen:
			depth++
			continue
		case TokenRParen:
			if depth > 0 {
				depth--
			}
			continue
		}

		if tok.Kind != TokenWord {
			continue
		}

		if depth == 0 && tok.Value == "FROM" {
			sawTopFrom = true
		}

		// Block SELECT ... INTO <new_table> (top-level INTO before FROM or anywhere at top-level SELECT)
		if depth == 0 && tok.Value == "INTO" && !sawTopFrom {
			return "select_into_blocked", "Rejected by read-only SQL guard: SELECT … INTO creates a new table and is blocked in read-only workbench."
		}

		// Block any write / DDL / session / tx keyword anywhere in subqueries or CTEs
		if isStrictlyForbiddenAnywhere(tok.Value) {
			return "read_only_violation", fmt.Sprintf(
				"Rejected by read-only SQL guard: %s is not allowed in read-only queries.",
				tok.Value,
			)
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

		// Block volatile sequence / admin functions commonly abused in SELECT
		if (tok.Value == "NEXTVAL" || tok.Value == "SETVAL" ||
			tok.Value == "PG_TERMINATE_BACKEND" || tok.Value == "PG_CANCEL_BACKEND" ||
			tok.Value == "PG_RELOAD_CONF" || tok.Value == "PG_ROTATE_LOGFILE" ||
			tok.Value == "LO_IMPORT" || tok.Value == "LO_EXPORT" || tok.Value == "LO_UNLINK") &&
			i+1 < len(stmt) && stmt[i+1].Kind == TokenLParen {
			return "volatile_function_blocked", fmt.Sprintf(
				"Rejected by read-only SQL guard: side-effecting function %s() is blocked in read-only workbench.",
				strings.ToLower(tok.Value),
			)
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

func isStrictlyForbiddenAnywhere(kw string) bool {
	switch kw {
	case "INSERT", "DELETE", "MERGE", "ALTER", "DROP", "TRUNCATE",
		"GRANT", "REVOKE", "COPY", "CALL", "DO", "VACUUM", "REINDEX",
		"BEGIN", "COMMIT", "ROLLBACK", "SAVEPOINT", "RELEASE",
		"PREPARE", "EXECUTE", "DEALLOCATE", "LISTEN", "NOTIFY", "UNLISTEN", "DISCARD":
		return true
	default:
		return false
	}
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
