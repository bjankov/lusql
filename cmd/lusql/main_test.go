package main_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"lusql/internal/cli"
	"lusql/internal/engine"
)

// binary is the lusql executable built once by TestMain.
var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "lusql-bin-")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "lusql")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		os.RemoveAll(dir)
		panic("building lusql: " + err.Error())
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type result struct {
	stdout, stderr string
	code           int
}

// lusql runs the binary with args and stdin (nil: the default, /dev/null).
func lusql(t *testing.T, stdin *os.File, pipe string, args ...string) result {
	t.Helper()
	cmd := exec.Command(binary, args...)
	if stdin != nil {
		cmd.Stdin = stdin
	} else if pipe != "" {
		cmd.Stdin = strings.NewReader(pipe)
	}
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

// scriptOutput is what cli.Run writes in script mode for sql on a New engine.
func scriptOutput(t *testing.T, sql string) string {
	t.Helper()
	var b strings.Builder
	if err := cli.Run(engine.New(), strings.NewReader(sql), &b, false); err != nil {
		t.Fatalf("cli.Run: %v", err)
	}
	return b.String()
}

// script holds successes and SQL errors of several kinds, a ParseError
// whose position depends on the whole file, and text after `.exit;`.
const script = `-- a script with SQL errors
CREATE TABLE t (a INTEGER, b TEXT);
INSERT INTO t VALUES (1, 'x'), (2, 'y');
SELECT * FROM nope;
INSERT INTO t VALUES ('z', 3);
  SELET a FROM t;
SELECT a, b FROM t ORDER BY a DESC;
SELECT a FROM t WHERE b = 1;
.exit;
CREATE TABLE u (a INTEGER);
`

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func checkScriptRun(t *testing.T, how string, r result, want string) {
	t.Helper()
	if r.code != 0 {
		t.Errorf("%s: exit code %d, want 0 (stderr %q)", how, r.code, r.stderr)
	}
	if r.stderr != "" {
		t.Errorf("%s: stderr %q, want empty", how, r.stderr)
	}
	if r.stdout != want {
		t.Errorf("%s: stdout\n%q\nwant Run's script-mode output\n%q", how, r.stdout, want)
	}
	if strings.Contains(r.stdout, "lusql>") || strings.Contains(r.stdout, "...>") {
		t.Errorf("%s: stdout holds a prompt: %q", how, r.stdout)
	}
}

// The script itself is sane: it has SQL errors and stops at .exit.
func TestScriptHasSQLErrors(t *testing.T) {
	want := scriptOutput(t, script)
	for _, s := range []string{"bind error: ", "type error: ", "parse error at 6:3: "} {
		if !strings.Contains(want, s) {
			t.Fatalf("script output lacks %q:\n%s", s, want)
		}
	}
}

// Acceptance 11: with a file argument, stdout is Run's script-mode output,
// stderr is empty and the exit code is 0 despite SQL errors. Stdin is
// /dev/null (a character device), which must not switch to the REPL.
func TestMainFileArgument(t *testing.T) {
	path := writeFile(t, "s.sql", script)
	checkScriptRun(t, "lusql file", lusql(t, nil, "", path), scriptOutput(t, script))
}

// Acceptance 11: the same file on stdin (a regular file, not a terminal).
func TestMainFileOnStdin(t *testing.T) {
	path := writeFile(t, "s.sql", script)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	checkScriptRun(t, "lusql < file", lusql(t, f, ""), scriptOutput(t, script))
}

// Acceptance 11: piped stdin is script mode too.
func TestMainPipedStdin(t *testing.T) {
	checkScriptRun(t, "cat file | lusql", lusql(t, nil, script), scriptOutput(t, script))
}

// Script mode on a script ending without `;` and with only SQL errors.
func TestMainUnterminatedScript(t *testing.T) {
	src := "CREATE TABLE t (a INTEGER);\nSELECT * FROM t"
	path := writeFile(t, "u.sql", src)
	checkScriptRun(t, "lusql file", lusql(t, nil, "", path), "CREATE TABLE\nparse error at 2:1: unterminated statement\n")
}

func TestMainEmptyFile(t *testing.T) {
	path := writeFile(t, "e.sql", "")
	checkScriptRun(t, "lusql empty-file", lusql(t, nil, "", path), "")
}

// Acceptance 11: the battery golden script through the binary.
func TestMainBattery(t *testing.T) {
	path := filepath.Join("..", "..", "internal", "cli", "testdata", "battery.sql")
	want, err := os.ReadFile(filepath.Join("..", "..", "internal", "cli", "testdata", "battery.out"))
	if err != nil {
		t.Fatal(err)
	}
	checkScriptRun(t, "lusql battery.sql", lusql(t, nil, "", path), string(want))
}

// Notes: without a file, stdin with os.ModeCharDevice (/dev/null) runs the
// REPL; empty input leaves one prompt and exits 0.
func TestMainDevNullIsREPL(t *testing.T) {
	r := lusql(t, nil, "")
	if r.code != 0 || r.stderr != "" || r.stdout != "lusql> " {
		t.Fatalf("lusql < /dev/null: code %d, stdout %q, stderr %q; want 0, %q, empty", r.code, r.stdout, r.stderr, "lusql> ")
	}
}

func oneLine(s string) bool {
	s = strings.TrimSuffix(s, "\n")
	return s != "" && !strings.Contains(s, "\n")
}

// Acceptance 11: a missing file exits 1 with empty stdout and one line on stderr.
func TestMainMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "does-not-exist.sql")
	r := lusql(t, nil, "", path)
	if r.code != 1 {
		t.Errorf("exit code %d, want 1", r.code)
	}
	if r.stdout != "" {
		t.Errorf("stdout %q, want empty", r.stdout)
	}
	if !oneLine(r.stderr) {
		t.Errorf("stderr %q, want one non-empty line", r.stderr)
	}
}

// Notes: Run returning an error exits 1 with one line on stderr. A directory
// opens but can't be read, so script mode fails before writing anything.
func TestMainUnreadableInput(t *testing.T) {
	r := lusql(t, nil, "", t.TempDir())
	if r.code != 1 {
		t.Errorf("exit code %d, want 1", r.code)
	}
	if r.stdout != "" {
		t.Errorf("stdout %q, want empty", r.stdout)
	}
	if !oneLine(r.stderr) {
		t.Errorf("stderr %q, want one non-empty line", r.stderr)
	}
}

// Acceptance 11: more than one argument exits 2 with the usage line.
func TestMainTooManyArguments(t *testing.T) {
	a := writeFile(t, "a.sql", "CREATE TABLE t (a INTEGER);\n")
	b := writeFile(t, "b.sql", "CREATE TABLE u (a INTEGER);\n")
	for _, args := range [][]string{{a, b}, {a, b, a}, {"x", "y"}} {
		r := lusql(t, nil, "", args...)
		if r.code != 2 {
			t.Errorf("args %q: exit code %d, want 2", args, r.code)
		}
		if strings.TrimRight(r.stderr, "\n") != "usage: lusql [file]" {
			t.Errorf("args %q: stderr %q, want %q", args, r.stderr, "usage: lusql [file]\n")
		}
		if r.stdout != "" {
			t.Errorf("args %q: stdout %q, want empty (main does nothing else)", args, r.stdout)
		}
	}
}
