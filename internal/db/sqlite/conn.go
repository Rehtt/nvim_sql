// Package sqlite 用 ncruces/go-sqlite3 实现 db 包的接口。
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	sqlite "github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"

	"github.com/Rehtt/nvim_sql/internal/db"
)

// Conn 是一条独占的 SQLite 连接。嵌入的 *sql.Conn 供测试直接执行 SQL。
type Conn struct {
	*sql.Conn
	pool *sql.DB
}

var _ interface {
	db.Conn
	db.RowEditor
	db.SchemaEditor
	db.DDLReader
} = (*Conn)(nil)

// Open 打开数据库文件，文件不存在时创建。
func Open(path string) (*Conn, error) {
	pool, err := sql.Open("sqlite3", path)
	if err != nil {
		return nil, err
	}
	conn, err := pool.Conn(context.Background())
	if err != nil {
		pool.Close()
		return nil, err
	}
	return &Conn{conn, pool}, nil
}

func (c *Conn) Close() error {
	return errors.Join(c.Conn.Close(), c.pool.Close())
}

func (c *Conn) Name() string { return "SQLite" }

func (c *Conn) Query(ctx context.Context, query string) (db.Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, interrupted(ctx, err)
	}
	// database/sql keeps the query context until Rows.Close. Each page has its own lifetime.
	lifetime, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(ctx, cancel)
	rows, err := c.QueryContext(lifetime, query)
	stop()
	if err != nil {
		cancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// The driver checks the SQLite prepare tail before stepping the statement.
		if err.Error() == "sqlite3: multiple statements" {
			return nil, fmt.Errorf("每次只能执行一条 SQL，请选中一条再执行")
		}
		return nil, interrupted(ctx, err)
	}
	columns, err := rows.Columns()
	if err != nil {
		rows.Close()
		cancel()
		return nil, interrupted(ctx, err)
	}
	return &queryCursor{rows, columns, make([]any, len(columns)), cancel}, nil
}

type queryCursor struct {
	rows    *sql.Rows
	columns []string
	targets []any
	cancel  context.CancelFunc
}

func (q *queryCursor) Columns() []string { return q.columns }
func (q *queryCursor) Close() error      { defer q.cancel(); return q.rows.Close() }
func (q *queryCursor) Next() ([]any, error) {
	if !q.rows.Next() {
		if err := q.rows.Err(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}
	row := make([]any, len(q.targets))
	for i := range row {
		q.targets[i] = &row[i]
	}
	return row, q.rows.Scan(q.targets...)
}

func (c *Conn) Relations() ([]db.Relation, error) {
	rows, err := c.QueryContext(context.Background(), `SELECT name,type FROM pragma_table_list
 WHERE schema='main' AND type IN ('table','virtual','view') AND name NOT GLOB 'sqlite_*'
 ORDER BY name COLLATE NOCASE, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []db.Relation
	for rows.Next() {
		var r db.Relation
		if err := rows.Scan(&r.Name, &r.Kind); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

func (c *Conn) Columns(relation string) ([]db.Column, error) {
	rows, err := c.QueryContext(context.Background(), `SELECT name, type, hidden != 0 FROM pragma_table_xinfo(?, 'main') WHERE hidden != 1 ORDER BY cid`, relation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []db.Column
	for rows.Next() {
		var col db.Column
		if err := rows.Scan(&col.Name, &col.Decl, &col.Generated); err != nil {
			return nil, err
		}
		list = append(list, col)
	}
	if err := rows.Err(); err != nil || len(list) == 0 {
		return list, err
	}
	rows.Close()
	// Column definitions precede table constraints in CREATE TABLE.
	if t, err := c.tableSQL(relation); err == nil && t != nil && len(t.segments) >= len(list) {
		for i := range list {
			list[i].Comment = t.segComments[i]
		}
	}
	return list, nil
}

func (c *Conn) ForeignKeys(table string) ([]db.ForeignKey, error) {
	rows, err := c.QueryContext(context.Background(), `SELECT id, "table", "from", "to" FROM pragma_foreign_key_list(?, 'main') ORDER BY id, seq`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []db.ForeignKey
	var implicit []int // Keys written as REFERENCES parent without columns.
	last := -1
	for rows.Next() {
		var id int
		var parent, from string
		var to sql.NullString
		if err := rows.Scan(&id, &parent, &from, &to); err != nil {
			return nil, err
		}
		if id != last {
			list = append(list, db.ForeignKey{RefTable: parent})
			last = id
		}
		fk := &list[len(list)-1]
		fk.Columns = append(fk.Columns, from)
		if !to.Valid {
			if len(fk.Columns) == 1 {
				implicit = append(implicit, len(list)-1)
			}
			continue
		}
		fk.RefColumns = append(fk.RefColumns, to.String)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for _, i := range implicit {
		pk, err := c.primaryKey(list[i].RefTable)
		if err != nil {
			return nil, err
		}
		list[i].RefColumns = pk
	}
	// Skip keys whose parent columns cannot be determined.
	return slices.DeleteFunc(list, func(fk db.ForeignKey) bool { return len(fk.RefColumns) != len(fk.Columns) }), nil
}

func (c *Conn) primaryKey(table string) ([]string, error) {
	rows, err := c.QueryContext(context.Background(), `SELECT name FROM pragma_table_info(?, 'main') WHERE pk > 0 ORDER BY pk`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

func (c *Conn) SchemaVersion() (int64, error) {
	var version int64
	err := c.QueryRowContext(context.Background(), "PRAGMA main.schema_version").Scan(&version)
	return version, err
}

func (c *Conn) PreviewQuery(ctx context.Context, relation db.Relation) (string, error) {
	query := "SELECT * FROM main." + quoteName(relation.Name)
	if relation.Kind != "table" {
		return query, nil
	}
	t, err := c.readEditTable(ctx, relation.Name)
	if err != nil {
		return "", err
	}
	return query + t.OrderBy(c.QuoteIdent), nil
}

func (c *Conn) Dialect() db.Dialect { return db.DialectSQLite }
func (c *Conn) Schema() string      { return "main" }

func (c *Conn) QuoteIdent(name string) string { return quoteName(name) }
func (c *Conn) IdentKey(name string) string   { return identKey(name) }

func quoteName(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// SQLite folds only ASCII letters when comparing identifiers.
func identKey(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, name)
}

func (c *Conn) withSavepoint(ctx context.Context, name string, fn func() error) error {
	exec := func(query string) error { _, err := c.ExecContext(context.Background(), query); return err }
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := exec("SAVEPOINT " + name); err != nil {
		return err
	}
	err := fn()
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = exec("RELEASE " + name)
	}
	if err != nil {
		if rollbackErr := exec("ROLLBACK TO " + name); rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
		return errors.Join(err, exec("RELEASE "+name))
	}
	return nil
}

func (q *queryCursor) Fetch(ctx context.Context, yield func([]any) bool) error {
	stop := context.AfterFunc(ctx, q.cancel)
	defer stop()
	err := db.FetchRows(ctx, q.Next, yield)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func interrupted(ctx context.Context, err error) error {
	if ctx.Err() != nil && errors.Is(err, sqlite.INTERRUPT) {
		return ctx.Err()
	}
	return err
}
