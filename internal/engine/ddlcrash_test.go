package engine_test

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"lusql/internal/catalog"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// Step 66: DDL crash points, orphan files and `catalog.tmp` at startup (D-30,
// D-23, D-29, D-40, D-46; Phase 7 conventions: statement protocol, startup,
// errors and crash testing; CREATE INDEX order and crash point names decided
// 2026-12-10).
//
// As in Step 65, a stop is a hook returning an error at one call; the stopped
// engine is abandoned and a new one is opened on the same directory. The
// reopened state is compared with an engine.New model through dkSnapshot,
// and the directory's files with the exact set the model's tables and
// indexes name (no orphan file).

// --- helpers ----------------------------------------------------------------

const (
	ptFileCreated = "ddl-file-created"
	ptCatWritten  = "catalog-written"
	ptCatRenamed  = "catalog-renamed"
	ptCatSynced   = "catalog-synced"
	ptFileDropped = "file-dropped"
)

// ddCreatePoints are the calls of CREATE TABLE and CREATE INDEX.
func ddCreatePoints() []string {
	return []string{ptFileCreated, ptCatWritten, ptCatRenamed, ptCatSynced}
}

// ddAlterPoints are the calls of ALTER TABLE.
func ddAlterPoints() []string {
	return []string{ptCatWritten, ptCatRenamed, ptCatSynced}
}

// ddDropPoints are the calls of DROP TABLE of a table with n indexes: the
// catalog points, then one file-dropped for the heap and one per index.
func ddDropPoints(n int) []string {
	ps := ddAlterPoints()
	for range n + 1 {
		ps = append(ps, ptFileDropped)
	}
	return ps
}

// ddAfter reports whether a DDL stopped at calls[failAt-1] reopens to its
// after state: from catalog-renamed on.
func ddAfter(calls []string, failAt int) bool {
	return slices.Index(calls, ptCatRenamed) < failAt
}

// ddFiles is the exact file set of a data directory: catalog, wal and names.
func ddFiles(names ...string) map[string]bool {
	m := map[string]bool{"catalog": true, "wal": true}
	for _, n := range names {
		m[n] = true
	}
	return m
}

// ddStop opens dir with a hook that fails at call failAt, runs sql, and
// checks Step 65's stop rules: the statement's *dberr.ExecError wraps the
// hook's error, the calls up to the stop are calls[:failAt], Stopped finds
// the error and a later SELECT gives the stopped error. The engine is
// abandoned as a kill would leave it.
func ddStop(t *testing.T, dir, sql string, calls []string, failAt int) {
	t.Helper()
	h := &crHook{}
	e := crOpen(t, dir, 0, h)
	crAbandon(t, e)
	stop := fmt.Errorf("crash test: stop %.40q at call %d (%s)", sql, failAt, calls[failAt-1])
	h.arm(failAt, stop)
	r := dkExec(t, e, sql)
	got := h.disarm()
	what := fmt.Sprintf("%.60q stopped at %d-%s", sql, failAt, calls[failAt-1])
	crWantStopErr(t, what, r.Err, stop)
	crWantCalls(t, what, got, calls[:failAt])
	if err := e.Stopped(); err == nil || !errors.Is(err, stop) {
		t.Fatalf("%s: Stopped = %v, want the stopping error", what, err)
	}
	crWantStopped(t, what+": a later SELECT", dkExec(t, e, "SELECT * FROM t;").Err)
}

// ddSetupDir opens a new directory, runs setup on it and closes it.
func ddSetupDir(t *testing.T, setup []string) string {
	t.Helper()
	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	for _, s := range setup {
		dkOK(t, e, s)
	}
	dkClose(t, e)
	return dir
}

// ddSame runs sql on the reopened engine and the model and checks the
// Results are equal.
func ddSame(t *testing.T, what string, e, model *engine.Engine, sql string) engine.Result {
	t.Helper()
	got := dkExec(t, e, sql)
	want := dkExec(t, model, sql)
	if g, w := dkResult(got), dkResult(want); g != w {
		t.Fatalf("%s: %.80q\n disk  %.400s\n model %.400s", what, sql, g, w)
	}
	return got
}

// ddBaseSetup is table t with rows (NULLs included) and two indexes, the
// hash one created first, and table u with an index, which every DDL below
// leaves alone.
func ddBaseSetup() []string {
	return []string{
		"CREATE TABLE t (id INTEGER, k INTEGER, s TEXT);",
		"INSERT INTO t VALUES (1, 10, 'one'), (2, 20, NULL), (3, NULL, 'three'), (4, 10, '" + strings.Repeat("w", 5000) + "');",
		"CREATE INDEX t_k ON t(k) USING HASH;",
		"CREATE INDEX t_id ON t(id) USING BTREE;",
		"CREATE TABLE u (id INTEGER, b BOOLEAN);",
		"INSERT INTO u VALUES (7, TRUE), (8, NULL);",
		"CREATE INDEX u_id ON u(id) USING BTREE;",
	}
}

// ddBaseFiles are the files of ddBaseSetup's directory.
func ddBaseFiles(extra ...string) map[string]bool {
	return ddFiles(append([]string{"t.heap", "t.t_k.idx", "t.t_id.idx", "u.heap", "u.u_id.idx"}, extra...)...)
}

func ddBaseProbe(extra ...string) dkProbe {
	p := dkProbe{
		queries: []string{
			"SELECT * FROM t ORDER BY id;",
			"SELECT * FROM u ORDER BY id;",
			".plan SELECT id FROM t WHERE k = 10;",
			".plan SELECT id FROM t WHERE id = 2;",
			".plan SELECT b FROM u WHERE id = 7;",
		},
		tables: []string{"t", "u"},
		lookups: []dkLookup{
			{"t_k", value.Int(10)}, {"t_k", value.Int(20)},
			{"t_id", value.Int(1)}, {"t_id", value.Int(4)},
			{"u_id", value.Int(7)},
		},
	}
	for _, q := range extra {
		p.queries = append(p.queries, q)
	}
	return p
}

// --- acceptance 1: the points a DDL calls with a nil-returning hook ---------

func TestDDLHookPointsWithNilHook(t *testing.T) {
	type step struct {
		sql   string
		calls []string
		fails bool
	}
	steps := []step{
		{"CREATE TABLE t (id INTEGER, k INTEGER, s TEXT);", ddCreatePoints(), false},
		{"INSERT INTO t VALUES (1, 1, 'a'), (2, 2, NULL);", crPoints(2), false},
		{"CREATE INDEX t_k ON t(k) USING HASH;", ddCreatePoints(), false},
		{"CREATE INDEX t_s ON t(s) USING BTREE;", ddCreatePoints(), false},
		{"ALTER TABLE t ADD COLUMN f BOOLEAN;", ddAlterPoints(), false},
		{"CREATE TABLE u (id INTEGER);", ddCreatePoints(), false},
		{"DROP TABLE u;", ddDropPoints(0), false},
		// Failing before the first file operation: no point at all.
		{"CREATE TABLE t (x INTEGER);", nil, true},
		{"CREATE TABLE T (x INTEGER);", nil, true},
		{"CREATE TABLE v (a INTEGER, a TEXT);", nil, true},
		{"CREATE TABLE v (a NOPE);", nil, true},
		{"CREATE INDEX t_k ON t(id) USING BTREE;", nil, true},
		{"CREATE INDEX t_x ON t(nope) USING HASH;", nil, true},
		{"CREATE INDEX t_x ON nope(id) USING HASH;", nil, true},
		{"ALTER TABLE nope ADD COLUMN c INTEGER;", nil, true},
		{"ALTER TABLE t ADD COLUMN k TEXT;", nil, true},
		{"ALTER TABLE t ADD COLUMN c NOPE;", nil, true},
		{"DROP TABLE nope;", nil, true},
		{"INSERT INTO t VALUES (3, 3, 'c', TRUE);", crPoints(1), false},
		{"DROP TABLE t;", ddDropPoints(2), false},
	}
	for _, frames := range []int{8, 0} {
		t.Run(fmt.Sprintf("frames=%d", frames), func(t *testing.T) {
			dir := t.TempDir()
			m := engine.New()
			h := &crHook{}
			e := crOpen(t, dir, frames, h)
			for i, st := range steps {
				what := fmt.Sprintf("step %d (%.60q)", i, st.sql)
				catBefore, err := os.ReadFile(filepath.Join(dir, "catalog"))
				if err != nil {
					t.Fatal(err)
				}
				filesBefore := dkFiles(t, dir)
				want := dkExec(t, m, st.sql)
				h.arm(0, nil)
				got := dkExec(t, e, st.sql)
				calls := h.disarm()
				if g, w := dkResult(got), dkResult(want); g != w {
					t.Fatalf("%s:\n disk %.300s\n New  %.300s", what, g, w)
				}
				if st.fails != (got.Err != nil) {
					t.Fatalf("%s: err = %v, want failure %v", what, got.Err, st.fails)
				}
				crWantCalls(t, what, calls, st.calls)
				if err := e.Stopped(); err != nil {
					t.Fatalf("%s: Stopped = %v, want nil", what, err)
				}
				if st.fails {
					dkWantFiles(t, what+": files", dkFiles(t, dir), filesBefore)
					catAfter, err := os.ReadFile(filepath.Join(dir, "catalog"))
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(catAfter, catBefore) {
						t.Fatalf("%s: a failed DDL changed the catalog file", what)
					}
				}
			}
			dkWantFiles(t, "after the run", dkFiles(t, dir), ddFiles())
			dkClose(t, e)
		})
	}
}

// --- acceptance 2: CREATE TABLE stopped at each point -----------------------

func TestDDLStopCreateTable(t *testing.T) {
	setup := ddBaseSetup()
	stmt := "CREATE TABLE x (id INTEGER, s TEXT);"
	fixture := ddSetupDir(t, setup)
	calls := ddCreatePoints()
	probe := ddBaseProbe("SELECT * FROM x ORDER BY id;")
	probe.tables = append(probe.tables, "x")
	for failAt := 1; failAt <= len(calls); failAt++ {
		name := fmt.Sprintf("%d-%s", failAt, calls[failAt-1])
		t.Run(name, func(t *testing.T) {
			dir := dkCopyDir(t, fixture)
			ddStop(t, dir, stmt, calls, failAt)
			// On disk at the stop: the heap file exists from the first
			// point on, catalog.tmp only at catalog-written.
			dkHas(t, dir, "x.heap")
			if calls[failAt-1] == ptCatWritten {
				dkHas(t, dir, "catalog.tmp")
			} else {
				dkHasNot(t, dir, "catalog.tmp")
			}

			after := ddAfter(calls, failAt)
			model := crModel(setup)
			wantFiles := ddBaseFiles()
			if after {
				model = crModel(append(slices.Clone(setup), stmt))
				wantFiles = ddBaseFiles("x.heap")
			}
			e := crOpen(t, dir, 0, nil)
			defer e.Close()
			dkWantFiles(t, "after Open", dkFiles(t, dir), wantFiles)
			dkSameState(t, "reopened after "+name, dkSnapshot(e, probe), dkSnapshot(model, probe))
			if _, err := e.Table("x"); (err == nil) != after {
				t.Fatalf("Table(x) err = %v, want the table to exist: %v", err, after)
			}
			if !after {
				// No such table, and its name is free again.
				ddSame(t, "before state", e, model, "INSERT INTO x VALUES (1, 'one');")
				ddSame(t, "before state", e, model, stmt)
			}
			// An empty table that accepts INSERT.
			r := ddSame(t, "reopened", e, model, "SELECT * FROM x ORDER BY id;")
			if r.Err != nil || len(r.Rows) != 0 {
				t.Fatalf("SELECT * FROM x = %s, want an empty table", dkResult(r))
			}
			ddSame(t, "reopened", e, model, "INSERT INTO x VALUES (1, 'one'), (2, NULL);")
			ddSame(t, "reopened", e, model, "SELECT * FROM x ORDER BY id;")
			dkClose(t, e)
			e2 := crOpen(t, dir, 0, nil)
			defer e2.Close()
			dkSameState(t, "after INSERT and reopen", dkSnapshot(e2, probe), dkSnapshot(model, probe))
			dkWantFiles(t, "after INSERT and reopen", dkFiles(t, dir), ddBaseFiles("x.heap"))
		})
	}
}

// --- acceptance 3: CREATE INDEX on 2000 rows stopped at each point ----------

const ddIndexRows = 2000

func ddIndexSetup() []string {
	setup := []string{"CREATE TABLE t (id INTEGER, k INTEGER, s TEXT);"}
	for lo := 1; lo <= ddIndexRows; lo += 200 {
		var b strings.Builder
		b.WriteString("INSERT INTO t VALUES ")
		for i := lo; i < lo+200; i++ {
			if i > lo {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "(%d, %d, 's%d')", i, i%700, i%900)
		}
		setup = append(setup, b.String()+";")
	}
	return setup
}

func TestDDLStopCreateIndex(t *testing.T) {
	setup := ddIndexSetup()
	fixture := ddSetupDir(t, setup)
	type ix struct {
		name, sql, file, where string
		keys                   []value.Value
	}
	var kKeys, sKeys []value.Value
	for i := range int64(700) {
		kKeys = append(kKeys, value.Int(i))
	}
	for i := range 900 {
		sKeys = append(sKeys, value.Text(fmt.Sprintf("s%d", i)))
	}
	ixs := []ix{
		{"t_k", "CREATE INDEX t_k ON t(k) USING HASH;", "t.t_k.idx", "k = 5", kKeys},
		{"t_s", "CREATE INDEX t_s ON t(s) USING BTREE;", "t.t_s.idx", "s = 's5'", sKeys},
	}
	calls := ddCreatePoints()
	for _, x := range ixs {
		for failAt := 1; failAt <= len(calls); failAt++ {
			name := fmt.Sprintf("%s/%d-%s", x.name, failAt, calls[failAt-1])
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				dir := dkCopyDir(t, fixture)
				ddStop(t, dir, x.sql, calls, failAt)
				// The scratch file exists from ddl-file-created on.
				dkHas(t, dir, x.file)

				after := ddAfter(calls, failAt)
				model := crModel(setup)
				wantFiles := ddFiles("t.heap")
				if after {
					model = crModel(append(slices.Clone(setup), x.sql))
					wantFiles = ddFiles("t.heap", x.file)
				}
				plan := ".plan SELECT id FROM t WHERE " + x.where + ";"
				probe := dkProbe{
					queries: []string{"SELECT * FROM t ORDER BY id;", plan, "SELECT id FROM t WHERE " + x.where + " ORDER BY id;"},
					tables:  []string{"t"},
				}
				e := crOpen(t, dir, 0, nil)
				defer e.Close()
				dkWantFiles(t, "after Open", dkFiles(t, dir), wantFiles)
				dkSameState(t, "reopened after "+name, dkSnapshot(e, probe), dkSnapshot(model, probe))

				pr := dkOK(t, e, plan)
				uses := strings.Contains(strings.Join(pr.Plan, "\n"), x.name)
				if uses != after {
					t.Fatalf("%s gives %q; want it to use %s: %v", plan, pr.Plan, x.name, after)
				}
				if !after {
					if _, err := e.IndexLookup(x.name, x.keys[5]); err == nil {
						t.Fatalf("IndexLookup(%s) succeeded, want no such index", x.name)
					}
					// The name is free: the index can be created again.
					ddSame(t, "before state", e, model, x.sql)
					dkHas(t, dir, x.file)
				}
				// Every row through the index.
				total := 0
				for _, key := range x.keys {
					rows, err := e.IndexLookup(x.name, key)
					if err != nil {
						t.Fatalf("IndexLookup(%s, %v): %v", x.name, key, err)
					}
					mrows, _ := model.IndexLookup(x.name, key)
					if g, w := dkMultiset(rows), dkMultiset(mrows); fmt.Sprint(g) != fmt.Sprint(w) {
						t.Fatalf("IndexLookup(%s, %v) = %v, want %v", x.name, key, rows, mrows)
					}
					total += len(rows)
				}
				if total != ddIndexRows {
					t.Fatalf("IndexLookup over every key of %s gave %d rows, want %d", x.name, total, ddIndexRows)
				}
				// The index is maintained by later statements.
				ddSame(t, "reopened", e, model, "INSERT INTO t VALUES (5000, 5, 's5');")
				rows, err := e.IndexLookup(x.name, x.keys[5])
				mrows, _ := model.IndexLookup(x.name, x.keys[5])
				if err != nil || fmt.Sprint(dkMultiset(rows)) != fmt.Sprint(dkMultiset(mrows)) {
					t.Fatalf("IndexLookup(%s) after INSERT = %v, %v; want %v", x.name, rows, err, mrows)
				}
			})
		}
	}
}

// --- acceptance 4: DROP TABLE stopped at each point -------------------------

func TestDDLStopDropTable(t *testing.T) {
	setup := ddBaseSetup()
	stmt := "DROP TABLE t;"
	fixture := ddSetupDir(t, setup)
	calls := ddDropPoints(2)
	// What is on disk at each stop, before Open: the files go in the order
	// heap, then the indexes in creation order (t_k before t_id).
	onDisk := map[int]map[string]bool{
		1: ddBaseFiles("catalog.tmp"),
		2: ddBaseFiles(),
		3: ddBaseFiles(),
		4: ddFiles("t.t_k.idx", "t.t_id.idx", "u.heap", "u.u_id.idx"),
		5: ddFiles("t.t_id.idx", "u.heap", "u.u_id.idx"),
		6: ddFiles("u.heap", "u.u_id.idx"),
	}
	for failAt := 1; failAt <= len(calls); failAt++ {
		name := fmt.Sprintf("%d-%s", failAt, calls[failAt-1])
		t.Run(name, func(t *testing.T) {
			dir := dkCopyDir(t, fixture)
			ddStop(t, dir, stmt, calls, failAt)
			dkWantFiles(t, "at the stop", dkFiles(t, dir), onDisk[failAt])

			after := ddAfter(calls, failAt)
			model := crModel(setup)
			wantFiles := ddBaseFiles()
			if after {
				model = crModel(append(slices.Clone(setup), stmt))
				wantFiles = ddFiles("u.heap", "u.u_id.idx")
			}
			e := crOpen(t, dir, 0, nil)
			defer e.Close()
			dkWantFiles(t, "after Open", dkFiles(t, dir), wantFiles)
			dkSameState(t, "reopened after "+name, dkSnapshot(e, ddBaseProbe()), dkSnapshot(model, ddBaseProbe()))
			if _, err := e.Table("t"); (err == nil) == after {
				t.Fatalf("Table(t) err = %v, want the table to exist: %v", err, !after)
			}
			if !after {
				if n, err := e.RowCount("t"); err != nil || n != 4 {
					t.Fatalf("RowCount(t) = %d, %v; want 4", n, err)
				}
				return
			}
			// The name is free and a new t is empty, without the old indexes.
			ddSame(t, "after state", e, model, "CREATE TABLE t (id INTEGER, k INTEGER, s TEXT);")
			r := ddSame(t, "after state", e, model, "SELECT * FROM t ORDER BY id;")
			if len(r.Rows) != 0 {
				t.Fatalf("new t holds %d rows, want 0", len(r.Rows))
			}
			if _, err := e.IndexLookup("t_k", value.Int(10)); err == nil {
				t.Fatal("IndexLookup(t_k) on the new t succeeded, want no such index")
			}
		})
	}
}

// --- acceptance 5: ALTER TABLE ADD COLUMN stopped at each point -------------

func TestDDLStopAlterTable(t *testing.T) {
	setup := ddBaseSetup()
	stmt := "ALTER TABLE t ADD COLUMN c TEXT;"
	fixture := ddSetupDir(t, setup)
	calls := ddAlterPoints()
	for failAt := 1; failAt <= len(calls); failAt++ {
		name := fmt.Sprintf("%d-%s", failAt, calls[failAt-1])
		t.Run(name, func(t *testing.T) {
			dir := dkCopyDir(t, fixture)
			ddStop(t, dir, stmt, calls, failAt)
			if calls[failAt-1] == ptCatWritten {
				dkHas(t, dir, "catalog.tmp")
			} else {
				dkHasNot(t, dir, "catalog.tmp")
			}

			after := ddAfter(calls, failAt)
			model := crModel(setup)
			if after {
				model = crModel(append(slices.Clone(setup), stmt))
			}
			e := crOpen(t, dir, 0, nil)
			defer e.Close()
			dkWantFiles(t, "after Open", dkFiles(t, dir), ddBaseFiles())
			probe := ddBaseProbe("SELECT id, c FROM t ORDER BY id;")
			dkSameState(t, "reopened after "+name, dkSnapshot(e, probe), dkSnapshot(model, probe))
			tb, err := e.Table("t")
			if err != nil {
				t.Fatalf("Table(t): %v", err)
			}
			wantCols := 3
			if after {
				wantCols = 4
			}
			if len(tb.Columns) != wantCols {
				t.Fatalf("Table(t) has %d columns, want %d", len(tb.Columns), wantCols)
			}
			if after {
				r := dkOK(t, e, "SELECT id, c FROM t ORDER BY id;")
				for _, row := range r.Rows {
					if row[1].Kind != value.KindNull {
						t.Fatalf("old row %v: c = %v, want NULL", row[0], row[1])
					}
				}
			}
			ddSame(t, "reopened", e, model, "INSERT INTO t VALUES (9, 90, 'nine', 'cee');")
			ddSame(t, "reopened", e, model, "SELECT * FROM t ORDER BY id;")
		})
	}
}

// --- acceptance 6: catalog.tmp and orphan files at startup ------------------

func TestOpenDeletesCatalogTmpAndOrphans(t *testing.T) {
	setup := []string{
		"CREATE TABLE t (id INTEGER, s TEXT);",
		"INSERT INTO t VALUES (1, 'a'), (2, NULL), (3, 'c');",
		"CREATE INDEX t_id ON t(id) USING BTREE;",
	}
	// A catalog.tmp that a crash at catalog-written would leave: a valid
	// catalog naming the orphans' table and index.
	tmpCat := catalog.New()
	if err := tmpCat.CreateTable("zz", []catalog.Column{{Name: "id", Type: value.KindInt}, {Name: "s", Type: value.KindText}}); err != nil {
		t.Fatal(err)
	}
	if err := tmpCat.CreateTable("t", []catalog.Column{{Name: "id", Type: value.KindInt}, {Name: "s", Type: value.KindText}}); err != nil {
		t.Fatal(err)
	}
	tmps := map[string][]byte{
		"valid catalog": tmpCat.Encode(),
		"garbage":       bytes.Repeat([]byte{0xFF}, 300),
		"empty":         {},
	}
	notes := []byte("notes\x00\xff\nkeep me byte for byte\n")
	for tmpName, tmpData := range tmps {
		t.Run(tmpName, func(t *testing.T) {
			dir := ddSetupDir(t, setup)
			model := crModel(setup)
			// zz.heap is a real heap file: a copy of t's, rows and all.
			heapData, err := os.ReadFile(filepath.Join(dir, "t.heap"))
			if err != nil {
				t.Fatal(err)
			}
			others := map[string][]byte{
				"notes.txt":      notes,
				"x.heap.bak":     []byte("not a heap file"),
				"readme.idx.txt": []byte("not an index file"),
				"heap":           []byte("no suffix"),
			}
			plant := map[string][]byte{
				"catalog.tmp": tmpData,
				"zz.heap":     heapData,
				"t.zz.idx":    bytes.Repeat([]byte{0x01}, 4096),
			}
			for name, data := range plant {
				if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for name, data := range others {
				if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			e := crOpen(t, dir, 0, nil)
			want := ddFiles("t.heap", "t.t_id.idx", "notes.txt", "x.heap.bak", "readme.idx.txt", "heap")
			dkWantFiles(t, "after Open", dkFiles(t, dir), want)
			for name, data := range others {
				got, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, data) {
					t.Fatalf("%s changed: %q, want %q", name, got, data)
				}
			}
			probe := dkProbe{
				queries: []string{"SELECT * FROM t ORDER BY id;", "SELECT * FROM zz;", ".plan SELECT s FROM t WHERE id = 2;"},
				tables:  []string{"t", "zz"},
				lookups: []dkLookup{{"t_id", value.Int(3)}, {"zz", value.Int(1)}},
			}
			dkSameState(t, "reopened", dkSnapshot(e, probe), dkSnapshot(model, probe))
			// zz's name is free, and a new zz is empty, not the planted heap.
			ddSame(t, "reopened", e, model, "CREATE TABLE zz (id INTEGER, s TEXT);")
			ddSame(t, "reopened", e, model, "SELECT * FROM zz ORDER BY id;")
			dkClose(t, e)
			e2 := crOpen(t, dir, 0, nil)
			defer e2.Close()
			probe.queries = append(probe.queries, "SELECT * FROM zz ORDER BY id;")
			dkSameState(t, "reopened twice", dkSnapshot(e2, probe), dkSnapshot(model, probe))
			dkWantFiles(t, "reopened twice", dkFiles(t, dir),
				ddFiles("t.heap", "t.t_id.idx", "zz.heap", "notes.txt", "x.heap.bak", "readme.idx.txt", "heap"))
			got, err := os.ReadFile(filepath.Join(dir, "notes.txt"))
			if err != nil || !bytes.Equal(got, notes) {
				t.Fatalf("notes.txt = %q, %v; want %q", got, err, notes)
			}
		})
	}
}

// --- acceptance 7: replacing the catalog fails ------------------------------

func TestDDLCatalogReplaceFailureStops(t *testing.T) {
	setup := ddBaseSetup()
	cases := []struct {
		name, sql string
		calls     []string        // the points reached before the catalog write fails
		rerun     map[string]bool // the files after the statement is run again
	}{
		{"create table", "CREATE TABLE x (id INTEGER);", []string{ptFileCreated}, ddBaseFiles("x.heap")},
		{"create index", "CREATE INDEX t_s ON t(s) USING HASH;", []string{ptFileCreated}, ddBaseFiles("t.t_s.idx")},
		// Replacing the catalog is the first file operation of ALTER and DROP
		// TABLE; its failure still stops the engine (decided 2026-12-10).
		{"alter table", "ALTER TABLE t ADD COLUMN c TEXT;", nil, ddBaseFiles()},
		{"drop table", "DROP TABLE t;", nil, ddFiles("u.heap", "u.u_id.idx")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := ddSetupDir(t, setup)
			model := crModel(setup)
			h := &crHook{}
			e := crOpen(t, dir, 0, h)
			crAbandon(t, e)
			blocker := filepath.Join(dir, "catalog.tmp")
			if err := os.Mkdir(blocker, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(blocker, "keep"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			h.arm(0, nil)
			r := dkExec(t, e, c.sql)
			calls := h.disarm()
			dkWantExecErr(t, c.sql, r.Err)
			if !strings.Contains(r.Err.Error(), "catalog.tmp") {
				t.Fatalf("%s: err %q doesn't name catalog.tmp", c.sql, r.Err)
			}
			crWantCalls(t, c.sql, calls, c.calls)
			if err := e.Stopped(); err == nil {
				t.Fatalf("%s: Stopped = nil, want the engine stopped", c.sql)
			}
			crWantStopped(t, "a later SELECT", dkExec(t, e, "SELECT * FROM t;").Err)
			crWantStopped(t, "a later INSERT", dkExec(t, e, "INSERT INTO u VALUES (9, FALSE);").Err)

			if err := os.RemoveAll(blocker); err != nil {
				t.Fatal(err)
			}
			e2 := crOpen(t, dir, 0, nil)
			defer e2.Close()
			// The before state: for DROP TABLE, t with its rows, indexes and
			// files; for ALTER TABLE, t's old three columns.
			dkWantFiles(t, "after Open", dkFiles(t, dir), ddBaseFiles())
			probe := ddBaseProbe("SELECT * FROM x;", "SELECT id, c FROM t ORDER BY id;")
			probe.tables = append(probe.tables, "x")
			probe.lookups = append(probe.lookups, dkLookup{"t_s", value.Text("one")})
			dkSameState(t, "reopened", dkSnapshot(e2, probe), dkSnapshot(model, probe))
			tb, err := e2.Table("t")
			if err != nil {
				t.Fatalf("Table(t) after reopen: %v", err)
			}
			if len(tb.Columns) != 3 {
				t.Fatalf("Table(t) has %d columns after reopen, want 3", len(tb.Columns))
			}
			if n, err := e2.RowCount("t"); err != nil || n != 4 {
				t.Fatalf("RowCount(t) = %d, %v; want 4", n, err)
			}
			// The statement works once the directory is gone.
			ddSame(t, "reopened", e2, model, c.sql)
			dkWantFiles(t, "after rerunning "+c.sql, dkFiles(t, dir), c.rerun)
		})
	}
}

// --- acceptance 8: seeded random DDL and DML runs ---------------------------

var ddTables = []string{"a", "b", "c"}
var ddCols = []string{"id", "k", "s"}

// ddGen makes random DDL and DML over tables a, b and c, each created as
// (id INTEGER, k INTEGER, s TEXT) and indexed as <t>_<col>. Ids are unique
// across the run and never updated.
type ddGen struct {
	rng    *rand.Rand
	nextID int
}

func (g *ddGen) s() string {
	switch g.rng.Intn(12) {
	case 0:
		return "NULL"
	case 1:
		return "'" + strings.Repeat("m", 500+g.rng.Intn(800)) + "'"
	case 2:
		return "'" + strings.Repeat("L", 3000+g.rng.Intn(3000)) + "'"
	default:
		return fmt.Sprintf("'s%d'", g.rng.Intn(10))
	}
}

func (g *ddGen) k() string {
	if g.rng.Intn(8) == 0 {
		return "NULL"
	}
	return fmt.Sprint(g.rng.Intn(6))
}

func (g *ddGen) stmt() string {
	x := ddTables[g.rng.Intn(len(ddTables))]
	lo := 1 + g.rng.Intn(max(g.nextID, 1))
	hi := lo + g.rng.Intn(8)
	switch g.rng.Intn(20) {
	case 0, 1, 2:
		return "CREATE TABLE " + x + " (id INTEGER, k INTEGER, s TEXT);"
	case 3:
		return "DROP TABLE " + x + ";"
	case 4, 5:
		col := ddCols[g.rng.Intn(len(ddCols))]
		method := []string{"HASH", "BTREE"}[g.rng.Intn(2)]
		return fmt.Sprintf("CREATE INDEX %s_%s ON %s(%s) USING %s;", x, col, x, col, method)
	case 6:
		typ := []string{"INTEGER", "TEXT", "BOOLEAN"}[g.rng.Intn(3)]
		return fmt.Sprintf("ALTER TABLE %s ADD COLUMN c%d %s;", x, g.rng.Intn(3), typ)
	case 7, 8, 9, 10, 11:
		n := 1 + g.rng.Intn(5)
		var rows []string
		for range n {
			g.nextID++
			rows = append(rows, fmt.Sprintf("(%d, %s, %s)", g.nextID, g.k(), g.s()))
		}
		return "INSERT INTO " + x + " (id, k, s) VALUES " + strings.Join(rows, ", ") + ";"
	case 12, 13:
		return fmt.Sprintf("UPDATE %s SET s = %s WHERE id BETWEEN %d AND %d;", x, g.s(), lo, hi)
	case 14:
		return fmt.Sprintf("UPDATE %s SET k = %s WHERE k = %d;", x, g.k(), g.rng.Intn(6))
	case 15, 16:
		return fmt.Sprintf("DELETE FROM %s WHERE id BETWEEN %d AND %d;", x, lo, hi)
	case 17:
		return fmt.Sprintf("DELETE FROM %s WHERE k = %d;", x, g.rng.Intn(6))
	default:
		return fmt.Sprintf("SELECT id, k FROM %s WHERE k = %d ORDER BY id;", x, g.rng.Intn(6))
	}
}

func ddIndexKey(col string, i int) value.Value {
	if col == "s" {
		return value.Text(fmt.Sprintf("s%d", i))
	}
	return value.Int(int64(i))
}

func ddRandomProbe() dkProbe {
	var p dkProbe
	for _, x := range ddTables {
		p.queries = append(p.queries,
			"SELECT * FROM "+x+" ORDER BY id;",
			".plan SELECT id FROM "+x+" WHERE k = 3 ORDER BY id;",
			".plan SELECT id FROM "+x+" WHERE s = 's3' ORDER BY id;",
			"SELECT id FROM "+x+" WHERE s = 's3' ORDER BY id;",
		)
		p.tables = append(p.tables, x)
		for _, col := range ddCols {
			for _, i := range []int{0, 3, 5} {
				p.lookups = append(p.lookups, dkLookup{x + "_" + col, ddIndexKey(col, i)})
			}
		}
	}
	return p
}

// ddIndexesOf names the model's indexes on table x.
func ddIndexesOf(model *engine.Engine, x string) []string {
	var names []string
	for _, col := range ddCols {
		name := x + "_" + col
		if _, err := model.IndexLookup(name, ddIndexKey(col, 0)); err == nil {
			names = append(names, name)
		}
	}
	return names
}

// ddModelFiles is the exact file set the model's tables and indexes name.
func ddModelFiles(model *engine.Engine) map[string]bool {
	var names []string
	for _, x := range ddTables {
		if _, err := model.Table(x); err != nil {
			continue
		}
		names = append(names, x+".heap")
		for _, ix := range ddIndexesOf(model, x) {
			names = append(names, x+"."+ix+".idx")
		}
	}
	return ddFiles(names...)
}

// ddCalls is the full call sequence of a statement that succeeds on model
// with Result r.
func ddCalls(model *engine.Engine, sql string, r engine.Result) (calls []string, ddl bool) {
	switch {
	case strings.HasPrefix(sql, "CREATE"):
		return ddCreatePoints(), true
	case strings.HasPrefix(sql, "ALTER"):
		return ddAlterPoints(), true
	case strings.HasPrefix(sql, "DROP"):
		x := strings.TrimSuffix(strings.TrimPrefix(sql, "DROP TABLE "), ";")
		return ddDropPoints(len(ddIndexesOf(model, x))), true
	default:
		return crPoints(r.Count), false
	}
}

func TestDDLStopRandomRuns(t *testing.T) {
	const statements = 200
	const stops = 20
	rng := rand.New(rand.NewSource(66))
	g := &ddGen{rng: rng}

	// Choose 20 statement numbers; a choice that lands on a statement that
	// fails, changes nothing or isn't the kind wanted moves to the next. The
	// stops alternate DDL and DML.
	targets := map[int]bool{}
	for len(targets) < stops {
		targets[3+rng.Intn(statements/2)] = true
	}

	dir := t.TempDir()
	h := &crHook{}
	e := crOpen(t, dir, 8, h)
	var applied []string
	model := crModel(applied)
	pending, done, ddlStops := 0, 0, 0
	for i := range statements {
		sql := g.stmt()
		if targets[i] {
			pending++
		}
		if pending > 0 {
			trial := crModel(applied)
			want := dkExec(t, trial, sql)
			calls, ddl := ddCalls(model, sql, want)
			wantDDL := done%2 == 0
			isDML := strings.HasPrefix(sql, "INSERT") || strings.HasPrefix(sql, "UPDATE") || strings.HasPrefix(sql, "DELETE")
			if want.Err == nil && (ddl || isDML && want.Count > 0) && ddl == wantDDL {
				pending--
				done++
				if ddl {
					ddlStops++
				}
				failAt := 1 + rng.Intn(len(calls))
				stop := fmt.Errorf("crash test: random stop %d at call %d (%s)", done, failAt, calls[failAt-1])
				h.arm(failAt, stop)
				got := dkExec(t, e, sql)
				gotCalls := h.disarm()
				what := fmt.Sprintf("statement %d (%.60q) stopped at %d-%s", i, sql, failAt, calls[failAt-1])
				crWantStopErr(t, what, got.Err, stop)
				crWantCalls(t, what, gotCalls, calls[:failAt])
				crAbandon(t, e)
				after := failAt >= 2
				if ddl {
					after = ddAfter(calls, failAt)
				}
				if after {
					applied = append(applied, sql)
					model = trial
				}
				h = &crHook{}
				e = crOpen(t, dir, 8, h)
				dkSameState(t, "reopened after "+what, dkSnapshot(e, ddRandomProbe()), dkSnapshot(model, ddRandomProbe()))
				dkWantFiles(t, "reopened after "+what, dkFiles(t, dir), ddModelFiles(model))
				continue
			}
		}
		want := dkExec(t, model, sql)
		got := dkExec(t, e, sql)
		if gs, ws := dkResult(got), dkResult(want); gs != ws {
			t.Fatalf("statement %d (%.60q):\n disk  %.300s\n model %.300s", i, sql, gs, ws)
		}
		applied = append(applied, sql)
	}
	if done != stops || ddlStops != stops/2 {
		t.Fatalf("made %d stops (%d DDL), want %d (%d DDL)", done, ddlStops, stops, stops/2)
	}
	dkSameState(t, "after the run", dkSnapshot(e, ddRandomProbe()), dkSnapshot(model, ddRandomProbe()))
	dkWantFiles(t, "after the run", dkFiles(t, dir), ddModelFiles(model))
	dkClose(t, e)
}
