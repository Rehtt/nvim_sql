// Package db 定义工作台与具体数据库之间的接口。
//
// 接入新数据库时实现 Conn。驱动支持行编辑时再实现 RowEditor，
// 支持建表和改表时再实现 SchemaEditor，支持查看 DDL 时再实现 DDLReader。
// 工作台按类型断言检测可选能力。
//
// 行值统一使用 nil、int64、float64、string 和 []byte。
package db

import (
	"context"
	"errors"
	"strings"
)

// Relation 是结构树和补全共用的表或视图。
// Kind 取 "table"（普通表，可编辑结构）、"view" 或 "virtual"（只读）。
type Relation struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// Column 是关系中的一列。Decl 是数据库报告的声明类型，Generated 表示只读的生成列。
// Comment 是列注释，数据库不支持或读不到时为空。
type Column struct {
	Name      string `json:"name"`
	Decl      string `json:"decl"`
	Comment   string `json:"comment"`
	Generated bool   `json:"generated"`
}

// ForeignKey 是表上的一个外键，Columns 与 RefColumns 按位置对应。
type ForeignKey struct {
	Columns    []string `json:"columns"`
	RefTable   string   `json:"ref_table"`
	RefColumns []string `json:"ref_columns"`
}

// Dialect 是连接使用的 SQL 方言，编辑器据此选择词法规则和补全候选。
type Dialect int

const (
	DialectSQLite Dialect = iota
	DialectMySQL
	DialectPostgres
)

// Conn 是一个工作台独占的数据库会话。元数据读取和 SQL 执行共用这条连接，
// 外层事务由用户的 SQL 控制。
type Conn interface {
	// Name 是顶栏显示的数据库类型，例如 "SQLite"。
	Name() string
	// Dialect 是用户 SQL 的方言。
	Dialect() Dialect
	// Schema 是默认库在 SQL 中的限定名，例如 SQLite 的 "main"。
	Schema() string
	// Query 执行一条 SQL。调用方保证 query 至少包含一条语句且不含 NUL。
	// 不返回结果集的语句返回 Columns 为空的游标。
	Query(ctx context.Context, query string) (Cursor, error)
	// Relations 按显示顺序列出默认库中的表和视图。
	Relations() ([]Relation, error)
	// Columns 按定义顺序列出关系的列。
	Columns(relation string) ([]Column, error)
	// ForeignKeys 列出表上声明、且引用默认库中表的外键，供补全 JOIN 条件。
	ForeignKeys(table string) ([]ForeignKey, error)
	// SchemaVersion 在结构变化后改变，工作台据此刷新结构树和补全。
	SchemaVersion() (int64, error)
	// PreviewQuery 返回预览整个关系的 SQL，有可用排序键时包含 ORDER BY。
	PreviewQuery(ctx context.Context, relation Relation) (string, error)
	// QuoteIdent 返回带引号的标识符。
	QuoteIdent(name string) string
	// IdentKey 返回标识符的比较键，两个名称的键相同即视为同一对象。
	IdentKey(name string) string
	Close() error
}

// Cursor 按需读取结果行。
type Cursor interface {
	// Columns 是显示给用户的列名。
	Columns() []string
	// Fetch 读到 yield 返回 false 或读完。读完返回 io.EOF。
	// 可编辑结果的行可以比 Columns 长，基表各列的值按 RowDraft.SnapshotFields 取用。
	Fetch(ctx context.Context, yield func([]any) bool) error
	Close() error
}

// RowEditor 是可选能力：识别可编辑的单表查询，并应用行草稿。
type RowEditor interface {
	// QueryEditable 在查询可以映射到单张表时返回游标和空草稿。
	// 不可编辑时返回 nil, nil, nil，调用方随后改用 Query 执行只读查询。
	QueryEditable(ctx context.Context, query string) (Cursor, *RowDraft, error)
	// RowSQL 返回一处修改对应的 SQL，值以字面量内联，仅用于预览。
	RowSQL(d *RowDraft, c *RowChange) string
	// ApplyRows 原子地应用一批修改，失败时不留下部分修改。
	ApplyRows(ctx context.Context, d *RowDraft, batch []*RowChange) error
	// Literal 返回一个值的 SQL 字面量。
	Literal(v any) string
}

// DDLReader 是可选能力：读取关系的建表（建视图）语句，供结构树显示。
type DDLReader interface {
	DDL(ctx context.Context, relation Relation) (string, error)
}

// SchemaEditor 是可选能力：在结构树中新建和修改普通表。
type SchemaEditor interface {
	// ColumnTypes 是列定义表单中的常用类型，用户也可以输入自定义类型。
	ColumnTypes() []string
	// CheckColumn 校验一列定义。add 为 true 表示向已有表追加列。
	// ReadOnly 列只校验列名和注释。
	CheckColumn(c ColumnDef, add bool) error
	CreateTableSQL(table string, def TableDef) (string, error)
	// TableDef 读取普通表的表注释和各列定义，供修改表表单预填。
	TableDef(table string) (TableDef, error)
	// AlterTableSQL 生成把 original 改成 draft 的语句。original 来自 TableDef。
	// draft.Columns 的前 len(original.Columns) 项与原列一一对应，不能调序，
	// Drop 为 true 表示删除该列（忽略其他改动），ReadOnly 列只能改名和注释，其余为新增列。
	AlterTableSQL(originalTable string, original TableDef, table string, draft TableDef) ([]string, error)
	// ApplyDDL 在一个保存点或事务中执行全部语句，失败时整组回滚。
	ApplyDDL(ctx context.Context, statements []string) error
}

type DefaultKind int

const (
	NoDefault DefaultKind = iota
	NullDefault
	TextDefault
	NumberDefault
	TimestampDefault
)

// ColumnDef 是建表或改表表单中的一列草稿。
// ReadOnly 表示已有列的定义含表单无法表示的部分（如 CHECK、外键、生成列），
// 只能修改列名和注释。Drop 表示改表时删除这一已有列。
type ColumnDef struct {
	Name        string      `json:"name"`
	Decl        string      `json:"decl"`
	Comment     string      `json:"comment"`
	Primary     bool        `json:"primary"`
	NotNull     bool        `json:"not_null"`
	Unique      bool        `json:"unique"`
	DefaultKind DefaultKind `json:"default_kind"`
	Value       string      `json:"value"`
	ReadOnly    bool        `json:"read_only"`
	Drop        bool        `json:"drop"`
}

// TableDef 是一张表的表注释和列定义。
type TableDef struct {
	Comment string      `json:"comment"`
	Columns []ColumnDef `json:"columns"`
}

// CheckName 拒绝空白名称和含 NUL 字符的名称。
func CheckName(name string) error {
	if strings.TrimSpace(name) == "" || strings.ContainsRune(name, 0) {
		return errors.New("名称不能为空或包含 NUL 字符")
	}
	return nil
}

// HasStatement 判断输入在去掉注释和分隔符后是否还有语句。
func HasStatement(query string) bool {
	for {
		query = strings.TrimLeft(query, " \t\n\r\f;\uFEFF")
		switch {
		case strings.HasPrefix(query, "--"):
			_, query, _ = strings.Cut(query, "\n")
		case strings.HasPrefix(query, "/*"):
			_, query, _ = strings.Cut(query[2:], "*/")
		default:
			return query != ""
		}
	}
}

// CheckDrops 校验草稿中的删除标记：只能删除已有列，且至少保留一列。
func CheckDrops(original, draft TableDef) error {
	kept := 0
	for i, c := range draft.Columns {
		if c.Drop && i >= len(original.Columns) {
			return errors.New("只能删除已有列")
		}
		if !c.Drop {
			kept++
		}
	}
	if len(draft.Columns) < len(original.Columns) {
		return errors.New("草稿缺少已有列")
	}
	if kept == 0 {
		return errors.New("至少保留一列")
	}
	return nil
}
