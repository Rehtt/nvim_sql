package nsqlagent

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
)

const (
	JSONRPCVersion  = "2.0"
	ProtocolVersion = 1

	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeDriverError    = -32000
	CodeCanceled       = -32800
)

// Request 是协议的请求或通知。通知省略 ID。
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response 是协议的响应。Result 为 JSON null 时也会发送。
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError 是 JSON-RPC 响应中的错误对象。
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type InitializeParams struct {
	ProtocolVersion int            `json:"protocol_version"`
	Options         map[string]any `json:"options"`
	ConfigDir       string         `json:"config_dir"`
}

type InitializeResult struct {
	Name         string       `json:"name"`
	Dialect      string       `json:"dialect"`
	Schema       string       `json:"schema"`
	Capabilities Capabilities `json:"capabilities"`
}

type Capabilities struct {
	RowEditor    bool `json:"row_editor"`
	SchemaEditor bool `json:"schema_editor"`
	DDLReader    bool `json:"ddl_reader"`
}

type CancelParams struct {
	ID json.RawMessage `json:"id"`
}

type QueryParams struct {
	SQL string `json:"sql"`
}

type QueryResult struct {
	Cursor  int64    `json:"cursor"`
	Columns []string `json:"columns"`
}

type CursorParams struct {
	Cursor int64 `json:"cursor"`
}

type FetchParams struct {
	Cursor int64 `json:"cursor"`
	Max    int   `json:"max"`
}

type FetchResult struct {
	Rows [][]Value `json:"rows"`
	EOF  bool      `json:"eof"`
}

type ColumnsParams struct {
	Relation string `json:"relation"`
}

type ForeignKeysParams struct {
	Table string `json:"table"`
}

type RelationParams struct {
	Relation Relation `json:"relation"`
}

type IdentParams struct {
	Name string `json:"name"`
}

type QueryEditableResult struct {
	QueryResult
	Draft *RowDraftData `json:"draft"`
}

// RowDraftData 只传递驱动识别的基表和列映射，草稿状态由宿主维护。
type RowDraftData struct {
	Table          *Table `json:"table"`
	Fields         []int  `json:"fields"`
	SnapshotFields []int  `json:"snapshot_fields"`
}

func NewRowDraftData(draft *RowDraft) RowDraftData {
	return RowDraftData{Table: draft.Table, Fields: draft.Fields, SnapshotFields: draft.SnapshotFields}
}

type RowChangeData struct {
	Row      int           `json:"row"`
	Original []Value       `json:"original"`
	Anchor   int           `json:"anchor"`
	Key      []KeyPart     `json:"key"`
	Values   map[int]Value `json:"values"`
	Deleted  bool          `json:"deleted"`
}

func NewRowChangeData(change *RowChange) RowChangeData {
	data := RowChangeData{
		Row: change.Row, Anchor: change.Anchor, Key: change.Key, Deleted: change.Deleted,
		Values: make(map[int]Value, len(change.Values)),
	}
	if change.Original != nil {
		data.Original = make([]Value, len(change.Original))
		for i, value := range change.Original {
			data.Original[i] = Value{Any: value}
		}
	}
	for col, value := range change.Values {
		data.Values[col] = Value{Any: value}
	}
	return data
}

func (data RowChangeData) change() *RowChange {
	change := &RowChange{
		Row: data.Row, Anchor: data.Anchor, Key: data.Key, Deleted: data.Deleted,
		Values: make(map[int]any, len(data.Values)),
	}
	if data.Original != nil {
		change.Original = make([]any, len(data.Original))
		for i, value := range data.Original {
			change.Original[i] = value.Any
		}
	}
	for col, value := range data.Values {
		change.Values[col] = value.Any
	}
	return change
}

type RowSQLParams struct {
	Draft  RowDraftData  `json:"draft"`
	Change RowChangeData `json:"change"`
}

type ApplyRowsParams struct {
	Draft RowDraftData    `json:"draft"`
	Batch []RowChangeData `json:"batch"`
}

type LiteralParams struct {
	Value Value `json:"value"`
}

type CheckColumnParams struct {
	Column ColumnDef `json:"column"`
	Add    bool      `json:"add"`
}

type CreateTableSQLParams struct {
	Table string   `json:"table"`
	Def   TableDef `json:"def"`
}

type TableDefParams struct {
	Table string `json:"table"`
}

type AlterTableSQLParams struct {
	OriginalTable string   `json:"original_table"`
	Original      TableDef `json:"original"`
	Table         string   `json:"table"`
	Draft         TableDef `json:"draft"`
}

type ApplyDDLParams struct {
	Statements []string `json:"statements"`
}

// ReadFrame 读取以换行结尾的一条消息。未写完的最后一行是截断的帧。
func ReadFrame(r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadBytes('\n')
	if errors.Is(err, io.EOF) && len(line) != 0 {
		return nil, io.ErrUnexpectedEOF
	}
	return line, err
}
