package cli_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"lusql/internal/cli"
	"lusql/internal/dberr"
	"lusql/internal/engine"
)

const (
	prompt = "lusql> "
	cont   = "   ...> "
)

// run calls cli.Run on e with input in and returns what it wrote and its
// error. A panic becomes a test failure.
func run(t *testing.T, e *engine.Engine, in string, interactive bool) (string, error) {
	t.Helper()
	var out strings.Builder
	var err error
	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("Run panicked: %v", p)
			}
		}()
		err = cli.Run(e, strings.NewReader(in), &out, interactive)
	}()
	return out.String(), err
}

// runOK runs in on a New engine and requires a nil error.
func runOK(t *testing.T, in string, interactive bool) (string, *engine.Engine) {
	t.Helper()
	e := engine.New()
	got, err := run(t, e, in, interactive)
	if err != nil {
		t.Fatalf("Run(%q, interactive=%v) error %v, want nil", in, interactive, err)
	}
	return got, e
}

func wantOut(t *testing.T, in, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("input %q\n got  %q\n want %q", in, got, want)
	}
}

// wantNoTable checks that the engine has no table name (a BindError).
func wantNoTable(t *testing.T, e *engine.Engine, name string) {
	t.Helper()
	_, err := e.Table(name)
	var be *dberr.BindError
	if !errors.As(err, &be) {
		t.Fatalf("Table(%q) error %v, want a BindError: the statement creating it must not run", name, err)
	}
}

func wantTable(t *testing.T, e *engine.Engine, name string) {
	t.Helper()
	if _, err := e.Table(name); err != nil {
		t.Fatalf("Table(%q) error %v, want the table to exist", name, err)
	}
}

// ---------------------------------------------------------------- script mode

// Acceptance 1 and 2: every golden script (Step 39's four and battery.sql)
// through Run in script mode gives exactly its .out.
func TestRunScriptGolden(t *testing.T) {
	scripts, err := filepath.Glob(filepath.Join("testdata", "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, p := range scripts {
		names[strings.TrimSuffix(filepath.Base(p), ".sql")] = true
	}
	for _, n := range []string{"select", "types", "errors", "exit", "battery"} {
		if !names[n] {
			t.Fatalf("testdata/%s.sql is missing", n)
		}
	}
	for _, path := range scripts {
		name := strings.TrimSuffix(filepath.Base(path), ".sql")
		t.Run(name, func(t *testing.T) {
			sql, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(strings.TrimSuffix(path, ".sql") + ".out")
			if err != nil {
				t.Fatal(err)
			}
			got, err := run(t, engine.New(), string(sql), false)
			if err != nil {
				t.Fatalf("Run error %v, want nil", err)
			}
			if got != string(want) {
				t.Fatalf("output differs from %s.out\n%s", name, firstDiff(got, string(want)))
			}
		})
	}
}

// Acceptance 2: the battery's ParseError is at its line in battery.sql and
// its section 8 errors carry the Phase 4 messages, as lines of Run's output.
func TestRunScriptBatteryErrors(t *testing.T) {
	sql, err := os.ReadFile(filepath.Join("testdata", "battery.sql"))
	if err != nil {
		t.Fatal(err)
	}
	line := 0
	for i, l := range strings.Split(string(sql), "\n") {
		if strings.HasPrefix(l, "SELET ") {
			line = i + 1
		}
	}
	if line == 0 {
		t.Fatal("battery.sql has no SELET line")
	}
	got, _ := runOK(t, string(sql), false)
	lines := strings.Split(got, "\n")
	has := func(s string) {
		t.Helper()
		for _, l := range lines {
			if l == s {
				return
			}
		}
		t.Errorf("output has no line %q", s)
	}
	has("parse error at " + itoa(line) + ":1: unexpected \"SELET\"")
	has(`exec error: table "t" already exists`)
	has(`bind error: table "nope" does not exist`)
	has(`exec error: column "a" specified more than once in table "t"`)
	has(`type error: unknown type "foo"`)
	has(`type error: column "age" is INTEGER but the value is TEXT`)
	has(`type error: cannot compare INTEGER with TEXT`)
	has(`bind error: column "nope" does not exist`)
	has(`bind error: INSERT row 1 has 2 values, expected 4`)
	has(`type error: column "id" is INTEGER but the value is TEXT`)
	if !strings.HasSuffix(got, "DELETE 5\nid | name | age | city_id\n---+------+-----+--------\n(0 rows)\n") {
		t.Errorf("output does not end with section 9's DELETE 5 and empty SELECT:\n%s", got)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// Acceptance 3: trailing text without `;` is an unterminated statement at
// its script-relative position, after the earlier output.
func TestRunScriptUnterminated(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\nSELECT * FROM t"
	got, _ := runOK(t, in, false)
	wantOut(t, in, got, "CREATE TABLE\nparse error at 2:1: unterminated statement\n")
}

func TestRunScriptUnterminatedAfterComment(t *testing.T) {
	in := "-- head\n  CREATE TABLE t (a INTEGER)\n-- tail\n"
	got, e := runOK(t, in, false)
	wantOut(t, in, got, "parse error at 2:3: unterminated statement\n")
	wantNoTable(t, e, "t")
}

// Acceptance 3: empty input and comment-only input print nothing.
func TestRunScriptEmptyAndComments(t *testing.T) {
	for _, in := range []string{"", "-- only a comment", "-- one\n-- two;\n", "  \n\t\n", "\n-- x\n\n"} {
		got, _ := runOK(t, in, false)
		wantOut(t, in, got, "")
	}
}

// Script mode: positions are relative to the whole script, and no prompt is
// ever written.
func TestRunScriptPositionsWholeScript(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\n\n  SELET a FROM t;\nINSERT INTO t VALUES (1);\n"
	got, _ := runOK(t, in, false)
	wantOut(t, in, got, "CREATE TABLE\nparse error at 3:3: unexpected \"SELET\"\nINSERT 1\n")
}

// Script mode: SQL errors are output, not Run errors; later statements run.
func TestRunScriptSQLErrorsAreOutput(t *testing.T) {
	in := "SELECT * FROM nope;\nCREATE TABLE t (a INTEGER);\nINSERT INTO t VALUES ('x');\nINSERT INTO t VALUES (7);\nSELECT a FROM t;\n"
	got, _ := runOK(t, in, false)
	wantOut(t, in, got, "bind error: table \"nope\" does not exist\nCREATE TABLE\n"+
		"type error: column \"a\" is INTEGER but the value is TEXT\nINSERT 1\na\n-\n7\n(1 row)\n")
}

// Acceptance 3: nothing after `.exit;` is printed or run.
func TestRunScriptExit(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\n.exit;\nCREATE TABLE u (a INTEGER);\nSELET broken;\nSELECT * FROM t;\n"
	got, e := runOK(t, in, false)
	wantOut(t, in, got, "CREATE TABLE\n")
	wantTable(t, e, "t")
	wantNoTable(t, e, "u")
}

func TestRunScriptExitSameLine(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER); .exit; CREATE TABLE u (a INTEGER);"
	got, e := runOK(t, in, false)
	wantOut(t, in, got, "CREATE TABLE\n")
	wantNoTable(t, e, "u")
}

func TestRunScriptExitFirst(t *testing.T) {
	in := ".exit;\nCREATE TABLE u (a INTEGER);\n"
	got, e := runOK(t, in, false)
	wantOut(t, in, got, "")
	wantNoTable(t, e, "u")
}

// Script mode reads the whole input however the reader splits it.
func TestRunScriptOneByteReader(t *testing.T) {
	in := "CREATE TABLE t (a TEXT);\nINSERT INTO t VALUES ('x;\ny');\nSELECT a FROM t;\n"
	var out strings.Builder
	if err := cli.Run(engine.New(), iotest.OneByteReader(strings.NewReader(in)), &out, false); err != nil {
		t.Fatalf("Run error %v", err)
	}
	wantOut(t, in, out.String(), "CREATE TABLE\nINSERT 1\na\n----\nx;\ny\n(1 row)\n")
}

// ---------------------------------------------------------------- REPL

// Acceptance 4: the exact example.
func TestReplExample(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\nSELECT *\nFROM t;\n"
	got, _ := runOK(t, in, true)
	wantOut(t, in, got, "lusql> CREATE TABLE\nlusql>    ...> a\n-\n(0 rows)\nlusql> ")
}

// Acceptance 8: input ending with an empty buffer leaves just the last prompt.
func TestReplEmptyInput(t *testing.T) {
	got, _ := runOK(t, "", true)
	wantOut(t, "", got, prompt)
}

// Acceptance 5: a string literal holding "\n" and `;` across two lines is
// stored whole; the first line does not end the statement.
func TestReplStringAcrossLines(t *testing.T) {
	e := engine.New()
	if rs := e.Execute("CREATE TABLE t (s TEXT);"); rs[0].Err != nil {
		t.Fatal(rs[0].Err)
	}
	in := "INSERT INTO t VALUES ('a;\nb;');\n"
	got, err := run(t, e, in, true)
	if err != nil {
		t.Fatalf("Run error %v", err)
	}
	wantOut(t, in, got, prompt+cont+"INSERT 1\n"+prompt)
	rs := e.Execute("SELECT s FROM t;")
	if rs[0].Err != nil || len(rs[0].Rows) != 1 {
		t.Fatalf("SELECT after Run: %+v", rs[0])
	}
	if s := rs[0].Rows[0][0].S; s != "a;\nb;" {
		t.Fatalf("stored %q, want %q", s, "a;\nb;")
	}
}

// Acceptance 5: a line ending in `-- ;` keeps buffering.
func TestReplCommentSemicolonKeepsBuffering(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\nINSERT INTO t VALUES (4);\nSELECT a -- ;\nFROM t;\n"
	got, _ := runOK(t, in, true)
	wantOut(t, in, got, prompt+"CREATE TABLE\n"+prompt+"INSERT 1\n"+prompt+cont+"a\n-\n4\n(1 row)\n"+prompt)
}

// A comment after the final `;` doesn't stop the statement from running.
func TestReplCommentAfterSemicolonRuns(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER); -- done\nCREATE TABLE u (a INTEGER);   \n"
	got, _ := runOK(t, in, true)
	wantOut(t, in, got, prompt+"CREATE TABLE\n"+prompt+"CREATE TABLE\n"+prompt)
}

// Acceptance 5: `...; SELECT` waits for the rest, then prints both Results.
func TestReplTrailingPartialStatementWaits(t *testing.T) {
	e := engine.New()
	if rs := e.Execute("CREATE TABLE t (a INTEGER); INSERT INTO t VALUES (1);"); rs[1].Err != nil {
		t.Fatal(rs[1].Err)
	}
	in := "SELECT 1 FROM t; SELECT\na FROM t;\n"
	got, err := run(t, e, in, true)
	if err != nil {
		t.Fatalf("Run error %v", err)
	}
	one := e.Execute("SELECT 1 FROM t;")
	first, ferr := cli.Format(one[0])
	if ferr != nil {
		t.Fatal(ferr)
	}
	wantOut(t, in, got, prompt+cont+first+"a\n-\n1\n(1 row)\n"+prompt)
}

// The waiting statement must not run before its buffer is complete: an
// INSERT followed by a partial statement is not applied until the rest comes.
func TestReplPartialDoesNotRunEarly(t *testing.T) {
	e := engine.New()
	in := "CREATE TABLE t (a INTEGER); SELECT\n"
	got, err := run(t, e, in+"a FROM t;\n", true)
	if err != nil {
		t.Fatalf("Run error %v", err)
	}
	wantOut(t, in, got, prompt+cont+"CREATE TABLE\na\n-\n(0 rows)\n"+prompt)
}

// Acceptance 5: two statements on one line print both before the next prompt.
func TestReplTwoStatementsOneLine(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\nINSERT INTO t VALUES (3); SELECT a FROM t;\nSELECT a FROM t WHERE a = 9;\n"
	got, _ := runOK(t, in, true)
	wantOut(t, in, got, prompt+"CREATE TABLE\n"+prompt+"INSERT 1\na\n-\n3\n(1 row)\n"+prompt+"a\n-\n(0 rows)\n"+prompt)
}

// Acceptance 6: empty, blank and comment-only lines with an empty buffer
// print only the next prompt.
func TestReplBlankLinesEmptyBuffer(t *testing.T) {
	for _, line := range []string{"\n", "   \n", "\t\n", "-- just a comment\n", "  -- indented; comment\n"} {
		in := line + "CREATE TABLE t (a INTEGER);\n" + line
		got, _ := runOK(t, in, true)
		wantOut(t, in, got, prompt+prompt+"CREATE TABLE\n"+prompt+prompt)
	}
}

// Acceptance 6 and 7: a dropped blank/comment buffer doesn't shift the next
// statement's error position.
func TestReplBlankLinesDroppedBeforeError(t *testing.T) {
	for _, pre := range []string{"\n", "   \n\n", "-- c\n"} {
		in := pre + "SELET x;\n"
		got, _ := runOK(t, in, true)
		lines := strings.Count(pre, "\n")
		wantOut(t, in, got, strings.Repeat(prompt, lines)+prompt+"parse error at 1:1: unexpected \"SELET\"\n"+prompt)
	}
}

// Acceptance 6: in the middle of a statement the prompt stays `   ...> `.
func TestReplBlankLinesMidStatement(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\nSELECT a\n\n   \n-- note\nFROM t;\n"
	got, _ := runOK(t, in, true)
	wantOut(t, in, got, prompt+"CREATE TABLE\n"+prompt+cont+cont+cont+cont+"a\n-\n(0 rows)\n"+prompt)
}

// Blank lines kept inside a buffer count for positions in it.
func TestReplBlankLinesMidStatementPosition(t *testing.T) {
	in := "SELECT a\n\nFRM t;\n"
	got, _ := runOK(t, in, true)
	wantOut(t, in, got, prompt+cont+cont+"parse error at 3:1: unexpected \"FRM\"\n"+prompt)
}

// Acceptance 7: positions are relative to the statement's buffer, and later
// lines still run.
func TestReplParseErrorPositions(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\nINSERT INTO t VALUES (5);\nSELET * FROM t;\nSELECT *\nFRM t;\nSELECT a FROM t;\n"
	got, _ := runOK(t, in, true)
	wantOut(t, in, got, prompt+"CREATE TABLE\n"+prompt+"INSERT 1\n"+
		prompt+"parse error at 1:1: unexpected \"SELET\"\n"+
		prompt+cont+"parse error at 2:1: unexpected \"FRM\"\n"+
		prompt+"a\n-\n5\n(1 row)\n"+prompt)
}

// A second statement on the same line has its column within the buffer.
func TestReplParseErrorSecondOnLine(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\nCREATE TABLE u (a INTEGER); SELET 1;\n"
	got, e := runOK(t, in, true)
	wantOut(t, in, got, prompt+"CREATE TABLE\n"+prompt+"CREATE TABLE\nparse error at 1:29: unexpected \"SELET\"\n"+prompt)
	wantTable(t, e, "u")
}

// REPL SQL errors of other kinds are written to out; Run still returns nil.
func TestReplSQLErrorsAreOutput(t *testing.T) {
	in := "SELECT * FROM nope;\nCREATE TABLE t (a INTEGER);\nINSERT INTO t VALUES ('x');\n"
	got, _ := runOK(t, in, true)
	wantOut(t, in, got, prompt+"bind error: table \"nope\" does not exist\n"+prompt+"CREATE TABLE\n"+
		prompt+"type error: column \"a\" is INTEGER but the value is TEXT\n"+prompt)
}

// Acceptance 8: `.exit;` prints no Result and stops reading: nothing after
// it on its line or later lines runs, and no further prompt is written.
func TestReplExit(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\n.exit;\nCREATE TABLE u (a INTEGER);\nSELET;\n"
	got, e := runOK(t, in, true)
	wantOut(t, in, got, prompt+"CREATE TABLE\n"+prompt)
	wantTable(t, e, "t")
	wantNoTable(t, e, "u")
}

func TestReplExitSameLine(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER); .exit; CREATE TABLE u (a INTEGER);\nCREATE TABLE v (a INTEGER);\n"
	got, e := runOK(t, in, true)
	wantOut(t, in, got, prompt+"CREATE TABLE\n")
	wantNoTable(t, e, "u")
	wantNoTable(t, e, "v")
}

func TestReplExitAfterMultiLine(t *testing.T) {
	in := "CREATE TABLE t\n(a INTEGER); .exit;\nCREATE TABLE u (a INTEGER);\n"
	got, e := runOK(t, in, true)
	wantOut(t, in, got, prompt+cont+"CREATE TABLE\n")
	wantNoTable(t, e, "u")
}

// Run stops reading after `.exit;`: a reader that fails after the exit line
// is never reached, so Run returns nil.
func TestReplExitStopsReading(t *testing.T) {
	e := engine.New()
	r := &failAfter{data: ".exit;\n", err: errors.New("read past .exit")}
	var out strings.Builder
	if err := cli.Run(e, r, &out, true); err != nil {
		t.Fatalf("Run error %v, want nil: it must stop reading after .exit;", err)
	}
	wantOut(t, ".exit;\n", out.String(), prompt)
}

// Acceptance 8: input ending with an empty buffer returns nil with nothing
// after the last prompt.
func TestReplEOFEmptyBuffer(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\n"
	got, _ := runOK(t, in, true)
	wantOut(t, in, got, prompt+"CREATE TABLE\n"+prompt)
}

func TestReplEOFAfterBlankLine(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\n\n-- bye\n"
	got, _ := runOK(t, in, true)
	wantOut(t, in, got, prompt+"CREATE TABLE\n"+prompt+prompt+prompt)
}

// Acceptance 8: input ending inside a statement prints the unterminated
// error. With a final "\n" the third prompt is written before EOF is read.
func TestReplEOFInsideStatement(t *testing.T) {
	in := "SELECT *\nFROM t\n"
	got, _ := runOK(t, in, true)
	wantOut(t, in, got, prompt+cont+cont+"parse error at 1:1: unterminated statement\n")
}

// Acceptance 8, the exact input "SELECT *\nFROM t": the step doesn't say
// whether a prompt follows a last line without "\n", so either is accepted;
// nothing may follow the error.
func TestReplEOFInsideStatementNoNewline(t *testing.T) {
	in := "SELECT *\nFROM t"
	got, _ := runOK(t, in, true)
	tail := "parse error at 1:1: unterminated statement\n"
	if got != prompt+cont+tail && got != prompt+cont+cont+tail {
		t.Fatalf("input %q\n got %q\n want %q (optionally with one more %q before the error)", in, got, prompt+cont+tail, cont)
	}
}

// The unterminated statement at EOF is not run.
func TestReplEOFInsideStatementNotRun(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER)\n"
	got, e := runOK(t, in, true)
	wantOut(t, in, got, prompt+cont+"parse error at 1:1: unterminated statement\n")
	wantNoTable(t, e, "t")
}

// Acceptance 8: a last line without "\n" runs. Whether a prompt follows it
// is left open by the step, so either is accepted.
func TestReplLastLineWithoutNewline(t *testing.T) {
	e := engine.New()
	if rs := e.Execute("CREATE TABLE t (a INTEGER); INSERT INTO t VALUES (8);"); rs[1].Err != nil {
		t.Fatal(rs[1].Err)
	}
	in := "SELECT * FROM t;"
	got, err := run(t, e, in, true)
	if err != nil {
		t.Fatalf("Run error %v", err)
	}
	body := "a\n-\n8\n(1 row)\n"
	if got != prompt+body && got != prompt+body+prompt {
		t.Fatalf("input %q\n got %q\n want %q (optionally followed by %q)", in, got, prompt+body, prompt)
	}
}

func TestReplLastLineWithoutNewlineCreates(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\nCREATE TABLE u (a INTEGER);"
	got, e := runOK(t, in, true)
	if !strings.HasPrefix(got, prompt+"CREATE TABLE\n"+prompt+"CREATE TABLE\n") {
		t.Fatalf("got %q", got)
	}
	wantTable(t, e, "u")
}

// The REPL gives the same output however the reader splits its input.
func TestReplOneByteReader(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\nSELECT *\nFROM t;\n"
	var out strings.Builder
	if err := cli.Run(engine.New(), iotest.OneByteReader(strings.NewReader(in)), &out, true); err != nil {
		t.Fatalf("Run error %v", err)
	}
	wantOut(t, in, out.String(), "lusql> CREATE TABLE\nlusql>    ...> a\n-\n(0 rows)\nlusql> ")
}

// The REPL writes each prompt before it reads the next line: when the reader
// is asked for line 2, the output for line 1 and the next prompt are there.
func TestReplPromptBeforeRead(t *testing.T) {
	var out strings.Builder
	r2 := &checkingReader{t: t, out: &out, lines: []string{"CREATE TABLE t (a INTEGER);\n", "SELECT a\n", "FROM t;\n"},
		before: []string{prompt, prompt + "CREATE TABLE\n" + prompt, prompt + "CREATE TABLE\n" + prompt + cont}}
	if err := cli.Run(engine.New(), r2, &out, true); err != nil {
		t.Fatalf("Run error %v", err)
	}
	wantOut(t, "", out.String(), prompt+"CREATE TABLE\n"+prompt+cont+"a\n-\n(0 rows)\n"+prompt)
}

// checkingReader hands out one line per Read and, before each, checks that
// out already holds before[i]. A Run that reads ahead in bigger chunks still
// passes, because each line is only handed out once asked for.
type checkingReader struct {
	t      *testing.T
	out    *strings.Builder
	lines  []string
	before []string
	i      int
}

func (r *checkingReader) Read(p []byte) (int, error) {
	if r.i >= len(r.lines) {
		return 0, io.EOF
	}
	if got := r.out.String(); got != r.before[r.i] {
		r.t.Errorf("before reading line %d, out = %q, want %q", r.i+1, got, r.before[r.i])
	}
	n := copy(p, r.lines[r.i])
	if n < len(r.lines[r.i]) {
		r.lines[r.i] = r.lines[r.i][n:]
		return n, nil
	}
	r.i++
	return n, nil
}

// ---------------------------------------------------------------- 1 MiB lines

const mib = 1 << 20

// bigText is a 1 MiB TEXT value whose bytes vary, so a truncated or shifted
// copy differs from it.
func bigText() string {
	var b strings.Builder
	b.Grow(mib)
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	for i := 0; b.Len() < mib; i++ {
		b.WriteByte(alphabet[(i*7+i/61)%len(alphabet)])
	}
	return b.String()
}

// Acceptance 9: a 1 MiB line is stored and read back whole, in both modes.
func TestRunOneMiBLine(t *testing.T) {
	big := bigText()
	in := "CREATE TABLE big (s TEXT);\nINSERT INTO big VALUES ('" + big + "');\nSELECT s FROM big;\n"
	table := "s\n" + strings.Repeat("-", mib) + "\n" + big + "\n(1 row)\n"
	for _, interactive := range []bool{false, true} {
		got, e := runOK(t, in, interactive)
		want := "CREATE TABLE\nINSERT 1\n" + table
		if interactive {
			want = prompt + "CREATE TABLE\n" + prompt + "INSERT 1\n" + prompt + table + prompt
		}
		if got != want {
			t.Errorf("interactive=%v: output of %d bytes differs from the expected %d bytes", interactive, len(got), len(want))
		}
		rs := e.Execute("SELECT s FROM big;")
		if rs[0].Err != nil || len(rs[0].Rows) != 1 || rs[0].Rows[0][0].S != big {
			t.Errorf("interactive=%v: stored value is not the 1 MiB literal (err %v, %d rows)", interactive, rs[0].Err, len(rs[0].Rows))
		}
	}
}

// ---------------------------------------------------------------- I/O errors

// failAfter returns data, then err on every later Read.
type failAfter struct {
	data string
	err  error
}

func (r *failAfter) Read(p []byte) (int, error) {
	if r.data == "" {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// dataAndErr returns all its data together with err in one Read.
type dataAndErr struct {
	data string
	err  error
}

func (r *dataAndErr) Read(p []byte) (int, error) {
	if r.data == "" {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	if r.data == "" {
		return n, r.err
	}
	return n, nil
}

// Acceptance 10: a read error after some data makes Run return non-nil, in
// both modes.
func TestRunReadError(t *testing.T) {
	boom := errors.New("boom")
	inputs := []string{"", "CREATE TABLE t (a INTEGER);\n", "SELECT *\n", "CREATE TABLE t (a INTEGER);"}
	for _, interactive := range []bool{false, true} {
		for _, data := range inputs {
			var out strings.Builder
			if err := cli.Run(engine.New(), &failAfter{data: data, err: boom}, &out, interactive); err == nil {
				t.Errorf("interactive=%v, data %q then a read error: Run returned nil", interactive, data)
			}
			out.Reset()
			if err := cli.Run(engine.New(), &dataAndErr{data: data, err: boom}, &out, interactive); err == nil {
				t.Errorf("interactive=%v, data %q with a read error in the same Read: Run returned nil", interactive, data)
			}
			out.Reset()
			if err := cli.Run(engine.New(), iotest.TimeoutReader(strings.NewReader(data+"\n"+data)), &out, interactive); err == nil {
				t.Errorf("interactive=%v, TimeoutReader over %q: Run returned nil", interactive, data)
			}
		}
	}
}

// limitWriter accepts up to n bytes in total, then fails.
type limitWriter struct {
	n   int
	buf strings.Builder
}

var errWrite = errors.New("write failed")

func (w *limitWriter) Write(p []byte) (int, error) {
	if len(p) <= w.n {
		w.n -= len(p)
		w.buf.Write(p)
		return len(p), nil
	}
	k := w.n
	w.buf.Write(p[:k])
	w.n = 0
	return k, errWrite
}

// Acceptance 10: a write error makes Run return non-nil, in both modes,
// wherever in the output it happens.
func TestRunWriteError(t *testing.T) {
	in := "CREATE TABLE t (a INTEGER);\nINSERT INTO t VALUES (1);\nSELECT a FROM t;\n"
	cases := []struct {
		interactive bool
		limits      []int
	}{
		// script output: "CREATE TABLE\nINSERT 1\na\n-\n1\n(1 row)\n" (36 bytes)
		{false, []int{0, 5, 12, 13, 21, 22, 35}},
		// REPL (64 bytes): around each prompt and each Result, up to the last prompt
		{true, []int{0, 6, 7, 19, 20, 26, 27, 35, 36, 42, 43, 56, 57, 63}},
	}
	for _, c := range cases {
		total := len(mustRun(t, in, c.interactive))
		for _, n := range c.limits {
			if n >= total {
				t.Fatalf("limit %d is not below the full output length %d", n, total)
			}
			w := &limitWriter{n: n}
			if err := cli.Run(engine.New(), strings.NewReader(in), w, c.interactive); err == nil {
				t.Errorf("interactive=%v, writer failing after %d of %d bytes: Run returned nil", c.interactive, n, total)
			}
		}
	}
}

// A script with errors as output only fails on writing them, not because
// they are SQL errors.
func TestRunWriteErrorOnSQLError(t *testing.T) {
	for _, interactive := range []bool{false, true} {
		w := &limitWriter{n: 7}
		if err := cli.Run(engine.New(), strings.NewReader("SELECT * FROM nope;\n"), w, interactive); err == nil {
			t.Errorf("interactive=%v: writing the error line failed but Run returned nil", interactive)
		}
	}
}

func mustRun(t *testing.T, in string, interactive bool) string {
	t.Helper()
	got, _ := runOK(t, in, interactive)
	return got
}
