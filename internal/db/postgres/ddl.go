package postgres

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Rehtt/nvim_sql/internal/db"
)

var (
	columnTypes = []string{"integer", "bigint", "smallint", "text", "varchar(255)", "boolean", "numeric(10,2)", "real",
		"double precision", "date", "timestamp", "timestamptz", "jsonb", "uuid", "bytea"}
	typePattern = regexp.MustCompile(`(?i)^(?:double precision|character varying|bit varying|[a-z_][a-z0-9_]*)` +
		`(?: *\( *[0-9]+ *(?:, *[0-9]+ *)?\))?(?: +with(?:out)? +time +zone)?(?: *\[ *\])*$`)
	numberPattern  = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)
	nullDefault    = regexp.MustCompile(`(?i)^null(?:::[a-z0-9_ ]+(?:\([0-9, ]*\))?(?:\[\])*)?$`)
	timeDefault    = regexp.MustCompile(`(?i)^(?:current_timestamp|now\(\)|transaction_timestamp\(\))$`)
	literalDefault = regexp.MustCompile(`(?is)^'((?:[^']|'')*)'(?:::[a-z0-9_ ]+(?:\([0-9, ]*\))?(?:\[\])*)?$`)
	boolDefault    = regexp.MustCompile(`(?i)^(?:true|false)$`)
	plainNumber    = regexp.MustCompile(`^-?[0-9]+(?:\.[0-9]+)?$`)
	numericTypes   = []string{"smallint", "integer", "bigint", "numeric", "real", "double precision"}
)

func (c *Conn) ColumnTypes() []string { return slices.Clone(columnTypes) }

func checkComment(text string) error {
	if strings.ContainsRune(text, 0) {
		return errors.New("注释不能包含 NUL 字符")
	}
	return nil
}

func quoteString(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func (c *Conn) CheckColumn(col db.ColumnDef, add bool) error {
	if err := db.CheckName(col.Name); err != nil {
		return fmt.Errorf("列名：%w", err)
	}
	if err := checkComment(col.Comment); err != nil {
		return err
	}
	if col.ReadOnly {
		return nil
	}
	_, err := columnSQL(col)
	return err
}

// defaultSQL 返回 DEFAULT 之后的表达式，无默认值时返回空串。
func defaultSQL(col db.ColumnDef) (string, error) {
	switch col.DefaultKind {
	case db.NoDefault:
		return "", nil
	case db.NullDefault:
		return "NULL", nil
	case db.TextDefault:
		if strings.ContainsRune(col.Value, 0) {
			return "", fmt.Errorf("文本默认值不能包含 NUL 字符")
		}
		return quoteString(col.Value), nil
	case db.NumberDefault:
		n := strings.TrimSpace(col.Value)
		if !numberPattern.MatchString(n) {
			return "", fmt.Errorf("请输入有效的数字默认值")
		}
		return n, nil
	case db.TimestampDefault:
		return "CURRENT_TIMESTAMP", nil
	}
	return "", fmt.Errorf("默认值类型无效")
}

func checkType(decl string) error {
	if !typePattern.MatchString(strings.TrimSpace(decl)) {
		return fmt.Errorf("请输入类型名称，可带一到两个数值参数或 []，如 numeric(10,2)")
	}
	return nil
}

// columnSQL 生成不含 PRIMARY KEY 和 UNIQUE 的列定义。
func columnSQL(col db.ColumnDef) (string, error) {
	if err := checkType(col.Decl); err != nil {
		return "", err
	}
	parts := []string{quoteName(col.Name), strings.TrimSpace(col.Decl)}
	if col.NotNull {
		parts = append(parts, "NOT NULL")
	}
	def, err := defaultSQL(col)
	if err != nil {
		return "", err
	}
	if def != "" {
		parts = append(parts, "DEFAULT "+def)
	}
	return strings.Join(parts, " "), nil
}

func (c *Conn) CreateTableSQL(table string, def db.TableDef) (string, error) {
	if err := db.CheckName(table); err != nil {
		return "", fmt.Errorf("表名：%w", err)
	}
	if err := checkComment(def.Comment); err != nil {
		return "", fmt.Errorf("表注释：%w", err)
	}
	if len(def.Columns) == 0 {
		return "", fmt.Errorf("请至少添加一列")
	}
	var definitions []string
	names := make(map[string]bool)
	hasPK := false
	for _, col := range def.Columns {
		if err := c.CheckColumn(col, false); err != nil {
			return "", err
		}
		key := c.IdentKey(col.Name)
		if names[key] {
			return "", fmt.Errorf("列名重复：%s", col.Name)
		}
		names[key] = true
		if col.Primary && hasPK {
			return "", fmt.Errorf("只能设置一个单列主键")
		}
		hasPK = hasPK || col.Primary
		s, _ := columnSQL(col)
		definitions = append(definitions, s)
	}
	for _, col := range def.Columns {
		if col.Primary {
			definitions = append(definitions, "PRIMARY KEY ("+quoteName(col.Name)+")")
		}
		if col.Unique {
			definitions = append(definitions, "UNIQUE ("+quoteName(col.Name)+")")
		}
	}
	statements := []string{"CREATE TABLE " + c.qualified(table) + " (\n  " + strings.Join(definitions, ",\n  ") + "\n);"}
	if comment := strings.TrimSpace(def.Comment); comment != "" {
		statements = append(statements, "COMMENT ON TABLE "+c.qualified(table)+" IS "+quoteString(comment)+";")
	}
	for _, col := range def.Columns {
		if comment := strings.TrimSpace(col.Comment); comment != "" {
			statements = append(statements, "COMMENT ON COLUMN "+c.qualified(table)+"."+quoteName(col.Name)+" IS "+quoteString(comment)+";")
		}
	}
	return strings.Join(statements, "\n"), nil
}

// tableKeys 是表单中主键和单列唯一约束的来源。
type tableKeys struct {
	primary     []string
	primaryName string
	unique      map[string][]uniqueIndex // 列名 -> 只含该列的唯一索引
}

func (c *Conn) tableKeys(table string) (tableKeys, error) {
	indexes, err := c.uniqueIndexes(context.Background(), table)
	keys := tableKeys{unique: make(map[string][]uniqueIndex)}
	for _, idx := range indexes {
		if idx.primary {
			keys.primary, keys.primaryName = idx.columns, idx.name
		} else if len(idx.columns) == 1 {
			keys.unique[idx.columns[0]] = append(keys.unique[idx.columns[0]], idx)
		}
	}
	return keys, err
}

func (c *Conn) TableDef(table string) (db.TableDef, error) {
	var def db.TableDef
	t, err := c.readEditTable(context.Background(), table)
	if err != nil {
		return def, err
	}
	if err := c.pool.QueryRow(context.Background(), `SELECT COALESCE(obj_description(c.oid, 'pg_class'), '') FROM pg_class c
 JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relname = $2`, c.schema, t.Name).Scan(&def.Comment); err != nil {
		return def, err
	}
	cols, err := c.columnInfo(context.Background(), t.Name)
	if err != nil {
		return def, err
	}
	keys, err := c.tableKeys(t.Name)
	if err != nil {
		return def, err
	}
	for _, col := range cols {
		def.Columns = append(def.Columns, editableColumn(col, keys))
	}
	return def, nil
}

func numericDecl(decl string) bool {
	decl = strings.ToLower(decl)
	return slices.ContainsFunc(numericTypes, func(t string) bool { return strings.HasPrefix(decl, t) }) && !strings.HasSuffix(decl, "]")
}

// editableColumn 把列映射到表单。生成列、自增列、表达式默认值等表单无法表示的列只能改名和注释。
func editableColumn(col columnInfo, keys tableKeys) db.ColumnDef {
	def := db.ColumnDef{Name: col.Name, Decl: col.Decl, Comment: col.Comment, NotNull: col.NotNull, Unique: len(keys.unique[col.Name]) > 0}
	inPrimary := slices.Contains(keys.primary, col.Name)
	def.Primary = inPrimary && len(keys.primary) == 1
	readOnly := col.Generated || col.Identity || inPrimary && len(keys.primary) > 1 || checkType(col.Decl) != nil
	if col.Default != nil {
		expr := strings.TrimSpace(*col.Default)
		switch m := literalDefault.FindStringSubmatch(expr); {
		case nullDefault.MatchString(expr):
			def.DefaultKind = db.NullDefault
		case timeDefault.MatchString(expr):
			def.DefaultKind = db.TimestampDefault
		case m != nil:
			def.DefaultKind, def.Value = db.TextDefault, strings.ReplaceAll(m[1], "''", "'")
			if numericDecl(col.Decl) && numberPattern.MatchString(def.Value) {
				def.DefaultKind = db.NumberDefault
			}
		case plainNumber.MatchString(expr):
			def.DefaultKind, def.Value = db.NumberDefault, expr
		case boolDefault.MatchString(expr):
			def.DefaultKind, def.Value = db.TextDefault, strings.ToLower(expr)
		default:
			readOnly = true
		}
	}
	def.ReadOnly = readOnly
	return def
}

func sameType(a, b string) bool {
	norm := func(s string) string { return strings.Join(strings.Fields(strings.ToLower(s)), " ") }
	return norm(a) == norm(b)
}

type rename struct{ from, to string }

func (c *Conn) AlterTableSQL(originalTable string, original db.TableDef, table string, draft db.TableDef) ([]string, error) {
	if table != originalTable {
		if err := db.CheckName(table); err != nil {
			return nil, fmt.Errorf("表名：%w", err)
		}
	}
	if err := checkComment(draft.Comment); err != nil {
		return nil, fmt.Errorf("表注释：%w", err)
	}
	if err := db.CheckDrops(original, draft); err != nil {
		return nil, err
	}
	infos, err := c.columnInfo(context.Background(), originalTable)
	if err != nil {
		return nil, err
	}
	if len(infos) != len(original.Columns) {
		return nil, fmt.Errorf("表 %s 的结构已改变，请重新打开", originalTable)
	}
	keys, err := c.tableKeys(originalTable)
	if err != nil {
		return nil, err
	}
	var renames []rename
	var clauses, drops, dropIndexes, comments []string
	names := make(map[string]bool)
	var primary []string
	primaryDropped := false
	for i, col := range draft.Columns {
		if col.Drop {
			// Dropping a column also drops its constraints and indexes. Drops
			// run first so renames can reuse the name.
			name := original.Columns[i].Name
			drops = append(drops, "DROP COLUMN "+quoteName(name))
			primaryDropped = primaryDropped || slices.Contains(keys.primary, name)
			continue
		}
		key := c.IdentKey(col.Name)
		if names[key] {
			return nil, fmt.Errorf("列名重复：%s", col.Name)
		}
		names[key] = true
		if err := c.CheckColumn(col, i >= len(original.Columns)); err != nil {
			return nil, err
		}
		if col.Primary {
			primary = append(primary, col.Name)
		}
		comment := strings.TrimSpace(col.Comment)
		setComment := func() {
			value := "NULL"
			if comment != "" {
				value = quoteString(comment)
			}
			comments = append(comments, "COMMENT ON COLUMN "+c.qualified(originalTable)+"."+quoteName(col.Name)+" IS "+value+";")
		}
		if i >= len(original.Columns) {
			s, _ := columnSQL(col)
			clauses = append(clauses, "ADD COLUMN "+s)
			if col.Unique {
				clauses = append(clauses, "ADD UNIQUE ("+quoteName(col.Name)+")")
			}
			if comment != "" {
				setComment()
			}
			continue
		}
		from := original.Columns[i]
		quoted := quoteName(col.Name)
		if from.Name != col.Name {
			renames = append(renames, rename{from.Name, col.Name})
		}
		if from.ReadOnly {
			attrs, fromAttrs := col, from
			attrs.Name, fromAttrs.Name = "", ""
			attrs.Comment, fromAttrs.Comment = "", ""
			if attrs != fromAttrs {
				return nil, fmt.Errorf("列 %s 含表单不支持的定义，只能修改列名和注释", from.Name)
			}
		} else {
			typeChanged := !sameType(col.Decl, from.Decl)
			fromHasDefault := from.DefaultKind != db.NoDefault
			defaultChanged := col.DefaultKind != from.DefaultKind || col.Value != from.Value
			if fromHasDefault && (typeChanged || col.DefaultKind == db.NoDefault) {
				clauses = append(clauses, "ALTER COLUMN "+quoted+" DROP DEFAULT")
			}
			if typeChanged {
				if err := checkType(col.Decl); err != nil {
					return nil, err
				}
				decl := strings.TrimSpace(col.Decl)
				clauses = append(clauses, "ALTER COLUMN "+quoted+" TYPE "+decl+" USING "+quoted+"::"+decl)
			}
			if col.DefaultKind != db.NoDefault && (defaultChanged || typeChanged && fromHasDefault) {
				def, _ := defaultSQL(col)
				clauses = append(clauses, "ALTER COLUMN "+quoted+" SET DEFAULT "+def)
			}
			if col.NotNull != from.NotNull {
				action := "DROP"
				if col.NotNull {
					action = "SET"
				}
				clauses = append(clauses, "ALTER COLUMN "+quoted+" "+action+" NOT NULL")
			}
		}
		if col.Unique && !from.Unique {
			clauses = append(clauses, "ADD UNIQUE ("+quoted+")")
		} else if !col.Unique && from.Unique {
			for _, idx := range keys.unique[from.Name] {
				if idx.constrain {
					clauses = append(clauses, "DROP CONSTRAINT "+quoteName(idx.name))
				} else {
					dropIndexes = append(dropIndexes, "DROP INDEX "+c.qualified(idx.name)+";")
				}
			}
		}
		if comment != strings.TrimSpace(from.Comment) {
			setComment()
		}
	}
	if len(primary) > 1 {
		return nil, fmt.Errorf("只能设置一个单列主键")
	}
	changed := len(primary) == 0 && len(keys.primary) == 1 && original.Columns[slices.IndexFunc(original.Columns, func(col db.ColumnDef) bool {
		return col.Name == keys.primary[0]
	})].Primary
	if len(primary) == 1 {
		i := slices.IndexFunc(draft.Columns, func(col db.ColumnDef) bool { return !col.Drop && col.Name == primary[0] })
		changed = i >= len(original.Columns) || !original.Columns[i].Primary
		if changed && len(keys.primary) > 1 && !primaryDropped {
			return nil, fmt.Errorf("表已有复合主键，不能再设置单列主键")
		}
	}
	if changed {
		if len(keys.primary) > 0 && !primaryDropped {
			clauses = append(clauses, "DROP CONSTRAINT "+quoteName(keys.primaryName))
		}
		if len(primary) == 1 {
			clauses = append(clauses, "ADD PRIMARY KEY ("+quoteName(primary[0])+")")
		}
	}
	if tc := strings.TrimSpace(draft.Comment); tc != strings.TrimSpace(original.Comment) {
		value := "NULL"
		if tc != "" {
			value = quoteString(tc)
		}
		comments = append(comments, "COMMENT ON TABLE "+c.qualified(originalTable)+" IS "+value+";")
	}
	var statements []string
	if len(drops) > 0 {
		statements = append(statements, "ALTER TABLE "+c.qualified(originalTable)+"\n  "+strings.Join(drops, ",\n  ")+";")
	}
	statements = append(statements, renameSQL(c, originalTable, renames)...)
	if len(clauses) > 0 {
		statements = append(statements, "ALTER TABLE "+c.qualified(originalTable)+"\n  "+strings.Join(clauses, ",\n  ")+";")
	}
	statements = append(statements, dropIndexes...)
	statements = append(statements, comments...)
	if table != originalTable {
		statements = append(statements, "ALTER TABLE "+c.qualified(originalTable)+" RENAME TO "+quoteName(table)+";")
	}
	return statements, nil
}

// renameSQL 生成改列名语句。新名字与另一列的旧名冲突（如互换列名）时，先改成临时名。
func renameSQL(c *Conn, table string, renames []rename) []string {
	conflict := slices.ContainsFunc(renames, func(r rename) bool {
		return slices.ContainsFunc(renames, func(o rename) bool { return c.IdentKey(o.from) == c.IdentKey(r.to) })
	})
	stmt := func(from, to string) string {
		return "ALTER TABLE " + c.qualified(table) + " RENAME COLUMN " + quoteName(from) + " TO " + quoteName(to) + ";"
	}
	var list []string
	if !conflict {
		for _, r := range renames {
			list = append(list, stmt(r.from, r.to))
		}
		return list
	}
	for i, r := range renames {
		list = append(list, stmt(r.from, fmt.Sprintf("__nsql_rename_%d", i)))
	}
	for i, r := range renames {
		list = append(list, stmt(fmt.Sprintf("__nsql_rename_%d", i), r.to))
	}
	return list
}

// ApplyDDL 在一个事务或保存点中执行全部语句，失败时整组回滚。PostgreSQL 的 DDL 支持事务。
func (c *Conn) ApplyDDL(ctx context.Context, statements []string) error {
	return interrupted(ctx, c.applyDDL(ctx, statements))
}
func (c *Conn) applyDDL(ctx context.Context, statements []string) error {
	return c.atomic(ctx, "nsql_ddl", func() error {
		for _, query := range statements {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := c.exec(query); err != nil {
				return err
			}
		}
		return nil
	})
}
