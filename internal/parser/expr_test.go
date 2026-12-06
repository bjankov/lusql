package parser_test

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"lusql/internal/ast"
	"lusql/internal/dberr"
	"lusql/internal/parser"
	"lusql/internal/value"
)

// Compile-time checks of the Step 22 interface: every node is a struct value
// implementing the sealed ast.Expr, with the named fields.
var (
	_ ast.Expr = ast.ColumnRef{Table: "", Column: ""}
	_ ast.Expr = ast.Literal{Value: value.Value{}}
	_ ast.Expr = ast.Compare{Op: ast.OpEq, Left: nil, Right: nil}
	_ ast.Expr = ast.And{Left: nil, Right: nil}
	_ ast.Expr = ast.Or{Left: nil, Right: nil}
	_ ast.Expr = ast.IsNull{Expr: nil, Not: false}
	_ ast.Expr = ast.Between{Expr: nil, Low: nil, High: nil}

	_ func(string) (ast.Expr, error) = parser.ParseExpr
)

// ---- tree builders (values, as the acceptance lines write them) ----

func c(name string) ast.Expr       { return ast.ColumnRef{Column: name} }
func qc(tbl, name string) ast.Expr { return ast.ColumnRef{Table: tbl, Column: name} }
func lit(v value.Value) ast.Expr   { return ast.Literal{Value: v} }
func li(n int64) ast.Expr          { return lit(value.Int(n)) }
func lt(s string) ast.Expr         { return lit(value.Text(s)) }
func lb(b bool) ast.Expr           { return lit(value.Bool(b)) }
func lnull() ast.Expr              { return lit(value.Null()) }

func cmp(op ast.CmpOp, l, r ast.Expr) ast.Expr { return ast.Compare{Op: op, Left: l, Right: r} }
func eq(l, r ast.Expr) ast.Expr                { return cmp(ast.OpEq, l, r) }
func and(l, r ast.Expr) ast.Expr               { return ast.And{Left: l, Right: r} }
func or(l, r ast.Expr) ast.Expr                { return ast.Or{Left: l, Right: r} }
func isNull(e ast.Expr) ast.Expr               { return ast.IsNull{Expr: e} }
func isNotNull(e ast.Expr) ast.Expr            { return ast.IsNull{Expr: e, Not: true} }
func between(e, lo, hi ast.Expr) ast.Expr      { return ast.Between{Expr: e, Low: lo, High: hi} }

// expectExpr checks that ParseExpr(src) succeeds with exactly want. DeepEqual
// on the interface also compares dynamic types, so a pointer node or a stray
// field in a Value fails.
func expectExpr(t *testing.T, src string, want ast.Expr) {
	t.Helper()
	got, err := parser.ParseExpr(src)
	if err != nil {
		t.Errorf("ParseExpr(%q): want %#v, got error %v", src, want, err)
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseExpr(%q):\n want %#v\n  got %#v", src, want, got)
	}
}

// expectErr checks that ParseExpr(src) fails with a *dberr.ParseError at
// line:col whose Msg contains every string in msg.
func expectErr(t *testing.T, src string, line, col int, msg ...string) {
	t.Helper()
	got, err := parser.ParseExpr(src)
	if err == nil {
		t.Errorf("ParseExpr(%q): want ParseError at %d:%d, got %#v and nil error", src, line, col, got)
		return
	}
	var pe *dberr.ParseError
	if !errors.As(err, &pe) {
		t.Errorf("ParseExpr(%q): want *dberr.ParseError, got %T: %v", src, err, err)
		return
	}
	if pe.Line != line || pe.Col != col {
		t.Errorf("ParseExpr(%q): want ParseError at %d:%d, got %d:%d (%q)", src, line, col, pe.Line, pe.Col, pe.Msg)
	}
	for _, m := range msg {
		if !strings.Contains(pe.Msg, m) {
			t.Errorf("ParseExpr(%q): Msg %q does not contain %q", src, pe.Msg, m)
		}
	}
}

type exprCase struct {
	src  string
	want ast.Expr
}

type errCase struct {
	src       string
	line, col int
}

func runExprCases(t *testing.T, cases []exprCase) {
	t.Helper()
	for _, k := range cases {
		expectExpr(t, k.src, k.want)
	}
}

func runErrCases(t *testing.T, cases []errCase) {
	t.Helper()
	for _, k := range cases {
		expectErr(t, k.src, k.line, k.col)
	}
}

// ---- Acceptance 1: column references and literals ----

func TestExprOperandsFromStep(t *testing.T) {
	runExprCases(t, []exprCase{
		{"age", c("age")},
		{"U.City_ID", qc("u", "city_id")},
		{"u . city_id", qc("u", "city_id")},
		{"5", li(5)},
		{"-5", li(-5)},
		{"'x'", lt("x")},
		{"TRUE", lb(true)},
		{"false", lb(false)},
		{"NULL", lnull()},
	})
}

func TestExprOperandsMore(t *testing.T) {
	runExprCases(t, []exprCase{
		{"AGE", c("age")},
		{"MiXeD_9", c("mixed_9")},
		{"_", c("_")},
		{"plan", c("plan")}, // not reserved
		{"u.name", qc("u", "name")},
		{"u\t.\n\tname", qc("u", "name")},
		{"u -- c\n . name", qc("u", "name")},
		{"  age  ", c("age")},
		{"\n age -- trailing comment", c("age")},
		{"True", lb(true)},
		{"tRuE", lb(true)},
		{"FALSE", lb(false)},
		{"null", lnull()},
		{"Null", lnull()},
		{"0", li(0)},
		{"'MiXeD'", lt("MiXeD")}, // strings are not folded
		{"'TRUE'", lt("TRUE")},
		{"'NULL'", lt("NULL")},
	})
}

// ---- Acceptance 2: integer range ----

func TestExprIntegerRangeFromStep(t *testing.T) {
	runExprCases(t, []exprCase{
		{"9223372036854775807", li(math.MaxInt64)},
		{"-9223372036854775808", li(math.MinInt64)},
		{"007", li(7)},
		{"-0", li(0)},
	})
	runErrCases(t, []errCase{
		{"9223372036854775808", 1, 1},
		{"-9223372036854775809", 1, 1},
		{"99999999999999999999", 1, 1},
	})
}

func TestExprIntegerRangeMore(t *testing.T) {
	runExprCases(t, []exprCase{
		{"9223372036854775806", li(math.MaxInt64 - 1)},
		{"-9223372036854775807", li(math.MinInt64 + 1)},
		{"-007", li(-7)},
		{"0000000000000000000009223372036854775807", li(math.MaxInt64)},
		{"-0000000000000000000009223372036854775808", li(math.MinInt64)},
		{"a = 9223372036854775807", eq(c("a"), li(math.MaxInt64))},
		{"a=-9223372036854775808", eq(c("a"), li(math.MinInt64))},
	})
	runErrCases(t, []errCase{
		{"0000000000000000000009223372036854775808", 1, 1},
		{"18446744073709551616", 1, 1},
		{"-99999999999999999999", 1, 1},
		// The error is at the literal's first character wherever it is.
		{"a = 9223372036854775808", 1, 5},
		{"a=-9223372036854775809", 1, 3},
		{"9223372036854775808 = a", 1, 1},
		{"a BETWEEN 1 AND 9223372036854775808", 1, 17},
		{"a = 1 AND\n  b = -9223372036854775809", 2, 7},
	})
}

// ---- Acceptance 3: string decoding ----

func TestExprStringsFromStep(t *testing.T) {
	runExprCases(t, []exprCase{
		{"'L''Aquila'", lt("L'Aquila")},
		{"''", lt("")},
		{"''''", lt("'")},
		{"'a;b--c\nd é \xff z'", lt("a;b--c\nd é \xff z")},
	})
}

func TestExprStringsMore(t *testing.T) {
	runExprCases(t, []exprCase{
		{"''''''", lt("''")},
		{"'a'''", lt("a'")},
		{"'''a'", lt("'a")},
		{"'it''s ''quoted'''", lt("it's 'quoted'")},
		{"' '", lt(" ")},
		{"'é'", lt("é")},
		{"'\xff'", lt("\xff")},
		{"';'", lt(";")},
		{"'--'", lt("--")},
		{"'\n'", lt("\n")},
		{"'\\n'", lt(`\n`)}, // no escapes other than ''
		{"'a\tb\r\nc'", lt("a\tb\r\nc")},
		{"a = '--' AND b = ';'", and(eq(c("a"), lt("--")), eq(c("b"), lt(";")))},
		{"a='x'", eq(c("a"), lt("x"))},
	})
}

// ---- Acceptance 4: comparisons ----

func TestExprComparisonsFromStep(t *testing.T) {
	ops := []struct {
		text string
		op   ast.CmpOp
	}{
		{"=", ast.OpEq}, {"<>", ast.OpNe}, {"<", ast.OpLt},
		{"<=", ast.OpLe}, {">", ast.OpGt}, {">=", ast.OpGe},
	}
	for _, o := range ops {
		expectExpr(t, "a "+o.text+" 1", cmp(o.op, c("a"), li(1)))
	}
	runExprCases(t, []exprCase{
		{"1 = a", eq(li(1), c("a"))},
		{"NULL = NULL", eq(lnull(), lnull())},
		{"a = b", eq(c("a"), c("b"))},
		{"'x' < u.name", cmp(ast.OpLt, lt("x"), qc("u", "name"))},
		{"age=-30", eq(c("age"), li(-30))},
	})
}

func TestExprComparisonsMore(t *testing.T) {
	ops := []struct {
		text string
		op   ast.CmpOp
	}{
		{"=", ast.OpEq}, {"<>", ast.OpNe}, {"<", ast.OpLt},
		{"<=", ast.OpLe}, {">", ast.OpGt}, {">=", ast.OpGe},
	}
	for _, o := range ops {
		// No whitespace, reversed operands, qualified names, mixed literals.
		expectExpr(t, "a"+o.text+"1", cmp(o.op, c("a"), li(1)))
		expectExpr(t, "-1"+o.text+"T.X", cmp(o.op, li(-1), qc("t", "x")))
		expectExpr(t, "'s' "+o.text+" FALSE", cmp(o.op, lt("s"), lb(false)))
		expectExpr(t, "a "+o.text+" NULL", cmp(o.op, c("a"), lnull()))
	}
	runExprCases(t, []exprCase{
		{"a<-1", cmp(ast.OpLt, c("a"), li(-1))},
		{"a<>-1", cmp(ast.OpNe, c("a"), li(-1))},
		{"a>=-1", cmp(ast.OpGe, c("a"), li(-1))},
		{"TRUE = b", eq(lb(true), c("b"))},
		{"u.a = v.b", eq(qc("u", "a"), qc("v", "b"))},
		{"a\n=\n1", eq(c("a"), li(1))},
	})
	if ast.OpEq != 0 || ast.OpNe != 1 || ast.OpLt != 2 || ast.OpLe != 3 || ast.OpGt != 4 || ast.OpGe != 5 {
		t.Errorf("CmpOp constants: want OpEq..OpGe = 0..5, got %d %d %d %d %d %d",
			ast.OpEq, ast.OpNe, ast.OpLt, ast.OpLe, ast.OpGt, ast.OpGe)
	}
}

// Operators are single tokens: split forms are errors at the second piece.
func TestExprSplitOperatorsAreErrors(t *testing.T) {
	runErrCases(t, []errCase{
		{"a < > 1", 1, 5},
		{"a < = 1", 1, 5},
		{"a > = 1", 1, 5},
		{"a >< 1", 1, 4},
		{"a == 1", 1, 4},
		{"a =< 1", 1, 4},
	})
}

// ---- Acceptance 5: IS [NOT] NULL ----

func TestExprIsNullFromStep(t *testing.T) {
	runExprCases(t, []exprCase{
		{"a IS NULL", isNull(c("a"))},
		{"a is not null", isNotNull(c("a"))},
		{"NULL IS NULL", isNull(lnull())},
	})
}

func TestExprIsNullMore(t *testing.T) {
	runExprCases(t, []exprCase{
		{"u.a Is Not Null", isNotNull(qc("u", "a"))},
		{"5 IS NOT NULL", isNotNull(li(5))},
		{"'x' IS NULL", isNull(lt("x"))},
		{"TRUE IS NULL", isNull(lb(true))},
		{"a\nIS\n-- c\nNOT\nNULL", isNotNull(c("a"))},
		{"(a = 1) IS NULL", isNull(eq(c("a"), li(1)))},
		{"(a IS NULL) IS NOT NULL", isNotNull(isNull(c("a")))},
	})
	runErrCases(t, []errCase{
		{"a IS 5", 1, 6},
		{"a IS TRUE", 1, 6},
		{"a IS NOT TRUE", 1, 10},
		{"a IS NOT NOT NULL", 1, 10},
		{"a IS NOT NULL NULL", 1, 15},
		{"a NULL", 1, 3},
		{"IS NULL", 1, 1},
	})
}

// ---- Acceptance 6: BETWEEN ----

func TestExprBetweenFromStep(t *testing.T) {
	runExprCases(t, []exprCase{
		{"a BETWEEN 1 AND 2", between(c("a"), li(1), li(2))},
		{"a BETWEEN -5 AND b.c", between(c("a"), li(-5), qc("b", "c"))},
		{"a BETWEEN (1) AND (2)", between(c("a"), li(1), li(2))},
		{"a BETWEEN 1 AND 2 AND b = 3", and(between(c("a"), li(1), li(2)), eq(c("b"), li(3)))},
	})
}

func TestExprBetweenMore(t *testing.T) {
	runExprCases(t, []exprCase{
		{"a between 'x' and NULL", between(c("a"), lt("x"), lnull())},
		{"1 BETWEEN a AND b", between(li(1), c("a"), c("b"))},
		{"a BETWEEN 1 AND 2 OR b BETWEEN 3 AND 4",
			or(between(c("a"), li(1), li(2)), between(c("b"), li(3), li(4)))},
		{"b = 3 AND a BETWEEN 1 AND 2", and(eq(c("b"), li(3)), between(c("a"), li(1), li(2)))},
		{"a BETWEEN 1 AND 2 AND b BETWEEN 3 AND 4 AND c",
			and(and(between(c("a"), li(1), li(2)), between(c("b"), li(3), li(4))), c("c"))},
		// A parenthesised expression is an operand anywhere.
		{"a BETWEEN (b = 1) AND (c OR d)",
			between(c("a"), eq(c("b"), li(1)), or(c("c"), c("d")))},
		{"(a BETWEEN 1 AND 2) BETWEEN (b) AND (c)",
			between(between(c("a"), li(1), li(2)), c("b"), c("c"))},
		{"a BETWEEN ((1)) AND 2", between(c("a"), li(1), li(2))},
	})
	runErrCases(t, []errCase{
		{"a BETWEEN AND 2", 1, 11},
		{"a BETWEEN 1 2", 1, 13},
		{"a BETWEEN 1 = 1 AND 2", 1, 13},
		{"a BETWEEN 1 AND b = 3", 1, 19},
		{"a BETWEEN 1 AND 2 IS NULL", 1, 19},
		{"a BETWEEN 1 AND b IS NULL", 1, 19},
		{"a BETWEEN 1 AND 2 AND", 1, 22},
		{"BETWEEN 1 AND 2", 1, 1},
	})
}

// ---- Acceptance 7: precedence and associativity ----

func TestExprPrecedenceFromStep(t *testing.T) {
	a40, a30, b10 := eq(c("a"), li(40)), eq(c("a"), li(30)), eq(c("b"), li(10))
	runExprCases(t, []exprCase{
		{"a = 40 OR a = 30 AND b = 10", or(a40, and(a30, b10))},
		{"(a = 40 OR a = 30) AND b = 10", and(or(a40, a30), b10)},
		{"a OR b AND c OR d", or(or(c("a"), and(c("b"), c("c"))), c("d"))},
		{"a AND b AND c", and(and(c("a"), c("b")), c("c"))},
		{"a OR b OR c", or(or(c("a"), c("b")), c("c"))},
		{"x IS NULL AND y BETWEEN 1 AND 2 OR z",
			or(and(isNull(c("x")), between(c("y"), li(1), li(2))), c("z"))},
	})
}

func TestExprPrecedenceMore(t *testing.T) {
	runExprCases(t, []exprCase{
		{"a AND b OR c", or(and(c("a"), c("b")), c("c"))},
		{"a OR b AND c", or(c("a"), and(c("b"), c("c")))},
		{"a AND b OR c AND d", or(and(c("a"), c("b")), and(c("c"), c("d")))},
		{"a OR b AND c AND d OR e",
			or(or(c("a"), and(and(c("b"), c("c")), c("d"))), c("e"))},
		{"a AND (b OR c)", and(c("a"), or(c("b"), c("c")))},
		{"a AND (b AND c)", and(c("a"), and(c("b"), c("c")))},
		{"a OR (b OR c)", or(c("a"), or(c("b"), c("c")))},
		{"a and b or c", or(and(c("a"), c("b")), c("c"))},
		{"a = 1 AND b <> 2", and(eq(c("a"), li(1)), cmp(ast.OpNe, c("b"), li(2)))},
		{"a < 1 OR b >= 2", or(cmp(ast.OpLt, c("a"), li(1)), cmp(ast.OpGe, c("b"), li(2)))},
		{"a IS NOT NULL OR b IS NULL", or(isNotNull(c("a")), isNull(c("b")))},
		{"a = 1 AND b BETWEEN 2 AND 3 AND c IS NULL",
			and(and(eq(c("a"), li(1)), between(c("b"), li(2), li(3))), isNull(c("c")))},
		{"a=1 AND b=2", and(eq(c("a"), li(1)), eq(c("b"), li(2)))},
		{"(a)OR(b)", or(c("a"), c("b"))},
	})
	runErrCases(t, []errCase{
		{"AND a", 1, 1},
		{"OR", 1, 1},
		{"a AND OR b", 1, 7},
		{"a OR AND b", 1, 6},
		{"a AND AND b", 1, 7},
		{"a b", 1, 3},
	})
}

// ---- Acceptance 8: parentheses ----

func TestExprParenthesesFromStep(t *testing.T) {
	runExprCases(t, []exprCase{
		{"((a))", c("a")},
		{"(a) = (1)", eq(c("a"), li(1))},
		{"(a = 1) = TRUE", eq(eq(c("a"), li(1)), lb(true))},
	})
}

func TestExprParenthesesMore(t *testing.T) {
	runExprCases(t, []exprCase{
		{"(a)", c("a")},
		{"(5)", li(5)},
		{"(NULL)", lnull()},
		{"('x')", lt("x")},
		{"( a = 1 )", eq(c("a"), li(1))},
		{"((a = 1))", eq(c("a"), li(1))},
		{"a = (b = c)", eq(c("a"), eq(c("b"), c("c")))},
		{"(a = b) = (c = d)", eq(eq(c("a"), c("b")), eq(c("c"), c("d")))},
		{"(a = 1) <> (b IS NULL)", cmp(ast.OpNe, eq(c("a"), li(1)), isNull(c("b")))},
		{"(a OR b) = (c AND d)", eq(or(c("a"), c("b")), and(c("c"), c("d")))},
		{"(u.a)", qc("u", "a")},
		{"(a OR b) AND (c OR d)", and(or(c("a"), c("b")), or(c("c"), c("d")))},
		{"((a OR b)) AND c", and(or(c("a"), c("b")), c("c"))},
	})
	runErrCases(t, []errCase{
		{"(a)(b)", 1, 4},
		{"(a))", 1, 4},
		{")", 1, 1},
		{"a = ()", 1, 6},
		{"(a = 1) b", 1, 9},
	})
}

// ---- Acceptance 9: non-associative predicates ----

func TestExprNonAssociativeFromStep(t *testing.T) {
	runErrCases(t, []errCase{
		{"a = b = c", 1, 7},
		{"a < b < c", 1, 7},
		{"a IS NULL IS NULL", 1, 11},
		{"a = b IS NULL", 1, 7},
		{"a IS NULL = TRUE", 1, 11},
		{"a BETWEEN 1 AND 2 BETWEEN 3 AND 4", 1, 19},
		{"a BETWEEN 1 AND 2 = 3", 1, 19},
	})
}

func TestExprNonAssociativeMore(t *testing.T) {
	runErrCases(t, []errCase{
		{"a <> b <> c", 1, 8},
		{"a <= b >= c", 1, 8},
		{"a = b BETWEEN 1 AND 2", 1, 7},
		{"a IS NOT NULL IS NULL", 1, 15},
		{"a IS NULL BETWEEN 1 AND 2", 1, 11},
		{"a BETWEEN 1 AND 2 IS NOT NULL", 1, 19},
		{"x AND a = b = c", 1, 13},
		{"a = b = c OR x", 1, 7},
		{"(a = b) = c = d", 1, 13},
		{"a = 1\n= 2", 2, 1},
	})
}

// ---- Acceptance 10: constructs GRAMMAR §1/§5 rejects ----

func TestExprRejectedConstructsFromStep(t *testing.T) {
	runErrCases(t, []errCase{
		{"NOT a", 1, 1},
		{"a NOT BETWEEN 1 AND 2", 1, 3},
		{"a IS NOT 5", 1, 10},
		{"a != 1", 1, 3},
		{"a + 1", 1, 3},
		{"a - 1", 1, 3},
		{"a = -b", 1, 5},
		{"a LIKE 'x'", 1, 3},
		{"a IN (1)", 1, 3},
		{"a.b.c", 1, 4},
		{"a.*", 1, 3},
		{"*", 1, 1},
		{"count(a)", 1, 6},
		{"a BETWEEN 1 OR 2", 1, 13},
		{"a = 1;", 1, 6},
		{"a = 1 b", 1, 7},
		{"a = select", 1, 5},
		{`"a" = 1`, 1, 1},
	})
}

func TestExprRejectedConstructsMore(t *testing.T) {
	runErrCases(t, []errCase{
		{"a AND NOT b", 1, 7},
		{"a = NOT b", 1, 5},
		{"a NOT IN (1)", 1, 3},
		{"a NOT LIKE 'x'", 1, 3},
		{"a * 1", 1, 3},
		{"a / 1", 1, 3},
		{"a-1", 1, 2}, // `-1` is one literal token following a complete operand
		{"- 5", 1, 1},
		{"a = - 5", 1, 5},
		{"a = 1 + 2", 1, 7},
		{"a.", 1, 3},
		{".a", 1, 1},
		{"a.1", 1, 3},
		{"a.select", 1, 3},
		{"a . b . c", 1, 7},
		{"t.* = 1", 1, 3},
		{"a = *", 1, 5},
		{"a = b, c", 1, 6},
		{",", 1, 1},
		{"a = 1 ;", 1, 7},
		{";", 1, 1},
		{"a = 1; b = 2", 1, 6},
		{"select", 1, 1},
		{"WHERE a = 1", 1, 1},
		{"a = 1 ORDER BY a", 1, 7},
		{"a = \"b\"", 1, 5},
		{"a = 1 @", 1, 7},
		{"a = 1 \xff", 1, 7},
		{"a = TRUE.x", 1, 9},
		{"'é' = a b", 1, 9}, // columns count code points
		{"a = 1\n  b", 2, 3},
		{"a\t= 1 x", 1, 7},
	})
}

// ---- Acceptance 11: input that ends early ----

func TestExprEarlyEOFFromStep(t *testing.T) {
	runErrCases(t, []errCase{
		{"", 1, 1},
		{"   ", 1, 4},
		{"-- c", 1, 5},
		{"a =", 1, 4},
		{"a AND", 1, 6},
		{"(a = 1", 1, 7},
		{"a BETWEEN 1", 1, 12},
		{"a BETWEEN 1 AND", 1, 16},
		{"a IS", 1, 5},
		{"a IS NOT", 1, 9},
		{"()", 1, 2},
		{"a = 1)", 1, 6},
	})
	expectErr(t, "'abc", 1, 1, "unterminated")
}

func TestExprEarlyEOFMore(t *testing.T) {
	runErrCases(t, []errCase{
		{"\n", 2, 1},
		{"a =\n", 2, 1},
		{"a = -- c", 1, 9},
		{"a OR", 1, 5},
		{"a = 1 AND b =", 1, 14},
		{"(", 1, 2},
		{"((a)", 1, 5},
		{"(a", 1, 3},
		{"a BETWEEN", 1, 10},
		{"a <>", 1, 5},
		{"u.", 1, 3},
		{"a =\n  -- c\n", 3, 1},
		{"'é' =", 1, 6},
	})
	expectErr(t, "a = 'abc", 1, 5, "unterminated")
	expectErr(t, "a = 1 AND\n b = 'x''", 2, 6, "unterminated")
	expectErr(t, "'", 1, 1, "unterminated")
}

// ---- Acceptance 12: deep nesting and long chains ----

func TestExprDeepParentheses(t *testing.T) {
	const n = 1000
	src := strings.Repeat("(", n) + "a = 1" + strings.Repeat(")", n)
	expectExpr(t, src, eq(c("a"), li(1)))

	// One closing parenthesis short: the error is at EOF.
	short := strings.Repeat("(", n) + "a = 1" + strings.Repeat(")", n-1)
	expectErr(t, short, 1, len(short)+1)
	// One too many: the error is at the extra `)`.
	extra := src + ")"
	expectErr(t, extra, 1, len(src)+1)
}

// checkChain walks a left-deep chain of n operands built by mk and checks the
// k-th right operand is a = k, without recursion.
func checkChain(t *testing.T, kind string, got ast.Expr, n int) {
	t.Helper()
	e := got
	for k := n - 1; k >= 1; k-- {
		var l, r ast.Expr
		switch node := e.(type) {
		case ast.Or:
			if kind != "OR" {
				t.Fatalf("%s chain: at depth %d got %T", kind, n-1-k, e)
			}
			l, r = node.Left, node.Right
		case ast.And:
			if kind != "AND" {
				t.Fatalf("%s chain: at depth %d got %T", kind, n-1-k, e)
			}
			l, r = node.Left, node.Right
		default:
			t.Fatalf("%s chain: at depth %d got %T, want ast.%s", kind, n-1-k, e, map[string]string{"OR": "Or", "AND": "And"}[kind])
		}
		if want := eq(c("a"), li(int64(k))); !reflect.DeepEqual(r, want) {
			t.Fatalf("%s chain: right operand %d: want %#v, got %#v", kind, k, want, r)
		}
		e = l
	}
	if want := eq(c("a"), li(0)); !reflect.DeepEqual(e, want) {
		t.Fatalf("%s chain: leftmost operand: want %#v, got %#v", kind, want, e)
	}
}

func chainSrc(op string, n int) string {
	var b strings.Builder
	for k := 0; k < n; k++ {
		if k > 0 {
			b.WriteString(" " + op + " ")
		}
		fmt.Fprintf(&b, "a = %d", k)
	}
	return b.String()
}

func TestExprLongOrChain(t *testing.T) {
	const n = 10000
	got, err := parser.ParseExpr(chainSrc("OR", n))
	if err != nil {
		t.Fatalf("ParseExpr(10000 ORs): %v", err)
	}
	checkChain(t, "OR", got, n)
}

func TestExprLongAndChain(t *testing.T) {
	const n = 10000
	got, err := parser.ParseExpr(chainSrc("AND", n))
	if err != nil {
		t.Fatalf("ParseExpr(10000 ANDs): %v", err)
	}
	checkChain(t, "AND", got, n)
}

// ---- general ----

// ParseExpr does not share state between calls.
func TestParseExprIsRepeatable(t *testing.T) {
	for i := 0; i < 3; i++ {
		expectErr(t, "a = b = c", 1, 7)
		expectExpr(t, "a = 40 OR a = 30 AND b = 10",
			or(eq(c("a"), li(40)), and(eq(c("a"), li(30)), eq(c("b"), li(10)))))
	}
}
