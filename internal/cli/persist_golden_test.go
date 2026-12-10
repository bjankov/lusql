package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"lusql/internal/cli"
	"lusql/internal/engine"
	"lusql/internal/parser"
	"lusql/internal/tokenizer"
)

// Step 69: the Phase 4–6 golden files and the battery golden file rerun on
// a disk engine (engine.Open with PoolFrames 8) instead of engine.New. The
// .out files are the ones the memory engine must give; nothing is sorted.

const pgFrames = 8

// pgPhase46 are the Phase 4–6 golden scripts: Step 39's four (Phase 4),
// joins (Phase 5) and indexes (Phase 6).
var pgPhase46 = []string{"select", "types", "errors", "exit", "joins", "indexes"}

func pgRead(t *testing.T, name string) (sql, want string) {
	t.Helper()
	s, err := os.ReadFile(filepath.Join("testdata", name+".sql"))
	if err != nil {
		t.Fatal(err)
	}
	w, err := os.ReadFile(filepath.Join("testdata", name+".out"))
	if err != nil {
		t.Fatal(err)
	}
	return string(s), string(w)
}

func pgOpen(t *testing.T, dir string) *engine.Engine {
	t.Helper()
	e, err := engine.Open(dir, engine.Options{PoolFrames: pgFrames})
	if err != nil {
		t.Fatalf("Open(%q, PoolFrames %d): %v", dir, pgFrames, err)
	}
	return e
}

func pgClose(t *testing.T, e *engine.Engine) {
	t.Helper()
	if err := e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// pgOffset is the byte offset in src of the 1-based line and column (in
// code points) a token reports.
func pgOffset(src string, line, col int) int {
	off := 0
	for l := 1; l < line; l++ {
		off += strings.IndexByte(src[off:], '\n') + 1
	}
	for c := 1; c < col; c++ {
		_, n := utf8.DecodeRuneInString(src[off:])
		off += n
	}
	return off
}

// pgBlank keeps s's newlines and turns every other code point into one
// space, so text after it keeps its line and column.
func pgBlank(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\n' {
			b.WriteByte('\n')
		} else {
			b.WriteByte(' ')
		}
	}
	return b.String()
}

// pgStatements splits src into one text per statement, each ending at its
// `;` and preceded by the blanked text before it, so that a parse error in
// it reports the same position as in the whole script. Each text must
// parse as exactly one statement, and there must be as many as
// parser.ParseScript finds in src.
func pgStatements(t *testing.T, src string) []string {
	t.Helper()
	var out []string
	start := 0
	toks := tokenizer.Tokenize(src)
	for i, tok := range toks {
		end := -1
		switch {
		case tok.Kind == tokenizer.KindSymbol && tok.Text == ";":
			end = pgOffset(src, tok.Line, tok.Col) + 1
		case tok.Kind == tokenizer.KindEOF && i > 0 && !(toks[i-1].Kind == tokenizer.KindSymbol && toks[i-1].Text == ";"):
			end = len(src) // a last statement without `;`
		}
		if end < 0 {
			continue
		}
		out = append(out, pgBlank(src[:start])+src[start:end])
		start = end
	}
	if n := len(parser.ParseScript(src)); n != len(out) {
		t.Fatalf("test bug: split the script into %d statements, ParseScript finds %d", len(out), n)
	}
	for i, s := range out {
		if n := len(parser.ParseScript(s)); n != 1 {
			t.Fatalf("test bug: statement %d %q parses as %d statements", i, s, n)
		}
	}
	return out
}

func pgFormat(t *testing.T, rs []engine.Result, b *strings.Builder) (exit bool) {
	t.Helper()
	for i, r := range rs {
		s, err := cli.Format(r)
		if err != nil {
			t.Fatalf("result %d: Format error %v", i, err)
		}
		b.WriteString(s)
		exit = r.Tag == engine.TagExit
	}
	return exit
}

// Step 69, acceptance 3 (first half): every Phase 4–6 golden script through
// one Execute call, and through Run in script mode, on a disk engine with
// PoolFrames 8 gives exactly its .out.
func TestPersistGoldenPhase4To6OnDisk(t *testing.T) {
	for _, name := range pgPhase46 {
		t.Run(name, func(t *testing.T) {
			sql, want := pgRead(t, name)

			e := pgOpen(t, t.TempDir())
			var b strings.Builder
			pgFormat(t, e.Execute(sql), &b)
			pgClose(t, e)
			if got := b.String(); got != want {
				t.Fatalf("Execute+Format on a disk engine differs from %s.out\n%s", name, firstDiff(got, want))
			}

			e = pgOpen(t, t.TempDir())
			got, err := run(t, e, sql, false)
			pgClose(t, e)
			if err != nil {
				t.Fatalf("Run error %v, want nil", err)
			}
			if got != want {
				t.Fatalf("Run on a disk engine differs from %s.out\n%s", name, firstDiff(got, want))
			}
		})
	}
}

// Step 69, acceptance 3 (second half): the same scripts, one statement per
// Execute, with the engine Closed and reopened on the same directory
// between every pair of statements, give exactly their .out.
func TestPersistGoldenPhase4To6ReopenEveryStatement(t *testing.T) {
	for _, name := range pgPhase46 {
		t.Run(name, func(t *testing.T) {
			sql, want := pgRead(t, name)
			stmts := pgStatements(t, sql)
			if len(stmts) < 2 {
				t.Fatalf("test bug: %s.sql has %d statements", name, len(stmts))
			}
			dir := t.TempDir()
			var b strings.Builder
			for i, s := range stmts {
				e := pgOpen(t, dir)
				rs := e.Execute(s)
				if len(rs) != 1 {
					pgClose(t, e)
					t.Fatalf("statement %d %q gave %d results, want 1", i, strings.TrimSpace(s), len(rs))
				}
				exit := pgFormat(t, rs, &b)
				pgClose(t, e)
				if exit {
					break // nothing after `.exit;` runs
				}
			}
			if got := b.String(); got != want {
				t.Fatalf("reopened between statements, output differs from %s.out\n%s", name, firstDiff(got, want))
			}
		})
	}
}

// Step 69, acceptance 4: the battery golden file through Run in script mode,
// and through one Execute call, on a disk engine gives exactly battery.out.
func TestPersistGoldenBatteryOnDisk(t *testing.T) {
	sql, want := pgRead(t, "battery")

	e := pgOpen(t, t.TempDir())
	got, err := run(t, e, sql, false)
	pgClose(t, e)
	if err != nil {
		t.Fatalf("Run error %v, want nil", err)
	}
	if got != want {
		t.Fatalf("Run on a disk engine differs from battery.out\n%s", firstDiff(got, want))
	}

	e = pgOpen(t, t.TempDir())
	var b strings.Builder
	pgFormat(t, e.Execute(sql), &b)
	pgClose(t, e)
	if got := b.String(); got != want {
		t.Fatalf("Execute+Format on a disk engine differs from battery.out\n%s", firstDiff(got, want))
	}
}
