package parser_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"lusql/internal/ast"
	"lusql/internal/dberr"
	"lusql/internal/parser"
)

// Compile-time checks of the interface: DropTable is a value that implements
// the sealed ast.Statement, and Result has the named fields.
var (
	_ ast.Statement = ast.DropTable{}
	_               = parser.Result{Stmt: ast.DropTable{}, Err: nil}
)

// want is one expected Result: either a DropTable statement (ok) or a
// ParseError at line:col whose Msg contains every string in msg.
type want struct {
	ok        bool
	stmt      ast.DropTable
	line, col int
	msg       []string
}

func drop(name string) want { return want{ok: true, stmt: ast.DropTable{Name: name}} }
func dropIfEx(name string) want {
	return want{ok: true, stmt: ast.DropTable{Name: name, IfExists: true}}
}
func perr(line, col int, msg ...string) want {
	return want{line: line, col: col, msg: msg}
}

func describe(r parser.Result) string {
	return fmt.Sprintf("{Stmt: %#v, Err: %v}", r.Stmt, r.Err)
}

// checkResult compares one Result against w.
func checkResult(t *testing.T, src string, i int, r parser.Result, w want) {
	t.Helper()
	if w.ok {
		if r.Err != nil {
			t.Errorf("ParseScript(%q)[%d]: want %#v, got error %v", src, i, w.stmt, r.Err)
			return
		}
		// Interface comparison: Stmt must be the value ast.DropTable (not a
		// pointer) and equal field by field.
		if r.Stmt != ast.Statement(w.stmt) {
			t.Errorf("ParseScript(%q)[%d]: want Stmt %#v, got %s", src, i, w.stmt, describe(r))
		}
		return
	}
	if r.Stmt != nil {
		t.Errorf("ParseScript(%q)[%d]: want Stmt nil on error, got %s", src, i, describe(r))
	}
	if r.Err == nil {
		t.Errorf("ParseScript(%q)[%d]: want ParseError at %d:%d, got Err nil (%s)", src, i, w.line, w.col, describe(r))
		return
	}
	var pe *dberr.ParseError
	if !errors.As(r.Err, &pe) {
		t.Errorf("ParseScript(%q)[%d]: want *dberr.ParseError, got %T: %v", src, i, r.Err, r.Err)
		return
	}
	if pe.Line != w.line || pe.Col != w.col {
		t.Errorf("ParseScript(%q)[%d]: want ParseError at %d:%d, got %d:%d (%q)", src, i, w.line, w.col, pe.Line, pe.Col, pe.Msg)
	}
	for _, m := range w.msg {
		if !strings.Contains(pe.Msg, m) {
			t.Errorf("ParseScript(%q)[%d]: Msg %q does not contain %q", src, i, pe.Msg, m)
		}
	}
}

// expect runs ParseScript(src) and checks the whole result list.
func expect(t *testing.T, src string, ws ...want) {
	t.Helper()
	got := parser.ParseScript(src)
	if len(got) != len(ws) {
		var b strings.Builder
		for _, r := range got {
			b.WriteString("\n  " + describe(r))
		}
		t.Errorf("ParseScript(%q): want %d results, got %d:%s", src, len(ws), len(got), b.String())
		return
	}
	for i := range ws {
		checkResult(t, src, i, got[i], ws[i])
	}
}

// ---- Acceptance 1: DROP TABLE [IF EXISTS] ----

func TestDropTableExamples(t *testing.T) {
	expect(t, "DROP TABLE users;", drop("users"))
	expect(t, "drop table if exists Users;", dropIfEx("users"))
}

func TestDropTableCaseFoldingAndNames(t *testing.T) {
	cases := []struct {
		src string
		w   want
	}{
		{"DROP TABLE USERS;", drop("users")},
		{"Drop Table MiXeD_1;", drop("mixed_1")},
		{"dRoP tAbLe If ExIsTs City_ID;", dropIfEx("city_id")},
		{"DROP TABLE _;", drop("_")},
		{"DROP TABLE _x9;", drop("_x9")},
		{"DROP TABLE a5;", drop("a5")},
		{"DROP TABLE plan;", drop("plan")}, // not reserved
		{"DROP TABLE exit;", drop("exit")}, // not reserved
		{"DROP TABLE int;", drop("int")},   // not reserved
		{"DROP TABLE IF EXISTS t;", dropIfEx("t")},
		{"DROP TABLE t;", drop("t")},
		{"DROP TABLE a_very_long_table_name_with_digits_0123456789;", drop("a_very_long_table_name_with_digits_0123456789")},
		// No whitespace needed before ';'; extra whitespace and comments anywhere.
		{"  DROP\tTABLE\r\n IF -- c\n EXISTS   x  ;", dropIfEx("x")},
	}
	for _, c := range cases {
		expect(t, c.src, c.w)
	}
}

// ---- Acceptance 2: empty input gives no results ----

func TestEmptyInputsGiveNoResults(t *testing.T) {
	for _, src := range []string{
		"",
		" ",
		"\n",
		" \t\r\n  \n",
		"-- DROP TABLE a;\n",
		"-- DROP TABLE a;",
		"--",
		"-- x\n-- ;\n   -- 'a;\n",
		"\n\n-- one\n\t-- two ; three\n",
	} {
		got := parser.ParseScript(src)
		if len(got) != 0 {
			t.Errorf("ParseScript(%q): want 0 results, got %d: %v", src, len(got), got)
		}
	}
}

// ---- Acceptance 3: several statements, spanning lines, comments ----

func TestSeveralStatementsInSourceOrder(t *testing.T) {
	expect(t, "DROP TABLE a; DROP TABLE b; DROP TABLE IF EXISTS c;",
		drop("a"), drop("b"), dropIfEx("c"))
	expect(t, "DROP TABLE z;DROP TABLE y;DROP TABLE x;",
		drop("z"), drop("y"), drop("x"))
	expect(t, "DROP TABLE a;\nDROP TABLE a;\n", drop("a"), drop("a"))
}

func TestStatementSpansLines(t *testing.T) {
	expect(t, "DROP\nTABLE\n  t\n;", drop("t"))
	expect(t, "DROP\n\nTABLE\nIF\nEXISTS\n\n  t\n\n;\nDROP TABLE u;", dropIfEx("t"), drop("u"))
}

func TestSemicolonInCommentDoesNotEndStatement(t *testing.T) {
	expect(t, "DROP TABLE -- ;\n t;", drop("t"))
	expect(t, "DROP -- ; ; ;\nTABLE -- DROP TABLE x;\n IF EXISTS -- ;\n t -- ;\n;", dropIfEx("t"))
}

func TestTrailingWhitespaceAndCommentsAddNoResult(t *testing.T) {
	expect(t, "DROP TABLE a;   ", drop("a"))
	expect(t, "DROP TABLE a;\n", drop("a"))
	expect(t, "DROP TABLE a; -- DROP TABLE b;", drop("a"))
	expect(t, "DROP TABLE a;\n-- x\n\t-- DROP TABLE c\n\n", drop("a"))
	expect(t, "-- head\nDROP TABLE a; DROP TABLE b; -- tail ;\n", drop("a"), drop("b"))
}

// ---- Acceptance 4: Stmt nil and *dberr.ParseError on failure ----
// (checkResult asserts this for every expected error in this file.)

func TestFailedResultHasNilStmtAndParseError(t *testing.T) {
	for _, src := range []string{"DROP TABLE;", "FOO;", ";", "DROP TABLE", "DROP TABLE a!;", "DROP TABLE 'a;"} {
		got := parser.ParseScript(src)
		if len(got) != 1 {
			t.Errorf("ParseScript(%q): want 1 result, got %d", src, len(got))
			continue
		}
		r := got[0]
		if r.Stmt != nil {
			t.Errorf("ParseScript(%q): Stmt = %#v, want nil", src, r.Stmt)
		}
		var pe *dberr.ParseError
		if !errors.As(r.Err, &pe) {
			t.Errorf("ParseScript(%q): Err = %v (%T), want a *dberr.ParseError", src, r.Err, r.Err)
		}
	}
}

func TestSuccessfulResultHasNilErr(t *testing.T) {
	got := parser.ParseScript("DROP TABLE a; DROP TABLE IF EXISTS b;")
	if len(got) != 2 {
		t.Fatalf("want 2 results, got %d", len(got))
	}
	for i, r := range got {
		if r.Err != nil {
			t.Errorf("[%d]: Err = %v, want nil", i, r.Err)
		}
		if r.Stmt == nil {
			t.Errorf("[%d]: Stmt = nil", i)
		}
	}
}

// ---- Acceptance 5: error at the offending token ----

func TestDropSyntaxErrorsFromStep(t *testing.T) {
	cases := []struct {
		src       string
		line, col int
		msg       []string
	}{
		{"DROP TABLE;", 1, 11, []string{";"}},
		{"DROP TABLE a b;", 1, 14, []string{"b"}},
		{"DROP TABLE IF a;", 1, 15, []string{"a"}},
		{"DROP TABLE IF EXISTS;", 1, 21, []string{";"}},
		{"DROP TABLE a, b;", 1, 13, []string{","}},
		{"DROP TABLE select;", 1, 12, []string{"select"}},
		{"DROP TABLE 'a';", 1, 12, nil},
		{"DROP INDEX i;", 1, 6, []string{"INDEX"}},
		{"DROP t;", 1, 6, []string{"t"}},
	}
	for _, c := range cases {
		expect(t, c.src, perr(c.line, c.col, c.msg...))
	}
}

func TestDropSyntaxErrorsMore(t *testing.T) {
	cases := []struct {
		src       string
		line, col int
		msg       []string
	}{
		{"DROP;", 1, 5, []string{";"}},
		{"DROP TABLE IF;", 1, 14, []string{";"}},
		{"DROP TABLE EXISTS a;", 1, 12, []string{"EXISTS"}},
		{"DROP TABLE exists;", 1, 12, []string{"exists"}},
		{"DROP TABLE if;", 1, 14, []string{";"}},
		{"DROP TABLE IF EXISTS IF EXISTS a;", 1, 22, []string{"IF"}},
		{"DROP TABLE IF EXISTS a b;", 1, 24, []string{"b"}},
		{"DROP TABLE IF IF EXISTS a;", 1, 15, []string{"IF"}},
		{"DROP TABLE a IF EXISTS;", 1, 14, []string{"IF"}},
		{"DROP TABLE TABLE a;", 1, 12, []string{"TABLE"}},
		{"DROP TABLE Select;", 1, 12, []string{"Select"}},
		{"DROP TABLE NULL;", 1, 12, []string{"NULL"}},
		{"DROP TABLE limit;", 1, 12, []string{"limit"}}, // §5 reserved word
		{"DROP TABLE t.x;", 1, 13, []string{"."}},
		{"DROP TABLE t(x);", 1, 13, []string{"("}},
		{"DROP TABLE 5;", 1, 12, []string{"5"}},
		{"DROP TABLE -5;", 1, 12, []string{"-5"}},
		{"DROP TABLE 5abc;", 1, 12, []string{"5"}},
		{"DROP TABLE 99999999999999999999;", 1, 12, []string{"99999999999999999999"}},
		{"DROP TABLE a 'x';", 1, 14, nil},
		{"DROP TABLE a 5;", 1, 14, []string{"5"}},
		{"DROP TABLE a DROP TABLE b;", 1, 14, []string{"DROP"}},
		{"DROP TABLE *;", 1, 12, []string{"*"}},
		{"DROP TABLE a <>;", 1, 14, []string{"<>"}},
		{"DROP TABLE >= a;", 1, 12, []string{">="}},
		{"DROP Tables a;", 1, 6, []string{"Tables"}},
		{"DROP DROP TABLE a;", 1, 6, []string{"DROP"}},
		{"DROP IF EXISTS TABLE a;", 1, 6, []string{"IF"}},
		{"DROP COLUMN a;", 1, 6, []string{"COLUMN"}},
		{"DROP 'x';", 1, 6, nil},
		{"DROP\nTABLE\n  a\n  b;", 4, 3, []string{"b"}},
	}
	for _, c := range cases {
		expect(t, c.src, perr(c.line, c.col, c.msg...))
	}
}

func TestStatementsStartingWithNoStatementWord(t *testing.T) {
	cases := []struct {
		src string
		msg string
	}{
		{"SELET * FROM users;", "SELET"},
		{"FOO;", "FOO"},
		{"5;", "5"},
		{"SeLeT a;", "SeLeT"},
		{"foo bar;", "foo"},
		{"TABLE a;", "TABLE"},
		{"WHERE a = 1;", "WHERE"},
		{"IF EXISTS a;", "IF"},
		{"BEGIN;", "BEGIN"}, // §5: no transactions
		{"commit;", "commit"},
		{"exit;", "exit"},
		{"plan;", "plan"},
		{"-5;", "-5"},
		{"(;", "("},
		{"*;", "*"},
		{"=;", "="},
		{"<= x;", "<="},
		{",;", ","},
		{"!;", "!"},
		{"é;", "é"},
	}
	for _, c := range cases {
		expect(t, c.src, perr(1, 1, c.msg))
	}
	expect(t, "'a';", perr(1, 1))
	expect(t, "  \n -- c\n\t FOO;", perr(3, 3, "FOO"))
}

// ---- Acceptance 6: recovery after an error ----

func TestRecoveryFromStep(t *testing.T) {
	expect(t, "DROP TABLE; DROP TABLE b;", perr(1, 11), drop("b"))
	expect(t, "DROP TABLE a b c; DROP TABLE d;", perr(1, 14), drop("d"))
}

func TestRecoveryMore(t *testing.T) {
	// Error in the middle of three statements.
	expect(t, "DROP TABLE a; FOO; DROP TABLE b;", drop("a"), perr(1, 15, "FOO"), drop("b"))
	expect(t, "DROP TABLE a; DROP x; DROP TABLE IF EXISTS b;", drop("a"), perr(1, 20, "x"), dropIfEx("b"))
	// Several errors in a row, each its own result.
	expect(t, "FOO; BAR; 5;", perr(1, 1, "FOO"), perr(1, 6, "BAR"), perr(1, 11, "5"))
	// Error followed by many tokens before the ';' gives one result only.
	expect(t, "DROP TABLE a b c d e f g h; DROP TABLE z;", perr(1, 14, "b"), drop("z"))
	expect(t, "SELET * FROM users WHERE a = 1; DROP TABLE x;", perr(1, 1, "SELET"), drop("x"))
	// A ';' inside a string or comment after the error does not end the statement.
	expect(t, "DROP TABLE a b 'x;y'; DROP TABLE c;", perr(1, 14, "b"), drop("c"))
	expect(t, "DROP TABLE a b -- ;\n c; DROP TABLE d;", perr(1, 14, "b"), drop("d"))
	expect(t, "FOO -- ; DROP TABLE a;\nDROP TABLE b; DROP TABLE c;", perr(1, 1, "FOO"), drop("c"))
	// Error that spans lines before its ';'.
	expect(t, "DROP TABLE a b\nc\nd;\nDROP TABLE e;", perr(1, 14, "b"), drop("e"))
	// An error then an empty statement: each ';' ends one statement.
	expect(t, "DROP TABLE a b;;", perr(1, 14, "b"), perr(1, 16))
	// The error is at the ';' itself, and parsing resumes right after it.
	expect(t, "DROP TABLE;DROP TABLE b;", perr(1, 11), drop("b"))
	expect(t, "DROP;DROP TABLE;DROP TABLE IF EXISTS;DROP TABLE ok;",
		perr(1, 5), perr(1, 16), perr(1, 37), drop("ok"))
}

// ---- Acceptance 7: illegal tokens and unterminated strings ----

func TestIllegalTokenFromStep(t *testing.T) {
	expect(t, "DROP TABLE a!; DROP TABLE b;", perr(1, 13, "!"), drop("b"))
}

func TestIllegalTokensMore(t *testing.T) {
	cases := []struct {
		src       string
		line, col int
		msg       string
	}{
		{"DROP TABLE !a;", 1, 12, "!"},
		{"DROP ! TABLE a;", 1, 6, "!"},
		{"DROP TABLE a@;", 1, 13, "@"},
		{"DROP TABLE a+;", 1, 13, "+"},
		{"DROP TABLE \"a\";", 1, 12, "\""},
		{"DROP TABLE - a;", 1, 12, "-"},
		{"DROP TABLE é;", 1, 12, "é"},
		{"DROP TABLE ab#c;", 1, 14, "#"},
		{"DROP TABLE a / b;", 1, 14, "/"},
		{"DROP TABLE IF EXISTS a?;", 1, 23, "?"},
	}
	for _, c := range cases {
		expect(t, c.src+" DROP TABLE z;", perr(c.line, c.col, c.msg), drop("z"))
	}
	// An illegal invalid-UTF-8 byte is reported at its column (no Msg check).
	expect(t, "DROP TABLE \xff; DROP TABLE z;", perr(1, 12), drop("z"))
	// A non-printable character (NUL) likewise: Msg may escape it (notes:
	// Messages), so only the position is checked.
	expect(t, "DROP TABLE \x00; DROP TABLE z;", perr(1, 12), drop("z"))
	expect(t, "\x00 DROP TABLE a; DROP TABLE z;", perr(1, 1), drop("z"))
	// Columns count characters, not bytes: é is one column.
	expect(t, "DROP TABLE é é; DROP TABLE z;", perr(1, 12, "é"), drop("z"))
}

func TestUnterminatedStringFromStep(t *testing.T) {
	expect(t, "DROP TABLE 'a; DROP TABLE b;", perr(1, 12, "unterminated"))
}

func TestUnterminatedStringsMore(t *testing.T) {
	expect(t, "'abc", perr(1, 1, "unterminated"))
	expect(t, "'", perr(1, 1, "unterminated"))
	expect(t, "DROP TABLE a; DROP TABLE 'x", drop("a"), perr(1, 26, "unterminated"))
	expect(t, "DROP TABLE a; '; DROP TABLE b;\nDROP TABLE c;", drop("a"), perr(1, 15, "unterminated"))
	expect(t, "DROP 'it''s; x", perr(1, 6, "unterminated"))
	expect(t, "DROP TABLE a;\nDROP\n  TABLE\n    'x;\n;\n", drop("a"), perr(4, 5, "unterminated"))
	// An earlier error in the statement wins over a later unterminated string.
	expect(t, "DROP TABLE a b 'x; y", perr(1, 14, "b"))
}

// ---- Acceptance 8: unterminated statement ----

func TestUnterminatedStatementFromStep(t *testing.T) {
	expect(t, "DROP TABLE a; DROP TABLE b", drop("a"), perr(1, 15, "unterminated"))
	expect(t, "DROP TABLE", perr(1, 1, "unterminated"))
	expect(t, "\n\n  DROP TABLE a -- none\n", perr(3, 3, "unterminated"))
	expect(t, "DROP TABLE a b", perr(1, 14, "b"))
}

func TestUnterminatedStatementMore(t *testing.T) {
	cases := []struct {
		src       string
		line, col int
	}{
		{"DROP", 1, 1},
		{"DROP TABLE IF", 1, 1},
		{"DROP TABLE IF EXISTS", 1, 1},
		{"DROP TABLE IF EXISTS a", 1, 1},
		{"drop table a", 1, 1},
		{"DROP TABLE a\n", 1, 1},
		{"DROP TABLE a -- ;", 1, 1},
		{"\tDROP TABLE a", 1, 2},
		{"DROP TABLE a; DROP", 1, 15},
		{"DROP TABLE a;\nDROP TABLE IF", 2, 1},
		{"DROP TABLE a; -- x\n   DROP\nTABLE b", 2, 4},
	}
	for _, c := range cases {
		got := parser.ParseScript(c.src)
		if len(got) == 0 {
			t.Errorf("ParseScript(%q): no results", c.src)
			continue
		}
		checkResult(t, c.src, len(got)-1, got[len(got)-1], perr(c.line, c.col, "unterminated"))
	}
	expect(t, "DROP TABLE a; DROP TABLE IF", drop("a"), perr(1, 15, "unterminated"))
	// An earlier error in the unfinished statement is its only result.
	expect(t, "DROP TABLE a; DROP x", drop("a"), perr(1, 20, "x"))
	expect(t, "DROP TABLE a; FOO", drop("a"), perr(1, 15, "FOO"))
	expect(t, "DROP TABLE a!", perr(1, 13, "!"))
	expect(t, "DROP TABLE IF EXISTS a b c -- x\n", perr(1, 24, "b"))
	// The unterminated rule covers a statement that would be complete but for
	// the ';', and its error comes after the earlier results.
	expect(t, "DROP TABLE; DROP TABLE b", perr(1, 11), perr(1, 13, "unterminated"))
}

// ---- Acceptance 9: empty statements ----

func TestEmptyStatementFromStep(t *testing.T) {
	expect(t, ";", perr(1, 1))
	expect(t, "DROP TABLE a;;", drop("a"), perr(1, 14))
	expect(t, "DROP TABLE a; -- c\n ;", drop("a"), perr(2, 2))
}

func TestEmptyStatementMore(t *testing.T) {
	expect(t, ";;", perr(1, 1), perr(1, 2))
	expect(t, "; ;\n;", perr(1, 1), perr(1, 3), perr(2, 1))
	expect(t, "  -- c ;\n\t;", perr(2, 2))
	expect(t, ";DROP TABLE a;", perr(1, 1), drop("a"))
	expect(t, "DROP TABLE a; ; DROP TABLE b;", drop("a"), perr(1, 15), drop("b"))
	expect(t, "DROP TABLE a;\n\n;\nDROP TABLE b", drop("a"), perr(3, 1), perr(4, 1, "unterminated"))
}

// ---- Acceptance 10: script-relative positions ----

func TestScriptRelativePositionFromStep(t *testing.T) {
	expect(t, "DROP TABLE a;\n\n\tDROP TABLE b c;", drop("a"), perr(3, 15, "c"))
}

func TestScriptRelativePositionsMore(t *testing.T) {
	// Second statement on the same line.
	expect(t, "DROP TABLE a; DROP TABLE b c;", drop("a"), perr(1, 28, "c"))
	expect(t, "DROP TABLE a; DROP TABLE b c", drop("a"), perr(1, 28, "c"))
	// \r\n is one line break; a lone \r is a column.
	expect(t, "DROP TABLE a;\r\nDROP TABLE b c;", drop("a"), perr(2, 14, "c"))
	// Columns count characters (é is one), both in a comment and in a string.
	expect(t, "-- ééé\nDROP TABLE a b;", perr(2, 14, "b"))
	expect(t, "DROP TABLE 'é'; DROP TABLE a b;", perr(1, 12), perr(1, 30, "b"))
	expect(t, "-- é;\nDROP TABLE a; DROP TABLE é b;", drop("a"), perr(2, 26, "é"))
	// Errors on several lines.
	expect(t, "FOO;\n  BAR;\n\n\t\tDROP TABLE;",
		perr(1, 1, "FOO"), perr(2, 3, "BAR"), perr(4, 13, ";"))
	// A string spanning lines moves later positions.
	expect(t, "DROP TABLE 'x\ny;\nz' ; DROP TABLE a b;", perr(1, 12), perr(3, 19, "b"))
}

// ---- Purity: ParseScript gives the same results each time ----

func TestParseScriptIsRepeatable(t *testing.T) {
	src := "DROP TABLE a; FOO; DROP TABLE IF EXISTS b; DROP TABLE"
	a := parser.ParseScript(src)
	b := parser.ParseScript(src)
	if len(a) != len(b) || len(a) != 4 {
		t.Fatalf("lengths %d and %d, want 4", len(a), len(b))
	}
	for i := range a {
		if a[i].Stmt != b[i].Stmt || fmt.Sprint(a[i].Err) != fmt.Sprint(b[i].Err) {
			t.Errorf("[%d]: %s vs %s", i, describe(a[i]), describe(b[i]))
		}
	}
}
