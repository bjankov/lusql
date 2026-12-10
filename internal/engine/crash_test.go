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
	"sync"
	"syscall"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/storage"
	"lusql/internal/value"
	"lusql/internal/wal"
)

// Step 65: the WAL on disk, a stop hook, and replay at startup (D-28, D-09,
// D-27, D-29, D-40, D-46; Phase 7 conventions: WAL, statement protocol,
// startup, errors and crash testing).
//
// A stop is made by a hook that returns an error at one call. The stopped
// engine is abandoned (as a kill would leave it; it is closed only when the
// test ends) and a new engine is opened on the same directory. State is
// compared with an engine.New model through the exported API (dkSnapshot):
// SELECTs with ORDER BY on unique ids, `.plan`, Table, RowCount and
// IndexLookup compared as multisets (D-45).

// --- helpers ----------------------------------------------------------------

const (
	ptAppended  = "dml-appended"
	ptCommitted = "dml-committed"
	ptApplied   = "dml-applied"
	ptFlushed   = "dml-flushed"
	ptTruncated = "dml-truncated"
)

const crStoppedMsg = "exec error: engine stopped: an earlier write failed"

// crHook records the points it is called with while armed, and returns err
// at the failAt-th armed call (counted from 1; 0 never fails). While not
// armed it returns nil and records nothing, so DDL setup is unaffected.
type crHook struct {
	mu     sync.Mutex
	armed  bool
	calls  []string
	failAt int
	err    error
}

func (h *crHook) fn(point string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.armed {
		return nil
	}
	h.calls = append(h.calls, point)
	if h.failAt > 0 && len(h.calls) == h.failAt {
		return h.err
	}
	return nil
}

// arm starts recording afresh, failing at the failAt-th call.
func (h *crHook) arm(failAt int, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.armed, h.calls, h.failAt, h.err = true, nil, failAt, err
}

// disarm stops recording and returns the calls made since arm.
func (h *crHook) disarm() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.armed = false
	return slices.Clone(h.calls)
}

func crOpen(t *testing.T, dir string, frames int, h *crHook) *engine.Engine {
	t.Helper()
	opts := engine.Options{PoolFrames: frames}
	if h != nil {
		opts.Hook = h.fn
	}
	e, err := engine.Open(dir, opts)
	if err != nil {
		t.Fatalf("Open(%q, %d): %v", dir, frames, err)
	}
	return e
}

// crAbandon leaves e as a kill would, closing it only when the test ends.
func crAbandon(t *testing.T, e *engine.Engine) {
	t.Cleanup(func() { _ = e.Close() })
}

// crPoints is the full call sequence of a DML statement with n records.
func crPoints(n int) []string {
	ps := []string{ptAppended, ptCommitted}
	for range n {
		ps = append(ps, ptApplied)
	}
	return append(ps, ptFlushed, ptTruncated)
}

func crWantCalls(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: hook calls %q, want %q", what, got, want)
	}
}

// crWantStopErr checks that err is a *dberr.ExecError for which errors.Is
// finds cause.
func crWantStopErr(t *testing.T, what string, err, cause error) {
	t.Helper()
	var ee *dberr.ExecError
	if !errors.As(err, &ee) {
		t.Fatalf("%s: err = %v (%T), want a *dberr.ExecError", what, err, err)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("%s: err = %v, errors.Is doesn't find the hook's error %v", what, err, cause)
	}
}

// crWantStopped checks that err is the stopped engine's error.
func crWantStopped(t *testing.T, what string, err error) {
	t.Helper()
	var ee *dberr.ExecError
	if !errors.As(err, &ee) || err.Error() != crStoppedMsg {
		t.Fatalf("%s: err = %v (%T), want *dberr.ExecError %q", what, err, err, crStoppedMsg)
	}
}

// crModel returns an engine.New that has run stmts (each may fail).
func crModel(stmts []string) *engine.Engine {
	m := engine.New()
	for _, s := range stmts {
		m.Execute(s)
	}
	return m
}

// crWalCopy copies dir's wal file to a new directory and opens it there.
func crWalCopy(t *testing.T, dir string) *wal.Log {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "wal"))
	if err != nil {
		t.Fatalf("read wal: %v", err)
	}
	p := filepath.Join(t.TempDir(), "wal")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := wal.Open(p)
	if err != nil {
		t.Fatalf("wal.Open on a copy of wal: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// crWantIdleWal checks that wal.Open on a copy of dir's wal gives an idle
// log: one without a committed statement.
func crWantIdleWal(t *testing.T, what, dir string) {
	t.Helper()
	l := crWalCopy(t, dir)
	if _, err := l.Committed(); err == nil {
		t.Fatalf("%s: wal holds a committed statement, want an idle log", what)
	}
}

// crCommitted returns the committed records of a log.
func crCommitted(t *testing.T, what string, l *wal.Log) []wal.Record {
	t.Helper()
	cur, err := l.Committed()
	if err != nil {
		t.Fatalf("%s: wal holds no committed statement: %v", what, err)
	}
	var recs []wal.Record
	for {
		r, ok, err := cur.Next()
		if err != nil {
			t.Fatalf("%s: reading committed records: %v", what, err)
		}
		if !ok {
			return recs
		}
		recs = append(recs, r)
	}
}

// crFileBytes reads every regular file of dir.
func crFileBytes(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	m := map[string][]byte{}
	for name := range dkFiles(t, dir) {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		m[name] = data
	}
	return m
}

func crSameBytes(t *testing.T, what string, got, want map[string][]byte) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d files, want %d", what, len(got), len(want))
	}
	for name, w := range want {
		g, ok := got[name]
		if !ok {
			t.Fatalf("%s: file %q is gone", what, name)
		}
		if !bytes.Equal(g, w) {
			t.Fatalf("%s: file %q changed (%d bytes, was %d)", what, name, len(g), len(w))
		}
	}
}

// --- the 50-row statements --------------------------------------------------

// crMiB is a 1 MiB TEXT literal body made of c.
func crMiB(c string) string { return strings.Repeat(c, 1<<20) }

// crBase is the setup of the 50-row statements: table t with a B+ tree
// index on id and a hash index on k, 60 rows of which rows 3 and 40 hold
// 1 MiB values, and rows 51..60 grown so that some of them are forwarded.
func crBase() []string {
	var ins strings.Builder
	ins.WriteString("INSERT INTO t VALUES ")
	for i := 1; i <= 60; i++ {
		if i > 1 {
			ins.WriteString(", ")
		}
		s := "'s" + strings.Repeat("v", 60+i%5) + "'"
		switch {
		case i == 3:
			s = "'" + crMiB("a") + "'"
		case i == 40:
			s = "'" + crMiB("c") + "'"
		case i%11 == 0:
			s = "NULL"
		}
		k := fmt.Sprint(i % 7)
		if i%13 == 0 {
			k = "NULL"
		}
		fmt.Fprintf(&ins, "(%d, %s, %s)", i, k, s)
	}
	ins.WriteString(";")
	return []string{
		"CREATE TABLE T (id INTEGER, k INTEGER, s TEXT);",
		"CREATE INDEX t_id ON t(id) USING BTREE;",
		"CREATE INDEX T_K ON t(k) USING HASH;",
		ins.String(),
		"UPDATE t SET s = '" + strings.Repeat("f", 1200) + "' WHERE id > 50;",
	}
}

// crStmt is one 50-row DML statement over crBase.
type crStmt struct {
	name string
	sql  string
}

func crStatements() []crStmt {
	var ins strings.Builder
	ins.WriteString("INSERT INTO t VALUES ")
	for i := 101; i <= 150; i++ {
		if i > 101 {
			ins.WriteString(", ")
		}
		s := "'i" + strings.Repeat("w", 300+i%17) + "'"
		switch {
		case i == 110:
			s = "'" + crMiB("b") + "'"
		case i == 140:
			s = "'" + crMiB("d") + "'"
		case i%9 == 0:
			s = "NULL"
		}
		k := fmt.Sprint(i % 7)
		if i%8 == 0 {
			k = "NULL"
		}
		fmt.Fprintf(&ins, "(%d, %s, %s)", i, k, s)
	}
	ins.WriteString(";")
	return []crStmt{
		{"insert", ins.String()},
		// Rows 1..50: the 1 MiB row 3 and row 40 shrink, the short rows grow
		// past their pages' room and are forwarded.
		{"update", "UPDATE t SET k = 9, s = '" + strings.Repeat("u", 2000) + "' WHERE id <= 50;"},
		// Rows 11..60: the 1 MiB row 40 and the forwarded rows 51..60.
		{"delete", "DELETE FROM t WHERE id > 10;"},
	}
}

func crProbe() dkProbe {
	p := dkProbe{
		queries: []string{
			"SELECT * FROM t ORDER BY id;",
			"SELECT id FROM t WHERE k = 3 ORDER BY id;",
			"SELECT id, k FROM t WHERE id BETWEEN 35 AND 45 ORDER BY id;",
			"SELECT id FROM t WHERE k IS NULL ORDER BY id;",
			".plan SELECT id FROM t WHERE k = 3 ORDER BY id;",
			".plan SELECT * FROM t WHERE id = 40;",
		},
		tables: []string{"t"},
	}
	for _, k := range []int64{0, 3, 6, 9} {
		p.lookups = append(p.lookups, dkLookup{"t_k", value.Int(k)})
	}
	for _, id := range []int64{3, 10, 11, 40, 50, 55, 110, 140, 150} {
		p.lookups = append(p.lookups, dkLookup{"T_ID", value.Int(id)})
	}
	return p
}

// crFixture holds a closed data directory with crBase applied on 8 frames,
// and the model states before and after each statement.
type crFixture struct {
	dir    string
	before dkState
	after  map[string]dkState
}

var (
	crFixOnce sync.Once
	crFix     crFixture
	crFixErr  error
)

func crFixtureGet(t *testing.T) crFixture {
	t.Helper()
	crFixOnce.Do(func() {
		dir, err := os.MkdirTemp("", "lusql-crash-base-")
		if err != nil {
			crFixErr = err
			return
		}
		e, err := engine.Open(dir, engine.Options{PoolFrames: 8})
		if err != nil {
			crFixErr = err
			return
		}
		for _, s := range crBase() {
			if rs := e.Execute(s); len(rs) != 1 || rs[0].Err != nil {
				crFixErr = fmt.Errorf("base statement %.80q: %v", s, rs)
				return
			}
		}
		if err := e.Close(); err != nil {
			crFixErr = err
			return
		}
		crFix = crFixture{dir: dir, after: map[string]dkState{}}
		crFix.before = dkSnapshot(crModel(crBase()), crProbe())
		for _, st := range crStatements() {
			m := crModel(crBase())
			rs := m.Execute(st.sql)
			if rs[0].Err != nil || rs[0].Count != 50 {
				crFixErr = fmt.Errorf("model %s: count %d, err %v; want 50 rows", st.name, rs[0].Count, rs[0].Err)
				return
			}
			crFix.after[st.name] = dkSnapshot(m, crProbe())
		}
	})
	if crFixErr != nil {
		t.Fatalf("fixture: %v", crFixErr)
	}
	return crFix
}

func TestMain(m *testing.M) {
	code := m.Run()
	if crFix.dir != "" {
		_ = os.RemoveAll(crFix.dir)
	}
	os.Exit(code)
}

// crStopRun copies the fixture, runs st on 8 frames with the hook failing at
// call failAt, checks the statement's error, the calls made and Stopped, and
// returns the directory with the stopped engine abandoned.
func crStopRun(t *testing.T, fx crFixture, st crStmt, failAt int) (string, *engine.Engine) {
	t.Helper()
	dir := dkCopyDir(t, fx.dir)
	h := &crHook{}
	e := crOpen(t, dir, 8, h)
	crAbandon(t, e)
	if err := e.Stopped(); err != nil {
		t.Fatalf("Stopped on a running engine = %v, want nil", err)
	}
	stop := fmt.Errorf("crash test: stop %s at call %d", st.name, failAt)
	h.arm(failAt, stop)
	r := dkExec(t, e, st.sql)
	calls := h.disarm()
	crWantStopErr(t, st.name, r.Err, stop)
	crWantCalls(t, st.name+" up to the stop", calls, crPoints(50)[:failAt])
	if err := e.Stopped(); err == nil || !errors.Is(err, stop) {
		t.Fatalf("Stopped = %v, want the stopping error (errors.Is finds %v)", err, stop)
	}
	return dir, e
}

// --- acceptance 1: hook calls and results with a nil-returning hook ---------

func TestHookPointsInOrderAndResultsEqualNew(t *testing.T) {
	setup := []string{
		"CREATE TABLE t (id INTEGER, k INTEGER, s TEXT);",
		"CREATE INDEX t_id ON t(id) USING BTREE;",
		"CREATE INDEX t_k ON t(k) USING HASH;",
	}
	type step struct {
		sql   string
		calls []string
	}
	big := strings.Repeat("z", 6000)
	steps := []step{
		{"INSERT INTO t VALUES (1, 1, 'a'), (2, 2, NULL), (3, NULL, '" + big + "');", crPoints(3)},
		{"SELECT * FROM t ORDER BY id;", nil},
		{".plan SELECT * FROM t WHERE id = 2;", nil},
		{"UPDATE t SET s = '" + strings.Repeat("y", 3000) + "' WHERE id <= 2;", crPoints(2)},
		{"INSERT INTO t VALUES (4, 4, 'd'), (5, 5, 'e'), (6, 6, 'f'), (7, 7, 'g');", crPoints(4)},
		// Failing before COMMIT: bind, type, row count, key size, parse.
		{"UPDATE t SET nope = 1 WHERE id = 1;", nil},
		{"INSERT INTO t VALUES (8, 8, 'h'), ('x', 9, 'i');", nil},
		{"INSERT INTO t VALUES (8, 8, 'h'), (9, 9);", nil},
		{"DELETE FROM t WHERE nope = 1;", nil},
		{"SELEC * FROM t;", nil},
		{"DELETE FROM t WHERE id >= 5;", crPoints(3)},
		{"UPDATE t SET k = 3 WHERE id = 1;", crPoints(1)},
		{"SELECT id, k FROM t WHERE k = 3 ORDER BY id;", nil},
	}
	for _, frames := range []int{8, 0} {
		t.Run(fmt.Sprintf("frames=%d", frames), func(t *testing.T) {
			m := engine.New()
			h := &crHook{}
			e := crOpen(t, t.TempDir(), frames, h)
			defer e.Close()
			for _, s := range setup {
				dkOK(t, m, s)
				dkOK(t, e, s)
			}
			for i, st := range steps {
				want := dkExec(t, m, st.sql)
				h.arm(0, nil)
				got := dkExec(t, e, st.sql)
				calls := h.disarm()
				if g, w := dkResult(got), dkResult(want); g != w {
					t.Fatalf("step %d (%.60q):\n disk %.300s\n New  %.300s", i, st.sql, g, w)
				}
				crWantCalls(t, fmt.Sprintf("step %d (%.60q)", i, st.sql), calls, st.calls)
				if err := e.Stopped(); err != nil {
					t.Fatalf("step %d: Stopped = %v, want nil", i, err)
				}
			}
		})
	}
}

// A key over MaxKeySize in a later row fails the statement before COMMIT:
// no point is called.
func TestHookNoPointsForKeyTooLarge(t *testing.T) {
	h := &crHook{}
	e := crOpen(t, t.TempDir(), 8, h)
	defer e.Close()
	dkOK(t, e, "CREATE TABLE d (id INTEGER, body TEXT);")
	dkOK(t, e, "CREATE INDEX d_body ON d(body) USING BTREE;")
	h.arm(0, nil)
	r := dkExec(t, e, "INSERT INTO d VALUES (1, 'ok'), (2, '"+strings.Repeat("k", 2000)+"');")
	crWantCalls(t, "INSERT with a key too large", h.disarm(), nil)
	if r.Err == nil {
		t.Fatal("INSERT with a 2000-byte B+ tree key succeeded")
	}
	h.arm(0, nil)
	dkOK(t, e, "INSERT INTO d VALUES (1, 'a'), (2, 'b');")
	h.arm(0, nil)
	r = dkExec(t, e, "UPDATE d SET body = '"+strings.Repeat("k", 2000)+"' WHERE id = 2;")
	crWantCalls(t, "UPDATE with a key too large", h.disarm(), nil)
	if r.Err == nil {
		t.Fatal("UPDATE to a 2000-byte B+ tree key succeeded")
	}
}

// Memory engines and running disk engines report no stop.
func TestStoppedNilWhileRunning(t *testing.T) {
	m := engine.New()
	dkOK(t, m, "CREATE TABLE t (a INTEGER);")
	dkOK(t, m, "INSERT INTO t VALUES (1);")
	if err := m.Stopped(); err != nil {
		t.Fatalf("engine.New: Stopped = %v", err)
	}
	e := crOpen(t, t.TempDir(), 8, nil)
	defer e.Close()
	dkOK(t, e, "CREATE TABLE t (a INTEGER);")
	dkOK(t, e, "INSERT INTO t VALUES (1), (2);")
	dkExec(t, e, "INSERT INTO t VALUES ('x');")
	if err := e.Stopped(); err != nil {
		t.Fatalf("disk engine without a hook: Stopped = %v", err)
	}
}

// --- acceptance 2: a stop at dml-appended gives the before state -------------

func TestStopAtAppendedGivesBeforeState(t *testing.T) {
	fx := crFixtureGet(t)
	for _, st := range crStatements() {
		t.Run(st.name, func(t *testing.T) {
			dir, e := crStopRun(t, fx, st, 1)

			r := dkExec(t, e, "SELECT * FROM t ORDER BY id;")
			crWantStopped(t, "SELECT after the stop", r.Err)
			for _, sql := range []string{
				".plan SELECT * FROM t WHERE id = 1;",
				"INSERT INTO t VALUES (500, 1, 'late');",
				"UPDATE t SET k = 1 WHERE id = 1;",
				"DELETE FROM t WHERE id = 1;",
				"CREATE TABLE late (a INTEGER);",
				"CREATE INDEX t_s ON t(s) USING HASH;",
			} {
				crWantStopped(t, sql, dkExec(t, e, sql).Err)
			}
			_, err := e.Table("t")
			crWantStopped(t, "Table", err)
			_, err = e.RowCount("t")
			crWantStopped(t, "RowCount", err)
			_, err = e.IndexLookup("t_id", value.Int(1))
			crWantStopped(t, "IndexLookup", err)
			if err := e.Stopped(); err == nil {
				t.Fatal("Stopped = nil after later statements")
			}

			e2 := crOpen(t, dir, 8, nil)
			defer e2.Close()
			dkSameState(t, "reopened after a stop at "+ptAppended, dkSnapshot(e2, crProbe()), fx.before)
			if err := e2.Stopped(); err != nil {
				t.Fatalf("reopened engine: Stopped = %v", err)
			}
		})
	}
}

// --- acceptance 3: a stop from dml-committed on gives the after state --------

func TestStopAfterCommitGivesAfterState(t *testing.T) {
	fx := crFixtureGet(t)
	total := len(crPoints(50))
	for _, st := range crStatements() {
		for failAt := 2; failAt <= total; failAt++ {
			point := crPoints(50)[failAt-1]
			name := fmt.Sprintf("%s/%d-%s", st.name, failAt, point)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				dir, _ := crStopRun(t, fx, st, failAt)
				e2 := crOpen(t, dir, 8, nil)
				defer e2.Close()
				dkSameState(t, "reopened after a stop at "+name, dkSnapshot(e2, crProbe()), fx.after[st.name])
			})
		}
	}
}

// --- acceptance 4: seeded random runs ----------------------------------------

// crGen makes the random statements over tables a and b.
type crGen struct {
	rng    *rand.Rand
	nextID int
}

func (g *crGen) text() string {
	switch g.rng.Intn(10) {
	case 0:
		return "NULL"
	case 1:
		return "'" + strings.Repeat("L", 2000+g.rng.Intn(9000)) + "'"
	case 2:
		return "'" + strings.Repeat("m", 500+g.rng.Intn(1000)) + "'"
	default:
		return fmt.Sprintf("'%s%d'", strings.Repeat("s", g.rng.Intn(30)), g.rng.Intn(1000))
	}
}

func (g *crGen) key() string {
	if g.rng.Intn(8) == 0 {
		return "NULL"
	}
	return fmt.Sprint(g.rng.Intn(10))
}

// shortV is a value for b's B+ tree indexed column; rarely one over
// MaxKeySize, which fails its statement before COMMIT.
func (g *crGen) shortV() string {
	switch g.rng.Intn(25) {
	case 0:
		return "'" + strings.Repeat("K", 2000) + "'"
	case 1:
		return "NULL"
	default:
		return fmt.Sprintf("'v%d'", g.rng.Intn(15))
	}
}

func (g *crGen) idRange() (int, int) {
	lo := 1 + g.rng.Intn(max(g.nextID, 1))
	return lo, lo + g.rng.Intn(12)
}

func (g *crGen) stmt() string {
	switch g.rng.Intn(14) {
	case 0, 1, 2:
		n := 1 + g.rng.Intn(6)
		var rows []string
		for range n {
			g.nextID++
			rows = append(rows, fmt.Sprintf("(%d, %s, %s, %v)", g.nextID, g.key(), g.text(), []string{"TRUE", "FALSE", "NULL"}[g.rng.Intn(3)]))
		}
		return "INSERT INTO a VALUES " + strings.Join(rows, ", ") + ";"
	case 3:
		n := 1 + g.rng.Intn(5)
		var rows []string
		for range n {
			g.nextID++
			rows = append(rows, fmt.Sprintf("(%d, %s)", g.nextID, g.shortV()))
		}
		return "INSERT INTO b VALUES " + strings.Join(rows, ", ") + ";"
	case 4, 5:
		lo, hi := g.idRange()
		return fmt.Sprintf("UPDATE a SET s = %s WHERE id BETWEEN %d AND %d;", g.text(), lo, hi)
	case 6:
		return fmt.Sprintf("UPDATE a SET k = %s, f = %s WHERE k = %d;", g.key(), []string{"TRUE", "FALSE", "NULL"}[g.rng.Intn(3)], g.rng.Intn(10))
	case 7:
		lo, hi := g.idRange()
		return fmt.Sprintf("UPDATE b SET v = %s WHERE id BETWEEN %d AND %d;", g.shortV(), lo, hi)
	case 8:
		lo, hi := g.idRange()
		return fmt.Sprintf("DELETE FROM a WHERE id BETWEEN %d AND %d;", lo, hi)
	case 9:
		return fmt.Sprintf("DELETE FROM a WHERE k = %d;", g.rng.Intn(10))
	case 10:
		lo, hi := g.idRange()
		return fmt.Sprintf("DELETE FROM b WHERE id BETWEEN %d AND %d;", lo, hi)
	case 11:
		return fmt.Sprintf("SELECT id, k FROM a WHERE k = %d ORDER BY id;", g.rng.Intn(10))
	case 12:
		g.nextID++
		return fmt.Sprintf("INSERT INTO a VALUES (%d, 1, 'ok', TRUE), ('bad', 2, 'x', FALSE);", g.nextID)
	default:
		return "UPDATE a SET nope = 1 WHERE id = 1;"
	}
}

func crRandomSetup() []string {
	return []string{
		"CREATE TABLE a (id INTEGER, k INTEGER, s TEXT, f BOOLEAN);",
		"CREATE INDEX a_id ON a(id) USING BTREE;",
		"CREATE INDEX a_k ON a(k) USING HASH;",
		"CREATE TABLE B (id INTEGER, v TEXT);",
		"CREATE INDEX b_v ON b(v) USING BTREE;",
	}
}

func crRandomProbe() dkProbe {
	p := dkProbe{
		queries: []string{
			"SELECT * FROM a ORDER BY id;",
			"SELECT * FROM b ORDER BY id;",
			"SELECT id FROM a WHERE k = 4 ORDER BY id;",
			"SELECT id FROM b WHERE v = 'v3' ORDER BY id;",
			".plan SELECT id FROM a WHERE k = 4 ORDER BY id;",
			".plan SELECT id FROM b WHERE v = 'v3' ORDER BY id;",
		},
		tables: []string{"a", "b"},
	}
	for k := range int64(10) {
		p.lookups = append(p.lookups, dkLookup{"a_k", value.Int(k)})
	}
	for _, v := range []string{"v0", "v3", "v7", "v14"} {
		p.lookups = append(p.lookups, dkLookup{"b_v", value.Text(v)})
	}
	for _, id := range []int64{1, 50, 150, 300} {
		p.lookups = append(p.lookups, dkLookup{"a_id", value.Int(id)})
	}
	return p
}

func TestStopRandomRuns(t *testing.T) {
	const statements = 300
	const stops = 20
	rng := rand.New(rand.NewSource(65))
	g := &crGen{rng: rng}

	// Choose 20 statement numbers to stop at; a choice that lands on a
	// statement that fails, changes no row or isn't DML moves to the next.
	targets := map[int]bool{}
	for len(targets) < stops {
		targets[10+rng.Intn(statements-40)] = true
	}

	dir := t.TempDir()
	h := &crHook{}
	e := crOpen(t, dir, 8, h)
	var applied []string
	for _, s := range crRandomSetup() {
		dkOK(t, e, s)
		applied = append(applied, s)
	}
	model := crModel(applied)
	pending, done := 0, 0
	for i := range statements {
		sql := g.stmt()
		if targets[i] {
			pending++
		}
		isDML := strings.HasPrefix(sql, "INSERT") || strings.HasPrefix(sql, "UPDATE") || strings.HasPrefix(sql, "DELETE")
		if pending > 0 && isDML {
			trial := crModel(applied)
			want := dkExec(t, trial, sql)
			if want.Err == nil && want.Count > 0 {
				pending--
				done++
				calls := crPoints(want.Count)
				failAt := 1 + rng.Intn(len(calls))
				stop := fmt.Errorf("crash test: random stop %d at call %d (%s)", done, failAt, calls[failAt-1])
				h.arm(failAt, stop)
				got := dkExec(t, e, sql)
				gotCalls := h.disarm()
				what := fmt.Sprintf("statement %d (%.60q) stopped at %d-%s", i, sql, failAt, calls[failAt-1])
				crWantStopErr(t, what, got.Err, stop)
				crWantCalls(t, what, gotCalls, calls[:failAt])
				crAbandon(t, e)
				if failAt >= 2 {
					applied = append(applied, sql)
					model = trial
				}
				h = &crHook{}
				e = crOpen(t, dir, 8, h)
				dkSameState(t, "reopened after "+what, dkSnapshot(e, crRandomProbe()), dkSnapshot(model, crRandomProbe()))
				continue
			}
		}
		want := dkExec(t, model, sql)
		got := dkExec(t, e, sql)
		if g, w := dkResult(got), dkResult(want); g != w {
			t.Fatalf("statement %d (%.60q):\n disk %.300s\n model %.300s", i, sql, g, w)
		}
		applied = append(applied, sql)
	}
	if done != stops {
		t.Fatalf("made %d stops, want %d", done, stops)
	}
	dkSameState(t, "after the run", dkSnapshot(e, crRandomProbe()), dkSnapshot(model, crRandomProbe()))
	dkClose(t, e)
}

// --- acceptance 5: LSNs never restart across Close and Open -------------------

func TestStopAfterReopensReplaysLaterLSNs(t *testing.T) {
	dir := t.TempDir()
	e := crOpen(t, dir, 8, nil)
	setup := []string{
		"CREATE TABLE MixedCase (id INTEGER, n INTEGER);",
		"CREATE INDEX mc_n ON mixedcase(n) USING HASH;",
	}
	var rows []string
	for i := 1; i <= 30; i++ {
		rows = append(rows, fmt.Sprintf("(%d, 0)", i))
	}
	setup = append(setup, "INSERT INTO mixedcase VALUES "+strings.Join(rows, ", ")+";")
	for _, s := range setup {
		dkOK(t, e, s)
	}
	stmts := slices.Clone(setup)
	records := 30
	for i := 1; i <= 20; i++ {
		s := fmt.Sprintf("UPDATE MIXEDCASE SET n = %d;", i)
		if r := dkOK(t, e, s); r.Count != 30 {
			t.Fatalf("%s: count %d, want 30", s, r.Count)
		}
		records += 30
		stmts = append(stmts, s)
		dkClose(t, e)
		e = crOpen(t, dir, 8, nil)
	}
	dkClose(t, e)

	last := "UPDATE MixedCase SET n = 999 WHERE id <= 30;"
	h := &crHook{}
	e = crOpen(t, dir, 8, h)
	crAbandon(t, e)
	stop := errors.New("crash test: stop at dml-committed")
	h.arm(2, stop)
	r := dkExec(t, e, last)
	crWantCalls(t, "stopped UPDATE", h.disarm(), []string{ptAppended, ptCommitted})
	crWantStopErr(t, "stopped UPDATE", r.Err, stop)

	// The log holds the statement: 30 records for the lowercase table name,
	// with LSNs above every earlier record's.
	recs := crCommitted(t, "wal after the stop", crWalCopy(t, dir))
	if len(recs) != 30 {
		t.Fatalf("wal holds %d committed records, want 30", len(recs))
	}
	for i, rec := range recs {
		if rec.Table != "mixedcase" {
			t.Fatalf("record %d names table %q, want %q", i, rec.Table, "mixedcase")
		}
		if rec.LSN <= uint64(records) {
			t.Fatalf("record %d has LSN %d; %d records were logged before it", i, rec.LSN, records)
		}
		if i > 0 && rec.LSN <= recs[i-1].LSN {
			t.Fatalf("record %d has LSN %d after LSN %d", i, rec.LSN, recs[i-1].LSN)
		}
	}

	e2 := crOpen(t, dir, 8, nil)
	defer e2.Close()
	probe := dkProbe{
		queries: []string{"SELECT * FROM mixedcase ORDER BY id;", ".plan SELECT id FROM mixedcase WHERE n = 999 ORDER BY id;"},
		tables:  []string{"mixedcase"},
		lookups: []dkLookup{{"mc_n", value.Int(999)}, {"mc_n", value.Int(20)}},
	}
	want := dkSnapshot(crModel(append(stmts, last)), probe)
	dkSameState(t, "reopened after the stop", dkSnapshot(e2, probe), want)
}

// --- acceptance 6: Open after a stop leaves no committed statement -----------

func TestReopenAfterStopIsStable(t *testing.T) {
	fx := crFixtureGet(t)
	st := crStatements()[1] // the update
	for _, failAt := range []int{1, 2, 20, 53} {
		t.Run(fmt.Sprintf("call-%d", failAt), func(t *testing.T) {
			dir, _ := crStopRun(t, fx, st, failAt)
			want := fx.after[st.name]
			if failAt == 1 {
				want = fx.before
			}
			e := crOpen(t, dir, 8, nil)
			first := dkSnapshot(e, crProbe())
			dkSameState(t, "first reopen", first, want)
			dkClose(t, e)
			crWantIdleWal(t, "after the first reopen", dir)

			e = crOpen(t, dir, 8, nil)
			defer e.Close()
			dkSameState(t, "second reopen", dkSnapshot(e, crProbe()), first)
			crWantIdleWal(t, "after the second reopen", dir)

			// The reopened engine keeps working.
			dkOK(t, e, "INSERT INTO t VALUES (900, 9, 'after');")
			rows, err := e.IndexLookup("t_id", value.Int(900))
			if err != nil || len(rows) != 1 {
				t.Fatalf("IndexLookup(t_id, 900) = %v, %v", rows, err)
			}
		})
	}
}

// --- acceptance 7: every returned statement leaves an idle wal ---------------

func TestWalIdleAfterEveryStatement(t *testing.T) {
	dir := t.TempDir()
	e := crOpen(t, dir, 8, nil)
	defer e.Close()
	crWantIdleWal(t, "after Open", dir)
	big := strings.Repeat("q", 9000)
	stmts := []string{
		"CREATE TABLE t (id INTEGER, s TEXT);",
		"CREATE INDEX t_s ON t(s) USING BTREE;",
		"INSERT INTO t VALUES (1, 'a'), (2, 'b'), (3, NULL);",
		"INSERT INTO t VALUES (4, 'c'), (5, '" + strings.Repeat("k", 2000) + "');",
		"INSERT INTO t VALUES (6, 'd'), ('x', 'e');",
		"SELECT * FROM t ORDER BY id;",
		".plan SELECT * FROM t WHERE s = 'a';",
		"UPDATE t SET s = 'z' WHERE id <= 2;",
		"UPDATE t SET nope = 1;",
		"UPDATE t SET s = '" + strings.Repeat("k", 2000) + "' WHERE id = 1;",
		"DROP INDEX t_s;",
		"CREATE TABLE u (id INTEGER, body TEXT);",
		"INSERT INTO u VALUES (1, '" + big + "'), (2, '" + big + "');",
		"UPDATE u SET body = 'small';",
		"DELETE FROM t WHERE id = 3;",
		"DELETE FROM u;",
		"DELETE FROM t WHERE nope = 1;",
		"SELEC 1;",
		"DROP TABLE u;",
		"ALTER TABLE t ADD COLUMN n INTEGER;",
		"SELECT * FROM t ORDER BY id;",
	}
	for i, s := range stmts {
		dkExec(t, e, s)
		crWantIdleWal(t, fmt.Sprintf("after statement %d (%.60q)", i, s), dir)
	}
}

// --- acceptance 8: Close on a stopped engine writes nothing ------------------

func TestCloseStoppedEngineWritesNothing(t *testing.T) {
	fx := crFixtureGet(t)
	for _, st := range crStatements() {
		for _, failAt := range []int{1, 2, 3, 30, 52, 53, 54} {
			t.Run(fmt.Sprintf("%s/call-%d", st.name, failAt), func(t *testing.T) {
				dir, e := crStopRun(t, fx, st, failAt)
				before := crFileBytes(t, dir)
				if err := e.Close(); err != nil {
					t.Fatalf("Close on a stopped engine = %v, want nil", err)
				}
				crSameBytes(t, "after Close", crFileBytes(t, dir), before)
				if err := e.Close(); err != nil {
					t.Fatalf("second Close = %v, want nil", err)
				}
				crSameBytes(t, "after the second Close", crFileBytes(t, dir), before)
			})
		}
	}
}

// TestCloseStoppedEngineIgnoresCloseFailure: acceptance 8 says Close on a
// stopped engine returns nil, so a failure while closing its files (made
// here by closing the descriptors of the directory's files under the
// engine, Linux /proc only) must not surface: the stop was already reported.
func TestCloseStoppedEngineIgnoresCloseFailure(t *testing.T) {
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("needs /proc/self/fd")
	}
	dir := t.TempDir()
	h := &crHook{}
	e := crOpen(t, dir, 8, h)
	dkOK(t, e, "CREATE TABLE c (id INTEGER, s TEXT);")
	dkOK(t, e, "INSERT INTO c VALUES (1, 'a'), (2, 'b');")
	stop := errors.New("close test: stop at dml-committed")
	h.arm(2, stop)
	r := dkExec(t, e, "INSERT INTO c VALUES (3, 'c'), (4, 'd');")
	h.disarm()
	crWantStopErr(t, "insert", r.Err, stop)
	if e.Stopped() == nil {
		t.Fatal("Stopped = nil after a hook stop")
	}

	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	absDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	var fds []int
	for _, ent := range ents {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", ent.Name()))
		if err != nil || filepath.Dir(target) != absDir {
			continue
		}
		var fd int
		if _, err := fmt.Sscan(ent.Name(), &fd); err == nil {
			fds = append(fds, fd)
		}
	}
	if len(fds) == 0 {
		t.Fatal("found no open descriptor of the engine's files")
	}
	for _, fd := range fds {
		if err := syscall.Close(fd); err != nil {
			t.Fatalf("close fd %d: %v", fd, err)
		}
	}
	if err := e.Close(); err != nil {
		t.Fatalf("Close on a stopped engine whose files fail to close = %v, want nil", err)
	}
	if err := e.Close(); err != nil {
		t.Fatalf("second Close = %v, want nil", err)
	}
}

// --- acceptance 9: a statement failing before COMMIT keeps the engine running

func TestFailureBeforeCommitKeepsRunning(t *testing.T) {
	dir := t.TempDir()
	h := &crHook{}
	e := crOpen(t, dir, 8, h)
	setup := []string{
		"CREATE TABLE d (id INTEGER, body TEXT);",
		"CREATE INDEX d_body ON d(body) USING BTREE;",
		"INSERT INTO d VALUES (1, 'one'), (2, 'two');",
	}
	for _, s := range setup {
		dkOK(t, e, s)
	}
	fails := []string{
		"UPDATE d SET nope = 1 WHERE id = 1;",
		"INSERT INTO nope VALUES (1);",
		"INSERT INTO d VALUES (3, 'three'), (4, '" + strings.Repeat("k", 2000) + "');",
		"UPDATE d SET body = '" + strings.Repeat("k", 2000) + "' WHERE id = 2;",
	}
	stmts := slices.Clone(setup)
	for i, s := range fails {
		h.arm(0, nil)
		r := dkExec(t, e, s)
		crWantCalls(t, s, h.disarm(), nil)
		if r.Err == nil {
			t.Fatalf("%.60q succeeded", s)
		}
		if err := e.Stopped(); err != nil {
			t.Fatalf("Stopped after %.60q = %v, want nil", s, err)
		}
		next := fmt.Sprintf("INSERT INTO d VALUES (%d, 'n%d'), (%d, 'm%d');", 10+2*i, i, 11+2*i, i)
		h.arm(0, nil)
		if r := dkOK(t, e, next); r.Count != 2 {
			t.Fatalf("%s: count %d", next, r.Count)
		}
		crWantCalls(t, next, h.disarm(), crPoints(2))
		stmts = append(stmts, next)
	}
	probe := dkProbe{
		queries: []string{"SELECT * FROM d ORDER BY id;"},
		tables:  []string{"d"},
		lookups: []dkLookup{{"d_body", value.Text("two")}, {"d_body", value.Text("three")}, {"d_body", value.Text("n2")}},
	}
	want := dkSnapshot(crModel(stmts), probe)
	dkSameState(t, "running engine", dkSnapshot(e, probe), want)
	dkClose(t, e)
	e = crOpen(t, dir, 8, nil)
	defer e.Close()
	dkSameState(t, "reopened engine", dkSnapshot(e, probe), want)
}

// --- acceptance 10: a committed record that can't be applied fails Open ------

func TestReplayApplyFailureFailsOpen(t *testing.T) {
	dir := t.TempDir()
	e := crOpen(t, dir, 8, nil)
	dkOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT);")
	dkOK(t, e, "INSERT INTO t VALUES (1, 'one');")
	dkClose(t, e)
	heapBytes, err := os.ReadFile(filepath.Join(dir, "t.heap"))
	if err != nil {
		t.Fatal(err)
	}
	tPages := len(heapBytes) / 4096

	// Plan an insert on a larger heap: it takes a page beyond the end of t's
	// file, so it can't be applied to t's heap.
	pool := storage.NewMemPool()
	big, err := storage.NewHeap(pool)
	if err != nil {
		t.Fatal(err)
	}
	cols := []value.Kind{value.KindInt, value.KindText}
	for i := range 6 {
		if _, err := big.Insert(cols, []value.Value{value.Int(int64(i)), value.Text(strings.Repeat("p", 3000))}); err != nil {
			t.Fatal(err)
		}
	}
	batch, err := big.Begin()
	if err != nil {
		t.Fatal(err)
	}
	change, err := batch.PlanInsert(cols, []value.Value{value.Int(99), value.Text(strings.Repeat("p", 3000))})
	if err != nil {
		t.Fatal(err)
	}
	beyond := false
	for _, id := range change.Pages() {
		if int(id) > tPages {
			beyond = true
		}
	}
	if !beyond {
		t.Fatalf("planned insert takes pages %v; t's file has %d pages", change.Pages(), tPages)
	}
	data := change.Encode()

	l, err := wal.Open(filepath.Join(dir, "wal"))
	if err != nil {
		t.Fatalf("wal.Open: %v", err)
	}
	if err := l.Append(wal.Record{Table: "t", Data: data}); err != nil {
		t.Fatal(err)
	}
	if err := l.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	for try := 1; try <= 2; try++ {
		e, err := engine.Open(dir, engine.Options{PoolFrames: 8})
		if err == nil {
			_ = e.Close()
			t.Fatalf("Open %d with an unappliable committed record succeeded", try)
		}
		dkWantExecErr(t, fmt.Sprintf("Open %d", try), err)

		l, err := wal.Open(filepath.Join(dir, "wal"))
		if err != nil {
			t.Fatalf("wal.Open after Open %d: %v", try, err)
		}
		recs := crCommitted(t, fmt.Sprintf("wal after Open %d", try), l)
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		if len(recs) != 1 || recs[0].Table != "t" || !bytes.Equal(recs[0].Data, data) {
			t.Fatalf("wal after Open %d holds %d records (%v), want the one record for t", try, len(recs), recs)
		}
	}
}
