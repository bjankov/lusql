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

// Compile-time checks of the Step 22 interface: every node is a value type
// implementing the sealed ast.Expr, with the named fields.
var (
	_ ast.Expr  = ast.ColumnRef{Table: "", Column: ""}
	_ ast.Expr  = ast.Literal{Value: value.Null()}
	_ ast.Expr  = ast.Compare{Op: ast.OpEq, Left: nil, Right: nil}
	_ ast.Expr  = ast.And{Left: nil, Right: nil}
	_ ast.Expr  = ast.Or{Left: nil, Right: nil}
	_ ast.Expr  = ast.IsNull{Expr: nil, Not: false}
	_ ast.Expr  = ast.Between{Expr: nil, Low: nil, High: nil}
	_ ast.CmpOp = ast.OpNe
	_           = []ast.CmpOp{ast.OpEq, ast.OpNe, ast.OpLt, ast.OpLe, ast.OpGt, ast.OpGe}

	_ func(string) (ast.Expr, error) = parser.ParseExpr
)

// ---- builders for expected trees ----

func col(c string) ast.Expr       { return ast.ColumnRef{Column: c} }
func qcol(t, c string) ast.Expr   { return ast.ColumnRef{Table: t, Column: c} }
func lit(v value.Value) ast.Expr  { return ast.Literal{Value: v} }
func ilit(i int64) ast.Expr       { return lit(value.Int(i)) }
func tlit(s string) ast.Expr      { return lit(value.Text(s)) }
func blit(b bool) ast.Expr        { return lit(value.Bool(b)) }
func nlit() ast.Expr              { return lit(value.Null()) }
func and(l, r ast.Expr) ast.Expr  { return ast.And{Left: l, Right: r} }
func or(l, r ast.Expr) ast.Expr   { return ast.Or{Left: l, Right: r} }
func isNull(e ast.Expr) ast.Expr  { return ast.IsNull{Expr: e} }
func notNull(e ast.Expr) ast.Expr { return ast.IsNull{Expr: e, Not: true} }
func between(e, lo, hi ast.Expr) ast.Expr {
	return ast.Between{Expr: e, Low: lo, High: hi}
}
func cmp(op ast.CmpOp, l, r ast.Expr) ast.Expr { return ast.Compare{Op: op, Left: l, Right: r} }
func eq(l, r ast.Expr) ast.Expr                { return cmp(ast.OpEq, l, r) }

// expectExpr checks that ParseExpr(src) succeeds with exactly want.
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

// expectExprErr checks that ParseExpr(src) fails with a *dberr.ParseError at
// line:col whose Msg contains every string in msg.
func expectExprErr(t *testing.T, src string, line, col int, msg ...string) {
	t.Helper()
	got, err := parser.ParseExpr(src)
	if err == nil {
		t.Errorf("ParseExpr(%q): want ParseError at %d:%d, got %#v", src, line, col, got)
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

// ---- Acceptance 1: column references and literals ----

func TestExprColumnRefsAndLiterals(t *testing.T) {
	expectExpr(t, "age", col("age"))
	expectExpr(t, "U.City_ID", qcol("u", "city_id"))
	expectExpr(t, "u . city_id", qcol("u", "city_id"))
	expectExpr(t, "5", ilit(5))
	expectExpr(t, "-5", ilit(-5))
	expectExpr(t, "'x'", tlit("x"))
	expectExpr(t, "TRUE", blit(true))
	expectExpr(t, "false", blit(false))
	expectExpr(t, "NULL", nlit())
}

func TestExprColumnRefAndLiteralVariants(t *testing.T) {
	expectExpr(t, "AGE", col("age"))
	expectExpr(t, "_x9", col("_x9"))
	expectExpr(t, "plan", col("plan")) // not reserved
	expectExpr(t, "u.age", qcol("u", "age"))
	expectExpr(t, "USERS.AGE", qcol("users", "age"))
	expectExpr(t, "u\n.\n-- c\nage", qcol("u", "age"))
	expectExpr(t, "  age  ", col("age"))
	expectExpr(t, "-- lead\nage -- trail", col("age"))
	expectExpr(t, "True", blit(true))
	expectExpr(t, "fAlSe", blit(false))
	expectExpr(t, "FALSE", blit(false))
	expectExpr(t, "nUlL", nlit())
	expectExpr(t, "null", nlit())
	expectExpr(t, "0", ilit(0))
	expectExpr(t, "1", ilit(1))
	expectExpr(t, "-1", ilit(-1))
	expectExpr(t, "123456789", ilit(123456789))
}

// Literal values must be exactly the value constructors' results: no stray
// fields (e.g. S set on an INTEGER, I set on a BOOLEAN).
func TestExprLiteralValuesHaveNoStrayFields(t *testing.T) {
	cases := []struct {
		src  string
		want value.Value
	}{
		{"5", value.Int(5)},
		{"-5", value.Int(-5)},
		{"0", value.Int(0)},
		{"'x'", value.Text("x")},
		{"''", value.Text("")},
		{"'5'", value.Text("5")},
		{"TRUE", value.Bool(true)},
		{"false", value.Bool(false)},
		{"NULL", value.Null()},
	}
	for _, c := range cases {
		got, err := parser.ParseExpr(c.src)
		if err != nil {
			t.Errorf("ParseExpr(%q): %v", c.src, err)
			continue
		}
		l, ok := got.(ast.Literal)
		if !ok {
			t.Errorf("ParseExpr(%q): want ast.Literal, got %#v", c.src, got)
			continue
		}
		if l.Value != c.want {
			t.Errorf("ParseExpr(%q): want Value %#v, got %#v", c.src, c.want, l.Value)
		}
	}
}

// ---- Acceptance 2: integer range ----

func TestExprIntegerRange(t *testing.T) {
	expectExpr(t, "9223372036854775807", ilit(math.MaxInt64))
	expectExpr(t, "-9223372036854775808", ilit(math.MinInt64))
	expectExpr(t, "9223372036854775806", ilit(math.MaxInt64-1))
	expectExpr(t, "-9223372036854775807", ilit(math.MinInt64+1))
	expectExpr(t, "007", ilit(7))
	expectExpr(t, "-0", ilit(0))
	expectExpr(t, "-00", ilit(0))
	expectExpr(t, "000", ilit(0))
	expectExpr(t, "-007", ilit(-7))
	// Leading zeros don't count towards the range: the value is what matters.
	expectExpr(t, "0009223372036854775807", ilit(math.MaxInt64))
	expectExpr(t, "-0009223372036854775808", ilit(math.MinInt64))
}

func TestExprIntegerOverflow(t *testing.T) {
	expectExprErr(t, "9223372036854775808", 1, 1)
	expectExprErr(t, "-9223372036854775809", 1, 1)
	expectExprErr(t, "99999999999999999999", 1, 1)
	expectExprErr(t, "18446744073709551616", 1, 1)  // 2^64
	expectExprErr(t, "18446744073709551615", 1, 1)  // 2^64-1
	expectExprErr(t, "-18446744073709551616", 1, 1) // -2^64
	expectExprErr(t, "0009223372036854775808", 1, 1)
	expectExprErr(t, "-0009223372036854775809", 1, 1)
	expectExprErr(t, "123456789012345678901234567890", 1, 1)
	// The position is the literal's first character, wherever it is.
	expectExprErr(t, "a = 9223372036854775808", 1, 5)
	expectExprErr(t, "a =-9223372036854775809", 1, 4)
	expectExprErr(t, "a BETWEEN 1 AND\n  99999999999999999999", 2, 3)
}

// ---- Acceptance 3: string literals ----

func TestExprStringLiterals(t *testing.T) {
	expectExpr(t, "'L''Aquila'", tlit("L'Aquila"))
	expectExpr(t, "''", tlit(""))
	expectExpr(t, "''''", tlit("'"))
	expectExpr(t, "''''''", tlit("''"))
	expectExpr(t, "'a''''b'", tlit("a''b"))
	expectExpr(t, "'''x'''", tlit("'x'"))
	expectExpr(t, "' a '", tlit(" a "))
	expectExpr(t, "'Ab'", tlit("Ab")) // case kept
	expectExpr(t, "'select'", tlit("select"))
	expectExpr(t, "'NULL'", tlit("NULL"))
	expectExpr(t, "'-5'", tlit("-5"))
}

func TestExprStringLiteralRawBytes(t *testing.T) {
	inner := "a;b--c\nd\r\té\xffz"
	expectExpr(t, "'"+inner+"'", tlit(inner))
	expectExpr(t, "x = '"+inner+"'", eq(col("x"), tlit(inner)))
}

// ---- Acceptance 4: comparisons ----

func TestExprComparisonOperators(t *testing.T) {
	cases := []struct {
		src string
		op  ast.CmpOp
	}{
		{"a = 1", ast.OpEq},
		{"a <> 1", ast.OpNe},
		{"a < 1", ast.OpLt},
		{"a <= 1", ast.OpLe},
		{"a > 1", ast.OpGt},
		{"a >= 1", ast.OpGe},
	}
	for _, c := range cases {
		expectExpr(t, c.src, cmp(c.op, col("a"), ilit(1)))
		// No whitespace needed around the operator.
		expectExpr(t, strings.ReplaceAll(c.src, " ", ""), cmp(c.op, col("a"), ilit(1)))
	}
}

func TestExprComparisonOperands(t *testing.T) {
	expectExpr(t, "1 = a", eq(ilit(1), col("a")))
	expectExpr(t, "NULL = NULL", eq(nlit(), nlit()))
	expectExpr(t, "a = b", eq(col("a"), col("b")))
	expectExpr(t, "'x' < u.name", cmp(ast.OpLt, tlit("x"), qcol("u", "name")))
	expectExpr(t, "age=-30", eq(col("age"), ilit(-30)))
	expectExpr(t, "age<>-30", cmp(ast.OpNe, col("age"), ilit(-30)))
	expectExpr(t, "a>=b", cmp(ast.OpGe, col("a"), col("b")))
	expectExpr(t, "a<=-1", cmp(ast.OpLe, col("a"), ilit(-1)))
	expectExpr(t, "TRUE <> false", cmp(ast.OpNe, blit(true), blit(false)))
	expectExpr(t, "u.a = v.b", eq(qcol("u", "a"), qcol("v", "b")))
	expectExpr(t, "a = 'L''Aquila'", eq(col("a"), tlit("L'Aquila")))
	expectExpr(t, "a\n=\n1", eq(col("a"), ilit(1)))
	expectExpr(t, "a = 9223372036854775807", eq(col("a"), ilit(math.MaxInt64)))
	expectExpr(t, "a=-9223372036854775808", eq(col("a"), ilit(math.MinInt64)))
}

// ---- Acceptance 5: IS [NOT] NULL ----

func TestExprIsNull(t *testing.T) {
	expectExpr(t, "a IS NULL", isNull(col("a")))
	expectExpr(t, "a is not null", notNull(col("a")))
	expectExpr(t, "NULL IS NULL", isNull(nlit()))
	expectExpr(t, "a Is NoT nUlL", notNull(col("a")))
	expectExpr(t, "u.a IS NOT NULL", notNull(qcol("u", "a")))
	expectExpr(t, "5 IS NULL", isNull(ilit(5)))
	expectExpr(t, "'x' IS NOT NULL", notNull(tlit("x")))
	expectExpr(t, "(a = 1) IS NULL", isNull(eq(col("a"), ilit(1))))
	expectExpr(t, "(a OR b) IS NOT NULL", notNull(or(col("a"), col("b"))))
	expectExpr(t, "a IS NULL AND b IS NOT NULL", and(isNull(col("a")), notNull(col("b"))))
}

// ---- Acceptance 6: BETWEEN ----

func TestExprBetween(t *testing.T) {
	expectExpr(t, "a BETWEEN 1 AND 2", between(col("a"), ilit(1), ilit(2)))
	expectExpr(t, "a BETWEEN -5 AND b.c", between(col("a"), ilit(-5), qcol("b", "c")))
	expectExpr(t, "a BETWEEN (1) AND (2)", between(col("a"), ilit(1), ilit(2)))
	expectExpr(t, "a BETWEEN 1 AND 2 AND b = 3",
		and(between(col("a"), ilit(1), ilit(2)), eq(col("b"), ilit(3))))
	expectExpr(t, "a between 1 and 2", between(col("a"), ilit(1), ilit(2)))
	expectExpr(t, "a BETWEEN 'a' AND 'z'", between(col("a"), tlit("a"), tlit("z")))
	expectExpr(t, "a BETWEEN NULL AND NULL", between(col("a"), nlit(), nlit()))
	expectExpr(t, "1 BETWEEN a AND b", between(ilit(1), col("a"), col("b")))
	expectExpr(t, "a BETWEEN 1 AND 2 OR b", or(between(col("a"), ilit(1), ilit(2)), col("b")))
	expectExpr(t, "b AND a BETWEEN 1 AND 2", and(col("b"), between(col("a"), ilit(1), ilit(2))))
	expectExpr(t, "b OR a BETWEEN 1 AND 2", or(col("b"), between(col("a"), ilit(1), ilit(2))))
	expectExpr(t, "a BETWEEN 1 AND 2 AND b BETWEEN 3 AND 4",
		and(between(col("a"), ilit(1), ilit(2)), between(col("b"), ilit(3), ilit(4))))
	// Parenthesised operands may hold any expression.
	expectExpr(t, "a BETWEEN (b AND c) AND d", between(col("a"), and(col("b"), col("c")), col("d")))
	expectExpr(t, "a BETWEEN (b = 1) AND (c OR d)",
		between(col("a"), eq(col("b"), ilit(1)), or(col("c"), col("d"))))
	expectExpr(t, "(a BETWEEN 1 AND 2) = TRUE", eq(between(col("a"), ilit(1), ilit(2)), blit(true)))
}

// ---- Acceptance 7: precedence ----

func TestExprPrecedenceExamples(t *testing.T) {
	a40 := eq(col("a"), ilit(40))
	a30 := eq(col("a"), ilit(30))
	b10 := eq(col("b"), ilit(10))
	expectExpr(t, "a = 40 OR a = 30 AND b = 10", or(a40, and(a30, b10)))
	expectExpr(t, "(a = 40 OR a = 30) AND b = 10", and(or(a40, a30), b10))
	expectExpr(t, "a OR b AND c OR d", or(or(col("a"), and(col("b"), col("c"))), col("d")))
	expectExpr(t, "a AND b AND c", and(and(col("a"), col("b")), col("c")))
	expectExpr(t, "a OR b OR c", or(or(col("a"), col("b")), col("c")))
	expectExpr(t, "x IS NULL AND y BETWEEN 1 AND 2 OR z",
		or(and(isNull(col("x")), between(col("y"), ilit(1), ilit(2))), col("z")))
}

func TestExprPrecedenceMore(t *testing.T) {
	expectExpr(t, "a AND b OR c", or(and(col("a"), col("b")), col("c")))
	expectExpr(t, "a OR b AND c", or(col("a"), and(col("b"), col("c"))))
	expectExpr(t, "a AND (b OR c)", and(col("a"), or(col("b"), col("c"))))
	expectExpr(t, "a AND b AND c AND d", and(and(and(col("a"), col("b")), col("c")), col("d")))
	expectExpr(t, "a OR b OR c OR d", or(or(or(col("a"), col("b")), col("c")), col("d")))
	expectExpr(t, "a AND (b AND c)", and(col("a"), and(col("b"), col("c"))))
	expectExpr(t, "a OR (b OR c)", or(col("a"), or(col("b"), col("c"))))
	expectExpr(t, "a = 1 AND b = 2", and(eq(col("a"), ilit(1)), eq(col("b"), ilit(2))))
	expectExpr(t, "a = 1 OR b = 2", or(eq(col("a"), ilit(1)), eq(col("b"), ilit(2))))
	expectExpr(t, "a < 1 AND b IS NULL OR c >= 2 AND d",
		or(and(cmp(ast.OpLt, col("a"), ilit(1)), isNull(col("b"))),
			and(cmp(ast.OpGe, col("c"), ilit(2)), col("d"))))
	expectExpr(t, "a or b and c", or(col("a"), and(col("b"), col("c"))))
	expectExpr(t, "TRUE AND FALSE OR NULL", or(and(blit(true), blit(false)), nlit()))
	expectExpr(t, "a IS NOT NULL OR b IS NULL AND c",
		or(notNull(col("a")), and(isNull(col("b")), col("c"))))
}

// ---- Acceptance 8: parentheses ----

func TestExprParentheses(t *testing.T) {
	expectExpr(t, "((a))", col("a"))
	expectExpr(t, "(a) = (1)", eq(col("a"), ilit(1)))
	expectExpr(t, "(a = 1) = TRUE", eq(eq(col("a"), ilit(1)), blit(true)))
	expectExpr(t, "(a)", col("a"))
	expectExpr(t, "(-5)", ilit(-5))
	expectExpr(t, "( 'x' )", tlit("x"))
	expectExpr(t, "(u.a)", qcol("u", "a"))
	expectExpr(t, "(a = 1)", eq(col("a"), ilit(1)))
	expectExpr(t, "TRUE = (a = 1)", eq(blit(true), eq(col("a"), ilit(1))))
	expectExpr(t, "(a OR b) = c", eq(or(col("a"), col("b")), col("c")))
	expectExpr(t, "a = (b OR c)", eq(col("a"), or(col("b"), col("c"))))
	expectExpr(t, "(a) IS NULL", isNull(col("a")))
	expectExpr(t, "((a = 1)) AND ((b))", and(eq(col("a"), ilit(1)), col("b")))
	expectExpr(t, "(a AND b) AND c", and(and(col("a"), col("b")), col("c")))
	expectExpr(t, "(((a OR b)))", or(col("a"), col("b")))
}

// ---- Acceptance 9: non-associative predicates ----

func TestExprNonAssociativePredicates(t *testing.T) {
	expectExprErr(t, "a = b = c", 1, 7)
	expectExprErr(t, "a < b < c", 1, 7)
	expectExprErr(t, "a IS NULL IS NULL", 1, 11)
	expectExprErr(t, "a = b IS NULL", 1, 7)
	expectExprErr(t, "a IS NULL = TRUE", 1, 11)
	expectExprErr(t, "a BETWEEN 1 AND 2 BETWEEN 3 AND 4", 1, 19)
	expectExprErr(t, "a BETWEEN 1 AND 2 = 3", 1, 19)
}

func TestExprNonAssociativeMore(t *testing.T) {
	expectExprErr(t, "a <> b >= c", 1, 8)
	expectExprErr(t, "a=b<c", 1, 4)
	expectExprErr(t, "a IS NOT NULL IS NOT NULL", 1, 15)
	expectExprErr(t, "a = b BETWEEN 1 AND 2", 1, 7)
	expectExprErr(t, "a IS NULL BETWEEN 1 AND 2", 1, 11)
	expectExprErr(t, "a BETWEEN 1 AND b IS NULL", 1, 19)
	expectExprErr(t, "a BETWEEN 1 AND 2 IS NULL", 1, 19)
	expectExprErr(t, "x AND a = b = c", 1, 13)
	expectExprErr(t, "(a = b = c)", 1, 8)
	// BETWEEN's low bound is an operand, so a bare comparison there is not.
	expectExprErr(t, "a BETWEEN b = c AND d", 1, 13)
	expectExprErr(t, "a BETWEEN 1 AND 2 < 3", 1, 19)
}

// ---- Acceptance 10: constructs GRAMMAR §1/§5 rejects ----

func TestExprRejectedConstructs(t *testing.T) {
	cases := []struct {
		src       string
		line, col int
	}{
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
	}
	for _, c := range cases {
		expectExprErr(t, c.src, c.line, c.col)
	}
}

func TestExprRejectedConstructsMore(t *testing.T) {
	cases := []struct {
		src       string
		line, col int
	}{
		{";", 1, 1},
		{"a;", 1, 2},
		{"a = 1 ; ", 1, 7},
		{"a IS TRUE", 1, 6},
		{"a IS NOT TRUE", 1, 10},
		{"a IS a", 1, 6},
		{"a IS NULL NULL", 1, 11},
		{"a b", 1, 3},
		{"a = 1 2", 1, 7},
		{"a AND OR b", 1, 7},
		{"AND a", 1, 1},
		{"OR a", 1, 1},
		{"= 1", 1, 1},
		{"a = = 1", 1, 5},
		{"a = <> 1", 1, 5},
		{"a = ,", 1, 5},
		{"a, b", 1, 2},
		{")", 1, 1},
		{"a = 1))", 1, 6},
		{"a.1", 1, 3},
		{"a.select", 1, 3},
		{"a.'x'", 1, 3},
		{".a", 1, 1},
		{"1.5", 1, 2},
		{"u.a.b = 1", 1, 4},
		{"select", 1, 1},
		{"a = 1 AND NOT b", 1, 11},
		{"a NOT IN (1)", 1, 3},
		{"a IS NOT NOT NULL", 1, 10},
		{"a * 1", 1, 3},
		{"a / 1", 1, 3},
		{"- 5", 1, 1},
		{"a = - 5", 1, 5},
		{"a = 'é' b", 1, 9}, // columns count code points
		{"a =\n  <>", 2, 3},
		{"a\n\n  !", 3, 3},
		{"a = 1 /* c */", 1, 7},
		{"a BETWEEN 1, 2", 1, 12},
		{"a BETWEEN AND 2", 1, 11},
		{"a BETWEEN 1 AND AND", 1, 17},
		{"a IS NULL a", 1, 11},
		{"(a b)", 1, 4},
		{"(a = 1) (b = 2)", 1, 9},
	}
	for _, c := range cases {
		expectExprErr(t, c.src, c.line, c.col)
	}
}

// ---- Acceptance 11: early end of input ----

func TestExprEarlyEOF(t *testing.T) {
	cases := []struct {
		src       string
		line, col int
	}{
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
	}
	for _, c := range cases {
		expectExprErr(t, c.src, c.line, c.col)
	}
}

func TestExprEarlyEOFMore(t *testing.T) {
	cases := []struct {
		src       string
		line, col int
	}{
		{"a OR", 1, 5},
		{"a <>", 1, 5},
		{"a <= ", 1, 6},
		{"(", 1, 2},
		{"((a)", 1, 5},
		{"((a = 1) AND (b", 1, 16},
		{"a.", 1, 3},
		{"u .", 1, 4},
		{"a =\n", 2, 1},
		{"a = -- c", 1, 9},
		{"a AND\n  -- c\n", 3, 1},
		{"\n\n", 3, 1},
		{"a BETWEEN", 1, 10},
		{"a BETWEEN (1", 1, 13},
		{"a NOT", 1, 3}, // NOT is rejected before the end matters
	}
	for _, c := range cases {
		expectExprErr(t, c.src, c.line, c.col)
	}
}

func TestExprEmptyParensAndStrayClose(t *testing.T) {
	expectExprErr(t, "()", 1, 2)
	expectExprErr(t, "a = 1)", 1, 6)
	expectExprErr(t, "a = ()", 1, 6)
	expectExprErr(t, "(a))", 1, 4)
}

func TestExprUnterminatedString(t *testing.T) {
	expectExprErr(t, "'abc", 1, 1, "unterminated")
	expectExprErr(t, "'", 1, 1, "unterminated")
	expectExprErr(t, "'it''s", 1, 1, "unterminated")
	expectExprErr(t, "a = 'abc", 1, 5, "unterminated")
	expectExprErr(t, "a = 'x;\n-- y", 1, 5, "unterminated")
}

// ---- Acceptance 12: deep nesting and long chains ----

func TestExprDeepParentheses(t *testing.T) {
	const n = 1000
	src := strings.Repeat("(", n) + "a = 1" + strings.Repeat(")", n)
	expectExpr(t, src, eq(col("a"), ilit(1)))

	// One paren short on the right: EOF error just past the end.
	short := strings.Repeat("(", n) + "a = 1" + strings.Repeat(")", n-1)
	expectExprErr(t, short, 1, len(short)+1)
}

func TestExprLongOrChainIsLeftDeep(t *testing.T) {
	const n = 10000
	parts := make([]string, n)
	for i := range parts {
		parts[i] = fmt.Sprintf("c = %d", i)
	}
	got, err := parser.ParseExpr(strings.Join(parts, " OR "))
	if err != nil {
		t.Fatalf("ParseExpr(10000 ORs): %v", err)
	}
	// Walk down the left spine: the right child at depth d is c = n-1-d.
	e := got
	for i := n - 1; i >= 1; i-- {
		o, ok := e.(ast.Or)
		if !ok {
			t.Fatalf("depth %d: want ast.Or, got %T", n-1-i, e)
		}
		if want := eq(col("c"), ilit(int64(i))); !reflect.DeepEqual(o.Right, want) {
			t.Fatalf("depth %d: want Right %#v, got %#v", n-1-i, want, o.Right)
		}
		e = o.Left
	}
	if want := eq(col("c"), ilit(0)); !reflect.DeepEqual(e, want) {
		t.Fatalf("leftmost: want %#v, got %#v", want, e)
	}
}
