package agent

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/Rehtt/nvim_sql/internal/db"
	"github.com/Rehtt/nvim_sql/pkg/nsqlagent"
)

type rowEditor struct{ conn *conn }

func (r rowEditor) QueryEditable(ctx context.Context, sql string) (db.Cursor, *db.RowDraft, error) {
	var result nsqlagent.QueryEditableResult
	if err := r.conn.rpc.call(ctx, "queryEditable", nsqlagent.QueryParams{SQL: sql}, &result); err != nil {
		return nil, nil, err
	}
	if result.Cursor == 0 && result.Draft == nil {
		return nil, nil, nil
	}
	c := &cursor{rpc: r.conn.rpc, id: result.Cursor, columns: result.Columns}
	if result.Cursor <= 0 || result.Draft == nil || result.Draft.Table == nil {
		if result.Cursor > 0 {
			_ = c.Close()
		}
		return nil, nil, errors.New("agent 返回了无效的可编辑游标或草稿")
	}
	draft := result.Draft
	return c, db.NewRowDraft(draft.Table, draft.Fields, draft.SnapshotFields), nil
}

func (r rowEditor) RowSQL(draft *db.RowDraft, change *db.RowChange) string {
	var sql string
	params := nsqlagent.RowSQLParams{
		Draft: nsqlagent.NewRowDraftData(draft), Change: nsqlagent.NewRowChangeData(change),
	}
	if err := r.conn.background("rowSQL", params, &sql); err != nil {
		// 接口只能返回预览文本，用 SQL 注释显示预览失败。
		return "-- 无法预览行修改 SQL"
	}
	return sql
}

func (r rowEditor) ApplyRows(ctx context.Context, draft *db.RowDraft, batch []*db.RowChange) error {
	params := nsqlagent.ApplyRowsParams{
		Draft: nsqlagent.NewRowDraftData(draft), Batch: make([]nsqlagent.RowChangeData, len(batch)),
	}
	for i, change := range batch {
		params.Batch[i] = nsqlagent.NewRowChangeData(change)
	}
	return r.conn.rpc.call(ctx, "applyRows", params, nil)
}

func (r rowEditor) Literal(value any) string {
	var sql string
	if err := r.conn.background("literal", nsqlagent.LiteralParams{Value: nsqlagent.Value{Any: value}}, &sql); err == nil {
		return sql
	}
	// 远端无法响应时，用常见的 SQL 字面量语法保留预览值。
	switch value := value.(type) {
	case string:
		return "'" + strings.ReplaceAll(value, "'", "''") + "'"
	case []byte:
		return fmt.Sprintf("X'%X'", value)
	case int64:
		return strconv.FormatInt(value, 10)
	case float64:
		if !math.IsNaN(value) && !math.IsInf(value, 0) {
			number := strconv.FormatFloat(value, 'g', -1, 64)
			if !strings.ContainsAny(number, ".eE") {
				number += ".0"
			}
			return number
		}
	}
	// NULL 和没有通用字面量的值都显示为 NULL。
	return "NULL"
}

type schemaEditor struct{ conn *conn }

func (s schemaEditor) ColumnTypes() []string {
	var types []string
	// 列类型列表用于给出常用选项，调用失败时表单仍允许输入自定义类型。
	_ = s.conn.background("columnTypes", nil, &types)
	return types
}

func (s schemaEditor) CheckColumn(column db.ColumnDef, add bool) error {
	return s.conn.background("checkColumn", nsqlagent.CheckColumnParams{Column: column, Add: add}, nil)
}

func (s schemaEditor) CreateTableSQL(table string, def db.TableDef) (string, error) {
	var sql string
	err := s.conn.background("createTableSQL", nsqlagent.CreateTableSQLParams{Table: table, Def: def}, &sql)
	return sql, err
}

func (s schemaEditor) TableDef(table string) (db.TableDef, error) {
	var def db.TableDef
	err := s.conn.background("tableDef", nsqlagent.TableDefParams{Table: table}, &def)
	return def, err
}

func (s schemaEditor) AlterTableSQL(originalTable string, original db.TableDef, table string, draft db.TableDef) ([]string, error) {
	var statements []string
	params := nsqlagent.AlterTableSQLParams{
		OriginalTable: originalTable, Original: original, Table: table, Draft: draft,
	}
	err := s.conn.background("alterTableSQL", params, &statements)
	return statements, err
}

func (s schemaEditor) ApplyDDL(ctx context.Context, statements []string) error {
	if statements == nil {
		statements = []string{}
	}
	return s.conn.rpc.call(ctx, "applyDDL", nsqlagent.ApplyDDLParams{Statements: statements}, nil)
}
