package engine_test

import (
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// --- helpers (Step 34) ---

// whereRows runs one SELECT, requires Err nil, Tag TagSelect and Count ==
// len(Rows), and compares the rows with want as a multiset (D-45: never
// sorted).
func whereRows(t *testing.T, e *engine.Engine, sql string, want ...[]value.Value) engine.Result {
	t.Helper()
	r := selectOK(t, e, sql)
	if r.Count != len(r.Rows) {
		t.Fatalf("%s: Count = %d, len(Rows) = %d", sql, r.Count, len(r.Rows))
	}
	if len(r.Rows) != len(want) {
		t.Fatalf("%s: got %d rows %s, want %d %s", sql, len(r.Rows), showRows(r.Rows), len(want), showRows(want))
	}
	wantRows(t, r.Rows, want...)
	return r
}

// whereUsers runs `SELECT * FROM users WHERE <cond>;` and compares whole rows.
func whereUsers(t *testing.T, e *engine.Engine, cond string, want ...[]value.Value) {
	t.Helper()
	r := whereRows(t, e, "SELECT * FROM users WHERE "+cond+";", want...)
	wantColumns(t, r.Columns, "id", "name", "age", "city_id")
}

// whereIDs runs `SELECT id FROM <table> WHERE <cond>;` and compares the ids
// as a multiset.
func whereIDs(t *testing.T, e *engine.Engine, table, cond string, ids ...int64) {
	t.Helper()
	want := make([][]value.Value, len(ids))
	for i, id := range ids {
		want[i] = row(I(id))
	}
	whereRows(t, e, "SELECT id FROM "+table+" WHERE "+cond+";", want...)
}

func rowsOf(rs ...[]value.Value) [][]value.Value { return rs }

// --- acceptance 1: battery lines 71, 74–78, 81–86 ---

func TestWhereBatteryLine71(t *testing.T) {
	e := battery(t)
	r := whereRows(t, e, batteryLine(t, 71), row(S("Cy"), I(40)))
	wantColumns(t, r.Columns, "name", "age")
}

func TestWhereBatteryIntegerComparisons(t *testing.T) {
	cases := []struct {
		line int
		want [][]value.Value
	}{
		{74, rowsOf(uAda, uZoe)},
		{75, rowsOf(uCy)},
		{76, rowsOf(uAda, uZoe)},
		{77, rowsOf(uAda, uZoe)},
		{78, rowsOf(uAda, uCy, uZoe)},
	}
	e := battery(t)
	for _, c := range cases {
		t.Run(fmt.Sprint(c.line), func(t *testing.T) {
			r := whereRows(t, e, batteryLine(t, c.line), c.want...)
			wantColumns(t, r.Columns, "id", "name", "age", "city_id")
			// Ben's age is NULL, so no comparison on it is TRUE.
			for _, x := range r.Rows {
				if x[cName] == S("Ben") {
					t.Fatalf("line %d returned Ben (age NULL)", c.line)
				}
			}
		})
	}
}

func TestWhereBatteryTextComparisons(t *testing.T) {
	cases := []struct {
		line int
		want [][]value.Value
	}{
		{81, rowsOf(uAda)},
		{82, rowsOf(uBen, uCy, uZoe)},
		{83, rowsOf(uAda, uBen)},
		{84, rowsOf(uAda, uBen, uCy)},
		{85, rowsOf(uZoe)},
		{86, rowsOf(uCy, uZoe)},
	}
	e := battery(t)
	for _, c := range cases {
		t.Run(fmt.Sprint(c.line), func(t *testing.T) {
			r := whereRows(t, e, batteryLine(t, c.line), c.want...)
			wantColumns(t, r.Columns, "id", "name", "age", "city_id")
		})
	}
}

// The same WHERE run twice, and the table is unchanged afterwards (D-08, D-13).
func TestWhereRepeatableAndLeavesTable(t *testing.T) {
	e := battery(t)
	for i := 0; i < 2; i++ {
		whereUsers(t, e, "age = 30", uAda, uZoe)
	}
	rs := exOK(t, e, "SELECT * FROM users WHERE age = 30; SELECT * FROM users WHERE age = 30;")
	for _, r := range rs {
		wantRows(t, r.Rows, uAda, uZoe)
	}
	wantRows(t, selectAll(t, e, "users").Rows, usersRows()...)
}

// --- acceptance 2: battery lines 89–92, 95, 96, 99, 100, 102 ---

func TestWhereBatteryLogicAndNull(t *testing.T) {
	cases := []struct {
		line int
		want [][]value.Value
	}{
		{89, rowsOf(uAda)},
		{90, rowsOf(uAda, uBen, uCy)}, // Ben: UNKNOWN OR TRUE
		{91, rowsOf(uAda, uCy)},       // AND binds tighter
		{92, rowsOf(uAda)},
		{95, rowsOf(uZoe)},
		{96, nil},
		{99, rowsOf(uBen)},
		{100, rowsOf(uAda, uCy, uZoe)},
	}
	e := battery(t)
	for _, c := range cases {
		t.Run(fmt.Sprint(c.line), func(t *testing.T) {
			r := whereRows(t, e, batteryLine(t, c.line), c.want...)
			wantColumns(t, r.Columns, "id", "name", "age", "city_id")
		})
	}
}

func TestWhereBatteryLine96EmptyResult(t *testing.T) {
	e := battery(t)
	r := ex(t, e, batteryLine(t, 96))
	if r.Err != nil {
		t.Fatalf("Err = %v, want nil", r.Err)
	}
	if r.Tag != engine.TagSelect {
		t.Fatalf("Tag = %v, want TagSelect", r.Tag)
	}
	wantColumns(t, r.Columns, "id", "name", "age", "city_id")
	if len(r.Rows) != 0 || r.Count != 0 {
		t.Fatalf("got %d rows, Count %d, want 0", len(r.Rows), r.Count)
	}
}

func TestWhereBatteryLine102FilterThenSort(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, batteryLine(t, 102))
	wantColumns(t, r.Columns, "name", "age")
	wantGroups(t, r.Rows,
		grp(row(S("Ada"), I(30)), row(S("Zoe"), I(30))),
		grp(row(S("Cy"), I(40))))
}

// ORDER BY sorts only the rows that pass, and WHERE may use a column the
// select list leaves out (SeqScan → Filter → Sort → Project).
func TestWhereWithOrderByAndProjection(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT name FROM users WHERE age = 30 ORDER BY id;")
	wantColumns(t, r.Columns, "name")
	wantOrder(t, r.Rows, row(S("Ada")), row(S("Zoe")))

	r = selectOK(t, e, "SELECT name FROM users WHERE id > 1 ORDER BY id DESC;")
	wantOrder(t, r.Rows, row(S("Zoe")), row(S("Cy")), row(S("Ben")))

	r = whereRows(t, e, "SELECT name FROM users WHERE city_id = 10;", row(S("Ada")), row(S("Ben")))
	wantColumns(t, r.Columns, "name")

	r = whereRows(t, e, "SELECT city_id, id FROM users WHERE name = 'Cy';", row(I(20), I(3)))
	wantColumns(t, r.Columns, "city_id", "id")

	r = selectOK(t, e, "SELECT id FROM users WHERE age IS NULL ORDER BY age, id;")
	wantOrder(t, r.Rows, row(I(2)))

	r = selectOK(t, e, "SELECT id FROM users WHERE city_id IS NOT NULL ORDER BY age DESC, id;")
	wantOrder(t, r.Rows, row(I(2)), row(I(3)), row(I(1)))

	r = selectOK(t, e, "SELECT id FROM users WHERE id = 999 ORDER BY id;")
	wantOrder(t, r.Rows)
}

// --- acceptance 3: BOOLEAN column (battery 53–59), lines 194–198 ---

func boolTable(t *testing.T) *engine.Engine {
	t.Helper()
	e := engine.New()
	for n := 53; n <= 58; n++ {
		exOK(t, e, batteryLine(t, n))
	}
	return e
}

var (
	bX = []value.Value{I(1), S("x"), N}
	bY = []value.Value{I(2), S("y"), B(true)}
	bZ = []value.Value{I(3), S("z"), B(false)}
)

func TestWhereBatteryLine59(t *testing.T) {
	e := boolTable(t)
	r := whereRows(t, e, batteryLine(t, 59), bY)
	wantColumns(t, r.Columns, "a", "b", "c")
}

func TestWhereBooleanColumn(t *testing.T) {
	e := boolTable(t)
	cases := []struct {
		cond string
		want [][]value.Value
	}{
		{"c", rowsOf(bY)},
		{"(c)", rowsOf(bY)},
		{"c = TRUE", rowsOf(bY)},
		{"TRUE = c", rowsOf(bY)},
		{"c = FALSE", rowsOf(bZ)},
		{"c < TRUE", rowsOf(bZ)},
		{"c > FALSE", rowsOf(bY)},
		{"c <= FALSE", rowsOf(bZ)},
		{"c >= FALSE", rowsOf(bY, bZ)},
		{"c <> TRUE", rowsOf(bZ)},
		{"c IS NULL", rowsOf(bX)},
		{"c IS NOT NULL", rowsOf(bY, bZ)},
		{"c = c", rowsOf(bY, bZ)},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) {
			whereRows(t, e, "SELECT * FROM t WHERE "+c.cond+";", c.want...)
		})
	}
}

func TestWhereBatteryLines194To198(t *testing.T) {
	e := battery(t)
	exOK(t, e, batteryLine(t, 194))
	exOK(t, e, batteryLine(t, 195))
	r := whereRows(t, e, batteryLine(t, 196))
	wantColumns(t, r.Columns, "a", "b")
	exOK(t, e, batteryLine(t, 197))
	r = whereRows(t, e, batteryLine(t, 198), row(S("L'Aquila")))
	wantColumns(t, r.Columns, "name")
}

// --- acceptance 4: INTEGER extremes and TEXT byte order ---

func TestWhereIntegerExtremes(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1), (NULL), (9223372036854775807), (-1), (-9223372036854775808), (0);", 6)
	mn, mx := row(I(math.MinInt64)), row(I(math.MaxInt64))
	m1, z, p1 := row(I(-1)), row(I(0)), row(I(1))
	cases := []struct {
		cond string
		want [][]value.Value
	}{
		{"a >= -9223372036854775808", rowsOf(mn, m1, z, p1, mx)},
		{"a < -9223372036854775808", nil},
		{"a > 9223372036854775807", nil},
		{"a <> 0", rowsOf(mn, m1, p1, mx)},
		{"a = -1", rowsOf(m1)},
		{"a <= -9223372036854775808", rowsOf(mn)},
		{"a = -9223372036854775808", rowsOf(mn)},
		{"a >= 9223372036854775807", rowsOf(mx)},
		{"a <= 9223372036854775807", rowsOf(mn, m1, z, p1, mx)},
		{"a < 9223372036854775807", rowsOf(mn, m1, z, p1)},
		{"a > -9223372036854775808", rowsOf(m1, z, p1, mx)},
		{"a > -1", rowsOf(z, p1, mx)},
		{"a < 0", rowsOf(mn, m1)},
		{"a > 0", rowsOf(p1, mx)},
		{"a < 1", rowsOf(mn, m1, z)},
		{"a = 0", rowsOf(z)},
		{"a <> -9223372036854775808", rowsOf(m1, z, p1, mx)},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) {
			whereRows(t, e, "SELECT a FROM t WHERE "+c.cond+";", c.want...)
		})
	}
}

func TestWhereTextByteOrder(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (b TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES ('ab'), ('é'), (NULL), (''), ('a'), ('B');", 6)
	empty, bB, a, ab, eacute := row(S("")), row(S("B")), row(S("a")), row(S("ab")), row(S("é"))
	cases := []struct {
		cond string
		want [][]value.Value
	}{
		{"b < 'a'", rowsOf(empty, bB)},
		{"b > 'ab'", rowsOf(eacute)},
		{"b = ''", rowsOf(empty)},
		{"b >= ''", rowsOf(empty, bB, a, ab, eacute)},
		{"b <= 'a'", rowsOf(empty, bB, a)},
		{"b > 'a'", rowsOf(ab, eacute)},
		{"b <> 'a'", rowsOf(empty, bB, ab, eacute)},
		{"b = 'b'", nil},
		{"b = 'A'", nil},
		{"b > ''", rowsOf(bB, a, ab, eacute)},
		{"b < ''", nil},
		{"b < 'B'", rowsOf(empty)},
		{"b >= 'é'", rowsOf(eacute)},
		{"b = 'a '", nil},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) {
			whereRows(t, e, "SELECT b FROM t WHERE "+c.cond+";", c.want...)
		})
	}
}

// --- acceptance 5: operand positions, column against column, literals ---

func TestWhereLiteralOnTheLeft(t *testing.T) {
	e := battery(t)
	pairs := []struct{ flipped, plain string }{
		{"30 = age", "age = 30"},
		{"40 > age", "age < 40"},
		{"30 < age", "age > 30"},
		{"30 <= age", "age >= 30"},
		{"40 >= age", "age <= 40"},
		{"30 <> age", "age <> 30"},
		{"'Cy' > name", "name < 'Cy'"},
		{"'Cy' <= name", "name >= 'Cy'"},
	}
	want := map[string][][]value.Value{
		"age = 30":     rowsOf(uAda, uZoe),
		"age < 40":     rowsOf(uAda, uZoe),
		"age > 30":     rowsOf(uCy),
		"age >= 30":    rowsOf(uAda, uCy, uZoe),
		"age <= 40":    rowsOf(uAda, uCy, uZoe),
		"age <> 30":    rowsOf(uCy),
		"name < 'Cy'":  rowsOf(uAda, uBen),
		"name >= 'Cy'": rowsOf(uCy, uZoe),
	}
	for _, p := range pairs {
		t.Run(p.flipped, func(t *testing.T) {
			whereUsers(t, e, p.plain, want[p.plain]...)
			whereUsers(t, e, p.flipped, want[p.plain]...)
		})
	}
}

func TestWhereColumnAgainstColumn(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, a INTEGER, b INTEGER);")
	type ab struct {
		id   int64
		a, b *int64
	}
	iv := func(x int64) *int64 { return &x }
	data := []ab{
		{1, iv(1), iv(1)},
		{2, iv(1), iv(2)},
		{3, iv(2), iv(1)},
		{4, nil, iv(1)},
		{5, iv(1), nil},
		{6, nil, nil},
		{7, iv(math.MinInt64), iv(math.MaxInt64)},
		{8, iv(math.MaxInt64), iv(math.MinInt64)},
		{9, iv(-3), iv(-3)},
	}
	var lits []string
	lit := func(p *int64) string {
		if p == nil {
			return "NULL"
		}
		return fmt.Sprint(*p)
	}
	for _, d := range data {
		lits = append(lits, fmt.Sprintf("(%d, %s, %s)", d.id, lit(d.a), lit(d.b)))
	}
	insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(lits, ", ")+";", len(data))
	ops := []struct {
		op string
		f  func(x, y int64) bool
	}{
		{"=", func(x, y int64) bool { return x == y }},
		{"<>", func(x, y int64) bool { return x != y }},
		{"<", func(x, y int64) bool { return x < y }},
		{"<=", func(x, y int64) bool { return x <= y }},
		{">", func(x, y int64) bool { return x > y }},
		{">=", func(x, y int64) bool { return x >= y }},
	}
	for _, o := range ops {
		for _, swap := range []bool{false, true} {
			cond := "a " + o.op + " b"
			if swap {
				cond = "b " + o.op + " a"
			}
			t.Run(cond, func(t *testing.T) {
				var ids []int64
				for _, d := range data {
					if d.a == nil || d.b == nil {
						continue
					}
					x, y := *d.a, *d.b
					if swap {
						x, y = y, x
					}
					if o.f(x, y) {
						ids = append(ids, d.id)
					}
				}
				whereIDs(t, e, "t", cond, ids...)
			})
		}
	}
	// A column against itself is UNKNOWN on its NULL rows.
	whereIDs(t, e, "t", "a = a", 1, 2, 3, 5, 7, 8, 9)
	whereIDs(t, e, "t", "(a = a) IS NULL", 4, 6)
	whereIDs(t, e, "t", "(a = b) IS NULL", 4, 5, 6)
	whereIDs(t, e, "t", "(a = b) = FALSE", 2, 3, 7, 8)
}

func TestWhereLiteralAgainstLiteral(t *testing.T) {
	e := battery(t)
	all := usersRows()
	for _, cond := range []string{"1 = 1", "'a' < 'b'", "TRUE", "FALSE < TRUE", "'' = ''", "-1 < 0", "TRUE = TRUE", "(TRUE)"} {
		t.Run(cond, func(t *testing.T) { whereUsers(t, e, cond, all...) })
	}
	for _, cond := range []string{"1 = 2", "FALSE", "'b' < 'a'", "TRUE < FALSE", "1 <> 1", "'a' = 'A'", "(FALSE)"} {
		t.Run(cond, func(t *testing.T) { whereUsers(t, e, cond) })
	}
}

// --- acceptance 6: NULL operands (three-valued logic) ---

func TestWhereNullOperandIsUnknown(t *testing.T) {
	e := battery(t)
	all := usersRows()
	for _, cmp := range []string{"age = NULL", "NULL = age", "age <> NULL", "NULL = NULL", "NULL < 1",
		"name = NULL", "NULL <> NULL", "age >= NULL", "NULL <= age", "NULL > 'a'", "TRUE = NULL", "NULL <> FALSE"} {
		t.Run(cmp, func(t *testing.T) {
			whereUsers(t, e, cmp)
			// UNKNOWN, not FALSE: IS NULL is TRUE and = FALSE is not.
			whereUsers(t, e, "("+cmp+") IS NULL", all...)
			whereUsers(t, e, "("+cmp+") IS NOT NULL")
			whereUsers(t, e, "("+cmp+") = FALSE")
		})
	}
}

func TestWhereNullLiteralCondition(t *testing.T) {
	e := battery(t)
	all := usersRows()
	cases := []struct {
		cond string
		want [][]value.Value
	}{
		{"NULL", nil},
		{"(NULL)", nil},
		{"NULL IS NULL", all},
		{"NULL IS NOT NULL", nil},
		{"(NULL AND FALSE) = FALSE", all},
		{"(FALSE AND NULL) = FALSE", all},
		{"NULL OR TRUE", all},
		{"TRUE OR NULL", all},
		{"NULL AND TRUE", nil},
		{"(NULL AND TRUE) IS NULL", all},
		{"(TRUE AND NULL) IS NULL", all},
		{"(NULL AND NULL) IS NULL", all},
		{"NULL OR FALSE", nil},
		{"(NULL OR FALSE) IS NULL", all},
		{"(FALSE OR NULL) IS NULL", all},
		{"(NULL OR FALSE) = FALSE", nil},
		{"(NULL OR NULL) IS NULL", all},
		{"(NULL) IS NULL", all},
		{"(NULL IS NULL) IS NULL", nil},
		{"(age IS NULL) IS NULL", nil},
		{"(age IS NOT NULL) IS NOT NULL", all},
		{"(age = 30 OR TRUE) IS NULL", nil},
		{"(age = 30 AND FALSE) = FALSE", all},
		{"(age = 30 OR FALSE) IS NULL", rowsOf(uBen)},
		{"(age = 30 AND TRUE) IS NULL", rowsOf(uBen)},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) { whereUsers(t, e, c.cond, c.want...) })
	}
}

// --- acceptance 7: the truth tables of p, p AND q and p OR q ---

type tri int

const (
	tFalse tri = iota
	tTrue
	tUnknown
)

func triLit(x tri) string {
	return [...]string{"FALSE", "TRUE", "NULL"}[x]
}

func triVal(x tri) value.Value {
	return [...]value.Value{B(false), B(true), N}[x]
}

func TestWhereTruthTables(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (p BOOLEAN, q BOOLEAN);")
	all := []tri{tTrue, tFalse, tUnknown}
	var lits []string
	for _, p := range all {
		for _, q := range all {
			lits = append(lits, "("+triLit(p)+", "+triLit(q)+")")
		}
	}
	insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(lits, ", ")+";", 9)

	// SQL's truth tables, written out cell by cell: [p][q].
	andTable := [3][3]tri{
		tFalse:   {tFalse: tFalse, tTrue: tFalse, tUnknown: tFalse},
		tTrue:    {tFalse: tFalse, tTrue: tTrue, tUnknown: tUnknown},
		tUnknown: {tFalse: tFalse, tTrue: tUnknown, tUnknown: tUnknown},
	}
	orTable := [3][3]tri{
		tFalse:   {tFalse: tFalse, tTrue: tTrue, tUnknown: tUnknown},
		tTrue:    {tFalse: tTrue, tTrue: tTrue, tUnknown: tTrue},
		tUnknown: {tFalse: tUnknown, tTrue: tTrue, tUnknown: tUnknown},
	}
	exprs := []struct {
		x    string
		cell func(p, q tri) tri
	}{
		{"p", func(p, q tri) tri { return p }},
		{"q", func(p, q tri) tri { return q }},
		{"p AND q", func(p, q tri) tri { return andTable[p][q] }},
		{"p OR q", func(p, q tri) tri { return orTable[p][q] }},
		{"q AND p", func(p, q tri) tri { return andTable[q][p] }},
		{"q OR p", func(p, q tri) tri { return orTable[q][p] }},
	}
	for _, x := range exprs {
		t.Run(x.x, func(t *testing.T) {
			var want [3][][]value.Value
			for _, p := range all {
				for _, q := range all {
					c := x.cell(p, q)
					want[c] = append(want[c], row(triVal(p), triVal(q)))
				}
			}
			got := [3]engine.Result{
				tTrue:    whereRows(t, e, "SELECT * FROM t WHERE "+x.x+";", want[tTrue]...),
				tFalse:   whereRows(t, e, "SELECT * FROM t WHERE ("+x.x+") = FALSE;", want[tFalse]...),
				tUnknown: whereRows(t, e, "SELECT * FROM t WHERE ("+x.x+") IS NULL;", want[tUnknown]...),
			}
			// Each of the nine rows is in exactly one of the three.
			seen := map[string]int{}
			for _, r := range got {
				for _, x := range r.Rows {
					seen[rowKey(x)]++
				}
			}
			if len(seen) != 9 {
				t.Fatalf("the three results cover %d distinct rows, want 9", len(seen))
			}
			for k, n := range seen {
				if n != 1 {
					t.Fatalf("row %s is in %d of the three results", k, n)
				}
			}
		})
	}
}

// --- acceptance 8: IS [NOT] NULL ---

func TestWhereIsNullEachType(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, a INTEGER, b TEXT, c BOOLEAN);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 1, 'x', TRUE), (2, NULL, '', FALSE), (3, 0, NULL, TRUE), "+
		"(4, 2, 'y', NULL), (5, NULL, NULL, NULL), (6, 0, '', FALSE);", 6)
	cases := []struct {
		cond string
		ids  []int64
	}{
		{"a IS NULL", []int64{2, 5}},
		{"a IS NOT NULL", []int64{1, 3, 4, 6}},
		{"b IS NULL", []int64{3, 5}},
		{"b IS NOT NULL", []int64{1, 2, 4, 6}},
		{"c IS NULL", []int64{4, 5}},
		{"c IS NOT NULL", []int64{1, 2, 3, 6}},
		{"b = ''", []int64{2, 6}},
		{"b <> ''", []int64{1, 4}},
		{"a = 0", []int64{3, 6}},
		{"c = FALSE", []int64{2, 6}},
		{"(a = 1) IS NOT NULL", []int64{1, 3, 4, 6}},
		{"(a = 1) IS NULL", []int64{2, 5}},
		{"(b = '') IS NOT NULL", []int64{1, 2, 4, 6}},
		{"(c) IS NULL", []int64{4, 5}},
		{"id IS NULL", nil},
		{"id IS NOT NULL", []int64{1, 2, 3, 4, 5, 6}},
		{"a IS NULL AND b IS NULL", []int64{5}},
		{"a IS NULL OR c IS NULL", []int64{2, 4, 5}},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) { whereIDs(t, e, "t", c.cond, c.ids...) })
	}
}

func TestWhereIsNullAfterAlter(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1), (2), (3);", 3)
	exOK(t, e, "ALTER TABLE t ADD COLUMN c INTEGER;")
	insertOK(t, e, "INSERT INTO t VALUES (4, 5), (5, NULL), (6, 0);", 3)
	whereIDs(t, e, "t", "c IS NULL", 1, 2, 3, 5)
	whereIDs(t, e, "t", "c IS NOT NULL", 4, 6)
	whereIDs(t, e, "t", "c = 0", 6)
	whereIDs(t, e, "t", "c >= 0", 4, 6)

	exOK(t, e, "ALTER TABLE t ADD COLUMN d TEXT;")
	whereIDs(t, e, "t", "d IS NULL", 1, 2, 3, 4, 5, 6)
	whereIDs(t, e, "t", "d IS NOT NULL")
	whereIDs(t, e, "t", "d = ''")
}

// --- acceptance 9: BETWEEN ---

func TestWhereBetweenFixture(t *testing.T) {
	e := battery(t)
	cases := []struct {
		cond string
		want [][]value.Value
	}{
		{"age BETWEEN 30 AND 40", rowsOf(uAda, uCy, uZoe)},
		{"age BETWEEN 30 AND 30", rowsOf(uAda, uZoe)},
		{"age BETWEEN 40 AND 40", rowsOf(uCy)},
		{"age BETWEEN 31 AND 39", nil},
		{"age BETWEEN 40 AND 30", nil},
		{"age BETWEEN 31 AND 40", rowsOf(uCy)},
		{"age BETWEEN 30 AND 39", rowsOf(uAda, uZoe)},
		{"name BETWEEN 'B' AND 'Cy'", rowsOf(uBen, uCy)},
		{"name BETWEEN 'Cy' AND 'B'", nil},
		{"id BETWEEN 1 AND 3", rowsOf(uAda, uBen, uCy)},
		{"30 BETWEEN age AND 35", rowsOf(uAda, uZoe)},
		{"35 BETWEEN 30 AND age", rowsOf(uCy)},
		{"age BETWEEN 30 AND 40 AND city_id = 10", rowsOf(uAda)},
		{"(age BETWEEN 30 AND 40) = FALSE", nil},
		{"(age BETWEEN 30 AND 40) IS NULL", rowsOf(uBen)},
		{"(age BETWEEN 31 AND 40) = FALSE", rowsOf(uAda, uZoe)},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) { whereUsers(t, e, c.cond, c.want...) })
	}
	t.Run("line 159", func(t *testing.T) {
		whereRows(t, e, batteryLine(t, 159), uAda, uCy, uZoe)
	})
}

func TestWhereBetweenNullBound(t *testing.T) {
	e := battery(t)
	cases := []struct {
		cond string
		want [][]value.Value
	}{
		{"age BETWEEN NULL AND 35", nil},
		{"(age BETWEEN NULL AND 35) = FALSE", rowsOf(uCy)},
		{"(age BETWEEN NULL AND 35) IS NULL", rowsOf(uAda, uBen, uZoe)},
		{"age BETWEEN 35 AND NULL", nil},
		{"(age BETWEEN 35 AND NULL) = FALSE", rowsOf(uAda, uZoe)},
		{"(age BETWEEN 35 AND NULL) IS NULL", rowsOf(uBen, uCy)},
		{"age BETWEEN NULL AND NULL", nil},
		{"(age BETWEEN NULL AND NULL) IS NULL", usersRows()},
		{"NULL BETWEEN 1 AND 2", nil},
		{"(NULL BETWEEN 1 AND 2) IS NULL", usersRows()},
		{"(NULL BETWEEN 2 AND 1) IS NULL", usersRows()},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) { whereUsers(t, e, c.cond, c.want...) })
	}
}

func TestWhereBetweenColumnBounds(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, a INTEGER, b INTEGER, c INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES "+
		"(1, 5, 1, 10), (2, 1, 5, 10), (3, 5, 10, 1), (4, 5, 5, 5), (5, NULL, 1, 10), "+
		"(6, 5, NULL, 10), (7, 5, 1, NULL), (8, 0, 1, NULL), (9, 20, NULL, 10), "+
		"(10, 5, 10, NULL), (11, 10, 1, 10), (12, 1, 1, 10), (13, 11, 1, 10), (14, 5, 6, 4);", 14)
	// a >= b AND a <= c, cell by cell.
	whereIDs(t, e, "t", "a BETWEEN b AND c", 1, 4, 11, 12)
	whereIDs(t, e, "t", "(a BETWEEN b AND c) = FALSE", 2, 3, 8, 9, 10, 13, 14)
	whereIDs(t, e, "t", "(a BETWEEN b AND c) IS NULL", 5, 6, 7)
	// The same, written out.
	whereIDs(t, e, "t", "a >= b AND a <= c", 1, 4, 11, 12)
	whereIDs(t, e, "t", "(a >= b AND a <= c) IS NULL", 5, 6, 7)
}

// --- acceptance 10: binding WHERE columns ---

func TestWhereQualifiedColumns(t *testing.T) {
	e := battery(t)
	whereRows(t, e, "SELECT * FROM users u WHERE u.age = 30;", uAda, uZoe)
	whereRows(t, e, "SELECT * FROM users u WHERE age = 30;", uAda, uZoe)
	whereRows(t, e, "SELECT * FROM users WHERE users.age = 30;", uAda, uZoe)
	whereRows(t, e, "SELECT * FROM USERS U WHERE U.AGE = 30 AND Name = 'Zoe';", uZoe)
	whereRows(t, e, "SELECT * FROM users users WHERE users.age = 40;", uCy)
	whereRows(t, e, "SELECT u.name FROM users u WHERE u.city_id = u.city_id;", row(S("Ada")), row(S("Ben")), row(S("Cy")))
}

func TestWhereBindErrors(t *testing.T) {
	e := battery(t)
	cases := []struct{ sql, msg string }{
		{"SELECT * FROM users u WHERE users.age = 30;", `bind error: unknown table or alias "users"`},
		{"SELECT * FROM users WHERE nope = 1;", `bind error: column "nope" does not exist`},
		{"SELECT * FROM users WHERE NOPE = 1;", `bind error: column "nope" does not exist`},
		{"SELECT * FROM users u WHERE u.nope = 1;", `bind error: column "u.nope" does not exist`},
		{"SELECT * FROM users WHERE users.nope = 1;", `bind error: column "users.nope" does not exist`},
		{"SELECT * FROM users WHERE x.age = 1;", `bind error: unknown table or alias "x"`},
		{"SELECT * FROM users WHERE cities.name = 'Split';", `bind error: unknown table or alias "cities"`},
		{"SELECT * FROM users WHERE total = 1;", `bind error: column "total" does not exist`},
		{"SELECT * FROM users WHERE nope IS NULL;", `bind error: column "nope" does not exist`},
		{"SELECT * FROM users WHERE nope;", `bind error: column "nope" does not exist`},
		{"SELECT * FROM users WHERE age BETWEEN 1 AND nope;", `bind error: column "nope" does not exist`},
		{"SELECT * FROM users WHERE nope BETWEEN 1 AND 2;", `bind error: column "nope" does not exist`},
		{"SELECT * FROM users WHERE age = 30 AND (city_id = 10 OR nope = 1);", `bind error: column "nope" does not exist`},
	}
	for _, c := range cases {
		t.Run(c.sql, func(t *testing.T) { selectErr[*dberr.BindError](t, e, c.sql, c.msg) })
	}
}

func TestWhereBindErrorOnEmptyTable(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER);")
	selectErr[*dberr.BindError](t, e, "SELECT * FROM t WHERE nope = 1;", `bind error: column "nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT * FROM t WHERE x.a = 1;", `bind error: unknown table or alias "x"`)
	r := whereRows(t, e, "SELECT * FROM t WHERE a = 1;")
	wantColumns(t, r.Columns, "a")
}

func TestWhereLeftmostErrorWins(t *testing.T) {
	e := battery(t)
	cases := []struct{ sql, msg string }{
		{"SELECT nope FROM users WHERE x.a = 1;", `bind error: column "nope" does not exist`},
		{"SELECT * FROM users WHERE nope1 = 1 OR nope2 = 2;", `bind error: column "nope1" does not exist`},
		{"SELECT * FROM users WHERE 1 = x.a;", `bind error: unknown table or alias "x"`},
		{"SELECT * FROM users WHERE nope = 1 ORDER BY x.a;", `bind error: column "nope" does not exist`},
		{"SELECT * FROM users WHERE nope1 = nope2;", `bind error: column "nope1" does not exist`},
		{"SELECT * FROM users WHERE x.a = nope;", `bind error: unknown table or alias "x"`},
		{"SELECT * FROM users WHERE nope1 BETWEEN nope2 AND nope3;", `bind error: column "nope1" does not exist`},
		{"SELECT * FROM users WHERE age BETWEEN nope2 AND nope3;", `bind error: column "nope2" does not exist`},
		{"SELECT * FROM users WHERE (nope1 = 1 AND nope2 = 2) OR nope3 = 3;", `bind error: column "nope1" does not exist`},
		{"SELECT * FROM users WHERE nope1 = 1 OR nope2 = 2 AND nope3 = 3;", `bind error: column "nope1" does not exist`},
		{"SELECT * FROM users WHERE age = 1 OR nope2 = 2 AND nope3 = 3;", `bind error: column "nope2" does not exist`},
		{"SELECT * FROM users WHERE (nope1 IS NULL) = (nope2 IS NULL);", `bind error: column "nope1" does not exist`},
		{"SELECT name, x.b FROM users WHERE nope = 1;", `bind error: unknown table or alias "x"`},
		{"SELECT * FROM users WHERE age = 30 ORDER BY nope;", `bind error: column "nope" does not exist`},
		{"SELECT * FROM nope WHERE x.a = 1;", `bind error: table "nope" does not exist`},
	}
	for _, c := range cases {
		t.Run(c.sql, func(t *testing.T) { selectErr[*dberr.BindError](t, e, c.sql, c.msg) })
	}
}

// --- acceptance 11: spilled TEXT compared by its whole value ---

func TestWhereSpilledTextWholeValue(t *testing.T) {
	prefix := pattern(256, 7)
	variants := []struct {
		name   string
		v1, v2 string // 300 and 100000 bytes
	}{
		// They differ at byte 256, the first byte past the shared prefix;
		// the long value is the smaller.
		{"differ at 256", prefix + "b" + pattern(43, 1), prefix + "a" + pattern(100000-257, 2)},
		// They share 299 bytes and differ at v1's last byte; v1 is smaller.
		{"differ at 299", prefix + pattern(43, 3) + "a", prefix + pattern(43, 3) + "b" + pattern(100000-300, 4)},
	}
	for _, vr := range variants {
		t.Run(vr.name, func(t *testing.T) {
			if len(vr.v1) != 300 || len(vr.v2) != 100000 || vr.v1[:256] != vr.v2[:256] {
				t.Fatalf("bad fixture: %d, %d bytes", len(vr.v1), len(vr.v2))
			}
			e := engine.New()
			exOK(t, e, "CREATE TABLE t (id INTEGER, b TEXT);")
			insertOK(t, e, fmt.Sprintf("INSERT INTO t VALUES (1, %s), (2, %s), (3, %s), (4, NULL);",
				sqlText(vr.v1), sqlText(vr.v2), sqlText(vr.v1)), 4)
			q1, q2 := sqlText(vr.v1), sqlText(vr.v2)

			whereIDs(t, e, "t", "b = "+q1, 1, 3)
			whereIDs(t, e, "t", q1+" = b", 1, 3)
			whereIDs(t, e, "t", "b = "+q2, 2)
			whereIDs(t, e, "t", "b <> "+q1, 2)
			whereIDs(t, e, "t", "b <> "+q2, 1, 3)
			whereIDs(t, e, "t", "b = "+sqlText(prefix))
			whereIDs(t, e, "t", "b > "+sqlText(prefix), 1, 2, 3)
			whereIDs(t, e, "t", "b <= "+sqlText(prefix))
			whereIDs(t, e, "t", "b = "+sqlText(vr.v1+"a"))
			whereIDs(t, e, "t", "b = "+sqlText(vr.v2[:len(vr.v2)-1]))
			whereIDs(t, e, "t", "b BETWEEN "+q1+" AND "+q1, 1, 3)

			lo, hi := []int64{1, 3}, []int64{2}
			loQ, hiQ := q1, q2
			if vr.v2 < vr.v1 {
				lo, hi = hi, lo
				loQ, hiQ = hiQ, loQ
			}
			whereIDs(t, e, "t", "b < "+hiQ, lo...)
			whereIDs(t, e, "t", "b > "+loQ, hi...)
			whereIDs(t, e, "t", "b <= "+loQ, lo...)
			whereIDs(t, e, "t", "b >= "+hiQ, hi...)
			whereIDs(t, e, "t", "b < "+loQ)
			whereIDs(t, e, "t", "b > "+hiQ)

			// The value comes back whole.
			whereRows(t, e, "SELECT b FROM t WHERE id = 2;", row(S(vr.v2)))
		})
	}
}

// --- acceptance 12: 300 random well-typed WHERE expressions ---

type wRow struct {
	id      int64
	k, s, f value.Value
}

// wExpr is a generated expression: its SQL text, its type (KindNull for the
// NULL literal) and the test's own evaluation of it on a row. A boolean
// result is value.Bool, or NULL for UNKNOWN.
type wExpr struct {
	sql  string
	typ  value.Kind
	form string
	atom bool
	eval func(r wRow) value.Value
}

// wCmp orders two non-NULL values of one kind: integers numerically, TEXT
// byte by byte, FALSE before TRUE (GRAMMAR §3).
func wCmp(t *testing.T, a, b value.Value) int {
	if a.Kind != b.Kind {
		t.Fatalf("generator bug: comparing %v with %v", a.Kind, b.Kind)
	}
	switch a.Kind {
	case value.KindInt:
		switch {
		case a.I < b.I:
			return -1
		case a.I > b.I:
			return 1
		}
		return 0
	case value.KindText:
		return strings.Compare(a.S, b.S)
	case value.KindBool:
		switch {
		case a.B == b.B:
			return 0
		case !a.B:
			return -1
		}
		return 1
	}
	t.Fatalf("generator bug: kind %v", a.Kind)
	return 0
}

var wOps = []string{"=", "<>", "<", "<=", ">", ">="}

func wCompare(t *testing.T, op string, a, b value.Value) value.Value {
	if a.Kind == value.KindNull || b.Kind == value.KindNull {
		return N
	}
	c := wCmp(t, a, b)
	switch op {
	case "=":
		return B(c == 0)
	case "<>":
		return B(c != 0)
	case "<":
		return B(c < 0)
	case "<=":
		return B(c <= 0)
	case ">":
		return B(c > 0)
	case ">=":
		return B(c >= 0)
	}
	t.Fatalf("generator bug: op %q", op)
	return N
}

func wAnd(a, b value.Value) value.Value {
	if a == B(false) || b == B(false) {
		return B(false)
	}
	if a.Kind == value.KindNull || b.Kind == value.KindNull {
		return N
	}
	return B(true)
}

func wOr(a, b value.Value) value.Value {
	if a == B(true) || b == B(true) {
		return B(true)
	}
	if a.Kind == value.KindNull || b.Kind == value.KindNull {
		return N
	}
	return B(false)
}

type wGen struct {
	t     *testing.T
	rng   *rand.Rand
	ints  []int64
	texts []string
	seen  map[string]int
}

func (g *wGen) mark(form string) { g.seen[form]++ }

func (g *wGen) nullLit() wExpr {
	g.mark("null")
	return wExpr{sql: "NULL", typ: value.KindNull, form: "null", atom: true,
		eval: func(wRow) value.Value { return N }}
}

// atom returns a column or literal of kind k (INTEGER or TEXT), or the NULL
// literal.
func (g *wGen) atom(k value.Kind) wExpr {
	if g.rng.Intn(8) == 0 {
		return g.nullLit()
	}
	col := g.rng.Intn(2) == 0
	var x wExpr
	switch {
	case k == value.KindInt && col:
		if g.rng.Intn(3) == 0 {
			g.mark("col id")
			x = wExpr{sql: "id", eval: func(r wRow) value.Value { return I(r.id) }}
		} else {
			g.mark("col k")
			x = wExpr{sql: "k", eval: func(r wRow) value.Value { return r.k }}
		}
	case k == value.KindInt:
		g.mark("lit int")
		v := g.ints[g.rng.Intn(len(g.ints))]
		x = wExpr{sql: fmt.Sprint(v), eval: func(wRow) value.Value { return I(v) }}
	case col:
		g.mark("col s")
		x = wExpr{sql: "s", eval: func(r wRow) value.Value { return r.s }}
	default:
		g.mark("lit text")
		v := g.texts[g.rng.Intn(len(g.texts))]
		x = wExpr{sql: sqlText(v), eval: func(wRow) value.Value { return S(v) }}
	}
	x.typ, x.form, x.atom = k, "atom", true
	return x
}

func (g *wGen) boolAtom() wExpr {
	switch g.rng.Intn(5) {
	case 0, 1:
		g.mark("col f")
		return wExpr{sql: "f", typ: value.KindBool, form: "atom", atom: true,
			eval: func(r wRow) value.Value { return r.f }}
	case 2, 3:
		g.mark("lit bool")
		v := g.rng.Intn(2) == 0
		return wExpr{sql: strings.ToUpper(fmt.Sprint(v)), typ: value.KindBool, form: "atom", atom: true,
			eval: func(wRow) value.Value { return B(v) }}
	}
	return g.nullLit()
}

// operand renders x as an operand of a node of form parent, adding
// parentheses where the grammar needs them, and sometimes where it doesn't.
func (g *wGen) operand(x wExpr, parent string, right bool) string {
	if x.atom {
		if g.rng.Intn(10) == 0 {
			g.mark("paren")
			return "(" + x.sql + ")"
		}
		return x.sql
	}
	if parent == "and" || parent == "or" {
		switch x.form {
		case "cmp", "is", "between":
			if g.rng.Intn(2) == 0 {
				return x.sql
			}
		case "and":
			if parent == "or" && g.rng.Intn(2) == 0 {
				return x.sql
			}
		case "or":
			if parent == "or" && !right && g.rng.Intn(2) == 0 {
				return x.sql
			}
		}
	}
	g.mark("paren")
	return "(" + x.sql + ")"
}

func (g *wGen) scalar(k value.Kind, d int) wExpr {
	if k == value.KindBool {
		return g.boolean(d)
	}
	return g.atom(k)
}

func (g *wGen) kind() value.Kind {
	return []value.Kind{value.KindInt, value.KindText, value.KindBool}[g.rng.Intn(3)]
}

// boolean returns a well-typed BOOLEAN (or NULL) expression of depth at most d.
func (g *wGen) boolean(d int) wExpr {
	t := g.t
	if d == 0 || g.rng.Intn(5) == 0 {
		return g.boolAtom()
	}
	switch g.rng.Intn(5) {
	case 0, 1:
		l, r := g.boolean(d-1), g.boolean(d-1)
		form, word, fn := "and", "AND", wAnd
		if g.rng.Intn(2) == 0 {
			form, word, fn = "or", "OR", wOr
		}
		g.mark(form)
		return wExpr{sql: g.operand(l, form, false) + " " + word + " " + g.operand(r, form, true),
			typ: value.KindBool, form: form,
			eval: func(x wRow) value.Value { return fn(l.eval(x), r.eval(x)) }}
	case 2:
		k := g.kind()
		l, r := g.scalar(k, d-1), g.scalar(k, d-1)
		op := wOps[g.rng.Intn(len(wOps))]
		g.mark("op " + op)
		return wExpr{sql: g.operand(l, "cmp", false) + " " + op + " " + g.operand(r, "cmp", true),
			typ: value.KindBool, form: "cmp",
			eval: func(x wRow) value.Value { return wCompare(t, op, l.eval(x), r.eval(x)) }}
	case 3:
		x := g.scalar(g.kind(), d-1)
		not := g.rng.Intn(2) == 0
		word := " IS NULL"
		if not {
			word = " IS NOT NULL"
		}
		g.mark(word)
		return wExpr{sql: g.operand(x, "is", false) + word, typ: value.KindBool, form: "is",
			eval: func(r wRow) value.Value { return B((x.eval(r).Kind == value.KindNull) != not) }}
	}
	k := g.kind()
	x, lo, hi := g.scalar(k, d-1), g.scalar(k, d-1), g.scalar(k, d-1)
	g.mark("between")
	return wExpr{sql: g.operand(x, "between", false) + " BETWEEN " + g.operand(lo, "between", false) +
		" AND " + g.operand(hi, "between", true), typ: value.KindBool, form: "between",
		eval: func(r wRow) value.Value {
			v := x.eval(r)
			return wAnd(wCompare(t, ">=", v, lo.eval(r)), wCompare(t, "<=", v, hi.eval(r)))
		}}
}

func TestWhereRandomExpressions(t *testing.T) {
	rng := rand.New(rand.NewSource(34))
	prefix := pattern(256, 11)
	long := []string{
		prefix + "a" + pattern(700, 1),
		prefix + "b" + pattern(1500, 2),
		prefix + "a" + pattern(700, 1) + "z",
		prefix, // exactly 256 bytes: not spilled
	}
	short := []string{"", "a", "ab", "B", "é", "it's", "zz"}
	const total = 1000
	rows := make([]wRow, total)
	for i := range rows {
		r := wRow{id: int64(i*3 + 1)}
		switch {
		case i%7 == 0:
			r.k = N
		case i%53 == 0:
			r.k = I(math.MinInt64)
		case i%59 == 0:
			r.k = I(math.MaxInt64)
		default:
			r.k = I(int64(rng.Intn(11) - 5))
		}
		switch {
		case i%6 == 0:
			r.s = N
		case i%11 == 0:
			r.s = S(long[rng.Intn(len(long))])
		default:
			r.s = S(short[rng.Intn(len(short))])
		}
		r.f = []value.Value{B(true), B(false), N}[rng.Intn(3)]
		rows[i] = r
	}

	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, k INTEGER, s TEXT, f BOOLEAN);")
	lit := func(v value.Value) string {
		switch v.Kind {
		case value.KindNull:
			return "NULL"
		case value.KindInt:
			return fmt.Sprint(v.I)
		case value.KindText:
			return sqlText(v.S)
		}
		return strings.ToUpper(fmt.Sprint(v.B))
	}
	order := rng.Perm(total)
	for start := 0; start < total; start += 100 {
		var lits []string
		for _, i := range order[start : start+100] {
			r := rows[i]
			lits = append(lits, fmt.Sprintf("(%d, %s, %s, %s)", r.id, lit(r.k), lit(r.s), lit(r.f)))
		}
		insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(lits, ", ")+";", 100)
	}

	g := &wGen{
		t:     t,
		rng:   rng,
		ints:  []int64{-5, -2, -1, 0, 1, 2, 3, 5, 4, 7, 301, 1500, 2998, math.MinInt64, math.MaxInt64},
		texts: append(append([]string{prefix + "a" + pattern(699, 1), "b", "aa"}, short...), long...),
		seen:  map[string]int{},
	}
	partial := 0
	for q := 0; q < 300; q++ {
		x := g.boolean(3)
		// rows is in ascending id order, so the matching ids in it are the
		// ORDER BY id answer.
		var want [][]value.Value
		for _, r := range rows {
			if x.eval(r) == B(true) {
				want = append(want, row(I(r.id)))
			}
		}
		if len(want) > 0 && len(want) < total {
			partial++
		}
		sql := "SELECT id FROM t WHERE " + x.sql
		r := selectOK(t, e, sql+";")
		if len(r.Rows) != len(want) || r.Count != len(want) {
			t.Fatalf("query %d: %.300s\ngot %d rows (Count %d), want %d", q, sql, len(r.Rows), r.Count, len(want))
		}
		wantRows(t, r.Rows, want...)
		r = selectOK(t, e, sql+" ORDER BY id;")
		if len(r.Rows) != len(want) {
			t.Fatalf("query %d ORDER BY id: %.300s\ngot %d rows, want %d", q, sql, len(r.Rows), len(want))
		}
		wantOrder(t, r.Rows, want...)
	}
	for _, form := range []string{"and", "or", "op =", "op <>", "op <", "op <=", "op >", "op >=",
		" IS NULL", " IS NOT NULL", "between", "paren", "col id", "col k", "col s", "col f",
		"lit int", "lit text", "lit bool", "null"} {
		if g.seen[form] == 0 {
			t.Errorf("generator never produced %q", form)
		}
	}
	if partial < 60 {
		t.Errorf("only %d of 300 queries match some but not all rows", partial)
	}
}
