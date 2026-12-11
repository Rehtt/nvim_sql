package nsqlagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

type server struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	output io.Writer
	open   OpenFunc

	writeMu sync.Mutex

	sessionMu sync.RWMutex
	conn      Conn
	closed    bool

	cursorMu   sync.Mutex
	cursors    map[int64]*serverCursor
	nextCursor int64
}

// Serve 在 r 和 w 上运行一个会话，直到输入结束、ctx 取消或传输出错。
// 退出时取消挂起请求并关闭会话。取消时会关闭实现了 io.Closer 的流，
// 以中断可能阻塞的读写。
func Serve(ctx context.Context, r io.Reader, w io.Writer, open OpenFunc) error {
	ctx, cancel := context.WithCancelCause(ctx)
	s := &server{ctx: ctx, cancel: cancel, output: w, open: open, cursors: make(map[int64]*serverCursor)}
	active := make(map[string]context.CancelFunc)
	var activeMu sync.Mutex
	var workers sync.WaitGroup
	shuttingDown := false
	frames := make(chan []byte)
	go func() {
		reader := bufio.NewReader(r)
		for {
			line, err := ReadFrame(reader)
			if err != nil {
				cancel(err)
				return
			}
			select {
			case frames <- line:
			case <-ctx.Done():
				return
			}
		}
	}()

	for ctx.Err() == nil {
		var line []byte
		select {
		case <-ctx.Done():
			continue
		case line = <-frames:
		}

		var req Request
		if !utf8.Valid(line) || !json.Valid(line) {
			workers.Go(func() { s.reply(nil, nil, &RPCError{CodeParseError, "无效的 JSON"}) })
			continue
		}
		err := json.Unmarshal(line, &req)
		key, validID := requestKey(req.ID)
		if err != nil || req.JSONRPC != JSONRPCVersion || req.Method == "" || !validID {
			workers.Go(func() { s.reply(nil, nil, &RPCError{CodeInvalidRequest, "无效的 JSON-RPC 请求"}) })
			continue
		}
		if req.ID == nil {
			if req.Method == "$/cancelRequest" {
				var p CancelParams
				if decodeParams(req.Params, &p, "id") == nil {
					if id, valid := requestKey(p.ID); valid {
						activeMu.Lock()
						if stop := active[id]; stop != nil {
							stop()
						}
						activeMu.Unlock()
					}
				}
			}
			continue
		}
		if shuttingDown && req.Method != "shutdown" {
			workers.Go(func() { s.reply(req.ID, nil, &RPCError{CodeDriverError, "数据库会话正在关闭"}) })
			continue
		}

		activeMu.Lock()
		if active[key] != nil {
			activeMu.Unlock()
			workers.Go(func() { s.reply(req.ID, nil, &RPCError{CodeInvalidRequest, "请求 ID 已在使用"}) })
			continue
		}
		if !shuttingDown && req.Method == "shutdown" && decodeParams(req.Params, &struct{}{}) == nil {
			shuttingDown = true
			for _, stop := range active {
				stop()
			}
		}
		requestCtx, stop := context.WithCancel(ctx)
		active[key] = stop
		activeMu.Unlock()

		workers.Go(func() {
			defer stop()
			result, rpcErr := s.handle(requestCtx, req)
			activeMu.Lock()
			canceled := requestCtx.Err()
			delete(active, key)
			activeMu.Unlock()
			if canceled != nil {
				var cursorID int64
				switch query := result.(type) {
				case QueryResult:
					cursorID = query.Cursor
				case QueryEditableResult:
					cursorID = query.Cursor
				}
				if cursorID > 0 {
					s.sessionMu.RLock()
					_ = s.closeCursor(cursorID)
					s.sessionMu.RUnlock()
				}
				result, rpcErr = nil, &RPCError{CodeCanceled, canceled.Error()}
			}
			s.reply(req.ID, result, rpcErr)
		})
	}

	cause := context.Cause(ctx)
	if closer, ok := r.(io.Closer); ok && cause != io.EOF {
		_ = closer.Close()
	}
	if closer, ok := w.(io.Closer); ok {
		_ = closer.Close()
	}
	workers.Wait()
	closeErr := s.closeSession()
	if cause == io.EOF {
		return closeErr
	}
	return errors.Join(cause, closeErr)
}

func requestKey(id json.RawMessage) (string, bool) {
	if len(id) == 0 {
		return "", true
	}
	if id[0] == '"' {
		var text string
		err := json.Unmarshal(id, &text)
		return "\"" + text, err == nil
	}
	// JSON 已解析，剩下只接受整数字面量。
	if strings.Trim(string(id), "-0123456789") == "" {
		if bytes.Equal(id, []byte("-0")) {
			return "0", true
		}
		return string(id), true
	}
	return "", false
}

func (s *server) reply(id json.RawMessage, result any, rpcErr *RPCError) {
	response := Response{JSONRPC: JSONRPCVersion, ID: id, Error: rpcErr}
	if rpcErr == nil {
		var err error
		response.Result, err = json.Marshal(result)
		if err != nil {
			response.Error = &RPCError{CodeDriverError, err.Error()}
		}
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.ctx.Err() == nil {
		if err := json.NewEncoder(s.output).Encode(response); err != nil {
			s.cancel(err)
		}
	}
}

func (s *server) handle(ctx context.Context, req Request) (any, *RPCError) {
	switch req.Method {
	case "initialize":
		var p InitializeParams
		if err := decodeParams(req.Params, &p, "protocol_version", "options", "config_dir"); err != nil {
			return nil, err
		}
		if p.ProtocolVersion != ProtocolVersion {
			return nil, &RPCError{CodeInvalidParams, fmt.Sprintf("不支持协议版本 %d", p.ProtocolVersion)}
		}
		s.sessionMu.Lock()
		defer s.sessionMu.Unlock()
		return s.initialize(ctx, p)
	case "shutdown":
		if err := decodeParams(req.Params, &struct{}{}); err != nil {
			return nil, err
		}
		s.sessionMu.Lock()
		defer s.sessionMu.Unlock()
		return driverResult(nil, s.closeSession())
	case "query", "fetch", "closeCursor", "relations", "columns", "foreignKeys",
		"schemaVersion", "previewQuery", "quoteIdent", "identKey", "ddl",
		"queryEditable", "rowSQL", "applyRows", "literal", "columnTypes",
		"checkColumn", "createTableSQL", "tableDef", "alterTableSQL", "applyDDL":
		s.sessionMu.RLock()
		defer s.sessionMu.RUnlock()
		if s.conn == nil {
			return nil, &RPCError{CodeDriverError, "数据库会话未打开"}
		}
		if err := ctx.Err(); err != nil {
			return nil, &RPCError{CodeCanceled, err.Error()}
		}
		return s.dispatch(ctx, req)
	default:
		return nil, &RPCError{CodeMethodNotFound, "未知方法 " + req.Method}
	}
}

func (s *server) initialize(ctx context.Context, p InitializeParams) (any, *RPCError) {
	if s.closed || s.conn != nil {
		return nil, &RPCError{CodeDriverError, "数据库会话已初始化或关闭"}
	}
	if err := ctx.Err(); err != nil {
		return driverResult(nil, err)
	}
	conn, err := s.open(ctx, OpenParams{Options: p.Options, ConfigDir: p.ConfigDir})
	if err != nil {
		return driverResult(nil, err)
	}
	if conn == nil {
		return nil, &RPCError{CodeDriverError, "插件未返回数据库连接"}
	}
	var dialect string
	switch conn.Dialect() {
	case DialectSQLite:
		dialect = "sqlite"
	case DialectMySQL:
		dialect = "mysql"
	case DialectPostgres:
		dialect = "postgres"
	default:
		_ = conn.Close()
		return nil, &RPCError{CodeDriverError, "插件返回了未知的数据库方言"}
	}
	if err := ctx.Err(); err != nil {
		_ = conn.Close()
		return driverResult(nil, err)
	}
	s.conn = conn
	_, rowEditor := conn.(RowEditor)
	_, schemaEditor := conn.(SchemaEditor)
	_, ddlReader := conn.(DDLReader)
	return InitializeResult{
		Name: conn.Name(), Dialect: dialect, Schema: conn.Schema(),
		Capabilities: Capabilities{RowEditor: rowEditor, SchemaEditor: schemaEditor, DDLReader: ddlReader},
	}, nil
}

func (s *server) dispatch(ctx context.Context, req Request) (any, *RPCError) {
	switch req.Method {
	case "query":
		return withParams(req.Params, func(p QueryParams) (any, *RPCError) {
			if err := checkQuerySQL(p.SQL); err != nil {
				return nil, err
			}
			cursor, err := s.conn.Query(ctx, p.SQL)
			if err != nil {
				return driverResult(nil, err)
			}
			if cursor == nil {
				return nil, &RPCError{CodeDriverError, "插件未返回游标"}
			}
			return s.registerCursor(cursor), nil
		}, "sql")
	case "fetch":
		return withParams(req.Params, func(p FetchParams) (any, *RPCError) {
			return s.fetch(ctx, p)
		}, "cursor", "max")
	case "closeCursor":
		return withParams(req.Params, func(p CursorParams) (any, *RPCError) {
			if p.Cursor <= 0 {
				return nil, &RPCError{CodeInvalidParams, "游标 ID 必须为正整数"}
			}
			return driverResult(nil, s.closeCursor(p.Cursor))
		}, "cursor")
	case "relations":
		return withParams(req.Params, func(_ struct{}) (any, *RPCError) {
			return listResult(s.conn.Relations())
		})
	case "columns":
		return withParams(req.Params, func(p ColumnsParams) (any, *RPCError) {
			return listResult(s.conn.Columns(p.Relation))
		}, "relation")
	case "foreignKeys":
		return withParams(req.Params, func(p ForeignKeysParams) (any, *RPCError) {
			return listResult(s.conn.ForeignKeys(p.Table))
		}, "table")
	case "schemaVersion":
		return withParams(req.Params, func(_ struct{}) (any, *RPCError) {
			return driverResult(s.conn.SchemaVersion())
		})
	case "quoteIdent":
		return withParams(req.Params, func(p IdentParams) (any, *RPCError) {
			return s.conn.QuoteIdent(p.Name), nil
		}, "name")
	case "identKey":
		return withParams(req.Params, func(p IdentParams) (any, *RPCError) {
			return s.conn.IdentKey(p.Name), nil
		}, "name")
	case "previewQuery", "ddl":
		reader, ok := s.conn.(DDLReader)
		if req.Method == "ddl" && !ok {
			return methodNotImplemented(req.Method)
		}
		var p struct {
			Relation json.RawMessage `json:"relation"`
		}
		if err := decodeParams(req.Params, &p, "relation"); err != nil {
			return nil, err
		}
		return withParams(p.Relation, func(relation Relation) (any, *RPCError) {
			if req.Method == "previewQuery" {
				return driverResult(s.conn.PreviewQuery(ctx, relation))
			}
			return driverResult(reader.DDL(ctx, relation))
		}, "name", "kind")
	case "queryEditable", "rowSQL", "applyRows", "literal":
		if editor, ok := s.conn.(RowEditor); ok {
			return s.dispatchRowEditor(ctx, req, editor)
		}
		return methodNotImplemented(req.Method)
	case "columnTypes", "checkColumn", "createTableSQL", "tableDef", "alterTableSQL", "applyDDL":
		if editor, ok := s.conn.(SchemaEditor); ok {
			return dispatchSchemaEditor(ctx, req, editor)
		}
		return methodNotImplemented(req.Method)
	default:
		return nil, &RPCError{CodeMethodNotFound, "未知方法 " + req.Method}
	}
}

func methodNotImplemented(method string) (any, *RPCError) {
	return nil, &RPCError{CodeMethodNotFound, "插件未实现 " + method}
}

func checkQuerySQL(sql string) *RPCError {
	if strings.ContainsRune(sql, 0) || !HasStatement(sql) {
		return &RPCError{CodeInvalidParams, "SQL 必须包含语句且不能包含 NUL"}
	}
	return nil
}

func (s *server) registerCursor(cursor Cursor) QueryResult {
	s.cursorMu.Lock()
	s.nextCursor++
	id := s.nextCursor
	s.cursors[id] = &serverCursor{cursor: cursor}
	s.cursorMu.Unlock()
	return QueryResult{Cursor: id, Columns: append([]string{}, cursor.Columns()...)}
}

func decodeParams(raw json.RawMessage, dst any, required ...string) *RPCError {
	if len(raw) == 0 && len(required) == 0 {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return &RPCError{CodeInvalidParams, "参数必须为 JSON 对象"}
	}
	for _, name := range required {
		if value, ok := fields[name]; !ok || bytes.Equal(value, []byte("null")) {
			return &RPCError{CodeInvalidParams, "缺少参数 " + name}
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(dst); err != nil {
		return &RPCError{CodeInvalidParams, err.Error()}
	}
	return nil
}

func withParams[P any](raw json.RawMessage, call func(P) (any, *RPCError), required ...string) (any, *RPCError) {
	var p P
	if err := decodeParams(raw, &p, required...); err != nil {
		return nil, err
	}
	return call(p)
}

func driverResult(value any, err error) (any, *RPCError) {
	if err != nil {
		return nil, &RPCError{CodeDriverError, err.Error()}
	}
	return value, nil
}

func listResult[T any](values []T, err error) (any, *RPCError) {
	if values == nil {
		values = []T{}
	}
	return driverResult(values, err)
}

// closeSession 在独占会话或全部请求退出后调用。
func (s *server) closeSession() error {
	s.closed = true
	var err error
	for id := range s.cursors {
		err = errors.Join(err, s.closeCursor(id))
	}
	if s.conn != nil {
		err = errors.Join(err, s.conn.Close())
		s.conn = nil
	}
	return err
}

type serverCursor struct {
	mu       sync.Mutex
	cursor   Cursor
	eof      bool
	fetchErr error
}

func (s *server) fetch(ctx context.Context, p FetchParams) (any, *RPCError) {
	if p.Max <= 0 {
		return nil, &RPCError{CodeInvalidParams, "max 必须为正整数"}
	}
	s.cursorMu.Lock()
	c := s.cursors[p.Cursor]
	s.cursorMu.Unlock()
	if c == nil {
		return nil, &RPCError{CodeInvalidParams, "未知游标"}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cursor == nil {
		return nil, &RPCError{CodeInvalidParams, "游标已关闭"}
	}
	if c.fetchErr != nil {
		err := c.fetchErr
		c.fetchErr = nil
		return driverResult(nil, err)
	}
	result := FetchResult{Rows: make([][]Value, 0, min(p.Max, 256)), EOF: c.eof}
	if c.eof {
		return result, nil
	}
	err := c.cursor.Fetch(ctx, func(values []any) bool {
		row := make([]Value, len(values))
		for i, value := range values {
			if data, ok := value.([]byte); ok {
				value = slices.Clone(data)
			}
			row[i] = Value{Any: value}
		}
		result.Rows = append(result.Rows, row)
		return len(result.Rows) < p.Max
	})
	if errors.Is(err, io.EOF) {
		c.eof, result.EOF = true, true
		err = nil
	} else if err != nil && ctx.Err() == nil && len(result.Rows) != 0 {
		// 先交付已读的行，下次 Fetch 再报告读到的错误。
		c.fetchErr = err
		err = nil
	}
	return driverResult(result, err)
}

func (s *server) closeCursor(id int64) error {
	s.cursorMu.Lock()
	c := s.cursors[id]
	delete(s.cursors, id)
	s.cursorMu.Unlock()
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.cursor.Close()
	c.cursor = nil
	return err
}
