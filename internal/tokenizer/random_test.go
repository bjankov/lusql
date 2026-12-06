package tokenizer_test

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"

	"lusql/internal/tokenizer"
)

// Acceptance 12: 10000 seeded random strings. Checks: no panic; one EOF,
// last, with Text "" and at the position just past the input; every other
// token has non-empty Text equal to the input at its Line:Col; tokens come in
// increasing position order with only whitespace and comments between them.
// It also checks that each token's Kind fits its Text as the step's lexical
// rules define it (maximal munch for words, digit runs, two-char symbols and
// strings).

var pieces = []string{
	// SQL words, reserved and not
	"SELECT", "select", "FrOm", "where", "NULL", "nUlL", "AS", "plan", "exit",
	"int", "users", "City_ID", "_x", "x1", "a", "b", "_", "LIMIT", "orders",
	// symbols
	"=", "<>", "<", "<=", ">", ">=", "(", ")", ",", ".", "*", ";",
	// numbers and minus
	"0", "5", "007", "-", "-5", "--", "---", "9223372036854775808", "123",
	// quotes and strings
	"'", "''", "'abc'", "'L''Aquila'", "'é'",
	// whitespace
	" ", " ", " ", "\n", "\t", "\r", "\r\n",
	// illegal ASCII
	"!", "+", "/", "\"", "@", "#", "$", "%", "^", "&", "|", "~", "?", ":",
	"[", "]", "{", "}", "\\", "`",
	// non-ASCII and odd bytes
	"é", "—", "§", "😀", "\x00", "\xff", "\xfe", "\xc3", "\xe2\x80", "\x80",
}

func randomInput(r *rand.Rand) string {
	n := r.IntN(201) // 0..200 bytes
	var b strings.Builder
	for b.Len() < n {
		switch r.IntN(10) {
		case 0:
			b.WriteByte(byte(r.IntN(256)))
		default:
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
	}
	return b.String()[:n] // may cut a multi-byte piece: more invalid bytes
}

// position is a 1-based Line:Col per the step's rule.
type position struct{ line, col int }

// positions returns the Line:Col of every byte offset that starts a
// character, plus len(s) (just past the end). Lines break at '\n' only; each
// code point, \t, \r and invalid byte is one column.
func positions(s string) map[position]int {
	m := map[position]int{}
	line, col := 1, 1
	for i := 0; i < len(s); {
		m[position{line, col}] = i
		_, size := utf8.DecodeRuneInString(s[i:])
		if s[i] == '\n' {
			line, col = line+1, 1
		} else {
			col++
		}
		i += size
	}
	m[position{line, col}] = len(s)
	return m
}

var reservedSet = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range reservedWords {
		m[w] = true
	}
	return m
}()

func isWordStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
func isDigit(c byte) bool    { return c >= '0' && c <= '9' }
func isWordByte(c byte) bool { return isWordStart(c) || isDigit(c) }

func isWord(s string) bool {
	if s == "" || !isWordStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isWordByte(s[i]) {
			return false
		}
	}
	return true
}

func isIntText(s string) bool {
	d := strings.TrimPrefix(s, "-")
	if d == "" {
		return false
	}
	for i := 0; i < len(d); i++ {
		if !isDigit(d[i]) {
			return false
		}
	}
	return true
}

// stringBodyOK reports whether s[1:] (after the opening quote) has every
// quote doubled, so the scan never closes the string. If closed is true, the
// last byte must be the lone closing quote.
func stringBodyOK(s string, closed bool) bool {
	body := s[1:]
	if closed {
		if len(s) < 2 || s[len(s)-1] != '\'' {
			return false
		}
		body = s[1 : len(s)-1]
	}
	for i := 0; i < len(body); i++ {
		if body[i] == '\'' {
			if i+1 < len(body) && body[i+1] == '\'' {
				i++
				continue
			}
			return false
		}
	}
	return true
}

var symbolSet = map[string]bool{
	"=": true, "<>": true, "<": true, "<=": true, ">": true, ">=": true,
	"(": true, ")": true, ",": true, ".": true, "*": true, ";": true,
}

// singleIllegal reports whether s is one character (or one invalid byte) that
// can't start any token: not whitespace, word, digit, quote, minus or symbol.
func singleIllegal(s string) bool {
	if s == "" {
		return false
	}
	_, size := utf8.DecodeRuneInString(s)
	if size != len(s) {
		return false
	}
	if len(s) > 1 {
		return true // non-ASCII code point
	}
	c := s[0]
	if isWordByte(c) || strings.IndexByte(" \t\r\n'-=<>(),.*;", c) >= 0 {
		return false
	}
	return true
}

// gapOK reports whether s holds only whitespace and -- comments.
func gapOK(s string) bool {
	for i := 0; i < len(s); {
		switch {
		case s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n':
			i++
		case strings.HasPrefix(s[i:], "--"):
			j := strings.IndexByte(s[i:], '\n')
			if j < 0 {
				return true
			}
			i += j // the '\n' is whitespace
		default:
			return false
		}
	}
	return true
}

func checkTokens(input string, toks []tokenizer.Token) error {
	if len(toks) == 0 {
		return fmt.Errorf("no tokens")
	}
	pos := positions(input)
	prevEnd := 0
	for i, tk := range toks {
		if tk.Kind == tokenizer.KindEOF {
			if i != len(toks)-1 {
				return fmt.Errorf("token %d is EOF but not last", i)
			}
			if tk.Text != "" {
				return fmt.Errorf("EOF has Text %q", tk.Text)
			}
			off, ok := pos[position{tk.Line, tk.Col}]
			if !ok || off != len(input) {
				return fmt.Errorf("EOF at %d:%d, not just past the end", tk.Line, tk.Col)
			}
			if !gapOK(input[prevEnd:]) {
				return fmt.Errorf("non-whitespace %q before EOF not tokenized", input[prevEnd:])
			}
			return nil
		}
		if tk.Text == "" {
			return fmt.Errorf("token %d (%s) has empty Text", i, kindName(tk.Kind))
		}
		start, ok := pos[position{tk.Line, tk.Col}]
		if !ok {
			return fmt.Errorf("token %d %q at %d:%d: no such position", i, tk.Text, tk.Line, tk.Col)
		}
		if start < prevEnd {
			return fmt.Errorf("token %d %q at %d:%d overlaps or precedes the previous token", i, tk.Text, tk.Line, tk.Col)
		}
		if !strings.HasPrefix(input[start:], tk.Text) {
			return fmt.Errorf("token %d Text %q != input at %d:%d (%q)", i, tk.Text, tk.Line, tk.Col, input[start:])
		}
		if !gapOK(input[prevEnd:start]) {
			return fmt.Errorf("gap %q before token %d is not whitespace/comments", input[prevEnd:start], i)
		}
		end := start + len(tk.Text)
		var next byte
		hasNext := end < len(input)
		if hasNext {
			next = input[end]
		}
		if err := checkShape(tk, input, end, hasNext, next); err != nil {
			return fmt.Errorf("token %d: %v", i, err)
		}
		prevEnd = end
	}
	return fmt.Errorf("last token is not EOF")
}

func checkShape(tk tokenizer.Token, input string, end int, hasNext bool, next byte) error {
	t := tk.Text
	switch tk.Kind {
	case tokenizer.KindKeyword, tokenizer.KindIdent:
		if !isWord(t) {
			return fmt.Errorf("%s %q is not a word", kindName(tk.Kind), t)
		}
		if hasNext && isWordByte(next) {
			return fmt.Errorf("word %q stops before %q", t, next)
		}
		if reserved := reservedSet[strings.ToUpper(t)]; reserved != (tk.Kind == tokenizer.KindKeyword) {
			return fmt.Errorf("word %q has kind %s", t, kindName(tk.Kind))
		}
	case tokenizer.KindInt:
		if !isIntText(t) {
			return fmt.Errorf("Int %q is not -?digits", t)
		}
		if hasNext && isDigit(next) {
			return fmt.Errorf("Int %q stops before a digit", t)
		}
	case tokenizer.KindString:
		if t[0] != '\'' || !stringBodyOK(t, true) {
			return fmt.Errorf("String %q is malformed", t)
		}
		if hasNext && next == '\'' {
			return fmt.Errorf("String %q stops before a quote", t)
		}
	case tokenizer.KindSymbol:
		if !symbolSet[t] {
			return fmt.Errorf("Symbol %q is not a symbol", t)
		}
		if hasNext && ((t == "<" && (next == '>' || next == '=')) || (t == ">" && next == '=')) {
			return fmt.Errorf("Symbol %q stops before %q", t, next)
		}
	case tokenizer.KindIllegal:
		switch {
		case t == "-":
			if hasNext && (isDigit(next) || next == '-') {
				return fmt.Errorf("Illegal \"-\" before %q", next)
			}
		case t[0] == '\'':
			if end != len(input) || !stringBodyOK(t, false) {
				return fmt.Errorf("Illegal %q is not an unterminated string to end of input", t)
			}
		case singleIllegal(t):
		default:
			return fmt.Errorf("Illegal %q is not a single illegal character", t)
		}
	default:
		return fmt.Errorf("unknown kind %d", int(tk.Kind))
	}
	return nil
}

func tokenizeNoPanic(input string) (toks []tokenizer.Token, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return tokenizer.Tokenize(input), nil
}

func TestRandomInputs(t *testing.T) {
	r := rand.New(rand.NewPCG(20, 2026))
	failures := 0
	for i := 0; i < 10000; i++ {
		in := randomInput(r)
		toks, err := tokenizeNoPanic(in)
		if err == nil {
			err = checkTokens(in, toks)
		}
		if err != nil {
			t.Errorf("case %d: Tokenize(%q): %v\n tokens %s", i, in, err, showToks(view(toks)))
			failures++
			if failures >= 10 {
				t.Fatal("too many failures")
			}
		}
	}
}

// The checker itself must reject wrong token lists, or the random test proves
// nothing. These are hand-made bad outputs for fixed inputs.
func TestRandomCheckerRejectsBadTokens(t *testing.T) {
	T := func(k tokenizer.Kind, text string, l, c int) tokenizer.Token {
		return tokenizer.Token{Kind: k, Text: text, Line: l, Col: c}
	}
	bad := []struct {
		in   string
		toks []tokenizer.Token
	}{
		{"a", []tokenizer.Token{T(ID, "a", 1, 1)}},                                            // no EOF
		{"a", []tokenizer.Token{T(ID, "a", 1, 1), T(EOF, "", 1, 1)}},                          // EOF misplaced
		{"ab", []tokenizer.Token{T(ID, "a", 1, 1), T(ID, "b", 1, 2), T(EOF, "", 1, 3)}},       // word split
		{"a b", []tokenizer.Token{T(ID, "a", 1, 1), T(EOF, "", 1, 4)}},                        // token dropped
		{"select", []tokenizer.Token{T(ID, "select", 1, 1), T(EOF, "", 1, 7)}},                // keyword as ident
		{"<=", []tokenizer.Token{T(SYM, "<", 1, 1), T(SYM, "=", 1, 2), T(EOF, "", 1, 3)}},     // not longest
		{"-5", []tokenizer.Token{T(ILL, "-", 1, 1), T(INT, "5", 1, 2), T(EOF, "", 1, 3)}},     // minus split
		{"''''", []tokenizer.Token{T(STR, "''", 1, 1), T(STR, "''", 1, 3), T(EOF, "", 1, 5)}}, // escape missed
		{"'a", []tokenizer.Token{T(ILL, "'", 1, 1), T(ID, "a", 1, 2), T(EOF, "", 1, 3)}},      // unterminated split
		{"é", []tokenizer.Token{T(ILL, "é", 1, 1), T(EOF, "", 1, 3)}},                         // bytes as columns
		{"a\nb", []tokenizer.Token{T(ID, "a", 1, 1), T(ID, "b", 1, 3), T(EOF, "", 1, 4)}},     // newline not a break
		{"", []tokenizer.Token{T(EOF, "", 1, 1), T(EOF, "", 1, 1)}},                           // two EOFs
	}
	for _, b := range bad {
		if checkTokens(b.in, b.toks) == nil {
			t.Errorf("checker accepted bad tokens for %q: %s", b.in, showToks(view(b.toks)))
		}
	}
}
