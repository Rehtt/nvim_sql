package sqlite

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	sqlite "github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	ast "github.com/rqlite/sql"

	"github.com/Rehtt/nvim_sql/internal/db"
)

func (c *Conn) raw(fn func(*sqlite.Conn) error) error {
	return c.Raw(func(raw any) error { return fn(raw.(driver.Conn).Raw()) })
}

func tableVersion(root int, definition string) string {
	return strconv.Itoa(root) + "\x00" + definition
}

func (c *Conn) readEditTable(ctx context.Context, name string) (*db.Table, error) {

	t := &db.Table{}
	var definition string
	var root int
	err := c.QueryRowContext(ctx, `SELECT s.name,s.sql,s.rootpage FROM main.sqlite_schema AS s
 JOIN pragma_table_list AS p ON p.name=s.name AND p.schema='main' AND p.type='table'
 WHERE s.type='table' AND s.name=? COLLATE NOCASE AND s.name NOT GLOB 'sqlite_*'`, name).Scan(&t.Name, &definition, &root)
	if err != nil {
		return nil, err
	}
	t.Version = tableVersion(root, definition)
	rows, err := c.QueryContext(ctx, `SELECT name,type,hidden,pk,"notnull" FROM pragma_table_xinfo(?,'main') ORDER BY cid`, t.Name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pkColumn := -1
	var notNull []bool
	for rows.Next() {
		var col db.Column
		var hidden, pk int
		var required bool
		if err := rows.Scan(&col.Name, &col.Decl, &hidden, &pk, &required); err != nil {
			return nil, err
		}
		if pk == 1 {
			pkColumn = len(t.Columns)
		}
		notNull = append(notNull, required)
		col.Generated = hidden != 0
		t.Columns = append(t.Columns, col)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = c.QueryContext(ctx, `SELECT i.name,i.origin,x.cid,x.coll
 FROM pragma_index_list(?,'main') AS i JOIN pragma_index_xinfo(i.name,'main') AS x
 WHERE i."unique" AND NOT i.partial AND x.key ORDER BY (i.origin='pk') DESC,i.seq,x.seqno`, t.Name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var index string
	var parts []db.KeyPart
	valid, stable, editable := false, false, false
	finishIndex := func() {
		if !valid {
			return
		}
		if editable {
			t.Keys = append(t.Keys, parts)
		}
		if stable && t.OrderKey == nil {
			t.OrderKey = parts
		}
	}
	for rows.Next() {
		var name, origin, coll string
		var cid int
		if err := rows.Scan(&name, &origin, &cid, &coll); err != nil {
			return nil, err
		}
		if name != index || parts == nil {
			finishIndex()
			stable, editable = true, true
			index, parts, valid = name, []db.KeyPart{}, true
		}
		if origin == "pk" {
			pkColumn = -1
		}
		if cid < 0 || cid >= len(t.Columns) {
			valid = false
		} else {
			stable = stable && (origin == "pk" || notNull[cid])
			editable = editable && !t.Columns[cid].Generated
		}
		parts = append(parts, db.KeyPart{Column: cid, Coll: coll})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	finishIndex()
	// An INTEGER PRIMARY KEY which aliases rowid has no backing index.
	if pkColumn >= 0 {
		t.OrderKey = []db.KeyPart{{Column: pkColumn}}
		t.Keys = append([][]db.KeyPart{{{Column: pkColumn, Coll: "BINARY"}}}, t.Keys...)
	}
	return t, nil
}

// stmtCursor returns storage classes without the SQL driver's date/boolean conversions.
// The statement belongs to this dedicated session and is accessed only inside Conn.Raw.
// The first row is read on creation so the cursor pins its schema snapshot.
type stmtCursor struct {
	conn    *Conn
	stmt    *sqlite.Stmt
	columns []string
	first   []any
	err     error
	started bool
}

func (s *stmtCursor) Columns() []string { return s.columns }
func (s *stmtCursor) Close() error {
	return s.conn.raw(func(*sqlite.Conn) error { return s.stmt.Close() })
}
func (s *stmtCursor) step(ctx context.Context) (row []any, err error) {
	err = s.conn.raw(func(raw *sqlite.Conn) error {
		defer raw.SetInterrupt(raw.SetInterrupt(ctx))
		if !s.stmt.Step() {
			if err := s.stmt.Err(); err != nil {
				return err
			}
			return io.EOF
		}
		row = make([]any, s.stmt.ColumnCount())
		return s.stmt.Columns(row...)
	})
	return
}
func (s *stmtCursor) next(ctx context.Context) ([]any, error) {
	if !s.started {
		s.started = true
		return s.first, s.err
	}
	if s.err != nil {
		return nil, s.err
	}
	return s.step(ctx)
}

var errReadOnly = errors.New("只读查询")

func (c *Conn) editableSelect(ctx context.Context, query string) (*ast.SelectStatement, *ast.QualifiedTableName) {
	stmt, err := ast.NewParser(strings.NewReader(query)).ParseStatement()
	sel, ok := stmt.(*ast.SelectStatement)
	if err != nil || !ok || sel.WithClause != nil || sel.Compound != nil || sel.Distinct.IsValid() || sel.Group.IsValid() || sel.Having.IsValid() || sel.Window.IsValid() {
		return nil, nil
	}
	source, ok := sel.Source.(*ast.QualifiedTableName)
	if !ok || source.Schema != nil && identKey(source.Schema.Name) != "main" {
		return nil, nil
	}
	// Resolve function arity in SQLite itself (e.g. max(x) vs max(x,y)).
	_, err = ast.Walk(ast.VisitFunc(func(n ast.Node) (ast.Node, error) {
		switch x := n.(type) {
		case *ast.SelectStatement:
			if x != sel {
				return nil, errReadOnly
			}
		case *ast.BinaryExpr:
			// SQLite expands "IN table" to a subquery over that table.
			if x.Op == ast.IN || x.Op == ast.NOTIN {
				if _, list := x.Y.(*ast.ExprList); !list {
					return nil, errReadOnly
				}
			}
		case *ast.Call:
			if x.Over != nil || x.Filter != nil {
				return nil, errReadOnly
			}
			var scalar bool
			err := c.QueryRowContext(ctx, `SELECT type='s' FROM pragma_function_list
    WHERE name=? COLLATE NOCASE AND narg IN (?,-1) ORDER BY narg DESC,builtin LIMIT 1`, x.Name.Name, len(x.Args)).Scan(&scalar)
			if err != nil || !scalar {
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

func (c *Conn) QueryEditable(ctx context.Context, query string) (db.Cursor, *db.RowDraft, error) {
	cur, d, err := c.queryEditable(ctx, query)
	return cur, d, interrupted(ctx, err)
}
func (c *Conn) queryEditable(ctx context.Context, query string) (db.Cursor, *db.RowDraft, error) {
	sel, source := c.editableSelect(ctx, query)
	if sel == nil {
		return nil, nil, nil
	}
	var cursor *stmtCursor
	var draft *db.RowDraft
	err := c.withSavepoint(ctx, "nsql_preview", func() error {
		if source.Schema == nil {
			var shadowed bool
			err := c.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM temp.sqlite_schema WHERE name=? COLLATE NOCASE AND type IN ('table','view'))`, source.Name.Name).Scan(&shadowed)
			if err != nil {
				return err
			}
			if shadowed {
				return errReadOnly
			}
		}
		t, err := c.readEditTable(ctx, source.Name.Name)
		if err != nil {
			// Missing or unavailable metadata must still allow the original query to run.
			return errReadOnly
		}
		err = c.raw(func(raw *sqlite.Conn) error {
			defer raw.SetInterrupt(raw.SetInterrupt(ctx))
			var err error
			cursor, draft, err = c.prepareRows(raw, t, query, sel.From.Offset, source.TableName())
			return err
		})
		if err != nil {
			return err
		}
		// Pin this cursor to the schema snapshot before releasing the short savepoint.
		cursor.first, cursor.err = cursor.step(ctx)
		if cursor.err != nil && cursor.err != io.EOF {
			return cursor.err
		}
		return nil
	})
	if err != nil {
		if cursor != nil {
			cursor.Close()
		}
		if errors.Is(err, errReadOnly) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	return cursor, draft, nil
}

// Keep the original projection, aliases and clauses. Append just the omitted
// base columns so every result row and its conflict snapshot come from one step.
func (c *Conn) prepareRows(raw *sqlite.Conn, table *db.Table, query string, from int, alias string) (*stmtCursor, *db.RowDraft, error) {
	original, tail, err := raw.Prepare(query)
	if err != nil {
		return nil, nil, errReadOnly
	}
	defer original.Close()
	if db.HasStatement(tail) || original.BindCount() != 0 || !original.ReadOnly() {
		return nil, nil, errReadOnly
	}
	n := original.ColumnCount()
	fields := make([]int, n)
	snapshot := make([]int, len(table.Columns))
	for i := range snapshot {
		snapshot[i] = -1
	}
	names := make([]string, n)
	for i := range names {
		names[i] = original.ColumnName(i)
		fields[i] = -1
		if original.ColumnDatabaseName(i) == "main" && original.ColumnTableName(i) == table.Name {
			origin := original.ColumnOriginName(i)
			col := slices.IndexFunc(table.Columns, func(c db.Column) bool { return c.Name == origin })
			if col >= 0 {
				fields[i] = col
				snapshot[col] = i
			}
		}
	}
	var missing []string
	for i, field := range snapshot {
		if field >= 0 {
			continue
		}
		snapshot[i] = n + len(missing)
		missing = append(missing, quoteName(alias)+"."+quoteName(table.Columns[i].Name))
	}
	readSQL := query
	if len(missing) > 0 {
		runes := []rune(query)
		if from < 0 || from+4 > len(runes) || !strings.EqualFold(string(runes[from:from+4]), "FROM") || !utf8.ValidString(query) {
			return nil, nil, errReadOnly
		}
		readSQL = string(runes[:from]) + ", " + strings.Join(missing, ", ") + " " + string(runes[from:])
	}
	stmt, _, err := raw.Prepare(readSQL)
	if err != nil {
		return nil, nil, errReadOnly
	}
	if stmt.ColumnCount() != n+len(missing) {
		stmt.Close()
		return nil, nil, errReadOnly
	}
	for i, field := range snapshot {
		if stmt.ColumnDatabaseName(field) != "main" || stmt.ColumnTableName(field) != table.Name || stmt.ColumnOriginName(field) != table.Columns[i].Name {
			stmt.Close()
			return nil, nil, errReadOnly
		}
	}
	return &stmtCursor{conn: c, stmt: stmt, columns: names}, db.NewRowDraft(table, fields, snapshot), nil
}

func (c *Conn) Literal(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		if strings.ContainsAny(x, "\x00\r\n\t") || !utf8.ValidString(x) {
			return fmt.Sprintf("CAST(X'%X' AS TEXT)", []byte(x))
		}
		return "'" + strings.ReplaceAll(x, "'", "''") + "'"
	case []byte:
		return fmt.Sprintf("X'%X'", x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		if math.IsInf(x, 1) {
			return "1e999"
		}
		if math.IsInf(x, -1) {
			return "-1e999"
		}
		s := strconv.FormatFloat(x, 'g', -1, 64)
		if !strings.ContainsAny(s, ".eE") {
			s += ".0"
		}
		return s
	default:
		panic("unexpected SQLite storage class")
	}
}

type valueRenderer func(any) string

func parameters(args *[]any) valueRenderer {
	return func(v any) string { *args = append(*args, v); return "?" }
}

func predicate(d *db.RowDraft, c *db.RowChange, value valueRenderer) string {
	var parts []string
	for _, k := range c.Key {
		col := quoteName(d.Table.Columns[k.Column].Name)
		parts = append(parts, col+" COLLATE "+quoteName(k.Coll)+" = "+value(c.Original[k.Column]))
	}
	return strings.Join(parts, " AND ")
}

func statement(d *db.RowDraft, c *db.RowChange, value valueRenderer) string {
	table := "main." + quoteName(d.Table.Name)
	if c.Deleted {
		return "DELETE FROM " + table + " WHERE " + predicate(d, c, value) + ";"
	}
	var names, values, assignments []string
	for i, col := range d.Table.Columns {
		v, ok := c.Values[i]
		if !ok {
			continue
		}
		name := quoteName(col.Name)
		expr := value(v)
		names = append(names, name)
		values = append(values, expr)
		assignments = append(assignments, name+" = "+expr)
	}
	if c.Row >= 0 {
		return "UPDATE OR ABORT " + table + " SET " + strings.Join(assignments, ", ") + " WHERE " + predicate(d, c, value) + ";"
	}
	if len(names) == 0 {
		return "INSERT OR ABORT INTO " + table + " DEFAULT VALUES;"
	}
	return "INSERT OR ABORT INTO " + table + " (" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(values, ", ") + ");"
}

func (c *Conn) RowSQL(d *db.RowDraft, change *db.RowChange) string {
	return statement(d, change, c.Literal)
}

func bindValue(s *sqlite.Stmt, i int, v any) error {
	switch x := v.(type) {
	case nil:
		return s.BindNull(i)
	case int64:
		return s.BindInt64(i, x)
	case float64:
		return s.BindFloat(i, x)
	case string:
		return s.BindText(i, x)
	case []byte:
		return s.BindBlob(i, x)
	default:
		panic("unexpected SQLite storage class")
	}
}

func (c *Conn) verifyRow(ctx context.Context, d *db.RowDraft, change *db.RowChange) error {
	var args []any
	query := "SELECT * FROM main." + quoteName(d.Table.Name) + " WHERE " + predicate(d, change, parameters(&args))
	return c.raw(func(raw *sqlite.Conn) error {
		defer raw.SetInterrupt(raw.SetInterrupt(ctx))
		s, _, err := raw.Prepare(query)
		if err != nil {
			return err
		}
		defer s.Close()
		for i, v := range args {
			if err := bindValue(s, i+1, v); err != nil {
				return err
			}
		}
		if !s.Step() {
			if err := s.Err(); err != nil {
				return err
			}
			return fmt.Errorf("原行已消失或唯一键已改变")
		}
		got := make([]any, len(d.Table.Columns))
		if err := s.Columns(got...); err != nil {
			return err
		}
		for i, v := range got {
			if !db.SameValue(v, change.Original[i]) {
				return fmt.Errorf("字段 %s 已变更", d.Table.Columns[i].Name)
			}
		}
		if s.Step() {
			return fmt.Errorf("原键命中多行")
		}
		return s.Err()
	})
}

// RAISE(ROLLBACK) in a trigger can roll back a transaction even through a
// savepoint and OR ABORT. Check each distinct statement's compiled program
// (including nested trigger programs) before running it in a user's transaction.
func (c *Conn) checkTransactionRollback(ctx context.Context, query string) error {
	return c.raw(func(raw *sqlite.Conn) error {
		defer raw.SetInterrupt(raw.SetInterrupt(ctx))
		s, _, err := raw.Prepare("EXPLAIN " + query)
		if err != nil {
			return err
		}
		defer s.Close()
		for s.Step() {
			op := s.ColumnText(1)
			// SQLite's Halt/HaltIfNull use P2=OE_Rollback (1) for transaction rollback.
			if (op == "Halt" || op == "HaltIfNull") && s.ColumnInt(2) != 0 && s.ColumnInt(3) == 1 {
				return fmt.Errorf("此操作可能触发整笔事务回滚，请先结束外层事务")
			}
		}
		return s.Err()
	})
}

func (c *Conn) ApplyRows(ctx context.Context, d *db.RowDraft, batch []*db.RowChange) error {
	return interrupted(ctx, c.applyRows(ctx, d, batch))
}
func (c *Conn) applyRows(ctx context.Context, d *db.RowDraft, batch []*db.RowChange) error {
	var outer bool
	if err := c.raw(func(raw *sqlite.Conn) error {
		outer = !raw.GetAutocommit()
		return nil
	}); err != nil {
		return err
	}
	return c.withSavepoint(ctx, "nsql_row_edit", func() error {
		table, err := c.readEditTable(ctx, d.Table.Name)
		if err != nil {
			return fmt.Errorf("重新检查表 %s：%w", d.Table.Name, err)
		}
		if table.Version != d.Table.Version || !slices.Equal(table.Columns, d.Table.Columns) {
			return fmt.Errorf("表 %s 的结构已改变", table.Name)
		}
		checked := make(map[string]bool)
		var deferredSince string
		for _, change := range batch {
			if err := ctx.Err(); err != nil {
				return err
			}
			label := fmt.Sprintf("新增行 %d", -change.Row)
			if change.Row >= 0 {
				label = fmt.Sprintf("结果第 %d 行", change.Row+1)
				if !slices.ContainsFunc(table.Keys, func(k []db.KeyPart) bool { return slices.Equal(k, change.Key) }) {
					return fmt.Errorf("%s：原唯一键已失效", label)
				}
				if err := c.verifyRow(ctx, d, change); err != nil {
					return fmt.Errorf("%s：%w", label, err)
				}
			}
			var args []any
			query := statement(d, change, parameters(&args))
			if outer && !checked[query] {
				if err := c.checkTransactionRollback(ctx, query); err != nil {
					return fmt.Errorf("%s：%w", label, err)
				}
				checked[query] = true
			}
			writeCtx := ctx
			if outer {
				writeCtx = context.WithoutCancel(ctx)
			}
			affected, err := c.ExecContext(writeCtx, query, args...)
			if err != nil {
				return fmt.Errorf("%s：%w", label, err)
			}
			n, err := affected.RowsAffected()
			if err != nil {
				return fmt.Errorf("%s：%w", label, err)
			}
			if n != 1 {
				return fmt.Errorf("%s：直接影响 %d 行，预期 1 行", label, n)
			}
			// Deferred constraints can be repaired by later rows in this batch.
			// In an outer transaction SQLite checks them at the user's COMMIT.
			if !outer {
				err := c.raw(func(raw *sqlite.Conn) error {
					pending, _, err := raw.Status(sqlite.DBSTATUS_DEFERRED_FKS, false)
					if pending == 0 {
						deferredSince = ""
					} else if deferredSince == "" {
						deferredSince = label
					}
					return err
				})
				if err != nil {
					return err
				}
			}
		}
		if deferredSince != "" {
			return fmt.Errorf("从%s起仍有未满足的延迟外键约束：%w", deferredSince, sqlite.CONSTRAINT_FOREIGNKEY)
		}
		return nil
	})
}

func (s *stmtCursor) Fetch(ctx context.Context, yield func([]any) bool) error {
	err := db.FetchRows(ctx, func() ([]any, error) { return s.next(ctx) }, yield)
	return interrupted(ctx, err)
}
