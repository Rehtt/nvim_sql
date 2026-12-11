package db

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
)

// KeyPart 是唯一键中的一列。Coll 是驱动定义的比较规则，为空时使用列默认规则。
type KeyPart struct {
	Column int    `json:"column"`
	Coll   string `json:"coll"`
}

// Table 是行草稿绑定的基表。
type Table struct {
	Name    string   `json:"name"`
	Columns []Column `json:"columns"`
	// Keys 是可用于定位行的唯一键，按优先级排列，主键在前。
	Keys [][]KeyPart `json:"keys"`
	// OrderKey 是预览的排序键，优先使用完整主键，其次使用能确定顺序的唯一键。
	OrderKey []KeyPart `json:"order_key"`
	// Version 由驱动定义，应用草稿前用它检查表结构是否改变。
	Version string `json:"version"`
}

// OrderBy 使用索引的列顺序和比较规则生成预览排序子句。
func (t *Table) OrderBy(quote func(string) string) string {
	if len(t.OrderKey) == 0 {
		return ""
	}
	terms := make([]string, len(t.OrderKey))
	for i, part := range t.OrderKey {
		terms[i] = quote(t.Columns[part.Column].Name)
		if part.Coll != "" {
			terms[i] += " COLLATE " + quote(part.Coll)
		}
	}
	return " ORDER BY " + strings.Join(terms, ", ")
}

// RowDraft 记录一个可编辑结果上的新增、修改和删除。
type RowDraft struct {
	Table          *Table
	Fields         []int // 结果列到基表列的映射，表达式为 -1。
	SnapshotFields []int // 基表列在游标行中的位置。
	Original       [][]any
	Changes        []*RowChange // 按行首次变脏的顺序。
	ByRow          map[int]*RowChange
	nextNew        int
}

type RowChange struct {
	Row      int   // 当前结果中的下标，未显示的修改可在页外。新增行使用负数编号。
	Original []any // 首次编辑时的整行快照，翻页后继续用它检查冲突。
	Anchor   int   // 新增行所在页的起始位置。
	Key      []KeyPart
	Values   map[int]any // INSERT 中缺少的字段使用数据库默认值。
	Deleted  bool
}

// NewRowDraft 创建空草稿。fields 的长度等于结果列数。
func NewRowDraft(table *Table, fields, snapshotFields []int) *RowDraft {
	return &RowDraft{Table: table, Fields: fields, SnapshotFields: snapshotFields, ByRow: make(map[int]*RowChange)}
}

// KeyFor 选择第一个在查询中完整投影且各分量均有值的唯一键。
func (d *RowDraft) KeyFor(row int) ([]KeyPart, error) {
	var missing []string
	projected := false
	for _, key := range d.Table.Keys {
		var names []string
		nonnull := true
		for _, p := range key {
			if !slices.Contains(d.Fields, p.Column) {
				names = append(names, d.Table.Columns[p.Column].Name)
			}
			if d.Original[row][p.Column] == nil {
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

func (d *RowDraft) track(c *RowChange) {
	d.Changes = append(d.Changes, c)
	d.ByRow[c.Row] = c
}

// RebindPage 将草稿关联到新页中仍具备相同原始唯一键的行。
// 调用方已确认两页的表结构和投影一致。
func (d *RowDraft) RebindPage(page *RowDraft) {
	d.Original = page.Original
	clear(d.ByRow)
	for _, c := range d.Changes {
		if c.Row >= 0 {
			c.Row = slices.IndexFunc(d.Original, func(row []any) bool {
				for _, p := range c.Key {
					if !SameValue(row[p.Column], c.Original[p.Column]) {
						return false
					}
				}
				return true
			})
			if c.Row < 0 {
				c.Row = len(d.Original)
				continue
			}
		}
		d.ByRow[c.Row] = c
	}
}

// Add 新增一行草稿并返回它的负数编号。
func (d *RowDraft) Add(anchor int, values map[int]any) int {
	d.nextNew--
	d.track(&RowChange{Row: d.nextNew, Anchor: anchor, Values: values})
	return d.nextNew
}

func (d *RowDraft) existing(row int) (*RowChange, error) {
	if c := d.ByRow[row]; c != nil {
		return c, nil
	}
	key, err := d.KeyFor(row)
	if err != nil {
		return nil, err
	}
	c := &RowChange{Row: row, Original: d.Original[row], Key: key, Values: make(map[int]any)}
	d.track(c)
	return c, nil
}

// Undo 撤销一行的全部草稿。
func (d *RowDraft) Undo(row int) {
	if c := d.ByRow[row]; c != nil {
		i := slices.Index(d.Changes, c)
		d.Changes = slices.Delete(d.Changes, i, i+1)
		delete(d.ByRow, row)
	}
}

// Discard 放弃全部草稿。
func (d *RowDraft) Discard() {
	d.Changes = nil
	clear(d.ByRow)
}

// SameValue 比较两个行值，[]byte 按内容比较。
func SameValue(a, b any) bool {
	if x, ok := a.([]byte); ok {
		y, ok := b.([]byte)
		return ok && bytes.Equal(x, y)
	}
	return a == b
}

// Set 修改一个字段。改回原值时去掉这一项，整行无修改时撤销该行。
func (d *RowDraft) Set(row, col int, v any) error {
	c, err := d.existing(row)
	if err != nil {
		return err
	}
	if row >= 0 && SameValue(c.Original[col], v) {
		delete(c.Values, col)
	} else {
		c.Values[col] = v
	}
	if row >= 0 && len(c.Values) == 0 && !c.Deleted {
		d.Undo(row)
	}
	return nil
}

// ToggleDelete 标记或取消删除。新增行直接移除。
func (d *RowDraft) ToggleDelete(row int) error {
	if row < 0 {
		d.Undo(row)
		return nil
	}
	c, err := d.existing(row)
	if err != nil {
		return err
	}
	c.Deleted = !c.Deleted
	if !c.Deleted && len(c.Values) == 0 {
		d.Undo(row)
	}
	return nil
}

// Batch 按删除、更新、新增排列草稿。
func (d *RowDraft) Batch() []*RowChange {
	batch := slices.Clone(d.Changes)
	rank := func(c *RowChange) int {
		if c.Deleted {
			return 0
		}
		if c.Row >= 0 {
			return 1
		}
		return 2
	}
	slices.SortStableFunc(batch, func(a, b *RowChange) int { return rank(a) - rank(b) })
	return batch
}
