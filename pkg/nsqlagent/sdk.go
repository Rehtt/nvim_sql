// Package nsqlagent 提供实现 nvim_sql 数据库驱动 agent 所需的接口与 JSON-RPC 服务。
package nsqlagent

import (
	"context"
	"fmt"
	"os"

	"github.com/Rehtt/nvim_sql/internal/db"
)

type (
	Conn         = db.Conn
	Cursor       = db.Cursor
	Relation     = db.Relation
	Column       = db.Column
	ForeignKey   = db.ForeignKey
	Dialect      = db.Dialect
	RowEditor    = db.RowEditor
	DDLReader    = db.DDLReader
	SchemaEditor = db.SchemaEditor
	RowDraft     = db.RowDraft
	RowChange    = db.RowChange
	Table        = db.Table
	KeyPart      = db.KeyPart
	ColumnDef    = db.ColumnDef
	TableDef     = db.TableDef
	DefaultKind  = db.DefaultKind
)

const (
	DialectSQLite   = db.DialectSQLite
	DialectMySQL    = db.DialectMySQL
	DialectPostgres = db.DialectPostgres

	NoDefault        = db.NoDefault
	NullDefault      = db.NullDefault
	TextDefault      = db.TextDefault
	NumberDefault    = db.NumberDefault
	TimestampDefault = db.TimestampDefault
)

// OpenParams 是宿主传给插件的配置。Options 中的 JSON 数字为 json.Number。
type OpenParams struct {
	Options   map[string]any
	ConfigDir string
}

// OpenFunc 打开一个独占的数据库会话。ctx 的有效期为 initialize 请求。
type OpenFunc func(ctx context.Context, p OpenParams) (Conn, error)

// Main 使用进程的标准输入输出运行 agent，协议之外的输出写入 stderr。
func Main(open OpenFunc) {
	// 保留原来的文件对象，它仍指向协议的 stdout。替换 Go 的全局变量无需复制描述符。
	protocolOutput := os.Stdout
	os.Stdout = os.Stderr
	if err := Serve(context.Background(), os.Stdin, protocolOutput, open); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// NewRowDraft 创建空的行草稿。
func NewRowDraft(table *Table, fields, snapshotFields []int) *RowDraft {
	return db.NewRowDraft(table, fields, snapshotFields)
}

// SameValue 按驱动契约比较两个行值。
func SameValue(a, b any) bool { return db.SameValue(a, b) }

// FetchRows 从 next 逐行读到 yield 返回 false、出现错误或读完。
func FetchRows(ctx context.Context, next func() ([]any, error), yield func([]any) bool) error {
	return db.FetchRows(ctx, next, yield)
}

// Next 从游标读取一行。
func Next(ctx context.Context, cursor Cursor) ([]any, error) { return db.Next(ctx, cursor) }

// WatchInterrupt 在请求取消时尝试中断数据库操作，返回等待中断完成的函数。
func WatchInterrupt(ctx context.Context, interrupt func(context.Context) error) func() {
	return db.WatchInterrupt(ctx, interrupt)
}

// CheckName 拒绝空白名称和含 NUL 的名称。
func CheckName(name string) error { return db.CheckName(name) }

// CheckDrops 校验草稿只能删除已有列且至少保留一列。
func CheckDrops(original, draft TableDef) error { return db.CheckDrops(original, draft) }

// HasStatement 判断输入去掉注释和分隔符后是否包含 SQL。
func HasStatement(query string) bool { return db.HasStatement(query) }
