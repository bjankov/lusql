package parser_test

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"lusql/internal/ast"
	"lusql/internal/parser"
	"lusql/internal/value"
)

// Compile-time checks of the Step 25 interface: Update and Delete are values
// that implement the sealed ast.Statement, with the named fields and types.
var (
	_ ast.Statement = ast.Update{
		Table: "",
		Set:   []ast.Assignment{{Column: "", Value: value.Null()}},
		Where: ast.Expr(nil),
	}
	_ ast.Statement = ast.Delete{Table: "", Where: ast.Expr(nil)}
)

// ---- helpers ----

func asn(c string, v value.Value) ast.Assignment { return ast.Assignment{Column: c, Value: v} }

func asns(as ...ast.Assignment) []ast.Assignment { return as }

// sameUpdate compares two Updates. Assignments are compared with ==, so a
// stray field in a value.Value (e.g. S set on an INTEGER) is a mismatch.
// Where is compared deeply; a nil want needs a nil interface.
func sameUpdate(got, want ast.Update) bool {
	if got.Table != want.Table || len(got.Set) != len(want.Set) {
		return false
	}
	for i := range want.Set {
		if got.Set[i] != want.Set[i] {
			return false
		}
	}
	if want.Where == nil {
		return got.Where == nil
	}
	return reflect.DeepEqual(got.Where, want.Where)
}

// asUpdate checks that r is a successful Result holding an ast.Update value.
func asUpdate(t *testing.T, src string, i int, r parser.Result) (ast.Update, bool) {
	t.Helper()
	if r.Err != nil {
		t.Errorf("ParseScript(%q)[%d]: want an Update, got error %v", src, i, r.Err)
		return ast.Update{}, false
	}
	s, ok := r.Stmt.(ast.Update)
	if !ok {
		t.Errorf("ParseScript(%q)[%d]: want Stmt of type ast.Update, got %T (%#v)", src, i, r.Stmt, r.Stmt)
		return ast.Update{}, false
	}
	return s, true
}

func checkUpdateResult(t *testing.T, src string, i int, r parser.Result, want ast.Update) {
	t.Helper()
	s, ok := asUpdate(t, src, i, r)
	if ok && !sameUpdate(s, want) {
		t.Errorf("ParseScript(%q)[%d]:\n want %#v\n  got %#v", src, i, want, s)
	}
}

// parseN runs ParseScript(src) and fails the test unless it gives n results.
func parseN(t *testing.T, src string, n int) ([]parser.Result, bool) {
	t.Helper()
	got := parser.ParseScript(src)
	if len(got) != n {
		var b strings.Builder
		for _, r := range got {
			b.WriteString("\n  " + describe(r))
		}
		t.Errorf("ParseScript(%q): want %d results, got %d:%s", src, n, len(got), b.String())
		return nil, false
	}
	return got, true
}

// expectUpdate checks that ParseScript(src) gives exactly one Update equal
// to want.
func expectUpdate(t *testing.T, src string, want ast.Update) {
	t.Helper()
	if got, ok := parseN(t, src, 1); ok {
		checkUpdateResult(t, src, 0, got[0], want)
	}
}

// tokErr is one expected single-statement ParseError: at line:col, with Msg
// containing tok (the offending token's text).
type tokErr struct {
	src       string
	line, col int
	tok       string
}

func runTokErrs(t *testing.T, cases []tokErr) {
	t.Helper()
	for _, c := range cases {
		expect(t, c.src, perr(c.line, c.col, c.tok))
	}
}

// ---- Acceptance 1: UPDATE examples ----

func TestUpdateExamples(t *testing.T) {
	expectUpdate(t, "UPDATE users SET age = 23 WHERE id = 4;", ast.Update{
		Table: "users", Set: asns(asn("age", vi(23))), Where: eq(col("id"), ilit(4)),
	})
	expectUpdate(t, "UPDATE Orders SET Total = 0;", ast.Update{
		Table: "orders", Set: asns(asn("total", vi(0))), Where: nil,
	})
}

// Keywords in any case, names folded to lowercase, statements over several
// lines.
func TestUpdateCaseFoldingAndLayout(t *testing.T) {
	expectUpdate(t, "update USERS set AGE = 23 where ID = 4;", ast.Update{
		Table: "users", Set: asns(asn("age", vi(23))), Where: eq(col("id"), ilit(4)),
	})
	expectUpdate(t, "UpDaTe My_Tab2 SeT Col_1 = 'X' WhErE Col_1 = 'y';", ast.Update{
		Table: "my_tab2", Set: asns(asn("col_1", vt("X"))), Where: eq(col("col_1"), tlit("y")),
	})
	expectUpdate(t, "UPDATE\n  t\nSET\n  a = 1, -- one\n  B = 2\nWHERE\n  c = 3\n;", ast.Update{
		Table: "t", Set: asns(asn("a", vi(1)), asn("b", vi(2))), Where: eq(col("c"), ilit(3)),
	})
	expectUpdate(t, "UPDATE t SET a = 1 ;", ast.Update{Table: "t", Set: asns(asn("a", vi(1)))})
}

// ---- Acceptance 2: several assignments ----

func TestUpdateSeveralAssignments(t *testing.T) {
	expectUpdate(t, "UPDATE users SET name = 'Zed', age = 31 WHERE id = 1000;", ast.Update{
		Table: "users", Set: asns(asn("name", vt("Zed")), asn("age", vi(31))), Where: eq(col("id"), ilit(1000)),
	})
	// Duplicate columns are not checked here: both, in order.
	expectUpdate(t, "UPDATE t SET a = 1, a = 2;", ast.Update{
		Table: "t", Set: asns(asn("a", vi(1)), asn("a", vi(2))),
	})
	expectUpdate(t, "UPDATE t SET A = 2, a = 1;", ast.Update{
		Table: "t", Set: asns(asn("a", vi(2)), asn("a", vi(1))),
	})
	// Order is source order, not sorted by name.
	expectUpdate(t, "UPDATE t SET z = 1, b = 'x', m = NULL,y=TRUE;", ast.Update{
		Table: "t", Set: asns(asn("z", vi(1)), asn("b", vt("x")), asn("m", vn()), asn("y", vb(true))),
	})
}

func TestUpdateThousandAssignments(t *testing.T) {
	var b strings.Builder
	want := ast.Update{Table: "t"}
	b.WriteString("UPDATE t SET ")
	for i := 0; i < 1000; i++ {
		if i > 0 {
			b.WriteString(", ")
		}
		name := fmt.Sprintf("c%d", 999-i)
		var v value.Value
		switch i % 4 {
		case 0:
			fmt.Fprintf(&b, "%s = %d", name, i)
			v = vi(int64(i))
		case 1:
			fmt.Fprintf(&b, "%s = 'v%d'", name, i)
			v = vt(fmt.Sprintf("v%d", i))
		case 2:
			fmt.Fprintf(&b, "%s = NULL", name)
			v = vn()
		default:
			fmt.Fprintf(&b, "%s = -%d", name, i)
			v = vi(int64(-i))
		}
		want.Set = append(want.Set, asn(name, v))
	}
	b.WriteString(" WHERE id = 1;")
	want.Where = eq(col("id"), ilit(1))
	expectUpdate(t, b.String(), want)
}

// ---- Acceptance 3: literal values ----

func TestUpdateLiteralValuesFromStep(t *testing.T) {
	expectUpdate(t, "UPDATE t SET a = TRUE, b = false, c = NULL, d = -5, e = 'L''Aquila', f = '', g = 9223372036854775807, h = -9223372036854775808;", ast.Update{
		Table: "t",
		Set: asns(
			asn("a", vb(true)), asn("b", vb(false)), asn("c", vn()), asn("d", vi(-5)),
			asn("e", vt("L'Aquila")), asn("f", vt("")), asn("g", vi(math.MaxInt64)), asn("h", vi(math.MinInt64)),
		),
	})
	expectUpdate(t, "UPDATE users SET age=30 WHERE id=1000;", ast.Update{
		Table: "users", Set: asns(asn("age", vi(30))), Where: eq(col("id"), ilit(1000)),
	})
	expectUpdate(t, "UPDATE t SET a=-30;", ast.Update{Table: "t", Set: asns(asn("a", vi(-30)))})
}

// Each value is exactly what value.Int/Text/Bool/Null build (no stray
// fields), one literal at a time.
func TestUpdateLiteralValuesOneByOne(t *testing.T) {
	cases := []struct {
		lit  string
		want value.Value
	}{
		{"0", vi(0)}, {"-0", vi(0)}, {"7", vi(7)}, {"-1", vi(-1)},
		{"007", vi(7)},
		{"9223372036854775807", vi(math.MaxInt64)},
		{"-9223372036854775808", vi(math.MinInt64)},
		{"true", vb(true)}, {"False", vb(false)}, {"null", vn()}, {"NuLl", vn()},
		{"'0'", vt("0")}, {"'true'", vt("true")}, {"'NULL'", vt("NULL")},
		{"''''", vt("'")}, {"'a''''b'", vt("a''b")},
		{"'  a\tb '", vt("  a\tb ")}, {"'é😀'", vt("é😀")},
		{"'; DROP TABLE x; --'", vt("; DROP TABLE x; --")},
		{"'line1\nline2'", vt("line1\nline2")},
	}
	for _, c := range cases {
		expectUpdate(t, "UPDATE t SET a = "+c.lit+";", ast.Update{Table: "t", Set: asns(asn("a", c.want))})
	}
}

func TestUpdateIntegerOverflow(t *testing.T) {
	src := "UPDATE t SET a = 9223372036854775808; DROP TABLE t;"
	expect(t, src, perr(1, 18, "9223372036854775808"), drop("t"))

	src = "UPDATE t SET a = 1, b = -9223372036854775809; DROP TABLE u;"
	expect(t, src, perr(1, 25, "-9223372036854775809"), drop("u"))

	// The next UPDATE still parses.
	src = "UPDATE t SET a = 99999999999999999999;\nUPDATE t SET a = 2;"
	if got, ok := parseN(t, src, 2); ok {
		checkResult(t, src, 0, got[0], perr(1, 18, "99999999999999999999"))
		checkUpdateResult(t, src, 1, got[1], ast.Update{Table: "t", Set: asns(asn("a", vi(2)))})
	}
}

// ---- Acceptance 5: WHERE equals ParseExpr ----

var whereExprs = []string{
	"id = 4",
	"a BETWEEN 1 AND 2 OR b IS NOT NULL",
	"(a = 1 OR b = 2) AND c <> 'x'",
	"flag",
	"NULL = NULL",
	"u.a >= -5",
	"a IS NULL AND b BETWEEN (1) AND c",
	// More shapes from GRAMMAR §2's expr.
	"a = 40 OR a = 30 AND b = 10",
	"TRUE",
	"'x' < b",
	"(((a)))",
	"a <= 1 AND b > 2 AND c < 3 OR d >= 4",
	"x IS NULL",
}

func TestUpdateWhereEqualsParseExpr(t *testing.T) {
	for _, e := range whereExprs {
		expectUpdate(t, "UPDATE t SET a = 1 WHERE "+e+";", ast.Update{
			Table: "t", Set: asns(asn("a", vi(1))), Where: mustExpr(t, e),
		})
	}
	// With several assignments and across lines.
	expectUpdate(t, "UPDATE t SET a = 1, b = 'z'\nWHERE a BETWEEN 1 AND 2 OR b IS NOT NULL\n;", ast.Update{
		Table: "t", Set: asns(asn("a", vi(1)), asn("b", vt("z"))), Where: mustExpr(t, "a BETWEEN 1 AND 2 OR b IS NOT NULL"),
	})
}

// ---- Acceptance 6: SET values that aren't literals ----

func TestUpdateNonLiteralValuesFromStep(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"UPDATE t SET a = b;", 1, 18, "b"},
		{"UPDATE t SET a = (1);", 1, 18, "("},
		{"UPDATE t SET a = 1 + 2;", 1, 20, "+"},
		{"UPDATE t SET a = - 1;", 1, 18, "-"},
		{"UPDATE t SET a = DEFAULT;", 1, 18, "DEFAULT"},
		{"UPDATE t SET a = u.b;", 1, 18, "u"},
		{"UPDATE t SET a = a + 1;", 1, 18, "a"},
	})
}

func TestUpdateNonLiteralValuesMore(t *testing.T) {
	runTokErrs(t, []tokErr{
		// In a later assignment.
		{"UPDATE t SET a = 1, b = c;", 1, 25, "c"},
		{"UPDATE t SET a = 1, b = (2);", 1, 25, "("},
		{"UPDATE t SET a = 1, b = 'x' || 'y';", 1, 29, "|"},
		// Expressions after a literal.
		{"UPDATE t SET a = 1 = 1;", 1, 20, "="},
		{"UPDATE t SET a = 1 AND TRUE;", 1, 20, "AND"},
		{"UPDATE t SET a = NULL IS NULL;", 1, 23, "IS"},
		{"UPDATE t SET a = 1 * 2;", 1, 20, "*"},
		{"UPDATE t SET a = 'x' 'y';", 1, 22, "y"},
		// Other non-literals.
		{"UPDATE t SET a = *;", 1, 18, "*"},
		{"UPDATE t SET a = NOT TRUE;", 1, 18, "NOT"},
		{"UPDATE t SET a = SELECT;", 1, 18, "SELECT"},
		{"UPDATE t SET a = ;", 1, 18, ";"},
	})
}

// ---- Acceptance 7: malformed assignments ----

func TestUpdateMalformedAssignmentsFromStep(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"UPDATE t SET a == 1;", 1, 17, "="},
		{"UPDATE t SET a <> 1;", 1, 16, "<>"},
		{"UPDATE t SET a 1;", 1, 16, "1"},
		{"UPDATE t SET t.a = 1;", 1, 15, "."},
		{"UPDATE t SET (a, b) = (1, 2);", 1, 14, "("},
		{"UPDATE t SET select = 1;", 1, 14, "select"},
		{"UPDATE t SET;", 1, 13, ";"},
		{"UPDATE t SET a = 1,;", 1, 20, ";"},
		{"UPDATE t SET a = 1 b = 2;", 1, 20, "b"},
	})
}

func TestUpdateMalformedAssignmentsMore(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"UPDATE t SET a;", 1, 15, ";"},
		{"UPDATE t SET a < 1;", 1, 16, "<"},
		{"UPDATE t SET a >= 1;", 1, 16, ">="},
		{"UPDATE t SET 1 = 1;", 1, 14, "1"},
		{"UPDATE t SET 'q' = 1;", 1, 14, "q"},
		{"UPDATE t SET = 1;", 1, 14, "="},
		{"UPDATE t SET , a = 1;", 1, 14, ","},
		{"UPDATE t SET a = 1,, b = 2;", 1, 20, ","},
		{"UPDATE t SET a = 1, WHERE a = 1;", 1, 21, "WHERE"},
		{"UPDATE t SET a = 1, b;", 1, 22, ";"},
		{"UPDATE t SET where = 1;", 1, 14, "where"},
		{"UPDATE t SET a.b.c = 1;", 1, 15, "."},
		{"UPDATE t SET SET a = 1;", 1, 14, "SET"},
		{"UPDATE t SET a = 1 SET b = 2;", 1, 20, "SET"},
	})
}

// ---- Acceptance 8: UPDATE head and tail ----

func TestUpdateHeadTailErrorsFromStep(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"UPDATE t;", 1, 9, ";"},
		{"UPDATE t u SET a = 1;", 1, 10, "u"},
		{"UPDATE SET a = 1;", 1, 8, "SET"},
		{"UPDATE select SET a = 1;", 1, 8, "select"},
		{"UPDATE t SET a = 1 WHERE;", 1, 25, ";"},
		{"UPDATE t SET a = 1 FROM u;", 1, 20, "FROM"},
		{"UPDATE t SET a = 1 RETURNING a;", 1, 20, "RETURNING"},
		{"UPDATE t SET a = 1 WHERE a = 1 ORDER BY a;", 1, 32, "ORDER"},
		{"UPDATE t SET a = 1 WHERE a = 1 LIMIT 1;", 1, 32, "LIMIT"},
		{"UPDATE t SET a = 1 WHERE a != 1;", 1, 28, "!"},
		{"UPDATE t SET a = 1 WHERE NOT a = 1;", 1, 26, "NOT"},
	})
}

func TestUpdateHeadTailErrorsMore(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"UPDATE;", 1, 7, ";"},
		{"UPDATE 'q' SET a = 1;", 1, 8, "q"},
		{"UPDATE 5 SET a = 1;", 1, 8, "5"},
		{"UPDATE t.x SET a = 1;", 1, 9, "."},
		{"UPDATE t, u SET a = 1;", 1, 9, ","},
		{"UPDATE t AS u SET a = 1;", 1, 10, "AS"},
		{"UPDATE t WHERE a = 1;", 1, 10, "WHERE"},
		{"UPDATE t a = 1;", 1, 10, "a"},
		{"UPDATE TABLE t SET a = 1;", 1, 8, "TABLE"},
		{"UPDATE t SET a = 1 WHERE a = 1 WHERE b = 2;", 1, 32, "WHERE"},
		{"UPDATE t SET a = 1 WHERE a = 1 AND;", 1, 35, ";"},
		{"UPDATE t SET a = 1 WHERE a = ;", 1, 30, ";"},
		{"UPDATE t SET a = 1 WHERE a = 1 + 1;", 1, 32, "+"},
		{"UPDATE t SET a = 1 WHERE (a = 1;", 1, 32, ";"},
		{"UPDATE t SET a = 1 WHERE a = 1);", 1, 31, ")"},
		{"UPDATE t SET a = 1 WHERE a LIKE 'x';", 1, 28, "LIKE"},
		{"UPDATE t SET a = 1 WHERE a = 1 OFFSET 1;", 1, 32, "OFFSET"},
	})
}

// ---- Acceptance 10: Step 21's rules for UPDATE ----

func TestUpdateRulesFromStep(t *testing.T) {
	src := "UPDATE t SET a = b; DELETE FROM t;"
	if got, ok := parseN(t, src, 2); ok {
		checkResult(t, src, 0, got[0], perr(1, 18, "b"))
		checkDeleteResult(t, src, 1, got[1], ast.Delete{Table: "t"})
	}
	expect(t, "UPDATE t\nSET a = 1\nWHERE b = ;", perr(3, 11, ";"))
	expect(t, "UPDATE t SET a = 1", perr(1, 1, "unterminated"))
	expect(t, "UPDATE t SET a = 'x; DELETE FROM t;", perr(1, 18, "unterminated"))
}

// A statement cut short by the end of input is unterminated at its first
// token, wherever it stops.
func TestUpdateUnterminatedMore(t *testing.T) {
	for _, src := range []string{
		"UPDATE",
		"UPDATE t",
		"UPDATE t SET",
		"UPDATE t SET a",
		"UPDATE t SET a =",
		"UPDATE t SET a = 1,",
		"UPDATE t SET a = 1, b = 2",
		"UPDATE t SET a = 1 WHERE",
		"UPDATE t SET a = 1 WHERE a = 1",
		"UPDATE t SET a = 1 WHERE (a = 1",
		"UPDATE t SET a = 1 WHERE a = 1 -- ;",
		"update t set a = 1\n",
	} {
		expect(t, src, perr(1, 1, "unterminated"))
	}
	expect(t, "DROP TABLE a;\n  UPDATE t SET a = 1", drop("a"), perr(2, 3, "unterminated"))
	// An earlier error wins over the end of input.
	expect(t, "UPDATE t SET a = b", perr(1, 18, "b"))
	expect(t, "UPDATE t u", perr(1, 10, "u"))
	// Unterminated strings, wherever they start.
	expect(t, "UPDATE t SET a = 1, b = 'x", perr(1, 25, "unterminated"))
	expect(t, "UPDATE t SET a = 1 WHERE b = 'it''s; DROP TABLE x;", perr(1, 30, "unterminated"))
}

func TestUpdateRecovery(t *testing.T) {
	src := "UPDATE t SET a = 1 + 2; UPDATE u SET b = 'ok';\nDROP TABLE z; UPDATE t SET; DELETE FROM w WHERE x IS NULL;"
	if got, ok := parseN(t, src, 5); ok {
		checkResult(t, src, 0, got[0], perr(1, 20, "+"))
		checkUpdateResult(t, src, 1, got[1], ast.Update{Table: "u", Set: asns(asn("b", vt("ok")))})
		checkResult(t, src, 2, got[2], drop("z"))
		checkResult(t, src, 3, got[3], perr(2, 27, ";"))
		checkDeleteResult(t, src, 4, got[4], ast.Delete{Table: "w", Where: isNull(col("x"))})
	}
	// A ';' inside a SET string does not end the statement.
	src = "UPDATE t SET a = 'x;y' WHERE b = '--'; DROP TABLE q;"
	if got, ok := parseN(t, src, 2); ok {
		checkUpdateResult(t, src, 0, got[0], ast.Update{Table: "t", Set: asns(asn("a", vt("x;y"))), Where: eq(col("b"), tlit("--"))})
		checkResult(t, src, 1, got[1], drop("q"))
	}
	// Mixed with INSERT and SELECT.
	src = "INSERT INTO t VALUES (1); UPDATE t SET a = 2 WHERE a = 1; SELECT * FROM t;"
	if got, ok := parseN(t, src, 3); ok {
		checkInsertResult(t, src, 0, got[0], ast.Insert{Table: "t", Rows: [][]value.Value{row(vi(1))}})
		checkUpdateResult(t, src, 1, got[1], ast.Update{Table: "t", Set: asns(asn("a", vi(2))), Where: eq(col("a"), ilit(1))})
		checkSelectResult(t, src, 2, got[2], ast.Select{Star: true, From: tref("t", "")})
	}
}

// checkSelectResult checks r against want as expectSelect does.
func checkSelectResult(t *testing.T, src string, i int, r parser.Result, want ast.Select) {
	t.Helper()
	s, ok := asSelect(t, src, i, r)
	if ok && !sameSelect(s, want) {
		t.Errorf("ParseScript(%q)[%d]:\n want %#v\n  got %#v", src, i, want, s)
	}
}

// ---- Acceptance 11: the battery's UPDATEs and DELETEs ----

func TestUpdateDeleteBatteryLines(t *testing.T) {
	lines := batteryLines(t)
	for _, n := range []int{176, 177, 178, 179, 181, 183, 184, 187, 213, 226} {
		src := batteryRange(t, lines, n, n)
		got, ok := parseN(t, src, 1)
		if !ok {
			continue
		}
		if got[0].Err != nil {
			t.Errorf("battery line %d %q: want success, got %v", n, src, got[0].Err)
		}
	}
	line := func(n int) string { return batteryRange(t, lines, n, n) }
	expectUpdate(t, line(176), ast.Update{Table: "users", Set: asns(asn("age", vi(23))), Where: eq(col("id"), ilit(4))})
	expectDelete(t, line(177), ast.Delete{Table: "users", Where: eq(col("id"), ilit(4))})
	expectUpdate(t, line(178), ast.Update{Table: "users", Set: asns(asn("age", vi(50))), Where: eq(col("id"), ilit(999))})
	expectDelete(t, line(179), ast.Delete{Table: "users", Where: eq(col("id"), ilit(999))})
	expectUpdate(t, line(181), ast.Update{Table: "users", Set: asns(asn("age", vi(30))), Where: eq(col("id"), ilit(1000))})
	expectUpdate(t, line(183), ast.Update{Table: "orders", Set: asns(asn("total", vi(0)))})
	expectUpdate(t, line(184), ast.Update{
		Table: "users", Set: asns(asn("name", vt("Zed")), asn("age", vi(31))), Where: eq(col("id"), ilit(1000)),
	})
	expectDelete(t, line(187), ast.Delete{Table: "users", Where: eq(col("id"), ilit(3))})
	expectUpdate(t, line(213), ast.Update{Table: "users", Set: asns(asn("age", vt("x"))), Where: eq(col("id"), ilit(1))})
	expectDelete(t, line(226), ast.Delete{Table: "users"})

	// Lines 176-179 together: four statements in source order.
	src := batteryRange(t, lines, 176, 179)
	if got, ok := parseN(t, src, 4); ok {
		asUpdate(t, src, 0, got[0])
		asDelete(t, src, 1, got[1])
		asUpdate(t, src, 2, got[2])
		asDelete(t, src, 3, got[3])
	}
}
