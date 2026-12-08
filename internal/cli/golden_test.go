package cli_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lusql/internal/cli"
	"lusql/internal/engine"
)

// TestGolden runs each testdata/<name>.sql through one Execute call on a New
// engine, concatenates Format over its Results and compares the text with
// <name>.out byte for byte. The .out files are written by hand from the
// spec; there is no -update flag and nothing is sorted.
func TestGolden(t *testing.T) {
	scripts, err := filepath.Glob(filepath.Join("testdata", "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if len(scripts) < 4 {
		t.Fatalf("found %d golden scripts, want at least 4", len(scripts))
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
			var b strings.Builder
			for i, r := range engine.New().Execute(string(sql)) {
				s, err := cli.Format(r)
				if err != nil {
					t.Fatalf("result %d: Format error %v", i, err)
				}
				b.WriteString(s)
			}
			got := b.String()
			if got != string(want) {
				t.Fatalf("output differs from %s.out\n%s", name, firstDiff(got, string(want)))
			}
		})
	}
}

// firstDiff describes the first line where got and want differ.
func firstDiff(got, want string) string {
	g := strings.Split(got, "\n")
	w := strings.Split(want, "\n")
	for i := 0; i < len(g) || i < len(w); i++ {
		gl, wl := "<missing>", "<missing>"
		if i < len(g) {
			gl = fmt.Sprintf("%q", g[i])
		}
		if i < len(w) {
			wl = fmt.Sprintf("%q", w[i])
		}
		if gl != wl {
			return fmt.Sprintf("line %d:\n got  %s\n want %s\nfull output:\n%s", i+1, gl, wl, got)
		}
	}
	return "(no line differs)"
}
