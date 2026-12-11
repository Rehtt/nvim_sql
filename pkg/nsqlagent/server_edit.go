package nsqlagent

import (
	"context"
	"encoding/json"
)

func (s *server) dispatchRowEditor(ctx context.Context, req Request, editor RowEditor) (any, *RPCError) {
	switch req.Method {
	case "queryEditable":
		return withParams(req.Params, func(p QueryParams) (any, *RPCError) {
			if err := checkQuerySQL(p.SQL); err != nil {
				return nil, err
			}
			cursor, draft, err := editor.QueryEditable(ctx, p.SQL)
			if err == nil && cursor == nil && draft == nil {
				return QueryEditableResult{QueryResult: QueryResult{Columns: []string{}}}, nil
			}
			if err != nil || cursor == nil || draft == nil || draft.Table == nil {
				if cursor != nil {
					_ = cursor.Close()
				}
				if err != nil {
					return driverResult(nil, err)
				}
				return nil, &RPCError{CodeDriverError, "插件未返回完整的可编辑游标和草稿"}
			}
			data := NewRowDraftData(draft)
			return QueryEditableResult{QueryResult: s.registerCursor(cursor), Draft: &data}, nil
		}, "sql")
	case "rowSQL":
		return withParams(req.Params, func(p RowSQLParams) (any, *RPCError) {
			draft, err := rowDraft(p.Draft)
			if err != nil {
				return nil, err
			}
			change, err := rowChange(p.Change, len(draft.Table.Columns))
			if err != nil {
				return nil, err
			}
			return editor.RowSQL(draft, change), nil
		}, "draft", "change")
	case "applyRows":
		return withParams(req.Params, func(p ApplyRowsParams) (any, *RPCError) {
			draft, err := rowDraft(p.Draft)
			if err != nil {
				return nil, err
			}
			batch := make([]*RowChange, len(p.Batch))
			for i, data := range p.Batch {
				batch[i], err = rowChange(data, len(draft.Table.Columns))
				if err != nil {
					return nil, err
				}
			}
			return driverResult(nil, editor.ApplyRows(ctx, draft, batch))
		}, "draft", "batch")
	case "literal":
		var p struct {
			Value json.RawMessage `json:"value"`
		}
		if err := decodeParams(req.Params, &p); err != nil {
			return nil, err
		}
		// NULL 是有效行值，只有缺少 value 字段才视为漏传参数。
		if p.Value == nil {
			return nil, &RPCError{CodeInvalidParams, "缺少参数 value"}
		}
		var value Value
		if err := json.Unmarshal(p.Value, &value); err != nil {
			return nil, &RPCError{CodeInvalidParams, err.Error()}
		}
		return editor.Literal(value.Any), nil
	default:
		return methodNotImplemented(req.Method)
	}
}

func rowDraft(data RowDraftData) (*RowDraft, *RPCError) {
	if data.Table == nil {
		return nil, &RPCError{CodeInvalidParams, "草稿缺少 table"}
	}
	return NewRowDraft(data.Table, data.Fields, data.SnapshotFields), nil
}

func rowChange(data RowChangeData, columns int) (*RowChange, *RPCError) {
	if data.Row >= 0 && (len(data.Original) != columns || len(data.Key) == 0) {
		return nil, &RPCError{CodeInvalidParams, "已有行的修改需要完整快照和唯一键"}
	}
	if data.Row < 0 && data.Deleted {
		return nil, &RPCError{CodeInvalidParams, "新增行不能标记为删除"}
	}
	for _, part := range data.Key {
		if part.Column < 0 || part.Column >= columns || part.Column >= len(data.Original) {
			return nil, &RPCError{CodeInvalidParams, "行键的列下标超出范围"}
		}
	}
	for col := range data.Values {
		if col < 0 || col >= columns {
			return nil, &RPCError{CodeInvalidParams, "修改值的列下标超出范围"}
		}
	}
	return data.change(), nil
}

func dispatchSchemaEditor(ctx context.Context, req Request, editor SchemaEditor) (any, *RPCError) {
	switch req.Method {
	case "columnTypes":
		return withParams(req.Params, func(_ struct{}) (any, *RPCError) {
			return listResult(editor.ColumnTypes(), nil)
		})
	case "checkColumn":
		return withParams(req.Params, func(p CheckColumnParams) (any, *RPCError) {
			return driverResult(nil, editor.CheckColumn(p.Column, p.Add))
		}, "column", "add")
	case "createTableSQL":
		return withParams(req.Params, func(p CreateTableSQLParams) (any, *RPCError) {
			return driverResult(editor.CreateTableSQL(p.Table, p.Def))
		}, "table", "def")
	case "tableDef":
		return withParams(req.Params, func(p TableDefParams) (any, *RPCError) {
			return driverResult(editor.TableDef(p.Table))
		}, "table")
	case "alterTableSQL":
		return withParams(req.Params, func(p AlterTableSQLParams) (any, *RPCError) {
			return listResult(editor.AlterTableSQL(p.OriginalTable, p.Original, p.Table, p.Draft))
		}, "original_table", "original", "table", "draft")
	case "applyDDL":
		return withParams(req.Params, func(p ApplyDDLParams) (any, *RPCError) {
			return driverResult(nil, editor.ApplyDDL(ctx, p.Statements))
		}, "statements")
	default:
		return methodNotImplemented(req.Method)
	}
}
