package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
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

func quoteName(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func checkName(name string) error {
	if strings.TrimSpace(name) == "" || strings.ContainsRune(name, 0) {
		return fmt.Errorf("名称不能为空或包含 NUL 字符")
	}
	return nil
}

type defaultKind int

const (
	noDefault defaultKind = iota
	nullDefault
	textDefault
	numberDefault
	timestampDefault
)

type columnDef struct {
	name, decl               string
	primary, notNull, unique bool
	defaultKind              defaultKind
	value                    string
}

func (c columnDef) sql(add bool) (string, error) {
	if err := checkName(c.name); err != nil {
		return "", fmt.Errorf("列名：%w", err)
	}
	decl := strings.TrimSpace(c.decl)
	if !typePattern.MatchString(decl) {
		return "", fmt.Errorf("请输入类型名称，可带一到两个数值参数，如 DECIMAL(10,2)")
	}
	// Quote the entire custom declaration so SQLite retains its parameters
	// and treats a multi-word type as a name, even if it contains keywords.
	if !slices.Contains(columnTypes, decl) {
		decl = quoteName(decl)
	}
	if add && (c.primary || c.unique || c.defaultKind == timestampDefault) {
		return "", fmt.Errorf("新增列不支持 PRIMARY KEY、UNIQUE 或 CURRENT_TIMESTAMP 默认值")
	}
	if add && c.notNull && (c.defaultKind == noDefault || c.defaultKind == nullDefault) {
		return "", fmt.Errorf("新增 NOT NULL 列需要文本或数字默认值")
	}
	parts := []string{quoteName(c.name), decl}
	if c.primary {
		parts = append(parts, "PRIMARY KEY")
	}
	if c.notNull {
		parts = append(parts, "NOT NULL")
	}
	if c.unique {
		parts = append(parts, "UNIQUE")
	}
	switch c.defaultKind {
	case noDefault:
	case nullDefault:
		parts = append(parts, "DEFAULT NULL")
	case textDefault:
		if strings.ContainsRune(c.value, 0) {
			return "", fmt.Errorf("文本默认值不能包含 NUL 字符")
		}
		parts = append(parts, "DEFAULT '"+strings.ReplaceAll(c.value, "'", "''")+"'")
	case numberDefault:
		n := strings.TrimSpace(c.value)
		if !numberPattern.MatchString(n) {
			return "", fmt.Errorf("请输入有效的数字默认值")
		}
		parts = append(parts, "DEFAULT "+n)
	case timestampDefault:
		parts = append(parts, "DEFAULT CURRENT_TIMESTAMP")
	default:
		return "", fmt.Errorf("默认值类型无效")
	}
	return strings.Join(parts, " "), nil
}

func createTableSQL(table string, cols []columnDef) (string, error) {
	if err := checkName(table); err != nil {
		return "", fmt.Errorf("表名：%w", err)
	}
	if len(cols) == 0 {
		return "", fmt.Errorf("请至少添加一列")
	}
	var definitions []string
	names := make(map[string]bool)
	hasPK := false
	for _, c := range cols {
		def, err := c.sql(false)
		if err != nil {
			return "", err
		}
		key := identifierKey(c.name)
		if names[key] {
			return "", fmt.Errorf("列名重复：%s", c.name)
		}
		names[key] = true
		if c.primary && hasPK {
			return "", fmt.Errorf("只能设置一个单列主键")
		}
		hasPK = hasPK || c.primary
		definitions = append(definitions, def)
	}
	return "CREATE TABLE main." + quoteName(table) + " (\n  " + strings.Join(definitions, ",\n  ") + "\n);", nil
}

// SQLite folds only ASCII letters when comparing identifiers.
func identifierKey(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, name)
}

type columnRename struct{ from, to string }

func alterTableSQL(conn *sql.Conn, originalTable, table string, original []column, draft []columnDef) ([]string, error) {
	if table != originalTable {
		if err := checkName(table); err != nil {
			return nil, fmt.Errorf("表名：%w", err)
		}
	}
	prefix := "ALTER TABLE main." + quoteName(originalTable)
	finalNames := make(map[string]bool)
	occupied := make(map[string]bool)
	var renames []columnRename
	var additions []string
	for i, c := range draft {
		key := identifierKey(c.name)
		if finalNames[key] {
			return nil, fmt.Errorf("列名重复：%s", c.name)
		}
		finalNames[key] = true
		if i < len(original) {
			from := original[i].name
			occupied[identifierKey(from)] = true
			if from != c.name {
				if err := checkName(c.name); err != nil {
					return nil, fmt.Errorf("列名：%w", err)
				}
				renames = append(renames, columnRename{from, c.name})
			}
		} else {
			def, err := c.sql(true)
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
	if identifierKey(originalTable) == identifierKey(table) {
		temp := "__nsql_table"
		for {
			var used bool
			err := conn.QueryRowContext(context.Background(), `SELECT EXISTS(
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
			return !occupied[identifierKey(r.to)] || identifierKey(r.from) == identifierKey(r.to)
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
		delete(occupied, identifierKey(from))
		occupied[identifierKey(to)] = true
	}
	return statements
}

func applyDDL(conn *sql.Conn, statements []string) error {
	return withSavepoint(conn, "nsql_schema_edit", func() error {
		for _, query := range statements {
			if _, err := conn.ExecContext(context.Background(), query); err != nil {
				return err
			}
		}
		return nil
	})
}

func withSavepoint(conn *sql.Conn, name string, fn func() error) error {
	exec := func(query string) error {
		_, err := conn.ExecContext(context.Background(), query)
		return err
	}
	if err := exec("SAVEPOINT " + name); err != nil {
		return err
	}
	err := fn()
	if err == nil {
		err = exec("RELEASE " + name)
	}
	if err != nil {
		if rollbackErr := exec("ROLLBACK TO " + name); rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
		return errors.Join(err, exec("RELEASE "+name))
	}
	return nil
}
