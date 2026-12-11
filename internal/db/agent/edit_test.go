package agent

import (
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Rehtt/nvim_sql/internal/db"
)

func TestSQLiteRowEditor(t *testing.T) {
	backend := testSQLite(t)
	conn := testConn(t, backend)
	editor := conn.(db.RowEditor)
	execSQL(t, conn, `CREATE TABLE sample (id INTEGER PRIMARY KEY, name TEXT, amount REAL, payload BLOB)`)
	execSQL(t, conn, `INSERT INTO sample VALUES (9007199254740993, '原值', 1.25, X'00FF'), (9007199254740995, '待删除', 2.5, X'11')`)

	readDraft := func() *db.RowDraft {
		t.Helper()
		cursor, draft, err := editor.QueryEditable(t.Context(), "SELECT name, id FROM sample ORDER BY id")
		if err != nil || cursor == nil || draft == nil {
			t.Fatalf("QueryEditable 返回 %v、%v，错误 %v", cursor, draft, err)
		}
		t.Cleanup(func() { _ = cursor.Close() })
		if !slices.Equal(cursor.Columns(), []string{"name", "id"}) ||
			!slices.Equal(draft.Fields, []int{1, 0}) ||
			!slices.Equal(draft.SnapshotFields, []int{1, 0, 2, 3}) ||
			!slices.Equal(draft.Table.OrderKey, []db.KeyPart{{Column: 0}}) ||
			draft.Table.Version == "" || draft.Original != nil {
			t.Fatalf("结果列或草稿不符，列 %v，草稿 %+v，基表 %+v", cursor.Columns(), draft, draft.Table)
		}
		if err := cursor.Fetch(t.Context(), func(row []any) bool {
			snapshot := make([]any, len(draft.SnapshotFields))
			for i, field := range draft.SnapshotFields {
				snapshot[i] = row[field]
			}
			draft.Original = append(draft.Original, snapshot)
			return true
		}); err != io.EOF {
			t.Fatal(err)
		}
		if err := cursor.Close(); err != nil {
			t.Fatal(err)
		}
		return draft
	}
	checkRows := func(want [][]any) {
		t.Helper()
		cursor := query(t, conn, "SELECT id, name, amount, payload FROM sample ORDER BY id")
		var got [][]any
		if err := cursor.Fetch(t.Context(), func(row []any) bool {
			got = append(got, row)
			return true
		}); err != io.EOF {
			t.Fatal(err)
		}
		if err := cursor.Close(); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("查询得到 %#v，预期 %#v", got, want)
		}
	}

	draft := readDraft()
	wantOriginal := [][]any{
		{int64(9007199254740993), "原值", 1.25, []byte{0, 255}},
		{int64(9007199254740995), "待删除", 2.5, []byte{17}},
	}
	if !reflect.DeepEqual(draft.Original, wantOriginal) {
		t.Fatalf("快照为 %#v，预期 %#v", draft.Original, wantOriginal)
	}
	if err := draft.Set(0, 1, "修改后"); err != nil {
		t.Fatal(err)
	}
	if err := draft.ToggleDelete(1); err != nil {
		t.Fatal(err)
	}
	draft.Add(0, map[int]any{0: int64(9007199254740997), 1: "新增", 2: 3.75, 3: []byte{2, 128}})
	batch := draft.Batch()
	for _, change := range batch {
		if got, want := editor.RowSQL(draft, change), backend.RowSQL(draft, change); got == "" || got != want {
			t.Fatalf("RowSQL 返回 %q，预期 %q", got, want)
		}
	}
	if err := editor.ApplyRows(t.Context(), draft, batch); err != nil {
		t.Fatal(err)
	}
	wantRows := [][]any{
		{int64(9007199254740993), "修改后", 1.25, []byte{0, 255}},
		{int64(9007199254740997), "新增", 3.75, []byte{2, 128}},
	}
	checkRows(wantRows)

	draft = readDraft()
	if err := draft.Set(0, 1, "冲突修改"); err != nil {
		t.Fatal(err)
	}
	if err := draft.ToggleDelete(1); err != nil {
		t.Fatal(err)
	}
	execSQL(t, conn, `UPDATE sample SET name = '外部修改' WHERE id = 9007199254740993`)
	if err := editor.ApplyRows(t.Context(), draft, draft.Batch()); err == nil || !strings.Contains(err.Error(), "已变更") {
		t.Fatalf("ApplyRows 返回 %v，预期原行已变更", err)
	}
	wantRows[0][1] = "外部修改"
	checkRows(wantRows)
}

func TestSQLiteQueryNotEditable(t *testing.T) {
	conn := testConn(t, testSQLite(t))
	editor := conn.(db.RowEditor)
	if cursor, draft, err := editor.QueryEditable(t.Context(), "SELECT 1"); cursor != nil || draft != nil || err != nil {
		t.Fatalf("不可编辑查询返回 %v、%v，错误 %v", cursor, draft, err)
	}
}

func TestSQLiteLiteral(t *testing.T) {
	backend := testSQLite(t)
	conn := testConn(t, backend)
	editor := conn.(db.RowEditor)
	for _, value := range []any{int64(9007199254740993), "含'引号\n", []byte{0, 255}, nil} {
		if got, want := editor.Literal(value), backend.Literal(value); got != want {
			t.Errorf("Literal(%#v) 返回 %q，预期 %q", value, got, want)
		}
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if got := editor.Literal("含'引号"); got != "'含''引号'" {
		t.Fatalf("连接关闭后 Literal 返回 %q", got)
	}
}

func TestSQLiteSchemaEditor(t *testing.T) {
	backend := testSQLite(t)
	conn := testConn(t, backend)
	editor := conn.(db.SchemaEditor)
	if got, want := editor.ColumnTypes(), backend.ColumnTypes(); !slices.Equal(got, want) {
		t.Fatalf("ColumnTypes 返回 %v，预期 %v", got, want)
	}
	primary := db.ColumnDef{Name: "id", Decl: "INTEGER", Primary: true}
	if err := editor.CheckColumn(primary, false); err != nil {
		t.Fatal(err)
	}
	if got, want := editor.CheckColumn(primary, true), backend.CheckColumn(primary, true); got == nil || want == nil || got.Error() != want.Error() {
		t.Fatalf("CheckColumn 返回 %v，预期 %v", got, want)
	}

	def := db.TableDef{Comment: "表注释", Columns: []db.ColumnDef{
		primary, {Name: "label", Decl: "TEXT", NotNull: true, DefaultKind: db.TextDefault, Value: "默认值"},
	}}
	sql, err := editor.CreateTableSQL("sample", def)
	if err != nil || sql == "" {
		t.Fatalf("CreateTableSQL 返回 %q，错误 %v", sql, err)
	}
	if err := editor.ApplyDDL(t.Context(), []string{sql}); err != nil {
		t.Fatal(err)
	}
	original, err := editor.TableDef("sample")
	if err != nil || !reflect.DeepEqual(original, def) {
		t.Fatalf("TableDef 返回 %+v，预期 %+v，错误 %v", original, def, err)
	}
	draft := db.TableDef{Comment: original.Comment, Columns: slices.Clone(original.Columns)}
	draft.Columns[1].Name = "title"
	draft.Columns = append(draft.Columns, db.ColumnDef{Name: "score", Decl: "REAL"})
	statements, err := editor.AlterTableSQL("sample", original, "sample", draft)
	if err != nil || len(statements) != 2 {
		t.Fatalf("AlterTableSQL 返回 %v，错误 %v", statements, err)
	}
	if err := editor.ApplyDDL(t.Context(), statements); err != nil {
		t.Fatal(err)
	}
	wantColumns := []db.Column{
		{Name: "id", Decl: "INTEGER"}, {Name: "title", Decl: "TEXT"}, {Name: "score", Decl: "REAL"},
	}
	if got, err := conn.Columns("sample"); err != nil || !slices.Equal(got, wantColumns) {
		t.Fatalf("Columns 返回 %v，预期 %v，错误 %v", got, wantColumns, err)
	}
}
