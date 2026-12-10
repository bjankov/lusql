package engine_test

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// Step 64: engine.Open and Close on a data directory (D-23, D-27, D-29,
// D-30, D-40, D-25, D-32, D-46, D-41; Phase 7 conventions: files, memory
// mode, statement protocol, startup, new directory, CREATE INDEX order).
//
// State is compared through the exported API only: SELECTs with ORDER BY (or
// with at most one row), `.plan`, RowCount, Table and IndexLookup. Rows of
// IndexLookup have no defined order, so they are compared as multisets
// (never sorted, D-45).

// --- helpers ----------------------------------------------------------------

func dkOpen(t *testing.T, dir string, frames int) *engine.Engine {
	t.Helper()
	e, err := engine.Open(dir, engine.Options{PoolFrames: frames})
	if err != nil {
		t.Fatalf("Open(%q, %d): %v", dir, frames, err)
	}
	return e
}

func dkClose(t *testing.T, e *engine.Engine) {
	t.Helper()
	if err := e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// dkExec runs sql, which must be one statement, and returns its Result.
func dkExec(t *testing.T, e *engine.Engine, sql string) engine.Result {
	t.Helper()
	rs := e.Execute(sql)
	if len(rs) != 1 {
		t.Fatalf("Execute(%.100q) gave %d results, want 1", sql, len(rs))
	}
	return rs[0]
}

func dkOK(t *testing.T, e *engine.Engine, sql string) engine.Result {
	t.Helper()
	r := dkExec(t, e, sql)
	if r.Err != nil {
		t.Fatalf("Execute(%.100q): unexpected error %v", sql, r.Err)
	}
	return r
}

// dkErrStr describes an error by its dberr kinds and its text.
func dkErrStr(err error) string {
	if err == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%v %s", errKinds(err), err.Error())
}

// dkResult describes every field of a Result, rows in the order returned.
func dkResult(r engine.Result) string {
	return fmt.Sprintf("tag=%v count=%d cols=%q rows=%v plan=%q err=%s",
		r.Tag, r.Count, r.Columns, r.Rows, r.Plan, dkErrStr(r.Err))
}

// dkMultiset counts each row's description.
func dkMultiset(rows [][]value.Value) map[string]int {
	m := map[string]int{}
	for _, r := range rows {
		m[fmt.Sprintf("%v", r)]++
	}
	return m
}

// dkFiles returns the names of the regular files in dir.
func dkFiles(t *testing.T, dir string) map[string]bool {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", dir, err)
	}
	m := map[string]bool{}
	for _, de := range ents {
		if de.Type().IsRegular() {
			m[de.Name()] = true
		}
	}
	return m
}

func dkWantFiles(t *testing.T, what string, got, want map[string]bool) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Fatalf("%s: files %v, want %v", what, got, want)
	}
}

func dkHas(t *testing.T, dir string, names ...string) {
	t.Helper()
	fs := dkFiles(t, dir)
	for _, n := range names {
		if !fs[n] {
			t.Fatalf("directory holds %v, want a file %q", fs, n)
		}
	}
}

func dkHasNot(t *testing.T, dir string, names ...string) {
	t.Helper()
	fs := dkFiles(t, dir)
	for _, n := range names {
		if fs[n] {
			t.Fatalf("directory holds %v, want no file %q", fs, n)
		}
	}
}

// dkCopyDir copies the regular files of src into a new directory.
func dkCopyDir(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	for name := range dkFiles(t, src) {
		data, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

func dkWantExecErr(t *testing.T, what string, err error) {
	t.Helper()
	var ee *dberr.ExecError
	if !errors.As(err, &ee) {
		t.Fatalf("%s: err = %v (%T), want *dberr.ExecError", what, err, err)
	}
}

func dkWantBindErr(t *testing.T, what string, err error) {
	t.Helper()
	var be *dberr.BindError
	if !errors.As(err, &be) {
		t.Fatalf("%s: err = %v (%T), want *dberr.BindError", what, err, err)
	}
}

// dkLookup names one IndexLookup call.
type dkLookup struct {
	index string
	key   value.Value
}

// dkProbe is the set of reads that make up a database's visible state.
type dkProbe struct {
	queries []string
	tables  []string
	lookups []dkLookup
}

// dkState is what a dkProbe saw.
type dkState struct {
	lines   []string
	lookups []map[string]int
}

func dkSnapshot(e *engine.Engine, p dkProbe) dkState {
	var s dkState
	for _, q := range p.queries {
		rs := e.Execute(q)
		for _, r := range rs {
			s.lines = append(s.lines, q+" => "+dkResult(r))
		}
	}
	for _, name := range p.tables {
		tb, err := e.Table(name)
		s.lines = append(s.lines, fmt.Sprintf("Table(%s) => %v %s", name, tb, dkErrStr(err)))
		n, err := e.RowCount(name)
		s.lines = append(s.lines, fmt.Sprintf("RowCount(%s) => %d %s", name, n, dkErrStr(err)))
	}
	for _, l := range p.lookups {
		rows, err := e.IndexLookup(l.index, l.key)
		s.lines = append(s.lines, fmt.Sprintf("IndexLookup(%s, %v) err => %s", l.index, l.key, dkErrStr(err)))
		s.lookups = append(s.lookups, dkMultiset(rows))
	}
	return s
}

func dkSameState(t *testing.T, what string, got, want dkState) {
	t.Helper()
	if len(got.lines) != len(want.lines) || len(got.lookups) != len(want.lookups) {
		t.Fatalf("%s: state has %d lines and %d lookups, want %d and %d",
			what, len(got.lines), len(got.lookups), len(want.lines), len(want.lookups))
	}
	for i := range want.lines {
		if got.lines[i] != want.lines[i] {
			t.Fatalf("%s: state line %d:\n got  %.600s\n want %.600s", what, i, got.lines[i], want.lines[i])
		}
	}
	for i := range want.lookups {
		if !maps.Equal(got.lookups[i], want.lookups[i]) {
			t.Fatalf("%s: lookup %d gives rows %.600v, want %.600v", what, i, got.lookups[i], want.lookups[i])
		}
	}
}

// --- the persistence script ---------------------------------------------------

// dkBig is the 1 MiB TEXT value of the script.
var dkBig = strings.Repeat("m", 1<<20)

// dkScript returns the script of acceptance lines 2 and 3, one statement per
// entry: three tables with every column kind, NULLs, an ALTERed column, a
// 1 MiB TEXT value, updated and deleted rows, hash and B+ tree indexes, and a
// few statements that fail and must change nothing.
func dkScript() []string {
	var orders strings.Builder
	orders.WriteString("INSERT INTO orders VALUES ")
	for i := 1; i <= 300; i++ {
		if i > 1 {
			orders.WriteString(", ")
		}
		note := "'n" + strings.Repeat("x", i%40) + "'"
		if i%13 == 0 {
			note = "NULL"
		}
		fmt.Fprintf(&orders, "(%d, %d, %d, %s)", i, i%7+1, (i*37)%101, note)
	}
	orders.WriteString(";")
	return []string{
		"CREATE TABLE Users (id INTEGER, name TEXT, active BOOLEAN);",
		"INSERT INTO users VALUES (1, 'ann', TRUE), (2, 'bob', FALSE), (3, NULL, NULL), (4, 'cy', TRUE), (5, 'bob', NULL);",
		"CREATE INDEX Users_Name ON users(name) USING HASH;",
		"CREATE TABLE Docs (id INTEGER, body TEXT);",
		"INSERT INTO docs VALUES (1, '" + dkBig + "'), (2, 'short'), (3, NULL);",
		"CREATE INDEX docs_id ON docs(id) USING BTREE;",
		"ALTER TABLE users ADD COLUMN score INTEGER;",
		"INSERT INTO users VALUES (6, 'dee', FALSE, 60), (7, NULL, TRUE, NULL);",
		"UPDATE users SET score = 10 WHERE id <= 3;",
		"CREATE TABLE ORDERS (id INTEGER, user_id INTEGER, total INTEGER, note TEXT);",
		orders.String(),
		"CREATE INDEX orders_total ON orders(total) USING BTREE;",
		"CREATE INDEX Orders_User ON orders(user_id) USING HASH;",
		"UPDATE orders SET note = '" + strings.Repeat("u", 3000) + "' WHERE id BETWEEN 10 AND 30;",
		"DELETE FROM orders WHERE total < 20;",
		"DELETE FROM users WHERE id = 2;",
		"UPDATE docs SET body = '" + strings.Repeat("d", 5000) + "' WHERE id = 2;",
		"INSERT INTO orders VALUES (1000, 6, 55, 'after delete');",
		"UPDATE users SET active = NULL, name = 'eve' WHERE id = 4;",
		"INSERT INTO users VALUES ('x', 'y', TRUE, 1);",
		"INSERT INTO docs VALUES (4, 'ok'), ('bad', 'row');",
		"CREATE INDEX docs_body ON docs(body) USING BTREE;",
		"DELETE FROM docs WHERE id = 3;",
		"UPDATE orders SET user_id = NULL WHERE id = 1000;",
	}
}

// dkScriptFails lists the statements of dkScript that must fail.
var dkScriptFails = map[int]bool{19: true, 20: true, 21: true}

func dkScriptProbe() dkProbe {
	p := dkProbe{
		queries: []string{
			"SELECT * FROM users ORDER BY id;",
			"SELECT * FROM docs ORDER BY id DESC;",
			"SELECT * FROM orders ORDER BY id;",
			"SELECT id, note FROM orders WHERE total = 55 ORDER BY id;",
			"SELECT id FROM orders WHERE total BETWEEN 30 AND 40 ORDER BY id;",
			"SELECT users.name, orders.total FROM orders JOIN users ON users.id = orders.user_id WHERE orders.total > 90 ORDER BY orders.id;",
			"SELECT id FROM users WHERE name = 'bob' ORDER BY id;",
			"SELECT id FROM users WHERE name IS NULL ORDER BY id;",
			"SELECT id FROM users WHERE active = TRUE ORDER BY id;",
			"SELECT id FROM docs WHERE id = 1;",
			".plan SELECT id, note FROM orders WHERE total = 55 ORDER BY id;",
			".plan SELECT id FROM users WHERE name = 'bob' ORDER BY id;",
			".plan SELECT id FROM docs WHERE id = 1;",
			".plan SELECT users.name, orders.total FROM orders JOIN users ON users.id = orders.user_id WHERE orders.user_id = 3 ORDER BY orders.id;",
		},
		tables: []string{"users", "docs", "orders"},
	}
	for _, k := range []value.Value{value.Text("bob"), value.Text("ann"), value.Text("eve"), value.Text("zzz")} {
		p.lookups = append(p.lookups, dkLookup{"users_name", k})
	}
	for _, k := range []int64{1, 2, 3, 4} {
		p.lookups = append(p.lookups, dkLookup{"DOCS_ID", value.Int(k)})
	}
	for _, k := range []int64{0, 19, 20, 55, 100} {
		p.lookups = append(p.lookups, dkLookup{"orders_total", value.Int(k)})
	}
	for _, k := range []int64{1, 3, 6, 7} {
		p.lookups = append(p.lookups, dkLookup{"orders_user", value.Int(k)})
	}
	p.lookups = append(p.lookups, dkLookup{"docs_body", value.Text("short")})
	return p
}

// dkRunScript runs dkScript on e, requiring each statement to succeed or fail
// as listed, and returns each statement's Result description.
func dkRunScript(t *testing.T, e *engine.Engine, after func(i int)) []string {
	t.Helper()
	var out []string
	for i, sql := range dkScript() {
		r := dkExec(t, e, sql)
		if (r.Err != nil) != dkScriptFails[i] {
			t.Fatalf("script statement %d (%.80q): err = %v, want failure %v", i, sql, r.Err, dkScriptFails[i])
		}
		out = append(out, dkResult(r))
		if after != nil {
			after(i)
		}
	}
	return out
}

// --- acceptance 1: Open of a new directory, bad directory, bad frames --------

func TestOpenCreatesMissingDirectoryWithCatalog(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	e := dkOpen(t, dir, 0)
	fi, err := os.Stat(filepath.Join(dir, "catalog"))
	if err != nil {
		t.Fatalf("after Open: %v", err)
	}
	if !fi.Mode().IsRegular() {
		t.Fatalf("catalog is %v, want a regular file", fi.Mode())
	}
	c, err := catalog.Load(dir)
	if err != nil {
		t.Fatalf("catalog.Load: %v", err)
	}
	if names := c.TableNames(); len(names) != 0 {
		t.Fatalf("new catalog has tables %v", names)
	}
	dkOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	dkOK(t, e, "INSERT INTO t VALUES (1, 'x'), (2, NULL);")
	r := dkOK(t, e, "SELECT * FROM t ORDER BY a DESC;")
	want := [][]value.Value{{value.Int(2), value.Null()}, {value.Int(1), value.Text("x")}}
	if fmt.Sprint(r.Rows) != fmt.Sprint(want) {
		t.Fatalf("rows %v, want %v", r.Rows, want)
	}
	dkClose(t, e)

	e = dkOpen(t, dir, 0)
	defer e.Close()
	r = dkOK(t, e, "SELECT * FROM t ORDER BY a DESC;")
	if fmt.Sprint(r.Rows) != fmt.Sprint(want) {
		t.Fatalf("after reopen: rows %v, want %v", r.Rows, want)
	}
}

func TestOpenEmptyDirectoryWritesCatalog(t *testing.T) {
	dir := t.TempDir()
	e := dkOpen(t, dir, 8)
	defer e.Close()
	dkHas(t, dir, "catalog")
	if _, err := e.Table("t"); err == nil {
		t.Fatal("a new database has table t")
	}
	dkOK(t, e, "CREATE TABLE t (a BOOLEAN);")
}

func TestOpenEmptyDatabaseTwice(t *testing.T) {
	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	dkClose(t, e)
	e = dkOpen(t, dir, 0)
	defer e.Close()
	dkWantFiles(t, "reopened empty database", dkFiles(t, dir), map[string]bool{"catalog": true, "wal": true})
	dkWantBindErr(t, "Table(t)", func() error { _, err := e.Table("t"); return err }())
	dkOK(t, e, "CREATE TABLE t (a INTEGER);")
}

func TestOpenRegularFileIsExecError(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	e, err := engine.Open(f, engine.Options{})
	if e != nil {
		e.Close()
	}
	dkWantExecErr(t, "Open of a regular file", err)
}

func TestOpenFewerThanEightFramesIsExecError(t *testing.T) {
	for _, frames := range []int{7, -1, 1} {
		dir := t.TempDir()
		e, err := engine.Open(dir, engine.Options{PoolFrames: frames})
		if e != nil {
			e.Close()
		}
		dkWantExecErr(t, fmt.Sprintf("Open with PoolFrames %d", frames), err)
	}
}

func TestOpenEightFramesWorks(t *testing.T) {
	dir := t.TempDir()
	e := dkOpen(t, dir, 8)
	defer e.Close()
	dkOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	dkOK(t, e, "INSERT INTO t VALUES (1, '"+strings.Repeat("z", 100000)+"');")
	if n := e.ResidentPages(); n != 8 {
		t.Fatalf("ResidentPages = %d after a 100 KB row on 8 frames, want 8", n)
	}
	if ev := e.PoolStats().Evictions; ev == 0 {
		t.Fatal("Evictions = 0 after a 100 KB row on 8 frames")
	}
}

// PoolFrames 0 means 256: a value of about 1.5 MiB needs more than 256 pages,
// so the pool fills exactly to 256 frames.
func TestOpenZeroFramesMeans256(t *testing.T) {
	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	defer e.Close()
	dkOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	dkOK(t, e, "INSERT INTO t VALUES (1, 'small');")
	dkOK(t, e, "INSERT INTO t VALUES (2, '"+strings.Repeat("w", 3<<19)+"');")
	if n := e.ResidentPages(); n != 256 {
		t.Fatalf("ResidentPages = %d after a 1.5 MiB row with PoolFrames 0, want 256", n)
	}
	if ev := e.PoolStats().Evictions; ev == 0 {
		t.Fatal("Evictions = 0 after a 1.5 MiB row on 256 frames")
	}
}

// --- acceptance 2: the script survives Close and Open ------------------------

func TestOpenScriptSurvivesCloseAndOpen(t *testing.T) {
	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	got := dkRunScript(t, e, nil)

	// Phase 1–6 behaviour is unchanged: engine.New gives the same Results.
	m := engine.New()
	want := dkRunScript(t, m, nil)
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("statement %d: disk Result %.400s, engine.New %.400s", i, got[i], want[i])
		}
	}
	probe := dkScriptProbe()
	before := dkSnapshot(e, probe)
	dkSameState(t, "disk engine vs engine.New before Close", before, dkSnapshot(m, probe))
	dkClose(t, e)

	dkHas(t, dir, "catalog", "users.heap", "docs.heap", "orders.heap",
		"users.users_name.idx", "docs.docs_id.idx", "orders.orders_total.idx", "orders.orders_user.idx")
	dkHasNot(t, dir, "Users.heap", "ORDERS.heap", "orders.Orders_User.idx", "docs.docs_body.idx")

	e = dkOpen(t, dir, 0)
	defer e.Close()
	dkSameState(t, "after Close and Open", dkSnapshot(e, probe), before)

	// The reopened database still takes every kind of statement.
	dkOK(t, e, "INSERT INTO users VALUES (8, 'bob', TRUE, 80);")
	rows, err := e.IndexLookup("users_name", value.Text("bob"))
	if err != nil {
		t.Fatal(err)
	}
	wantBob := [][]value.Value{
		{value.Int(5), value.Text("bob"), value.Null(), value.Null()},
		{value.Int(8), value.Text("bob"), value.Bool(true), value.Int(80)},
	}
	if !maps.Equal(dkMultiset(rows), dkMultiset(wantBob)) {
		t.Fatalf("IndexLookup(users_name, bob) after insert on reopened engine = %v, want %v", rows, wantBob)
	}
	r := dkOK(t, e, "SELECT id FROM docs WHERE id = 1;")
	if fmt.Sprint(r.Rows) != fmt.Sprint([][]value.Value{{value.Int(1)}}) {
		t.Fatalf("docs id 1: %v", r.Rows)
	}
	r = dkOK(t, e, "SELECT body FROM docs WHERE id = 1;")
	if len(r.Rows) != 1 || r.Rows[0][0] != value.Text(dkBig) {
		t.Fatal("the 1 MiB value did not survive Close and Open")
	}
}

// The column ALTER added keeps its place and kind, and old rows read NULL.
func TestOpenAlteredSchemaSurvives(t *testing.T) {
	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	dkOK(t, e, "CREATE TABLE t (a INTEGER);")
	dkOK(t, e, "INSERT INTO t VALUES (1);")
	dkOK(t, e, "ALTER TABLE t ADD COLUMN B TEXT;")
	dkOK(t, e, "ALTER TABLE t ADD COLUMN c BOOLEAN;")
	dkOK(t, e, "INSERT INTO t VALUES (2, 'two', FALSE);")
	dkClose(t, e)

	e = dkOpen(t, dir, 0)
	defer e.Close()
	wantSchema(t, e, "t", cols("a", value.KindInt, "b", value.KindText, "c", value.KindBool))
	r := dkOK(t, e, "SELECT * FROM t ORDER BY a;")
	want := [][]value.Value{
		{value.Int(1), value.Null(), value.Null()},
		{value.Int(2), value.Text("two"), value.Bool(false)},
	}
	if fmt.Sprint(r.Rows) != fmt.Sprint(want) {
		t.Fatalf("rows %v, want %v", r.Rows, want)
	}
}

// --- acceptance 3: a copy taken after any statement opens to that state ------

func TestOpenCopyAfterEveryStatement(t *testing.T) {
	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	defer e.Close()
	probe := dkScriptProbe()
	dkRunScript(t, e, func(i int) {
		copyDir := dkCopyDir(t, dir)
		want := dkSnapshot(e, probe)
		c := dkOpen(t, copyDir, 0)
		got := dkSnapshot(c, probe)
		dkClose(t, c)
		dkSameState(t, fmt.Sprintf("copy after statement %d", i), got, want)
	})
}

// A failed DML statement leaves the files as they were: a copy opens to the
// state before it.
func TestOpenCopyAfterFailedStatementsHasNoPartialChange(t *testing.T) {
	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	defer e.Close()
	dkOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT);")
	dkOK(t, e, "INSERT INTO t VALUES (1, 'a'), (2, 'b');")
	dkOK(t, e, "CREATE INDEX t_s ON t(s) USING BTREE;")
	long := strings.Repeat("k", 2000)
	for _, sql := range []string{
		"INSERT INTO t VALUES (3, 'c'), (4, '" + long + "');",
		"UPDATE t SET s = '" + long + "' WHERE id = 2;",
		"INSERT INTO t VALUES (5, 'e'), ('six', 'f');",
	} {
		if r := dkExec(t, e, sql); r.Err == nil {
			t.Fatalf("%.60q succeeded, want an error", sql)
		}
	}
	c := dkOpen(t, dkCopyDir(t, dir), 0)
	defer c.Close()
	r := dkOK(t, c, "SELECT * FROM t ORDER BY id;")
	want := [][]value.Value{{value.Int(1), value.Text("a")}, {value.Int(2), value.Text("b")}}
	if fmt.Sprint(r.Rows) != fmt.Sprint(want) {
		t.Fatalf("copy holds %v, want %v", r.Rows, want)
	}
	if n, err := c.RowCount("t"); err != nil || n != 2 {
		t.Fatalf("RowCount = %d, %v; want 2", n, err)
	}
}

// --- acceptance 4: DROP TABLE removes its files and its table ---------------

func TestOpenDropTableRemovesFiles(t *testing.T) {
	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	dkOK(t, e, "CREATE TABLE t1 (id INTEGER, s TEXT);")
	dkOK(t, e, "CREATE TABLE t2 (id INTEGER);")
	dkOK(t, e, "INSERT INTO t1 VALUES (1, 'a'), (2, 'b'), (3, NULL);")
	dkOK(t, e, "INSERT INTO t2 VALUES (10), (20);")
	dkOK(t, e, "CREATE INDEX t1_id ON t1(id) USING BTREE;")
	dkOK(t, e, "CREATE INDEX t1_s ON t1(s) USING HASH;")
	dkOK(t, e, "CREATE INDEX t2_id ON t2(id) USING HASH;")
	dkHas(t, dir, "t1.heap", "t1.t1_id.idx", "t1.t1_s.idx", "t2.heap", "t2.t2_id.idx")

	dkOK(t, e, "DROP TABLE T1;")
	dkWantFiles(t, "after DROP TABLE T1", dkFiles(t, dir),
		map[string]bool{"catalog": true, "wal": true, "t2.heap": true, "t2.t2_id.idx": true})
	dkWantBindErr(t, "Table(t1)", func() error { _, err := e.Table("t1"); return err }())
	dkOK(t, e, "DROP TABLE IF EXISTS t1;")
	dkWantFiles(t, "after DROP TABLE IF EXISTS t1", dkFiles(t, dir),
		map[string]bool{"catalog": true, "wal": true, "t2.heap": true, "t2.t2_id.idx": true})
	dkClose(t, e)

	e = dkOpen(t, dir, 0)
	dkWantBindErr(t, "Table(t1) after reopen", func() error { _, err := e.Table("t1"); return err }())
	_, err := e.IndexLookup("t1_s", value.Text("a"))
	dkWantBindErr(t, "IndexLookup(t1_s) after reopen", err)
	if r := dkExec(t, e, "SELECT * FROM t1;"); r.Err == nil {
		t.Fatal("SELECT from a dropped table succeeded after reopen")
	}
	r := dkOK(t, e, "SELECT * FROM t2 ORDER BY id;")
	if fmt.Sprint(r.Rows) != fmt.Sprint([][]value.Value{{value.Int(10)}, {value.Int(20)}}) {
		t.Fatalf("t2 rows %v", r.Rows)
	}
	rows, err := e.IndexLookup("t2_id", value.Int(20))
	if err != nil || len(rows) != 1 {
		t.Fatalf("IndexLookup(t2_id, 20) = %v, %v", rows, err)
	}

	dkOK(t, e, "CREATE TABLE t1 (x BOOLEAN);")
	dkHas(t, dir, "t1.heap")
	r = dkOK(t, e, "SELECT * FROM t1;")
	if len(r.Rows) != 0 {
		t.Fatalf("recreated t1 holds %v", r.Rows)
	}
	if n, err := e.RowCount("t1"); err != nil || n != 0 {
		t.Fatalf("RowCount(t1) = %d, %v; want 0", n, err)
	}
	dkOK(t, e, "CREATE INDEX t1_s ON t1(x) USING HASH;")
	dkOK(t, e, "INSERT INTO t1 VALUES (TRUE);")
	dkClose(t, e)

	e = dkOpen(t, dir, 0)
	defer e.Close()
	r = dkOK(t, e, "SELECT * FROM t1;")
	if fmt.Sprint(r.Rows) != fmt.Sprint([][]value.Value{{value.Bool(true)}}) {
		t.Fatalf("t1 after recreate and reopen: %v", r.Rows)
	}
	rows, err = e.IndexLookup("t1_s", value.Bool(true))
	if err != nil || len(rows) != 1 {
		t.Fatalf("IndexLookup(t1_s, TRUE) = %v, %v", rows, err)
	}
}

// Dropping and recreating a table in one session gives a new, empty heap file.
func TestOpenDropAndRecreateWithoutReopen(t *testing.T) {
	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	defer e.Close()
	dkOK(t, e, "CREATE TABLE t (a INTEGER);")
	dkOK(t, e, "INSERT INTO t VALUES (1), (2);")
	dkOK(t, e, "CREATE INDEX t_a ON t(a) USING BTREE;")
	dkOK(t, e, "DROP TABLE t;")
	dkHasNot(t, dir, "t.heap", "t.t_a.idx")
	dkOK(t, e, "CREATE TABLE t (a INTEGER);")
	dkHas(t, dir, "t.heap")
	if r := dkOK(t, e, "SELECT * FROM t;"); len(r.Rows) != 0 {
		t.Fatalf("recreated t holds %v", r.Rows)
	}
	dkOK(t, e, "INSERT INTO t VALUES (3);")
	c := dkOpen(t, dkCopyDir(t, dir), 0)
	defer c.Close()
	if r := dkOK(t, c, "SELECT * FROM t;"); fmt.Sprint(r.Rows) != fmt.Sprint([][]value.Value{{value.Int(3)}}) {
		t.Fatalf("copy of recreated t holds %v, want [[3]]", r.Rows)
	}
	_, err := c.IndexLookup("t_a", value.Int(1))
	dkWantBindErr(t, "IndexLookup(t_a) on the copy", err)
}

// --- acceptance 5: 5000 rows on 8 frames match engine.New --------------------

func dkBigScript() []string {
	var s []string
	s = append(s,
		"CREATE TABLE a (id INTEGER, k INTEGER, s TEXT);",
		"CREATE TABLE b (id INTEGER, a_id INTEGER, v TEXT);",
		"CREATE INDEX a_id ON a(id) USING BTREE;",
		"CREATE INDEX a_k ON a(k) USING HASH;",
	)
	for chunk := 0; chunk < 25; chunk++ {
		var ia, ib strings.Builder
		ia.WriteString("INSERT INTO a VALUES ")
		ib.WriteString("INSERT INTO b VALUES ")
		for j := 0; j < 100; j++ {
			i := chunk*100 + j
			if j > 0 {
				ia.WriteString(", ")
				ib.WriteString(", ")
			}
			fmt.Fprintf(&ia, "(%d, %d, 'a%05d-%s')", i, i%37, i, strings.Repeat("p", i%50))
			fmt.Fprintf(&ib, "(%d, %d, 'b%05d')", i, (i*7)%2500, i)
		}
		ia.WriteString(";")
		ib.WriteString(";")
		s = append(s, ia.String(), ib.String())
	}
	s = append(s,
		"CREATE INDEX b_aid ON b(a_id) USING HASH;",
		"CREATE INDEX b_v ON b(v) USING BTREE;",
		"UPDATE a SET s = '"+strings.Repeat("U", 300)+"' WHERE id BETWEEN 100 AND 400;",
		"DELETE FROM b WHERE id BETWEEN 1000 AND 1500;",
		"INSERT INTO b VALUES (9000, 3, 'late');",
		"SELECT * FROM a WHERE id = 1234;",
		"SELECT id, s FROM a WHERE k = 7 ORDER BY id;",
		"SELECT a.id, b.v FROM a JOIN b ON b.a_id = a.id WHERE a.id BETWEEN 10 AND 60 ORDER BY b.id;",
		"SELECT * FROM b WHERE v = 'b00042';",
		"SELECT * FROM b ORDER BY id DESC;",
		"SELECT * FROM a ORDER BY id;",
		"SELECT id FROM a WHERE id BETWEEN 2000 AND 2100 ORDER BY id DESC;",
		".plan SELECT id, s FROM a WHERE k = 7 ORDER BY id;",
		".plan SELECT a.id, b.v FROM a JOIN b ON b.a_id = a.id WHERE a.id BETWEEN 10 AND 60 ORDER BY b.id;",
		"UPDATE b SET a_id = NULL WHERE id < 200;",
		"SELECT id FROM b WHERE a_id IS NULL ORDER BY id;",
		"DELETE FROM a WHERE k = 3;",
		"SELECT id FROM a WHERE k = 3;",
	)
	return s
}

func TestOpenFiveThousandRowsOnEightFrames(t *testing.T) {
	dir := t.TempDir()
	d := dkOpen(t, dir, 8)
	defer d.Close()
	m := engine.New()
	for i, sql := range dkBigScript() {
		got := dkExec(t, d, sql)
		want := dkExec(t, m, sql)
		if got.Err != nil {
			t.Fatalf("statement %d (%.80q): %v", i, sql, got.Err)
		}
		if g, w := dkResult(got), dkResult(want); g != w {
			t.Fatalf("statement %d (%.80q):\n disk %.400s\n new  %.400s", i, sql, g, w)
		}
		if n := d.ResidentPages(); n > 8 {
			t.Fatalf("after statement %d: ResidentPages = %d, want at most 8", i, n)
		}
	}
	for _, tb := range []string{"a", "b"} {
		gn, gerr := d.RowCount(tb)
		wn, werr := m.RowCount(tb)
		if gn != wn || gerr != nil || werr != nil {
			t.Fatalf("RowCount(%s): disk %d %v, new %d %v", tb, gn, gerr, wn, werr)
		}
	}
	for _, l := range []dkLookup{{"a_k", value.Int(7)}, {"a_id", value.Int(2499)}, {"b_aid", value.Int(3)}, {"b_v", value.Text("b02000")}} {
		g, gerr := d.IndexLookup(l.index, l.key)
		w, werr := m.IndexLookup(l.index, l.key)
		if gerr != nil || werr != nil || !maps.Equal(dkMultiset(g), dkMultiset(w)) {
			t.Fatalf("IndexLookup(%s, %v): disk %v %v, new %v %v", l.index, l.key, g, gerr, w, werr)
		}
	}
	if n := d.ResidentPages(); n != 8 {
		t.Fatalf("ResidentPages = %d at the end, want 8 (the pool is full)", n)
	}
	if ev := d.PoolStats().Evictions; ev == 0 {
		t.Fatal("Evictions = 0 after 5000 rows on 8 frames")
	}
}

// --- acceptance 6: reads on a reopened engine write nothing ------------------

func TestOpenReadsOnReopenedEngineWriteNothing(t *testing.T) {
	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	dkOK(t, e, "CREATE TABLE t (id INTEGER, k INTEGER, s TEXT);")
	dkOK(t, e, "CREATE TABLE u (id INTEGER, name TEXT);")
	var ins strings.Builder
	ins.WriteString("INSERT INTO t VALUES ")
	for i := 0; i < 200; i++ {
		if i > 0 {
			ins.WriteString(", ")
		}
		fmt.Fprintf(&ins, "(%d, %d, 's%03d')", i, i%10, i)
	}
	ins.WriteString(";")
	dkOK(t, e, ins.String())
	dkOK(t, e, "INSERT INTO u VALUES (1, 'one'), (2, 'two'), (3, NULL);")
	dkOK(t, e, "CREATE INDEX t_id ON t(id) USING BTREE;")
	dkOK(t, e, "CREATE INDEX t_k ON t(k) USING HASH;")
	dkOK(t, e, "CREATE INDEX u_id ON u(id) USING HASH;")
	dkClose(t, e)

	e = dkOpen(t, dir, 0)
	defer e.Close()
	w0 := e.PoolStats().Writes
	check := func(what string) {
		t.Helper()
		if w := e.PoolStats().Writes; w != w0 {
			t.Fatalf("%s: Writes went from %d to %d", what, w0, w)
		}
	}
	for _, q := range []string{
		"SELECT * FROM t ORDER BY id;",
		"SELECT * FROM t WHERE id = 57;",
		"SELECT id FROM t WHERE k = 3 ORDER BY id;",
		"SELECT id FROM t WHERE id BETWEEN 20 AND 40 ORDER BY id DESC;",
		"SELECT t.id, u.name FROM t JOIN u ON u.id = t.k ORDER BY t.id;",
		"SELECT * FROM u WHERE name IS NULL;",
		".plan SELECT * FROM t WHERE id = 57;",
		".plan SELECT t.id, u.name FROM t JOIN u ON u.id = t.k ORDER BY t.id;",
	} {
		dkOK(t, e, q)
		check(q)
	}
	for _, l := range []dkLookup{{"t_id", value.Int(57)}, {"t_k", value.Int(3)}, {"u_id", value.Int(2)}, {"t_k", value.Int(99)}} {
		rows, err := e.IndexLookup(l.index, l.key)
		if err != nil {
			t.Fatalf("IndexLookup(%s, %v): %v", l.index, l.key, err)
		}
		check(fmt.Sprintf("IndexLookup(%s, %v) with %d rows", l.index, l.key, len(rows)))
	}
	if _, err := e.RowCount("t"); err != nil {
		t.Fatal(err)
	}
	check("RowCount")
	if _, err := e.Table("t"); err != nil {
		t.Fatal(err)
	}
	check("Table")

	dkOK(t, e, "INSERT INTO t VALUES (500, 5, 'new');")
	if w := e.PoolStats().Writes; w <= w0 {
		t.Fatalf("INSERT: Writes = %d, want more than %d", w, w0)
	}
}

// --- acceptance 7: a file name too long for the file system ------------------

func TestOpenCreateTableNameTooLong(t *testing.T) {
	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	dkOK(t, e, "CREATE TABLE keep (a INTEGER);")
	dkOK(t, e, "INSERT INTO keep VALUES (1);")
	before := dkFiles(t, dir)

	name := strings.Repeat("a", 300)
	r := dkExec(t, e, "CREATE TABLE "+name+" (x INTEGER, y TEXT);")
	dkWantExecErr(t, "CREATE TABLE with a 300-letter name", r.Err)
	if r.Tag != engine.TagCreateTable {
		t.Errorf("Tag = %v, want TagCreateTable", r.Tag)
	}
	if !strings.Contains(r.Err.Error(), name+".heap") {
		t.Fatalf("error %.120q... does not name the file %s.heap", r.Err.Error(), name[:10]+"...")
	}
	dkWantBindErr(t, "Table(300 letters)", func() error { _, err := e.Table(name); return err }())
	dkWantFiles(t, "after the failed CREATE TABLE", dkFiles(t, dir), before)

	// The longest name that fits: 250 letters + ".heap" is 255 bytes.
	name250 := strings.Repeat("b", 250)
	dkOK(t, e, "CREATE TABLE "+name250+" (x INTEGER);")
	dkHas(t, dir, name250+".heap")
	r = dkExec(t, e, "CREATE TABLE "+strings.Repeat("c", 251)+" (x INTEGER);")
	dkWantExecErr(t, "CREATE TABLE with a 251-letter name", r.Err)

	dkOK(t, e, "CREATE TABLE later (a TEXT);")
	dkOK(t, e, "INSERT INTO later VALUES ('ok');")
	dkOK(t, e, "INSERT INTO keep VALUES (2);")
	if r := dkOK(t, e, "SELECT * FROM later;"); fmt.Sprint(r.Rows) != fmt.Sprint([][]value.Value{{value.Text("ok")}}) {
		t.Fatalf("later: %v", r.Rows)
	}
	dkClose(t, e)

	e = dkOpen(t, dir, 0)
	defer e.Close()
	dkWantBindErr(t, "Table(300 letters) after reopen", func() error { _, err := e.Table(name); return err }())
	if _, err := e.Table(name250); err != nil {
		t.Fatalf("Table(250 letters) after reopen: %v", err)
	}
	if n, err := e.RowCount("keep"); err != nil || n != 2 {
		t.Fatalf("RowCount(keep) = %d, %v; want 2", n, err)
	}
}

func TestOpenCreateTableNameTooLongWorksInMemory(t *testing.T) {
	e := engine.New()
	name := strings.Repeat("a", 300)
	dkOK(t, e, "CREATE TABLE "+name+" (x INTEGER);")
	dkOK(t, e, "INSERT INTO "+name+" VALUES (7);")
	if r := dkOK(t, e, "SELECT * FROM "+name+";"); fmt.Sprint(r.Rows) != fmt.Sprint([][]value.Value{{value.Int(7)}}) {
		t.Fatalf("rows %v", r.Rows)
	}
}

func TestOpenCreateIndexNameTooLong(t *testing.T) {
	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	dkOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	dkOK(t, e, "INSERT INTO t VALUES (1, 'x'), (2, 'y');")
	before := dkFiles(t, dir)

	// "t." + name + ".idx" is 256 bytes for a 250-letter name.
	long := strings.Repeat("i", 250)
	r := dkExec(t, e, "CREATE INDEX "+long+" ON t(a) USING BTREE;")
	dkWantExecErr(t, "CREATE INDEX with a 256-byte file name", r.Err)
	if r.Tag != engine.TagCreateIndex {
		t.Errorf("Tag = %v, want TagCreateIndex", r.Tag)
	}
	if !strings.Contains(r.Err.Error(), "t."+long+".idx") {
		t.Fatalf("error %.120q... does not name the file t.%s.idx", r.Err.Error(), long[:10]+"...")
	}
	_, err := e.IndexLookup(long, value.Int(1))
	dkWantBindErr(t, "IndexLookup on the failed index", err)
	dkWantFiles(t, "after the failed CREATE INDEX", dkFiles(t, dir), before)
	r = dkExec(t, e, "CREATE INDEX "+strings.Repeat("h", 250)+" ON t(b) USING HASH;")
	dkWantExecErr(t, "CREATE INDEX USING HASH with a 256-byte file name", r.Err)
	dkWantFiles(t, "after the failed hash CREATE INDEX", dkFiles(t, dir), before)

	// The longest name that fits: "t." + 249 letters + ".idx" is 255 bytes.
	fits := strings.Repeat("j", 249)
	dkOK(t, e, "CREATE INDEX "+fits+" ON t(a) USING BTREE;")
	dkHas(t, dir, "t."+fits+".idx")

	dkOK(t, e, "INSERT INTO t VALUES (3, 'z');")
	dkOK(t, e, "CREATE INDEX t_b ON t(b) USING HASH;")
	rows, err := e.IndexLookup("t_b", value.Text("z"))
	if err != nil || fmt.Sprint(rows) != fmt.Sprint([][]value.Value{{value.Int(3), value.Text("z")}}) {
		t.Fatalf("IndexLookup(t_b, z) = %v, %v", rows, err)
	}
	dkClose(t, e)

	e = dkOpen(t, dir, 0)
	defer e.Close()
	_, err = e.IndexLookup(long, value.Int(1))
	dkWantBindErr(t, "IndexLookup on the failed index after reopen", err)
	rows, err = e.IndexLookup(fits, value.Int(2))
	if err != nil || fmt.Sprint(rows) != fmt.Sprint([][]value.Value{{value.Int(2), value.Text("y")}}) {
		t.Fatalf("IndexLookup(249 letters, 2) after reopen = %v, %v", rows, err)
	}
	if n, err := e.RowCount("t"); err != nil || n != 3 {
		t.Fatalf("RowCount(t) = %d, %v; want 3", n, err)
	}
}

// --- acceptance 8: CREATE INDEX USING BTREE fails on a long key --------------

func TestOpenCreateBTreeIndexKeyTooLarge(t *testing.T) {
	setup := []string{
		"CREATE TABLE d (id INTEGER, body TEXT);",
		"INSERT INTO d VALUES (1, 'short'), (2, '" + strings.Repeat("k", 2000) + "'), (3, NULL);",
	}
	stmt := "CREATE INDEX d_body ON d(body) USING BTREE;"

	m := engine.New()
	for _, s := range setup {
		dkOK(t, m, s)
	}
	want := dkExec(t, m, stmt)
	if want.Err == nil {
		t.Fatal("engine.New: CREATE INDEX on a 2000-byte TEXT value succeeded")
	}

	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	for _, s := range setup {
		dkOK(t, e, s)
	}
	before := dkFiles(t, dir)
	got := dkExec(t, e, stmt)
	if g, w := dkResult(got), dkResult(want); g != w {
		t.Fatalf("disk engine: %s\nengine.New:  %s", g, w)
	}
	dkWantFiles(t, "after the failed CREATE INDEX", dkFiles(t, dir), before)
	dkHasNot(t, dir, "d.d_body.idx")
	_, err := e.IndexLookup("d_body", value.Text("short"))
	dkWantBindErr(t, "IndexLookup(d_body)", err)
	// The failed index maintains nothing: rows still go in.
	dkOK(t, e, "INSERT INTO d VALUES (4, '"+strings.Repeat("q", 3000)+"');")
	dkClose(t, e)

	e = dkOpen(t, dir, 0)
	defer e.Close()
	_, err = e.IndexLookup("d_body", value.Text("short"))
	dkWantBindErr(t, "IndexLookup(d_body) after reopen", err)
	dkHasNot(t, dir, "d.d_body.idx")
	if n, err := e.RowCount("d"); err != nil || n != 4 {
		t.Fatalf("RowCount(d) = %d, %v; want 4", n, err)
	}
	dkOK(t, e, "CREATE INDEX d_body ON d(id) USING BTREE;")
	dkHas(t, dir, "d.d_body.idx")
	rows, err := e.IndexLookup("d_body", value.Int(1))
	if err != nil || fmt.Sprint(rows) != fmt.Sprint([][]value.Value{{value.Int(1), value.Text("short")}}) {
		t.Fatalf("IndexLookup(d_body, 1) = %v, %v", rows, err)
	}
}

// --- acceptance 9: Close ----------------------------------------------------

const dkClosedMsg = "exec error: engine closed"

// dkClosedScript has one statement of every kind; `.exit;` comes last.
var dkClosedScript = []struct {
	sql string
	tag engine.Tag
}{
	{"CREATE TABLE z (a INTEGER);", engine.TagCreateTable},
	{"CREATE TABLE t (a INTEGER);", engine.TagCreateTable},
	{"DROP TABLE t;", engine.TagDropTable},
	{"DROP TABLE IF EXISTS nope;", engine.TagDropTable},
	{"ALTER TABLE t ADD COLUMN c TEXT;", engine.TagAlterTable},
	{"CREATE INDEX t_b ON t(b) USING HASH;", engine.TagCreateIndex},
	{"INSERT INTO t VALUES (9, 'nine');", engine.TagInsert},
	{"INSERT INTO nope VALUES (1);", engine.TagInsert},
	{"UPDATE t SET b = 'x' WHERE a = 1;", engine.TagUpdate},
	{"DELETE FROM t WHERE a = 1;", engine.TagDelete},
	{"SELECT * FROM t;", engine.TagSelect},
	{"SELECT * FROM nope;", engine.TagSelect},
	{".plan SELECT * FROM t WHERE a = 1;", engine.TagPlan},
	{".exit;", engine.TagExit},
}

func dkCheckClosed(t *testing.T, e *engine.Engine) {
	t.Helper()
	var sql strings.Builder
	for i, s := range dkClosedScript {
		if i == 3 {
			sql.WriteString("SELEC oops; ")
		}
		sql.WriteString(s.sql + " ")
	}
	rs := e.Execute(sql.String())
	if len(rs) != len(dkClosedScript)+1 {
		t.Fatalf("closed engine gave %d results, want %d", len(rs), len(dkClosedScript)+1)
	}
	k := 0
	for i, r := range rs {
		if i == 3 {
			var pe *dberr.ParseError
			if !errors.As(r.Err, &pe) {
				t.Fatalf("result %d: err = %v (%T), want *dberr.ParseError", i, r.Err, r.Err)
			}
			continue
		}
		s := dkClosedScript[k]
		k++
		var ee *dberr.ExecError
		if !errors.As(r.Err, &ee) || r.Err.Error() != dkClosedMsg {
			t.Fatalf("%q on a closed engine: err = %v (%T), want %q", s.sql, r.Err, r.Err, dkClosedMsg)
		}
		if r.Tag != s.tag {
			t.Errorf("%q on a closed engine: Tag = %v, want %v", s.sql, r.Tag, s.tag)
		}
		if len(r.Rows) != 0 || len(r.Columns) != 0 || len(r.Plan) != 0 || r.Count != 0 {
			t.Errorf("%q on a closed engine: Result %+v holds output", s.sql, r)
		}
	}
	wantClosed := func(what string, err error) {
		t.Helper()
		var ee *dberr.ExecError
		if !errors.As(err, &ee) || err.Error() != dkClosedMsg {
			t.Fatalf("%s on a closed engine: err = %v (%T), want %q", what, err, err, dkClosedMsg)
		}
	}
	_, err := e.Table("t")
	wantClosed("Table(t)", err)
	_, err = e.Table("nope")
	wantClosed("Table(nope)", err)
	_, err = e.RowCount("t")
	wantClosed("RowCount(t)", err)
	_, err = e.RowCount("nope")
	wantClosed("RowCount(nope)", err)
	_, err = e.IndexLookup("t_a", value.Int(1))
	wantClosed("IndexLookup(t_a, 1)", err)
	_, err = e.IndexLookup("nope", value.Int(1))
	wantClosed("IndexLookup(nope, 1)", err)
	if err := e.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := e.Close(); err != nil {
		t.Fatalf("third Close: %v", err)
	}
	rs = e.Execute("SELECT * FROM t;")
	if len(rs) != 1 || rs[0].Err == nil || rs[0].Err.Error() != dkClosedMsg {
		t.Fatalf("SELECT after Close twice: %+v", rs)
	}
}

func dkClosedSetup(t *testing.T, e *engine.Engine) {
	t.Helper()
	dkOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	dkOK(t, e, "INSERT INTO t VALUES (1, 'one'), (2, 'two');")
	dkOK(t, e, "CREATE INDEX t_a ON t(a) USING HASH;")
}

func TestCloseDiskEngine(t *testing.T) {
	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	dkClosedSetup(t, e)
	dkClose(t, e)
	before := dkFiles(t, dir)
	dkCheckClosed(t, e)
	dkWantFiles(t, "after statements on a closed engine", dkFiles(t, dir), before)

	// Nothing the closed engine was asked to do happened.
	e = dkOpen(t, dir, 0)
	defer e.Close()
	r := dkOK(t, e, "SELECT * FROM t ORDER BY a;")
	want := [][]value.Value{{value.Int(1), value.Text("one")}, {value.Int(2), value.Text("two")}}
	if fmt.Sprint(r.Rows) != fmt.Sprint(want) {
		t.Fatalf("after reopen: %v, want %v", r.Rows, want)
	}
	dkWantBindErr(t, "Table(z)", func() error { _, err := e.Table("z"); return err }())
	rows, err := e.IndexLookup("t_a", value.Int(2))
	if err != nil || fmt.Sprint(rows) != fmt.Sprint([][]value.Value{{value.Int(2), value.Text("two")}}) {
		t.Fatalf("IndexLookup(t_a, 2) = %v, %v", rows, err)
	}
}

func TestCloseMemoryEngine(t *testing.T) {
	e := engine.New()
	dkClosedSetup(t, e)
	dkClose(t, e)
	dkCheckClosed(t, e)
}

func TestCloseEmptyEngines(t *testing.T) {
	e := engine.New()
	dkClose(t, e)
	dkClose(t, e)
	if r := dkExec(t, e, "CREATE TABLE t (a INTEGER);"); r.Err == nil || r.Err.Error() != dkClosedMsg {
		t.Fatalf("CREATE TABLE on a closed new engine: %v", r.Err)
	}

	d := dkOpen(t, t.TempDir(), 8)
	dkClose(t, d)
	dkClose(t, d)
	if r := dkExec(t, d, "CREATE TABLE t (a INTEGER);"); r.Err == nil || r.Err.Error() != dkClosedMsg {
		t.Fatalf("CREATE TABLE on a closed disk engine: %v", r.Err)
	}
}

// --- acceptance 10: concurrent readers on a reopened engine ------------------

func TestOpenConcurrentReadersOnReopenedEngine(t *testing.T) {
	const rows = 2000
	const mod = 40
	dir := t.TempDir()
	e := dkOpen(t, dir, 16)
	dkOK(t, e, "CREATE TABLE t (id INTEGER, k INTEGER, s TEXT);")
	for chunk := 0; chunk < rows/200; chunk++ {
		var b strings.Builder
		b.WriteString("INSERT INTO t VALUES ")
		for j := 0; j < 200; j++ {
			i := chunk*200 + j
			if j > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "(%d, %d, 's%04d')", i, i%mod, i)
		}
		b.WriteString(";")
		dkOK(t, e, b.String())
	}
	dkOK(t, e, "CREATE INDEX t_id ON t(id) USING BTREE;")
	dkOK(t, e, "CREATE INDEX t_k ON t(k) USING HASH;")
	dkClose(t, e)

	e = dkOpen(t, dir, 16)
	defer e.Close()
	row := func(i int) []value.Value {
		return []value.Value{value.Int(int64(i)), value.Int(int64(i % mod)), value.Text(fmt.Sprintf("s%04d", i))}
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for it := 0; it < 25; it++ {
				x := (g*251 + it*97) % rows
				k := (g*7 + it) % mod

				r := e.Execute(fmt.Sprintf("SELECT * FROM t WHERE id = %d;", x))
				if len(r) != 1 || r[0].Err != nil || fmt.Sprint(r[0].Rows) != fmt.Sprint([][]value.Value{row(x)}) {
					t.Errorf("goroutine %d: id = %d gave %+v", g, x, r)
					return
				}

				lo := x % (rows - 10)
				r = e.Execute(fmt.Sprintf("SELECT id FROM t WHERE id BETWEEN %d AND %d ORDER BY id;", lo, lo+9))
				var want [][]value.Value
				for i := lo; i <= lo+9; i++ {
					want = append(want, []value.Value{value.Int(int64(i))})
				}
				if len(r) != 1 || r[0].Err != nil || fmt.Sprint(r[0].Rows) != fmt.Sprint(want) {
					t.Errorf("goroutine %d: id BETWEEN %d AND %d gave %+v", g, lo, lo+9, r)
					return
				}

				r = e.Execute(fmt.Sprintf("SELECT id FROM t WHERE k = %d ORDER BY id DESC;", k))
				want = nil
				var wantRows [][]value.Value
				for i := rows - mod + k; i >= 0; i -= mod {
					want = append(want, []value.Value{value.Int(int64(i))})
				}
				for i := k; i < rows; i += mod {
					wantRows = append(wantRows, row(i))
				}
				if len(r) != 1 || r[0].Err != nil || fmt.Sprint(r[0].Rows) != fmt.Sprint(want) {
					t.Errorf("goroutine %d: k = %d gave %.300v", g, k, r)
					return
				}

				got, err := e.IndexLookup("t_k", value.Int(int64(k)))
				if err != nil || !maps.Equal(dkMultiset(got), dkMultiset(wantRows)) {
					t.Errorf("goroutine %d: IndexLookup(t_k, %d) gave %d rows, err %v", g, k, len(got), err)
					return
				}
				got, err = e.IndexLookup("t_id", value.Int(int64(x)))
				if err != nil || fmt.Sprint(got) != fmt.Sprint([][]value.Value{row(x)}) {
					t.Errorf("goroutine %d: IndexLookup(t_id, %d) = %v, %v", g, x, got, err)
					return
				}
				if n, err := e.RowCount("t"); err != nil || n != rows {
					t.Errorf("goroutine %d: RowCount = %d, %v", g, n, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}
