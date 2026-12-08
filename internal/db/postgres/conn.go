// Package postgres 用 pgx 实现 db 包的接口。
//
// PostgreSQL 的一条连接在读取结果集期间不能执行其他语句，而工作台分页时会一直持有游标。
// 因此用户 SQL、行编辑和结构修改走独占的会话连接，结构树、补全和表元数据走连接池中的
// 其他连接。会话连接直接使用 pgconn：用户 SQL 走简单查询协议，带参数的内部语句走扩展协议，
// 参数以文本传递并由服务器推断类型，结果一律是文本格式。元数据固定读取配置中的 schema，
// 生成的 SQL 也都带上 schema 限定。
package postgres

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Rehtt/nvim_sql/internal/db"
)

// Options 是连接参数。
type Options struct {
	Host     string
	Port     int
	User     string
	Password string
	Database string
	Schema   string
	// Dial 非空时替代直接 TCP 拨号，用于 SSH 隧道。
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// OnClose 在连接关闭或打开失败后调用。
	OnClose func() error
}

// Conn 是一个 PostgreSQL 会话。
type Conn struct {
	pg        *pgconn.PgConn
	pool      *pgxpool.Pool
	schema    string
	onClose   func() error
	closeOnce sync.Once
	closeErr  error
}

var _ interface {
	db.Conn
	db.RowEditor
	db.SchemaEditor
	db.DDLReader
} = (*Conn)(nil)

func Open(o Options) (_ *Conn, err error) {
	if o.OnClose != nil {
		defer func() {
			if err != nil {
				err = errors.Join(err, o.OnClose())
			}
		}()
	}
	dsn := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(o.User, o.Password),
		Host:     net.JoinHostPort(o.Host, strconv.Itoa(o.Port)),
		Path:     "/" + o.Database,
		RawQuery: url.Values{"connect_timeout": {"10"}, "search_path": {quoteName(o.Schema)}}.Encode(),
	}
	cfg, err := pgxpool.ParseConfig(dsn.String())
	if err != nil {
		return nil, err
	}
	if o.Dial != nil {
		cfg.ConnConfig.DialFunc = o.Dial
		cfg.ConnConfig.LookupFunc = lookupOnDial
	}
	cfg.MaxConns = 2
	ctx := context.Background()
	pg, err := pgconn.ConnectConfig(ctx, cfg.ConnConfig.Config.Copy())
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err == nil {
		err = pool.Ping(ctx)
	}
	if err != nil {
		pg.Close(ctx)
		if pool != nil {
			pool.Close()
		}
		return nil, err
	}
	if pg.ParameterStatus("standard_conforming_strings") != "on" {
		pg.Close(ctx)
		pool.Close()
		return nil, errors.New("需要 standard_conforming_strings=on")
	}
	return &Conn{pg: pg, pool: pool, schema: o.Schema, onClose: o.OnClose}, nil
}

// ListDatabases 连到 postgres 库并返回允许连接的非模板数据库名。
func ListDatabases(o Options) ([]string, error) {
	dsn := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(o.User, o.Password),
		Host:     net.JoinHostPort(o.Host, strconv.Itoa(o.Port)),
		Path:     "/postgres",
		RawQuery: url.Values{"connect_timeout": {"10"}}.Encode(),
	}
	cfg, err := pgconn.ParseConfig(dsn.String())
	if err != nil {
		return nil, err
	}
	if o.Dial != nil {
		cfg.DialFunc = o.Dial
		cfg.LookupFunc = lookupOnDial
	}
	ctx := context.Background()
	pg, err := pgconn.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer pg.Close(ctx)
	res, err := pg.Exec(ctx, "SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate ORDER BY datname").ReadAll()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, r := range res {
		for _, row := range r.Rows {
			names = append(names, string(row[0]))
		}
	}
	return names, nil
}

// lookupOnDial 保留主机名，由自定义拨号函数在远端解析。
func lookupOnDial(_ context.Context, host string) ([]string, error) {
	return []string{host}, nil
}

func (c *Conn) Close() error {
	c.closeOnce.Do(func() {
		c.closeErr = c.pg.Close(context.Background())
		c.pool.Close()
		if c.onClose != nil {
			c.closeErr = errors.Join(c.closeErr, c.onClose())
		}
	})
	return c.closeErr
}

func (c *Conn) Name() string               { return "PostgreSQL" }
func (c *Conn) Dialect() db.Dialect        { return db.DialectPostgres }
func (c *Conn) Schema() string             { return c.schema }
func (c *Conn) QuoteIdent(n string) string { return quoteName(n) }

// IdentKey 不区分大小写。PostgreSQL 的带引号标识符区分大小写，但仅大小写不同的名字很少见，
// 补全按同一个名称处理。
func (c *Conn) IdentKey(name string) string { return strings.ToLower(name) }

func quoteName(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func (c *Conn) qualified(table string) string {
	return quoteName(c.schema) + "." + quoteName(table)
}

// exec 在会话连接上用简单查询协议执行不带参数的语句。
func (c *Conn) exec(query string) error {
	_, err := c.pg.Exec(context.Background(), query).ReadAll()
	return err
}

// Query 用简单查询协议执行用户 SQL，只读取第一个结果集。
func (c *Conn) Query(ctx context.Context, query string) (db.Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, interrupted(ctx, err)
	}
	defer db.WatchInterrupt(ctx, c.pg.CancelRequest)()
	mrr := c.pg.Exec(context.Background(), query)
	if !mrr.NextResult() {
		if err := mrr.Close(); err != nil {
			return nil, interrupted(ctx, err)
		}
		return emptyCursor{}, nil
	}
	q := newCursor(mrr.ResultReader(), mrr)
	q.interrupt = c.pg.CancelRequest
	return q, nil
}

// emptyCursor 是没有任何结果集的游标。
type emptyCursor struct{}

func (emptyCursor) Columns() []string    { return nil }
func (emptyCursor) Next() ([]any, error) { return nil, io.EOF }
func (emptyCursor) Close() error         { return nil }

// queryParams 用扩展协议执行带参数的单条语句，参数按文本传递。
func (c *Conn) queryParams(query string, args []any) (*cursor, error) {
	values := make([][]byte, len(args))
	for i, a := range args {
		v, err := paramText(a)
		if err != nil {
			return nil, err
		}
		values[i] = v
	}
	rr := c.pg.ExecParams(context.Background(), query, values, nil, nil, nil)
	return newCursor(rr, nil), nil
}

func paramText(v any) ([]byte, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case string:
		if strings.ContainsRune(x, 0) {
			return nil, errors.New("PostgreSQL 的文本不能包含 NUL 字符")
		}
		return []byte(x), nil
	case []byte:
		return []byte(`\x` + hex.EncodeToString(x)), nil
	case int64:
		return strconv.AppendInt(nil, x, 10), nil
	case float64:
		return []byte(floatText(x)), nil
	}
	return nil, fmt.Errorf("unexpected PostgreSQL value %T", v)
}

func floatText(x float64) string {
	switch {
	case math.IsNaN(x):
		return "NaN"
	case math.IsInf(x, 1):
		return "Infinity"
	case math.IsInf(x, -1):
		return "-Infinity"
	}
	return strconv.FormatFloat(x, 'g', -1, 64)
}

type cursor struct {
	interrupt func(context.Context) error
	rr        *pgconn.ResultReader
	mrr       *pgconn.MultiResultReader
	columns   []string
	oids      []uint32
	err       error
}

func newCursor(rr *pgconn.ResultReader, mrr *pgconn.MultiResultReader) *cursor {
	q := &cursor{rr: rr, mrr: mrr}
	for _, f := range rr.FieldDescriptions() {
		q.columns = append(q.columns, f.Name)
		q.oids = append(q.oids, f.DataTypeOID)
	}
	return q
}

func (q *cursor) Columns() []string { return q.columns }

func (q *cursor) Close() error {
	_, err := q.rr.Close()
	if q.mrr != nil {
		err = errors.Join(err, q.mrr.Close())
	}
	return err
}

func (q *cursor) Next() ([]any, error) {
	if !q.rr.NextRow() {
		if _, err := q.rr.Close(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}
	raw := q.rr.Values()
	row := make([]any, len(raw))
	for i, v := range raw {
		row[i] = decode(v, q.oids[i])
	}
	return row, nil
}

const (
	oidBytea  = 17
	oidInt8   = 20
	oidInt2   = 21
	oidInt4   = 23
	oidOID    = 26
	oidFloat4 = 700
	oidFloat8 = 701
)

// decode 把文本格式的值转换成 db 包约定的类型。整数转 int64，浮点转 float64，
// bytea 转字节，其余类型保持服务器输出的文本。
func decode(v []byte, oid uint32) any {
	if v == nil {
		return nil
	}
	s := string(v)
	switch oid {
	case oidInt2, oidInt4, oidInt8, oidOID:
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n
		}
	case oidFloat4, oidFloat8:
		if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
	case oidBytea:
		if b, err := hex.DecodeString(strings.TrimPrefix(s, `\x`)); err == nil && strings.HasPrefix(s, `\x`) {
			return b
		}
	}
	return s
}

func (c *Conn) Relations() ([]db.Relation, error) {
	rows, err := c.pool.Query(context.Background(), `SELECT c.relname, c.relkind::text FROM pg_class c
 JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
 ORDER BY lower(c.relname), c.relname`, c.schema)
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
		switch r.Kind {
		case "r", "p":
			r.Kind = "table"
		case "f":
			r.Kind = "virtual"
		default:
			r.Kind = "view"
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// columnInfo 是 pg_attribute 中的一列。
type columnInfo struct {
	db.Column
	NotNull, Identity bool
	Default           *string
}

func (c *Conn) Columns(relation string) ([]db.Column, error) {
	cols, err := c.columnInfo(context.Background(), relation)
	list := make([]db.Column, len(cols))
	for i, col := range cols {
		list[i] = col.Column
	}
	return list, err
}

func (c *Conn) columnInfo(ctx context.Context, relation string) ([]columnInfo, error) {
	rows, err := c.pool.Query(ctx, `SELECT a.attname, format_type(a.atttypid, a.atttypmod),
 a.attgenerated <> '', a.attidentity <> '', a.attnotnull,
 pg_get_expr(d.adbin, d.adrelid), COALESCE(col_description(a.attrelid, a.attnum), '')
 FROM pg_attribute a
 JOIN pg_class c ON c.oid = a.attrelid
 JOIN pg_namespace n ON n.oid = c.relnamespace
 LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
 WHERE n.nspname = $1 AND c.relname = $2 AND a.attnum > 0 AND NOT a.attisdropped
 ORDER BY a.attnum`, c.schema, relation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []columnInfo
	for rows.Next() {
		var col columnInfo
		if err := rows.Scan(&col.Name, &col.Decl, &col.Generated, &col.Identity, &col.NotNull, &col.Default, &col.Comment); err != nil {
			return nil, err
		}
		list = append(list, col)
	}
	return list, rows.Err()
}

func (c *Conn) ForeignKeys(table string) ([]db.ForeignKey, error) {
	rows, err := c.pool.Query(context.Background(), `SELECT k.oid, a.attname, rc.relname, ra.attname
 FROM pg_constraint k
 JOIN pg_class c ON c.oid = k.conrelid
 JOIN pg_namespace n ON n.oid = c.relnamespace
 JOIN pg_class rc ON rc.oid = k.confrelid
 CROSS JOIN LATERAL unnest(k.conkey, k.confkey) WITH ORDINALITY AS u(attnum, refnum, pos)
 JOIN pg_attribute a ON a.attrelid = k.conrelid AND a.attnum = u.attnum
 JOIN pg_attribute ra ON ra.attrelid = k.confrelid AND ra.attnum = u.refnum
 WHERE k.contype = 'f' AND n.nspname = $1 AND c.relname = $2 AND rc.relnamespace = n.oid
 ORDER BY k.conname, k.oid, u.pos`, c.schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []db.ForeignKey
	var last uint32
	for rows.Next() {
		var oid uint32
		var col, ref, refCol string
		if err := rows.Scan(&oid, &col, &ref, &refCol); err != nil {
			return nil, err
		}
		if len(list) == 0 || oid != last {
			list = append(list, db.ForeignKey{RefTable: ref})
			last = oid
		}
		fk := &list[len(list)-1]
		fk.Columns = append(fk.Columns, col)
		fk.RefColumns = append(fk.RefColumns, refCol)
	}
	return list, rows.Err()
}

// SchemaVersion 汇总 schema 中关系和列定义的校验和。PostgreSQL 没有结构版本号。
func (c *Conn) SchemaVersion() (int64, error) {
	var v int64
	err := c.pool.QueryRow(context.Background(), `SELECT COALESCE(('x' || substr(md5(COALESCE(string_agg(
 concat_ws(E'\t', c.relname, c.relkind, obj_description(c.oid, 'pg_class'), a.attname, a.attnum, a.atttypid, a.atttypmod,
  a.attgenerated, a.attidentity, a.attnotnull, col_description(c.oid, a.attnum)),
 E'\n' ORDER BY c.relname, a.attnum), '')), 1, 16))::bit(64)::bigint, 0)
 FROM pg_class c
 JOIN pg_namespace n ON n.oid = c.relnamespace
 LEFT JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
 WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'v', 'm', 'f')`, c.schema).Scan(&v)
	return v, err
}

func (c *Conn) PreviewQuery(ctx context.Context, relation db.Relation) (string, error) {
	query := "SELECT * FROM " + c.qualified(relation.Name)
	if relation.Kind != "table" {
		return query, nil
	}
	t, err := c.readEditTable(ctx, relation.Name)
	if err != nil {
		return "", err
	}
	return query + t.OrderBy(c.QuoteIdent), nil
}

// inTransaction 返回会话是否在事务中。事务已出错时返回错误。
func (c *Conn) inTransaction() (bool, error) {
	switch c.pg.TxStatus() {
	case 'T':
		return true, nil
	case 'E':
		return false, errors.New("当前事务已出错，请先 ROLLBACK")
	}
	return false, nil
}

// atomic 在事务中执行 fn。会话已在事务中时改用保存点，外层事务仍由用户提交或回滚。
func (c *Conn) atomic(ctx context.Context, savepoint string, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	outer, err := c.inTransaction()
	if err != nil {
		return err
	}
	begin, commit, rollback := "BEGIN", "COMMIT", "ROLLBACK"
	if outer {
		begin, commit, rollback = "SAVEPOINT "+savepoint, "RELEASE SAVEPOINT "+savepoint, "ROLLBACK TO SAVEPOINT "+savepoint
	}
	if err := c.exec(begin); err != nil {
		return err
	}
	stop := db.WatchInterrupt(ctx, c.pg.CancelRequest)
	err = fn()
	stop()
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		rollbackErr := c.exec(rollback)
		if outer && rollbackErr == nil {
			rollbackErr = c.exec(commit)
		}
		return errors.Join(err, rollbackErr)
	}
	return c.exec(commit)
}

func (q *cursor) Fetch(ctx context.Context, yield func([]any) bool) error {
	defer db.WatchInterrupt(ctx, q.interrupt)()
	err := db.FetchRows(ctx, q.Next, yield)
	if err != nil && ctx.Err() != nil {
		q.Close()
		return ctx.Err()
	}
	return err
}

func (emptyCursor) Fetch(context.Context, func([]any) bool) error { return io.EOF }

func interrupted(ctx context.Context, err error) error {
	var e *pgconn.PgError
	if ctx.Err() != nil && errors.As(err, &e) && e.Code == "57014" {
		return ctx.Err()
	}
	return err
}
