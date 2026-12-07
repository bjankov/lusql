package parser_test

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"lusql/internal/ast"
	"lusql/internal/parser"
	"lusql/internal/value"
)

// Compile-time checks of the Step 23 interface: Select is a value that
// implements the sealed ast.Statement, and the helper structs have the
// named fields with the named types.
var (
	_ ast.Statement = ast.Select{
		Star:    false,
		Columns: []ast.ColumnRef{{Table: "", Column: ""}},
		From:    ast.TableRef{Name: "", Alias: ""},
		Joins:   []ast.Join{{Table: ast.TableRef{}, On: ast.Expr(nil)}},
		Where:   ast.Expr(nil),
		OrderBy: []ast.OrderItem{{Column: ast.ColumnRef{}, Desc: false}},
	}
)

// ---- builders for expected SELECT parts ----

func cr(table, column string) ast.ColumnRef { return ast.ColumnRef{Table: table, Column: column} }
func tref(name, alias string) ast.TableRef  { return ast.TableRef{Name: name, Alias: alias} }
func jn(name, alias string, on ast.Expr) ast.Join {
	return ast.Join{Table: tref(name, alias), On: on}
}
func ascBy(c ast.ColumnRef) ast.OrderItem  { return ast.OrderItem{Column: c} }
func descBy(c ast.ColumnRef) ast.OrderItem { return ast.OrderItem{Column: c, Desc: true} }

// mustExpr is ParseExpr for expected values; it fails the test on error.
func mustExpr(t *testing.T, src string) ast.Expr {
	t.Helper()
	e, err := parser.ParseExpr(src)
	if err != nil {
		t.Fatalf("ParseExpr(%q) (expected value): %v", src, err)
	}
	return e
}

// sameSelect compares two Selects field by field. Columns, Joins and OrderBy
// are compared by length and elements, so nil and empty slices are equal
// (the step's notes: tests SHALL NOT distinguish them).
func sameSelect(got, want ast.Select) bool {
	if got.Star != want.Star || got.From != want.From {
		return false
	}
	if !reflect.DeepEqual(got.Where, want.Where) {
		return false
	}
	if len(got.Columns) != len(want.Columns) || len(got.Joins) != len(want.Joins) || len(got.OrderBy) != len(want.OrderBy) {
		return false
	}
	for i := range want.Columns {
		if got.Columns[i] != want.Columns[i] {
			return false
		}
	}
	for i := range want.Joins {
		if got.Joins[i].Table != want.Joins[i].Table || !reflect.DeepEqual(got.Joins[i].On, want.Joins[i].On) {
			return false
		}
	}
	for i := range want.OrderBy {
		if got.OrderBy[i] != want.OrderBy[i] {
			return false
		}
	}
	return true
}

// asSelect checks that r is a successful Result holding an ast.Select value.
func asSelect(t *testing.T, src string, i int, r parser.Result) (ast.Select, bool) {
	t.Helper()
	if r.Err != nil {
		t.Errorf("ParseScript(%q)[%d]: want a Select, got error %v", src, i, r.Err)
		return ast.Select{}, false
	}
	s, ok := r.Stmt.(ast.Select)
	if !ok {
		t.Errorf("ParseScript(%q)[%d]: want Stmt of type ast.Select, got %T (%#v)", src, i, r.Stmt, r.Stmt)
		return ast.Select{}, false
	}
	return s, true
}

// parseOneSelect runs ParseScript(src), which must give exactly one
// successful Select.
func parseOneSelect(t *testing.T, src string) (ast.Select, bool) {
	t.Helper()
	got := parser.ParseScript(src)
	if len(got) != 1 {
		var b strings.Builder
		for _, r := range got {
			b.WriteString("\n  " + describe(r))
		}
		t.Errorf("ParseScript(%q): want 1 result, got %d:%s", src, len(got), b.String())
		return ast.Select{}, false
	}
	return asSelect(t, src, 0, got[0])
}

// expectSelect checks that ParseScript(src) gives exactly one Select equal
// to want.
func expectSelect(t *testing.T, src string, want ast.Select) {
	t.Helper()
	s, ok := parseOneSelect(t, src)
	if !ok {
		return
	}
	if !sameSelect(s, want) {
		t.Errorf("ParseScript(%q):\n want %#v\n  got %#v", src, want, s)
	}
}

// expectSelectErr checks that ParseScript(src) gives exactly one Result, a
// ParseError at line:col whose Msg contains every string in msg.
func expectSelectErr(t *testing.T, src string, line, col int, msg ...string) {
	t.Helper()
	expect(t, src, perr(line, col, msg...))
}

type errCase struct {
	src       string
	line, col int
}

func runErrCases(t *testing.T, cases []errCase) {
	t.Helper()
	for _, c := range cases {
		expectSelectErr(t, c.src, c.line, c.col)
	}
}

// batteryLines returns acceptance/battery.sql split into lines; index 0 is
// line 1.
func batteryLines(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile("../../acceptance/battery.sql")
	if err != nil {
		t.Fatalf("reading battery: %v", err)
	}
	return strings.Split(string(data), "\n")
}

// batteryRange returns battery lines from..to (1-based, inclusive) joined by
// "\n".
func batteryRange(t *testing.T, lines []string, from, to int) string {
	t.Helper()
	if to > len(lines) {
		t.Fatalf("battery has %d lines, want at least %d", len(lines), to)
	}
	return strings.Join(lines[from-1:to], "\n")
}

// ---- Acceptance 1: SELECT * FROM users ----

func TestSelectStarExample(t *testing.T) {
	src := "SELECT * FROM users;"
	s, ok := parseOneSelect(t, src)
	if !ok {
		return
	}
	if !s.Star {
		t.Errorf("%q: want Star true, got false", src)
	}
	if s.From != tref("users", "") {
		t.Errorf("%q: want From {users, \"\"}, got %#v", src, s.From)
	}
	if len(s.Columns) != 0 || len(s.Joins) != 0 || len(s.OrderBy) != 0 {
		t.Errorf("%q: want Columns, Joins, OrderBy of len 0, got %#v", src, s)
	}
	if s.Where != nil {
		t.Errorf("%q: want Where nil, got %#v", src, s.Where)
	}
}

func TestSelectStarVariants(t *testing.T) {
	star := func(name string) ast.Select { return ast.Select{Star: true, From: tref(name, "")} }
	expectSelect(t, "select * from Users;", star("users"))
	expectSelect(t, "SeLeCt*FrOm USERS;", star("users"))
	expectSelect(t, "SELECT\n\t*\n  FROM -- c ; not the end\n users\n;", star("users"))
	expectSelect(t, "SELECT * FROM plan;", star("plan")) // not reserved
	// Several statements, each its own Result in source order.
	src := "SELECT * FROM a; DROP TABLE b; SELECT * FROM c;"
	got := parser.ParseScript(src)
	if len(got) != 3 {
		t.Fatalf("ParseScript(%q): want 3 results, got %d", src, len(got))
	}
	if s, ok := asSelect(t, src, 0, got[0]); ok && !sameSelect(s, star("a")) {
		t.Errorf("%q[0]: want %#v, got %#v", src, star("a"), s)
	}
	checkResult(t, src, 1, got[1], drop("b"))
	if s, ok := asSelect(t, src, 2, got[2]); ok && !sameSelect(s, star("c")) {
		t.Errorf("%q[2]: want %#v, got %#v", src, star("c"), s)
	}
}

// ---- Acceptance 2: column lists, case folding, aliases ----

func TestSelectColumnListExamples(t *testing.T) {
	expectSelect(t, "SELECT age, name FROM users;", ast.Select{
		Columns: []ast.ColumnRef{cr("", "age"), cr("", "name")},
		From:    tref("users", ""),
	})
	expectSelect(t, "SELECT U.Name, c.NAME FROM Users U;", ast.Select{
		Columns: []ast.ColumnRef{cr("u", "name"), cr("c", "name")},
		From:    tref("users", "u"),
	})
}

func TestSelectColumnListMore(t *testing.T) {
	// Order is kept exactly, including repeats.
	expectSelect(t, "SELECT name, age FROM users;", ast.Select{
		Columns: []ast.ColumnRef{cr("", "name"), cr("", "age")},
		From:    tref("users", ""),
	})
	expectSelect(t, "SELECT c, b, a, b FROM t;", ast.Select{
		Columns: []ast.ColumnRef{cr("", "c"), cr("", "b"), cr("", "a"), cr("", "b")},
		From:    tref("t", ""),
	})
	expectSelect(t, "SELECT x FROM t;", ast.Select{
		Columns: []ast.ColumnRef{cr("", "x")},
		From:    tref("t", ""),
	})
	// Whitespace and comments around `.` and `,`.
	expectSelect(t, "SELECT T . A ,b\n,-- c\n t.C FROM T;", ast.Select{
		Columns: []ast.ColumnRef{cr("t", "a"), cr("", "b"), cr("t", "c")},
		From:    tref("t", ""),
	})
	// Any non-reserved identifier is an alias.
	expectSelect(t, "SELECT * FROM users plan;", ast.Select{Star: true, From: tref("users", "plan")})
	expectSelect(t, "SELECT * FROM Users EXIT;", ast.Select{Star: true, From: tref("users", "exit")})
	expectSelect(t, "SELECT * FROM users nulls;", ast.Select{Star: true, From: tref("users", "nulls")})
	expectSelect(t, "SELECT * FROM t _X1;", ast.Select{Star: true, From: tref("t", "_x1")})
	// 200 columns in order.
	var names []string
	var cols []ast.ColumnRef
	for i := 0; i < 200; i++ {
		names = append(names, fmt.Sprintf("C%d", i))
		cols = append(cols, cr("", fmt.Sprintf("c%d", i)))
	}
	expectSelect(t, "SELECT "+strings.Join(names, ", ")+" FROM t;", ast.Select{Columns: cols, From: tref("t", "")})
}

// ---- Acceptance 3: WHERE equals ParseExpr of the same text ----

func TestSelectWhereEqualsParseExpr(t *testing.T) {
	cases := []struct{ src, where string }{
		{"SELECT * FROM t WHERE a = 1;", "a = 1"},
		{"SELECT a FROM t WHERE a IS NOT NULL;", "a IS NOT NULL"},
		{"SELECT * FROM t u WHERE u.a BETWEEN -5 AND b.c OR (x <> 'y;z' AND z IS NULL);", "u.a BETWEEN -5 AND b.c OR (x <> 'y;z' AND z IS NULL)"},
		{"SELECT * FROM t WHERE ((a));", "((a))"},
		{"SELECT * FROM t WHERE TRUE;", "TRUE"},
		{"SELECT * FROM t WHERE NULL = NULL;", "NULL = NULL"},
		{"SELECT * FROM t WHERE age=-30;", "age=-30"},
		{"SELECT * FROM t WHERE a = 40 OR a = 30 AND b = 10;", "a = 40 OR a = 30 AND b = 10"},
		{"SELECT * FROM t WHERE s = 'it''s -- not a comment';", "s = 'it''s -- not a comment'"},
		{"SELECT * FROM t\nWHERE a = 1\n  AND b = 2;", "a = 1\n  AND b = 2"},
	}
	for _, c := range cases {
		s, ok := parseOneSelect(t, c.src)
		if !ok {
			continue
		}
		want := mustExpr(t, c.where)
		if !reflect.DeepEqual(s.Where, want) {
			t.Errorf("ParseScript(%q): want Where %#v, got %#v", c.src, want, s.Where)
		}
	}
	// One explicit tree, so the check doesn't rest on ParseExpr alone.
	expectSelect(t, "SELECT * FROM users WHERE age > 20 AND city_id = 10;", ast.Select{
		Star:  true,
		From:  tref("users", ""),
		Where: and(cmp(ast.OpGt, col("age"), ilit(20)), eq(col("city_id"), ilit(10))),
	})
}

func TestSelectWhereBattery(t *testing.T) {
	lines := batteryLines(t)
	nums := []int{}
	for n := 71; n <= 102; n++ {
		nums = append(nums, n)
	}
	nums = append(nums, 159)
	checked := 0
	for _, n := range nums {
		if n > len(lines) {
			t.Fatalf("battery has %d lines, want line %d", len(lines), n)
		}
		code := lines[n-1]
		if i := strings.Index(code, "--"); i >= 0 {
			code = code[:i]
		}
		code = strings.TrimSpace(code)
		if !strings.HasPrefix(code, "SELECT") || !strings.Contains(code, " WHERE ") {
			continue
		}
		if !strings.HasSuffix(code, ";") {
			t.Fatalf("battery line %d: want a one-line statement, got %q", n, code)
		}
		where := code[strings.Index(code, " WHERE ")+len(" WHERE ") : len(code)-1]
		if i := strings.Index(where, " ORDER BY "); i >= 0 {
			where = where[:i]
		}
		s, ok := parseOneSelect(t, lines[n-1])
		if !ok {
			continue
		}
		checked++
		want := mustExpr(t, where)
		if !reflect.DeepEqual(s.Where, want) {
			t.Errorf("battery line %d %q: want Where %#v, got %#v", n, lines[n-1], want, s.Where)
		}
	}
	if checked != 22 {
		t.Errorf("checked %d battery WHERE lines, want 22", checked)
	}
}

func TestSelectBatteryLine159Between(t *testing.T) {
	lines := batteryLines(t)
	expectSelect(t, batteryRange(t, lines, 159, 159), ast.Select{
		Star:  true,
		From:  tref("users", ""),
		Where: between(col("age"), ilit(20), ilit(40)),
	})
}

// ---- Acceptance 4: joins ----

func TestSelectJoinExample(t *testing.T) {
	expectSelect(t, "SELECT u.name, c.name FROM users u JOIN cities c ON u.city_id = c.id;", ast.Select{
		Columns: []ast.ColumnRef{cr("u", "name"), cr("c", "name")},
		From:    tref("users", "u"),
		Joins:   []ast.Join{jn("cities", "c", eq(qcol("u", "city_id"), qcol("c", "id")))},
	})
}

func TestSelectJoinBattery139To142(t *testing.T) {
	lines := batteryLines(t)
	src := batteryRange(t, lines, 139, 142)
	expectSelect(t, src, ast.Select{
		Columns: []ast.ColumnRef{cr("u", "name"), cr("c", "name"), cr("o", "total")},
		From:    tref("users", "u"),
		Joins: []ast.Join{
			jn("cities", "c", eq(qcol("u", "city_id"), qcol("c", "id"))),
			jn("orders", "o", eq(qcol("o", "user_id"), qcol("u", "id"))),
		},
		Where: and(cmp(ast.OpGt, qcol("o", "total"), ilit(30)), eq(qcol("c", "name"), tlit("Zagreb"))),
	})
	if s, ok := parseOneSelect(t, src); ok {
		if want := mustExpr(t, "o.total > 30 AND c.name = 'Zagreb'"); !reflect.DeepEqual(s.Where, want) {
			t.Errorf("battery 139-142: want Where %#v, got %#v", want, s.Where)
		}
	}
}

func TestSelectJoinBattery119To120NoAlias(t *testing.T) {
	lines := batteryLines(t)
	expectSelect(t, batteryRange(t, lines, 119, 120), ast.Select{
		Columns: []ast.ColumnRef{cr("users", "name"), cr("cities", "name")},
		From:    tref("users", ""),
		Joins:   []ast.Join{jn("cities", "", eq(qcol("users", "city_id"), qcol("cities", "id")))},
	})
}

func TestSelectJoinMore(t *testing.T) {
	// Mixed aliases, case folding, and an ON with AND/OR that stops at WHERE.
	expectSelect(t, "SELECT * FROM A x JOIN B ON x.i = B.i AND x.j = 1 OR b.k IS NULL JOIN C Y ON y.i = x.i WHERE x.i > 0;", ast.Select{
		Star: true,
		From: tref("a", "x"),
		Joins: []ast.Join{
			jn("b", "", or(and(eq(qcol("x", "i"), qcol("b", "i")), eq(qcol("x", "j"), ilit(1))), isNull(qcol("b", "k")))),
			jn("c", "y", eq(qcol("y", "i"), qcol("x", "i"))),
		},
		Where: cmp(ast.OpGt, qcol("x", "i"), ilit(0)),
	})
	// ON may hold any expression, including a BETWEEN whose AND is its own.
	expectSelect(t, "SELECT * FROM a JOIN b ON a.x BETWEEN 1 AND 2 ORDER BY x;", ast.Select{
		Star:    true,
		From:    tref("a", ""),
		Joins:   []ast.Join{jn("b", "", between(qcol("a", "x"), ilit(1), ilit(2)))},
		OrderBy: []ast.OrderItem{ascBy(cr("", "x"))},
	})
	// The same table joined twice, and an ON with no column at all.
	expectSelect(t, "SELECT * FROM t JOIN t ON TRUE JOIN t ON (1 = 1);", ast.Select{
		Star: true,
		From: tref("t", ""),
		Joins: []ast.Join{
			jn("t", "", blit(true)),
			jn("t", "", eq(ilit(1), ilit(1))),
		},
	})
	// 100 joins stay in source order.
	var b strings.Builder
	b.WriteString("SELECT * FROM t0")
	var joins []ast.Join
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&b, " JOIN t%d a%d ON a%d.k = %d", i, i, i, i)
		joins = append(joins, jn(fmt.Sprintf("t%d", i), fmt.Sprintf("a%d", i), eq(qcol(fmt.Sprintf("a%d", i), "k"), ilit(int64(i)))))
	}
	b.WriteString(";")
	expectSelect(t, b.String(), ast.Select{Star: true, From: tref("t0", ""), Joins: joins})
}

// ---- Acceptance 5: ORDER BY ----

func TestSelectOrderByExamples(t *testing.T) {
	expectSelect(t, "SELECT * FROM t ORDER BY id;", ast.Select{
		Star: true, From: tref("t", ""),
		OrderBy: []ast.OrderItem{ascBy(cr("", "id"))},
	})
	expectSelect(t, "SELECT * FROM t ORDER BY a ASC, u.b DESC, c;", ast.Select{
		Star: true, From: tref("t", ""),
		OrderBy: []ast.OrderItem{ascBy(cr("", "a")), descBy(cr("u", "b")), ascBy(cr("", "c"))},
	})
}

func TestSelectOrderByBattery102(t *testing.T) {
	lines := batteryLines(t)
	expectSelect(t, batteryRange(t, lines, 102, 102), ast.Select{
		Columns: []ast.ColumnRef{cr("", "name"), cr("", "age")},
		From:    tref("users", ""),
		Where:   notNull(col("age")),
		OrderBy: []ast.OrderItem{ascBy(cr("", "age"))},
	})
}

func TestSelectOrderByMore(t *testing.T) {
	expectSelect(t, "SELECT * FROM t order by A desc, B asc, T.C Desc;", ast.Select{
		Star: true, From: tref("t", ""),
		OrderBy: []ast.OrderItem{descBy(cr("", "a")), ascBy(cr("", "b")), descBy(cr("t", "c"))},
	})
	expectSelect(t, "SELECT * FROM t ORDER BY a DESC;", ast.Select{
		Star: true, From: tref("t", ""),
		OrderBy: []ast.OrderItem{descBy(cr("", "a"))},
	})
	expectSelect(t, "SELECT * FROM t ORDER BY a ASC;", ast.Select{
		Star: true, From: tref("t", ""),
		OrderBy: []ast.OrderItem{ascBy(cr("", "a"))},
	})
	// Every clause at once.
	expectSelect(t, "SELECT a.x, y FROM a JOIN b bb ON a.k = bb.k WHERE y = 'q' ORDER BY y DESC, a.x;", ast.Select{
		Columns: []ast.ColumnRef{cr("a", "x"), cr("", "y")},
		From:    tref("a", ""),
		Joins:   []ast.Join{jn("b", "bb", eq(qcol("a", "k"), qcol("bb", "k")))},
		Where:   eq(col("y"), tlit("q")),
		OrderBy: []ast.OrderItem{descBy(cr("", "y")), ascBy(cr("a", "x"))},
	})
	// A WHERE that ends before ORDER BY, and an alias before ORDER BY.
	expectSelect(t, "SELECT * FROM t z WHERE z.a = 1 OR z.b = 2 ORDER BY z.a;", ast.Select{
		Star:    true,
		From:    tref("t", "z"),
		Where:   or(eq(qcol("z", "a"), ilit(1)), eq(qcol("z", "b"), ilit(2))),
		OrderBy: []ast.OrderItem{ascBy(cr("z", "a"))},
	})
}

// ---- Acceptance 6: clauses out of order ----

func TestSelectClausesOutOfOrderExamples(t *testing.T) {
	expectSelectErr(t, "SELECT * FROM t ORDER BY a WHERE a = 1;", 1, 28)
	expectSelectErr(t, "SELECT * FROM t WHERE a = 1 JOIN u ON x = y;", 1, 29)
}

func TestSelectClausesOutOfOrderMore(t *testing.T) {
	runErrCases(t, []errCase{
		{"SELECT * FROM t ORDER BY a JOIN u ON x = y;", 1, 28},
		{"SELECT * FROM t WHERE a = 1 WHERE b = 2;", 1, 29},
		{"SELECT * FROM t ORDER BY a ORDER BY b;", 1, 28},
		{"SELECT * FROM t ORDER BY a DESC WHERE a = 1;", 1, 33},
		{"SELECT * FROM t u WHERE a = 1 JOIN v ON x = y;", 1, 31},
		{"SELECT * FROM t WHERE a = 1 FROM u;", 1, 29},
		{"SELECT * FROM t SELECT * FROM u;", 1, 17},
		{"SELECT * FROM t\nORDER BY a\nWHERE a = 1;", 3, 1},
	})
}

// ---- Acceptance 7: join words and AS are never aliases ----

func TestSelectJoinWordsAreNotAliases(t *testing.T) {
	words := []string{"LEFT", "RIGHT", "FULL", "CROSS", "NATURAL", "INNER", "OUTER", "left", "Inner"}
	for _, w := range words {
		// After the FROM table, without and with an alias.
		src := "SELECT * FROM users " + w + " JOIN cities ON users.a = cities.b;"
		expectSelectErr(t, src, 1, 21, w)
		src = "SELECT * FROM users u " + w + " JOIN cities c ON u.a = c.b;"
		expectSelectErr(t, src, 1, 23, w)
		// After a JOIN table, without and with an alias.
		src = "SELECT * FROM a JOIN b " + w + " JOIN c ON x = y;"
		expectSelectErr(t, src, 1, 24, w)
		src = "SELECT * FROM a JOIN b bb " + w + " JOIN c ON x = y;"
		expectSelectErr(t, src, 1, 27, w)
		// After a complete join.
		src = "SELECT * FROM a JOIN b ON x = y " + w + " JOIN c ON x = y;"
		expectSelectErr(t, src, 1, 33, w)
	}
	// The forms the step names.
	expectSelectErr(t, "SELECT * FROM users LEFT JOIN cities ON users.city_id = cities.id;", 1, 21, "LEFT")
	expectSelectErr(t, "SELECT * FROM users u INNER JOIN cities c ON u.city_id = c.id;", 1, 23, "INNER")
	expectSelectErr(t, "SELECT * FROM users LEFT OUTER JOIN cities ON x = y;", 1, 21, "LEFT")
	expectSelectErr(t, "SELECT * FROM users CROSS JOIN cities;", 1, 21, "CROSS")
	expectSelectErr(t, "SELECT * FROM users NATURAL JOIN cities;", 1, 21, "NATURAL")
}

func TestSelectAsIsNotAnAlias(t *testing.T) {
	expectSelectErr(t, "SELECT * FROM users AS u;", 1, 21, "AS")
	expectSelectErr(t, "SELECT * FROM users as u WHERE u.a = 1;", 1, 21, "as")
	expectSelectErr(t, "SELECT * FROM users u JOIN cities AS c ON u.city_id = c.id;", 1, 35, "AS")
	expectSelectErr(t, "SELECT * FROM users JOIN cities AS ON x = y;", 1, 33, "AS")
	expectSelectErr(t, "SELECT * FROM users AS;", 1, 21, "AS")
}

// ---- Acceptance 8: select list breaks GRAMMAR §5 ----

func TestSelectListErrorsFromStep(t *testing.T) {
	runErrCases(t, []errCase{
		{"SELECT FROM t;", 1, 8},
		{"SELECT 1 FROM t;", 1, 8},
		{"SELECT 'x' FROM t;", 1, 8},
		{"SELECT NULL FROM t;", 1, 8},
		{"SELECT t.* FROM t;", 1, 10},
		{"SELECT *, a FROM t;", 1, 9},
		{"SELECT a, * FROM t;", 1, 11},
		{"SELECT a, FROM t;", 1, 11},
		{"SELECT (a) FROM t;", 1, 8},
		{"SELECT a AS b FROM t;", 1, 10},
		{"SELECT a b FROM t;", 1, 10},
		{"SELECT count(*) FROM t;", 1, 13},
		{"SELECT DISTINCT a FROM t;", 1, 8},
		{"SELECT a = 1 FROM t;", 1, 10},
	})
}

func TestSelectListErrorsMore(t *testing.T) {
	runErrCases(t, []errCase{
		{"SELECT -5 FROM t;", 1, 8},
		{"SELECT TRUE FROM t;", 1, 8},
		{"SELECT a.b.c FROM t;", 1, 11},
		{"SELECT a. FROM t;", 1, 11},
		{"SELECT a.1 FROM t;", 1, 10},
		{"SELECT * * FROM t;", 1, 10},
		{"SELECT **;", 1, 9},
		{"SELECT a,, b FROM t;", 1, 10},
		{"SELECT , a FROM t;", 1, 8},
		{"SELECT select FROM t;", 1, 8},
		{"SELECT a + b FROM t;", 1, 10},
		{"SELECT a IS NULL FROM t;", 1, 10},
		{"SELECT a, b c FROM t;", 1, 13},
		{"SELECT * AS x FROM t;", 1, 10},
		{"SELECT a!b FROM t;", 1, 9},
		{"SELECT\n  a,\n  2 FROM t;", 3, 3},
	})
}

// ---- Acceptance 9: malformed FROM or JOIN ----

func TestSelectFromJoinErrorsFromStep(t *testing.T) {
	runErrCases(t, []errCase{
		{"SELECT * FROM a, b;", 1, 16},
		{"SELECT *;", 1, 9},
		{"SELECT * FROM;", 1, 14},
		{"SELECT * FROM (SELECT * FROM t);", 1, 15},
		{"SELECT * FROM users JOIN cities;", 1, 32},
		{"SELECT * FROM users JOIN cities ON;", 1, 35},
		{"SELECT * FROM users u JOIN cities c USING (id);", 1, 37},
		{"SELECT * FROM users u v;", 1, 23},
		{"SELECT * FROM select;", 1, 15},
	})
}

func TestSelectFromJoinErrorsMore(t *testing.T) {
	runErrCases(t, []errCase{
		{"SELECT * FROM a b, c;", 1, 18},
		{"SELECT a FROM;", 1, 14},
		{"SELECT a;", 1, 9},
		{"SELECT a WHERE a = 1;", 1, 10},
		{"SELECT * WHERE a = 1;", 1, 10},
		{"SELECT * FROM 'users';", 1, 15},
		{"SELECT * FROM 5;", 1, 15},
		{"SELECT * FROM t.x;", 1, 16},
		{"SELECT * FROM users u JOIN;", 1, 27},
		{"SELECT * FROM users JOIN ON x = y;", 1, 26},
		{"SELECT * FROM users JOIN cities c;", 1, 34},
		{"SELECT * FROM users JOIN cities c d ON x = y;", 1, 35},
		{"SELECT * FROM users JOIN cities c ON x = y, orders;", 1, 43},
		{"SELECT * FROM users JOIN cities WHERE x = y;", 1, 33},
		{"SELECT * FROM users JOIN select ON x = y;", 1, 26},
		{"SELECT * FROM users JOIN (SELECT * FROM t) ON x = y;", 1, 26},
		{"SELECT * FROM users JOIN cities USING (id);", 1, 33},
		{"SELECT * FROM users JOIN cities ON x != y;", 1, 38},
		{"SELECT * FROM users JOIN cities ON ORDER BY a;", 1, 36},
		{"SELECT * FROM users u v w;", 1, 23},
		{"SELECT * FROM users FROM t;", 1, 21},
		{"SELECT * FROM t ON x = y;", 1, 17},
		{"SELECT * FROM t JOIN JOIN u ON x = y;", 1, 22},
	})
}

// ---- Acceptance 10: malformed WHERE / ORDER BY, out-of-scope clauses ----

func TestSelectWhereOrderByErrorsFromStep(t *testing.T) {
	runErrCases(t, []errCase{
		{"SELECT * FROM t WHERE;", 1, 22},
		{"SELECT * FROM t ORDER BY;", 1, 25},
		{"SELECT * FROM t ORDER a;", 1, 23},
		{"SELECT * FROM t ORDER BY a,;", 1, 28},
		{"SELECT * FROM t ORDER BY 1;", 1, 26},
		{"SELECT * FROM t ORDER BY a NULLS FIRST;", 1, 28},
		{"SELECT * FROM t ORDER BY a DESC DESC;", 1, 33},
		{"SELECT * FROM t GROUP BY a;", 1, 17},
		{"SELECT * FROM t HAVING a = 1;", 1, 17},
		{"SELECT * FROM t LIMIT 5;", 1, 17},
		{"SELECT * FROM t OFFSET 1;", 1, 17},
		{"SELECT * FROM t WHERE a IN (SELECT a FROM u);", 1, 25},
		{"SELECT * FROM t WHERE EXISTS (SELECT a FROM u);", 1, 23},
	})
}

func TestSelectWhereOrderByErrorsMore(t *testing.T) {
	runErrCases(t, []errCase{
		// Out-of-scope clauses after each clause and after an alias.
		{"SELECT * FROM t u GROUP BY a;", 1, 19},
		{"SELECT * FROM t WHERE a = 1 GROUP BY a;", 1, 29},
		{"SELECT * FROM t WHERE a = 1 HAVING a = 1;", 1, 29},
		{"SELECT * FROM t ORDER BY a LIMIT 5;", 1, 28},
		{"SELECT * FROM t ORDER BY a DESC LIMIT 5;", 1, 33},
		{"SELECT * FROM t ORDER BY a ASC OFFSET 1;", 1, 32},
		{"SELECT * FROM t WHERE a = 1 LIMIT 5;", 1, 29},
		{"SELECT * FROM t JOIN u ON x = y GROUP BY a;", 1, 33},
		// Malformed ORDER BY.
		{"SELECT * FROM t ORDER BY a ASC DESC;", 1, 32},
		{"SELECT * FROM t ORDER BY a DESC ASC;", 1, 33},
		{"SELECT * FROM t ORDER BY ASC;", 1, 26},
		{"SELECT * FROM t ORDER BY a b;", 1, 28},
		{"SELECT * FROM t ORDER BY (a);", 1, 26},
		{"SELECT * FROM t ORDER BY a = 1;", 1, 28},
		{"SELECT * FROM t ORDER BY 'a';", 1, 26},
		{"SELECT * FROM t ORDER BY a.*;", 1, 28},
		{"SELECT * FROM t ORDER BY *;", 1, 26},
		{"SELECT * FROM t ORDER BY a,, b;", 1, 28},
		{"SELECT * FROM t ORDER BY a NULLS LAST;", 1, 28},
		{"SELECT * FROM t ORDER;", 1, 22},
		{"SELECT * FROM t BY a;", 1, 17},
		// Malformed WHERE.
		{"SELECT * FROM t WHERE ORDER BY a;", 1, 23},
		{"SELECT * FROM t WHERE a = ;", 1, 27},
		{"SELECT * FROM t WHERE a = 1 b;", 1, 29},
		{"SELECT * FROM t WHERE NOT a;", 1, 23},
		{"SELECT * FROM t WHERE a LIKE 'x';", 1, 25},
		{"SELECT * FROM t WHERE (a = 1;", 1, 29},
		{"SELECT * FROM t WHERE a = 1);", 1, 28},
		{"SELECT * FROM t WHERE a = 1 = 2;", 1, 29},
		{"SELECT * FROM t WHERE a = 9223372036854775808;", 1, 27},
		{"SELECT * FROM t WHERE a = -9223372036854775809;", 1, 27},
		{"SELECT * FROM t\n  WHERE a =\n    b = c;", 3, 7},
	})
}

// ---- Acceptance 11: later lines, missing `;`, recovery ----

func TestSelectErrorRulesFromStep(t *testing.T) {
	expect(t, "SELECT u.name FROM users u\nLEFT JOIN cities c ON u.city_id = c.id;", perr(2, 1))
	expect(t, "SELECT * FROM t WHERE a =", perr(1, 1, "unterminated"))
	expect(t, "SELECT * FROM t WHERE a != 1; DROP TABLE t;", perr(1, 25), drop("t"))
}

func TestSelectUnterminatedMore(t *testing.T) {
	for _, src := range []string{
		"SELECT",
		"SELECT *",
		"SELECT a,",
		"SELECT a.",
		"SELECT * FROM",
		"SELECT * FROM t",
		"SELECT * FROM t u",
		"SELECT * FROM t JOIN",
		"SELECT * FROM t JOIN u",
		"SELECT * FROM t JOIN u ON",
		"SELECT * FROM t JOIN u ON a = b",
		"SELECT * FROM t WHERE",
		"SELECT * FROM t WHERE a = 1",
		"SELECT * FROM t WHERE (a = 1",
		"SELECT * FROM t WHERE a BETWEEN 1 AND",
		"SELECT * FROM t WHERE a IS NOT",
		"SELECT * FROM t ORDER",
		"SELECT * FROM t ORDER BY",
		"SELECT * FROM t ORDER BY a",
		"SELECT * FROM t ORDER BY a,",
		"SELECT * FROM t ORDER BY a DESC",
		"SELECT * FROM t WHERE a = 1 -- ;",
	} {
		expect(t, src, perr(1, 1, "unterminated"))
	}
	// At the statement's first token, script-relative.
	expect(t, "\n\n  SELECT * FROM t WHERE a =\n", perr(3, 3, "unterminated"))
	expect(t, "DROP TABLE a; SELECT * FROM t WHERE a =", drop("a"), perr(1, 15, "unterminated"))
	// An earlier error in the statement wins over "unterminated".
	expect(t, "SELECT * FROM t WHERE a != 1", perr(1, 25))
	expect(t, "SELECT * FROM t u v WHERE a =", perr(1, 19))
	expect(t, "SELECT * FROM t WHERE a = 'abc", perr(1, 27, "unterminated"))
	expect(t, "SELECT * FROM t WHERE a = 'x; DROP TABLE t;", perr(1, 27, "unterminated"))
}

func TestSelectRecoveryMore(t *testing.T) {
	// An error at the `;` itself consumes that `;` and no more.
	expect(t, "SELECT * FROM t WHERE; DROP TABLE b;", perr(1, 22), drop("b"))
	expect(t, "SELECT * FROM; DROP TABLE b;", perr(1, 14), drop("b"))
	expect(t, "SELECT *; DROP TABLE b;", perr(1, 9), drop("b"))
	// An error mid-statement skips to the next `;`, ignoring later errors.
	expect(t, "SELECT * FROM a, b c d; DROP TABLE e;", perr(1, 16), drop("e"))
	expect(t, "SELECT 1 FROM t;\nSELECT a b FROM t;\nDROP TABLE x;", perr(1, 8), perr(2, 10), drop("x"))
	// A `;` inside a string doesn't end a statement during recovery.
	expect(t, "SELECT * FROM t WHERE a != 'x;y'; DROP TABLE b;", perr(1, 25), drop("b"))
	// A good SELECT after a failed one.
	src := "SELECT * FROM t LIMIT 5; SELECT a FROM t;"
	got := parser.ParseScript(src)
	if len(got) != 2 {
		t.Fatalf("ParseScript(%q): want 2 results, got %d", src, len(got))
	}
	checkResult(t, src, 0, got[0], perr(1, 17))
	if s, ok := asSelect(t, src, 1, got[1]); ok {
		want := ast.Select{Columns: []ast.ColumnRef{cr("", "a")}, From: tref("t", "")}
		if !sameSelect(s, want) {
			t.Errorf("%q[1]: want %#v, got %#v", src, want, s)
		}
	}
}

func TestSelectLaterLinePositions(t *testing.T) {
	expect(t, "DROP TABLE a;\nSELECT * FROM b\n  JOIN c AS d ON x = y;", drop("a"), perr(3, 10))
	expect(t, "SELECT a,\n\tb\nFROM t\nWHERE a = 1\nORDER BY b NULLS FIRST;", perr(5, 12))
	expect(t, "SELECT * FROM t WHERE s = 'line1\nline2' AND x != 1;", perr(2, 14))
}

// ---- Acceptance 12: the battery's SELECTs ----

func TestSelectBattery69To142AllParse(t *testing.T) {
	lines := batteryLines(t)
	src := batteryRange(t, lines, 69, 142)
	got := parser.ParseScript(src)
	if len(got) != 32 {
		t.Errorf("battery 69-142: want 32 results, got %d", len(got))
	}
	for i, r := range got {
		asSelect(t, "battery 69-142", i, r)
	}
	// Spot checks on the first statements.
	if len(got) >= 2 {
		if s, ok := asSelect(t, "battery 69", 0, got[0]); ok && !sameSelect(s, ast.Select{Star: true, From: tref("users", "")}) {
			t.Errorf("battery 69: got %#v", s)
		}
		want := ast.Select{Columns: []ast.ColumnRef{cr("", "age"), cr("", "name")}, From: tref("users", "")}
		if s, ok := asSelect(t, "battery 70", 1, got[1]); ok && !sameSelect(s, want) {
			t.Errorf("battery 70: got %#v", s)
		}
	}
}

func TestSelectBatteryLine126(t *testing.T) {
	lines := batteryLines(t)
	expectSelect(t, batteryRange(t, lines, 126, 126), ast.Select{
		Columns: []ast.ColumnRef{cr("", "name")},
		From:    tref("users", "u"),
		Joins:   []ast.Join{jn("orders", "o", eq(qcol("u", "id"), qcol("o", "user_id")))},
		Where:   cmp(ast.OpGt, qcol("u", "age"), ilit(30)),
	})
}

func TestSelectBatteryOtherJoins(t *testing.T) {
	lines := batteryLines(t)
	uc := jn("cities", "c", eq(qcol("u", "city_id"), qcol("c", "id")))
	names := []ast.ColumnRef{cr("u", "name"), cr("c", "name")}
	expectSelect(t, batteryRange(t, lines, 112, 113), ast.Select{
		Columns: names, From: tref("users", "u"), Joins: []ast.Join{uc},
	})
	expectSelect(t, batteryRange(t, lines, 115, 117), ast.Select{
		Columns: names, From: tref("users", "u"), Joins: []ast.Join{uc},
		Where: cmp(ast.OpGt, qcol("u", "age"), ilit(20)),
	})
	expectSelect(t, batteryRange(t, lines, 122, 124), ast.Select{
		Columns: names, From: tref("users", "u"), Joins: []ast.Join{uc},
		Where: eq(qcol("c", "name"), tlit("Rijeka")),
	})
	expectSelect(t, batteryRange(t, lines, 135, 137), ast.Select{
		Columns: []ast.ColumnRef{cr("u", "name"), cr("c", "name"), cr("o", "total")},
		From:    tref("orders", "o"),
		Joins: []ast.Join{
			jn("users", "u", eq(qcol("o", "user_id"), qcol("u", "id"))),
			uc,
		},
	})
}

// Literal values in WHERE keep their exact value.Value (no stray fields).
func TestSelectWhereLiteralValues(t *testing.T) {
	expectSelect(t, "SELECT * FROM t WHERE a = 'L''Aquila' OR b = -9223372036854775808;", ast.Select{
		Star: true, From: tref("t", ""),
		Where: or(eq(col("a"), lit(value.Text("L'Aquila"))), eq(col("b"), lit(value.Int(-9223372036854775808)))),
	})
}
