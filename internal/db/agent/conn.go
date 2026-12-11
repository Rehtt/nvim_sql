// Package agent 将独立进程中的数据库驱动包装成 db.Conn。
package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Rehtt/nvim_sql/internal/db"
	"github.com/Rehtt/nvim_sql/pkg/nsqlagent"
)

// Options 指定 agent 程序和传给 initialize 的配置。
type Options struct {
	Command   []string
	Dir       string // 子进程工作目录。
	ConfigDir string // 配置文件所在目录。
	Options   map[string]any
}

// Open 启动 agent 并完成协议握手。ctx 只用于打开连接。
func Open(ctx context.Context, opts Options) (db.Conn, error) {
	if len(opts.Command) == 0 || opts.Command[0] == "" {
		return nil, errors.New("缺少 agent 程序")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, rpc, err := start(opts)
	if err != nil {
		return nil, err
	}
	return initialize(ctx, rpc, p, opts)
}

func openPipes(ctx context.Context, r io.Reader, w io.Writer, opts Options) (db.Conn, error) {
	return initialize(ctx, newClient(r, w, nil), nil, opts)
}

type conn struct {
	rpc     *client
	process *process
	info    nsqlagent.InitializeResult
	dialect db.Dialect

	quotes sync.Map
	keys   sync.Map

	closeOnce sync.Once
	closeErr  error
}

var _ db.Conn = (*conn)(nil)

func initialize(ctx context.Context, rpc *client, p *process, opts Options) (db.Conn, error) {
	c := &conn{rpc: rpc, process: p}
	options := opts.Options
	if options == nil {
		options = map[string]any{}
	}
	err := rpc.call(ctx, "initialize", nsqlagent.InitializeParams{
		ProtocolVersion: nsqlagent.ProtocolVersion, Options: options, ConfigDir: opts.ConfigDir,
	}, &c.info)
	if err == nil {
		switch c.info.Dialect {
		case "sqlite":
			c.dialect = db.DialectSQLite
		case "mysql":
			c.dialect = db.DialectMySQL
		case "postgres":
			c.dialect = db.DialectPostgres
		default:
			err = fmt.Errorf("agent 返回了未知的数据库方言 %q", c.info.Dialect)
		}
	}
	if err != nil {
		if p != nil && ctx.Err() != nil {
			// 握手已取消，先终止进程，再等待 stderr 管道读完。
			if killErr := p.cmd.Process.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
				err = errors.Join(err, fmt.Errorf("终止 agent 进程失败: %w", killErr))
			}
		}
		rpc.fail(err)
		if p != nil {
			_ = p.wait()
			err = p.withStderr(err)
		}
		return nil, err
	}
	return c.withCapabilities(), nil
}

type ddlReader struct{ rpc *client }

func (d ddlReader) DDL(ctx context.Context, relation db.Relation) (string, error) {
	var sql string
	err := d.rpc.call(ctx, "ddl", nsqlagent.RelationParams{Relation: relation}, &sql)
	return sql, err
}

func (c *conn) withCapabilities() db.Conn {
	caps := c.info.Capabilities
	rows, schema, ddl := rowEditor{c}, schemaEditor{c}, ddlReader{c.rpc}
	switch {
	case caps.RowEditor && caps.SchemaEditor && caps.DDLReader:
		return struct {
			db.Conn
			db.RowEditor
			db.SchemaEditor
			db.DDLReader
		}{c, rows, schema, ddl}
	case caps.RowEditor && caps.SchemaEditor:
		return struct {
			db.Conn
			db.RowEditor
			db.SchemaEditor
		}{c, rows, schema}
	case caps.RowEditor && caps.DDLReader:
		return struct {
			db.Conn
			db.RowEditor
			db.DDLReader
		}{c, rows, ddl}
	case caps.SchemaEditor && caps.DDLReader:
		return struct {
			db.Conn
			db.SchemaEditor
			db.DDLReader
		}{c, schema, ddl}
	case caps.RowEditor:
		return struct {
			db.Conn
			db.RowEditor
		}{c, rows}
	case caps.SchemaEditor:
		return struct {
			db.Conn
			db.SchemaEditor
		}{c, schema}
	case caps.DDLReader:
		return struct {
			db.Conn
			db.DDLReader
		}{c, ddl}
	default:
		return c
	}
}

func (c *conn) Name() string        { return c.info.Name }
func (c *conn) Dialect() db.Dialect { return c.dialect }
func (c *conn) Schema() string      { return c.info.Schema }

func (c *conn) Query(ctx context.Context, sql string) (db.Cursor, error) {
	var result nsqlagent.QueryResult
	if err := c.rpc.call(ctx, "query", nsqlagent.QueryParams{SQL: sql}, &result); err != nil {
		return nil, err
	}
	if result.Cursor <= 0 {
		return nil, errors.New("agent 返回了无效的游标")
	}
	return &cursor{rpc: c.rpc, id: result.Cursor, columns: result.Columns}, nil
}

func (c *conn) Relations() ([]db.Relation, error) {
	var result []db.Relation
	err := c.background("relations", nil, &result)
	return result, err
}

func (c *conn) Columns(relation string) ([]db.Column, error) {
	var result []db.Column
	err := c.background("columns", nsqlagent.ColumnsParams{Relation: relation}, &result)
	return result, err
}

func (c *conn) ForeignKeys(table string) ([]db.ForeignKey, error) {
	var result []db.ForeignKey
	err := c.background("foreignKeys", nsqlagent.ForeignKeysParams{Table: table}, &result)
	return result, err
}

func (c *conn) SchemaVersion() (int64, error) {
	var result int64
	err := c.background("schemaVersion", nil, &result)
	return result, err
}

func (c *conn) PreviewQuery(ctx context.Context, relation db.Relation) (string, error) {
	var sql string
	err := c.rpc.call(ctx, "previewQuery", nsqlagent.RelationParams{Relation: relation}, &sql)
	return sql, err
}

func (c *conn) QuoteIdent(name string) string {
	value, ok := c.cachedIdent(&c.quotes, "quoteIdent", name)
	if !ok {
		return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
	}
	return value
}

func (c *conn) IdentKey(name string) string {
	value, ok := c.cachedIdent(&c.keys, "identKey", name)
	if !ok {
		return name
	}
	return value
}

func (c *conn) cachedIdent(cache *sync.Map, method, name string) (string, bool) {
	if value, ok := cache.Load(name); ok {
		return value.(string), true
	}
	var value string
	if err := c.background(method, nsqlagent.IdentParams{Name: name}, &value); err != nil {
		return "", false
	}
	cache.Store(name, value)
	return value, true
}

func (c *conn) background(method string, params, result any) error {
	ctx, cancel := backgroundCall()
	defer cancel()
	return c.rpc.call(ctx, method, params, result)
}

func backgroundCall() (context.Context, context.CancelFunc) {
	// 给没有 ctx 的接口留出读数据库元数据的时间，并限制无响应 agent 阻塞工作台的时长。
	return context.WithTimeout(context.Background(), 10*time.Second)
}

func (c *conn) Close() error {
	c.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		c.closeErr = c.rpc.call(ctx, "shutdown", nil, nil)
		c.rpc.closeInput()
		if c.process != nil {
			c.closeErr = errors.Join(c.closeErr, c.process.wait())
		}
		c.rpc.fail(errors.New("agent 已关闭"))
	})
	return c.closeErr
}
