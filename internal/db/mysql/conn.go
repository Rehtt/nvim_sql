// Package mysql 用 go-sql-driver/mysql 实现 db 包的接口。
//
// MySQL 的一条连接在读取结果集期间不能执行其他语句，而工作台分页时会一直持有游标。
// 因此用户 SQL、行编辑和结构修改走独占的会话连接，结构树、补全和表元数据走连接池中的
// 其他连接。元数据固定读取配置中的数据库，生成的 SQL 也都带上该库名。
package mysql

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	"vitess.io/vitess/go/vt/sqlparser"

	"github.com/Rehtt/nvim_sql/internal/db"
)

// Options 是连接参数。
type Options struct {
	Host     string
	Port     int
	User     string
	Password string
	Database string
	// Dial 非空时替代直接 TCP 拨号，用于 SSH 隧道。
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// OnClose 在连接关闭或打开失败后调用。
	OnClose func() error
}

// Conn 是一个 MySQL 会话。嵌入的 *sql.Conn 是会话连接，供测试直接执行 SQL。
type Conn struct {
	*sql.Conn
	pool      *sql.DB
	database  string
	onClose   func() error
	closeOnce sync.Once
	closeErr  error
	// noBackslash 记录打开时会话是否启用 NO_BACKSLASH_ESCAPES，仅影响预览中的字面量。
	sessionID   uint64
	noBackslash bool
	// ansiQuotes 记录会话是否启用 ANSI_QUOTES。这两种模式下 vitess 的词法与服务器不一致，行编辑改写查询不安全。
	ansiQuotes bool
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
	cfg := gomysql.NewConfig()
	cfg.User, cfg.Passwd, cfg.DBName = o.User, o.Password, o.Database
	cfg.Net, cfg.Addr = "tcp", net.JoinHostPort(o.Host, strconv.Itoa(o.Port))
	cfg.Timeout = 10 * time.Second
	cfg.DialFunc = o.Dial
	// 行编辑按匹配行数核对 UPDATE，值不变的更新也算命中。
	cfg.ClientFoundRows = true
	// 参数在客户端内联，带参数的查询也走文本协议，读出的值与分页游标一致。
	cfg.InterpolateParams = true
	connector, err := gomysql.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	pool := sql.OpenDB(connector)
	conn, err := pool.Conn(context.Background())
	if err == nil {
		err = conn.PingContext(context.Background())
	}
	var mode string
	var id uint64
	if err == nil {
		err = conn.QueryRowContext(context.Background(), "SELECT CONNECTION_ID(), @@SESSION.sql_mode").Scan(&id, &mode)
	}
	if err != nil {
		if conn != nil {
			conn.Close()
		}
		pool.Close()
		return nil, err
	}
	return &Conn{
		Conn:        conn,
		pool:        pool,
		database:    o.Database,
		onClose:     o.OnClose,
		sessionID:   id,
		noBackslash: strings.Contains(mode, "NO_BACKSLASH_ESCAPES"),
		ansiQuotes:  strings.Contains(mode, "ANSI_QUOTES"),
	}, nil
}

// ListDatabases 连接服务器（不指定库）并返回可见的数据库名。
func ListDatabases(o Options) ([]string, error) {
	cfg := gomysql.NewConfig()
	cfg.User, cfg.Passwd = o.User, o.Password
	cfg.Net, cfg.Addr = "tcp", net.JoinHostPort(o.Host, strconv.Itoa(o.Port))
	cfg.Timeout = 10 * time.Second
	cfg.DialFunc = o.Dial
	connector, err := gomysql.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	pool := sql.OpenDB(connector)
	defer pool.Close()
	rows, err := pool.QueryContext(context.Background(), "SHOW DATABASES")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func (c *Conn) Close() error {
	c.closeOnce.Do(func() {
		c.closeErr = errors.Join(c.Conn.Close(), c.pool.Close())
		if c.onClose != nil {
			c.closeErr = errors.Join(c.closeErr, c.onClose())
		}
	})
	return c.closeErr
}

func (c *Conn) Name() string { return "MySQL" }

func (c *Conn) Query(ctx context.Context, query string) (db.Cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, interrupted(ctx, err)
	}
	defer db.WatchInterrupt(ctx, c.interrupt)()
	rows, err := c.QueryContext(context.Background(), query)
	if err != nil {
		return nil, interrupted(ctx, err)
	}
	q, err := newCursor(rows)
	if err == nil {
		q.interrupt = c.interrupt
	}
	return q, err
}

type cursor struct {
	interrupt func(context.Context) error
	rows      *sql.Rows
	columns   []string
	binary    []bool
	targets   []any
}

func newCursor(rows *sql.Rows) (*cursor, error) {
	types, err := rows.ColumnTypes()
	if err != nil {
		rows.Close()
		return nil, err
	}
	q := &cursor{rows: rows, columns: make([]string, len(types)), binary: make([]bool, len(types)), targets: make([]any, len(types))}
	for i, t := range types {
		q.columns[i] = t.Name()
		q.binary[i] = binaryType(t.DatabaseTypeName())
	}
	return q, nil
}

func binaryType(name string) bool {
	switch name {
	case "BINARY", "VARBINARY", "TINYBLOB", "BLOB", "MEDIUMBLOB", "LONGBLOB", "BIT", "GEOMETRY", "VECTOR":
		return true
	}
	return false
}

func (q *cursor) Columns() []string { return q.columns }
func (q *cursor) Close() error      { return q.rows.Close() }
func (q *cursor) Next() ([]any, error) {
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
	if err := q.rows.Scan(q.targets...); err != nil {
		return nil, err
	}
	for i, v := range row {
		row[i] = normalize(v, q.binary[i])
	}
	return row, nil
}

// normalize 把驱动返回的值转换成 db 包约定的类型。文本列以 []byte 返回，转成 string。
func normalize(v any, binary bool) any {
	switch x := v.(type) {
	case []byte:
		if binary {
			return append([]byte{}, x...)
		}
		return string(x)
	case uint64:
		if x <= 1<<63-1 {
			return int64(x)
		}
		return strconv.FormatUint(x, 10)
	case float32:
		// 按单精度的最短表示转换，避免 FLOAT 列显示多余的位数。
		f, _ := strconv.ParseFloat(strconv.FormatFloat(float64(x), 'g', -1, 32), 64)
		return f
	}
	return v
}

func (c *Conn) Relations() ([]db.Relation, error) {
	rows, err := c.pool.QueryContext(context.Background(), `SELECT TABLE_NAME, TABLE_TYPE FROM information_schema.TABLES
 WHERE TABLE_SCHEMA = ? ORDER BY LOWER(TABLE_NAME), TABLE_NAME`, c.database)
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
		if r.Kind == "BASE TABLE" {
			r.Kind = "table"
		} else {
			r.Kind = "view"
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

func (c *Conn) Columns(relation string) ([]db.Column, error) {
	cols, err := c.columnInfo(context.Background(), relation)
	list := make([]db.Column, len(cols))
	for i, col := range cols {
		list[i] = col.Column
	}
	return list, err
}

// columnInfo 是 information_schema.COLUMNS 中的一列。
type columnInfo struct {
	db.Column
	Type, DataType, Extra, Collation string
	Nullable                         bool
	Default                          sql.NullString
}

func (c columnInfo) invisible() bool { return strings.Contains(c.Extra, "INVISIBLE") }

func (c *Conn) columnInfo(ctx context.Context, relation string) ([]columnInfo, error) {
	rows, err := c.pool.QueryContext(ctx, `SELECT COLUMN_NAME, COLUMN_TYPE, DATA_TYPE, UPPER(EXTRA),
 COALESCE(COLLATION_NAME, ''), IS_NULLABLE = 'YES', COLUMN_DEFAULT, COLUMN_COMMENT
 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? ORDER BY ORDINAL_POSITION`, c.database, relation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []columnInfo
	for rows.Next() {
		var col columnInfo
		if err := rows.Scan(&col.Name, &col.Type, &col.DataType, &col.Extra, &col.Collation, &col.Nullable, &col.Default, &col.Comment); err != nil {
			return nil, err
		}
		col.Type = strings.ToUpper(col.Type)
		col.Decl = col.Type
		// DEFAULT_GENERATED 只表示默认值是表达式，不是生成列。
		col.Generated = strings.Contains(col.Extra, "VIRTUAL GENERATED") || strings.Contains(col.Extra, "STORED GENERATED")
		list = append(list, col)
	}
	return list, rows.Err()
}

func (c *Conn) ForeignKeys(table string) ([]db.ForeignKey, error) {
	rows, err := c.pool.QueryContext(context.Background(), `SELECT CONSTRAINT_NAME, COLUMN_NAME, REFERENCED_TABLE_NAME, REFERENCED_COLUMN_NAME
 FROM information_schema.KEY_COLUMN_USAGE
 WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ? AND REFERENCED_TABLE_SCHEMA = TABLE_SCHEMA
 ORDER BY CONSTRAINT_NAME, ORDINAL_POSITION`, c.database, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []db.ForeignKey
	last := ""
	for rows.Next() {
		var name, col, ref, refCol string
		if err := rows.Scan(&name, &col, &ref, &refCol); err != nil {
			return nil, err
		}
		if len(list) == 0 || name != last {
			list = append(list, db.ForeignKey{RefTable: ref})
			last = name
		}
		fk := &list[len(list)-1]
		fk.Columns = append(fk.Columns, col)
		fk.RefColumns = append(fk.RefColumns, refCol)
	}
	return list, rows.Err()
}

// SchemaVersion 汇总当前库的表和列定义的校验和。MySQL 没有结构版本号。
func (c *Conn) SchemaVersion() (int64, error) {
	var tables, columns uint64
	err := c.pool.QueryRowContext(context.Background(), `SELECT
 COALESCE((SELECT BIT_XOR(CRC32(CONCAT_WS(CHAR(9), TABLE_NAME, TABLE_TYPE))) FROM information_schema.TABLES WHERE TABLE_SCHEMA = ?), 0),
 COALESCE((SELECT BIT_XOR(CRC32(CONCAT_WS(CHAR(9), TABLE_NAME, COLUMN_NAME, ORDINAL_POSITION, COLUMN_TYPE, EXTRA, COLUMN_COMMENT)))
  FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = ?), 0)`, c.database, c.database).Scan(&tables, &columns)
	return int64(tables<<32 | columns), err
}

func (c *Conn) PreviewQuery(ctx context.Context, relation db.Relation) (string, error) {
	query := "SELECT * FROM " + c.qualified(relation.Name)
	if relation.Kind != "table" {
		return query, nil
	}
	t, _, err := c.readEditTable(ctx, relation.Name)
	if err != nil {
		return "", err
	}
	return query + t.OrderBy(c.QuoteIdent), nil
}

func (c *Conn) qualified(table string) string {
	return quoteName(c.database) + "." + quoteName(table)
}

func (c *Conn) Dialect() db.Dialect { return db.DialectMySQL }
func (c *Conn) Schema() string      { return c.database }

func (c *Conn) QuoteIdent(name string) string { return quoteName(name) }

// IdentKey 不区分大小写。MySQL 的列名总是不区分大小写；表名在 lower_case_table_names=0
// 时区分，但同一库中仅大小写不同的表很少见，补全按同一个名称处理。
func (c *Conn) IdentKey(name string) string { return strings.ToLower(name) }

func quoteName(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

// inTransaction 判断会话连接是否在事务中。自动提交模式下 SAVEPOINT 随语句结束而失效，
// 随后的 RELEASE 报 1305。
func (c *Conn) inTransaction() (bool, error) {
	ctx := context.Background()
	if _, err := c.ExecContext(ctx, "SAVEPOINT nsql_probe"); err != nil {
		return false, err
	}
	_, err := c.ExecContext(ctx, "RELEASE SAVEPOINT nsql_probe")
	var e *gomysql.MySQLError
	if errors.As(err, &e) && e.Number == 1305 {
		return false, nil
	}
	return err == nil, err
}

var mysqlParser = func() *sqlparser.Parser {
	p, err := sqlparser.New(sqlparser.Options{})
	if err != nil {
		panic(err)
	}
	return p
}()

func (q *cursor) Fetch(ctx context.Context, yield func([]any) bool) error {
	defer db.WatchInterrupt(ctx, q.interrupt)()
	err := db.FetchRows(ctx, q.Next, yield)
	if err != nil && ctx.Err() != nil {
		q.Close()
		return ctx.Err()
	}
	return err
}

func (c *Conn) interrupt(ctx context.Context) error {
	_, err := c.pool.ExecContext(ctx, "KILL QUERY "+strconv.FormatUint(c.sessionID, 10))
	return err
}

func interrupted(ctx context.Context, err error) error {
	var e *gomysql.MySQLError
	if ctx.Err() != nil && errors.As(err, &e) && e.Number == 1317 {
		return ctx.Err()
	}
	return err
}
