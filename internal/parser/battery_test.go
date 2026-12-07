package parser_test

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"lusql/internal/ast"
	"lusql/internal/dberr"
	"lusql/internal/parser"
	"lusql/internal/tokenizer"
)

// ---- Acceptance 7: the whole battery ----

// batteryKinds maps each statement's starting line to the Stmt type the
// step lists for it; line 218 is the only failing statement.
func batteryKinds() map[int]string {
	kinds := map[int]string{}
	add := func(kind string, lines ...int) {
		for _, l := range lines {
			kinds[l] = kind
		}
	}
	span := func(from, to int) []int {
		var ls []int
		for l := from; l <= to; l++ {
			ls = append(ls, l)
		}
		return ls
	}
	cat := func(parts ...[]int) []int {
		var ls []int
		for _, p := range parts {
			ls = append(ls, p...)
		}
		return ls
	}
	add("ast.CreateTable", cat(span(39, 41), []int{53, 194, 207, 208, 211, 212})...)
	add("ast.Insert", cat(span(42, 44), []int{54, 57, 58, 175, 180, 182, 195, 197, 219, 220})...)
	add("ast.AddColumn", 55)
	add("ast.DropTable", 60, 61, 209, 210)
	add("ast.CreateIndex", 153, 154)
	add("ast.Plan", span(162, 166)...)
	add("ast.Update", 176, 178, 181, 183, 184, 213)
	add("ast.Delete", 177, 179, 187, 226)
	add("ast.Select", cat([]int{56, 59}, span(69, 71), span(74, 78), span(81, 86), span(89, 92),
		[]int{95, 96}, span(99, 102), []int{112, 115, 119, 122, 126, 131, 135, 139},
		span(156, 160), []int{185, 186, 188, 196, 198}, span(214, 217), []int{227})...)
	add("error", 218)
	return kinds
}

func readBattery(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("../../acceptance/battery.sql")
	if err != nil {
		t.Fatalf("reading battery: %v", err)
	}
	return string(data)
}

// stmtKind names the dynamic type of a Stmt; a pointer shows as "*ast.X",
// so it never matches.
func stmtKind(s ast.Statement) string { return fmt.Sprintf("%T", s) }

func TestBatteryWholeFile(t *testing.T) {
	src := readBattery(t)
	kinds := batteryKinds()
	if len(kinds) != 94 {
		t.Fatalf("expected-kind table has %d lines, want 94", len(kinds))
	}
	segs := segments(tokenizer.Tokenize(src))
	if len(segs) != 94 {
		t.Fatalf("battery has %d statements by Tokenize, want 94", len(segs))
	}
	got := parser.ParseScript(src)
	if len(got) != 94 {
		t.Fatalf("ParseScript(battery) gave %d results, want 94", len(got))
	}
	for k, r := range got {
		line := segs[k][0].Line
		kind, ok := kinds[line]
		if !ok {
			t.Errorf("result %d: statement starts at line %d, which the step does not list", k, line)
			continue
		}
		if kind == "error" {
			var pe *dberr.ParseError
			if r.Stmt != nil || r.Err == nil || !errors.As(r.Err, &pe) {
				t.Errorf("line %d: want ParseError, got %s", line, describe(r))
				continue
			}
			if pe.Line != 218 || pe.Col != 1 || !strings.Contains(pe.Msg, "SELET") {
				t.Errorf("line %d: want ParseError at 218:1 containing \"SELET\", got %d:%d %q", line, pe.Line, pe.Col, pe.Msg)
			}
			continue
		}
		if r.Err != nil || r.Stmt == nil {
			t.Errorf("line %d: want %s, got %s", line, kind, describe(r))
			continue
		}
		if g := stmtKind(r.Stmt); g != kind {
			t.Errorf("line %d: want %s, got %s (%#v)", line, kind, g, r.Stmt)
		}
	}
}

func TestBatteryWithCRLFGivesSameResults(t *testing.T) {
	src := readBattery(t)
	crlf := strings.ReplaceAll(src, "\n", "\r\n")
	if strings.Count(crlf, "\r\n") != strings.Count(src, "\n") || strings.Contains(src, "\r") {
		t.Fatalf("battery already holds \\r; the CRLF variant would not be a plain replacement")
	}
	want := parser.ParseScript(src)
	got := parser.ParseScript(crlf)
	if !reflect.DeepEqual(got, want) {
		if len(got) != len(want) {
			t.Fatalf("CRLF battery: %d results, want %d", len(got), len(want))
		}
		for i := range want {
			if !reflect.DeepEqual(got[i], want[i]) {
				t.Errorf("CRLF battery result %d:\n want %s\n  got %s", i, describe(want[i]), describe(got[i]))
			}
		}
	}
	errs := 0
	for _, r := range got {
		var pe *dberr.ParseError
		if errors.As(r.Err, &pe) {
			errs++
			if pe.Line != 218 || pe.Col != 1 {
				t.Errorf("CRLF battery: error at %d:%d, want 218:1", pe.Line, pe.Col)
			}
		}
	}
	if len(got) != 94 || errs != 1 {
		t.Errorf("CRLF battery: %d results with %d errors, want 94 with 1", len(got), errs)
	}
}
