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

	"vitess.io/vitess/go/vt/sqlparser"

	"github.com/Rehtt/nvim_sql/internal/db"
)

// readEditTable 读取普通表的全部列（含不可见列）和可定位行的唯一键。
func (c *Conn) readEditTable(ctx context.Context, name string) (*db.Table, []bool, error) {

	t := &db.Table{}
	err := c.pool.QueryRowContext(ctx, `SELECT TABLE_NAME FROM information_schema.TABLES
 WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? AND TABLE_TYPE = 'BASE TABLE'`, c.database, name).Scan(&t.Name)
	if err != nil {
		return nil, nil, err
	}
	cols, err := c.columnInfo(ctx, t.Name)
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
	indexes, err := c.uniqueIndexes(ctx, t.Name)
	if err != nil {
		return nil, nil, err
	}
	for _, idx := range indexes {
		stable := true
		key := make([]db.KeyPart, 0, len(idx.columns))
		for _, name := range idx.columns {
			i := slices.IndexFunc(t.Columns, func(col db.Column) bool { return strings.EqualFold(col.Name, name) })
			if i < 0 {
				key = nil
				break
			}
			stable = stable && !cols[i].Nullable
			key = append(key, db.KeyPart{Column: i})
		}
		if key != nil {
			t.Keys = append(t.Keys, key)
			if t.OrderKey == nil && stable {
				t.OrderKey = key
			}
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

// uniqueIndexes 列出仅由完整列组成的唯一索引，主键在前。
func (c *Conn) uniqueIndexes(ctx context.Context, table string) ([]uniqueIndex, error) {
	rows, err := c.pool.QueryContext(ctx, `SELECT INDEX_NAME, COLUMN_NAME, SUB_PART
 FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? AND NON_UNIQUE = 0
 ORDER BY INDEX_NAME != 'PRIMARY', INDEX_NAME, SEQ_IN_INDEX`, c.database, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []uniqueIndex
	var index uniqueIndex
	var usable bool
	finishIndex := func() {
		if usable {
			list = append(list, index)
		}
	}
	for rows.Next() {
		var name string
		var column sql.NullString
		var prefixLength sql.NullInt64
		if err := rows.Scan(&name, &column, &prefixLength); err != nil {
			return nil, err
		}
		if name != index.name {
			finishIndex()
			index = uniqueIndex{name: name}
			usable = true
		}
		// 任一项为函数（列名为 NULL）或前缀时，剩余列不能单独用来定位行。
		if !column.Valid || prefixLength.Valid {
			usable = false
		} else if usable {
			index.columns = append(index.columns, column.String)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	finishIndex()
	return list, nil
}

var errReadOnly = errors.New("只读查询")

// MySQL 没有 GROUP BY 时，聚合函数会把整张表合成一行。
var aggregates = []string{"AVG", "BIT_AND", "BIT_OR", "BIT_XOR", "COUNT", "GROUP_CONCAT", "JSON_ARRAYAGG", "JSON_OBJECTAGG",
	"MAX", "MIN", "STD", "STDDEV", "STDDEV_POP", "STDDEV_SAMP", "SUM", "VAR_POP", "VAR_SAMP", "VARIANCE", "ANY_VALUE"}

// editableSelect 用 MySQL 语法树识别单表 SELECT。
func editableSelect(query string) (*sqlparser.Select, *sqlparser.AliasedTableExpr, sqlparser.TableName) {
	var none sqlparser.TableName
	if !utf8.ValidString(query) {
		return nil, nil, none
	}
	stmt, err := mysqlParser.Parse(query)
	sel, ok := stmt.(*sqlparser.Select)
	if err != nil || !ok || sel.With != nil || sel.Distinct || sel.GroupBy != nil || sel.Having != nil || len(sel.Windows) > 0 || sel.Into != nil || sel.Lock != sqlparser.NoLock || sel.SelectExprs == nil || len(sel.From) != 1 {
		return nil, nil, none
	}
	source, ok := sel.From[0].(*sqlparser.AliasedTableExpr)
	if !ok || len(source.Hints) > 0 || len(source.Partitions) > 0 || len(source.Columns) > 0 {
		return nil, nil, none
	}
	table, ok := source.Expr.(sqlparser.TableName)
	if !ok {
		return nil, nil, none
	}
	err = sqlparser.Walk(func(n sqlparser.SQLNode) (bool, error) {
		switch x := n.(type) {
		case *sqlparser.Subquery, *sqlparser.Argument, *sqlparser.Variable, *sqlparser.OverClause, sqlparser.AggrFunc:
			return false, errReadOnly
		case *sqlparser.FuncExpr:
			if slices.Contains(aggregates, strings.ToUpper(x.Name.String())) {
				return false, errReadOnly
			}
		}
		return true, nil
	}, sel)
	if err != nil {
		return nil, nil, none
	}
	return sel, source, table
}

func (c *Conn) QueryEditable(ctx context.Context, query string) (db.Cursor, *db.RowDraft, error) {
	cur, d, err := c.queryEditable(ctx, query)
	return cur, d, interrupted(ctx, err)
}
func (c *Conn) queryEditable(ctx context.Context, query string) (db.Cursor, *db.RowDraft, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	defer db.WatchInterrupt(ctx, c.interrupt)()
	if c.ansiQuotes && strings.Contains(query, `"`) || c.noBackslash && strings.Contains(query, `\`) {
		return nil, nil, nil
	}
	sel, source, table := editableSelect(query)
	if sel == nil {
		return nil, nil, nil
	}

	if !table.Qualifier.IsEmpty() {
		if table.Qualifier.String() != c.database {
			return nil, nil, nil
		}
	} else {
		// 用户可能用 USE 切换了会话的默认库。
		var current sql.NullString
		if err := c.QueryRowContext(context.Background(), "SELECT DATABASE()").Scan(&current); err != nil || current.String != c.database {
			return nil, nil, nil
		}
	}
	t, visible, err := c.readEditTable(ctx, table.Name.String())
	if err != nil {
		return nil, nil, nil
	}
	alias := table.Name.String()
	if !source.As.IsEmpty() {
		alias = source.As.String()
	}
	fields, ok := mapFields(sel, t, visible, alias, !source.As.IsEmpty())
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
	missing := 0
	for i, field := range snapshot {
		if field < 0 {
			snapshot[i] = n + missing
			sel.SelectExprs.Exprs = append(sel.SelectExprs.Exprs, &sqlparser.AliasedExpr{
				Expr: &sqlparser.ColName{Name: sqlparser.NewIdentifierCI(t.Columns[i].Name), Qualifier: sqlparser.TableName{Name: sqlparser.NewIdentifierCS(alias)}},
				As:   sqlparser.NewIdentifierCI(fmt.Sprintf("__nsql_%d", missing)),
			})
			missing++
		}
	}
	readSQL := query
	if missing > 0 {
		readSQL = sqlparser.String(sel)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	rows, err := c.QueryContext(context.Background(), readSQL)
	if err != nil {
		return nil, nil, nil
	}
	cur, err := newCursor(rows)
	if err != nil {
		return nil, nil, err
	}
	if len(cur.columns) != n+missing {
		cur.Close()
		return nil, nil, nil
	}
	cur.interrupt = c.interrupt
	cur.columns = cur.columns[:n]
	return cur, db.NewRowDraft(t, fields, snapshot), nil
}

// mapFields 按语法树把结果列映射到基表列。* 展开为可见列。
func mapFields(sel *sqlparser.Select, t *db.Table, visible []bool, alias string, aliased bool) ([]int, bool) {
	sameTable := func(name string) bool {
		if aliased {
			return name == alias
		}
		return strings.EqualFold(name, alias)
	}
	var fields []int
	all := func() {
		for i := range t.Columns {
			if visible[i] {
				fields = append(fields, i)
			}
		}
	}
	for _, expr := range sel.SelectExprs.Exprs {
		switch e := expr.(type) {
		case *sqlparser.StarExpr:
			if !e.TableName.IsEmpty() && (!e.TableName.Qualifier.IsEmpty() || !sameTable(e.TableName.Name.String())) {
				return nil, false
			}
			all()
		case *sqlparser.AliasedExpr:
			col, ok := e.Expr.(*sqlparser.ColName)
			if !ok {
				fields = append(fields, -1)
				continue
			}
			if !col.Qualifier.IsEmpty() && (!col.Qualifier.Qualifier.IsEmpty() || !sameTable(col.Qualifier.Name.String())) {
				return nil, false
			}
			fields = append(fields, slices.IndexFunc(t.Columns, func(c db.Column) bool { return strings.EqualFold(c.Name, col.Name.String()) }))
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
		parts = append(parts, quoteName(d.Table.Columns[k.Column].Name)+" = "+value(c.Original[k.Column]))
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
		if !db.SameValue(v, ch.Original[i]) {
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

func (c *Conn) ApplyRows(ctx context.Context, d *db.RowDraft, batch []*db.RowChange) error {
	return interrupted(ctx, c.applyRows(ctx, d, batch))
}
func (c *Conn) applyRows(ctx context.Context, d *db.RowDraft, batch []*db.RowChange) error {
	return c.atomic(ctx, "nsql_row_edit", func() error {
		table, _, err := c.readEditTable(ctx, d.Table.Name)
		if err != nil {
			return fmt.Errorf("重新检查表 %s：%w", d.Table.Name, err)
		}
		if table.Version != d.Table.Version || !slices.Equal(table.Columns, d.Table.Columns) {
			return fmt.Errorf("表 %s 的结构已改变", table.Name)
		}
		for _, ch := range batch {
			if err := ctx.Err(); err != nil {
				return err
			}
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
func (c *Conn) atomic(ctx context.Context, savepoint string, fn func() error) error {

	exec := func(query string) error {
		_, err := c.ExecContext(context.Background(), query)
		return err
	}
	if err := ctx.Err(); err != nil {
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
	stop := db.WatchInterrupt(ctx, c.interrupt)
	err = fn()
	stop()
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		rollbackErr := exec(rollback)
		if outer && rollbackErr == nil {
			rollbackErr = exec(commit)
		}
		return errors.Join(err, rollbackErr)
	}
	return exec(commit)
}
