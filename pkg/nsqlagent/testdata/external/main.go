package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Rehtt/nvim_sql/pkg/nsqlagent"
)

type conn struct{}

func (conn) Name() string                                       { return "外部驱动" }
func (conn) Dialect() nsqlagent.Dialect                         { return nsqlagent.DialectSQLite }
func (conn) Schema() string                                     { return "main" }
func (conn) Close() error                                       { return nil }
func (conn) Relations() ([]nsqlagent.Relation, error)           { return nil, nil }
func (conn) Columns(string) ([]nsqlagent.Column, error)         { return nil, nil }
func (conn) ForeignKeys(string) ([]nsqlagent.ForeignKey, error) { return nil, nil }
func (conn) SchemaVersion() (int64, error)                      { return 0, nil }
func (conn) IdentKey(name string) string                        { return name }

func (conn) Query(context.Context, string) (nsqlagent.Cursor, error) {
	return nil, errors.New("示例连接没有查询后端")
}

func (c conn) PreviewQuery(_ context.Context, r nsqlagent.Relation) (string, error) {
	return "SELECT * FROM " + c.QuoteIdent(r.Name), nil
}

func (conn) QuoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func main() {
	nsqlagent.Main(func(context.Context, nsqlagent.OpenParams) (nsqlagent.Conn, error) {
		fmt.Println("外部驱动日志")
		return conn{}, nil
	})
}
