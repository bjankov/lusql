package main_test

import (
	"io"
	"path/filepath"
	"strings"
	"testing"

	"lusql/internal/engine"
)

// Step 70: the directory lock seen from two lusql processes (D-47). The
// second process gets the lock error through engine.Open and reports it as
// every other Open error (Step 68): exit 1, one stderr line `lusql: <error>`.

// lockedStderr is what a refused `lusql -data dir` prints.
func lockedStderr(dir string) string {
	return "lusql: exec error: database is locked: " + dir + "\n"
}

// wantLocked checks a run refused by the lock: exit 1 (non-zero), the lock
// error on stderr, no statement run.
func wantLocked(t *testing.T, how, dir string, r result) {
	t.Helper()
	if r.code == 0 {
		t.Fatalf("%s: exit 0, want a non-zero exit (stdout %q)", how, r.stdout)
	}
	if !strings.Contains(r.stderr, "database is locked") {
		t.Fatalf("%s: stderr %q lacks `database is locked`", how, r.stderr)
	}
	if r.stderr != lockedStderr(dir) {
		t.Errorf("%s: stderr %q, want %q", how, r.stderr, lockedStderr(dir))
	}
	if r.code != 1 {
		t.Errorf("%s: exit code %d, want 1 as for other Open errors", how, r.code)
	}
	if r.stdout != "" {
		t.Errorf("%s: stdout %q, want empty: no statement may run", how, r.stdout)
	}
}

// openHolder starts `lusql -data dir -i` and has it answer one statement, so
// it has opened dir.
func openHolder(t *testing.T, dir string, ref *engine.Engine, first string) *liveProc {
	t.Helper()
	p := startREPL(t, "-data", dir, "-i")
	p.expect(t, "lusql> ")
	want := refOutput(t, ref, first)
	p.write(t, first+"\n")
	p.expect(t, want+"lusql> ")
	return p
}

// Acceptance 6: while one `lusql -data dir` has dir open, a second one exits
// non-zero with `database is locked`, whether its SQL comes piped, from a
// file or as a REPL; the first goes on answering and ends normally, and its
// rows persist.
func TestMainDataLockedSecondProcess(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	ref := engine.New()
	p := openHolder(t, dir, ref, "CREATE TABLE t (a INTEGER);")

	wantLocked(t, "piped second process", dir, lusql(t, nil, "INSERT INTO t VALUES (99);\nSELECT * FROM t;\n", "-data", dir))
	path := writeFile(t, "second.sql", "INSERT INTO t VALUES (98);\n")
	wantLocked(t, "second process with a file", dir, lusql(t, nil, "", "-data", dir, path))
	wantLocked(t, "second process with -i", dir, lusql(t, nil, "INSERT INTO t VALUES (97);\n", "-data", dir, "-i"))

	for _, line := range []string{"INSERT INTO t VALUES (1), (2);", "SELECT * FROM t ORDER BY a;"} {
		want := refOutput(t, ref, line)
		p.write(t, line+"\n")
		p.expect(t, want+"lusql> ")
	}
	if err := p.in.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(p.out); err != nil {
		t.Fatal(err)
	}
	err := p.cmd.Wait()
	p.done = true
	if err != nil {
		t.Fatalf("first lusql ended with %v (stderr %q), want exit 0", err, p.stderr.String())
	}
	if p.stderr.Len() != 0 {
		t.Fatalf("first lusql stderr %q, want empty", p.stderr.String())
	}
	wantRun(t, "after the first ended", lusql(t, nil, "SELECT * FROM t ORDER BY a;\n", "-data", dir), "a\n-\n1\n2\n(2 rows)\n")
}

// Acceptance 7: a SIGKILLed holder leaves no lock: a new `lusql -data dir`
// started right after the kill opens dir without waiting or retrying.
func TestMainDataLockFreedByKill(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	ref := engine.New()
	p := openHolder(t, dir, ref, "CREATE TABLE t (a INTEGER);")
	want := refOutput(t, ref, "INSERT INTO t VALUES (5);")
	p.write(t, "INSERT INTO t VALUES (5);\n")
	p.expect(t, want+"lusql> ")
	// The lock is held before the kill...
	wantLocked(t, "before the kill", dir, lusql(t, nil, "SELECT * FROM t;\n", "-data", dir))
	p.kill(t)
	// ...and gone at once after it.
	wantRun(t, "right after the kill", lusql(t, nil, "SELECT * FROM t;\n", "-data", dir), "a\n-\n5\n(1 row)\n")

	// The new process took and released it in turn: a REPL can hold it again.
	p2 := openHolder(t, dir, ref, "SELECT * FROM t;")
	wantLocked(t, "while the second holder runs", dir, lusql(t, nil, "SELECT * FROM t;\n", "-data", dir))
	p2.kill(t)
	wantRun(t, "after the second kill", lusql(t, nil, "SELECT * FROM t;\n", "-data", dir), "a\n-\n5\n(1 row)\n")
}

// Acceptance 8 from the CLI: holders of different directories and an
// in-memory lusql run side by side.
func TestMainDataLockOtherDirFree(t *testing.T) {
	root := t.TempDir()
	dirA, dirB := filepath.Join(root, "a"), filepath.Join(root, "b")
	ref := engine.New()
	p := openHolder(t, dirA, ref, "CREATE TABLE t (a INTEGER);")
	wantRun(t, "other directory", lusql(t, nil, "CREATE TABLE t (a INTEGER);\n", "-data", dirB), "CREATE TABLE\n")
	wantRun(t, "in memory", lusql(t, nil, "CREATE TABLE t (a INTEGER);\n"), "CREATE TABLE\n")
	p.kill(t)
}
