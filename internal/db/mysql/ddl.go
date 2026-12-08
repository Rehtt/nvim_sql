package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Rehtt/nvim_sql/internal/db"
)

var (
	columnTypes   = []string{"INT", "BIGINT", "VARCHAR(255)", "TEXT", "DECIMAL(10,2)", "DOUBLE", "DATETIME", "DATE", "TIMESTAMP", "BLOB", "JSON"}
	typePattern   = regexp.MustCompile(`(?i)^[a-z]+(?: PRECISION)?(?: *\( *[0-9]+ *(?:, *[0-9]+ *)?\))?(?: +(?:UNSIGNED|SIGNED|ZEROFILL))*$`)
	numberPattern = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)
	onUpdate      = regexp.MustCompile(`ON UPDATE CURRENT_TIMESTAMP(?:\([0-9]\))?`)
)

func (c *Conn) ColumnTypes() []string { return slices.Clone(columnTypes) }

func checkComment(text string) error {
	if strings.ContainsRune(text, 0) {
		return errors.New("注释不能包含 NUL 字符")
	}
	return nil
}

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
	_, err := c.columnSQL(col, "")
	return err
}

// columnSQL 生成不含 PRIMARY KEY 和 UNIQUE 的列定义。extra 是表单无法表示、修改时原样保留的属性。
func (c *Conn) columnSQL(col db.ColumnDef, extra string) (string, error) {
	decl := strings.TrimSpace(col.Decl)
	if !typePattern.MatchString(decl) {
		return "", fmt.Errorf("请输入类型名称，可带一到两个数值参数和 UNSIGNED，如 DECIMAL(10,2)")
	}
	parts := []string{quoteName(col.Name), decl + extra}
	if col.NotNull {
		parts = append(parts, "NOT NULL")
	}
	switch col.DefaultKind {
	case db.NoDefault:
	case db.NullDefault:
		parts = append(parts, "DEFAULT NULL")
	case db.TextDefault:
		if strings.ContainsRune(col.Value, 0) {
			return "", fmt.Errorf("文本默认值不能包含 NUL 字符")
		}
		parts = append(parts, "DEFAULT "+c.quoteString(col.Value))
	case db.NumberDefault:
		n := strings.TrimSpace(col.Value)
		if !numberPattern.MatchString(n) {
			return "", fmt.Errorf("请输入有效的数字默认值")
		}
		parts = append(parts, "DEFAULT "+n)
	case db.TimestampDefault:
		parts = append(parts, "DEFAULT CURRENT_TIMESTAMP")
	default:
		return "", fmt.Errorf("默认值类型无效")
	}
	if strings.TrimSpace(col.Comment) != "" {
		parts = append(parts, "COMMENT "+c.quoteString(strings.TrimSpace(col.Comment)))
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
		s, _ := c.columnSQL(col, "")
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
	query := "CREATE TABLE " + c.qualified(table) + " (\n  " + strings.Join(definitions, ",\n  ") + "\n)"
	if comment := strings.TrimSpace(def.Comment); comment != "" {
		query += " COMMENT = " + c.quoteString(comment)
	}
	return query + ";", nil
}

// tableKeys 是表单中主键和单列唯一索引的来源。
type tableKeys struct {
	primary []string            // 主键各列
	unique  map[string][]string // 列名键 -> 只含该列的唯一索引名
}

func (c *Conn) tableKeys(table string) (tableKeys, error) {
	indexes, err := c.uniqueIndexes(context.Background(), table)
	keys := tableKeys{unique: make(map[string][]string)}
	for _, idx := range indexes {
		if idx.name == "PRIMARY" {
			keys.primary = idx.columns
		} else if len(idx.columns) == 1 {
			k := strings.ToLower(idx.columns[0])
			keys.unique[k] = append(keys.unique[k], idx.name)
		}
	}
	return keys, err
}

var numericTypes = []string{"tinyint", "smallint", "mediumint", "int", "bigint", "decimal", "float", "double", "year"}
var textTypes = []string{"char", "varchar", "tinytext", "text", "mediumtext", "longtext"}

func (c *Conn) TableDef(table string) (db.TableDef, error) {
	var def db.TableDef
	t, _, err := c.readEditTable(context.Background(), table)
	if err != nil {
		return def, err
	}
	if err := c.pool.QueryRowContext(context.Background(), `SELECT TABLE_COMMENT FROM information_schema.TABLES
 WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?`, c.database, t.Name).Scan(&def.Comment); err != nil {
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

// editableColumn 把列映射到表单。生成列、表达式默认值、ENUM 等表单无法表示的列只能改名和注释。
func editableColumn(col columnInfo, keys tableKeys) db.ColumnDef {
	key := strings.ToLower(col.Name)
	def := db.ColumnDef{
		Name: col.Name, Decl: col.Type, Comment: col.Comment, NotNull: !col.Nullable,
		Unique: len(keys.unique[key]) > 0,
	}
	inPrimary := slices.ContainsFunc(keys.primary, func(n string) bool { return strings.EqualFold(n, col.Name) })
	def.Primary = inPrimary && len(keys.primary) == 1
	readOnly := col.Generated || inPrimary && len(keys.primary) > 1 || !typePattern.MatchString(col.Type)
	if col.Default.Valid {
		switch {
		case strings.Contains(col.Extra, "DEFAULT_GENERATED"):
			if col.Default.String == "CURRENT_TIMESTAMP" {
				def.DefaultKind = db.TimestampDefault
			} else {
				readOnly = true
			}
		case slices.Contains(numericTypes, col.DataType):
			def.DefaultKind, def.Value = db.NumberDefault, col.Default.String
		case slices.Contains(textTypes, col.DataType), col.DataType == "date", col.DataType == "datetime", col.DataType == "timestamp", col.DataType == "time":
			def.DefaultKind, def.Value = db.TextDefault, col.Default.String
		default:
			readOnly = true
		}
	}
	def.ReadOnly = readOnly
	return def
}

// preserved 返回修改列时需原样保留、表单无法表示的属性。
func preserved(col columnInfo, decl, tableCollation string) string {
	var s string
	if col.Collation != "" && col.Collation != tableCollation {
		first := strings.ToLower(strings.FieldsFunc(decl, func(r rune) bool { return r == '(' || r == ' ' })[0])
		if slices.Contains(textTypes, first) {
			s += " COLLATE " + col.Collation
		}
	}
	if strings.Contains(col.Extra, "AUTO_INCREMENT") {
		s += " AUTO_INCREMENT"
	}
	if m := onUpdate.FindString(col.Extra); m != "" {
		s += " " + m
	}
	if col.invisible() {
		s += " INVISIBLE"
	}
	return s
}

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
	ctx := context.Background()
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
	var tableCollation string
	if err := c.pool.QueryRowContext(ctx, `SELECT COALESCE(TABLE_COLLATION, '') FROM information_schema.TABLES
 WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?`, c.database, originalTable).Scan(&tableCollation); err != nil {
		return nil, err
	}
	var definitions map[string]string
	var clauses []string
	names := make(map[string]bool)
	var primary []string
	primaryDropped := false
	for i, col := range draft.Columns {
		if col.Drop {
			// MySQL drops the column's single-column indexes with it, so drops
			// come first and free the name for later renames.
			clauses = append(clauses, "DROP COLUMN "+quoteName(original.Columns[i].Name))
			primaryDropped = primaryDropped || slices.ContainsFunc(keys.primary, func(k string) bool {
				return strings.EqualFold(k, original.Columns[i].Name)
			})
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
		if i >= len(original.Columns) {
			s, _ := c.columnSQL(col, "")
			clauses = append(clauses, "ADD COLUMN "+s)
			if col.Unique {
				clauses = append(clauses, "ADD UNIQUE ("+quoteName(col.Name)+")")
			}
			continue
		}
		from := original.Columns[i]
		attrs, fromAttrs := col, from
		attrs.Name, fromAttrs.Name = "", ""
		attrs.Primary, fromAttrs.Primary = false, false
		attrs.Unique, fromAttrs.Unique = false, false
		attrs.Comment, fromAttrs.Comment = strings.TrimSpace(attrs.Comment), strings.TrimSpace(fromAttrs.Comment)
		quoted := quoteName(from.Name)
		switch {
		case attrs == fromAttrs:
			if from.Name != col.Name {
				clauses = append(clauses, "RENAME COLUMN "+quoted+" TO "+quoteName(col.Name))
			}
		case from.ReadOnly:
			attrs.Comment, fromAttrs.Comment = "", ""
			if attrs != fromAttrs || col.Primary != from.Primary || col.Unique != from.Unique {
				return nil, fmt.Errorf("列 %s 含表单不支持的定义，只能修改列名和注释", from.Name)
			}
			if definitions == nil {
				if definitions, err = c.columnDefinitions(originalTable); err != nil {
					return nil, err
				}
			}
			s, ok := definitions[from.Name]
			if !ok {
				return nil, fmt.Errorf("读取列 %s 的定义失败", from.Name)
			}
			s = withComment(s, c.quoteString(strings.TrimSpace(col.Comment)), strings.TrimSpace(col.Comment) != "")
			clauses = append(clauses, "CHANGE COLUMN "+quoted+" "+quoteName(col.Name)+" "+s)
		default:
			s, _ := c.columnSQL(col, preserved(infos[i], col.Decl, tableCollation))
			clauses = append(clauses, "CHANGE COLUMN "+quoted+" "+s)
		}
		if col.Unique && !from.Unique {
			clauses = append(clauses, "ADD UNIQUE ("+quoteName(col.Name)+")")
		} else if !col.Unique && from.Unique {
			for _, idx := range keys.unique[strings.ToLower(from.Name)] {
				clauses = append(clauses, "DROP INDEX "+quoteName(idx))
			}
		}
	}
	if len(primary) > 1 {
		return nil, fmt.Errorf("只能设置一个单列主键")
	}
	changed := len(primary) == 0 && len(keys.primary) == 1 && original.Columns[slices.IndexFunc(original.Columns, func(col db.ColumnDef) bool {
		return strings.EqualFold(col.Name, keys.primary[0])
	})].Primary
	if len(primary) == 1 {
		i := slices.IndexFunc(draft.Columns, func(col db.ColumnDef) bool { return !col.Drop && col.Name == primary[0] })
		changed = i >= len(original.Columns) || !original.Columns[i].Primary
		if changed && len(keys.primary) > 1 && !primaryDropped {
			return nil, fmt.Errorf("表已有复合主键，不能再设置单列主键")
		}
	}
	if changed {
		if len(keys.primary) > 0 && !(primaryDropped && len(keys.primary) == 1) {
			clauses = append(clauses, "DROP PRIMARY KEY")
		}
		if len(primary) == 1 {
			clauses = append(clauses, "ADD PRIMARY KEY ("+quoteName(primary[0])+")")
		}
	}
	if strings.TrimSpace(draft.Comment) != strings.TrimSpace(original.Comment) {
		clauses = append(clauses, "COMMENT = "+c.quoteString(strings.TrimSpace(draft.Comment)))
	}
	if table != originalTable {
		clauses = append(clauses, "RENAME TO "+c.qualified(table))
	}
	if len(clauses) == 0 {
		return nil, nil
	}
	return []string{"ALTER TABLE " + c.qualified(originalTable) + "\n  " + strings.Join(clauses, ",\n  ") + ";"}, nil
}

func (c *Conn) DDL(ctx context.Context, relation db.Relation) (string, error) {
	create, err := c.showCreate(ctx, relation.Name)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(strings.TrimSpace(create), ";") + ";", nil
}

func (c *Conn) showCreate(ctx context.Context, table string) (string, error) {
	rows, err := c.pool.QueryContext(ctx, "SHOW CREATE TABLE "+c.qualified(table))
	if err != nil {
		return "", err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return "", err
	}
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return "", err
		}
		return "", sql.ErrNoRows
	}
	// 视图结果还包含连接字符集与排序规则。
	var name, create string
	var targets []any
	switch len(columns) {
	case 2:
		targets = []any{&name, &create}
	case 4:
		var charset, collation string
		targets = []any{&name, &create, &charset, &collation}
	default:
		return "", fmt.Errorf("SHOW CREATE TABLE 返回了 %d 列", len(columns))
	}
	if err := rows.Scan(targets...); err != nil {
		return "", err
	}
	return create, nil
}

// columnDefinitions 从 SHOW CREATE TABLE 读取各列的完整定义（不含列名）。
func (c *Conn) columnDefinitions(table string) (map[string]string, error) {
	create, err := c.showCreate(context.Background(), table)
	if err != nil {
		return nil, err
	}
	defs := make(map[string]string)
	for _, line := range strings.Split(create, "\n")[1:] {
		line = strings.TrimSuffix(strings.TrimPrefix(line, "  "), ",")
		if !strings.HasPrefix(line, "`") {
			break
		}
		var col strings.Builder
		i := 1
		for ; i < len(line); i++ {
			if line[i] == '`' {
				if i+1 < len(line) && line[i+1] == '`' {
					i++
				} else {
					break
				}
			}
			col.WriteByte(line[i])
		}
		defs[col.String()] = strings.TrimSpace(line[i+1:])
	}
	return defs, nil
}

// withComment 去掉列定义中顶层的 COMMENT 子句，需要时在末尾追加新注释。
func withComment(def, literal string, add bool) string {
	var out strings.Builder
	depth := 0
	for i := 0; i < len(def); {
		switch ch := def[i]; {
		case ch == '\'' || ch == '"':
			j := skipString(def, i)
			out.WriteString(def[i:j])
			i = j
			continue
		case ch == '(':
			depth++
		case ch == ')':
			depth--
		case depth == 0 && (i == 0 || def[i-1] == ' ') && len(def) >= i+8 && strings.EqualFold(def[i:i+8], "COMMENT "):
			if j := i + 8; j < len(def) && def[j] == '\'' {
				i = skipString(def, j)
				continue
			}
		}
		out.WriteByte(def[i])
		i++
	}
	s := strings.Join(strings.Fields(out.String()), " ")
	if add {
		s += " COMMENT " + literal
	}
	return s
}

// skipString 返回从 i 开始的字符串字面量之后的位置。SHOW CREATE TABLE 用 ” 和反斜杠转义。
func skipString(s string, i int) int {
	quote := s[i]
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case quote:
			if j+1 < len(s) && s[j+1] == quote {
				j++
				continue
			}
			return j + 1
		}
	}
	return len(s)
}

// ApplyDDL 执行结构修改。MySQL 的 DDL 会隐式提交当前事务，因此事务中拒绝执行；
// 每条 ALTER TABLE 在 InnoDB 中是原子的，失败时不留下部分修改。
func (c *Conn) ApplyDDL(ctx context.Context, statements []string) error {
	return interrupted(ctx, c.applyDDL(ctx, statements))
}
func (c *Conn) applyDDL(ctx context.Context, statements []string) error {
	outer, err := c.inTransaction()
	if err != nil {
		return err
	}
	if outer {
		return fmt.Errorf("MySQL 的 DDL 会隐式提交当前事务，请先提交或回滚")
	}
	defer db.WatchInterrupt(ctx, c.interrupt)()
	for _, query := range statements {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := c.ExecContext(context.Background(), query); err != nil {
			return err
		}
	}
	return nil
}
