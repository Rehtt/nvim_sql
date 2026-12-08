package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	sqlite "github.com/ncruces/go-sqlite3"
	ast "github.com/rqlite/sql"

	"github.com/Rehtt/nvim_sql/internal/db"
)

// Comments live in the CREATE TABLE text as block comments, because SQLite
// appends ADD COLUMN definitions before the closing paren and a line comment
// would swallow it.
func commentSQL(text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", nil
	}
	if strings.Contains(text, "*/") || strings.ContainsRune(text, 0) {
		return "", errors.New("注释不能包含 */ 或 NUL 字符")
	}
	return " /* " + text + " */", nil
}

func commentText(lit string) string {
	if rest, ok := strings.CutPrefix(lit, "--"); ok {
		return strings.TrimSpace(rest)
	}
	lit = strings.TrimPrefix(lit, "/*")
	return strings.TrimSpace(strings.TrimSuffix(lit, "*/"))
}

type sqlToken struct {
	tok        ast.Token
	start, end int // rune offsets
	line       int
	lit        string
}

// tableSQL splits a CREATE TABLE statement into the definitions between the
// top-level commas of its column list.
type tableSQL struct {
	runes       []rune
	toks        []sqlToken
	close       int      // index of the closing paren of the column list
	segments    [][2]int // token ranges of column definitions and table constraints
	comment     string
	segComments []string
}

func parseTableSQL(text string) *tableSQL {
	t := &tableSQL{runes: []rune(text)}
	s := ast.NewScanner(strings.NewReader(text))
	for {
		pos, tok, lit := s.Scan()
		if tok == ast.EOF {
			break
		}
		t.toks = append(t.toks, sqlToken{tok: tok, start: pos.Offset, line: pos.Line, lit: lit})
	}
	for i := range t.toks {
		end := len(t.runes)
		if i+1 < len(t.toks) {
			end = t.toks[i+1].start
		}
		for end > t.toks[i].start && unicode.IsSpace(t.runes[end-1]) {
			end--
		}
		t.toks[i].end = end
	}
	var head []ast.Token
	for _, tk := range t.toks {
		if tk.tok == ast.COMMENT {
			continue
		}
		if head = append(head, tk.tok); len(head) == 2 {
			break
		}
	}
	// Tables in main are never TEMP, and virtual tables have no column list.
	if len(head) < 2 || head[0] != ast.CREATE || head[1] != ast.TABLE {
		return nil
	}

	var tableComments []string
	segComments := map[int][]string{}
	depth, start := 0, -1
	t.close = -1
	for i, tk := range t.toks {
		if tk.tok == ast.COMMENT {
			if depth == 0 {
				tableComments = append(tableComments, commentText(tk.lit))
				continue
			}
			owner := len(t.segments)
			// A comment before the first token of a definition, on the line of
			// the preceding comma or paren, describes the previous definition.
			if delim := slices.IndexFunc(t.toks[start:i], func(x sqlToken) bool { return x.tok != ast.COMMENT }); delim < 0 && t.toks[start-1].line == tk.line {
				owner--
			}
			if owner < 0 {
				tableComments = append(tableComments, commentText(tk.lit))
			} else {
				segComments[owner] = append(segComments[owner], commentText(tk.lit))
			}
			continue
		}
		switch tk.tok {
		case ast.LP:
			depth++
			if depth == 1 && t.close < 0 && start < 0 {
				start = i + 1
			}
		case ast.RP:
			depth--
			if depth == 0 && t.close < 0 && start >= 0 {
				t.segments = append(t.segments, [2]int{start, i})
				t.close = i
			}
		case ast.COMMA:
			if depth == 1 && t.close < 0 {
				t.segments = append(t.segments, [2]int{start, i})
				start = i + 1
			}
		}
	}
	if t.close < 0 {
		return nil
	}
	t.comment = strings.Join(tableComments, " ")
	for i := range t.segments {
		t.segComments = append(t.segComments, strings.Join(segComments[i], " "))
	}
	return t
}

// text returns the source of a token range without its comments.
func (t *tableSQL) text(from, to int) string {
	var b strings.Builder
	prev := -1
	for i := from; i < to; i++ {
		tk := t.toks[i]
		if tk.tok == ast.COMMENT {
			continue
		}
		if prev >= 0 {
			if i == prev+1 {
				b.WriteString(string(t.runes[t.toks[prev].end:tk.start]))
			} else {
				b.WriteString(" ")
			}
		}
		b.WriteString(string(t.runes[tk.start:tk.end]))
		prev = i
	}
	return b.String()
}

func (c *Conn) tableSQL(name string) (*tableSQL, error) {
	var text sql.NullString
	err := c.QueryRowContext(context.Background(), `SELECT sql FROM main.sqlite_schema WHERE type='table' AND name=? COLLATE NOCASE AND name NOT GLOB 'sqlite_*'`, name).Scan(&text)
	if err == sql.ErrNoRows || !text.Valid {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseTableSQL(text.String), nil
}

func (c *Conn) TableDef(table string) (db.TableDef, error) {
	cols, err := c.Columns(table)
	if err != nil {
		return db.TableDef{}, err
	}
	t, err := c.tableSQL(table)
	if err != nil {
		return db.TableDef{}, err
	}
	if t == nil || len(t.segments) < len(cols) {
		return db.TableDef{}, fmt.Errorf("无法解析表 %s 的定义", table)
	}
	var parsed []*ast.ColumnDefinition
	stmt, err := ast.NewParser(strings.NewReader(string(t.runes))).ParseStatement()
	if create, ok := stmt.(*ast.CreateTableStatement); err == nil && ok && len(create.Columns) == len(cols) {
		parsed = create.Columns
	}
	def := db.TableDef{Comment: t.comment}
	for i, col := range cols {
		c := db.ColumnDef{Name: col.Name, Decl: col.Decl, Comment: col.Comment, ReadOnly: true}
		if parsed != nil && identKey(parsed[i].Name.Name) == identKey(col.Name) {
			c = editableColumn(c, parsed[i])
		}
		def.Columns = append(def.Columns, c)
	}
	return def, nil
}

// editableColumn fills the form fields from a definition, or leaves the
// column read-only when it uses clauses the form cannot reproduce.
func editableColumn(c db.ColumnDef, def *ast.ColumnDefinition) db.ColumnDef {
	readOnly := c
	if i := slices.IndexFunc(columnTypes, func(t string) bool { return strings.EqualFold(t, c.Decl) }); i >= 0 {
		c.Decl = columnTypes[i]
	} else if !typePattern.MatchString(c.Decl) {
		return readOnly
	}
	for _, cons := range def.Constraints {
		switch cons := cons.(type) {
		case *ast.PrimaryKeyConstraint:
			if cons.Name != nil || cons.Asc.IsValid() || cons.Desc.IsValid() || cons.Conflict != nil || cons.Autoincrement.IsValid() {
				return readOnly
			}
			c.Primary = true
		case *ast.NotNullConstraint:
			if cons.Name != nil || cons.Conflict != nil {
				return readOnly
			}
			c.NotNull = true
		case *ast.UniqueConstraint:
			if cons.Name != nil || cons.Conflict != nil {
				return readOnly
			}
			c.Unique = true
		case *ast.DefaultConstraint:
			if cons.Name != nil || cons.Lparen.IsValid() {
				return readOnly
			}
			switch e := cons.Expr.(type) {
			case *ast.NullLit:
				c.DefaultKind = db.NullDefault
			case *ast.StringLit:
				c.DefaultKind, c.Value = db.TextDefault, e.Value
			case *ast.NumberLit:
				if !numberPattern.MatchString(e.Value) {
					return readOnly
				}
				c.DefaultKind, c.Value = db.NumberDefault, e.Value
			case *ast.TimestampLit:
				if !strings.EqualFold(e.Value, "CURRENT_TIMESTAMP") {
					return readOnly
				}
				c.DefaultKind = db.TimestampDefault
			default:
				return readOnly
			}
		default:
			return readOnly
		}
	}
	c.ReadOnly = false
	return c
}

// rebuildSQL recreates the table with the draft definitions of its existing
// columns, keeping the original column names, read-only definitions, table
// constraints, options, rows, indexes and triggers.
func (c *Conn) rebuildSQL(name string, original, draft db.TableDef) ([]string, error) {
	ctx := context.Background()
	fk, err := c.foreignKeys()
	if err != nil {
		return nil, err
	}
	if fk && !c.autocommit() {
		// PRAGMA foreign_keys cannot change inside a transaction, and DROP TABLE
		// would run the ON DELETE actions of referencing tables.
		return nil, errors.New("修改列属性或注释需要重建表，请先结束当前事务，或执行 PRAGMA foreign_keys=OFF")
	}
	var withoutRowid bool
	if err := c.QueryRowContext(ctx, `SELECT wr FROM pragma_table_list WHERE schema='main' AND name=?`, name).Scan(&withoutRowid); err != nil {
		return nil, err
	}
	t, err := c.tableSQL(name)
	if err != nil {
		return nil, err
	}
	cols, err := c.Columns(name)
	if err != nil {
		return nil, err
	}
	if t == nil || len(t.segments) < len(original.Columns) || len(cols) != len(original.Columns) {
		return nil, fmt.Errorf("无法解析表 %s 的定义", name)
	}
	temp, err := c.unusedName("__nsql_rebuild")
	if err != nil {
		return nil, err
	}
	head, err := commentSQL(draft.Comment)
	if err != nil {
		return nil, fmt.Errorf("表注释：%w", err)
	}
	var defs []string
	hasPK := false
	for i, from := range original.Columns {
		col := draft.Columns[i]
		col.Name = from.Name
		var def string
		if from.ReadOnly {
			comment, err := commentSQL(col.Comment)
			if err != nil {
				return nil, err
			}
			def = t.text(t.segments[i][0], t.segments[i][1]) + comment
		} else {
			if col.Primary && hasPK {
				return nil, fmt.Errorf("只能设置一个单列主键")
			}
			hasPK = hasPK || col.Primary
			if def, err = columnSQL(col, false); err != nil {
				return nil, err
			}
		}
		defs = append(defs, def)
	}
	for _, seg := range t.segments[len(original.Columns):] {
		defs = append(defs, t.text(seg[0], seg[1]))
	}
	tail := t.text(t.close+1, len(t.toks))
	if tail != "" {
		tail = " " + tail
	}
	statements := []string{"CREATE TABLE main." + quoteName(temp) + " (" + head + "\n  " + strings.Join(defs, ",\n  ") + "\n)" + tail + ";"}

	var names []string
	if !withoutRowid {
		for _, alias := range []string{"rowid", "_rowid_", "oid"} {
			if !slices.ContainsFunc(cols, func(c db.Column) bool { return identKey(c.Name) == alias }) {
				// The rowid goes first so an INTEGER PRIMARY KEY value wins.
				names = append(names, alias)
				break
			}
		}
	}
	for _, col := range cols {
		if !col.Generated {
			names = append(names, quoteName(col.Name))
		}
	}
	list := strings.Join(names, ", ")
	statements = append(statements,
		"INSERT INTO main."+quoteName(temp)+" ("+list+") SELECT "+list+" FROM main."+quoteName(name)+";")

	rows, err := c.QueryContext(ctx, `SELECT sql FROM main.sqlite_schema
 WHERE tbl_name=? AND type IN ('index','trigger') AND sql IS NOT NULL ORDER BY type, rowid`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var dependents []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		dependents = append(dependents, s+";")
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Legacy renames leave views and triggers that name the table untouched
	// while it is briefly missing.
	// DROP TABLE forgets the AUTOINCREMENT high-water mark, so carry it over.
	var seq sql.NullInt64
	if err := c.QueryRowContext(ctx, `SELECT seq FROM main.sqlite_sequence WHERE name=?`, name).Scan(&seq); err != nil && err != sql.ErrNoRows && !strings.Contains(err.Error(), "no such table") {
		return nil, err
	}
	if seq.Valid {
		// The copy only creates a sequence row when it inserts rows.
		statements = append(statements,
			"DELETE FROM main.sqlite_sequence WHERE name="+quoteString(temp)+";",
			fmt.Sprintf("INSERT INTO main.sqlite_sequence(name, seq) VALUES (%s, %d);", quoteString(temp), seq.Int64))
	}
	statements = append(statements,
		"DROP TABLE main."+quoteName(name)+";",
		"PRAGMA legacy_alter_table=ON;",
		"ALTER TABLE main."+quoteName(temp)+" RENAME TO "+quoteName(name)+";",
		"PRAGMA legacy_alter_table=OFF;")
	return append(statements, dependents...), nil
}

func (c *Conn) unusedName(name string) (string, error) {
	for {
		var used bool
		err := c.QueryRowContext(context.Background(), `SELECT EXISTS(
			SELECT name FROM main.sqlite_schema WHERE name = ?1 COLLATE NOCASE
			UNION ALL SELECT name FROM temp.sqlite_schema WHERE name = ?1 COLLATE NOCASE)`, name).Scan(&used)
		if err != nil || !used {
			return name, err
		}
		name += "_"
	}
}

func (c *Conn) foreignKeys() (bool, error) {
	var on bool
	err := c.QueryRowContext(context.Background(), "PRAGMA foreign_keys").Scan(&on)
	return on, err
}

func (c *Conn) autocommit() bool {
	var auto bool
	c.raw(func(raw *sqlite.Conn) error {
		auto = raw.GetAutocommit()
		return nil
	})
	return auto
}

func quoteString(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
