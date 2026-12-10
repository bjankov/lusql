package engine_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
	"lusql/internal/wal"
)

// Step 73: ExecuteContext with cancellation and a row cap, and the catalog
// listing tools need (D-49, D-41, D-46, D-09; Phase 8 conventions).
//
// No query result is sorted (D-45): without ORDER BY a test checks a single
// row, or only the row count.

// --- helpers ----------------------------------------------------------------

const (
	cxCancelledText = "exec error: cancelled"
	cxClosedText    = "exec error: engine closed"
	cxWithin        = time.Second
	cxDeadline      = 50 * time.Millisecond
)

// cxCancelledCtx returns a context that is already cancelled.
func cxCancelledCtx() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// cxMust runs sql with Execute and requires every statement to succeed.
func cxMust(t *testing.T, e *engine.Engine, sql string) []engine.Result {
	t.Helper()
	rs := e.Execute(sql)
	for i, r := range rs {
		if r.Err != nil {
			t.Fatalf("setup %q: statement %d: %v", sql, i+1, r.Err)
		}
	}
	return rs
}

// cxQuery runs one SELECT with Execute and returns its rows.
func cxQuery(t *testing.T, e *engine.Engine, sql string) [][]value.Value {
	t.Helper()
	rs := e.Execute(sql)
	if len(rs) != 1 {
		t.Fatalf("%q: %d results, want 1", sql, len(rs))
	}
	if rs[0].Err != nil {
		t.Fatalf("%q: %v", sql, rs[0].Err)
	}
	return rs[0].Rows
}

// cxCount returns how many rows the SELECT sql returns.
func cxCount(t *testing.T, e *engine.Engine, sql string) int {
	t.Helper()
	return len(cxQuery(t, e, sql))
}

// cxInsertInts inserts the given integers as one-column rows, 1000 per
// statement.
func cxInsertInts(t *testing.T, e *engine.Engine, table string, vals []int) {
	t.Helper()
	for start := 0; start < len(vals); start += 1000 {
		end := min(start+1000, len(vals))
		var b strings.Builder
		fmt.Fprintf(&b, "INSERT INTO %s VALUES ", table)
		for i, v := range vals[start:end] {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "(%d)", v)
		}
		b.WriteString(";")
		cxMust(t, e, b.String())
	}
}

// cxRange returns lo, lo+1, …, hi-1.
func cxRange(lo, hi int) []int {
	out := make([]int, 0, hi-lo)
	for i := lo; i < hi; i++ {
		out = append(out, i)
	}
	return out
}

// cxWantCancelled requires err to be the cancelled error: a
// *dberr.ExecError whose text is `exec error: cancelled` and for which
// errors.Is finds cause.
func cxWantCancelled(t *testing.T, what string, err, cause error) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: err = nil, want %q", what, cxCancelledText)
		return
	}
	var ee *dberr.ExecError
	if !errors.As(err, &ee) {
		t.Errorf("%s: err %q (%T) is not a *dberr.ExecError", what, err, err)
	}
	if err.Error() != cxCancelledText {
		t.Errorf("%s: err text %q, want %q", what, err.Error(), cxCancelledText)
	}
	if !errors.Is(err, cause) {
		t.Errorf("%s: errors.Is(%q, %v) = false", what, err, cause)
	}
}

// cxNotCancelled requires err not to be a cancellation.
func cxNotCancelled(t *testing.T, what string, err error) {
	t.Helper()
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("%s: err %q wraps a context error, want the statement's own error", what, err)
	}
	if err != nil && err.Error() == cxCancelledText {
		t.Errorf("%s: err is %q, want the statement's own error", what, err)
	}
}

// cxKind names err's D-46 kind.
func cxKind(err error) string {
	var pe *dberr.ParseError
	var be *dberr.BindError
	var te *dberr.TypeError
	var ee *dberr.ExecError
	switch {
	case err == nil:
		return "nil"
	case errors.As(err, &pe):
		return "parse"
	case errors.As(err, &be):
		return "bind"
	case errors.As(err, &te):
		return "type"
	case errors.As(err, &ee):
		return "exec"
	default:
		return fmt.Sprintf("other %T", err)
	}
}

// cxSameErr requires got to be an error of want's kind and text.
func cxSameErr(t *testing.T, what string, got, want error) {
	t.Helper()
	if cxKind(got) != cxKind(want) {
		t.Errorf("%s: err kind %s (%v), want %s (%v)", what, cxKind(got), got, cxKind(want), want)
		return
	}
	if got != nil && got.Error() != want.Error() {
		t.Errorf("%s: err %q, want %q", what, got.Error(), want.Error())
	}
}

// cxRowsEqual requires two row lists to hold the same rows in the same
// order.
func cxRowsEqual(t *testing.T, what string, got, want [][]value.Value) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s: %d rows, want %d", what, len(got), len(want))
		return
	}
	for i := range got {
		if !slices.Equal(got[i], want[i]) {
			t.Errorf("%s: row %d = %v, want %v", what, i, got[i], want[i])
			return
		}
	}
}

// cxSameResults requires got to equal want field by field, with Truncated
// false in both.
func cxSameResults(t *testing.T, what string, got, want []engine.Result) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d results, want %d", what, len(got), len(want))
	}
	for i := range got {
		g, w := got[i], want[i]
		at := fmt.Sprintf("%s: result %d", what, i+1)
		if g.Tag != w.Tag {
			t.Errorf("%s: Tag %v, want %v", at, g.Tag, w.Tag)
		}
		if !slices.Equal(g.Columns, w.Columns) {
			t.Errorf("%s: Columns %v, want %v", at, g.Columns, w.Columns)
		}
		cxRowsEqual(t, at, g.Rows, w.Rows)
		if g.Count != w.Count {
			t.Errorf("%s: Count %d, want %d", at, g.Count, w.Count)
		}
		if !slices.Equal(g.Plan, w.Plan) {
			t.Errorf("%s: Plan %q, want %q", at, g.Plan, w.Plan)
		}
		cxSameErr(t, at, g.Err, w.Err)
		if g.Truncated || w.Truncated {
			t.Errorf("%s: Truncated %v (Execute: %v), want false", at, g.Truncated, w.Truncated)
		}
	}
}

// cxOnlyResult requires rs to hold exactly one Result and returns it.
func cxOnlyResult(t *testing.T, what string, rs []engine.Result) engine.Result {
	t.Helper()
	if len(rs) != 1 {
		t.Fatalf("%s: %d results, want 1", what, len(rs))
	}
	return rs[0]
}

// cxRun runs ExecuteContext in a goroutine and returns its Results and how
// long it took. If it hasn't returned within limit, the test fails at once
// (the statement is left running; the engine is not closed).
func cxRun(t *testing.T, e *engine.Engine, ctx context.Context, sql string, lim engine.Limits, limit time.Duration) ([]engine.Result, time.Duration) {
	t.Helper()
	done := make(chan []engine.Result, 1)
	start := time.Now()
	go func() { done <- e.ExecuteContext(ctx, sql, lim) }()
	select {
	case rs := <-done:
		return rs, time.Since(start)
	case <-time.After(limit):
		t.Fatalf("ExecuteContext(%q) did not return within %v", sql, limit)
		return nil, 0
	}
}

// cxDisk opens an engine on dir with hook, closed when the test ends.
func cxDisk(t *testing.T, dir string, hook func(string) error) *engine.Engine {
	t.Helper()
	e, err := engine.Open(dir, engine.Options{Hook: hook})
	if err != nil {
		t.Fatalf("Open(%q): %v", dir, err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

// cxHook cancels a context the first time the engine reaches the armed
// crash point, and returns nil at every point.
type cxHook struct {
	mu     sync.Mutex
	point  string
	cancel context.CancelFunc
	hits   int
}

func (h *cxHook) fn(point string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cancel != nil && point == h.point {
		h.cancel()
		h.cancel = nil
		h.hits++
	}
	return nil
}

// arm returns a live context the hook cancels at point.
func (h *cxHook) arm(t *testing.T, point string) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.point = point
	h.cancel = cancel
	h.hits = 0
	return ctx
}

// fired reports how many times the armed point cancelled.
func (h *cxHook) fired() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hits
}

// cxWalCommitted returns how many committed statements dir's wal holds.
func cxWalCommitted(t *testing.T, dir string) int {
	t.Helper()
	n, err := wal.Committed(filepath.Join(dir, "wal"))
	if err != nil {
		t.Fatalf("wal.Committed: %v", err)
	}
	return n
}

// --- Execute equivalence --------------------------------------------------------

// Acceptance 1: with context.Background() and Limits{}, ExecuteContext's
// Results equal Execute's for every Phase 4–6 golden script.
func TestExecuteContextBackgroundEqualsExecuteOnGoldenScripts(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "cli", "testdata", "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"battery.sql", "errors.sql", "exit.sql", "indexes.sql", "joins.sql", "select.sql", "types.sql"} {
		if !slices.Contains(paths, filepath.Join("..", "cli", "testdata", want)) {
			t.Fatalf("golden script %s not found among %v", want, paths)
		}
	}
	for _, p := range paths {
		t.Run(filepath.Base(p), func(t *testing.T) {
			src, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			ea, eb := engine.New(), engine.New()
			defer ea.Close()
			defer eb.Close()
			want := ea.Execute(string(src))
			got := eb.ExecuteContext(context.Background(), string(src), engine.Limits{})
			cxSameResults(t, p, got, want)
		})
	}
}

// Acceptance 1: the same on a disk engine, statement by statement.
func TestExecuteContextBackgroundEqualsExecuteOnDisk(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "cli", "testdata", "indexes.sql"))
	if err != nil {
		t.Fatal(err)
	}
	ea := cxDisk(t, t.TempDir(), nil)
	eb := cxDisk(t, t.TempDir(), nil)
	want := ea.Execute(string(src))
	got := eb.ExecuteContext(context.Background(), string(src), engine.Limits{})
	cxSameResults(t, "indexes.sql on disk", got, want)
}

// --- cancellation while running --------------------------------------------

// cxCrossEngine returns an engine with tables ca, cb and cc, each of 300
// rows x = 0..299.
func cxCrossEngine(t *testing.T) *engine.Engine {
	t.Helper()
	e := engine.New()
	for _, name := range []string{"ca", "cb", "cc"} {
		cxMust(t, e, fmt.Sprintf("CREATE TABLE %s (x INTEGER);", name))
		cxInsertInts(t, e, name, cxRange(0, 300))
	}
	return e
}

const (
	// cxCross is the plain 3-way cross join: 27 million rows.
	cxCross = "SELECT * FROM ca JOIN cb ON 1 = 1 JOIN cc ON 1 = 1;"
	// cxCrossEmpty reads the same 27 million combinations but returns none,
	// so no row ever reaches the top of the plan.
	cxCrossEmpty = "SELECT ca.x FROM ca JOIN cb ON 1 = 1 JOIN cc ON 1 = 1 WHERE ca.x < 0 OR cb.x < 0 OR cc.x < 0;"
)

// cxAfterwards requires the engine to run statements normally.
func cxAfterwards(t *testing.T, e *engine.Engine) {
	t.Helper()
	rs := e.ExecuteContext(context.Background(), "SELECT x FROM cb WHERE x = 17; INSERT INTO cb VALUES (1000);", engine.Limits{})
	if len(rs) != 2 {
		t.Fatalf("next statements: %d results, want 2", len(rs))
	}
	if rs[0].Err != nil || rs[1].Err != nil {
		t.Fatalf("next statements: %v, %v", rs[0].Err, rs[1].Err)
	}
	cxRowsEqual(t, "next SELECT", rs[0].Rows, [][]value.Value{{value.Int(17)}})
	if rs[1].Count != 1 {
		t.Errorf("next INSERT: Count %d, want 1", rs[1].Count)
	}
	if n := cxCount(t, e, "SELECT x FROM cb WHERE x = 1000;"); n != 1 {
		t.Errorf("inserted row found %d times, want 1", n)
	}
}

// Acceptance 2: a cross join with a 50 ms deadline returns within 1 s with
// the cancelled error wrapping context.DeadlineExceeded; the next statement
// runs normally.
func TestExecuteContextDeadlineStopsCrossJoin(t *testing.T) {
	e := cxCrossEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), cxDeadline)
	defer cancel()
	rs, took := cxRun(t, e, ctx, cxCross, engine.Limits{}, cxWithin)
	r := cxOnlyResult(t, "deadline", rs)
	cxWantCancelled(t, "deadline", r.Err, context.DeadlineExceeded)
	if errors.Is(r.Err, context.Canceled) {
		t.Errorf("deadline: err also wraps context.Canceled")
	}
	if took > cxWithin {
		t.Errorf("deadline: returned after %v, want within %v", took, cxWithin)
	}
	cxAfterwards(t, e)
	_ = e.Close()
}

// Acceptance 2: the leaf scans check ctx even when no row reaches the top
// of the plan.
func TestExecuteContextDeadlineStopsCrossJoinReturningNoRows(t *testing.T) {
	e := cxCrossEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), cxDeadline)
	defer cancel()
	rs, _ := cxRun(t, e, ctx, cxCrossEmpty, engine.Limits{}, cxWithin)
	cxWantCancelled(t, "deadline, no rows", cxOnlyResult(t, "deadline, no rows", rs).Err, context.DeadlineExceeded)
	cxAfterwards(t, e)
	_ = e.Close()
}

// Acceptance 2: cancelled while running, the error wraps context.Canceled.
func TestExecuteContextCancelStopsCrossJoin(t *testing.T) {
	for _, sql := range []string{cxCross, cxCrossEmpty} {
		e := cxCrossEngine(t)
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(cxDeadline, cancel)
		rs, _ := cxRun(t, e, ctx, sql, engine.Limits{}, cxWithin)
		r := cxOnlyResult(t, sql, rs)
		cxWantCancelled(t, sql, r.Err, context.Canceled)
		if errors.Is(r.Err, context.DeadlineExceeded) {
			t.Errorf("%s: err also wraps context.DeadlineExceeded", sql)
		}
		cxAfterwards(t, e)
		cancel()
		_ = e.Close()
	}
}

// Acceptance 2: index seeks are leaf operators too. One outer row, then
// 3000 × 3000 rows reached only through index seeks, none passing WHERE.
func TestExecuteContextCancelStopsIndexSeekJoin(t *testing.T) {
	for _, method := range []string{"BTREE", "HASH"} {
		t.Run(method, func(t *testing.T) {
			e := engine.New()
			cxMust(t, e, "CREATE TABLE so (x INTEGER); CREATE TABLE sb (x INTEGER); CREATE TABLE sc (x INTEGER); INSERT INTO so VALUES (0);")
			zeros := make([]int, 3000)
			cxInsertInts(t, e, "sb", zeros)
			cxInsertInts(t, e, "sc", zeros)
			cxMust(t, e, fmt.Sprintf("CREATE INDEX sb_x ON sb(x) USING %s; CREATE INDEX sc_x ON sc(x) USING %s;", method, method))
			sql := "SELECT so.x FROM so JOIN sb ON so.x = sb.x JOIN sc ON sb.x = sc.x WHERE so.x < 0 OR sb.x < 0 OR sc.x < 0;"
			plan := strings.Join(cxOnlyResult(t, "plan", e.Execute(".plan "+sql)).Plan, "\n")
			if strings.Count(plan, "Index") < 2 {
				t.Fatalf("precondition: plan does not reach sb and sc through indexes:\n%s", plan)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			time.AfterFunc(cxDeadline, cancel)
			rs, _ := cxRun(t, e, ctx, sql, engine.Limits{}, cxWithin)
			cxWantCancelled(t, "index seek join", cxOnlyResult(t, "index seek join", rs).Err, context.Canceled)
			if n := cxCount(t, e, "SELECT x FROM so WHERE x = 0;"); n != 1 {
				t.Errorf("next statement: %d rows, want 1", n)
			}
			_ = e.Close()
		})
	}
}

// --- an already cancelled context -----------------------------------------------

// cxPeopleEngine returns an engine with people(id, name), ids 1..5, a hash
// index on id and a B+ tree index on name, and pets(id, owner), one pet per
// person, with a hash index on owner.
func cxPeopleEngine(t *testing.T) *engine.Engine {
	t.Helper()
	e := engine.New()
	t.Cleanup(func() { _ = e.Close() })
	cxMust(t, e, `CREATE TABLE people (id INTEGER, name TEXT);
INSERT INTO people VALUES (1, 'ann'), (2, 'bob'), (3, 'cy'), (4, 'dee'), (5, 'eve');
CREATE INDEX people_id ON people(id) USING HASH;
CREATE INDEX people_name ON people(name) USING BTREE;
CREATE TABLE pets (id INTEGER, owner INTEGER);
INSERT INTO pets VALUES (10, 1), (20, 2), (30, 3), (40, 4), (50, 5);
CREATE INDEX pets_owner ON pets(owner) USING HASH;`)
	return e
}

// cxPeopleUnchanged requires people and pets to hold their rows as
// cxPeopleEngine left them, and no table u.
func cxPeopleUnchanged(t *testing.T, e *engine.Engine) {
	t.Helper()
	cxRowsEqual(t, "people after", cxQuery(t, e, "SELECT id, name FROM people ORDER BY id;"), [][]value.Value{
		{value.Int(1), value.Text("ann")}, {value.Int(2), value.Text("bob")}, {value.Int(3), value.Text("cy")},
		{value.Int(4), value.Text("dee")}, {value.Int(5), value.Text("eve")},
	})
	cxRowsEqual(t, "pets after", cxQuery(t, e, "SELECT id, owner FROM pets ORDER BY id;"), [][]value.Value{
		{value.Int(10), value.Int(1)}, {value.Int(20), value.Int(2)}, {value.Int(30), value.Int(3)},
		{value.Int(40), value.Int(4)}, {value.Int(50), value.Int(5)},
	})
	for _, k := range []int64{1, 2, 3, 4, 5} {
		rows, err := e.IndexLookup("people_id", value.Int(k))
		if err != nil {
			t.Fatalf("IndexLookup(people_id, %d): %v", k, err)
		}
		if len(rows) != 1 {
			t.Errorf("IndexLookup(people_id, %d): %d rows, want 1", k, len(rows))
		}
	}
	for _, name := range []string{"zed", "new"} {
		rows, err := e.IndexLookup("people_name", value.Text(name))
		if err != nil {
			t.Fatalf("IndexLookup(people_name, %q): %v", name, err)
		}
		if len(rows) != 0 {
			t.Errorf("IndexLookup(people_name, %q): %d rows, want 0", name, len(rows))
		}
	}
	if n, err := e.RowCount("people"); err != nil || n != 5 {
		t.Errorf("RowCount(people) = %d, %v; want 5, nil", n, err)
	}
	var be *dberr.BindError
	if _, err := e.Table("u"); !errors.As(err, &be) {
		t.Errorf("Table(u) err = %v, want a *dberr.BindError (u must not exist)", err)
	}
}

// Acceptance 3: with ctx already cancelled, each kind of statement that
// would run, alone, returns the cancelled error and changes nothing.
func TestExecuteContextAlreadyCancelledEachStatement(t *testing.T) {
	stmts := []string{
		"INSERT INTO people VALUES (6, 'new');",
		"INSERT INTO people (id, name) VALUES (7, 'new'), (8, 'new');",
		"UPDATE people SET name = 'zed' WHERE id = 1;",
		"UPDATE people SET name = 'zed';",
		"DELETE FROM people WHERE id = 2;",
		"DELETE FROM people;",
		"SELECT * FROM people;",
		"SELECT name FROM people WHERE id = 3;",
		"SELECT id FROM people WHERE name >= 'b' ORDER BY id;",
		"SELECT people.name, pets.id FROM people JOIN pets ON people.id = pets.owner;",
	}
	for _, sql := range stmts {
		t.Run(sql, func(t *testing.T) {
			e := cxPeopleEngine(t)
			r := cxOnlyResult(t, sql, e.ExecuteContext(cxCancelledCtx(), sql, engine.Limits{}))
			cxWantCancelled(t, sql, r.Err, context.Canceled)
			if len(r.Rows) != 0 {
				t.Errorf("%s: %d rows with the error, want 0", sql, len(r.Rows))
			}
			cxPeopleUnchanged(t, e)
		})
	}
}

// Acceptance 3: in a script with ctx already cancelled, every statement that
// would run returns the cancelled error, parse, bind and type errors are
// returned as such (DDL's and an INSERT's second row's too: the notes put a
// statement's own refusals first), and nothing changes.
func TestExecuteContextAlreadyCancelledScript(t *testing.T) {
	script := []string{
		"INSERT INTO people VALUES (6, 'new');",
		"SELEC * FROM people;",
		"UPDATE people SET name = 'zed' WHERE id = 1;",
		"SELECT * FROM missing;",
		"SELECT * FROM people WHERE id = 'x';",
		"UPDATE people SET nope = 1;",
		"DELETE FROM people WHERE id = 2;",
		"SELECT name FROM people WHERE id = 3;",
		"CREATE TABLE u (a INTEGER);",
		"INSERT INTO u VALUES (1);",
		"SELECT * FROM pets WHERE owner = 1;",
		"DROP TABLE missing;",
		"ALTER TABLE missing ADD COLUMN b TEXT;",
		"CREATE INDEX q_nope ON people(nope) USING HASH;",
		"INSERT INTO people VALUES (9, 'ok'), ('bad', 'x');",
		"ALTER TABLE people ADD COLUMN age INTEGER;",
		"DROP TABLE IF EXISTS gone;",
		"CREATE INDEX pets_id ON pets(id) USING BTREE;",
	}
	src := strings.Join(script, "\n")
	// The refusals, as Execute gives them on an engine in the same state.
	ref := cxPeopleEngine(t)
	refusals := map[int]error{}
	// Statement 10 inserts into u, which statement 9 was cancelled before
	// creating, so it is refused by binding.
	for _, i := range []int{1, 3, 4, 5, 9, 11, 12, 13, 14} {
		refusals[i] = cxOnlyResult(t, script[i], ref.Execute(strings.Repeat("\n", i)+script[i])).Err
		if refusals[i] == nil {
			t.Fatalf("precondition: %q succeeded on Execute", script[i])
		}
	}
	wantKinds := map[int]string{1: "parse", 3: "bind", 4: "type", 5: "bind", 9: "bind", 11: "bind", 12: "bind", 13: "bind", 14: "type"}

	e := cxPeopleEngine(t)
	before := cxCatalogNow(t, e)
	rs := e.ExecuteContext(cxCancelledCtx(), src, engine.Limits{})
	if len(rs) != len(script) {
		t.Fatalf("%d results, want %d", len(rs), len(script))
	}
	for i, r := range rs {
		if want, ok := refusals[i]; ok {
			cxNotCancelled(t, script[i], r.Err)
			cxSameErr(t, script[i], r.Err, want)
			if k := cxKind(r.Err); k != wantKinds[i] {
				t.Errorf("%s: err kind %s, want %s", script[i], k, wantKinds[i])
			}
			continue
		}
		cxWantCancelled(t, script[i], r.Err, context.Canceled)
	}
	cxSameCatalog(t, "after script", cxCatalogNow(t, e), before)
	cxPeopleUnchanged(t, e)
	// A later SELECT with a live ctx sees the old rows.
	r := cxOnlyResult(t, "live", e.ExecuteContext(context.Background(), "SELECT name FROM people WHERE id = 1;", engine.Limits{}))
	if r.Err != nil {
		t.Fatalf("live SELECT: %v", r.Err)
	}
	cxRowsEqual(t, "live SELECT", r.Rows, [][]value.Value{{value.Text("ann")}})
}

// Notes: once a statement is cancelled mid-script, the later statements of
// the script that would run return the same error without running, even
// though the cancel came while the script ran.
func TestExecuteContextLaterStatementsAfterCancelDoNotRun(t *testing.T) {
	e := cxCrossEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), cxDeadline)
	defer cancel()
	src := cxCrossEmpty + "\nINSERT INTO ca VALUES (5000);\nSELECT * FROM nowhere;\nCREATE TABLE u (a INTEGER);"
	rs, _ := cxRun(t, e, ctx, src, engine.Limits{}, cxWithin)
	if len(rs) != 4 {
		t.Fatalf("%d results, want 4", len(rs))
	}
	cxWantCancelled(t, "cross join", rs[0].Err, context.DeadlineExceeded)
	cxWantCancelled(t, "INSERT", rs[1].Err, context.DeadlineExceeded)
	var be *dberr.BindError
	if !errors.As(rs[2].Err, &be) {
		t.Errorf("SELECT from a missing table: err %v, want a *dberr.BindError", rs[2].Err)
	}
	cxWantCancelled(t, "CREATE TABLE", rs[3].Err, context.DeadlineExceeded)
	if n := cxCount(t, e, "SELECT x FROM ca WHERE x = 5000;"); n != 0 {
		t.Errorf("INSERT after the cancel ran: %d rows, want 0", n)
	}
	if _, err := e.Table("u"); !errors.As(err, &be) {
		t.Errorf("CREATE TABLE after the cancel ran: Table(u) err = %v", err)
	}
	if n, _ := e.RowCount("ca"); n != 300 {
		t.Errorf("RowCount(ca) = %d, want 300", n)
	}
	_ = e.Close()
}

// Acceptance 3: on a Closed engine every statement returns `exec error:
// engine closed`, even with ctx cancelled.
func TestExecuteContextClosedEngineBeforeCancel(t *testing.T) {
	e := engine.New()
	cxMust(t, e, "CREATE TABLE t (a INTEGER); INSERT INTO t VALUES (1);")
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	src := "SELECT * FROM t; INSERT INTO t VALUES (2); SELECT * FROM missing; UPDATE t SET a = 3; DELETE FROM t; CREATE TABLE u (a INTEGER); .plan SELECT * FROM t;"
	for _, ctx := range []context.Context{cxCancelledCtx(), context.Background()} {
		rs := e.ExecuteContext(ctx, src, engine.Limits{})
		if len(rs) != 7 {
			t.Fatalf("%d results, want 7", len(rs))
		}
		for i, r := range rs {
			var ee *dberr.ExecError
			if !errors.As(r.Err, &ee) || r.Err.Error() != cxClosedText {
				t.Errorf("statement %d: err %v, want %q", i+1, r.Err, cxClosedText)
			}
			cxNotCancelled(t, fmt.Sprintf("statement %d", i+1), r.Err)
		}
	}
}

// Notes: on a stopped engine every statement returns the stopped error as
// Execute does, even with ctx cancelled.
func TestExecuteContextStoppedEngineBeforeCancel(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	fail := false
	hook := func(point string) error {
		mu.Lock()
		defer mu.Unlock()
		if fail && point == "dml-appended" {
			return errors.New("injected")
		}
		return nil
	}
	e := cxDisk(t, dir, hook)
	cxMust(t, e, "CREATE TABLE t (a INTEGER); INSERT INTO t VALUES (1);")
	mu.Lock()
	fail = true
	mu.Unlock()
	if r := cxOnlyResult(t, "stop", e.Execute("INSERT INTO t VALUES (2);")); r.Err == nil {
		t.Fatal("precondition: the failing hook did not stop the engine")
	}
	if e.Stopped() == nil {
		t.Fatal("precondition: Stopped() = nil")
	}
	src := "SELECT * FROM t; INSERT INTO t VALUES (3); SELECT * FROM missing;"
	want := e.Execute(src)
	got := e.ExecuteContext(cxCancelledCtx(), src, engine.Limits{})
	if len(got) != len(want) {
		t.Fatalf("%d results, want %d", len(got), len(want))
	}
	for i := range got {
		if want[i].Err == nil {
			t.Fatalf("precondition: statement %d succeeded on a stopped engine", i+1)
		}
		cxNotCancelled(t, fmt.Sprintf("statement %d", i+1), got[i].Err)
		cxSameErr(t, fmt.Sprintf("statement %d", i+1), got[i].Err, want[i].Err)
	}
}

// Notes: on a read-only engine a writing statement returns the read-only
// error even with ctx cancelled; a SELECT is cancelled.
func TestExecuteContextReadOnlyBeforeCancel(t *testing.T) {
	dir := t.TempDir()
	w, err := engine.Open(dir, engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cxMust(t, w, "CREATE TABLE t (a INTEGER); INSERT INTO t VALUES (1), (2);")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	e, err := engine.OpenReadOnly(dir, engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	src := "INSERT INTO t VALUES (3); SELECT * FROM t; UPDATE t SET a = 5; DELETE FROM t; CREATE TABLE u (a INTEGER);"
	want := e.Execute(src)
	got := e.ExecuteContext(cxCancelledCtx(), src, engine.Limits{})
	if len(got) != 5 || len(want) != 5 {
		t.Fatalf("%d results (Execute: %d), want 5", len(got), len(want))
	}
	for _, i := range []int{0, 2, 3, 4} {
		if want[i].Err == nil {
			t.Fatalf("precondition: statement %d succeeded on a read-only engine", i+1)
		}
		cxNotCancelled(t, fmt.Sprintf("statement %d", i+1), got[i].Err)
		cxSameErr(t, fmt.Sprintf("statement %d", i+1), got[i].Err, want[i].Err)
	}
	cxWantCancelled(t, "SELECT", got[1].Err, context.Canceled)
	if n := cxCount(t, e, "SELECT a FROM t WHERE a = 1;"); n != 1 {
		t.Errorf("row a = 1 found %d times, want 1", n)
	}
}

// --- statements that read no row, and DDL, under a done ctx ---------------------

// cxCatalogState is what Tables and Indexes report for people and pets.
type cxCatalogState struct {
	tables []catalog.Table
	people []catalog.Index
	pets   []catalog.Index
}

func cxCatalogNow(t *testing.T, e *engine.Engine) cxCatalogState {
	t.Helper()
	tables, err := e.Tables()
	if err != nil {
		t.Fatalf("Tables: %v", err)
	}
	people, err := e.Indexes("people")
	if err != nil {
		t.Fatalf("Indexes(people): %v", err)
	}
	pets, err := e.Indexes("pets")
	if err != nil {
		t.Fatalf("Indexes(pets): %v", err)
	}
	return cxCatalogState{tables, people, pets}
}

func cxSameCatalog(t *testing.T, what string, got, want cxCatalogState) {
	t.Helper()
	cxWantTables(t, what, got.tables, want.tables)
	if !slices.Equal(got.people, want.people) {
		t.Errorf("%s: Indexes(people) = %v, want %v", what, got.people, want.people)
	}
	if !slices.Equal(got.pets, want.pets) {
		t.Errorf("%s: Indexes(pets) = %v, want %v", what, got.pets, want.pets)
	}
}

// cxDoneCtxs are the two ways a ctx can be done before a statement starts.
func cxDoneCtxs(t *testing.T) []struct {
	name  string
	ctx   context.Context
	cause error
} {
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	t.Cleanup(cancel)
	return []struct {
		name  string
		ctx   context.Context
		cause error
	}{
		{"cancelled", cxCancelledCtx(), context.Canceled},
		{"deadline", expired, context.DeadlineExceeded},
	}
}

// cxNoRowAndDDL are statements that would run and read no row (or only
// change the catalog): with a done ctx each must return the cancelled
// error from its start check, and change nothing.
var cxNoRowAndDDL = []string{
	"SELECT * FROM nobody;",
	"SELECT a FROM nobody WHERE a = 1 ORDER BY a;",
	"SELECT name FROM people WHERE id = 99;",
	"SELECT id FROM people WHERE name = 'zzz';",
	"SELECT people.name, nobody.a FROM people JOIN nobody ON people.id = nobody.a;",
	"DROP TABLE IF EXISTS missing;",
	"DROP TABLE IF EXISTS pets;",
	"CREATE TABLE u (a INTEGER);",
	"DROP TABLE pets;",
	"DROP TABLE nobody;",
	"ALTER TABLE people ADD COLUMN age INTEGER;",
	"ALTER TABLE nobody ADD COLUMN b TEXT;",
	"CREATE INDEX pets_id ON pets(id) USING BTREE;",
	"CREATE INDEX people_id2 ON people(id) USING HASH;",
	"CREATE INDEX nobody_a ON nobody(a) USING HASH;",
}

// cxNobodyEmpty requires the empty table nobody to exist with its one
// column, no rows and no index.
func cxNobodyEmpty(t *testing.T, e *engine.Engine) {
	t.Helper()
	tb, err := e.Table("nobody")
	if err != nil {
		t.Fatalf("Table(nobody): %v", err)
	}
	if !slices.Equal(tb.Columns, []catalog.Column{{Name: "a", Type: value.KindInt}}) {
		t.Errorf("nobody columns = %v, want [a INTEGER]", tb.Columns)
	}
	if n := cxCount(t, e, "SELECT * FROM nobody;"); n != 0 {
		t.Errorf("nobody has %d rows, want 0", n)
	}
	if ix, err := e.Indexes("nobody"); err != nil || len(ix) != 0 {
		t.Errorf("Indexes(nobody) = %v, %v; want none", ix, err)
	}
}

// Acceptance 4: with ctx already done, a SELECT on an empty table, an index
// seek that matches no row, DROP TABLE IF EXISTS on a missing table, CREATE
// TABLE, DROP TABLE, ALTER TABLE ADD COLUMN and CREATE INDEX each return the
// cancelled error, and Tables, Indexes and every row are as before.
func TestExecuteContextAlreadyCancelledStartCheck(t *testing.T) {
	// Precondition: the two seeks are planned as index seeks.
	pe := cxPeopleEngine(t)
	for _, sql := range []string{"SELECT name FROM people WHERE id = 99;", "SELECT id FROM people WHERE name = 'zzz';"} {
		plan := strings.Join(cxOnlyResult(t, "plan", pe.Execute(".plan "+sql)).Plan, "\n")
		if !strings.Contains(plan, "Index") {
			t.Fatalf("precondition: %s is not planned as an index seek:\n%s", sql, plan)
		}
		if r := cxOnlyResult(t, sql, pe.Execute(sql)); r.Err != nil || len(r.Rows) != 0 {
			t.Fatalf("precondition: %s on Execute = %d rows, %v; want 0, nil", sql, len(r.Rows), r.Err)
		}
	}
	for _, sql := range cxNoRowAndDDL {
		for _, dc := range cxDoneCtxs(t) {
			t.Run(dc.name+"/"+sql, func(t *testing.T) {
				e := cxPeopleEngine(t)
				cxMust(t, e, "CREATE TABLE nobody (a INTEGER);")
				before := cxCatalogNow(t, e)
				r := cxOnlyResult(t, sql, e.ExecuteContext(dc.ctx, sql, engine.Limits{}))
				cxWantCancelled(t, sql, r.Err, dc.cause)
				if len(r.Rows) != 0 {
					t.Errorf("%s: %d rows with the error, want 0", sql, len(r.Rows))
				}
				cxSameCatalog(t, sql, cxCatalogNow(t, e), before)
				cxPeopleUnchanged(t, e)
				cxNobodyEmpty(t, e)
				// The next statement, with a live ctx, runs normally.
				rs := e.ExecuteContext(context.Background(), "CREATE TABLE u (a INTEGER); INSERT INTO u VALUES (1); SELECT a FROM u;", engine.Limits{})
				if len(rs) != 3 || rs[2].Err != nil {
					t.Fatalf("next statements: %+v", rs)
				}
				cxRowsEqual(t, "next SELECT", rs[2].Rows, [][]value.Value{{value.Int(1)}})
			})
		}
	}
}

// Acceptance 4: the same statements as one script with ctx already done;
// each returns the cancelled error and nothing changes.
func TestExecuteContextAlreadyCancelledStartCheckScript(t *testing.T) {
	e := cxPeopleEngine(t)
	cxMust(t, e, "CREATE TABLE nobody (a INTEGER);")
	before := cxCatalogNow(t, e)
	rs := e.ExecuteContext(cxCancelledCtx(), strings.Join(cxNoRowAndDDL, "\n"), engine.Limits{})
	if len(rs) != len(cxNoRowAndDDL) {
		t.Fatalf("%d results, want %d", len(rs), len(cxNoRowAndDDL))
	}
	for i, r := range rs {
		cxWantCancelled(t, cxNoRowAndDDL[i], r.Err, context.Canceled)
	}
	cxSameCatalog(t, "after script", cxCatalogNow(t, e), before)
	cxPeopleUnchanged(t, e)
	cxNobodyEmpty(t, e)
}

// Acceptance 4 on a disk engine: DDL refused by a done ctx changes neither
// the catalog in memory nor the files, so a reopen sees the old schema and
// rows (catalog/disk desync).
func TestExecuteContextAlreadyCancelledDDLOnDisk(t *testing.T) {
	dir := t.TempDir()
	e, err := engine.Open(dir, engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cxMust(t, e, `CREATE TABLE people (id INTEGER, name TEXT);
INSERT INTO people VALUES (1, 'ann'), (2, 'bob'), (3, 'cy'), (4, 'dee'), (5, 'eve');
CREATE INDEX people_id ON people(id) USING HASH;
CREATE INDEX people_name ON people(name) USING BTREE;
CREATE TABLE pets (id INTEGER, owner INTEGER);
INSERT INTO pets VALUES (10, 1), (20, 2), (30, 3), (40, 4), (50, 5);
CREATE INDEX pets_owner ON pets(owner) USING HASH;
CREATE TABLE nobody (a INTEGER);`)
	before := cxCatalogNow(t, e)
	ddl := []string{
		"CREATE TABLE u (a INTEGER);",
		"DROP TABLE pets;",
		"DROP TABLE IF EXISTS nobody;",
		"ALTER TABLE people ADD COLUMN age INTEGER;",
		"CREATE INDEX pets_id ON pets(id) USING BTREE;",
	}
	rs := e.ExecuteContext(cxCancelledCtx(), strings.Join(ddl, "\n"), engine.Limits{})
	if len(rs) != len(ddl) {
		t.Fatalf("%d results, want %d", len(rs), len(ddl))
	}
	for i, r := range rs {
		cxWantCancelled(t, ddl[i], r.Err, context.Canceled)
	}
	if err := e.Stopped(); err != nil {
		t.Errorf("Stopped() = %v, want nil", err)
	}
	cxSameCatalog(t, "before reopen", cxCatalogNow(t, e), before)
	cxPeopleUnchanged(t, e)
	cxNobodyEmpty(t, e)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e2 := cxDisk(t, dir, nil)
	cxSameCatalog(t, "after reopen", cxCatalogNow(t, e2), before)
	cxPeopleUnchanged(t, e2)
	cxNobodyEmpty(t, e2)
}

// Acceptance 4: `.plan SELECT …` returns its plan and `.exit;` ends the
// script under a done ctx, as with a live one.
func TestExecuteContextAlreadyCancelledPlanAndExit(t *testing.T) {
	plans := []string{
		".plan SELECT * FROM people;",
		".plan SELECT name FROM people WHERE id = 99;",
		".plan SELECT people.name, pets.id FROM people JOIN pets ON people.id = pets.owner ORDER BY people.name;",
		".plan SELECT * FROM nobody;",
	}
	for _, sql := range plans {
		for _, dc := range cxDoneCtxs(t) {
			t.Run(dc.name+"/"+sql, func(t *testing.T) {
				e := cxPeopleEngine(t)
				cxMust(t, e, "CREATE TABLE nobody (a INTEGER);")
				want := e.Execute(sql)
				if want[0].Err != nil || len(want[0].Plan) == 0 {
					t.Fatalf("precondition: Execute(%q) = %+v", sql, want[0])
				}
				got := e.ExecuteContext(dc.ctx, sql, engine.Limits{})
				cxSameResults(t, sql, got, want)
				if got[0].Err != nil {
					t.Errorf("%s: err %v, want nil", sql, got[0].Err)
				}
			})
		}
	}

	t.Run("exit", func(t *testing.T) {
		e := cxPeopleEngine(t)
		before := cxCatalogNow(t, e)
		for _, src := range []string{
			".exit; INSERT INTO people VALUES (6, 'new');",
			"DELETE FROM people; .exit; CREATE TABLE u (a INTEGER);",
			"SELECT * FROM people; .exit; DROP TABLE pets; .exit;",
			"SELEC; .plan SELECT * FROM people; .exit; INSERT INTO people VALUES (6, 'new');",
		} {
			want := engine.New().Execute(src) // only the shape: where .exit falls
			got := e.ExecuteContext(cxCancelledCtx(), src, engine.Limits{})
			if len(got) != len(want) {
				t.Fatalf("%q: %d results, want %d (the script ends at .exit;)", src, len(got), len(want))
			}
			last := got[len(got)-1]
			if last.Tag != engine.TagExit || last.Err != nil {
				t.Errorf("%q: last result Tag %v, err %v; want TagExit, nil", src, last.Tag, last.Err)
			}
		}
		cxSameCatalog(t, "after", cxCatalogNow(t, e), before)
		cxPeopleUnchanged(t, e)
	})
}

// --- DML cancelled at its crash points ------------------------------------------

// Acceptance 4: an UPDATE over 20000 rows cancelled by the hook at
// dml-appended returns the cancelled error and changes nothing, on the
// table, its indexes, `wal` and the disk; the next statement runs normally.
func TestExecuteContextUpdateCancelledAtAppended(t *testing.T) {
	dir := t.TempDir()
	h := &cxHook{}
	e := cxDisk(t, dir, h.fn)
	cxMust(t, e, "CREATE TABLE big (id INTEGER, v INTEGER);")
	for start := 0; start < 20000; start += 1000 {
		var b strings.Builder
		b.WriteString("INSERT INTO big VALUES ")
		for i := start; i < start+1000; i++ {
			if i > start {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "(%d, 0)", i)
		}
		b.WriteString(";")
		cxMust(t, e, b.String())
	}
	cxMust(t, e, "CREATE INDEX big_v ON big(v) USING BTREE; CREATE INDEX big_id ON big(id) USING HASH;")

	ctx := h.arm(t, "dml-appended")
	rs := e.ExecuteContext(ctx, "UPDATE big SET v = 1;\nINSERT INTO big VALUES (99999, 5);", engine.Limits{})
	if h.fired() != 1 {
		t.Fatalf("the hook cancelled %d times, want 1", h.fired())
	}
	if len(rs) != 2 {
		t.Fatalf("%d results, want 2", len(rs))
	}
	cxWantCancelled(t, "UPDATE", rs[0].Err, context.Canceled)
	cxWantCancelled(t, "INSERT after it", rs[1].Err, context.Canceled)
	if err := e.Stopped(); err != nil {
		t.Errorf("Stopped() = %v, want nil", err)
	}
	if n := cxWalCommitted(t, dir); n != 0 {
		t.Errorf("wal holds %d committed statements, want 0", n)
	}
	if n := cxCount(t, e, "SELECT id FROM big WHERE v = 0;"); n != 20000 {
		t.Errorf("rows with v = 0: %d, want 20000", n)
	}
	if n := cxCount(t, e, "SELECT id FROM big WHERE v <> 0;"); n != 0 {
		t.Errorf("rows with v <> 0: %d, want 0", n)
	}
	if n := cxCount(t, e, "SELECT id FROM big WHERE id = 99999;"); n != 0 {
		t.Errorf("the INSERT after the cancel ran: %d rows", n)
	}
	if n, err := e.RowCount("big"); err != nil || n != 20000 {
		t.Errorf("RowCount(big) = %d, %v; want 20000, nil", n, err)
	}
	if rows, err := e.IndexLookup("big_v", value.Int(1)); err != nil || len(rows) != 0 {
		t.Errorf("IndexLookup(big_v, 1) = %d rows, %v; want 0, nil", len(rows), err)
	}
	if rows, err := e.IndexLookup("big_v", value.Int(0)); err != nil || len(rows) != 20000 {
		t.Errorf("IndexLookup(big_v, 0) = %d rows, %v; want 20000, nil", len(rows), err)
	}

	// The next statement runs normally.
	r := cxOnlyResult(t, "next", e.ExecuteContext(context.Background(), "UPDATE big SET v = 2 WHERE id = 7;", engine.Limits{}))
	if r.Err != nil || r.Count != 1 {
		t.Fatalf("next UPDATE: Count %d, err %v; want 1, nil", r.Count, r.Err)
	}
	cxRowsEqual(t, "after next UPDATE", cxQuery(t, e, "SELECT v FROM big WHERE id = 7;"), [][]value.Value{{value.Int(2)}})

	// On disk, too, only the second UPDATE happened.
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e2 := cxDisk(t, dir, nil)
	if n := cxCount(t, e2, "SELECT id FROM big WHERE v = 0;"); n != 19999 {
		t.Errorf("after reopen: rows with v = 0: %d, want 19999", n)
	}
	if n := cxCount(t, e2, "SELECT id FROM big WHERE v = 1;"); n != 0 {
		t.Errorf("after reopen: rows with v = 1: %d, want 0", n)
	}
	cxRowsEqual(t, "after reopen", cxQuery(t, e2, "SELECT v FROM big WHERE id = 7;"), [][]value.Value{{value.Int(2)}})
}

// cxSmallDisk returns a disk engine with its hook and dir, holding
// s(id, v): ids 1..5, v = id * 10, with a hash index on v.
func cxSmallDisk(t *testing.T) (*engine.Engine, *cxHook, string) {
	t.Helper()
	dir := t.TempDir()
	h := &cxHook{}
	e := cxDisk(t, dir, h.fn)
	cxMust(t, e, "CREATE TABLE s (id INTEGER, v INTEGER); INSERT INTO s VALUES (1, 10), (2, 20), (3, 30), (4, 40), (5, 50); CREATE INDEX s_v ON s(v) USING HASH;")
	return e, h, dir
}

var cxSmallRows = [][]value.Value{
	{value.Int(1), value.Int(10)}, {value.Int(2), value.Int(20)}, {value.Int(3), value.Int(30)},
	{value.Int(4), value.Int(40)}, {value.Int(5), value.Int(50)},
}

// Notes: INSERT and DELETE cancelled at dml-appended change nothing.
func TestExecuteContextInsertDeleteCancelledAtAppended(t *testing.T) {
	for _, sql := range []string{
		"INSERT INTO s VALUES (6, 60), (7, 70);",
		"DELETE FROM s WHERE id >= 2;",
		"UPDATE s SET v = 99 WHERE id = 3;",
	} {
		t.Run(sql, func(t *testing.T) {
			e, h, dir := cxSmallDisk(t)
			ctx := h.arm(t, "dml-appended")
			r := cxOnlyResult(t, sql, e.ExecuteContext(ctx, sql, engine.Limits{}))
			if h.fired() != 1 {
				t.Fatalf("the hook cancelled %d times, want 1", h.fired())
			}
			cxWantCancelled(t, sql, r.Err, context.Canceled)
			if err := e.Stopped(); err != nil {
				t.Errorf("Stopped() = %v, want nil", err)
			}
			if n := cxWalCommitted(t, dir); n != 0 {
				t.Errorf("wal holds %d committed statements, want 0", n)
			}
			cxRowsEqual(t, "after", cxQuery(t, e, "SELECT id, v FROM s ORDER BY id;"), cxSmallRows)
			if n, _ := e.RowCount("s"); n != 5 {
				t.Errorf("RowCount(s) = %d, want 5", n)
			}
			for _, k := range []int64{60, 70, 99} {
				if rows, err := e.IndexLookup("s_v", value.Int(k)); err != nil || len(rows) != 0 {
					t.Errorf("IndexLookup(s_v, %d) = %d rows, %v; want 0", k, len(rows), err)
				}
			}
			for _, k := range []int64{10, 20, 30, 40, 50} {
				if rows, err := e.IndexLookup("s_v", value.Int(k)); err != nil || len(rows) != 1 {
					t.Errorf("IndexLookup(s_v, %d) = %d rows, %v; want 1", k, len(rows), err)
				}
			}
			cxMust(t, e, "INSERT INTO s VALUES (8, 80);")
			if n := cxCount(t, e, "SELECT id FROM s WHERE id = 8;"); n != 1 {
				t.Errorf("next INSERT: %d rows, want 1", n)
			}
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			e2 := cxDisk(t, dir, nil)
			cxRowsEqual(t, "after reopen", cxQuery(t, e2, "SELECT id, v FROM s WHERE id <= 5 ORDER BY id;"), cxSmallRows)
			if n, _ := e2.RowCount("s"); n != 6 {
				t.Errorf("after reopen: RowCount(s) = %d, want 6", n)
			}
		})
	}
}

// Notes (D-49): once COMMIT is logged, the statement completes.
func TestExecuteContextCancelledAfterCommitCompletes(t *testing.T) {
	e, h, dir := cxSmallDisk(t)
	ctx := h.arm(t, "dml-committed")
	r := cxOnlyResult(t, "UPDATE", e.ExecuteContext(ctx, "UPDATE s SET v = 99 WHERE id >= 4;", engine.Limits{}))
	if h.fired() != 1 {
		t.Fatalf("the hook cancelled %d times, want 1", h.fired())
	}
	if r.Err != nil || r.Count != 2 {
		t.Fatalf("UPDATE: Count %d, err %v; want 2, nil", r.Count, r.Err)
	}
	if err := e.Stopped(); err != nil {
		t.Errorf("Stopped() = %v, want nil", err)
	}
	want := [][]value.Value{
		{value.Int(1), value.Int(10)}, {value.Int(2), value.Int(20)}, {value.Int(3), value.Int(30)},
		{value.Int(4), value.Int(99)}, {value.Int(5), value.Int(99)},
	}
	cxRowsEqual(t, "after", cxQuery(t, e, "SELECT id, v FROM s ORDER BY id;"), want)
	if rows, err := e.IndexLookup("s_v", value.Int(99)); err != nil || len(rows) != 2 {
		t.Errorf("IndexLookup(s_v, 99) = %d rows, %v; want 2", len(rows), err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e2 := cxDisk(t, dir, nil)
	cxRowsEqual(t, "after reopen", cxQuery(t, e2, "SELECT id, v FROM s ORDER BY id;"), want)
}

// --- MaxRows -------------------------------------------------------------------

// cxCapEngine returns an engine with m(id), ids 1..1001 inserted in a
// scrambled order.
func cxCapEngine(t *testing.T) *engine.Engine {
	t.Helper()
	e := engine.New()
	t.Cleanup(func() { _ = e.Close() })
	cxMust(t, e, "CREATE TABLE m (id INTEGER);")
	ids := make([]int, 1001)
	for i := range ids {
		ids[i] = (i*389)%1001 + 1
	}
	cxInsertInts(t, e, "m", ids)
	return e
}

// Acceptance 5: MaxRows N against N−1, N and N+1 rows, for N = 1 and 1000;
// the kept rows are the first N in ORDER BY order.
func TestMaxRowsAtTheLimit(t *testing.T) {
	e := cxCapEngine(t)
	for _, n := range []int{1, 1000} {
		for _, k := range []int{n - 1, n, n + 1} {
			for _, dir := range []string{"DESC", "ASC"} {
				sql := fmt.Sprintf("SELECT id FROM m WHERE id <= %d ORDER BY id %s;", k, dir)
				what := fmt.Sprintf("MaxRows %d, %s", n, sql)
				r := cxOnlyResult(t, what, e.ExecuteContext(context.Background(), sql, engine.Limits{MaxRows: n}))
				if r.Err != nil {
					t.Fatalf("%s: %v", what, r.Err)
				}
				var want [][]value.Value
				for i := 0; i < min(k, n); i++ {
					id := i + 1
					if dir == "DESC" {
						id = k - i
					}
					want = append(want, []value.Value{value.Int(int64(id))})
				}
				cxRowsEqual(t, what, r.Rows, want)
				if r.Truncated != (k > n) {
					t.Errorf("%s: Truncated %v, want %v", what, r.Truncated, k > n)
				}
				if !slices.Equal(r.Columns, []string{"id"}) {
					t.Errorf("%s: Columns %v, want [id]", what, r.Columns)
				}
			}
		}
	}
}

// Acceptance 5: without ORDER BY the cap still holds; only counts are
// checked (D-45).
func TestMaxRowsWithoutOrderBy(t *testing.T) {
	e := cxCapEngine(t)
	cases := []struct {
		max       int
		wantRows  int
		truncated bool
	}{{1000, 1000, true}, {1001, 1001, false}, {1002, 1001, false}, {1, 1, true}}
	for _, c := range cases {
		r := cxOnlyResult(t, "no ORDER BY", e.ExecuteContext(context.Background(), "SELECT * FROM m;", engine.Limits{MaxRows: c.max}))
		if r.Err != nil {
			t.Fatal(r.Err)
		}
		if len(r.Rows) != c.wantRows || r.Truncated != c.truncated {
			t.Errorf("MaxRows %d: %d rows, Truncated %v; want %d, %v", c.max, len(r.Rows), r.Truncated, c.wantRows, c.truncated)
		}
		seen := map[int64]bool{}
		for _, row := range r.Rows {
			if seen[row[0].I] {
				t.Errorf("MaxRows %d: id %d twice", c.max, row[0].I)
			}
			seen[row[0].I] = true
		}
	}
}

// Acceptance 5: each SELECT of a script is capped and marked on its own.
func TestMaxRowsPerStatement(t *testing.T) {
	e := cxCapEngine(t)
	src := "SELECT id FROM m WHERE id <= 3 ORDER BY id; SELECT id FROM m WHERE id = 9; SELECT id FROM m WHERE id <= 5 ORDER BY id DESC; SELECT id FROM m WHERE id <= 2 ORDER BY id;"
	rs := e.ExecuteContext(context.Background(), src, engine.Limits{MaxRows: 2})
	if len(rs) != 4 {
		t.Fatalf("%d results, want 4", len(rs))
	}
	ints := func(xs ...int64) [][]value.Value {
		var out [][]value.Value
		for _, x := range xs {
			out = append(out, []value.Value{value.Int(x)})
		}
		return out
	}
	want := []struct {
		rows      [][]value.Value
		truncated bool
	}{{ints(1, 2), true}, {ints(9), false}, {ints(5, 4), true}, {ints(1, 2), false}}
	for i, w := range want {
		if rs[i].Err != nil {
			t.Fatalf("statement %d: %v", i+1, rs[i].Err)
		}
		cxRowsEqual(t, fmt.Sprintf("statement %d", i+1), rs[i].Rows, w.rows)
		if rs[i].Truncated != w.truncated {
			t.Errorf("statement %d: Truncated %v, want %v", i+1, rs[i].Truncated, w.truncated)
		}
	}
}

// Acceptance 5: the cap applies to a join's rows, after ORDER BY.
func TestMaxRowsOnJoin(t *testing.T) {
	e := cxPeopleEngine(t)
	sql := "SELECT people.name, pets.id FROM people JOIN pets ON people.id = pets.owner ORDER BY pets.id DESC;"
	r := cxOnlyResult(t, "join", e.ExecuteContext(context.Background(), sql, engine.Limits{MaxRows: 3}))
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	cxRowsEqual(t, "join", r.Rows, [][]value.Value{
		{value.Text("eve"), value.Int(50)}, {value.Text("dee"), value.Int(40)}, {value.Text("cy"), value.Int(30)},
	})
	if !r.Truncated {
		t.Error("join: Truncated false, want true")
	}
}

// Acceptance 6: MaxRows 0 means no cap.
func TestMaxRowsZeroMeansNoCap(t *testing.T) {
	e := engine.New()
	defer e.Close()
	cxMust(t, e, "CREATE TABLE f (id INTEGER);")
	cxInsertInts(t, e, "f", cxRange(0, 5000))
	r := cxOnlyResult(t, "MaxRows 0", e.ExecuteContext(context.Background(), "SELECT id FROM f;", engine.Limits{}))
	if r.Err != nil || len(r.Rows) != 5000 || r.Truncated {
		t.Errorf("MaxRows 0: %d rows, Truncated %v, err %v; want 5000, false, nil", len(r.Rows), r.Truncated, r.Err)
	}
	r = cxOnlyResult(t, "MaxRows 0 ordered", e.ExecuteContext(context.Background(), "SELECT id FROM f ORDER BY id DESC;", engine.Limits{MaxRows: 0}))
	if r.Err != nil || len(r.Rows) != 5000 || r.Truncated {
		t.Fatalf("MaxRows 0 ordered: %d rows, Truncated %v, err %v", len(r.Rows), r.Truncated, r.Err)
	}
	if !slices.Equal(r.Rows[0], []value.Value{value.Int(4999)}) || !slices.Equal(r.Rows[4999], []value.Value{value.Int(0)}) {
		t.Errorf("MaxRows 0 ordered: first %v, last %v; want 4999, 0", r.Rows[0], r.Rows[4999])
	}
}

// Acceptance 6: a negative MaxRows returns exactly one Result with a
// *dberr.ExecError and runs nothing, checked before anything else.
func TestMaxRowsNegativeRunsNothing(t *testing.T) {
	cases := []struct {
		name string
		ctx  context.Context
		max  int
		src  string
	}{
		{"-1", context.Background(), -1, "INSERT INTO m VALUES (5000); SELECT id FROM m WHERE id = 1;"},
		{"MinInt", context.Background(), math.MinInt, "INSERT INTO m VALUES (5000);"},
		{"SELECT first", context.Background(), -1, "SELECT id FROM m WHERE id = 1; INSERT INTO m VALUES (5000);"},
		{"parse error", context.Background(), -1, "SELEC x; INSERT INTO m VALUES (5000);"},
		{"bind error", context.Background(), -1, "SELECT * FROM missing; INSERT INTO m VALUES (5000);"},
		{"empty script", context.Background(), -1, ""},
		{"cancelled ctx", cxCancelledCtx(), -1, "INSERT INTO m VALUES (5000); SELECT id FROM m;"},
		{"DDL", context.Background(), -2, "CREATE TABLE u (a INTEGER); INSERT INTO m VALUES (5000);"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := cxCapEngine(t)
			rs := e.ExecuteContext(c.ctx, c.src, engine.Limits{MaxRows: c.max})
			r := cxOnlyResult(t, c.name, rs)
			var ee *dberr.ExecError
			if !errors.As(r.Err, &ee) {
				t.Errorf("%s: err %v (%T), want a *dberr.ExecError", c.name, r.Err, r.Err)
			}
			cxNotCancelled(t, c.name, r.Err)
			if len(r.Rows) != 0 || r.Truncated {
				t.Errorf("%s: %d rows, Truncated %v; want none", c.name, len(r.Rows), r.Truncated)
			}
			if n := cxCount(t, e, "SELECT id FROM m WHERE id = 5000;"); n != 0 {
				t.Errorf("%s: the INSERT ran", c.name)
			}
			if n, _ := e.RowCount("m"); n != 1001 {
				t.Errorf("%s: RowCount(m) = %d, want 1001", c.name, n)
			}
			var be *dberr.BindError
			if _, err := e.Table("u"); !errors.As(err, &be) {
				t.Errorf("%s: CREATE TABLE ran", c.name)
			}
		})
	}
}

// Acceptance 6: a negative MaxRows on a Closed engine is still one Result
// with a *dberr.ExecError.
func TestMaxRowsNegativeOnClosedEngine(t *testing.T) {
	e := engine.New()
	_ = e.Close()
	r := cxOnlyResult(t, "closed", e.ExecuteContext(context.Background(), "SELECT * FROM t; SELECT * FROM t;", engine.Limits{MaxRows: -1}))
	var ee *dberr.ExecError
	if !errors.As(r.Err, &ee) {
		t.Errorf("err %v, want a *dberr.ExecError", r.Err)
	}
}

// Acceptance 7: MaxRows doesn't change `.plan`, INSERT, UPDATE, DELETE, or
// a SELECT returning fewer rows than the cap.
func TestMaxRowsLeavesOtherStatementsAlone(t *testing.T) {
	plan := ".plan SELECT people.name, pets.id FROM people JOIN pets ON people.id = pets.owner WHERE people.name <> 'x';"
	ref := cxPeopleEngine(t)
	want := cxOnlyResult(t, "plan", ref.Execute(plan))
	if want.Err != nil || len(want.Plan) < 2 {
		t.Fatalf("precondition: plan %q, err %v; want 2 lines or more", want.Plan, want.Err)
	}
	e := cxPeopleEngine(t)
	got := cxOnlyResult(t, "plan", e.ExecuteContext(context.Background(), plan, engine.Limits{MaxRows: 1}))
	cxSameResults(t, "plan", []engine.Result{got}, []engine.Result{want})

	src := "INSERT INTO people VALUES (6, 'fay'), (7, 'gus'), (8, 'hal');\n" +
		"UPDATE people SET name = 'up' WHERE id >= 6;\n" +
		"SELECT id FROM people WHERE id >= 6 ORDER BY id;\n" +
		"DELETE FROM people WHERE id >= 6;\n" +
		"SELECT id FROM people WHERE id >= 6;"
	wantRs := ref.Execute(src)
	gotRs := e.ExecuteContext(context.Background(), src, engine.Limits{MaxRows: 1})
	// The SELECT of 3 rows is capped; compare it apart.
	if len(gotRs) != 5 || len(wantRs) != 5 {
		t.Fatalf("%d results (Execute: %d), want 5", len(gotRs), len(wantRs))
	}
	for _, i := range []int{0, 1, 3, 4} {
		cxSameResults(t, "MaxRows 1", gotRs[i:i+1], wantRs[i:i+1])
		if wantRs[i].Err != nil {
			t.Fatalf("precondition: statement %d: %v", i+1, wantRs[i].Err)
		}
	}
	for i, n := range map[int]int{0: 3, 1: 3, 3: 3} {
		if gotRs[i].Count != n {
			t.Errorf("statement %d: Count %d, want %d", i+1, gotRs[i].Count, n)
		}
	}
	cxRowsEqual(t, "capped SELECT", gotRs[2].Rows, [][]value.Value{{value.Int(6)}})
	if !gotRs[2].Truncated {
		t.Error("capped SELECT: Truncated false, want true")
	}

	// A SELECT returning 3 rows with MaxRows 5.
	three := "SELECT id, name FROM people WHERE id <= 3 ORDER BY id;"
	cxSameResults(t, "3 rows, MaxRows 5",
		e.ExecuteContext(context.Background(), three, engine.Limits{MaxRows: 5}),
		ref.Execute(three))
	cxSameResults(t, "3 rows, MaxRows 3",
		e.ExecuteContext(context.Background(), three, engine.Limits{MaxRows: 3}),
		ref.Execute(three))
}

// --- Tables and Indexes -----------------------------------------------------------

// Acceptance 8: Tables returns every table, sorted by lowercase name, with
// its columns.
func TestTablesSortedWithColumns(t *testing.T) {
	e := engine.New()
	defer e.Close()
	cxMust(t, e, "CREATE TABLE b (x INTEGER, y TEXT); CREATE TABLE A (flag BOOLEAN); CREATE TABLE c (n TEXT, m INTEGER, k BOOLEAN);")
	got, err := e.Tables()
	if err != nil {
		t.Fatalf("Tables: %v", err)
	}
	want := []catalog.Table{
		{Name: "a", Columns: []catalog.Column{{Name: "flag", Type: value.KindBool}}},
		{Name: "b", Columns: []catalog.Column{{Name: "x", Type: value.KindInt}, {Name: "y", Type: value.KindText}}},
		{Name: "c", Columns: []catalog.Column{{Name: "n", Type: value.KindText}, {Name: "m", Type: value.KindInt}, {Name: "k", Type: value.KindBool}}},
	}
	cxWantTables(t, "b, A, c", got, want)
}

func cxWantTables(t *testing.T, what string, got, want []catalog.Table) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: Tables gave %d tables %v, want %d", what, len(got), got, len(want))
	}
	for i := range got {
		if got[i].Name != want[i].Name || !slices.Equal(got[i].Columns, want[i].Columns) {
			t.Errorf("%s: table %d = %+v, want %+v", what, i, got[i], want[i])
		}
	}
}

// Acceptance 8: an empty engine gives an empty slice and nil.
func TestTablesEmptyEngine(t *testing.T) {
	e := engine.New()
	defer e.Close()
	got, err := e.Tables()
	if err != nil {
		t.Fatalf("Tables: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("Tables = %#v, want an empty, non-nil slice", got)
	}
}

// Acceptance 8: Tables follows creates, drops and ALTER; mixed-case names
// sort as lowercase.
func TestTablesFollowsCatalog(t *testing.T) {
	e := engine.New()
	defer e.Close()
	cxMust(t, e, "CREATE TABLE Zeta (a INTEGER); CREATE TABLE alpha (a INTEGER); CREATE TABLE Beta (a INTEGER); CREATE TABLE gone (a INTEGER); CREATE TABLE B (a INTEGER);")
	cxMust(t, e, "DROP TABLE gone; ALTER TABLE alpha ADD COLUMN z TEXT;")
	got, err := e.Tables()
	if err != nil {
		t.Fatal(err)
	}
	one := []catalog.Column{{Name: "a", Type: value.KindInt}}
	cxWantTables(t, "after DROP and ALTER", got, []catalog.Table{
		{Name: "alpha", Columns: []catalog.Column{{Name: "a", Type: value.KindInt}, {Name: "z", Type: value.KindText}}},
		{Name: "b", Columns: one},
		{Name: "beta", Columns: one},
		{Name: "zeta", Columns: one},
	})
	cxMust(t, e, "DROP TABLE alpha; DROP TABLE b; DROP TABLE beta; DROP TABLE zeta;")
	got, err = e.Tables()
	if err != nil || got == nil || len(got) != 0 {
		t.Errorf("after dropping all: Tables = %#v, %v; want an empty, non-nil slice", got, err)
	}
}

// Acceptance 8: Tables on a disk engine reopened.
func TestTablesAfterReopen(t *testing.T) {
	dir := t.TempDir()
	e := cxDisk(t, dir, nil)
	cxMust(t, e, "CREATE TABLE q (a INTEGER); CREATE TABLE p (b TEXT);")
	_ = e.Close()
	e2 := cxDisk(t, dir, nil)
	got, err := e2.Tables()
	if err != nil {
		t.Fatal(err)
	}
	cxWantTables(t, "reopened", got, []catalog.Table{
		{Name: "p", Columns: []catalog.Column{{Name: "b", Type: value.KindText}}},
		{Name: "q", Columns: []catalog.Column{{Name: "a", Type: value.KindInt}}},
	})
}

// Acceptance 9: Indexes returns a table's indexes sorted by name, with
// their methods; only that table's.
func TestIndexesSortedByName(t *testing.T) {
	e := engine.New()
	defer e.Close()
	cxMust(t, e, `CREATE TABLE t (id INTEGER, name TEXT); CREATE TABLE other (id INTEGER);
CREATE INDEX zz_h ON t(id) USING HASH;
CREATE INDEX aa_b ON t(name) USING BTREE;
CREATE INDEX other_i ON other(id) USING BTREE;
CREATE INDEX MM_H ON t(name) USING HASH;`)
	got, err := e.Indexes("t")
	if err != nil {
		t.Fatalf("Indexes(t): %v", err)
	}
	want := []catalog.Index{
		{Name: "aa_b", Table: "t", Column: "name", Method: catalog.IndexBTree},
		{Name: "mm_h", Table: "t", Column: "name", Method: catalog.IndexHash},
		{Name: "zz_h", Table: "t", Column: "id", Method: catalog.IndexHash},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Indexes(t) = %+v, want %+v", got, want)
	}
	got, err = e.Indexes("other")
	if err != nil || !slices.Equal(got, []catalog.Index{{Name: "other_i", Table: "other", Column: "id", Method: catalog.IndexBTree}}) {
		t.Errorf("Indexes(other) = %+v, %v", got, err)
	}
}

// Acceptance 9: a table without indexes gives an empty slice; a missing
// table a *dberr.BindError, as Table gives.
func TestIndexesNoneAndMissing(t *testing.T) {
	e := engine.New()
	defer e.Close()
	cxMust(t, e, "CREATE TABLE plain (a INTEGER); CREATE TABLE idx (a INTEGER); CREATE INDEX idx_a ON idx(a) USING HASH;")
	got, err := e.Indexes("plain")
	if err != nil {
		t.Fatalf("Indexes(plain): %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("Indexes(plain) = %#v, want an empty, non-nil slice", got)
	}
	for _, name := range []string{"missing", "idx_a"} {
		got, err := e.Indexes(name)
		var be *dberr.BindError
		if !errors.As(err, &be) {
			t.Errorf("Indexes(%s) err = %v (%T), want a *dberr.BindError", name, err, err)
		}
		_, terr := e.Table(name)
		cxSameErr(t, "Indexes("+name+") vs Table", err, terr)
		if len(got) != 0 {
			t.Errorf("Indexes(%s) = %v with the error, want none", name, got)
		}
	}
	// A dropped table's indexes are gone with it.
	cxMust(t, e, "DROP TABLE idx; CREATE TABLE idx (a INTEGER);")
	got, err = e.Indexes("idx")
	if err != nil || len(got) != 0 {
		t.Errorf("Indexes(idx) after recreate = %v, %v; want none", got, err)
	}
}

// Acceptance 10: on a Closed engine Tables and Indexes return `exec error:
// engine closed`.
func TestTablesIndexesClosedEngine(t *testing.T) {
	e := engine.New()
	cxMust(t, e, "CREATE TABLE t (a INTEGER); CREATE INDEX t_a ON t(a) USING HASH;")
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tables(); err == nil || err.Error() != cxClosedText {
		t.Errorf("Tables on a Closed engine: err %v, want %q", err, cxClosedText)
	}
	for _, name := range []string{"t", "missing"} {
		_, err := e.Indexes(name)
		var ee *dberr.ExecError
		if !errors.As(err, &ee) || err.Error() != cxClosedText {
			t.Errorf("Indexes(%s) on a Closed engine: err %v, want %q", name, err, cxClosedText)
		}
	}
}

// Notes: on a stopped engine Tables and Indexes return the stopped error, as
// Table does.
func TestTablesIndexesStoppedEngine(t *testing.T) {
	stop := false
	var mu sync.Mutex
	e := cxDisk(t, t.TempDir(), func(point string) error {
		mu.Lock()
		defer mu.Unlock()
		if stop {
			return errors.New("injected")
		}
		return nil
	})
	cxMust(t, e, "CREATE TABLE t (a INTEGER); CREATE INDEX t_a ON t(a) USING HASH;")
	mu.Lock()
	stop = true
	mu.Unlock()
	_ = e.Execute("INSERT INTO t VALUES (1);")
	if e.Stopped() == nil {
		t.Fatal("precondition: engine not stopped")
	}
	_, want := e.Table("t")
	if want == nil {
		t.Fatal("precondition: Table succeeded on a stopped engine")
	}
	_, err := e.Tables()
	cxSameErr(t, "Tables", err, want)
	_, err = e.Indexes("t")
	cxSameErr(t, "Indexes", err, want)
}

// D-41: Tables and Indexes are safe alongside statements in other
// goroutines (run with -race).
func TestTablesIndexesConcurrentWithStatements(t *testing.T) {
	e := engine.New()
	defer e.Close()
	cxMust(t, e, "CREATE TABLE t (a INTEGER); CREATE INDEX t_a ON t(a) USING HASH;")
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			e.ExecuteContext(context.Background(), fmt.Sprintf("CREATE TABLE x%d (a INTEGER); CREATE INDEX x%d_a ON x%d(a) USING BTREE; DROP TABLE x%d;", i, i, i, i), engine.Limits{})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			ts, err := e.Tables()
			if err != nil || len(ts) == 0 || len(ts) > 2 {
				t.Errorf("Tables during DDL: %d tables, %v", len(ts), err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			ix, err := e.Indexes("t")
			if err != nil || len(ix) != 1 {
				t.Errorf("Indexes(t) during DDL: %v, %v", ix, err)
				return
			}
		}
	}()
	wg.Wait()
}
