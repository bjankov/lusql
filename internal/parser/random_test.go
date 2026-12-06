package parser_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"lusql/internal/ast"
	"lusql/internal/dberr"
	"lusql/internal/parser"
	"lusql/internal/tokenizer"
)

// Acceptance 11: 10000 seeded random strings. For every input: no panic;
// each Result has exactly one of Stmt and Err non-nil; a failed Result holds
// a *dberr.ParseError; len(results) follows the count rule (the number of
// Symbol ";" tokens, plus 1 if a non-EOF token follows the last one).
//
// For statements whose outcome Step 21 defines (everything except those
// starting with SELECT, INSERT, UPDATE, DELETE, CREATE, ALTER or `.`), the
// test also checks the exact Result against a model of GRAMMAR §2's
// drop_table rule, the step's recovery, empty-statement and unterminated
// rules, and the message rules from the step's notes.

var randomPieces = []string{
	// the DROP statement's words, in several cases
	"DROP", "drop", "Drop", "TABLE", "table", "TaBlE", "IF", "if", "EXISTS", "exists",
	"DROP", "TABLE", "IF EXISTS", "DROP TABLE",
	// whole statements, so that successes are common
	"DROP TABLE a;", "drop table if exists Users;", "DROP TABLE t_1;",
	// other reserved words, including statement starters
	"SELECT", "select", "INSERT", "UPDATE", "DELETE", "CREATE", "ALTER", "FROM",
	"WHERE", "INDEX", "NULL", "LIMIT", "AS", "BEGIN", "COLUMN", "INTO",
	// identifiers
	"a", "b", "Users", "t_1", "_x", "City_ID", "plan", "exit", "SELET", "foo",
	// statement ends, symbols, numbers
	";", ";", ";", ";", ",", ".", "*", "(", ")", "=", "<>", "<=", "5", "-5", "007",
	"99999999999999999999",
	// quotes, strings and comments
	"'", "'", "'a'", "'x;y'", "''", "--", "-- ;", "-- DROP TABLE a;", "-",
	// whitespace
	" ", " ", " ", "\n", "\n", "\t", "\r\n",
	// illegal characters and bytes
	"!", "@", "\"", "é", "😀", "\x00", "\xff", ".exit",
}

func randomScript(r *rand.Rand) string {
	n := r.IntN(16) // 0..15 pieces
	var b strings.Builder
	for i := 0; i < n; i++ {
		if r.IntN(4) == 0 {
			// A well-formed statement, possibly split over lines.
			sep := []string{" ", "\n", " -- ;\n", "\t"}[r.IntN(4)]
			parts := []string{"DROP", "TABLE"}
			if r.IntN(2) == 0 {
				parts = append(parts, "IF", "EXISTS")
			}
			parts = append(parts, []string{"a", "Users", "t_1", "_x", "plan"}[r.IntN(5)])
			b.WriteString(strings.Join(parts, sep) + ";")
		} else if r.IntN(12) == 0 {
			b.WriteByte(byte(r.IntN(256)))
		} else {
			b.WriteString(randomPieces[r.IntN(len(randomPieces))])
		}
		if r.IntN(10) < 7 {
			b.WriteByte(' ')
		}
	}
	return b.String()
}

// expectation is the model's outcome for one statement.
type expectation struct {
	undefined bool // starts with a word owned by a later step: invariants only
	ok        bool
	stmt      ast.DropTable
	line, col int
	msg       string // "" means: no Msg check
}

// segments splits the tokens into statements: each ends with its Symbol ";"
// or, for the last one, with the EOF token.
func segments(toks []tokenizer.Token) [][]tokenizer.Token {
	var segs [][]tokenizer.Token
	start := 0
	for i, tk := range toks {
		if tk.Kind == tokenizer.KindSymbol && tk.Text == ";" {
			segs = append(segs, toks[start:i+1])
			start = i + 1
		}
	}
	if toks[start].Kind != tokenizer.KindEOF {
		segs = append(segs, toks[start:])
	}
	return segs
}

func isWord(tk tokenizer.Token, word string) bool {
	return tk.Kind == tokenizer.KindKeyword && strings.EqualFold(tk.Text, word)
}

// msgFor is the text the step's Messages note says an error at tk must
// contain, or "" where the note pins nothing (string literals) or where the
// text is not printable (raw bytes that a message may reasonably escape).
func msgFor(tk tokenizer.Token) string {
	if tk.Kind == tokenizer.KindIllegal && strings.HasPrefix(tk.Text, "'") {
		return "unterminated"
	}
	if tk.Kind == tokenizer.KindString {
		return ""
	}
	if !utf8.ValidString(tk.Text) {
		return ""
	}
	for _, c := range tk.Text {
		if !unicode.IsPrint(c) {
			return ""
		}
	}
	return tk.Text
}

func errAt(tk tokenizer.Token, msg string) expectation {
	return expectation{line: tk.Line, col: tk.Col, msg: msg}
}

// model gives the outcome of one statement (its tokens up to and including
// its ";" or EOF).
func model(seg []tokenizer.Token) expectation {
	first := seg[0]
	if first.Kind == tokenizer.KindSymbol && first.Text == ";" {
		return errAt(first, "") // empty statement
	}
	for _, w := range []string{"SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "ALTER"} {
		if isWord(first, w) {
			return expectation{undefined: true}
		}
	}
	if first.Kind == tokenizer.KindSymbol && first.Text == "." {
		return expectation{undefined: true}
	}
	if !isWord(first, "DROP") {
		return errAt(first, msgFor(first))
	}
	// drop_table = DROP TABLE [ IF EXISTS ] ident ";"
	i := 1
	mismatch := func() expectation {
		tk := seg[i]
		if tk.Kind == tokenizer.KindEOF {
			return errAt(first, "unterminated")
		}
		return errAt(tk, msgFor(tk))
	}
	if !isWord(seg[i], "TABLE") {
		return mismatch()
	}
	i++
	ifExists := false
	if isWord(seg[i], "IF") {
		i++
		if !isWord(seg[i], "EXISTS") {
			return mismatch()
		}
		i++
		ifExists = true
	}
	if seg[i].Kind != tokenizer.KindIdent {
		return mismatch()
	}
	name := strings.ToLower(seg[i].Text)
	i++
	if !(seg[i].Kind == tokenizer.KindSymbol && seg[i].Text == ";") {
		return mismatch()
	}
	return expectation{ok: true, stmt: ast.DropTable{Name: name, IfExists: ifExists}}
}

// checkScript runs ParseScript on src and returns a description of every
// way the results break the step's rules ("" if none).
func checkScript(src string) (problems string, oks, errs int) {
	var b strings.Builder
	report := func(format string, args ...any) { fmt.Fprintf(&b, "\n  "+format, args...) }

	var results []parser.Result
	func() {
		defer func() {
			if p := recover(); p != nil {
				report("panic: %v", p)
			}
		}()
		results = parser.ParseScript(src)
	}()
	if b.Len() > 0 {
		return b.String(), 0, 0
	}

	segs := segments(tokenizer.Tokenize(src))
	if len(results) != len(segs) {
		report("got %d results, count rule says %d", len(results), len(segs))
		return b.String(), 0, 0
	}
	for i, r := range results {
		if (r.Stmt == nil) == (r.Err == nil) {
			report("[%d]: want exactly one of Stmt and Err non-nil, got %s", i, describe(r))
			continue
		}
		var pe *dberr.ParseError
		if r.Err != nil && !errors.As(r.Err, &pe) {
			report("[%d]: Err is %T (%v), want *dberr.ParseError", i, r.Err, r.Err)
			continue
		}
		e := model(segs[i])
		switch {
		case e.undefined:
		case e.ok:
			oks++
			if r.Stmt != ast.Statement(e.stmt) {
				report("[%d]: want %#v, got %s", i, e.stmt, describe(r))
			}
		default:
			errs++
			if pe == nil {
				report("[%d]: want ParseError at %d:%d, got %s", i, e.line, e.col, describe(r))
				continue
			}
			if pe.Line != e.line || pe.Col != e.col {
				report("[%d]: want ParseError at %d:%d, got %d:%d (%q)", i, e.line, e.col, pe.Line, pe.Col, pe.Msg)
			}
			if e.msg != "" && !strings.Contains(pe.Msg, e.msg) {
				report("[%d]: Msg %q does not contain %q", i, pe.Msg, e.msg)
			}
		}
	}
	return b.String(), oks, errs
}

func TestRandomScripts(t *testing.T) {
	r := rand.New(rand.NewPCG(21, 2026))
	failures, oks, errs := 0, 0, 0
	for n := 0; n < 10000; n++ {
		src := randomScript(r)
		p, o, e := checkScript(src)
		oks += o
		errs += e
		if p != "" {
			failures++
			if failures <= 10 {
				t.Errorf("ParseScript(%q):%s", src, p)
			}
		}
	}
	if failures > 10 {
		t.Errorf("... %d failing inputs in total", failures)
	}
	// The generator must exercise both outcomes heavily, or the test is weak.
	if oks < 1000 || errs < 1000 {
		t.Errorf("generator too weak: %d DropTable results and %d errors checked", oks, errs)
	}
}

// TestRandomModelAgreesWithExamples checks the model used above against
// expected values written by hand from the acceptance lines, so that a
// mistake in the model cannot hide a bug.
func TestRandomModelAgreesWithExamples(t *testing.T) {
	cases := []struct {
		src  string
		want []expectation
	}{
		{"DROP TABLE users;", []expectation{{ok: true, stmt: ast.DropTable{Name: "users"}}}},
		{"drop table if exists Users;", []expectation{{ok: true, stmt: ast.DropTable{Name: "users", IfExists: true}}}},
		{"DROP TABLE a b;", []expectation{{line: 1, col: 14, msg: "b"}}},
		{"DROP TABLE 'a; DROP TABLE b;", []expectation{{line: 1, col: 12, msg: "unterminated"}}},
		{"DROP TABLE a; DROP TABLE b", []expectation{{ok: true, stmt: ast.DropTable{Name: "a"}}, {line: 1, col: 15, msg: "unterminated"}}},
		{"DROP TABLE a b", []expectation{{line: 1, col: 14, msg: "b"}}},
		{"DROP TABLE a;;", []expectation{{ok: true, stmt: ast.DropTable{Name: "a"}}, {line: 1, col: 14}}},
		{"SELET * FROM users;", []expectation{{line: 1, col: 1, msg: "SELET"}}},
		{"DROP TABLE 'a';", []expectation{{line: 1, col: 12}}},
		{"SELECT a FROM t; .exit;", []expectation{{undefined: true}, {undefined: true}}},
		{"-- x\n", nil},
	}
	for _, c := range cases {
		segs := segments(tokenizer.Tokenize(c.src))
		if len(segs) != len(c.want) {
			t.Errorf("%q: model has %d segments, want %d", c.src, len(segs), len(c.want))
			continue
		}
		for i, s := range segs {
			if got := model(s); got != c.want[i] {
				t.Errorf("%q[%d]: model gives %+v, want %+v", c.src, i, got, c.want[i])
			}
		}
	}
}
