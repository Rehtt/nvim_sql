package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"math"

	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	sqlite "github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
)

type rowDraft struct {
	table          *editTable
	fields         []int // Result column to base column, or -1 for expressions.
	snapshotFields []int // Base column to position in the SQLite cursor.
	original       [][]any
	changes        []*rowChange // Order in which rows first became dirty.
	byRow          map[int]*rowChange
	nextNew        int
}
type rowChange struct {
	row     int // Original result index. New rows have negative, session-local IDs.
	anchor  int // Result position of the page where a new row was added.
	key     []keyPart
	values  map[int]any // Absent fields on an INSERT use their SQLite default.
	deleted bool
}

func (d *rowDraft) keyFor(row int) ([]keyPart, error) {
	var missing []string
	projected := false
	for _, key := range d.table.keys {
		var names []string
		nonnull := true
		for _, p := range key {
			if !slices.Contains(d.fields, p.column) {
				names = append(names, d.table.columns[p.column].name)
			}
			if d.original[row][p.column] == nil {
				nonnull = false
			}
		}
		if len(names) == 0 {
			projected = true
			if nonnull {
				return key, nil
			}
		} else if missing == nil {
			missing = names
		}
	}
	if projected {
		return nil, fmt.Errorf("此行的唯一键含 NULL，无法定位")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("请将 %s 加入查询，以完整显示唯一键", strings.Join(missing, "、"))
	}
	return nil, fmt.Errorf("此表缺少可用的主键或唯一键，只能新增行")
}

func (d *rowDraft) track(c *rowChange) {
	d.changes = append(d.changes, c)
	d.byRow[c.row] = c
}
func (d *rowDraft) add(anchor int, values map[int]any) int {
	d.nextNew--
	d.track(&rowChange{row: d.nextNew, anchor: anchor, values: values})
	return d.nextNew
}
func (d *rowDraft) existing(row int) (*rowChange, error) {
	if c := d.byRow[row]; c != nil {
		return c, nil
	}
	key, err := d.keyFor(row)
	if err != nil {
		return nil, err
	}
	c := &rowChange{row: row, key: key, values: make(map[int]any)}
	d.track(c)
	return c, nil
}
func (d *rowDraft) undo(row int) {
	if c := d.byRow[row]; c != nil {
		i := slices.Index(d.changes, c)
		d.changes = slices.Delete(d.changes, i, i+1)
		delete(d.byRow, row)
	}
}

func sameValue(a, b any) bool {
	if x, ok := a.([]byte); ok {
		y, ok := b.([]byte)
		return ok && bytes.Equal(x, y)
	}
	return a == b
}
func (d *rowDraft) set(row, col int, v any) error {
	c, err := d.existing(row)
	if err != nil {
		return err
	}
	if row >= 0 && sameValue(d.original[row][col], v) {
		delete(c.values, col)
	} else {
		c.values[col] = v
	}
	if row >= 0 && len(c.values) == 0 && !c.deleted {
		d.undo(row)
	}
	return nil
}
func (d *rowDraft) toggleDelete(row int) error {
	if row < 0 {
		d.undo(row)
		return nil
	}
	c, err := d.existing(row)
	if err != nil {
		return err
	}
	c.deleted = !c.deleted
	if !c.deleted && len(c.values) == 0 {
		d.undo(row)
	}
	return nil
}

func valueSQL(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		if strings.ContainsAny(x, "\x00\r\n\t") || !utf8.ValidString(x) {
			return fmt.Sprintf("CAST(X'%X' AS TEXT)", []byte(x))
		}
		return "'" + strings.ReplaceAll(x, "'", "''") + "'"
	case []byte:
		return fmt.Sprintf("X'%X'", x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		if math.IsInf(x, 1) {
			return "1e999"
		}
		if math.IsInf(x, -1) {
			return "-1e999"
		}
		s := strconv.FormatFloat(x, 'g', -1, 64)
		if !strings.ContainsAny(s, ".eE") {
			s += ".0"
		}
		return s
	default:
		panic("unexpected SQLite storage class")
	}
}

type valueRenderer func(any) string

func parameters(args *[]any) valueRenderer {
	return func(v any) string { *args = append(*args, v); return "?" }
}
func (d *rowDraft) predicate(c *rowChange, value valueRenderer) string {
	var parts []string
	for _, k := range c.key {
		col := quoteName(d.table.columns[k.column].name)
		parts = append(parts, col+" COLLATE "+quoteName(k.coll)+" = "+value(d.original[c.row][k.column]))
	}
	return strings.Join(parts, " AND ")
}
func (d *rowDraft) statement(c *rowChange, value valueRenderer) string {
	table := "main." + quoteName(d.table.name)
	if c.deleted {
		return "DELETE FROM " + table + " WHERE " + d.predicate(c, value) + ";"
	}
	var names, values, assignments []string
	for i, col := range d.table.columns {
		v, ok := c.values[i]
		if !ok {
			continue
		}
		name := quoteName(col.name)
		expr := value(v)
		names = append(names, name)
		values = append(values, expr)
		assignments = append(assignments, name+" = "+expr)
	}
	if c.row >= 0 {
		return "UPDATE OR ABORT " + table + " SET " + strings.Join(assignments, ", ") + " WHERE " + d.predicate(c, value) + ";"
	}
	if len(names) == 0 {
		return "INSERT OR ABORT INTO " + table + " DEFAULT VALUES;"
	}
	return "INSERT OR ABORT INTO " + table + " (" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(values, ", ") + ");"
}
func (d *rowDraft) batch() []*rowChange {
	batch := slices.Clone(d.changes)
	rank := func(c *rowChange) int {
		if c.deleted {
			return 0
		}
		if c.row >= 0 {
			return 1
		}
		return 2
	}
	slices.SortStableFunc(batch, func(a, b *rowChange) int { return rank(a) - rank(b) })
	return batch
}

func bindValue(s *sqlite.Stmt, i int, v any) error {
	switch x := v.(type) {
	case nil:
		return s.BindNull(i)
	case int64:
		return s.BindInt64(i, x)
	case float64:
		return s.BindFloat(i, x)
	case string:
		return s.BindText(i, x)
	case []byte:
		return s.BindBlob(i, x)
	default:
		panic("unexpected SQLite storage class")
	}
}
func (d *rowDraft) verifyRow(conn *sql.Conn, c *rowChange) error {
	var args []any
	query := previewQuery(d.table.name) + " WHERE " + d.predicate(c, parameters(&args))
	return conn.Raw(func(raw any) error {
		s, _, err := raw.(driver.Conn).Raw().Prepare(query)
		if err != nil {
			return err
		}
		defer s.Close()
		for i, v := range args {
			if err := bindValue(s, i+1, v); err != nil {
				return err
			}
		}
		if !s.Step() {
			if err := s.Err(); err != nil {
				return err
			}
			return fmt.Errorf("原行已消失或唯一键已改变")
		}
		got := make([]any, len(d.table.columns))
		if err := s.Columns(got...); err != nil {
			return err
		}
		for i, v := range got {
			if !sameValue(v, d.original[c.row][i]) {
				return fmt.Errorf("字段 %s 已变更", d.table.columns[i].name)
			}
		}
		if s.Step() {
			return fmt.Errorf("原键命中多行")
		}
		return s.Err()
	})
}

// RAISE(ROLLBACK) in a trigger can roll back a transaction even through a
// savepoint and OR ABORT. Check each distinct statement's compiled program
// (including nested trigger programs) before running it in a user's transaction.
func checkTransactionRollback(conn *sql.Conn, query string) error {
	return conn.Raw(func(raw any) error {
		s, _, err := raw.(driver.Conn).Raw().Prepare("EXPLAIN " + query)
		if err != nil {
			return err
		}
		defer s.Close()
		for s.Step() {
			op := s.ColumnText(1)
			// SQLite's Halt/HaltIfNull use P2=OE_Rollback (1) for transaction rollback.
			if (op == "Halt" || op == "HaltIfNull") && s.ColumnInt(2) != 0 && s.ColumnInt(3) == 1 {
				return fmt.Errorf("此操作可能触发整笔事务回滚，请先结束外层事务")
			}
		}
		return s.Err()
	})
}

func (d *rowDraft) apply(conn *sql.Conn, batch []*rowChange) error {
	var outer bool
	if err := conn.Raw(func(raw any) error {
		outer = !raw.(driver.Conn).Raw().GetAutocommit()
		return nil
	}); err != nil {
		return err
	}
	return withSavepoint(conn, "nsql_row_edit", func() error {
		table, err := readEditTable(conn, d.table.name)
		if err != nil {
			return fmt.Errorf("重新检查表 %s：%w", d.table.name, err)
		}
		if table.root != d.table.root || table.definition != d.table.definition || !slices.Equal(table.columns, d.table.columns) {
			return fmt.Errorf("表 %s 的结构已改变", table.name)
		}
		checked := make(map[string]bool)
		var deferredSince string
		for _, c := range batch {
			label := fmt.Sprintf("新增行 %d", -c.row)
			if c.row >= 0 {
				label = fmt.Sprintf("结果第 %d 行", c.row+1)
				if !slices.ContainsFunc(table.keys, func(k []keyPart) bool { return slices.Equal(k, c.key) }) {
					return fmt.Errorf("%s：原唯一键已失效", label)
				}
				if err := d.verifyRow(conn, c); err != nil {
					return fmt.Errorf("%s：%w", label, err)
				}
			}
			var args []any
			query := d.statement(c, parameters(&args))
			if outer && !checked[query] {
				if err := checkTransactionRollback(conn, query); err != nil {
					return fmt.Errorf("%s：%w", label, err)
				}
				checked[query] = true
			}
			affected, err := conn.ExecContext(context.Background(), query, args...)
			if err != nil {
				return fmt.Errorf("%s：%w", label, err)
			}
			n, err := affected.RowsAffected()
			if err != nil {
				return fmt.Errorf("%s：%w", label, err)
			}
			if n != 1 {
				return fmt.Errorf("%s：直接影响 %d 行，预期 1 行", label, n)
			}
			// Deferred constraints can be repaired by later rows in this batch.
			// In an outer transaction SQLite checks them at the user's COMMIT.
			if !outer {
				err := conn.Raw(func(raw any) error {
					pending, _, err := raw.(driver.Conn).Raw().Status(sqlite.DBSTATUS_DEFERRED_FKS, false)
					if pending == 0 {
						deferredSince = ""
					} else if deferredSince == "" {
						deferredSince = label
					}
					return err
				})
				if err != nil {
					return err
				}
			}
		}
		if deferredSince != "" {
			return fmt.Errorf("从%s起仍有未满足的延迟外键约束：%w", deferredSince, sqlite.CONSTRAINT_FOREIGNKEY)
		}
		return nil
	})
}
