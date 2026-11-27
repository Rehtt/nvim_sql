package main

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func execRowsSQL(t *testing.T, conn *sql.Conn, query string) {
	t.Helper()
	if _, err := conn.ExecContext(context.Background(), query); err != nil {
		t.Fatal(query, err)
	}
}
func editableResult(t *testing.T, conn *sql.Conn, query string, size int) *result {
	t.Helper()
	r, err := startQuery(conn, query)
	if err != nil {
		t.Fatal(query, err)
	}
	t.Cleanup(r.close)
	if err := r.readPage(0, size); err != nil || r.edit == nil {
		t.Fatalf("editable %s: %v, %v", query, r.edit, err)
	}
	return r
}
func checkScalar(t *testing.T, conn *sql.Conn, query, want string) {
	t.Helper()
	var got string
	if err := conn.QueryRowContext(context.Background(), query).Scan(&got); err != nil || got != want {
		t.Fatalf("%s = %q, want %q: %v", query, got, want, err)
	}
}
func TestRowQueryOriginAndShape(t *testing.T) {
	c := ddlTestConn(t)
	execRowsSQL(t, c, `CREATE TABLE users(id INTEGER PRIMARY KEY,name TEXT,label TEXT GENERATED ALWAYS AS (upper(name)));
 INSERT INTO users(id,name) VALUES(7,'Ada'),(8,'Grace');CREATE VIEW v AS SELECT * FROM users;CREATE TABLE ids(id)`)
	r := editableResult(t, c, `SELECT u.id AS 编号,name,upper(name) AS label,u.label FROM main.users AS u WHERE id>2 ORDER BY 编号 DESC LIMIT 1 OFFSET 1`, 10)
	if !slices.Equal(r.columns, []string{"编号", "name", "label", "label"}) || !slices.Equal(r.edit.fields, []int{0, 1, -1, 2}) || !r.edit.table.columns[2].generated {
		t.Fatal(r.columns, r.edit)
	}
	d := r.edit
	if err := d.set(0, 0, int64(9)); err != nil {
		t.Fatal(err)
	}
	if err := d.set(0, 1, "Changed"); err != nil {
		t.Fatal(err)
	}
	if got := d.statement(d.changes[0], valueSQL); !strings.Contains(got, `SET "id" = 9, "name" = 'Changed' WHERE "id" COLLATE "BINARY" = 7`) {
		t.Fatal(got)
	}
	if err := d.apply(c, d.batch()); err != nil {
		t.Fatal(err)
	}
	checkScalar(t, c, "SELECT label FROM users WHERE id=9", "CHANGED")
	for _, q := range []string{
		"SELECT u.* FROM users AS u JOIN users AS v USING(id)",
		"SELECT a.id FROM users a, users b",
		"SELECT * FROM (SELECT * FROM users)",
		"WITH x AS (SELECT * FROM users) SELECT * FROM x",
		"SELECT id,(SELECT upper(name)) FROM users",
		"SELECT id FROM users WHERE EXISTS (SELECT 1)",
		"SELECT id FROM users WHERE id IN ids",
		"SELECT id FROM users ORDER BY (SELECT 1)",
		"SELECT DISTINCT id FROM users", "SELECT id FROM users GROUP BY id",
		"SELECT id,abs(max(id)) FROM users", "SELECT id,count(*) FROM users",
		"SELECT id,row_number() OVER (ORDER BY id) FROM users",
		"SELECT id FROM users UNION ALL SELECT id FROM users", "SELECT * FROM v",
	} {
		r, err := startQuery(c, q)
		if err != nil {
			t.Fatal(q, err)
		}
		if r.edit != nil {
			t.Errorf("should be read only: %s", q)
		}
		r.close()
	}
	execRowsSQL(t, c, "CREATE TEMP TABLE users(id INTEGER PRIMARY KEY,name TEXT)")
	for _, q := range []string{"SELECT * FROM users", "SELECT * FROM temp.users", "SELECT upper(name) FROM users"} {
		r, err := startQuery(c, q)
		if err != nil {
			t.Fatal(err)
		}
		if r.edit != nil {
			t.Fatal(q)
		}
		r.close()
	}
	execRowsSQL(t, c, "DROP TABLE temp.users; CREATE TEMP VIEW users AS SELECT * FROM main.users")
	r, err := startQuery(c, "SELECT * FROM users")
	if err != nil || r.edit != nil {
		t.Fatal(r, err)
	}
	r.close()
	r = editableResult(t, c, "SELECT a.* FROM main.users a ORDER BY id", 10)
	if len(r.edit.table.keys) != 1 || len(r.data) != 2 {
		t.Fatal(r.edit.table.keys, r.data)
	}
}

func TestRowKeys(t *testing.T) {
	c := ddlTestConn(t)
	execRowsSQL(t, c, `CREATE TABLE t(a TEXT COLLATE NOCASE,b,code,other,PRIMARY KEY(b,a));
 CREATE UNIQUE INDEX alt ON t(code COLLATE BINARY);
 CREATE UNIQUE INDEX partial ON t(other) WHERE other IS NOT NULL;
 CREATE UNIQUE INDEX expr ON t(other,lower(code));
 INSERT INTO t VALUES('X',1,'A','q'),('x',2,'a','w'),('z',NULL,NULL,'e')`)
	for _, tc := range []struct {
		query, want string
		cols        []int
	}{
		{"SELECT * FROM t WHERE b=1", "", []int{1, 0}},
		{"SELECT a,code FROM t WHERE b=2", "", []int{2}},
		{"SELECT a FROM t WHERE b=1", "b", nil},
		{"SELECT code FROM t WHERE b IS NULL", "NULL", nil},
		{"SELECT other FROM t WHERE b=2", "b", nil},
	} {
		r := editableResult(t, c, tc.query, 10)
		key, err := r.edit.keyFor(0)
		if tc.want != "" {
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatal(tc, err)
			}
			continue
		}
		var cols []int
		for _, k := range key {
			cols = append(cols, k.column)
		}
		if err != nil || !slices.Equal(cols, tc.cols) {
			t.Fatal(tc, key, err)
		}
	}
	execRowsSQL(t, c, `CREATE TABLE collated(k TEXT COLLATE NOCASE,v);
 CREATE UNIQUE INDEX binary_key ON collated(k COLLATE BINARY);
 INSERT INTO collated VALUES('A',1),('a',2)`)
	r := editableResult(t, c, "SELECT * FROM collated ORDER BY v", 10)
	d := r.edit
	if err := d.toggleDelete(1); err != nil {
		t.Fatal(err)
	}
	if err := d.apply(c, d.batch()); err != nil {
		t.Fatal(err)
	}
	checkScalar(t, c, "SELECT group_concat(k) FROM collated", "A")
	execRowsSQL(t, c, "DROP INDEX binary_key")
	if err := d.apply(c, d.batch()); err == nil || !strings.Contains(err.Error(), "唯一键") {
		t.Fatal(err)
	}
	execRowsSQL(t, c, "CREATE TABLE pair(x,y,v,PRIMARY KEY(y,x)) WITHOUT ROWID; INSERT INTO pair VALUES('a',1,'old')")
	r = editableResult(t, c, `SELECT y AS second,x AS "first",v FROM pair`, 10)
	if err := r.edit.set(0, 1, int64(3)); err != nil {
		t.Fatal(err)
	}
	if err := r.edit.apply(c, r.edit.batch()); err != nil {
		t.Fatal(err)
	}
	checkScalar(t, c, "SELECT v FROM pair WHERE x='a' AND y=3", "old")
}

func TestRowValuesAndAtomicBatch(t *testing.T) {
	c := ddlTestConn(t)
	execRowsSQL(t, c, `CREATE TABLE t(id INTEGER PRIMARY KEY, v UNIQUE ON CONFLICT REPLACE, hidden DEFAULT 'default', dt DATETIME, flag BOOLEAN);
 INSERT INTO t VALUES(7,'first','old','2024-01-01',1),(8,'second','old','2024-01-02',0)`)
	r := editableResult(t, c, "SELECT id,v FROM t ORDER BY id", 10)
	d := r.edit
	if !reflect.DeepEqual(d.original[0], []any{int64(7), "first", "old", "2024-01-01", int64(1)}) {
		t.Fatal(d.original)
	}
	if err := d.set(0, 1, "second"); err != nil {
		t.Fatal(err)
	}
	d.add(0, map[int]any{1: ""})
	d.add(0, map[int]any{1: nil})
	d.add(0, map[int]any{1: []byte{0, 255}})
	d.add(0, map[int]any{1: []byte{}})
	d.add(0, map[int]any{1: 1.0})
	d.add(0, map[int]any{1: "?'\x00bytes"})
	d.add(0, map[int]any{})
	if err := d.toggleDelete(1); err != nil {
		t.Fatal(err)
	}
	batch := d.batch()
	if batch[0].row != 1 || batch[1].row != 0 || !strings.Contains(d.statement(batch[len(batch)-1], valueSQL), "DEFAULT VALUES") {
		t.Fatal(batch)
	}
	execRowsSQL(t, c, "BEGIN")
	if err := d.apply(c, batch); err != nil {
		t.Fatal(err)
	}
	checkScalar(t, c, `SELECT group_concat(typeof(v)||':'||hex(v), ',') FROM (SELECT v FROM t ORDER BY id)`, "text:7365636F6E64,text:,null:,blob:00FF,blob:,real:312E30,text:3F27006279746573,null:")
	checkScalar(t, c, "SELECT count(*) FROM t WHERE hidden='default'", "7")
	execRowsSQL(t, c, "ROLLBACK")
	checkScalar(t, c, "SELECT group_concat(v) FROM (SELECT v FROM t ORDER BY id)", "first,second")
	// Failure part way through the same batch must not honor the table's REPLACE policy.
	d.add(0, map[int]any{1: "second"})
	execRowsSQL(t, c, "BEGIN;INSERT INTO t(id,v) VALUES(1,'outer')")
	if err := d.apply(c, d.batch()); err == nil || !strings.Contains(err.Error(), "新增行 8") {
		t.Fatal(err)
	}
	checkScalar(t, c, "SELECT group_concat(v) FROM (SELECT v FROM t ORDER BY id)", "outer,first,second")
	execRowsSQL(t, c, "ROLLBACK")
}

func TestRowConflictsAcrossConnections(t *testing.T) {
	for _, tc := range []struct{ external, reason string }{
		{"UPDATE t SET hidden=X'43' WHERE id=3", "hidden"},
		{"DELETE FROM t WHERE id=3", "消失"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "shared.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			conn, err := db.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			other, err := db.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			execRowsSQL(t, conn, "PRAGMA journal_mode=WAL;CREATE TABLE t(id INTEGER PRIMARY KEY, hidden); INSERT INTO t VALUES(1,'A'),(2,'A'),(3,'C'),(4,'D')")
			r := editableResult(t, conn, "SELECT id FROM t ORDER BY id", 1)
			if r.rows == nil {
				t.Fatal("no active cursor")
			}
			execRowsSQL(t, other, tc.external)
			if err := r.readPage(1, 1); err != nil {
				t.Fatal(err)
			}
			d := r.edit
			if err := d.toggleDelete(0); err != nil {
				t.Fatal(err)
			}
			if err := d.set(2, 0, int64(9)); err != nil {
				t.Fatal(err)
			}
			r.close()
			err = d.apply(conn, d.batch())
			if err == nil || !strings.Contains(err.Error(), tc.reason) || !strings.Contains(err.Error(), "第 3 行") || len(d.changes) != 2 {
				t.Fatal(err, d.changes)
			}
			checkScalar(t, conn, "SELECT id FROM t WHERE id=1", "1")
			d.undo(2)
			if err := d.apply(conn, d.batch()); err != nil {
				t.Fatal(err)
			}
			checkScalar(t, other, "SELECT count(*) FROM t WHERE id=1", "0")
		})
	}
}

func TestRowAffectedCheck(t *testing.T) {
	c := ddlTestConn(t)
	execRowsSQL(t, c, `CREATE TABLE t(id INTEGER PRIMARY KEY);
 CREATE TRIGGER skip BEFORE INSERT ON t WHEN NEW.id=2 BEGIN SELECT RAISE(IGNORE); END`)
	r := editableResult(t, c, "SELECT * FROM t", 10)
	for _, id := range []int64{1, 2} {
		r.edit.add(0, map[int]any{0: id})
	}
	err := r.edit.apply(c, r.edit.batch())
	if err == nil || !strings.Contains(err.Error(), "直接影响 0 行") {
		t.Fatal(err)
	}
	checkScalar(t, c, "SELECT count(*) FROM t", "0")
}

func TestRowSQLLiterals(t *testing.T) {
	c := ddlTestConn(t)
	for _, v := range []any{nil, int64(-1), 1.0, []byte{}, "", "O'Brien?", "中\x00文", []byte{0, 255}} {
		q := "SELECT typeof(" + valueSQL(v) + ")=typeof(?1) AND " + valueSQL(v) + " IS ?1"
		var ok bool
		if err := c.QueryRowContext(context.Background(), q, v).Scan(&ok); err != nil || !ok {
			t.Fatal(fmt.Sprint(v), q, err)
		}
	}
}

func TestTriggerCannotRollbackOuterWork(t *testing.T) {
	c := ddlTestConn(t)
	execRowsSQL(t, c, `CREATE TABLE t(id INTEGER PRIMARY KEY);
 CREATE TRIGGER stop BEFORE INSERT ON t WHEN NEW.id=2 BEGIN SELECT RAISE(ROLLBACK,'stop'); END;
 BEGIN; INSERT INTO t VALUES(1)`)
	r := editableResult(t, c, "SELECT * FROM t", 10)
	r.edit.add(0, map[int]any{0: int64(2)})
	err := r.edit.apply(c, r.edit.batch())
	if err == nil || !strings.Contains(err.Error(), "外层事务") {
		t.Fatal(err)
	}
	checkScalar(t, c, "SELECT group_concat(id) FROM t", "1")
	execRowsSQL(t, c, "ROLLBACK")
	checkScalar(t, c, "SELECT count(*) FROM t", "0")
}

func TestRowDeferredForeignKey(t *testing.T) {
	c := ddlTestConn(t)
	execRowsSQL(t, c, `PRAGMA foreign_keys=ON;CREATE TABLE family(id INTEGER PRIMARY KEY, parent REFERENCES family DEFERRABLE INITIALLY DEFERRED)`)
	r := editableResult(t, c, "SELECT * FROM family", 10)
	r.edit.add(0, map[int]any{0: int64(1), 1: int64(2)})
	err := r.edit.apply(c, r.edit.batch())
	if err == nil || !strings.Contains(err.Error(), "新增行 1") {
		t.Fatal(err)
	}
	checkScalar(t, c, "SELECT count(*) FROM family", "0")
	r.edit.add(0, map[int]any{0: int64(2)})
	if err := r.edit.apply(c, r.edit.batch()); err != nil {
		t.Fatal(err)
	}
	checkScalar(t, c, "SELECT count(*) FROM family", "2")
}
