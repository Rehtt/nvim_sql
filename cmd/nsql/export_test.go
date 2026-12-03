package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/xuri/excelize/v2"
)

func testExportData() exportData {
	return exportData{
		columns: []string{"id", "name", "score", "raw"},
		rows: [][]any{
			{int64(1), "Ada, \"A\"\nx", 1.5, []byte{0xAB}},
			{int64(2), nil, nil, nil},
		},
		table:   "t",
		query:   "SELECT * FROM t",
		quote:   func(s string) string { return `"` + s + `"` },
		literal: localLiteral,
	}
}

func TestExportFormats(t *testing.T) {
	d := testExportData()
	dir := t.TempDir()
	read := func(name string, format int) string {
		path := filepath.Join(dir, name)
		if err := exportFile(context.Background(), path, format, d); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	records, err := csv.NewReader(strings.NewReader(read("a.csv", exportCSV))).ReadAll()
	if err != nil || len(records) != 3 || records[1][1] != "Ada, \"A\"\nx" || records[1][3] != "X'AB'" || records[2][1] != "" {
		t.Fatal(records, err)
	}

	var objects []map[string]any
	if err := json.Unmarshal([]byte(read("a.json", exportJSON)), &objects); err != nil || len(objects) != 2 {
		t.Fatal(objects, err)
	}
	if objects[0]["id"] != float64(1) || objects[0]["raw"] != "X'AB'" || objects[1]["name"] != nil {
		t.Fatal(objects)
	}

	want := "INSERT INTO \"t\" (\"id\", \"name\", \"score\", \"raw\") VALUES (1, 'Ada, \"A\"\nx', 1.5, X'AB');\n" +
		"INSERT INTO \"t\" (\"id\", \"name\", \"score\", \"raw\") VALUES (2, NULL, NULL, NULL);\n"
	if got := read("a.sql", exportInsert); got != want {
		t.Fatalf("got %q", got)
	}

	if err := exportFile(context.Background(), filepath.Join(dir, "a.csv"), exportCSV, d); err == nil {
		t.Fatal("existing file must not be overwritten")
	}
	if err := exportFile(context.Background(), filepath.Join(dir, "missing", "a.csv"), exportCSV, d); err == nil {
		t.Fatal("expected error for missing directory")
	}
}

func TestExportXLSX(t *testing.T) {
	d := testExportData()
	path := filepath.Join(t.TempDir(), "a.xlsx")
	if err := exportFile(context.Background(), path, exportXLSX, d); err != nil {
		t.Fatal(err)
	}
	x, err := excelize.OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	if got := x.GetSheetList(); !slices.Equal(got, []string{"数据", "导出语句"}) {
		t.Fatal(got)
	}
	rows, err := x.GetRows("数据")
	if err != nil || len(rows) != 3 {
		t.Fatal(rows, err)
	}
	if !slices.Equal(rows[0], d.columns) || rows[1][0] != "1" || rows[1][1] != "Ada, \"A\"\nx" || rows[1][2] != "1.5" || rows[1][3] != "X'AB'" {
		t.Fatal(rows)
	}
	if len(rows[2]) > 1 && (rows[2][1] != "" || len(rows[2]) > 2 && rows[2][2] != "") {
		t.Fatal("NULL must be an empty cell:", rows[2])
	}
	// Numbers stay numeric cells.
	if typ, _ := x.GetCellType("数据", "A2"); typ != excelize.CellTypeUnset && typ != excelize.CellTypeNumber {
		t.Fatal("A2 type", typ)
	}
	stmts, err := x.GetRows("导出语句")
	if err != nil || len(stmts) != 1 || len(stmts[0]) != 1 || stmts[0][0] != d.query {
		t.Fatal(stmts, err)
	}
}

func TestExportXLSXLimits(t *testing.T) {
	d := testExportData()
	d.rows = [][]any{{int64(1), strings.Repeat("x", xlsxMaxChars+1), nil, nil}}
	if err := exportFile(context.Background(), filepath.Join(t.TempDir(), "a.xlsx"), exportXLSX, d); err == nil {
		t.Fatal("expected cell length error")
	}
}

func TestExportDialog(t *testing.T) {
	t.Setenv("NVIM", "")
	u := newTerminalTest(t)
	w := u.w
	w.submit("SELECT name FROM users ORDER BY name")
	u.key(tcell.KeyTab)
	u.key(tcell.KeyTab) // Result panel.
	u.typeRunes("e")
	u.sync(t)
	if w.dialog == nil {
		t.Fatal("export dialog did not open:", u.row(23))
	}
	u.key(tcell.KeyEnter)
	u.sync(t)
	// page_size is 1, but the export covers every row.
	b, err := os.ReadFile(filepath.Join(filepath.Dir(w.configFile), "result.csv"))
	if err != nil || string(b) != "name\nAda\nGrace\nLin\n" {
		t.Fatalf("%q %v", b, err)
	}
	if w.dialog != nil || !strings.Contains(u.row(23), "已导出 3 行") {
		t.Fatal("after export:", u.row(23))
	}
	u.typeRunes("e")
	u.key(tcell.KeyEnter)
	u.sync(t)
	if w.dialog == nil || !strings.Contains(w.dialog.status.GetText(false), "已存在") {
		t.Fatal("second export should refuse to overwrite")
	}
}
