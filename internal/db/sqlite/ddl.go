package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Rehtt/nvim_sql/internal/db"
)

func (c *Conn) DDL(ctx context.Context, relation db.Relation) (string, error) {
	rows, err := c.QueryContext(ctx, `SELECT sql FROM main.sqlite_master
 WHERE tbl_name = ? AND sql IS NOT NULL
 ORDER BY CASE WHEN type IN ('table', 'view') AND name = tbl_name THEN 0 ELSE 1 END, rowid`, relation.Name)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var statements []string
	for rows.Next() {
		var statement string
		if err := rows.Scan(&statement); err != nil {
			return "", err
		}
		statements = append(statements, strings.TrimSuffix(strings.TrimSpace(statement), ";")+";")
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(statements) == 0 {
		return "", fmt.Errorf("找不到关系 %q", relation.Name)
	}
	return strings.Join(statements, "\n\n"), nil
}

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
	if col.ReadOnly {
		if err := db.CheckName(col.Name); err != nil {
			return fmt.Errorf("列名：%w", err)
		}
		_, err := commentSQL(col.Comment)
		return err
	}
	_, err := columnSQL(col, add)
	return err
}

func columnSQL(c db.ColumnDef, add bool) (string, error) {
	if err := db.CheckName(c.Name); err != nil {
		return "", fmt.Errorf("列名：%w", err)
	}
	comment, err := commentSQL(c.Comment)
	if err != nil {
		return "", err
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
	return strings.Join(parts, " ") + comment, nil
}

func (c *Conn) CreateTableSQL(table string, def db.TableDef) (string, error) {
	if err := db.CheckName(table); err != nil {
		return "", fmt.Errorf("表名：%w", err)
	}
	head, err := commentSQL(def.Comment)
	if err != nil {
		return "", fmt.Errorf("表注释：%w", err)
	}
	cols := def.Columns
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
	return "CREATE TABLE main." + quoteName(table) + " (" + head + "\n  " + strings.Join(definitions, ",\n  ") + "\n);", nil
}

type columnRename struct{ from, to string }

func (c *Conn) AlterTableSQL(originalTable string, original db.TableDef, table string, draft db.TableDef) ([]string, error) {
	if table != originalTable {
		if err := db.CheckName(table); err != nil {
			return nil, fmt.Errorf("表名：%w", err)
		}
	}
	if err := db.CheckDrops(original, draft); err != nil {
		return nil, err
	}
	prefix := "ALTER TABLE main." + quoteName(originalTable)
	var drops []string
	finalNames := make(map[string]bool)
	occupied := make(map[string]bool)
	rebuild := strings.TrimSpace(draft.Comment) != strings.TrimSpace(original.Comment)
	var renames []columnRename
	var additions []string
	draft.Columns = slices.Clone(draft.Columns)
	for i, col := range draft.Columns {
		if col.Drop {
			// The rebuild keeps the original definition; DROP COLUMN removes it after.
			draft.Columns[i] = original.Columns[i]
			drops = append(drops, prefix+" DROP COLUMN "+quoteName(original.Columns[i].Name)+";")
			continue
		}
		key := identKey(col.Name)
		if finalNames[key] {
			return nil, fmt.Errorf("列名重复：%s", col.Name)
		}
		finalNames[key] = true
		if i >= len(original.Columns) {
			def, err := columnSQL(col, true)
			if err != nil {
				return nil, err
			}
			additions = append(additions, prefix+" ADD COLUMN "+def+";")
			continue
		}
		from := original.Columns[i]
		occupied[identKey(from.Name)] = true
		if err := c.CheckColumn(col, false); err != nil {
			return nil, err
		}
		if from.Name != col.Name {
			renames = append(renames, columnRename{from.Name, col.Name})
		}
		attrs, fromAttrs := col, from
		attrs.Name, fromAttrs.Name = "", ""
		attrs.Comment, fromAttrs.Comment = strings.TrimSpace(attrs.Comment), strings.TrimSpace(fromAttrs.Comment)
		if attrs == fromAttrs {
			continue
		}
		if from.ReadOnly {
			attrs.Comment, fromAttrs.Comment = "", ""
			if attrs != fromAttrs {
				return nil, fmt.Errorf("列 %s 含表单不支持的定义，只能修改列名和注释", from.Name)
			}
		}
		rebuild = true
	}
	var statements []string
	if rebuild {
		var err error
		if statements, err = c.rebuildSQL(originalTable, original, draft); err != nil {
			return nil, err
		}
	}
	statements = append(statements, drops...)
	statements = append(statements, renameColumnStatements(prefix, renames, occupied, finalNames)...)
	statements = append(statements, additions...)
	if originalTable == table {
		return statements, nil
	}
	// SQLite rejects a direct case-only table rename as a name collision.
	if identKey(originalTable) == identKey(table) {
		temp, err := c.unusedName("__nsql_table")
		if err != nil {
			return nil, err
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

func (c *Conn) ApplyDDL(ctx context.Context, statements []string) error {
	return interrupted(ctx, c.applyDDL(ctx, statements))
}
func (c *Conn) applyDDL(ctx context.Context, statements []string) error {

	var legacy bool
	if err := c.QueryRowContext(ctx, "PRAGMA legacy_alter_table").Scan(&legacy); err != nil {
		return err
	}
	if !legacy {
		// A failed rebuild must not leave the flag set.
		defer c.ExecContext(context.Background(), "PRAGMA legacy_alter_table=OFF")
	}
	fk, err := c.foreignKeys()
	if err != nil {
		return err
	}
	// Rebuilding a table drops it, so foreign keys are switched off outside a
	// transaction and checked before the savepoint is released.
	outer := !c.autocommit()
	if fk && !outer {
		if _, err := c.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return err
		}
		defer c.ExecContext(context.Background(), "PRAGMA foreign_keys=ON")
	} else {
		fk = false
	}
	return c.withSavepoint(ctx, "nsql_schema_edit", func() error {
		writeCtx := ctx
		if outer {
			writeCtx = context.WithoutCancel(ctx)
		}
		for _, query := range statements {
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, err := c.ExecContext(writeCtx, query); err != nil {
				return err
			}
		}
		if !fk {
			return nil
		}
		var table string
		err := c.QueryRowContext(ctx, "SELECT \"table\" FROM pragma_foreign_key_check LIMIT 1").Scan(&table)
		switch {
		case err == sql.ErrNoRows:
			return nil
		case err != nil:
			return err
		default:
			return fmt.Errorf("修改后表 %s 存在不满足外键约束的行", table)
		}
	})
}
