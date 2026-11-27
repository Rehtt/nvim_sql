package sqlite

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"nvim_sql/internal/db"
)

const (
	numberLiteral = `[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?`
	typeWord      = `[\pL_][\pL\pN_]*`
	typeArgs      = `\( *` + numberLiteral + ` *(?:, *` + numberLiteral + ` *)?\)`
)

var (
	columnTypes   = []string{"INTEGER", "TEXT", "REAL", "BLOB", "NUMERIC"}
	typePattern   = regexp.MustCompile(`^` + typeWord + `(?: +` + typeWord + `)*(?: *` + typeArgs + `)?$`)
	numberPattern = regexp.MustCompile(`^` + numberLiteral + `$`)
)

func (c *Conn) ColumnTypes() []string { return slices.Clone(columnTypes) }

func (c *Conn) CheckColumn(col db.ColumnDef, add bool) error {
	_, err := columnSQL(col, add)
	return err
}

func columnSQL(c db.ColumnDef, add bool) (string, error) {
	if err := db.CheckName(c.Name); err != nil {
		return "", fmt.Errorf("列名：%w", err)
	}
	decl := strings.TrimSpace(c.Decl)
	if !typePattern.MatchString(decl) {
		return "", fmt.Errorf("请输入类型名称，可带一到两个数值参数，如 DECIMAL(10,2)")
	}
	// Quote the entire custom declaration so SQLite retains its parameters
	// and treats a multi-word type as a name, even if it contains keywords.
	if !slices.Contains(columnTypes, decl) {
		decl = quoteName(decl)
	}
	if add && (c.Primary || c.Unique || c.DefaultKind == db.TimestampDefault) {
		return "", fmt.Errorf("新增列不支持 PRIMARY KEY、UNIQUE 或 CURRENT_TIMESTAMP 默认值")
	}
	if add && c.NotNull && (c.DefaultKind == db.NoDefault || c.DefaultKind == db.NullDefault) {
		return "", fmt.Errorf("新增 NOT NULL 列需要文本或数字默认值")
	}
	parts := []string{quoteName(c.Name), decl}
	if c.Primary {
		parts = append(parts, "PRIMARY KEY")
	}
	if c.NotNull {
		parts = append(parts, "NOT NULL")
	}
	if c.Unique {
		parts = append(parts, "UNIQUE")
	}
	switch c.DefaultKind {
	case db.NoDefault:
	case db.NullDefault:
		parts = append(parts, "DEFAULT NULL")
	case db.TextDefault:
		if strings.ContainsRune(c.Value, 0) {
			return "", fmt.Errorf("文本默认值不能包含 NUL 字符")
		}
		parts = append(parts, "DEFAULT '"+strings.ReplaceAll(c.Value, "'", "''")+"'")
	case db.NumberDefault:
		n := strings.TrimSpace(c.Value)
		if !numberPattern.MatchString(n) {
			return "", fmt.Errorf("请输入有效的数字默认值")
		}
		parts = append(parts, "DEFAULT "+n)
	case db.TimestampDefault:
		parts = append(parts, "DEFAULT CURRENT_TIMESTAMP")
	default:
		return "", fmt.Errorf("默认值类型无效")
	}
	return strings.Join(parts, " "), nil
}

func (c *Conn) CreateTableSQL(table string, cols []db.ColumnDef) (string, error) {
	if err := db.CheckName(table); err != nil {
		return "", fmt.Errorf("表名：%w", err)
	}
	if len(cols) == 0 {
		return "", fmt.Errorf("请至少添加一列")
	}
	var definitions []string
	names := make(map[string]bool)
	hasPK := false
	for _, col := range cols {
		def, err := columnSQL(col, false)
		if err != nil {
			return "", err
		}
		key := identKey(col.Name)
		if names[key] {
			return "", fmt.Errorf("列名重复：%s", col.Name)
		}
		names[key] = true
		if col.Primary && hasPK {
			return "", fmt.Errorf("只能设置一个单列主键")
		}
		hasPK = hasPK || col.Primary
		definitions = append(definitions, def)
	}
	return "CREATE TABLE main." + quoteName(table) + " (\n  " + strings.Join(definitions, ",\n  ") + "\n);", nil
}

type columnRename struct{ from, to string }

func (c *Conn) AlterTableSQL(originalTable, table string, original []db.Column, draft []db.ColumnDef) ([]string, error) {
	if table != originalTable {
		if err := db.CheckName(table); err != nil {
			return nil, fmt.Errorf("表名：%w", err)
		}
	}
	prefix := "ALTER TABLE main." + quoteName(originalTable)
	finalNames := make(map[string]bool)
	occupied := make(map[string]bool)
	var renames []columnRename
	var additions []string
	for i, col := range draft {
		key := identKey(col.Name)
		if finalNames[key] {
			return nil, fmt.Errorf("列名重复：%s", col.Name)
		}
		finalNames[key] = true
		if i < len(original) {
			from := original[i].Name
			occupied[identKey(from)] = true
			if from != col.Name {
				if err := db.CheckName(col.Name); err != nil {
					return nil, fmt.Errorf("列名：%w", err)
				}
				renames = append(renames, columnRename{from, col.Name})
			}
		} else {
			def, err := columnSQL(col, true)
			if err != nil {
				return nil, err
			}
			additions = append(additions, prefix+" ADD COLUMN "+def+";")
		}
	}
	statements := renameColumnStatements(prefix, renames, occupied, finalNames)
	statements = append(statements, additions...)
	if originalTable == table {
		return statements, nil
	}
	// SQLite rejects a direct case-only table rename as a name collision.
	if identKey(originalTable) == identKey(table) {
		temp := "__nsql_table"
		for {
			var used bool
			err := c.QueryRowContext(context.Background(), `SELECT EXISTS(
				SELECT name FROM main.sqlite_schema WHERE name = ?1 COLLATE NOCASE
				UNION ALL SELECT name FROM temp.sqlite_schema WHERE name = ?1 COLLATE NOCASE)`, temp).Scan(&used)
			if err != nil {
				return nil, err
			}
			if !used {
				break
			}
			temp += "_"
		}
		statements = append(statements, prefix+" RENAME TO "+quoteName(temp)+";")
		prefix = "ALTER TABLE main." + quoteName(temp)
	}
	return append(statements, prefix+" RENAME TO "+quoteName(table)+";"), nil
}

// Schedule each rename after any column occupying its destination has moved.
func renameColumnStatements(prefix string, renames []columnRename, occupied, finalNames map[string]bool) []string {
	var statements []string
	for len(renames) > 0 {
		i := slices.IndexFunc(renames, func(r columnRename) bool {
			return !occupied[identKey(r.to)] || identKey(r.from) == identKey(r.to)
		})
		var from, to string
		if i >= 0 {
			from, to = renames[i].from, renames[i].to
			renames = slices.Delete(renames, i, i+1)
		} else {
			// Only cycles remain. Free one source name and finish that rename later.
			from = renames[0].from
			to = "__nsql_column"
			for occupied[to] || finalNames[to] {
				to += "_"
			}
			renames[0].from = to
		}
		statements = append(statements, prefix+" RENAME COLUMN "+quoteName(from)+" TO "+quoteName(to)+";")
		delete(occupied, identKey(from))
		occupied[identKey(to)] = true
	}
	return statements
}

func (c *Conn) ApplyDDL(statements []string) error {
	return c.withSavepoint("nsql_schema_edit", func() error {
		for _, query := range statements {
			if _, err := c.ExecContext(context.Background(), query); err != nil {
				return err
			}
		}
		return nil
	})
}
