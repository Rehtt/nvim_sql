package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	ast "github.com/rqlite/sql"

	"nvim_sql/internal/db"
)

// readEditTable 读取普通表的全部列（含不可见列）和可定位行的唯一键。
func (c *Conn) readEditTable(name string) (*db.Table, []bool, error) {
	ctx := context.Background()
	t := &db.Table{}
	err := c.pool.QueryRowContext(ctx, `SELECT TABLE_NAME FROM information_schema.TABLES
 WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? AND TABLE_TYPE = 'BASE TABLE'`, c.database, name).Scan(&t.Name)
	if err != nil {
		return nil, nil, err
	}
	cols, err := c.columnInfo(t.Name)
	if err != nil {
		return nil, nil, err
	}
	var version strings.Builder
	visible := make([]bool, len(cols))
	for i, col := range cols {
		visible[i] = !col.invisible()
		t.Columns = append(t.Columns, col.Column)
		fmt.Fprintf(&version, "%q %q %q %q;", col.Name, col.Type, col.Extra, col.Collation)
	}
	indexes, err := c.uniqueIndexes(t.Name)
	if err != nil {
		return nil, nil, err
	}
	for _, idx := range indexes {
		key := make([]db.KeyPart, 0, len(idx.columns))
		for _, name := range idx.columns {
			i := slices.IndexFunc(t.Columns, func(col db.Column) bool { return strings.EqualFold(col.Name, name) })
			if i < 0 {
				key = nil
				break
			}
			key = append(key, db.KeyPart{Column: i})
		}
		if key != nil {
			t.Keys = append(t.Keys, key)
			fmt.Fprintf(&version, "%q %q;", idx.name, idx.columns)
		}
	}
	t.Version = version.String()
	return t, visible, nil
}

type uniqueIndex struct {
	name    string
	columns []string
}

// uniqueIndexes 列出可用于定位行的唯一索引，主键在前。前缀索引和函数索引不能唯一确定整列的值，不计入。
func (c *Conn) uniqueIndexes(table string) ([]uniqueIndex, error) {
	rows, err := c.pool.QueryContext(context.Background(), `SELECT INDEX_NAME, COLUMN_NAME,
 MAX(SUB_PART IS NOT NULL OR EXPRESSION IS NOT NULL) OVER (PARTITION BY INDEX_NAME)
 FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? AND NON_UNIQUE = 0
 ORDER BY INDEX_NAME != 'PRIMARY', INDEX_NAME, SEQ_IN_INDEX`, c.database, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []uniqueIndex
	for rows.Next() {
		var name string
		var column sql.NullString
		var partial bool
		if err := rows.Scan(&name, &column, &partial); err != nil {
			return nil, err
		}
		if partial {
			continue
		}
		if len(list) == 0 || list[len(list)-1].name != name {
			list = append(list, uniqueIndex{name: name})
		}
		list[len(list)-1].columns = append(list[len(list)-1].columns, column.String)
	}
	return list, rows.Err()
}

var errReadOnly = errors.New("只读查询")

// MySQL 没有 GROUP BY 时，聚合函数会把整张表合成一行。
var aggregates = []string{"AVG", "BIT_AND", "BIT_OR", "BIT_XOR", "COUNT", "GROUP_CONCAT", "JSON_ARRAYAGG", "JSON_OBJECTAGG",
	"MAX", "MIN", "STD", "STDDEV", "STDDEV_POP", "STDDEV_SAMP", "SUM", "VAR_POP", "VAR_SAMP", "VARIANCE", "ANY_VALUE"}

// editableSelect 用 SQLite 方言语法树识别单表 SELECT。MySQL 的反斜杠转义和 # 注释
// 与 SQLite 词法不同，含反斜杠的查询直接按只读处理。
func editableSelect(query string) (*ast.SelectStatement, *ast.QualifiedTableName) {
	if strings.ContainsRune(query, '\\') || !utf8.ValidString(query) {
		return nil, nil
	}
	stmt, err := ast.NewParser(strings.NewReader(query)).ParseStatement()
	sel, ok := stmt.(*ast.SelectStatement)
	if err != nil || !ok || sel.WithClause != nil || sel.Compound != nil || sel.Distinct.IsValid() || sel.Group.IsValid() || sel.Having.IsValid() || sel.Window.IsValid() {
		return nil, nil
	}
	source, ok := sel.Source.(*ast.QualifiedTableName)
	if !ok || source.Indexed.IsValid() || source.NotIndexed.IsValid() {
		return nil, nil
	}
	_, err = ast.Walk(ast.VisitFunc(func(n ast.Node) (ast.Node, error) {
		switch x := n.(type) {
		case *ast.SelectStatement:
			if x != sel {
				return nil, errReadOnly
			}
		case *ast.BindExpr:
			return nil, errReadOnly
		case *ast.Call:
			if x.Over != nil || x.Filter != nil || slices.Contains(aggregates, strings.ToUpper(x.Name.Name)) {
				return nil, errReadOnly
			}
		}
		return n, nil
	}), sel)
	if err != nil {
		return nil, nil
	}
	return sel, source
}

func (c *Conn) QueryEditable(query string) (db.Cursor, *db.RowDraft, error) {
	sel, source := editableSelect(query)
	if sel == nil {
		return nil, nil, nil
	}
	ctx := context.Background()
	if source.Schema != nil {
		if source.Schema.Name != c.database {
			return nil, nil, nil
		}
	} else {
		// 用户可能用 USE 切换了会话的默认库。
		var current sql.NullString
		if err := c.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&current); err != nil || current.String != c.database {
			return nil, nil, nil
		}
	}
	t, visible, err := c.readEditTable(source.Name.Name)
	if err != nil {
		return nil, nil, nil
	}
	alias := source.Name.Name
	if source.Alias != nil {
		alias = source.Alias.Name
	}
	fields, ok := mapFields(query, sel, t, visible, alias, source.Alias != nil)
	if !ok {
		return nil, nil, nil
	}
	n := len(fields)
	snapshot := make([]int, len(t.Columns))
	for i := range snapshot {
		snapshot[i] = -1
	}
	for i, f := range fields {
		if f >= 0 {
			snapshot[f] = i
		}
	}
	// 保留原投影，只补上缺少的基表列，结果行和冲突核对用的原值来自同一次读取。
	// 补上的列带别名，避免和投影别名同名后让 ORDER BY 产生歧义。
	var missing []string
	for i, field := range snapshot {
		if field < 0 {
			snapshot[i] = n + len(missing)
			missing = append(missing, fmt.Sprintf("%s.%s AS `__nsql_%d`", quoteName(alias), quoteName(t.Columns[i].Name), len(missing)))
		}
	}
	readSQL := query
	if len(missing) > 0 {
		runes := []rune(query)
		from := sel.From.Offset
		if from < 0 || from+4 > len(runes) || !strings.EqualFold(string(runes[from:from+4]), "FROM") {
			return nil, nil, nil
		}
		readSQL = string(runes[:from]) + ", " + strings.Join(missing, ", ") + " " + string(runes[from:])
	}
	rows, err := c.QueryContext(ctx, readSQL)
	if err != nil {
		return nil, nil, nil
	}
	cur, err := newCursor(rows)
	if err != nil {
		return nil, nil, err
	}
	if len(cur.columns) != n+len(missing) {
		cur.Close()
		return nil, nil, nil
	}
	cur.columns = cur.columns[:n]
	return cur, db.NewRowDraft(t, fields, snapshot), nil
}

// mapFields 按语法树把结果列映射到基表列。* 展开为可见列。
func mapFields(query string, sel *ast.SelectStatement, t *db.Table, visible []bool, alias string, aliased bool) ([]int, bool) {
	runes := []rune(query)
	sameTable := func(name string) bool {
		if aliased {
			return name == alias
		}
		return strings.EqualFold(name, alias)
	}
	column := func(id *ast.Ident) int {
		// MySQL 默认把双引号当作字符串。
		if id.NamePos.Offset < 0 || id.NamePos.Offset >= len(runes) || runes[id.NamePos.Offset] == '"' {
			return -1
		}
		return slices.IndexFunc(t.Columns, func(col db.Column) bool { return strings.EqualFold(col.Name, id.Name) })
	}
	var fields []int
	all := func() {
		for i := range t.Columns {
			if visible[i] {
				fields = append(fields, i)
			}
		}
	}
	for _, rc := range sel.Columns {
		if rc.Star.IsValid() {
			all()
			continue
		}
		switch e := rc.Expr.(type) {
		case *ast.Ident:
			fields = append(fields, column(e))
		case *ast.QualifiedRef:
			if e.Schema != nil || e.Table == nil || !sameTable(e.Table.Name) {
				return nil, false
			}
			if e.Star.IsValid() {
				all()
			} else if e.Column != nil {
				fields = append(fields, column(e.Column))
			}
		default:
			fields = append(fields, -1)
		}
	}
	return fields, true
}

func (c *Conn) Literal(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		if strings.ContainsRune(x, 0) || !utf8.ValidString(x) {
			return fmt.Sprintf("X'%X'", []byte(x))
		}
		return c.quoteString(x)
	case []byte:
		return fmt.Sprintf("X'%X'", x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		s := strconv.FormatFloat(x, 'g', -1, 64)
		if !strings.ContainsAny(s, ".eE") {
			s += "e0"
		}
		return s
	default:
		panic(fmt.Sprintf("unexpected MySQL value %T", v))
	}
}

// quoteString 按会话的 sql_mode 引用字符串，默认模式下反斜杠也是转义符。
func (c *Conn) quoteString(s string) string {
	if !c.noBackslash {
		s = strings.ReplaceAll(s, `\`, `\\`)
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

type valueRenderer func(any) string

func parameters(args *[]any) valueRenderer {
	return func(v any) string { *args = append(*args, v); return "?" }
}

func predicate(d *db.RowDraft, c *db.RowChange, value valueRenderer) string {
	var parts []string
	for _, k := range c.Key {
		parts = append(parts, quoteName(d.Table.Columns[k.Column].Name)+" = "+value(d.Original[c.Row][k.Column]))
	}
	return strings.Join(parts, " AND ")
}

func (c *Conn) statement(d *db.RowDraft, ch *db.RowChange, value valueRenderer) string {
	table := c.qualified(d.Table.Name)
	if ch.Deleted {
		return "DELETE FROM " + table + " WHERE " + predicate(d, ch, value) + ";"
	}
	var names, values, assignments []string
	for i, col := range d.Table.Columns {
		v, ok := ch.Values[i]
		if !ok {
			continue
		}
		name := quoteName(col.Name)
		expr := value(v)
		names = append(names, name)
		values = append(values, expr)
		assignments = append(assignments, name+" = "+expr)
	}
	if ch.Row >= 0 {
		return "UPDATE " + table + " SET " + strings.Join(assignments, ", ") + " WHERE " + predicate(d, ch, value) + ";"
	}
	return "INSERT INTO " + table + " (" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(values, ", ") + ");"
}

func (c *Conn) RowSQL(d *db.RowDraft, ch *db.RowChange) string {
	return c.statement(d, ch, c.Literal)
}

// verifyRow 锁定并核对原行，确认它在读取后没有被修改。
func (c *Conn) verifyRow(d *db.RowDraft, ch *db.RowChange) error {
	names := make([]string, len(d.Table.Columns))
	for i, col := range d.Table.Columns {
		names[i] = quoteName(col.Name)
	}
	var args []any
	query := "SELECT " + strings.Join(names, ", ") + " FROM " + c.qualified(d.Table.Name) + " WHERE " + predicate(d, ch, parameters(&args)) + " FOR UPDATE"
	rows, err := c.QueryContext(context.Background(), query, args...)
	if err != nil {
		return err
	}
	cur, err := newCursor(rows)
	if err != nil {
		return err
	}
	defer cur.Close()
	got, err := cur.Next()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("原行已消失或唯一键已改变")
		}
		return err
	}
	for i, v := range got {
		if !db.SameValue(v, d.Original[ch.Row][i]) {
			return fmt.Errorf("字段 %s 已变更", d.Table.Columns[i].Name)
		}
	}
	if _, err := cur.Next(); err == nil {
		return fmt.Errorf("原键命中多行")
	} else if !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func (c *Conn) ApplyRows(d *db.RowDraft, batch []*db.RowChange) error {
	return c.atomic("nsql_row_edit", func() error {
		table, _, err := c.readEditTable(d.Table.Name)
		if err != nil {
			return fmt.Errorf("重新检查表 %s：%w", d.Table.Name, err)
		}
		if table.Version != d.Table.Version || !slices.Equal(table.Columns, d.Table.Columns) {
			return fmt.Errorf("表 %s 的结构已改变", table.Name)
		}
		for _, ch := range batch {
			label := fmt.Sprintf("新增行 %d", -ch.Row)
			if ch.Row >= 0 {
				label = fmt.Sprintf("结果第 %d 行", ch.Row+1)
				if !slices.ContainsFunc(table.Keys, func(k []db.KeyPart) bool { return slices.Equal(k, ch.Key) }) {
					return fmt.Errorf("%s：原唯一键已失效", label)
				}
				if err := c.verifyRow(d, ch); err != nil {
					return fmt.Errorf("%s：%w", label, err)
				}
			}
			var args []any
			query := c.statement(d, ch, parameters(&args))
			res, err := c.ExecContext(context.Background(), query, args...)
			if err != nil {
				return fmt.Errorf("%s：%w", label, err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("%s：%w", label, err)
			}
			if n != 1 {
				return fmt.Errorf("%s：直接影响 %d 行，预期 1 行", label, n)
			}
		}
		return nil
	})
}

// atomic 在事务中执行 fn。会话已在事务中时改用保存点，外层事务仍由用户提交或回滚。
func (c *Conn) atomic(savepoint string, fn func() error) error {
	ctx := context.Background()
	exec := func(query string) error {
		_, err := c.ExecContext(ctx, query)
		return err
	}
	outer, err := c.inTransaction()
	if err != nil {
		return err
	}
	begin, commit, rollback := "START TRANSACTION", "COMMIT", "ROLLBACK"
	if outer {
		begin, commit, rollback = "SAVEPOINT "+savepoint, "RELEASE SAVEPOINT "+savepoint, "ROLLBACK TO SAVEPOINT "+savepoint
	}
	if err := exec(begin); err != nil {
		return err
	}
	if err := fn(); err != nil {
		rollbackErr := exec(rollback)
		if outer && rollbackErr == nil {
			rollbackErr = exec(commit)
		}
		return errors.Join(err, rollbackErr)
	}
	return exec(commit)
}
