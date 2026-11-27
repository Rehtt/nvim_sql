package main

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	sqlite "github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	ast "github.com/rqlite/sql"
)

type editColumn struct {
	name, decl string
	generated  bool
}
type keyPart struct {
	column int
	coll   string
}
type editTable struct {
	name, definition string
	root             int
	columns          []editColumn
	keys             [][]keyPart
}

func readEditTable(conn *sql.Conn, name string) (*editTable, error) {
	ctx := context.Background()
	t := &editTable{}
	err := conn.QueryRowContext(ctx, `SELECT s.name,s.sql,s.rootpage FROM main.sqlite_schema AS s
 JOIN pragma_table_list AS p ON p.name=s.name AND p.schema='main' AND p.type='table'
 WHERE s.type='table' AND s.name=? COLLATE NOCASE AND s.name NOT GLOB 'sqlite_*'`, name).Scan(&t.name, &t.definition, &t.root)
	if err != nil {
		return nil, err
	}
	rows, err := conn.QueryContext(ctx, `SELECT name,type,hidden,pk FROM pragma_table_xinfo(?,'main') ORDER BY cid`, t.name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pkColumn := -1
	for rows.Next() {
		var c editColumn
		var hidden, pk int
		if err := rows.Scan(&c.name, &c.decl, &hidden, &pk); err != nil {
			return nil, err
		}
		if pk == 1 {
			pkColumn = len(t.columns)
		}
		c.generated = hidden != 0
		t.columns = append(t.columns, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = conn.QueryContext(ctx, `SELECT i.name,i.origin,x.cid,x.coll
 FROM pragma_index_list(?,'main') AS i JOIN pragma_index_xinfo(i.name,'main') AS x
 WHERE i."unique" AND NOT i.partial AND x.key ORDER BY (i.origin='pk') DESC,i.seq,x.seqno`, t.name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var index string
	var parts []keyPart
	valid := false
	for rows.Next() {
		var name, origin, coll string
		var cid int
		if err := rows.Scan(&name, &origin, &cid, &coll); err != nil {
			return nil, err
		}
		if name != index || parts == nil {
			if valid {
				t.keys = append(t.keys, parts)
			}
			index, parts, valid = name, []keyPart{}, true
		}
		if origin == "pk" {
			pkColumn = -1
		}
		if cid < 0 || cid >= len(t.columns) || t.columns[cid].generated {
			valid = false
		}
		parts = append(parts, keyPart{cid, coll})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if valid {
		t.keys = append(t.keys, parts)
	}
	// An INTEGER PRIMARY KEY which aliases rowid has no backing index.
	if pkColumn >= 0 {
		t.keys = append([][]keyPart{{{pkColumn, "BINARY"}}}, t.keys...)
	}
	return t, nil
}

// SQLite returns storage classes here without the SQL driver's date/boolean conversions.
// The statement belongs to this dedicated session and is accessed only inside Conn.Raw.
type sqliteCursor struct {
	conn *sql.Conn
	stmt *sqlite.Stmt
}

func (c *sqliteCursor) Close() error {
	return c.conn.Raw(func(any) error { return c.stmt.Close() })
}
func (c *sqliteCursor) read() (row []any, err error) {
	err = c.conn.Raw(func(any) error {
		if !c.stmt.Step() {
			if err := c.stmt.Err(); err != nil {
				return err
			}
			return io.EOF
		}
		row = make([]any, c.stmt.ColumnCount())
		return c.stmt.Columns(row...)
	})
	return
}

var errReadOnly = errors.New("只读查询")

func editableSelect(conn *sql.Conn, query string) (*ast.SelectStatement, *ast.QualifiedTableName) {
	stmt, err := ast.NewParser(strings.NewReader(query)).ParseStatement()
	sel, ok := stmt.(*ast.SelectStatement)
	if err != nil || !ok || sel.WithClause != nil || sel.Compound != nil || sel.Distinct.IsValid() || sel.Group.IsValid() || sel.Having.IsValid() || sel.Window.IsValid() {
		return nil, nil
	}
	source, ok := sel.Source.(*ast.QualifiedTableName)
	if !ok || source.Schema != nil && identifierKey(source.Schema.Name) != "main" {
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
			err := conn.QueryRowContext(context.Background(), `SELECT type='s' FROM pragma_function_list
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

func startEditable(conn *sql.Conn, query string) (*result, error) {
	sel, source := editableSelect(conn, query)
	if sel == nil {
		return nil, nil
	}
	var r *result
	err := withSavepoint(conn, "nsql_preview", func() error {
		if source.Schema == nil {
			var shadowed bool
			err := conn.QueryRowContext(context.Background(), `SELECT EXISTS(SELECT 1 FROM temp.sqlite_schema WHERE name=? COLLATE NOCASE AND type IN ('table','view'))`, source.Name.Name).Scan(&shadowed)
			if err != nil {
				return err
			}
			if shadowed {
				return errReadOnly
			}
		}
		t, err := readEditTable(conn, source.Name.Name)
		if err != nil {
			// Missing or unavailable metadata must still allow the original query to run.
			return errReadOnly
		}
		err = conn.Raw(func(raw any) error {
			db := raw.(driver.Conn).Raw()
			var err error
			r, err = prepareRowResult(conn, db, t, query, sel.From.Offset, source.TableName())
			return err
		})
		if err != nil {
			return err
		}
		// Pin this cursor to the schema snapshot before releasing the short savepoint.
		return r.readPage(0, 0)
	})
	if err != nil {
		r.close()
		if errors.Is(err, errReadOnly) {
			return nil, nil
		}
		return nil, err
	}
	return r, nil
}

// Keep the original projection, aliases and clauses. Append just the omitted
// base columns so every result row and its conflict snapshot come from one step.
func prepareRowResult(conn *sql.Conn, db *sqlite.Conn, table *editTable, query string, from int, alias string) (*result, error) {
	original, tail, err := db.Prepare(query)
	if err != nil {
		return nil, errReadOnly
	}
	defer original.Close()
	if hasStatement(tail) || original.BindCount() != 0 || !original.ReadOnly() {
		return nil, errReadOnly
	}
	n := original.ColumnCount()
	d := &rowDraft{table: table, fields: make([]int, n), snapshotFields: make([]int, len(table.columns)), byRow: make(map[int]*rowChange)}
	for i := range d.snapshotFields {
		d.snapshotFields[i] = -1
	}
	names := make([]string, n)
	for i := range names {
		names[i] = original.ColumnName(i)
		d.fields[i] = -1
		if original.ColumnDatabaseName(i) == "main" && original.ColumnTableName(i) == table.name {
			origin := original.ColumnOriginName(i)
			col := slices.IndexFunc(table.columns, func(c editColumn) bool { return c.name == origin })
			if col >= 0 {
				d.fields[i] = col
				d.snapshotFields[col] = i
			}
		}
	}
	var missing []string
	for i, field := range d.snapshotFields {
		if field >= 0 {
			continue
		}
		d.snapshotFields[i] = n + len(missing)
		missing = append(missing, quoteName(alias)+"."+quoteName(table.columns[i].name))
	}
	readSQL := query
	if len(missing) > 0 {
		runes := []rune(query)
		if from < 0 || from+4 > len(runes) || !strings.EqualFold(string(runes[from:from+4]), "FROM") || !utf8.ValidString(query) {
			return nil, errReadOnly
		}
		readSQL = string(runes[:from]) + ", " + strings.Join(missing, ", ") + " " + string(runes[from:])
	}
	stmt, _, err := db.Prepare(readSQL)
	if err != nil {
		return nil, errReadOnly
	}
	if stmt.ColumnCount() != n+len(missing) {
		stmt.Close()
		return nil, errReadOnly
	}
	for i, field := range d.snapshotFields {
		if stmt.ColumnDatabaseName(field) != "main" || stmt.ColumnTableName(field) != table.name || stmt.ColumnOriginName(field) != table.columns[i].name {
			stmt.Close()
			return nil, errReadOnly
		}
	}
	return &result{query: query, columns: names, rows: &sqliteCursor{conn, stmt}, edit: d}, nil
}
