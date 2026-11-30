package main

import (
	"regexp"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	ast "github.com/rqlite/sql"
	pgquery "github.com/wasilibs/go-pgquery"
)

type pgDialect struct{}

func (pgDialect) dqString() bool        { return false }
func (pgDialect) dedupDerived() bool    { return false }
func (pgDialect) insertWords() []string { return []string{"INTO"} }
func (pgDialect) statements() []string {
	return []string{"SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "CREATE", "ALTER", "DROP", "TRUNCATE", "BEGIN", "COMMIT", "ROLLBACK", "EXPLAIN", "SHOW", "SET", "VALUES"}
}
func (pgDialect) functions() []string {
	return append([]string{"NOW", "TO_CHAR", "DATE_TRUNC", "STRING_AGG", "ARRAY_AGG", "JSONB_BUILD_OBJECT", "CONCAT", "ROUND"}, commonFunctions...)
}

// plainIdent accepts lowercase ASCII names that are not reserved words. PostgreSQL
// folds unquoted names to lowercase, so any uppercase letter needs quotes.
func (pgDialect) plainIdent(name string) bool {
	if name == "" || name[0] >= '0' && name[0] <= '9' || name[0] == '$' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z') {
			return false
		}
	}
	res, err := pgquery.Scan(name)
	if err != nil || len(res.Tokens) != 1 {
		return false
	}
	t := res.Tokens[0]
	return t.KeywordKind == pg_query.KeywordKind_NO_KEYWORD && t.Token == pg_query.Token_IDENT ||
		t.KeywordKind == pg_query.KeywordKind_UNRESERVED_KEYWORD
}

func pgIdent(n *pg_query.Node) string { return n.GetString_().GetSval() }

func (pgDialect) resultColumn(raw string) (c resultColumn, ok bool) {
	tree, err := pgquery.Parse("SELECT " + raw)
	if err != nil || len(tree.Stmts) != 1 {
		return c, false
	}
	sel := tree.Stmts[0].Stmt.GetSelectStmt()
	if sel == nil || len(sel.TargetList) != 1 {
		return c, false
	}
	target := sel.TargetList[0].GetResTarget()
	c.alias = target.GetName()
	if ref := target.GetVal().GetColumnRef(); ref != nil && len(target.Indirection) == 0 && len(ref.Fields) > 0 {
		last := ref.Fields[len(ref.Fields)-1]
		if last.GetAStar() != nil {
			c.star = true
		} else {
			c.name = pgIdent(last)
		}
		if len(ref.Fields) >= 2 {
			c.qualifier = pgIdent(ref.Fields[len(ref.Fields)-2])
		}
	}
	return c, true
}

var pgOperators = map[string]ast.Token{
	"||": ast.CONCAT, "->": ast.JSON_EXTRACT_JSON, "->>": ast.JSON_EXTRACT_SQL, "<<": ast.LSHIFT, ">>": ast.RSHIFT,
	"&": ast.BITAND, "|": ast.BITOR, "~": ast.BITNOT,
}

var pgChars = map[byte]ast.Token{
	';': ast.SEMI, '(': ast.LP, ')': ast.RP, ',': ast.COMMA, '.': ast.DOT, '=': ast.EQ, '<': ast.LT, '>': ast.GT,
	'+': ast.PLUS, '-': ast.MINUS, '*': ast.STAR, '/': ast.SLASH, '%': ast.REM, '^': ast.BITOR,
}

var pgNear = regexp.MustCompile(`(?s)at or near "(.*)"$`)

// scan reads PostgreSQL tokens with the libpg_query lexer. It fails on an
// unterminated quote, dollar quote or block comment, and its message quotes the
// bad token through the end of the input. Everything before that is scanned
// normally and the rest becomes one token.
func (pgDialect) scan(sql string, yield func(k ast.Token, lit string, start, end int) bool) {
	res, err := pgquery.Scan(sql)
	tail := len(sql)
	if err != nil {
		m := pgNear.FindStringSubmatch(err.Error())
		if m != nil && strings.HasSuffix(sql, m[1]) {
			tail = len(sql) - len(m[1])
			res, err = pgquery.Scan(sql[:tail])
		}
		if err != nil || m == nil || tail == len(sql) {
			yield(ast.ILLEGAL, sql, 0, len(sql))
			return
		}
	}
	for _, t := range res.Tokens {
		start, end := int(t.Start), int(t.End)
		if start >= end {
			continue
		}
		text := sql[start:end]
		var k ast.Token
		switch {
		case t.KeywordKind != pg_query.KeywordKind_NO_KEYWORD:
			k = ast.Lookup(text)
		case t.Token == pg_query.Token_IDENT:
			k = ast.IDENT
			if text[0] == '"' {
				k, text = ast.QIDENT, strings.ReplaceAll(text[1:len(text)-1], `""`, `"`)
			}
		case t.Token == pg_query.Token_SCONST || t.Token == pg_query.Token_USCONST:
			k = ast.STRING
		case t.Token == pg_query.Token_BCONST || t.Token == pg_query.Token_XCONST:
			k = ast.BLOB
		case t.Token == pg_query.Token_ICONST:
			k = ast.INTEGER
		case t.Token == pg_query.Token_FCONST:
			k = ast.FLOAT
		case t.Token == pg_query.Token_PARAM:
			k = ast.BIND
		case t.Token == pg_query.Token_C_COMMENT || t.Token == pg_query.Token_SQL_COMMENT:
			k = ast.COMMENT
		case t.Token == pg_query.Token_LESS_EQUALS:
			k = ast.LE
		case t.Token == pg_query.Token_GREATER_EQUALS:
			k = ast.GE
		case t.Token == pg_query.Token_NOT_EQUALS:
			k = ast.NE
		case t.Token == pg_query.Token_Op:
			var ok bool
			if k, ok = pgOperators[text]; !ok {
				// Any other operator takes an operand like the common ones.
				k = ast.CONCAT
			}
		case t.Token < 256:
			var ok bool
			if k, ok = pgChars[text[0]]; !ok {
				k = ast.ILLEGAL
			}
		default:
			k = ast.ILLEGAL
		}
		if !yield(k, text, start, end) {
			return
		}
	}
	if tail < len(sql) {
		k := ast.ILLEGAL
		if strings.HasPrefix(sql[tail:], "/*") {
			k = ast.COMMENT
		}
		yield(k, sql[tail:], tail, len(sql))
	}
}
