package main_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"lusql/internal/cli"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// usageLine is the usage line of Step 68 (supersedes `usage: lusql [file]`).
const usageLine = "usage: lusql [-data DIR] [-pool PAGES] [-i] [file]"

// refOutput runs sql in script mode on ref and returns what cli.Run prints.
func refOutput(t *testing.T, ref *engine.Engine, sql string) string {
	t.Helper()
	var b strings.Builder
	if err := cli.Run(ref, strings.NewReader(sql), &b, false); err != nil {
		t.Fatalf("cli.Run: %v", err)
	}
	return b.String()
}

// replOutput is what cli.Run prints as a REPL for in on a New engine.
func replOutput(t *testing.T, in string) string {
	t.Helper()
	var b strings.Builder
	if err := cli.Run(engine.New(), strings.NewReader(in), &b, true); err != nil {
		t.Fatalf("cli.Run: %v", err)
	}
	return b.String()
}

// lusqlIn runs the binary in working directory dir with stdin piped.
func lusqlIn(t *testing.T, dir, pipe string, args ...string) result {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(pipe)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("running lusql: %v", err)
		}
		code = ee.ExitCode()
	}
	return result{out.String(), errb.String(), code}
}

// wantRun checks a run that should succeed with stdout want.
func wantRun(t *testing.T, how string, r result, want string) {
	t.Helper()
	if r.code != 0 {
		t.Errorf("%s: exit code %d, want 0 (stderr %q)", how, r.code, r.stderr)
	}
	if r.stderr != "" {
		t.Errorf("%s: stderr %q, want empty", how, r.stderr)
	}
	if r.stdout != want {
		t.Errorf("%s: stdout\n%q\nwant\n%q", how, r.stdout, want)
	}
}

// wantOpenError checks an Open error: exit 1 and one stderr line
// `lusql: <error>` where the error is an exec error.
func wantOpenError(t *testing.T, how string, r result) {
	t.Helper()
	if r.code != 1 {
		t.Errorf("%s: exit code %d, want 1 (stderr %q)", how, r.code, r.stderr)
	}
	if !strings.HasPrefix(r.stderr, "lusql: ") || !strings.Contains(r.stderr, "exec error: ") || !oneLine(r.stderr) {
		t.Errorf("%s: stderr %q, want one line `lusql: ` with an exec error", how, r.stderr)
	}
	if strings.Contains(r.stdout, "CREATE TABLE") || strings.Contains(r.stdout, "INSERT") {
		t.Errorf("%s: stdout %q: a statement ran after the Open error", how, r.stdout)
	}
}

// wantUsage checks a usage error: exit 2, the usage line, empty stdout.
func wantUsage(t *testing.T, args []string, r result) {
	t.Helper()
	if r.code != 2 {
		t.Errorf("args %q: exit code %d, want 2", args, r.code)
	}
	if strings.TrimRight(r.stderr, "\n") != usageLine {
		t.Errorf("args %q: stderr %q, want %q", args, r.stderr, usageLine+"\n")
	}
	if r.stdout != "" {
		t.Errorf("args %q: stdout %q, want empty", args, r.stdout)
	}
}

// liveProc is a running `lusql` whose stdin and stdout the test drives.
type liveProc struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    io.Reader
	stderr *bytes.Buffer
	done   bool
}

// startREPL starts the binary with args. A guard kills it if a test hangs;
// it plays no part in when a test's own kill is sent.
func startREPL(t *testing.T, args ...string) *liveProc {
	t.Helper()
	cmd := exec.Command(binary, args...)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	p := &liveProc{cmd: cmd, in: in, out: out, stderr: &bytes.Buffer{}}
	cmd.Stderr = p.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	guard := time.AfterFunc(5*time.Minute, func() { _ = cmd.Process.Kill() })
	t.Cleanup(func() {
		guard.Stop()
		if !p.done {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return p
}

// write sends s to the process's stdin; it returns once the pipe took it all.
func (p *liveProc) write(t *testing.T, s string) {
	t.Helper()
	if _, err := io.WriteString(p.in, s); err != nil {
		t.Fatalf("writing to lusql: %v (stderr %q)", err, p.stderr.String())
	}
}

// expect reads exactly len(want) bytes of stdout and compares them.
func (p *liveProc) expect(t *testing.T, want string) {
	t.Helper()
	buf := make([]byte, len(want))
	n, err := io.ReadFull(p.out, buf)
	if err != nil || string(buf) != want {
		t.Fatalf("lusql output %q (read error %v), want %q (stderr %q)", buf[:n], err, want, p.stderr.String())
	}
}

// kill sends SIGKILL and checks that it is what ended the process.
func (p *liveProc) kill(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL: %v", err)
	}
	err := p.cmd.Wait()
	p.done = true
	ws, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("lusql ended with %v, not by SIGKILL (stderr %q)", err, p.stderr.String())
	}
}

// section10 is battery Section 10: six sessions on one data directory.
var section10 = [6][]string{
	{"CREATE TABLE t (id INTEGER, v TEXT);", "INSERT INTO t VALUES (1,'a'),(2,'b');"},
	{"SELECT * FROM t;"},
	{"CREATE INDEX idx_t_id ON t(id) USING HASH;"},
	{".plan SELECT * FROM t WHERE id = 2;", "SELECT * FROM t WHERE id = 2;"},
	{"INSERT INTO t VALUES (3,'c');"},
	{"SELECT * FROM t;"},
}

// Acceptance 1: battery Section 10 as six processes. Sessions 1 and 3 run
// with `-i`, each line written after the previous line's output, and are
// SIGKILLed after their last statement's output. Sessions 2, 4 and 6 print
// exactly what one engine.New prints for them after all earlier sessions'
// statements. Session 5 exits normally (a file argument after the flags).
func TestMainSection10Killed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	ref := engine.New()
	for i, lines := range section10 {
		n := i + 1
		switch n {
		case 1, 3:
			p := startREPL(t, "-data", dir, "-i")
			p.expect(t, "lusql> ")
			for _, line := range lines {
				want := refOutput(t, ref, line)
				p.write(t, line+"\n")
				p.expect(t, want+"lusql> ")
			}
			p.kill(t)
		case 5:
			sql := strings.Join(lines, "\n") + "\n"
			path := writeFile(t, "session5.sql", sql)
			wantRun(t, "session 5", lusql(t, nil, "", "-data", dir, path), refOutput(t, ref, sql))
		default:
			sql := strings.Join(lines, "\n") + "\n"
			want := refOutput(t, ref, sql)
			switch n {
			case 2:
				if !strings.Contains(want, "(2 rows)") {
					t.Fatalf("reference for session 2 is %q, want 2 rows", want)
				}
			case 4:
				if !strings.Contains(want, "IndexScan") || !strings.Contains(want, "(1 row)") {
					t.Fatalf("reference for session 4 is %q, want an IndexScan and 1 row", want)
				}
			case 6:
				if !strings.Contains(want, "(3 rows)") {
					t.Fatalf("reference for session 6 is %q, want 3 rows", want)
				}
			}
			wantRun(t, fmt.Sprintf("session %d", n), lusql(t, nil, sql, "-data", dir), want)
		}
	}
}

const (
	killStmts = 100   // INSERT statements in the workload
	killRows  = 200   // rows per INSERT
	killBase  = 10000 // first key; every key has 5 digits
)

// killKey is the key of row i of statement s (both from 0).
func killKey(s, i int) int { return killBase + s*killRows + i }

// killText is the 1 KiB TEXT value of key.
func killText(key int) string {
	return fmt.Sprintf("%05d", key) + strings.Repeat(string(rune('a'+key%26)), 1024-5)
}

// killInsert is INSERT statement s (from 0), on one line.
func killInsert(s int) string {
	var b strings.Builder
	b.WriteString("INSERT INTO t VALUES ")
	for i := 0; i < killRows; i++ {
		if i > 0 {
			b.WriteString(", ")
		}
		k := killKey(s, i)
		fmt.Fprintf(&b, "(%d, '%s')", k, killText(k))
	}
	b.WriteString(";")
	return b.String()
}

func killSchema(method string) string {
	return "CREATE TABLE t (k INTEGER, b TEXT);\nCREATE INDEX t_k ON t(k) USING " + method + ";\n"
}

// killPlan is the `.plan` statement of the check run.
const killPlan = ".plan SELECT k FROM t WHERE k = 10000;\n"

// killKeys are the check run's lookup keys: every key of the workload and
// one key on either side of it.
func killKeys() []int {
	var keys []int
	for k := killBase - 1; k <= killBase+killStmts*killRows; k++ {
		keys = append(keys, k)
	}
	return keys
}

// killCheck is the check run's script: every row in key order, the plan of
// a lookup, then a lookup of each key.
func killCheck(keys []int) string {
	var b strings.Builder
	b.WriteString("SELECT * FROM t ORDER BY k;\n")
	b.WriteString(killPlan)
	for _, k := range keys {
		fmt.Fprintf(&b, "SELECT k FROM t WHERE k = %d;\n", k)
	}
	return b.String()
}

func format(t *testing.T, r engine.Result) string {
	t.Helper()
	s, err := cli.Format(r)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// killWant is killCheck(keys)'s output when exactly the first n statements
// are in the table; plan is the lookup's `.plan` output.
func killWant(t *testing.T, n int, plan string, keys []int) string {
	t.Helper()
	rows := make([][]value.Value, 0, n*killRows)
	for s := 0; s < n; s++ {
		for i := 0; i < killRows; i++ {
			k := killKey(s, i)
			rows = append(rows, []value.Value{value.Int(int64(k)), value.Text(killText(k))})
		}
	}
	var b strings.Builder
	b.WriteString(format(t, engine.Result{Tag: engine.TagSelect, Columns: []string{"k", "b"}, Rows: rows}))
	b.WriteString(plan)
	absent := format(t, engine.Result{Tag: engine.TagSelect, Columns: []string{"k"}})
	for _, k := range keys {
		if k >= killBase && k < killBase+n*killRows {
			b.WriteString(format(t, engine.Result{Tag: engine.TagSelect, Columns: []string{"k"},
				Rows: [][]value.Value{{value.Int(int64(k))}}}))
		} else {
			b.WriteString(absent)
		}
	}
	return b.String()
}

// killRefPlan is engine.New's `.plan` output for the lookup on the schema.
func killRefPlan(t *testing.T, method string) string {
	t.Helper()
	ref := engine.New()
	refOutput(t, ref, killSchema(method))
	plan := refOutput(t, ref, killPlan)
	if !strings.Contains(plan, "IndexScan") {
		t.Fatalf("reference plan %q uses no index", plan)
	}
	return plan
}

// Guard on the kill test's own reference: killWant is what an engine
// prints for killCheck after 2 statements, at the edges of each statement.
func TestMainKillWantMatchesEngine(t *testing.T) {
	keys := []int{killBase - 1, killBase, killBase + 1, killBase + killRows - 1, killBase + killRows,
		killBase + 2*killRows - 1, killBase + 2*killRows, killBase + killStmts*killRows}
	for _, method := range []string{"HASH", "BTREE"} {
		ref := engine.New()
		refOutput(t, ref, killSchema(method))
		plan := killRefPlan(t, method)
		if got := refOutput(t, ref, killInsert(0)+"\n"+killInsert(1)+"\n"); got != "INSERT 200\nINSERT 200\n" {
			t.Fatalf("%s: inserts printed %q", method, got)
		}
		got := refOutput(t, ref, killCheck(keys))
		if want := killWant(t, 2, plan, keys); got != want {
			t.Fatalf("%s: engine output differs from killWant %s", method, firstDiff(got, want))
		}
	}
}

// firstDiff describes where got and want first differ.
func firstDiff(got, want string) string {
	i := 0
	for i < len(got) && i < len(want) && got[i] == want[i] {
		i++
	}
	lo := max(0, i-80)
	return fmt.Sprintf("at byte %d (got len %d, want len %d): got %q, want %q",
		i, len(got), len(want), got[lo:min(len(got), i+80)], want[lo:min(len(want), i+80)])
}

// Acceptance 2: 100 INSERTs of 200 rows (1 KiB TEXT each, indexed table)
// fed one at a time through `-i`. For each of 20 seeds: wait for statement
// k's output (k seeded in 20..80), write statement k+1 and SIGKILL at once.
// The kill is timed only by the process's output. A later run shows exactly
// the first k or k+1 statements' rows, in key order, and an index lookup of
// every key agrees with the table.
func TestMainKillDuringInserts(t *testing.T) {
	sem := make(chan struct{}, 4)
	for seed := 1; seed <= 20; seed++ {
		method := "BTREE"
		if seed%2 == 0 {
			method = "HASH"
		}
		t.Run(fmt.Sprintf("seed%d_%s", seed, method), func(t *testing.T) {
			t.Parallel()
			sem <- struct{}{}
			defer func() { <-sem }()
			r := rand.New(rand.NewPCG(uint64(seed), 0))
			k := 20 + r.IntN(61)
			plan := killRefPlan(t, method)
			dir := filepath.Join(t.TempDir(), "data")
			wantRun(t, "setup", lusql(t, nil, killSchema(method), "-data", dir), "CREATE TABLE\nCREATE INDEX\n")
			if t.Failed() {
				return
			}

			p := startREPL(t, "-data", dir, "-i")
			p.expect(t, "lusql> ")
			for s := 0; s < k; s++ {
				p.write(t, killInsert(s)+"\n")
				p.expect(t, "INSERT 200\nlusql> ")
			}
			p.write(t, killInsert(k)+"\n")
			p.kill(t)

			keys := killKeys()
			check := lusql(t, nil, killCheck(keys), "-data", dir)
			if check.code != 0 || check.stderr != "" {
				t.Fatalf("check run (k=%d): exit %d, stderr %q", k, check.code, check.stderr)
			}
			// The row count line tells which outcome to compare against.
			out := check.stdout
			nl := strings.Index(out, "\n(")
			end := -1
			if nl >= 0 {
				end = strings.Index(out[nl+1:], "\n")
			}
			if nl < 0 || end < 0 {
				t.Fatalf("check run (k=%d): no row count line in output starting %q", k, out[:min(len(out), 200)])
			}
			var rows int
			if _, err := fmt.Sscanf(out[nl+1:nl+1+end], "(%d rows)", &rows); err != nil {
				t.Fatalf("check run (k=%d): row count line %q: %v", k, out[nl+1:nl+1+end], err)
			}
			if rows != k*killRows && rows != (k+1)*killRows {
				t.Fatalf("killed after statement %d's output: %d rows, want %d or %d (whole statements)",
					k, rows, k*killRows, (k+1)*killRows)
			}
			if want := killWant(t, rows/killRows, plan, keys); out != want {
				t.Fatalf("check run (k=%d, %d rows): output differs %s", k, rows, firstDiff(out, want))
			}
		})
	}
}

// Acceptance 3: a missing data directory (two levels deep) is created and
// used: it holds the catalog and a second run sees the table.
func TestMainDataMissingDirCreated(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	wantRun(t, "lusql -data missing", lusql(t, nil, "CREATE TABLE t (a INTEGER);\n", "-data", dir), "CREATE TABLE\n")
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		t.Fatalf("data directory %s: %v, want a directory", dir, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "catalog")); err != nil {
		t.Errorf("data directory holds no catalog: %v", err)
	}
	wantRun(t, "second run", lusql(t, nil, "SELECT * FROM t;\n", "-data", dir), "a\n-\n(0 rows)\n")
}

// Acceptance 3: `-data` naming a regular file is an Open error, in script
// (piped and file argument) and REPL mode; the file is unchanged.
func TestMainDataRegularFile(t *testing.T) {
	data := writeFile(t, "data", "not a directory\n")
	script := writeFile(t, "s.sql", "CREATE TABLE t (a INTEGER);\n")
	wantOpenError(t, "-data file (piped)", lusql(t, nil, "CREATE TABLE t (a INTEGER);\n", "-data", data))
	wantOpenError(t, "-data file (-i)", lusql(t, nil, "CREATE TABLE t (a INTEGER);\n", "-data", data, "-i"))
	wantOpenError(t, "-data file (file argument)", lusql(t, nil, "", "-data", data, script))
	wantOpenError(t, "-data file (-pool 8)", lusql(t, nil, "CREATE TABLE t (a INTEGER);\n", "-data", data, "-pool", "8"))
	got, err := os.ReadFile(data)
	if err != nil || string(got) != "not a directory\n" {
		t.Errorf("regular file now holds %q (%v), want it unchanged", got, err)
	}
}

// Acceptance 3: `-pool 7` is an Open error on a new and on an existing data
// directory; `-pool 8` (the boundary) works, in either flag order, and the
// failed run changed nothing.
func TestMainPoolBoundary(t *testing.T) {
	fresh := filepath.Join(t.TempDir(), "fresh")
	wantOpenError(t, "-pool 7 new dir", lusql(t, nil, "CREATE TABLE t (a INTEGER);\n", "-data", fresh, "-pool", "7"))

	dir := filepath.Join(t.TempDir(), "data")
	wantRun(t, "-pool 8 create", lusql(t, nil, "CREATE TABLE t (a INTEGER, b TEXT);\nINSERT INTO t VALUES (1, 'x'), (2, 'y');\n", "-data", dir, "-pool", "8"),
		"CREATE TABLE\nINSERT 2\n")
	wantOpenError(t, "-pool 7 existing dir", lusql(t, nil, "INSERT INTO t VALUES (3, 'z');\n", "-pool", "7", "-data", dir))
	wantOpenError(t, "-pool 7 -i", lusql(t, nil, "INSERT INTO t VALUES (3, 'z');\n", "-data", dir, "-pool", "7", "-i"))
	wantRun(t, "-pool 8 reopen", lusql(t, nil, "SELECT * FROM t ORDER BY a;\n", "-pool", "8", "-data", dir),
		"a | b\n--+--\n1 | x\n2 | y\n(2 rows)\n")
	wantRun(t, "-pool 9 reopen", lusql(t, nil, "SELECT b FROM t WHERE a = 2;\n", "-data", dir, "-pool", "9"),
		"b\n-\ny\n(1 row)\n")
}

// Acceptance 3 (Open error path): a directory with a heap file but no
// catalog is an Open error printed the same way.
func TestMainDataMissingCatalog(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "t.heap"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	wantOpenError(t, "-data without catalog", lusql(t, nil, "SELECT * FROM t;\n", "-data", dir))
}

// Acceptance 4: `-pool` without `-data`, two or more files (also after
// flags), and a flag after the file (Go's flag package stops at the file,
// so it is a second file) are the usage line and exit 2.
func TestMainUsageErrors(t *testing.T) {
	a := writeFile(t, "a.sql", "CREATE TABLE t (a INTEGER);\n")
	b := writeFile(t, "b.sql", "CREATE TABLE u (a INTEGER);\n")
	dir := filepath.Join(t.TempDir(), "data")
	for _, args := range [][]string{
		{"-pool", "8"},
		{"-pool", "8", a},
		{"-pool", "8", "-i"},
		{"-i", "-pool", "256"},
		{a, b},
		{"-i", a, b},
		{"-data", dir, a, b},
		{"-data", dir, "-pool", "8", a, b},
		{a, "-data", dir},
	} {
		wantUsage(t, args, lusql(t, nil, "", args...))
	}
	if _, err := os.Stat(dir); err == nil {
		t.Errorf("a usage error created the data directory %s", dir)
	}
}

// Acceptance 5: without flags the engine is in memory: nothing is written
// to the working directory and a second run doesn't see the first's table.
func TestMainNoFlagsInMemory(t *testing.T) {
	wd := t.TempDir()
	wantRun(t, "first run", lusqlIn(t, wd, "CREATE TABLE t (a INTEGER);\nINSERT INTO t VALUES (1);\n"), "CREATE TABLE\nINSERT 1\n")
	r := lusqlIn(t, wd, "SELECT * FROM t;\n")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "bind error: ") {
		t.Errorf("second run: exit %d, stdout %q, want exit 0 and a bind error (no table)", r.code, r.stdout)
	}
	entries, err := os.ReadDir(wd)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("working directory holds %d entries after runs without -data, want 0", len(entries))
	}
}

// replInput spans lines (a continuation prompt), has a SQL error and ends
// with `.exit;` followed by a statement that must not run.
const replInput = "CREATE TABLE t (a INTEGER,\n  b TEXT);\nINSERT INTO t VALUES (1, 'x');\nSELECT * FROM nope;\n\nSELECT b FROM t\nWHERE a = 1;\n.exit;\nINSERT INTO t VALUES (2, 'y');\n"

// Acceptance 5 / notes: `-i` makes piped stdin a REPL, exactly cli.Run's
// interactive output, with the in-memory engine.
func TestMainInteractiveFlagPiped(t *testing.T) {
	want := replOutput(t, replInput)
	if !strings.Contains(want, "   ...> ") || !strings.Contains(want, "bind error: ") {
		t.Fatalf("reference REPL output %q lacks a continuation prompt or a bind error", want)
	}
	wd := t.TempDir()
	wantRun(t, "lusql -i", lusqlIn(t, wd, replInput, "-i"), want)
	if entries, _ := os.ReadDir(wd); len(entries) != 0 {
		t.Errorf("lusql -i without -data wrote %d entries to the working directory", len(entries))
	}
}

const persistScript = `CREATE TABLE t (a INTEGER, b TEXT);
INSERT INTO t VALUES (1, 'x'), (2, 'y'), (3, NULL), (4, 'v');
UPDATE t SET b = 'w' WHERE a = 2;
DELETE FROM t WHERE a = 1;
CREATE INDEX t_a ON t(a) USING BTREE;
SELECT * FROM nope;
INSERT INTO t VALUES ('z', 3);
CREATE TABLE u (c BOOLEAN);
INSERT INTO u VALUES (TRUE);
DROP TABLE u;
`

const persistCheck = `SELECT * FROM t ORDER BY a;
SELECT b FROM t WHERE a = 2;
.plan SELECT b FROM t WHERE a = 2;
SELECT * FROM u;
`

// Acceptance 6: a script file with `-data` ends normally (exit 0, despite
// SQL errors); later runs see its rows, its index and its dropped table.
func TestMainDataCleanExitPersists(t *testing.T) {
	ref := engine.New()
	want1 := refOutput(t, ref, persistScript)
	want2 := refOutput(t, ref, persistCheck)
	if !strings.Contains(want2, "IndexScan") || !strings.Contains(want2, "(3 rows)") {
		t.Fatalf("reference check output %q lacks an IndexScan or 3 rows", want2)
	}
	dir := filepath.Join(t.TempDir(), "data")
	path := writeFile(t, "p.sql", persistScript)
	wantRun(t, "script run", lusql(t, nil, "", "-data", dir, path), want1)
	wantRun(t, "second run", lusql(t, nil, persistCheck, "-data", dir), want2)
	wantRun(t, "third run", lusql(t, nil, persistCheck, "-pool", "8", "-data", dir), want2)
}

// Acceptance 6: piped stdin with `-data` ends at EOF; the rows persist.
func TestMainDataPipedPersists(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	wantRun(t, "piped run", lusql(t, nil, "CREATE TABLE t (a INTEGER);\nINSERT INTO t VALUES (7), (8);\n", "-data", dir),
		"CREATE TABLE\nINSERT 2\n")
	wantRun(t, "reopen", lusql(t, nil, "SELECT * FROM t ORDER BY a;\n", "-data", dir), "a\n-\n7\n8\n(2 rows)\n")
}

// Acceptance 6 with `-i`: the REPL output is cli.Run's, `.exit;` ends it
// normally, rows before it persist and the statement after it never runs.
func TestMainDataInteractivePersists(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	wantRun(t, "lusql -data -i", lusql(t, nil, replInput, "-data", dir, "-i"), replOutput(t, replInput))
	wantRun(t, "reopen", lusql(t, nil, "SELECT * FROM t ORDER BY a;\n", "-data", dir), "a | b\n--+--\n1 | x\n(1 row)\n")

	dir2 := filepath.Join(t.TempDir(), "data2")
	in := "CREATE TABLE t (a INTEGER);\nINSERT INTO t VALUES (5);\n"
	wantRun(t, "lusql -i -data at EOF", lusql(t, nil, in, "-i", "-data", dir2), replOutput(t, in))
	wantRun(t, "reopen at EOF", lusql(t, nil, "SELECT * FROM t;\n", "-data", dir2), "a\n-\n5\n(1 row)\n")
}
