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

// ReadFrame 读取以换行结尾的一条消息。未写完的最后一行是截断的帧。
func ReadFrame(r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadBytes('\n')
	if errors.Is(err, io.EOF) && len(line) != 0 {
		return nil, io.ErrUnexpectedEOF
	}
	return line, err
}
