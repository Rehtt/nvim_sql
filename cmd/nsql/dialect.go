package main

import (
	"strings"
	"unicode/utf8"

	ast "github.com/rqlite/sql"
	"vitess.io/vitess/go/vt/sqlparser"

	"github.com/Rehtt/nvim_sql/internal/db"
)

// sqlDialect collects what the editor needs to know about a database's SQL.
// Tokens are reported as rqlite token kinds in every dialect, so the
// completion logic stays shared.
type sqlDialect interface {
	// scan reports each token with its byte range in valid UTF-8 sql until
	// yield returns false. The range includes quotes and unterminated literals.
	scan(sql string, yield func(k ast.Token, lit string, start, end int) bool)
	// dqString reports that "..." is a string literal rather than an identifier.
	dqString() bool
	// resultColumn parses one result column of a SELECT. name is empty for
	// expressions that are not plain column references.
	resultColumn(raw string) (c resultColumn, ok bool)
	// plainIdent reports that name can be written without quotes.
	plainIdent(name string) bool
	statements() []string // Keywords that start a statement.
	insertWords() []string
	functions() []string
	// dedupDerived reports that a derived table renames repeated output names.
	dedupDerived() bool
}

type resultColumn struct {
	qualifier, name, alias string
	star                   bool
}

func dialectOf(conn db.Conn) sqlDialect {
	switch conn.Dialect() {
	case db.DialectMySQL:
		return mysqlDialect{}
	case db.DialectPostgres:
		return pgDialect{}
	}
	return sqliteDialect{}
}

var commonFunctions = []string{"COALESCE", "LENGTH", "LOWER", "UPPER", "ABS"}

type sqliteDialect struct{}

func (sqliteDialect) scan(sql string, yield func(ast.Token, string, int, int) bool) {
	scanSQL(sql, yield)
}
func (sqliteDialect) dqString() bool        { return false }
func (sqliteDialect) dedupDerived() bool    { return true }
func (sqliteDialect) insertWords() []string { return []string{"INTO", "OR"} }
func (sqliteDialect) functions() []string   { return commonFunctions }
func (sqliteDialect) statements() []string {
	return []string{"SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "CREATE", "ALTER", "DROP", "BEGIN", "COMMIT", "ROLLBACK", "PRAGMA", "VALUES"}
}

func (sqliteDialect) plainIdent(name string) bool {
	scanner := ast.NewScanner(strings.NewReader(name))
	_, k, lit := scanner.Scan()
	return k == ast.IDENT && lit == name
}

func (sqliteDialect) resultColumn(raw string) (c resultColumn, ok bool) {
	stmt, err := ast.NewParser(strings.NewReader("SELECT " + raw)).ParseStatement()
	sel, isSel := stmt.(*ast.SelectStatement)
	if err != nil || !isSel || len(sel.Columns) != 1 {
		return c, false
	}
	result := sel.Columns[0]
	c.star = result.Star.IsValid()
	switch e := result.Expr.(type) {
	case *ast.QualifiedRef:
		c.qualifier = e.Table.Name
		c.star = e.Star.IsValid()
		if e.Column != nil {
			c.name = e.Column.Name
		}
	case *ast.Ident:
		c.name = e.Name
	}
	if result.Alias != nil {
		c.alias = result.Alias.Name
	}
	return c, true
}

var mysqlParser = func() *sqlparser.Parser {
	p, err := sqlparser.New(sqlparser.Options{})
	if err != nil {
		panic(err)
	}
	return p
}()

type mysqlDialect struct{}

func (mysqlDialect) dqString() bool        { return true }
func (mysqlDialect) dedupDerived() bool    { return false }
func (mysqlDialect) insertWords() []string { return []string{"INTO", "IGNORE"} }
func (mysqlDialect) statements() []string {
	return []string{"SELECT", "WITH", "INSERT", "UPDATE", "DELETE", "REPLACE", "CREATE", "ALTER", "DROP", "BEGIN", "COMMIT", "ROLLBACK", "SHOW", "DESCRIBE", "EXPLAIN", "USE", "VALUES"}
}
func (mysqlDialect) functions() []string {
	return append([]string{"IFNULL", "CONCAT", "NOW", "DATE_FORMAT", "GROUP_CONCAT", "SUBSTRING", "ROUND"}, commonFunctions...)
}

// mysqlReserved are the reserved words of MySQL 8.4 (lowercase). Other
// keywords may be used as bare identifiers.
var mysqlReserved = func() map[string]bool {
	m := make(map[string]bool)
	for _, w := range strings.Fields(`accessible add all alter analyze and as asc asensitive before between bigint binary blob both by call cascade case change char character check collate column condition constraint continue convert create cross cube cume_dist current_date current_time current_timestamp current_user cursor database databases day_hour day_microsecond day_minute day_second dec decimal declare default delayed delete dense_rank desc describe deterministic distinct distinctrow div double drop dual each else elseif empty enclosed escaped except exists exit explain false fetch first_value float float4 float8 for force foreign from fulltext function generated get grant group grouping groups having high_priority hour_microsecond hour_minute hour_second if ignore in index infile inner inout insensitive insert int int1 int2 int3 int4 int8 integer intersect interval into io_after_gtids io_before_gtids is iterate join json_table key keys kill lag last_value lateral lead leading leave left like limit linear lines load localtime localtimestamp lock long longblob longtext loop low_priority master_bind master_ssl_verify_server_cert match maxvalue mediumblob mediumint mediumtext middleint minute_microsecond minute_second mod modifies natural not no_write_to_binlog nth_value ntile null numeric of on optimize optimizer_costs option optionally or order out outer outfile over parallel partition percent_rank precision primary procedure purge qualify range rank read reads read_write real recursive references regexp release rename repeat replace require resignal restrict return revoke right rlike row rows row_number schema schemas second_microsecond select sensitive separator set show signal smallint spatial specific sql sqlexception sqlstate sqlwarning sql_big_result sql_calc_found_rows sql_small_result ssl starting stored straight_join system table terminated then tinyblob tinyint tinytext to trailing trigger true undo union unique unlock unsigned update usage use using utc_date utc_time utc_timestamp values varbinary varchar varcharacter varying virtual when where while window with write xor year_month zerofill`) {
		m[w] = true
	}
	return m
}()

// plainIdent accepts ASCII names that are not reserved words.
func (mysqlDialect) plainIdent(name string) bool {
	if name == "" || mysqlReserved[strings.ToLower(name)] || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

// identEnd returns the end of the bare identifier starting at from. MySQL
// allows non-ASCII letters in identifiers, which the vitess tokenizer does not.
func identEnd(sql string, from int) int {
	end := from
	for end < len(sql) {
		r, size := utf8.DecodeRuneInString(sql[end:])
		if r < utf8.RuneSelf && !(r == '_' || r == '$' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			break
		}
		end += size
	}
	return end
}

func (mysqlDialect) resultColumn(raw string) (c resultColumn, ok bool) {
	stmt, err := mysqlParser.Parse("SELECT " + raw)
	sel, isSel := stmt.(*sqlparser.Select)
	if err != nil || !isSel || sel.SelectExprs == nil || len(sel.SelectExprs.Exprs) != 1 {
		return c, false
	}
	switch e := sel.SelectExprs.Exprs[0].(type) {
	case *sqlparser.StarExpr:
		c.star = true
		c.qualifier = e.TableName.Name.String()
	case *sqlparser.AliasedExpr:
		if col, isCol := e.Expr.(*sqlparser.ColName); isCol {
			c.qualifier = col.Qualifier.Name.String()
			c.name = col.Name.String()
		}
		c.alias = e.As.String()
	}
	return c, true
}

var mysqlOperators = map[string]ast.Token{
	";": ast.SEMI, "(": ast.LP, ")": ast.RP, ",": ast.COMMA, ".": ast.DOT,
	"=": ast.EQ, "<=>": ast.EQ, "<": ast.LT, ">": ast.GT, "<=": ast.LE, ">=": ast.GE, "!=": ast.NE, "<>": ast.NE,
	"+": ast.PLUS, "-": ast.MINUS, "*": ast.STAR, "/": ast.SLASH, "%": ast.REM,
	"&": ast.BITAND, "|": ast.BITOR, "^": ast.BITOR, "~": ast.BITNOT, "<<": ast.LSHIFT, ">>": ast.RSHIFT,
	"||": ast.OR, "&&": ast.AND, "->": ast.JSON_EXTRACT_JSON, "->>": ast.JSON_EXTRACT_SQL,
}

// scan reads MySQL tokens with the vitess tokenizer. Its token text is decoded
// (escapes removed), so ranges come from the tokenizer position and the text is
// taken from the original sql.
func (mysqlDialect) scan(sql string, yield func(k ast.Token, lit string, start, end int) bool) {
	tkn := mysqlParser.NewStringTokenizer(sql)
	tkn.SkipSpecialComments = true
	prev := 0
	for {
		kind, _ := tkn.Scan()
		if kind == 0 {
			return
		}
		start := prev
		for start < len(sql) && strings.IndexByte(" \t\n\v\f\r", sql[start]) >= 0 {
			start++
		}
		end := min(tkn.Pos, len(sql))
		if end <= start {
			_, size := utf8.DecodeRuneInString(sql[min(start, len(sql)-1):])
			end = min(start+size, len(sql))
			tkn.Pos = end
		}
		if start >= len(sql) {
			return
		}
		text := sql[start:end]
		open := sql[start]
		var k ast.Token
		switch kind {
		case sqlparser.ID:
			if open == '`' {
				k = ast.BIDENT
				text = strings.ReplaceAll(text[1:len(text)-1], "``", "`")
			} else {
				k = ast.Lookup(text)
			}
		case sqlparser.STRING, sqlparser.NCHAR_STRING:
			k = ast.STRING
		case sqlparser.HEX, sqlparser.BIT_LITERAL:
			k = ast.BLOB
		case sqlparser.INTEGRAL, sqlparser.HEXNUM:
			k = ast.INTEGER
		case sqlparser.FLOAT, sqlparser.DECIMAL:
			k = ast.FLOAT
		case sqlparser.COMMENT:
			k = ast.COMMENT
			// A line comment ends before its newline, as in the SQLite scanner.
			if open == '#' || strings.HasPrefix(text, "--") {
				end = start + len(strings.TrimRight(text, "\r\n"))
				text = sql[start:end]
			}
		case sqlparser.VALUE_ARG, sqlparser.LIST_ARG, sqlparser.AT_ID, sqlparser.AT_AT_ID:
			k = ast.BIND
		case sqlparser.LEX_ERROR:
			k = ast.ILLEGAL
			switch {
			case open >= utf8.RuneSelf:
				end = identEnd(sql, start)
				tkn.Pos = end
				k, text = ast.IDENT, sql[start:end]
			case strings.HasPrefix(text, "/*"):
				k = ast.COMMENT
			case open == '\'' || open == '"' || open == '`':
				end, text = len(sql), sql[start:]
			}
		default:
			var ok bool
			if open == '_' || open >= 'a' && open <= 'z' || open >= 'A' && open <= 'Z' {
				k = ast.Lookup(text)
			} else if k, ok = mysqlOperators[text]; !ok {
				k = ast.ILLEGAL
			}
		}
		if (k == ast.IDENT || k.IsKeyword()) && open != '`' && kind != sqlparser.LEX_ERROR {
			if end < len(sql) && sql[end] >= utf8.RuneSelf {
				end = identEnd(sql, end)
				tkn.Pos = end
				k = ast.IDENT
			}
			text = sql[start:end]
		}
		prev = end
		if !yield(k, text, start, end) {
			return
		}
	}
}
