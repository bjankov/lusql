package engine_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// Step 70: a directory lock on Open, released by Close, a stop or the
// process's death (D-47, D-46, D-29). Cross-process behaviour is tested in
// cmd/lusql; here two engines in one process stand for two holders, which
// flock keeps apart since each Open opens the directory itself.

// --- helpers ----------------------------------------------------------------

// lkLockedMsg is the text of the error a refused Open of dir returns.
func lkLockedMsg(dir string) string {
	return "exec error: database is locked: " + dir
}

// lkWantLocked checks that err is a *dberr.ExecError with the locked text
// for dir, and that Open returned no engine.
func lkWantLocked(t *testing.T, what, dir string, e *engine.Engine, err error) {
	t.Helper()
	if err == nil {
		_ = e.Close()
		t.Fatalf("%s: Open(%q) succeeded, want `database is locked`", what, dir)
	}
	var ee *dberr.ExecError
	if !errors.As(err, &ee) {
		t.Fatalf("%s: err = %v (%T), want a *dberr.ExecError", what, err, err)
	}
	if err.Error() != lkLockedMsg(dir) {
		t.Fatalf("%s: err = %q, want %q", what, err.Error(), lkLockedMsg(dir))
	}
}

// lkRefused opens dir, which another engine holds, and checks the refusal.
func lkRefused(t *testing.T, what, dir string) {
	t.Helper()
	e, err := engine.Open(dir, engine.Options{})
	lkWantLocked(t, what, dir, e, err)
}

// lkSetup opens a new directory, runs stmts on it and closes it.
func lkSetup(t *testing.T, stmts ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	e := dkOpen(t, dir, 8)
	for _, s := range stmts {
		dkOK(t, e, s)
	}
	dkClose(t, e)
	return dir
}

// lkWantRows runs a SELECT that returns one INTEGER column and checks its
// rows, in the order returned (the query must fix the order).
func lkWantRows(t *testing.T, what string, e *engine.Engine, sql string, want ...int64) {
	t.Helper()
	r := dkOK(t, e, sql)
	if len(r.Rows) != len(want) {
		t.Fatalf("%s: %q gave %d rows %v, want %v", what, sql, len(r.Rows), r.Rows, want)
	}
	for i, w := range want {
		if got, wantRow := fmt.Sprint(r.Rows[i]), fmt.Sprint([]value.Value{value.Int(w)}); got != wantRow {
			t.Fatalf("%s: %q row %d = %v, want [%d]", what, sql, i, r.Rows[i], w)
		}
	}
}

// lkWriteFile writes a file into dir.
func lkWriteFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// lkSetupStmts make a directory with a table, rows and an index.
var lkSetupStmts = []string{
	"CREATE TABLE t (a INTEGER, s TEXT);",
	"CREATE INDEX t_a ON t(a) USING BTREE;",
	"INSERT INTO t VALUES (1, 'one'), (2, 'two');",
	"CREATE TABLE w (a INTEGER);",
}

// --- acceptance 1: a second Open in the same process is refused, changing nothing

// TestLockSecondOpenRefused: while e holds dir, Open of dir returns the
// locked ExecError and leaves every file as it was, including a stale
// `catalog.tmp` and an orphan `.heap` file that an Open which got past the
// lock would delete (startup cleanup comes after the lock).
func TestLockSecondOpenRefused(t *testing.T) {
	dir := lkSetup(t, lkSetupStmts...)
	e := dkOpen(t, dir, 8)
	defer e.Close()
	dkOK(t, e, "INSERT INTO t VALUES (3, 'three');")

	stale := make([]byte, 300)
	for i := range stale {
		stale[i] = 0xFF
	}
	lkWriteFile(t, dir, "catalog.tmp", stale)
	lkWriteFile(t, dir, "zz_orphan.heap", stale[:100])
	before := crFileBytes(t, dir)
	if !dkFiles(t, dir)["catalog.tmp"] || !dkFiles(t, dir)["zz_orphan.heap"] {
		t.Fatal("setup: stale files missing")
	}

	for _, frames := range []int{0, 8, 64} {
		got, err := engine.Open(dir, engine.Options{PoolFrames: frames})
		lkWantLocked(t, fmt.Sprintf("second Open, %d frames", frames), dir, got, err)
		crSameBytes(t, fmt.Sprintf("after the refused Open (%d frames)", frames), crFileBytes(t, dir), before)
	}
}

// TestLockSecondOpenRefusedNewDir: Open creates a missing directory, then
// locks it; a second Open of it is refused and creates nothing in it.
func TestLockSecondOpenRefusedNewDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	e := dkOpen(t, dir, 8)
	defer e.Close()
	before := crFileBytes(t, dir)
	lkRefused(t, "Open of a directory the first Open created", dir)
	crSameBytes(t, "after the refused Open", crFileBytes(t, dir), before)
}

// TestLockSameDirOtherPath: the lock is on the directory itself, so Open
// through a symlink to a held directory is refused as well; the error names
// the path Open was given.
func TestLockSameDirOtherPath(t *testing.T) {
	dir := lkSetup(t, lkSetupStmts...)
	e := dkOpen(t, dir, 8)
	defer e.Close()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	before := crFileBytes(t, dir)
	lkRefused(t, "Open through a symlink", link)
	crSameBytes(t, "after the refused Open", crFileBytes(t, dir), before)
}

// TestLockConcurrentOpensOneWins: Opens of one directory racing each other:
// each winner holds its engine until all have returned, so exactly one
// succeeds and every other gets the locked error (Open never waits).
func TestLockConcurrentOpensOneWins(t *testing.T) {
	dir := lkSetup(t, lkSetupStmts...)
	const n = 8
	var wg sync.WaitGroup
	engines := make([]*engine.Engine, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			engines[i], errs[i] = engine.Open(dir, engine.Options{PoolFrames: 8})
		}()
	}
	close(start)
	wg.Wait()
	won := 0
	for i := range n {
		if errs[i] == nil {
			won++
			defer engines[i].Close()
			continue
		}
		lkWantLocked(t, fmt.Sprintf("racing Open %d", i), dir, engines[i], errs[i])
	}
	if won != 1 {
		t.Fatalf("%d of %d racing Opens succeeded, want exactly 1", won, n)
	}
}

// --- acceptance 2: Close releases the lock ------------------------------------

// TestLockReleasedByClose: after Close, Open succeeds and sees the data; the
// new engine holds the lock in turn; Close twice is still fine.
func TestLockReleasedByClose(t *testing.T) {
	dir := lkSetup(t, lkSetupStmts...)
	e1 := dkOpen(t, dir, 8)
	dkOK(t, e1, "INSERT INTO w VALUES (10);")
	lkRefused(t, "Open while e1 holds", dir)
	dkClose(t, e1)
	dkClose(t, e1)

	e2 := dkOpen(t, dir, 8)
	lkWantRows(t, "e2", e2, "SELECT a FROM w;", 10)
	lkRefused(t, "Open while e2 holds", dir)
	// The second Close of e1, after e2 opened, must not touch e2's lock.
	dkClose(t, e1)
	lkRefused(t, "Open while e2 holds, after e1's extra Close", dir)
	dkClose(t, e2)

	e3 := dkOpen(t, dir, 8)
	lkWantRows(t, "e3", e3, "SELECT a FROM w;", 10)
	dkClose(t, e3)
}

// TestLockReleasedByFailedOpen: an Open that fails for another reason (a
// pool too small, a directory without a catalog that holds a heap file)
// leaves no lock behind (unspecified item 2: released either way).
func TestLockReleasedByFailedOpen(t *testing.T) {
	dir := lkSetup(t, lkSetupStmts...)
	if e, err := engine.Open(dir, engine.Options{PoolFrames: 7}); err == nil {
		_ = e.Close()
		t.Fatal("Open with 7 frames succeeded")
	}
	e := dkOpen(t, dir, 8)
	dkClose(t, e)

	bad := filepath.Join(t.TempDir(), "bad")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	lkWriteFile(t, bad, "t.heap", make([]byte, 4096))
	_, err := engine.Open(bad, engine.Options{})
	dkWantExecErr(t, "Open without a catalog", err)
	if err.Error() == lkLockedMsg(bad) {
		t.Fatalf("Open without a catalog: %q, want the missing catalog error", err)
	}
	if err := os.Remove(filepath.Join(bad, "t.heap")); err != nil {
		t.Fatal(err)
	}
	e = dkOpen(t, bad, 8)
	dkClose(t, e)
}

// --- acceptance 3: a stop at any crash point releases the lock ----------------

// lkStopHook returns its error at the first call with its point.
type lkStopHook struct {
	mu    sync.Mutex
	point string
	err   error
	fired bool
}

func (h *lkStopHook) fn(point string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if point == h.point && !h.fired {
		h.fired = true
		return h.err
	}
	return nil
}

// TestLockReleasedByStop: for each crash point, an engine stopped there no
// longer holds dir: Open succeeds while it is unclosed, and the new engine
// holds the lock. The stopped engine's Close returns nil and leaves the new
// engine's lock and files alone.
func TestLockReleasedByStop(t *testing.T) {
	cases := []struct{ point, sql string }{
		{ptAppended, "INSERT INTO t VALUES (7, 'seven');"},
		{ptCommitted, "INSERT INTO t VALUES (7, 'seven');"},
		{ptApplied, "INSERT INTO t VALUES (7, 'seven');"},
		{ptFlushed, "INSERT INTO t VALUES (7, 'seven');"},
		{ptTruncated, "INSERT INTO t VALUES (7, 'seven');"},
		{ptFileCreated, "CREATE TABLE u (a INTEGER);"},
		{ptCatWritten, "CREATE TABLE u (a INTEGER);"},
		{ptCatRenamed, "CREATE TABLE u (a INTEGER);"},
		{ptCatSynced, "CREATE TABLE u (a INTEGER);"},
		{ptFileDropped, "DROP TABLE t;"},
	}
	for _, c := range cases {
		t.Run(c.point, func(t *testing.T) {
			dir := lkSetup(t, lkSetupStmts...)
			h := &lkStopHook{point: c.point, err: errors.New("lock test: stop at " + c.point)}
			e1, err := engine.Open(dir, engine.Options{PoolFrames: 8, Hook: h.fn})
			if err != nil {
				t.Fatalf("Open with a hook: %v", err)
			}
			crAbandon(t, e1)
			r := dkExec(t, e1, c.sql)
			if !h.fired {
				t.Fatalf("%q never reached %s", c.sql, c.point)
			}
			crWantStopErr(t, c.sql, r.Err, h.err)
			if e1.Stopped() == nil {
				t.Fatal("Stopped = nil after a hook stop")
			}

			e2, err := engine.Open(dir, engine.Options{PoolFrames: 8})
			if err != nil {
				t.Fatalf("Open while the engine stopped at %s is unclosed: %v", c.point, err)
			}
			defer e2.Close()
			lkRefused(t, "Open while e2 holds", dir)

			if err := e1.Close(); err != nil {
				t.Fatalf("Close of the engine stopped at %s = %v, want nil", c.point, err)
			}
			if err := e1.Close(); err != nil {
				t.Fatalf("second Close of the stopped engine = %v, want nil", err)
			}
			lkRefused(t, "Open while e2 holds, after the stopped engine's Close", dir)

			dkOK(t, e2, "INSERT INTO w VALUES (5);")
			lkWantRows(t, "e2 after the stopped engine's Close", e2, "SELECT a FROM w;", 5)
			dkClose(t, e2)

			e3 := dkOpen(t, dir, 8)
			lkWantRows(t, "reopened after e2", e3, "SELECT a FROM w;", 5)
			dkClose(t, e3)
		})
	}
}

// --- acceptance 4: an Open from the hook at dml-committed is refused ----------

// TestLockOpenFromHookAtCommitted: at dml-committed the wal holds a committed
// statement that an Open getting past the lock would replay and truncate.
// The refused Open must leave wal (and every other file) byte-identical, and
// the statement must then complete normally.
func TestLockOpenFromHookAtCommitted(t *testing.T) {
	dir := lkSetup(t, lkSetupStmts...)
	type seen struct {
		called    bool
		openErr   error
		opened    *engine.Engine
		before    map[string][]byte
		after     map[string][]byte
		committed bool
	}
	var s seen
	hook := func(point string) error {
		if point != ptCommitted || s.called {
			return nil
		}
		s.called = true
		s.before = crFileBytes(t, dir)
		s.opened, s.openErr = engine.Open(dir, engine.Options{PoolFrames: 8})
		s.after = crFileBytes(t, dir)
		l := crWalCopy(t, dir)
		_, err := l.Committed()
		s.committed = err == nil
		return nil
	}
	e, err := engine.Open(dir, engine.Options{PoolFrames: 8, Hook: hook})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer e.Close()

	r := dkExec(t, e, "INSERT INTO w VALUES (41), (42);")
	if !s.called {
		t.Fatal("the hook never saw dml-committed")
	}
	lkWantLocked(t, "Open from the hook at dml-committed", dir, s.opened, s.openErr)
	if !s.committed {
		t.Fatal("the wal held no committed statement at dml-committed")
	}
	crSameBytes(t, "files around the refused Open", s.after, s.before)

	if r.Err != nil || r.Count != 2 {
		t.Fatalf("INSERT after the refused Open: count %d err %v, want 2 rows and no error", r.Count, r.Err)
	}
	if err := e.Stopped(); err != nil {
		t.Fatalf("Stopped = %v, want nil", err)
	}
	crWantIdleWal(t, "wal after the statement", dir)
	lkWantRows(t, "holder", e, "SELECT a FROM w ORDER BY a;", 41, 42)
	dkClose(t, e)

	e2 := dkOpen(t, dir, 8)
	lkWantRows(t, "reopened", e2, "SELECT a FROM w ORDER BY a;", 41, 42)
	dkClose(t, e2)
}

// --- acceptance 5: the holder keeps working after a refusal --------------------

func TestLockHolderKeepsWorking(t *testing.T) {
	dir := lkSetup(t, lkSetupStmts...)
	e := dkOpen(t, dir, 8)
	lkRefused(t, "second Open", dir)
	lkRefused(t, "third Open", dir)

	if r := dkOK(t, e, "INSERT INTO w VALUES (8), (9);"); r.Count != 2 {
		t.Fatalf("INSERT count %d, want 2", r.Count)
	}
	lkWantRows(t, "holder", e, "SELECT a FROM w ORDER BY a;", 8, 9)
	lkWantRows(t, "holder, index", e, "SELECT a FROM t WHERE a = 2;", 2)
	if err := e.Stopped(); err != nil {
		t.Fatalf("Stopped = %v, want nil", err)
	}
	// Still the holder after its own statements.
	lkRefused(t, "Open after the holder's statements", dir)
	dkClose(t, e)

	e2 := dkOpen(t, dir, 8)
	lkWantRows(t, "reopened", e2, "SELECT a FROM w ORDER BY a;", 8, 9)
	dkClose(t, e2)
}

// --- acceptance 8: New engines and different directories are never refused ----

// TestLockDifferentDirsAndNew: engine.New engines and Opens of different
// directories (one of them nested in another) run at once; all succeed.
func TestLockDifferentDirsAndNew(t *testing.T) {
	root := t.TempDir()
	dirs := []string{
		filepath.Join(root, "a"),
		filepath.Join(root, "b"),
		filepath.Join(root, "a", "nested"),
		filepath.Join(root, "c"),
	}
	// The parent is open before the nested directory is created in it.
	parent := dkOpen(t, dirs[0], 8)
	defer parent.Close()

	var wg sync.WaitGroup
	errs := make([]error, len(dirs)-1+3)
	for i, dir := range dirs[1:] {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = lkWorkOn(dir, true)
		}()
	}
	for j := range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[len(dirs)-1+j] = lkWorkOn("", false)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("worker %d: %v", i, err)
		}
	}
	dkOK(t, parent, "CREATE TABLE p (a INTEGER);")
	dkOK(t, parent, "INSERT INTO p VALUES (1);")
	lkWantRows(t, "parent", parent, "SELECT a FROM p;", 1)
}

// lkWorkOn opens dir (or makes an engine.New), keeps it open while a
// second engine on its own directory (or another New) runs, and checks
// statements succeed on both. It returns the first problem.
func lkWorkOn(dir string, disk bool) error {
	open := func(d string) (*engine.Engine, error) {
		if !disk {
			return engine.New(), nil
		}
		return engine.Open(d, engine.Options{PoolFrames: 8})
	}
	e1, err := open(dir)
	if err != nil {
		return fmt.Errorf("Open(%q): %w", dir, err)
	}
	defer e1.Close()
	e2, err := open(dir + "-second")
	if err != nil {
		return fmt.Errorf("Open(%q): %w", dir+"-second", err)
	}
	defer e2.Close()
	for _, e := range []*engine.Engine{e1, e2} {
		for _, sql := range []string{"CREATE TABLE x (a INTEGER);", "INSERT INTO x VALUES (1), (2);", "SELECT a FROM x WHERE a = 2;"} {
			rs := e.Execute(sql)
			if len(rs) != 1 || rs[0].Err != nil {
				return fmt.Errorf("%s on %q: %v", sql, dir, rs)
			}
		}
	}
	return nil
}
