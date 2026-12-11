# 数据库驱动 agent 协议 v1

每个 agent 进程承载一个数据库会话。宿主在子进程的 stdin 写请求和通知，在 stdout 读响应。每行是一条 UTF-8 JSON-RPC 2.0 消息，以 LF（`\n`）结尾。字符串内的换行必须转义。没有 64 KiB 的帧大小限制，大文本和 BLOB 可以跨过这个大小。最后一行缺少 LF 视为传输中断。协议不使用 JSON-RPC 批量消息。下文以方法的 `params` 和响应的 `result` 描述接口。

方法使用 lowerCamel，字段使用 snake_case。参数使用 JSON 对象，无参数的方法可省略 `params` 或传 `{}`。请求带整数或字符串 `id`，一个连接中同时挂起的请求 ID 必须不同。响应带相同的 ID，以及 `result` 或 `error`；成功但无返回值时使用 `"result": null`。通知省略 ID，agent 不回复通知。

## 会话与并发

1. 宿主先发送 `initialize`。工作台的握手限时为 30 秒，超时后终止并回收 agent 进程。参数为 `{protocol_version: 1, options: {...}, config_dir: "..."}`。agent 在这里打开数据库连接。`options` 由驱动定义，空配置用 `{}`。Go SDK 将配置中的数字解码为 `json.Number`。`config_dir` 是配置文件所在目录，可作为驱动解析相对路径的基准。结果为 `{name, dialect, schema, capabilities: {row_editor, schema_editor, ddl_reader}}`，三个能力字段均为布尔值。`dialect` 只能是 `"sqlite"`、`"mysql"`、`"postgres"` 之一，决定编辑器的词法、补全和语句切分规则。其他数据库的插件应选择与自身 SQL 语法最接近的一种。版本不匹配时返回 `-32602`。
2. agent 并发处理请求，按完整帧串行写响应。响应顺序可以和请求顺序不同。长查询或翻页期间，agent 继续接收元数据请求和取消通知。SDK 对同一游标串行调用 `Fetch` 和 `Close`。上下文的有效期是单次请求，`query` 或 `queryEditable` 结束后游标仍应可用，后续 `fetch` 各有自己的上下文。驱动应在数据库允许时支持元数据和查询并行。如果数据库连接只能顺序执行，可为元数据读取使用独立连接。
3. 宿主用 `$/cancelRequest` 通知取消请求，参数为 `{id}`。agent 取消该请求的上下文，返回错误码 `-32800`。已完成或未知的 ID 可忽略。Go 客户端在调用方取消时返回对应的 `context.Canceled` 或 `context.DeadlineExceeded`。取消 Fetch 后，游标可能无法继续读取，宿主应关闭它。
4. 宿主发送 `shutdown`。agent 取消挂起的请求，关闭游标和连接，然后回复 `null` 或关闭错误。宿主随后关闭 stdin，并等待进程退出。agent 收到 stdin EOF 时也结束会话。驱动应及时结束收到取消的操作。宿主在关闭阶段等待超时后终止子进程。

能力表描述 agent 实际支持的可选 RPC。Go SDK 按连接实现的 `RowEditor`、`SchemaEditor`、`DDLReader` 接口声明对应能力。调用未声明能力的方法时返回 `-32601`。

## 错误与日志

错误响应的 `error` 包含整数 `code` 和字符串 `message`。

| code | 含义 |
| --- | --- |
| -32700 | 无效的 JSON 或 UTF-8 |
| -32600 | 无效的 JSON-RPC 请求 |
| -32601 | 未知或未实现的方法 |
| -32602 | 参数错误，包括不支持的协议版本 |
| -32000 | 驱动返回的错误，`message` 保留原始错误文本 |
| -32800 | 请求已取消 |

启动或通信失败时，宿主会向挂起的请求及随后的调用返回传输错误，并附上可用的 stderr 尾部。宿主捕获最后约 8 KiB 的 stderr，避免日志干扰 TUI。agent 应将日志写入 stderr。`nsqlagent.Main` 保留原有 stdout 用于协议，只将 Go 的 `os.Stdout` 变量替换为 `os.Stderr`。cgo 库或子进程直接向文件描述符 1（fd 1）写入日志仍会破坏协议，插件须自行将这些输出重定向或关闭。

**打开配置了 agent 的 `.nsql` 会启动其中指定的程序。请只打开来源可信的配置。** [插件配置与程序查找规则](../README.md#插件驱动)

## 查询、游标与元数据

| 方法 | 参数 | 结果 |
| --- | --- | --- |
| `query` | `{sql}` | `{cursor, columns}`，`cursor` 是会话内的正整数，`columns` 是列名数组，无结果集时为 `[]` |
| `fetch` | `{cursor, max}`，`max` 是正整数 | `{rows, eof}`，返回至多 `max` 行，每行是按下文编码的值数组 |
| `closeCursor` | `{cursor}` | `null`，允许重复关闭 |
| `relations` | 无 | `[{name, kind}]`，`kind` 为 `"table"`、`"view"` 或 `"virtual"` |
| `columns` | `{relation}`，`relation` 为关系名 | `[{name, decl, comment, generated}]` |
| `foreignKeys` | `{table}` | `[{columns, ref_table, ref_columns}]`，列名数组按位置对应 |
| `schemaVersion` | 无 | 有符号 64 位整数，结构变化时改变 |
| `previewQuery` | `{relation: {name, kind}}` | 预览 SQL 字符串 |
| `quoteIdent` | `{name}` | 引用后的标识符字符串 |
| `identKey` | `{name}` | 标识符的比较键字符串 |
| `ddl` | `{relation: {name, kind}}` | 建表或建视图的 DDL 字符串，需 `ddl_reader` |

`rows` 可以在 `eof: true` 的响应中携带最后几行。刚好读满一批时，下一批可能是 `{rows: [], eof: true}`。`eof: false` 的成功响应至少有一行。批次内遇到数据库错误时，SDK 先返回已读的行，下次 `fetch` 再返回该错误。无结果集的语句仍可用 Fetch 推进执行，游标读完后也应关闭。Go 客户端每批最多请求 256 行，把调用方暂停时剩下的行留给下一次 Fetch，读完时返回 `io.EOF`。

## 行值

查询结果行、草稿值和 `literal` 参数都使用以下编码。

| Go 动态类型 | JSON 编码 |
| --- | --- |
| `nil` | `null` |
| `string` | 合法 UTF-8 用 JSON 字符串，否则用 `{"s": "<base64>"}` 保存原始字节 |
| `int64` | `{"i": "<十进制字符串>"}` |
| `float64` | `{"f": <JSON 数字>}`，非有限值用 `{"f": "NaN"}`、`{"f": "+Inf"}` 或 `{"f": "-Inf"}` |
| `[]byte` | `{"b": "<base64>"}`，零长度字节切片编码为 `{"b": ""}` |

base64 使用带填充的标准字母表。编码其他 Go 类型时返回错误。解码器应根据标签直接解码到对应类型，保证整数精度和行值的动态类型。

## 行编辑

以下方法需要 `row_editor`。

| 方法 | 参数 | 结果 |
| --- | --- | --- |
| `queryEditable` | `{sql}` | `{cursor, columns, draft}`，`draft` 为下文定义的对象或 `null` |
| `rowSQL` | `{draft, change}` | 用于预览的 SQL 字符串 |
| `applyRows` | `{draft, batch}`，`batch` 是 change 数组 | `null`，整批修改原子应用 |
| `literal` | `{value}` | SQL 字面量字符串 |

查询无法映射为单表可编辑结果时，返回 `{cursor: 0, columns: [], draft: null}`，无需关闭游标，宿主随后使用 `query`。宿主也接受此处的 `cursor: null`。可编辑查询返回正整数游标 ID，游标和 `query` 共用 Fetch 与 CloseCursor 协议。每行可以比 `columns` 长，额外的值可用于核对基表整行快照。

`draft` 包含 `{table, fields, snapshot_fields}`。

- `table` 包含 `{name, columns, keys, order_key, version}`。`columns` 使用列元数据格式。`keys` 为 `[[{column, coll}]]`，每个内层数组是一个可定位行的唯一键，按优先级排列。`order_key` 是 `[{column, coll}]`，用于预览排序。没有对应键时，`keys` 和 `order_key` 可各自为 `null` 或 `[]`。`column` 是从 0 开始的基表列下标。`coll` 为空时使用列的默认比较规则。`version` 是驱动用于校验表结构的字符串。
- `fields` 将结果列映射到基表列，表达式为 `-1`。`snapshot_fields` 按基表列顺序记录每个值在游标行中的下标。

`change` 包含 `{row, original, anchor, key, values, deleted}`。

- `row` 是从 0 开始的结果行下标，可引用页外的修改。新增行用负数编号。`anchor` 是新增行所在页的起始位置。
- `original` 是首次编辑时的整行快照，按基表列顺序用行值格式编码。新增行可以为 `null`。`key` 为用于定位原行的 `[{column, coll}]`，新增行可以为 `[]` 或 `null`。
- `values` 是 `{"<列下标>": 值}`，键为基表列下标的十进制字符串，值使用行值编码。INSERT 中未出现的列使用数据库默认值。`deleted` 是布尔值。

宿主根据 `snapshot_fields` 从游标行提取整行快照，草稿中的快照列表、变更列表和行索引由宿主保存。每次预览或提交时，agent SDK 用收到的 `draft` 和 `change` 或 `batch` 重建空的 `*db.RowDraft` 和独立的 `*db.RowChange`，再调用对应的 RowEditor 方法。已有行的修改须带完整快照和唯一键。新增行通过移除草稿取消，不设置 `deleted`。

## 结构编辑

以下方法需要 `schema_editor`。

| 方法 | 参数 | 结果 |
| --- | --- | --- |
| `columnTypes` | 无 | 常用类型的字符串数组 |
| `checkColumn` | `{column, add}`，`add` 是布尔值，表示向已有表追加列 | `null` 或校验错误 |
| `createTableSQL` | `{table, def}`，`table` 为表名 | SQL 字符串 |
| `tableDef` | `{table}`，`table` 为表名 | TableDef 对象 |
| `alterTableSQL` | `{original_table, original, table, draft}`，两个表名分别为修改前和修改后的名称，`original` 与 `draft` 是 TableDef | 按执行顺序排列的 SQL 字符串数组 |
| `applyDDL` | `{statements}`，SQL 字符串数组 | `null`，整组语句原子应用 |

TableDef 为 `{comment, columns}`，`columns` 是 ColumnDef 数组。ColumnDef 为 `{name, decl, comment, primary, not_null, unique, default_kind, value, read_only, drop}`。`name`、`decl`、`comment`、`value` 为字符串。`default_kind` 是整数，`0` 无默认值，`1` 为 NULL，`2` 为文本，`3` 为数字，`4` 为当前时间戳。其余字段为布尔值。改表草稿的前几列依次对应原列，`drop` 标记删除，`read_only` 列只能改名和注释。表尾可追加新列。
