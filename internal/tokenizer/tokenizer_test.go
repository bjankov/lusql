package tokenizer_test

import (
	"fmt"
	"strings"
	"testing"

	"lusql/internal/tokenizer"
)

// tok is the (Kind, Text, Line:Col) view of a token the acceptance lines use.
type tok struct {
	K    tokenizer.Kind
	T    string
	L, C int
}

const (
	EOF  = tokenizer.KindEOF
	ILL  = tokenizer.KindIllegal
	KW   = tokenizer.KindKeyword
	ID   = tokenizer.KindIdent
	INT  = tokenizer.KindInt
	STR  = tokenizer.KindString
	SYM  = tokenizer.KindSymbol
	anyL = -1 // position not checked
)

func kindName(k tokenizer.Kind) string {
	switch k {
	case tokenizer.KindEOF:
		return "EOF"
	case tokenizer.KindIllegal:
		return "Illegal"
	case tokenizer.KindKeyword:
		return "Keyword"
	case tokenizer.KindIdent:
		return "Ident"
	case tokenizer.KindInt:
		return "Int"
	case tokenizer.KindString:
		return "String"
	case tokenizer.KindSymbol:
		return "Symbol"
	}
	return fmt.Sprintf("Kind(%d)", int(k))
}

func (t tok) String() string {
	return fmt.Sprintf("%s %q %d:%d", kindName(t.K), t.T, t.L, t.C)
}

func showToks(ts []tok) string {
	var b strings.Builder
	for i, t := range ts {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(t.String())
	}
	return "[" + b.String() + "]"
}

func view(ts []tokenizer.Token) []tok {
	out := make([]tok, len(ts))
	for i, t := range ts {
		out[i] = tok{t.Kind, t.Text, t.Line, t.Col}
	}
	return out
}

// expectToks checks the full token list, positions included. An expected
// token with L == anyL has its position ignored.
func expectToks(t *testing.T, input string, want ...tok) {
	t.Helper()
	got := view(tokenizer.Tokenize(input))
	ok := len(got) == len(want)
	for i := 0; ok && i < len(want); i++ {
		w, g := want[i], got[i]
		if w.K != g.K || w.T != g.T {
			ok = false
		}
		if w.L != anyL && (w.L != g.L || w.C != g.C) {
			ok = false
		}
	}
	if !ok {
		t.Errorf("Tokenize(%q)\n got  %s\n want %s", input, showToks(got), showToks(want))
	}
}

func at(k tokenizer.Kind, text string, line, col int) tok { return tok{k, text, line, col} }

// --- Acceptance 1: the example statement ------------------------------------

func TestExampleStatement(t *testing.T) {
	expectToks(t, "SELECT name FROM users WHERE age>=30;",
		at(KW, "SELECT", 1, 1),
		at(ID, "name", 1, 8),
		at(KW, "FROM", 1, 13),
		at(ID, "users", 1, 18),
		at(KW, "WHERE", 1, 24),
		at(ID, "age", 1, 30),
		at(SYM, ">=", 1, 33),
		at(INT, "30", 1, 35),
		at(SYM, ";", 1, 37),
		at(EOF, "", 1, 38),
	)
}

// --- Acceptance 2: reserved words and identifiers ---------------------------

var reservedWords = []string{
	// GRAMMAR §2 keywords
	"ADD", "ALTER", "AND", "ASC", "BETWEEN", "BIGINT", "BOOLEAN", "BTREE", "BY",
	"COLUMN", "CREATE", "DELETE", "DESC", "DROP", "EXISTS", "FALSE", "FROM",
	"HASH", "IF", "INDEX", "INSERT", "INTEGER", "INTO", "IS", "JOIN", "NOT",
	"NULL", "ON", "OR", "ORDER", "SELECT", "SET", "TABLE", "TEXT", "TRUE",
	"UPDATE", "USING", "VALUES", "VARCHAR", "WHERE",
	// GRAMMAR §5 words
	"AS", "BEGIN", "CHECK", "COMMIT", "CROSS", "DEFAULT", "DISTINCT", "FULL",
	"GROUP", "HAVING", "IN", "INNER", "KEY", "LEFT", "LIKE", "LIMIT", "NATURAL",
	"OFFSET", "OUTER", "PRIMARY", "RIGHT", "ROLLBACK", "UNIQUE",
}

func TestReservedWordListSize(t *testing.T) {
	// 40 §2 keywords + 23 §5 words, as the step's notes list them.
	if len(reservedWords) != 63 {
		t.Fatalf("test table has %d reserved words, want 63", len(reservedWords))
	}
}

// alternate case: SeLeCt
func mixedCase(w string) string {
	b := []byte(strings.ToLower(w))
	for i := 0; i < len(b); i += 2 {
		b[i] = b[i] - 'a' + 'A'
	}
	return string(b)
}

// inverse alternate case: sElEcT
func mixedCase2(w string) string {
	b := []byte(strings.ToUpper(w))
	for i := 0; i < len(b); i += 2 {
		b[i] = b[i] - 'A' + 'a'
	}
	return string(b)
}

func TestReservedWordsAnyCaseAreKeywords(t *testing.T) {
	for _, w := range reservedWords {
		lower := strings.ToLower(w)
		title := strings.ToUpper(lower[:1]) + lower[1:]
		for _, form := range []string{w, lower, title, mixedCase(w), mixedCase2(w)} {
			expectToks(t, form, at(KW, form, 1, 1), at(EOF, "", 1, 1+len(form)))
		}
	}
}

func TestReservedWordExamplesFromStep(t *testing.T) {
	for _, w := range []string{"select", "Select", "nUlL"} {
		expectToks(t, w, at(KW, w, 1, 1), at(EOF, "", 1, len(w)+1))
	}
}

func TestReservedWordsInContext(t *testing.T) {
	expectToks(t, "x AS y",
		at(ID, "x", 1, 1), at(KW, "AS", 1, 3), at(ID, "y", 1, 6), at(EOF, "", 1, 7))
	expectToks(t, "select*from t",
		at(KW, "select", 1, 1), at(SYM, "*", 1, 7), at(KW, "from", 1, 8),
		at(ID, "t", 1, 13), at(EOF, "", 1, 14))
}

func TestIdentifiers(t *testing.T) {
	for _, w := range []string{
		"users", "City_ID", "_x", "x1", "plan", "exit", "int", "bool",
		"_", "__", "a", "Z", "x_1_y", "ABC123",
	} {
		expectToks(t, w, at(ID, w, 1, 1), at(EOF, "", 1, len(w)+1))
	}
}

func TestNearMissesOfReservedWordsAreIdents(t *testing.T) {
	// A reserved word must match the whole word, not a prefix or suffix.
	for _, w := range []string{
		"selects", "selec", "select_", "_select", "select1", "fromx", "xfrom",
		"nulls", "nul", "integers", "inte", "ass", "a_s", "orders", "o", "isnull",
		"notnull", "ins", "i", "keys", "ke", "joins", "texts", "tex", "bigint2",
		"PLAN", "Exit", "boolean_", "varchar2", "true1", "false_",
	} {
		expectToks(t, w, at(ID, w, 1, 1), at(EOF, "", 1, len(w)+1))
	}
}

func TestWordsSplitOnNonWordCharacters(t *testing.T) {
	expectToks(t, "a.b",
		at(ID, "a", 1, 1), at(SYM, ".", 1, 2), at(ID, "b", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "t.select",
		at(ID, "t", 1, 1), at(SYM, ".", 1, 2), at(KW, "select", 1, 3), at(EOF, "", 1, 9))
	expectToks(t, "f(x,y)",
		at(ID, "f", 1, 1), at(SYM, "(", 1, 2), at(ID, "x", 1, 3), at(SYM, ",", 1, 4),
		at(ID, "y", 1, 5), at(SYM, ")", 1, 6), at(EOF, "", 1, 7))
	// a letter right after a word's end: é is not part of the word
	expectToks(t, "selecté",
		at(KW, "select", 1, 1), at(ILL, "é", 1, 7), at(EOF, "", 1, 8))
	expectToks(t, "ab'c'",
		at(ID, "ab", 1, 1), at(STR, "'c'", 1, 3), at(EOF, "", 1, 6))
}

func TestDotPlanIsSymbolThenIdent(t *testing.T) {
	expectToks(t, ".plan",
		at(SYM, ".", 1, 1), at(ID, "plan", 1, 2), at(EOF, "", 1, 6))
	expectToks(t, ".exit;",
		at(SYM, ".", 1, 1), at(ID, "exit", 1, 2), at(SYM, ";", 1, 6), at(EOF, "", 1, 7))
}

// --- Acceptance 3: symbols ---------------------------------------------------

func TestEachSymbolAlone(t *testing.T) {
	for _, s := range []string{"=", "<>", "<", "<=", ">", ">=", "(", ")", ",", ".", "*", ";"} {
		expectToks(t, s, at(SYM, s, 1, 1), at(EOF, "", 1, 1+len(s)))
		// surrounded by spaces
		expectToks(t, " "+s+" ", at(SYM, s, 1, 2), at(EOF, "", 1, 3+len(s)))
	}
}

func TestTwoCharSymbolsNeedAdjacency(t *testing.T) {
	expectToks(t, "< >", at(SYM, "<", 1, 1), at(SYM, ">", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "< =", at(SYM, "<", 1, 1), at(SYM, "=", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "> =", at(SYM, ">", 1, 1), at(SYM, "=", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "<\n>", at(SYM, "<", 1, 1), at(SYM, ">", 2, 1), at(EOF, "", 2, 2))
	expectToks(t, "<--x\n=", at(SYM, "<", 1, 1), at(SYM, "=", 2, 1), at(EOF, "", 2, 2))
}

func TestAdjacentSymbolsLongestMatchFromLeft(t *testing.T) {
	expectToks(t, "=<", at(SYM, "=", 1, 1), at(SYM, "<", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, "<>=", at(SYM, "<>", 1, 1), at(SYM, "=", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "==", at(SYM, "=", 1, 1), at(SYM, "=", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, "><", at(SYM, ">", 1, 1), at(SYM, "<", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, "=>", at(SYM, "=", 1, 1), at(SYM, ">", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, "<<", at(SYM, "<", 1, 1), at(SYM, "<", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, ">>", at(SYM, ">", 1, 1), at(SYM, ">", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, ">==", at(SYM, ">=", 1, 1), at(SYM, "=", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "<=>", at(SYM, "<=", 1, 1), at(SYM, ">", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "<<>", at(SYM, "<", 1, 1), at(SYM, "<>", 1, 2), at(EOF, "", 1, 4))
	expectToks(t, "(*),.;",
		at(SYM, "(", 1, 1), at(SYM, "*", 1, 2), at(SYM, ")", 1, 3),
		at(SYM, ",", 1, 4), at(SYM, ".", 1, 5), at(SYM, ";", 1, 6), at(EOF, "", 1, 7))
	expectToks(t, "a<>b",
		at(ID, "a", 1, 1), at(SYM, "<>", 1, 2), at(ID, "b", 1, 4), at(EOF, "", 1, 5))
	expectToks(t, "a<=1",
		at(ID, "a", 1, 1), at(SYM, "<=", 1, 2), at(INT, "1", 1, 4), at(EOF, "", 1, 5))
	expectToks(t, "a<'x'",
		at(ID, "a", 1, 1), at(SYM, "<", 1, 2), at(STR, "'x'", 1, 3), at(EOF, "", 1, 6))
}

// --- Acceptance 4: integers --------------------------------------------------

func TestIntegerLiterals(t *testing.T) {
	for _, s := range []string{
		"5", "007", "-5", "-0", "0", "-9223372036854775808", "9223372036854775807",
		"9223372036854775808", "99999999999999999999999", "-99999999999999999999999",
	} {
		expectToks(t, s, at(INT, s, 1, 1), at(EOF, "", 1, 1+len(s)))
	}
}

func TestIntegerAdjacency(t *testing.T) {
	expectToks(t, "a-5", at(ID, "a", 1, 1), at(INT, "-5", 1, 2), at(EOF, "", 1, 4))
	expectToks(t, "age=-30",
		at(ID, "age", 1, 1), at(SYM, "=", 1, 4), at(INT, "-30", 1, 5), at(EOF, "", 1, 8))
	expectToks(t, "5abc", at(INT, "5", 1, 1), at(ID, "abc", 1, 2), at(EOF, "", 1, 5))
	expectToks(t, "5.5",
		at(INT, "5", 1, 1), at(SYM, ".", 1, 2), at(INT, "5", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "5-3", at(INT, "5", 1, 1), at(INT, "-3", 1, 2), at(EOF, "", 1, 4))
	expectToks(t, "-5-6", at(INT, "-5", 1, 1), at(INT, "-6", 1, 3), at(EOF, "", 1, 5))
	expectToks(t, "12_x", at(INT, "12", 1, 1), at(ID, "_x", 1, 3), at(EOF, "", 1, 5))
	expectToks(t, "(1,-2)",
		at(SYM, "(", 1, 1), at(INT, "1", 1, 2), at(SYM, ",", 1, 3),
		at(INT, "-2", 1, 4), at(SYM, ")", 1, 6), at(EOF, "", 1, 7))
	expectToks(t, "1'a'",
		at(INT, "1", 1, 1), at(STR, "'a'", 1, 2), at(EOF, "", 1, 5))
	expectToks(t, "x1 1x",
		at(ID, "x1", 1, 1), at(INT, "1", 1, 4), at(ID, "x", 1, 5), at(EOF, "", 1, 6))
}

// --- Acceptance 5: comments and the bare minus -----------------------------

func TestDoubleDashStartsComment(t *testing.T) {
	expectToks(t, "--5", at(EOF, "", 1, 4))
	expectToks(t, "---", at(EOF, "", 1, 4))
	expectToks(t, "-- x", at(EOF, "", 1, 5))
	expectToks(t, "--", at(EOF, "", 1, 3))
	expectToks(t, "a--5", at(ID, "a", 1, 1), at(EOF, "", 1, 5))
	expectToks(t, "1--5\n2", at(INT, "1", 1, 1), at(INT, "2", 2, 1), at(EOF, "", 2, 2))
	expectToks(t, "x --5\ny",
		at(ID, "x", 1, 1), at(ID, "y", 2, 1), at(EOF, "", 2, 2))
	expectToks(t, "=--;\n;",
		at(SYM, "=", 1, 1), at(SYM, ";", 2, 1), at(EOF, "", 2, 2))
}

func TestBareMinusIsIllegal(t *testing.T) {
	expectToks(t, "- 5", at(ILL, "-", 1, 1), at(INT, "5", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "-a", at(ILL, "-", 1, 1), at(ID, "a", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, "-", at(ILL, "-", 1, 1), at(EOF, "", 1, 2))
	expectToks(t, "a -", at(ID, "a", 1, 1), at(ILL, "-", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "-\n5", at(ILL, "-", 1, 1), at(INT, "5", 2, 1), at(EOF, "", 2, 2))
	expectToks(t, "-'x'", at(ILL, "-", 1, 1), at(STR, "'x'", 1, 2), at(EOF, "", 1, 5))
	expectToks(t, "-;", at(ILL, "-", 1, 1), at(SYM, ";", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, "-=", at(ILL, "-", 1, 1), at(SYM, "=", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, "-_", at(ILL, "-", 1, 1), at(ID, "_", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, "-é", at(ILL, "-", 1, 1), at(ILL, "é", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, "1 - 2 ; 3",
		at(INT, "1", 1, 1), at(ILL, "-", 1, 3), at(INT, "2", 1, 5),
		at(SYM, ";", 1, 7), at(INT, "3", 1, 9), at(EOF, "", 1, 10))
}

// --- Acceptance 6: strings ---------------------------------------------------

func TestStringLiterals(t *testing.T) {
	for _, s := range []string{
		"'abc'", "''", "'L''Aquila'", "''''", "''''''", "'a''b''c'", "' '",
		"'SELECT'", "'5'", "'\t'", "'\\'",
	} {
		expectToks(t, s, at(STR, s, 1, 1), at(EOF, "", 1, 1+len(s)))
	}
	// 'é' is 4 bytes but 3 characters
	expectToks(t, "'é'", at(STR, "'é'", 1, 1), at(EOF, "", 1, 4))
}

func TestStringHoldingSemicolonCommentAndNewline(t *testing.T) {
	s := "'a;b--c\nd;'"
	expectToks(t, s+" x",
		at(STR, s, 1, 1), at(ID, "x", 2, 5), at(EOF, "", 2, 6))
	expectToks(t, "INSERT 'x;--\n-- y' ; z",
		at(KW, "INSERT", 1, 1), at(STR, "'x;--\n-- y'", 1, 8),
		at(SYM, ";", 2, 7), at(ID, "z", 2, 9), at(EOF, "", 2, 10))
	expectToks(t, "'\n\n'x",
		at(STR, "'\n\n'", 1, 1), at(ID, "x", 3, 2), at(EOF, "", 3, 3))
}

func TestAdjacentStrings(t *testing.T) {
	expectToks(t, "'' ''", at(STR, "''", 1, 1), at(STR, "''", 1, 4), at(EOF, "", 1, 6))
	expectToks(t, "'a' 'b'", at(STR, "'a'", 1, 1), at(STR, "'b'", 1, 5), at(EOF, "", 1, 8))
	expectToks(t, "'a'b", at(STR, "'a'", 1, 1), at(ID, "b", 1, 4), at(EOF, "", 1, 5))
	expectToks(t, "('a','b')",
		at(SYM, "(", 1, 1), at(STR, "'a'", 1, 2), at(SYM, ",", 1, 5),
		at(STR, "'b'", 1, 6), at(SYM, ")", 1, 9), at(EOF, "", 1, 10))
}

// --- Acceptance 7: unterminated strings -------------------------------------

func TestUnterminatedStrings(t *testing.T) {
	expectToks(t, "'abc", at(ILL, "'abc", 1, 1), at(EOF, "", 1, 5))
	expectToks(t, "'a''", at(ILL, "'a''", 1, 1), at(EOF, "", 1, 5))
	expectToks(t, "x = 'it''s; y",
		at(ID, "x", 1, 1), at(SYM, "=", 1, 3), at(ILL, "'it''s; y", 1, 5), at(EOF, "", 1, 14))
	expectToks(t, "'", at(ILL, "'", 1, 1), at(EOF, "", 1, 2))
	expectToks(t, "'''", at(ILL, "'''", 1, 1), at(EOF, "", 1, 4))
	expectToks(t, "'a' 'b", at(STR, "'a'", 1, 1), at(ILL, "'b", 1, 5), at(EOF, "", 1, 7))
	expectToks(t, "a;'x;\n-- c\nSELECT 1;",
		at(ID, "a", 1, 1), at(SYM, ";", 1, 2),
		at(ILL, "'x;\n-- c\nSELECT 1;", 1, 3), at(EOF, "", 3, 10))
	expectToks(t, "'é\xff", at(ILL, "'é\xff", 1, 1), at(EOF, "", 1, 4))
}

// --- Acceptance 8: illegal characters ----------------------------------------

func TestIllegalAsciiCharacters(t *testing.T) {
	for _, c := range []string{
		"!", "+", "/", "\"", "@", "#", "$", "%", "^", "&", "|", "~", "?", ":",
		"[", "]", "{", "}", "\\", "`",
	} {
		expectToks(t, c, at(ILL, c, 1, 1), at(EOF, "", 1, 2))
		// tokenizing continues after it
		expectToks(t, "a"+c+"b",
			at(ID, "a", 1, 1), at(ILL, c, 1, 2), at(ID, "b", 1, 3), at(EOF, "", 1, 4))
		expectToks(t, c+c, at(ILL, c, 1, 1), at(ILL, c, 1, 2), at(EOF, "", 1, 3))
	}
}

func TestIllegalNonAsciiAndBytes(t *testing.T) {
	expectToks(t, "é", at(ILL, "é", 1, 1), at(EOF, "", 1, 2))
	expectToks(t, "é x", at(ILL, "é", 1, 1), at(ID, "x", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "ééa", at(ILL, "é", 1, 1), at(ILL, "é", 1, 2), at(ID, "a", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "—;", at(ILL, "—", 1, 1), at(SYM, ";", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, "😀1", at(ILL, "😀", 1, 1), at(INT, "1", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, "\x00", at(ILL, "\x00", 1, 1), at(EOF, "", 1, 2))
	expectToks(t, "a\x00b", at(ID, "a", 1, 1), at(ILL, "\x00", 1, 2), at(ID, "b", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "\xff", at(ILL, "\xff", 1, 1), at(EOF, "", 1, 2))
	expectToks(t, "\xff 1", at(ILL, "\xff", 1, 1), at(INT, "1", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "\xff\xff", at(ILL, "\xff", 1, 1), at(ILL, "\xff", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, "x\xff=", at(ID, "x", 1, 1), at(ILL, "\xff", 1, 2), at(SYM, "=", 1, 3), at(EOF, "", 1, 4))
}

func TestIllegalExamplesFromStep(t *testing.T) {
	expectToks(t, "a != 1",
		at(ID, "a", 1, 1), at(ILL, "!", 1, 3), at(SYM, "=", 1, 4), at(INT, "1", 1, 6), at(EOF, "", 1, 7))
	expectToks(t, "/* x */",
		at(ILL, "/", 1, 1), at(SYM, "*", 1, 2), at(ID, "x", 1, 4),
		at(SYM, "*", 1, 6), at(ILL, "/", 1, 7), at(EOF, "", 1, 8))
	expectToks(t, "\"x\"",
		at(ILL, "\"", 1, 1), at(ID, "x", 1, 2), at(ILL, "\"", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "a+1",
		at(ID, "a", 1, 1), at(ILL, "+", 1, 2), at(INT, "1", 1, 3), at(EOF, "", 1, 4))
}

// --- Acceptance 9: empty, whitespace and comment-only input -------------------

func TestOnlyEOF(t *testing.T) {
	for _, in := range []string{
		"", " \t\r\n", "-- only a comment", "-- a\n-- ; 'x\n", "-- § —",
		"\n", "\r", "\t", "   ", "--", "-- x\r\n", "\n\n-- 'unterminated\n",
		"-- \xff\x00 é", "--;SELECT 1;",
	} {
		toks := tokenizer.Tokenize(in)
		if len(toks) != 1 || toks[0].Kind != EOF || toks[0].Text != "" {
			t.Errorf("Tokenize(%q) = %s, want only EOF", in, showToks(view(toks)))
		}
	}
}

func TestWhitespaceSeparatesTokens(t *testing.T) {
	expectToks(t, "a\tb\rc\nd e",
		at(ID, "a", 1, 1), at(ID, "b", 1, 3), at(ID, "c", 1, 5),
		at(ID, "d", 2, 1), at(ID, "e", 2, 3), at(EOF, "", 2, 4))
	expectToks(t, "select\tfrom",
		at(KW, "select", 1, 1), at(KW, "from", 1, 8), at(EOF, "", 1, 12))
	expectToks(t, "1 2", at(INT, "1", 1, 1), at(INT, "2", 1, 3), at(EOF, "", 1, 4))
}

func TestCommentRunsToNewlineOnly(t *testing.T) {
	// \r does not end a comment; only \n does.
	expectToks(t, "-- a\rb\nc", at(ID, "c", 2, 1), at(EOF, "", 2, 2))
	expectToks(t, "x -- a ; b\ny",
		at(ID, "x", 1, 1), at(ID, "y", 2, 1), at(EOF, "", 2, 2))
	expectToks(t, "x -- a\r\ny",
		at(ID, "x", 1, 1), at(ID, "y", 2, 1), at(EOF, "", 2, 2))
	expectToks(t, "-- one\n-- two\n  z",
		at(ID, "z", 3, 3), at(EOF, "", 3, 4))
}

// --- Acceptance 10: positions -------------------------------------------------

func TestPositionExamplesFromStep(t *testing.T) {
	expectToks(t, "'é' !", at(STR, "'é'", 1, 1), at(ILL, "!", 1, 5), at(EOF, "", 1, 6))
	expectToks(t, "\tx", at(ID, "x", 1, 2), at(EOF, "", 1, 3))
	expectToks(t, "a\r\nb", at(ID, "a", 1, 1), at(ID, "b", 2, 1), at(EOF, "", 2, 2))
	expectToks(t, "a\rb", at(ID, "a", 1, 1), at(ID, "b", 1, 3), at(EOF, "", 1, 4))
	expectToks(t, "'a\nb' c", at(STR, "'a\nb'", 1, 1), at(ID, "c", 2, 4), at(EOF, "", 2, 5))
}

func TestPositionsMoreCases(t *testing.T) {
	// non-ASCII and invalid bytes each count as one column
	expectToks(t, "'—€😀' x", at(STR, "'—€😀'", 1, 1), at(ID, "x", 1, 7), at(EOF, "", 1, 8))
	expectToks(t, "'\xff\xfe' x", at(STR, "'\xff\xfe'", 1, 1), at(ID, "x", 1, 6), at(EOF, "", 1, 7))
	expectToks(t, "-- é\n é x", at(ILL, "é", 2, 2), at(ID, "x", 2, 4), at(EOF, "", 2, 5))
	// \r\r\n: one column, then a line break
	expectToks(t, "a\r\r\nb", at(ID, "a", 1, 1), at(ID, "b", 2, 1), at(EOF, "", 2, 2))
	// \n\r: line break, then one column on line 2
	expectToks(t, "a\n\rb", at(ID, "a", 1, 1), at(ID, "b", 2, 2), at(EOF, "", 2, 3))
	expectToks(t, "\n\n\n  SELECT\n\tx",
		at(KW, "SELECT", 4, 3), at(ID, "x", 5, 2), at(EOF, "", 5, 3))
	// a long line: Col keeps counting
	long := strings.Repeat(" ", 1000) + "x"
	expectToks(t, long, at(ID, "x", 1, 1001), at(EOF, "", 1, 1002))
	// a multi-line string then more tokens on its last line
	expectToks(t, "SELECT 'a\nbc', d\n;",
		at(KW, "SELECT", 1, 1), at(STR, "'a\nbc'", 1, 8), at(SYM, ",", 2, 4),
		at(ID, "d", 2, 6), at(SYM, ";", 3, 1), at(EOF, "", 3, 2))
}

// --- Acceptance 11: EOF -------------------------------------------------------

func TestEOFPosition(t *testing.T) {
	cases := []struct {
		in   string
		l, c int
	}{
		{"", 1, 1},
		{"a", 1, 2},
		{"a\n", 2, 1},
		{"a\r\n", 2, 1},
		{"ab -- c", 1, 8},
		{"'x\ny", 2, 2},
		{" ", 1, 2},
		{"\n", 2, 1},
		{"\n\n", 3, 1},
		{"\r", 1, 2},
		{"é", 1, 2},
		{"'é'", 1, 4},
		{"\xff", 1, 2},
		{"a;\n-- end", 2, 7},
		{"-- x\n", 2, 1},
	}
	for _, c := range cases {
		toks := tokenizer.Tokenize(c.in)
		if len(toks) == 0 {
			t.Errorf("Tokenize(%q) returned no tokens", c.in)
			continue
		}
		last := toks[len(toks)-1]
		if last.Kind != EOF || last.Text != "" || last.Line != c.l || last.Col != c.c {
			t.Errorf("Tokenize(%q) last token = %s, want EOF \"\" %d:%d",
				c.in, tok{last.Kind, last.Text, last.Line, last.Col}, c.l, c.c)
		}
		for i, tk := range toks[:len(toks)-1] {
			if tk.Kind == EOF {
				t.Errorf("Tokenize(%q) token %d is EOF before the end", c.in, i)
			}
		}
	}
}

func TestUnterminatedStringEOFPosition(t *testing.T) {
	expectToks(t, "'x\ny", at(ILL, "'x\ny", 1, 1), at(EOF, "", 2, 2))
}
