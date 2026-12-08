package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Rehtt/nvim_sql/internal/db"
)

// readEditTable 读取普通表的全部列和可定位行的唯一键。
func (c *Conn) readEditTable(ctx context.Context, name string) (*db.Table, error) {
	t := &db.Table{}
	err := c.pool.QueryRow(ctx, `SELECT c.relname FROM pg_class c
 JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = $1 AND c.relname = $2 AND c.relkind IN ('r', 'p')`, c.schema, name).Scan(&t.Name)
	if err != nil {
		return nil, err
	}
	cols, err := c.columnInfo(ctx, t.Name)
	if err != nil {
		return nil, err
	}
	var version strings.Builder
	for _, col := range cols {
		t.Columns = append(t.Columns, col.Column)
		def := "<none>"
		if col.Default != nil {
			def = *col.Default
		}
		fmt.Fprintf(&version, "%q %q %t %t %t %q;", col.Name, col.Decl, col.Generated, col.Identity, col.NotNull, def)
	}
	indexes, err := c.uniqueIndexes(ctx, t.Name)
	if err != nil {
		return nil, err
	}
	for _, idx := range indexes {
		stable := true
		key := make([]db.KeyPart, 0, len(idx.columns))
		for _, name := range idx.columns {
			i := slices.IndexFunc(t.Columns, func(col db.Column) bool { return col.Name == name })
			if i < 0 {
				key = nil
				break
			}
			stable = stable && cols[i].NotNull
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
	return t, nil
}

type uniqueIndex struct {
	name               string
	primary, constrain bool // constrain 表示索引由 PRIMARY KEY 或 UNIQUE 约束创建
	columns            []string
}

// uniqueIndexes 列出可用于定位行的唯一索引，主键在前。部分索引和表达式索引不能唯一确定整列的值，不计入。
func (c *Conn) uniqueIndexes(ctx context.Context, table string) ([]uniqueIndex, error) {
	rows, err := c.pool.Query(ctx, `SELECT ic.relname, ix.indisprimary,
 EXISTS (SELECT 1 FROM pg_constraint k WHERE k.conindid = ix.indexrelid AND k.contype IN ('p', 'u')), a.attname
 FROM pg_index ix
 JOIN pg_class ic ON ic.oid = ix.indexrelid
 JOIN pg_class tc ON tc.oid = ix.indrelid
 JOIN pg_namespace n ON n.oid = tc.relnamespace
 CROSS JOIN LATERAL unnest(ix.indkey::int2[]) WITH ORDINALITY AS k(attnum, ord)
 JOIN pg_attribute a ON a.attrelid = tc.oid AND a.attnum = k.attnum
 WHERE n.nspname = $1 AND tc.relname = $2 AND ix.indisunique AND ix.indisvalid
  AND ix.indpred IS NULL AND ix.indexprs IS NULL AND k.ord <= ix.indnkeyatts
 ORDER BY NOT ix.indisprimary, ic.relname, k.ord`, c.schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []uniqueIndex
	for rows.Next() {
		var idx uniqueIndex
		var column string
		if err := rows.Scan(&idx.name, &idx.primary, &idx.constrain, &column); err != nil {
			return nil, err
		}
		if len(list) == 0 || list[len(list)-1].name != idx.name {
			list = append(list, idx)
		}
		list[len(list)-1].columns = append(list[len(list)-1].columns, column)
	}
	return list, rows.Err()
}

// 没有 GROUP BY 时，聚合函数会把整张表合成一行。
var aggregates = []string{"avg", "bit_and", "bit_or", "bit_xor", "bool_and", "bool_or", "count", "every", "string_agg", "array_agg",
	"json_agg", "jsonb_agg", "json_object_agg", "jsonb_object_agg", "xmlagg", "max", "min", "sum", "range_agg", "range_intersect_agg",
	"stddev", "stddev_pop", "stddev_samp", "variance", "var_pop", "var_samp", "corr", "covar_pop", "covar_samp", "mode", "any_value",
	"percentile_cont", "percentile_disc", "regr_avgx", "regr_avgy", "regr_count", "regr_intercept", "regr_r2", "regr_slope",
	"regr_sxx", "regr_sxy", "regr_syy"}

// walk 深度优先遍历语法树，fn 返回 false 时终止。
func walk(m protoreflect.Message, fn func(proto any) bool) bool {
	if !fn(m.Interface()) {
		return false
	}
	ok := true
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList() && fd.Message() != nil:
			l := v.List()
			for i := 0; i < l.Len(); i++ {
				if ok = walk(l.Get(i).Message(), fn); !ok {
					return false
				}
			}
		case !fd.IsList() && !fd.IsMap() && fd.Message() != nil:
			ok = walk(v.Message(), fn)
		}
		return ok
	})
	return ok
}

func stringOf(n *pg_query.Node) (string, bool) {
	s := n.GetString_()
	return s.GetSval(), s != nil
}

// editableSelect 用 PostgreSQL 语法树识别单表 SELECT。
func editableSelect(query string) (*pg_query.ParseResult, *pg_query.SelectStmt, *pg_query.RangeVar) {
	tree, err := pgquery.Parse(query)
	if err != nil || len(tree.Stmts) != 1 {
		return nil, nil, nil
	}
	sel := tree.Stmts[0].Stmt.GetSelectStmt()
	if sel == nil || sel.Op != pg_query.SetOperation_SETOP_NONE || sel.WithClause != nil || len(sel.DistinctClause) > 0 || sel.IntoClause != nil ||
		len(sel.GroupClause) > 0 || sel.HavingClause != nil || len(sel.WindowClause) > 0 || len(sel.ValuesLists) > 0 ||
		len(sel.LockingClause) > 0 || len(sel.TargetList) == 0 || len(sel.FromClause) != 1 {
		return nil, nil, nil
	}
	table := sel.FromClause[0].GetRangeVar()
	if table == nil || table.Catalogname != "" || !table.Inh || table.Relpersistence == "t" || table.Alias != nil && len(table.Alias.Colnames) > 0 {
		return nil, nil, nil
	}
	readOnly := !walk(sel.ProtoReflect(), func(n any) bool {
		switch x := n.(type) {
		case *pg_query.SubLink, *pg_query.ParamRef:
			return false
		case *pg_query.FuncCall:
			if x.Over != nil || x.AggStar || x.AggDistinct || x.AggFilter != nil || x.AggWithinGroup || len(x.AggOrder) > 0 {
				return false
			}
			if len(x.Funcname) > 0 {
				name, _ := stringOf(x.Funcname[len(x.Funcname)-1])
				if slices.Contains(aggregates, strings.ToLower(name)) {
					return false
				}
			}
		}
		return true
	})
	if readOnly {
		return nil, nil, nil
	}
	return tree, sel, table
}

func (c *Conn) QueryEditable(ctx context.Context, query string) (db.Cursor, *db.RowDraft, error) {
	cur, d, err := c.queryEditable(ctx, query)
	return cur, d, interrupted(ctx, err)
}
func (c *Conn) queryEditable(ctx context.Context, query string) (db.Cursor, *db.RowDraft, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	defer db.WatchInterrupt(ctx, c.pg.CancelRequest)()
	tree, sel, table := editableSelect(query)
	if sel == nil {
		return nil, nil, nil
	}
	if table.Schemaname != "" {
		if table.Schemaname != c.schema {
			return nil, nil, nil
		}
	} else {
		// 用户可能用 SET search_path 改变了不带限定的表名的解析结果。
		cur, err := c.queryParams("SELECT to_regclass($1)::oid::text, to_regclass($2)::oid::text", []any{quoteName(table.Relname), c.qualified(table.Relname)})
		if err != nil {
			return nil, nil, nil
		}
		row, err := cur.Next()
		cur.Close()
		if err != nil || row[0] == nil || row[0] != row[1] {
			return nil, nil, nil
		}
	}
	t, err := c.readEditTable(ctx, table.Relname)
	if err != nil {
		return nil, nil, nil
	}
	alias := table.Relname
	if table.Alias != nil {
		alias = table.Alias.Aliasname
	}
	fields, ok := mapFields(sel, t, alias)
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
			ref := pg_query.MakeColumnRefNode([]*pg_query.Node{pg_query.MakeStrNode(alias), pg_query.MakeStrNode(t.Columns[i].Name)}, -1)
			sel.TargetList = append(sel.TargetList, pg_query.MakeResTargetNodeWithNameAndVal(fmt.Sprintf("__nsql_%d", missing), ref, -1))
			missing++
		}
	}
	readSQL := query
	if missing > 0 {
		if readSQL, err = pgquery.Deparse(tree); err != nil {
			return nil, nil, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	mrr := c.pg.Exec(context.Background(), readSQL)
	if !mrr.NextResult() {
		mrr.Close()
		return nil, nil, nil
	}
	cur := newCursor(mrr.ResultReader(), mrr)
	if len(cur.columns) != n+missing {
		cur.Close()
		return nil, nil, nil
	}
	cur.interrupt = c.pg.CancelRequest
	cur.columns = cur.columns[:n]
	return cur, db.NewRowDraft(t, fields, snapshot), nil
}

// mapFields 按语法树把结果列映射到基表列。* 展开为全部列。
func mapFields(sel *pg_query.SelectStmt, t *db.Table, alias string) ([]int, bool) {
	var fields []int
	all := func() {
		for i := range t.Columns {
			fields = append(fields, i)
		}
	}
	for _, node := range sel.TargetList {
		target := node.GetResTarget()
		if target == nil || target.Val == nil {
			return nil, false
		}
		ref := target.Val.GetColumnRef()
		if ref == nil || len(target.Indirection) > 0 {
			fields = append(fields, -1)
			continue
		}
		parts := ref.Fields
		if len(parts) > 2 {
			return nil, false
		}
		if len(parts) == 2 {
			if q, ok := stringOf(parts[0]); !ok || q != alias {
				return nil, false
			}
			parts = parts[1:]
		}
		if parts[0].GetAStar() != nil {
			all()
			continue
		}
		name, _ := stringOf(parts[0])
		fields = append(fields, slices.IndexFunc(t.Columns, func(c db.Column) bool { return c.Name == name }))
	}
	return fields, true
}

func (c *Conn) Literal(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		return "'" + strings.ReplaceAll(x, "'", "''") + "'"
	case []byte:
		return fmt.Sprintf(`'\x%x'::bytea`, x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		s := floatText(x)
		if strings.ContainsAny(s, "NI") {
			return "'" + s + "'::float8"
		}
		return s
	default:
		panic(fmt.Sprintf("unexpected PostgreSQL value %T", v))
	}
}

type valueRenderer func(any) string

func parameters(args *[]any) valueRenderer {
	return func(v any) string {
		*args = append(*args, v)
		return "$" + strconv.Itoa(len(*args))
	}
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
	if len(names) == 0 {
		return "INSERT INTO " + table + " DEFAULT VALUES;"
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
	cur, err := c.queryParams(query, args)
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
		table, err := c.readEditTable(ctx, d.Table.Name)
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
			cur, err := c.queryParams(c.statement(d, ch, parameters(&args)), args)
			if err != nil {
				return fmt.Errorf("%s：%w", label, err)
			}
			tag, err := cur.rr.Close()
			if err != nil {
				return fmt.Errorf("%s：%w", label, err)
			}
			if n := tag.RowsAffected(); n != 1 {
				return fmt.Errorf("%s：直接影响 %d 行，预期 1 行", label, n)
			}
		}
		return nil
	})
}
