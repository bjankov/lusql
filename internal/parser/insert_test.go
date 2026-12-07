package parser_test

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"lusql/internal/ast"
	"lusql/internal/parser"
	"lusql/internal/value"
)

// Compile-time check of the Step 24 interface: Insert is a value that
// implements the sealed ast.Statement, with the named fields and types.
var _ ast.Statement = ast.Insert{
	Table:   "",
	Columns: []string{},
	Rows:    [][]value.Value{{value.Null()}},
}

// ---- helpers ----

// asInsert checks that r is a successful Result holding an ast.Insert value.
func asInsert(t *testing.T, src string, i int, r parser.Result) (ast.Insert, bool) {
	t.Helper()
	if r.Err != nil {
		t.Errorf("ParseScript(%q)[%d]: want an Insert, got error %v", src, i, r.Err)
		return ast.Insert{}, false
	}
	s, ok := r.Stmt.(ast.Insert)
	if !ok {
		t.Errorf("ParseScript(%q)[%d]: want Stmt of type ast.Insert, got %T (%#v)", src, i, r.Stmt, r.Stmt)
		return ast.Insert{}, false
	}
	return s, true
}

// parseOneInsert runs ParseScript(src), which must give exactly one
// successful Insert.
func parseOneInsert(t *testing.T, src string) (ast.Insert, bool) {
	t.Helper()
	got := parser.ParseScript(src)
	if len(got) != 1 {
		var b strings.Builder
		for _, r := range got {
			b.WriteString("\n  " + describe(r))
		}
		t.Errorf("ParseScript(%q): want 1 result, got %d:%s", src, len(got), b.String())
		return ast.Insert{}, false
	}
	return asInsert(t, src, 0, got[0])
}

// sameInsert compares two Inserts. Columns of len 0 match whether nil or
// empty (the step's notes only fix the length). Values are compared with ==,
// so a stray field (e.g. S set on an INTEGER) is a mismatch.
func sameInsert(got, want ast.Insert) bool {
	if got.Table != want.Table || len(got.Columns) != len(want.Columns) || len(got.Rows) != len(want.Rows) {
		return false
	}
	for i := range want.Columns {
		if got.Columns[i] != want.Columns[i] {
			return false
		}
	}
	for i := range want.Rows {
		if len(got.Rows[i]) != len(want.Rows[i]) {
			return false
		}
		for j := range want.Rows[i] {
			if got.Rows[i][j] != want.Rows[i][j] {
				return false
			}
		}
	}
	return true
}

func expectInsert(t *testing.T, src string, want ast.Insert) {
	t.Helper()
	s, ok := parseOneInsert(t, src)
	if !ok {
		return
	}
	if !sameInsert(s, want) {
		t.Errorf("ParseScript(%q):\n want %#v\n  got %#v", src, want, s)
	}
}

func checkInsertResult(t *testing.T, src string, i int, r parser.Result, want ast.Insert) {
	t.Helper()
	s, ok := asInsert(t, src, i, r)
	if ok && !sameInsert(s, want) {
		t.Errorf("ParseScript(%q)[%d]:\n want %#v\n  got %#v", src, i, want, s)
	}
}

func row(vs ...value.Value) []value.Value { return vs }

var (
	vi = value.Int
	vt = value.Text
	vb = value.Bool
	vn = value.Null
)

// ---- Acceptance 1: INSERT without a column list ----

func TestInsertExample(t *testing.T) {
	src := "INSERT INTO users VALUES (1,'Ada',30,10),(2,'Ben',NULL,10);"
	expectInsert(t, src, ast.Insert{
		Table: "users",
		Rows: [][]value.Value{
			row(vi(1), vt("Ada"), vi(30), vi(10)),
			row(vi(2), vt("Ben"), vn(), vi(10)),
		},
	})
	if s, ok := parseOneInsert(t, src); ok && len(s.Columns) != 0 {
		t.Errorf("%q: want Columns of len 0, got %#v", src, s.Columns)
	}
}

func TestInsertWithoutColumnListVariants(t *testing.T) {
	// Single row, single value.
	expectInsert(t, "INSERT INTO t VALUES (1);", ast.Insert{Table: "t", Rows: [][]value.Value{row(vi(1))}})
	// Keywords are case-insensitive; the table name is folded to lowercase.
	expectInsert(t, "insert Into USERS values ('Ada');", ast.Insert{Table: "users", Rows: [][]value.Value{row(vt("Ada"))}})
	// No whitespace needed around punctuation.
	expectInsert(t, "INSERT INTO t VALUES(1,2),(3,4);", ast.Insert{Table: "t", Rows: [][]value.Value{row(vi(1), vi(2)), row(vi(3), vi(4))}})
	// Spans lines, with comments between tokens.
	expectInsert(t, "INSERT\nINTO -- c ; not the end\n t\nVALUES\n (1,\n 'x')\n,\n(2, 'y')\n;", ast.Insert{
		Table: "t", Rows: [][]value.Value{row(vi(1), vt("x")), row(vi(2), vt("y"))},
	})
	// Non-reserved names (GRAMMAR §1: only keywords are reserved).
	expectInsert(t, "INSERT INTO plan VALUES (1);", ast.Insert{Table: "plan", Rows: [][]value.Value{row(vi(1))}})
	expectInsert(t, "INSERT INTO T_1 VALUES (1);", ast.Insert{Table: "t_1", Rows: [][]value.Value{row(vi(1))}})
	// Text values keep their case: only names are folded.
	expectInsert(t, "INSERT INTO t VALUES ('MiXeD');", ast.Insert{Table: "t", Rows: [][]value.Value{row(vt("MiXeD"))}})
	// Without a column list, Columns has len 0 in every form.
	for _, src := range []string{"INSERT INTO t VALUES (1);", "INSERT INTO t VALUES (1),(2);"} {
		if s, ok := parseOneInsert(t, src); ok && len(s.Columns) != 0 {
			t.Errorf("%q: want Columns of len 0, got %#v", src, s.Columns)
		}
	}
}

// ---- Acceptance 2: INSERT with a column list ----

func TestInsertColumnListExample(t *testing.T) {
	expectInsert(t, "INSERT INTO Users (ID, Name) VALUES (5,'Eve');", ast.Insert{
		Table: "users", Columns: []string{"id", "name"}, Rows: [][]value.Value{row(vi(5), vt("Eve"))},
	})
}

func TestInsertColumnListVariants(t *testing.T) {
	expectInsert(t, "INSERT INTO t (a) VALUES (1);", ast.Insert{
		Table: "t", Columns: []string{"a"}, Rows: [][]value.Value{row(vi(1))},
	})
	// Column order is source order, not sorted.
	expectInsert(t, "INSERT INTO t (C,b,A) VALUES (1,2,3),(4,5,6);", ast.Insert{
		Table: "t", Columns: []string{"c", "b", "a"}, Rows: [][]value.Value{row(vi(1), vi(2), vi(3)), row(vi(4), vi(5), vi(6))},
	})
	expectInsert(t, "insert into t(x_1,_y)values(TRUE,'z');", ast.Insert{
		Table: "t", Columns: []string{"x_1", "_y"}, Rows: [][]value.Value{row(vb(true), vt("z"))},
	})
	expectInsert(t, "INSERT INTO t\n(\n a -- first\n ,\n b\n)\nVALUES (1, 2);", ast.Insert{
		Table: "t", Columns: []string{"a", "b"}, Rows: [][]value.Value{row(vi(1), vi(2))},
	})
}

// ---- Acceptance 3: literal values ----

func TestInsertLiteralValues(t *testing.T) {
	src := "INSERT INTO t VALUES (TRUE, false, NULL, -5, 9223372036854775807, -9223372036854775808, 'L''Aquila', '');"
	expectInsert(t, src, ast.Insert{Table: "t", Rows: [][]value.Value{row(
		vb(true), vb(false), vn(), vi(-5), vi(math.MaxInt64), vi(math.MinInt64), vt("L'Aquila"), vt(""),
	)}})
}

// Values must be exactly the constructors' results: no stray fields.
func TestInsertLiteralValuesHaveNoStrayFields(t *testing.T) {
	cases := []struct {
		lit  string
		want value.Value
	}{
		{"0", value.Value{Kind: value.KindInt, I: 0}},
		{"5", value.Value{Kind: value.KindInt, I: 5}},
		{"-1", value.Value{Kind: value.KindInt, I: -1}},
		{"007", value.Value{Kind: value.KindInt, I: 7}},
		{"'5'", value.Value{Kind: value.KindText, S: "5"}},
		{"'TRUE'", value.Value{Kind: value.KindText, S: "TRUE"}},
		{"'NULL'", value.Value{Kind: value.KindText, S: "NULL"}},
		{"''''", value.Value{Kind: value.KindText, S: "'"}},
		{"'a''''b'", value.Value{Kind: value.KindText, S: "a''b"}},
		{"True", value.Value{Kind: value.KindBool, B: true}},
		{"FALSE", value.Value{Kind: value.KindBool}},
		{"null", value.Value{}},
		{"Null", value.Value{Kind: value.KindNull}},
	}
	for _, c := range cases {
		src := "INSERT INTO t VALUES (" + c.lit + ");"
		expectInsert(t, src, ast.Insert{Table: "t", Rows: [][]value.Value{row(c.want)}})
	}
}

// Strings keep spaces, tabs and non-ASCII bytes exactly.
func TestInsertStringRawBytes(t *testing.T) {
	expectInsert(t, "INSERT INTO t VALUES ('  a\tb ', 'é😀', '-- x');", ast.Insert{
		Table: "t", Rows: [][]value.Value{row(vt("  a\tb "), vt("é😀"), vt("-- x"))},
	})
}

func TestInsertIntegerOverflow(t *testing.T) {
	// Just past each end of the int64 range (GRAMMAR §1), and the next
	// statement still parses.
	src := "INSERT INTO t VALUES (9223372036854775808); INSERT INTO t VALUES (1);"
	got := parser.ParseScript(src)
	if len(got) != 2 {
		t.Fatalf("ParseScript(%q): want 2 results, got %d", src, len(got))
	}
	checkResult(t, src, 0, got[0], perr(1, 23))
	checkInsertResult(t, src, 1, got[1], ast.Insert{Table: "t", Rows: [][]value.Value{row(vi(1))}})

	src = "INSERT INTO t VALUES (1, -9223372036854775809);\nINSERT INTO u VALUES (2);"
	got = parser.ParseScript(src)
	if len(got) != 2 {
		t.Fatalf("ParseScript(%q): want 2 results, got %d", src, len(got))
	}
	checkResult(t, src, 0, got[0], perr(1, 26))
	checkInsertResult(t, src, 1, got[1], ast.Insert{Table: "u", Rows: [][]value.Value{row(vi(2))}})

	// Overflow in a later row, on a later line.
	expect(t, "INSERT INTO t VALUES (1),\n  (99999999999999999999);", perr(2, 4))
	// Overflow in the second row; the remaining rows are not taken.
	src = "INSERT INTO t VALUES (1), (9223372036854775808), (2); DROP TABLE x;"
	expect(t, src, perr(1, 28), drop("x"))
}

// ---- Acceptance 4: counts and names are not checked here ----

func TestInsertCountsAndNamesNotChecked(t *testing.T) {
	expectInsert(t, "INSERT INTO t (a, a) VALUES (1), (1, 2, 3);", ast.Insert{
		Table: "t", Columns: []string{"a", "a"}, Rows: [][]value.Value{row(vi(1)), row(vi(1), vi(2), vi(3))},
	})
	// More values than columns, and mixed types in one column.
	expectInsert(t, "INSERT INTO t (a) VALUES (1, 'x'), ('y'), (TRUE);", ast.Insert{
		Table: "t", Columns: []string{"a"}, Rows: [][]value.Value{row(vi(1), vt("x")), row(vt("y")), row(vb(true))},
	})
	// Names differing only by case are the same folded name.
	expectInsert(t, "INSERT INTO t (A, a) VALUES (1, 2);", ast.Insert{
		Table: "t", Columns: []string{"a", "a"}, Rows: [][]value.Value{row(vi(1), vi(2))},
	})
}

func TestInsertBatteryWrongCountAndType(t *testing.T) {
	lines := batteryLines(t)
	expectInsert(t, batteryRange(t, lines, 219, 219), ast.Insert{
		Table: "users", Rows: [][]value.Value{row(vi(9), vt("Ivy"))},
	})
	expectInsert(t, batteryRange(t, lines, 220, 220), ast.Insert{
		Table: "users", Rows: [][]value.Value{row(vt("x"), vt("Ivy"), vi(20), vi(10))},
	})
}

// ---- Acceptance 5: a value that isn't a literal ----

func TestInsertNonLiteralValues(t *testing.T) {
	runErrCases(t, []errCase{
		{"INSERT INTO t VALUES (a);", 1, 23},
		{"INSERT INTO t VALUES (u.a);", 1, 23},
		{"INSERT INTO t VALUES ((1));", 1, 23},
		{"INSERT INTO t VALUES (1 = 1);", 1, 25},
		{"INSERT INTO t VALUES (- 1);", 1, 23},
		{"INSERT INTO t VALUES (1 + 2);", 1, 25},
		{"INSERT INTO t VALUES (DEFAULT);", 1, 23},
	})
}

func TestInsertNonLiteralValuesMore(t *testing.T) {
	runErrCases(t, []errCase{
		// Non-literal in a later position or a later row.
		{"INSERT INTO t VALUES (1, a);", 1, 26},
		{"INSERT INTO t VALUES (1), (2, b);", 1, 31},
		{"INSERT INTO t VALUES (1)\n, (x);", 2, 4},
		// Expressions that ParseExpr accepts are still not literals here.
		{"INSERT INTO t VALUES (1 IS NULL);", 1, 25},
		{"INSERT INTO t VALUES (1 BETWEEN 0 AND 2);", 1, 25},
		{"INSERT INTO t VALUES (TRUE AND FALSE);", 1, 28},
		{"INSERT INTO t VALUES (TRUE OR FALSE);", 1, 28},
		{"INSERT INTO t VALUES ('a' 'b');", 1, 27},
		{"INSERT INTO t VALUES (NOT TRUE);", 1, 23},
		{"INSERT INTO t VALUES (*);", 1, 23},
		{"INSERT INTO t VALUES (1 * 2);", 1, 25},
		{"INSERT INTO t VALUES (SELECT);", 1, 23},
		{"INSERT INTO t VALUES (\"x\");", 1, 23},
	})
}

// ---- Acceptance 6: wrong INSERT shape ----

func TestInsertShapeErrors(t *testing.T) {
	runErrCases(t, []errCase{
		{"INSERT INTO t VALUES ();", 1, 23},
		{"INSERT INTO t () VALUES (1);", 1, 16},
		{"INSERT INTO t VALUES;", 1, 21},
		{"INSERT INTO t VALUES (1),;", 1, 26},
		{"INSERT INTO t VALUES (1,);", 1, 25},
		{"INSERT INTO t VALUES (1) (2);", 1, 26},
		{"INSERT INTO t VALUES 1;", 1, 22},
		{"INSERT INTO t VALUES (1;", 1, 24},
		{"INSERT INTO t (a,) VALUES (1);", 1, 18},
		{"INSERT INTO t (a b) VALUES (1);", 1, 18},
	})
}

func TestInsertShapeErrorsMore(t *testing.T) {
	runErrCases(t, []errCase{
		{"INSERT;", 1, 7},
		{"INSERT INTO;", 1, 12},
		{"INSERT INTO t;", 1, 14},
		{"INSERT INTO t (a) (1);", 1, 19},
		{"INSERT INTO t (a VALUES (1);", 1, 18},
		{"INSERT INTO t a VALUES (1);", 1, 15},
		{"INSERT INTO t (a), (b) VALUES (1);", 1, 18},
		{"INSERT INTO t ((a)) VALUES (1);", 1, 16},
		{"INSERT INTO t (1) VALUES (1);", 1, 16},
		{"INSERT INTO t ('a') VALUES (1);", 1, 16},
		{"INSERT INTO t VALUES (1) VALUES (2);", 1, 26},
		{"INSERT INTO t VALUES (1)), (2);", 1, 25},
		{"INSERT INTO t VALUES ,(1);", 1, 22},
		{"INSERT INTO t VALUES (,1);", 1, 23},
		{"INSERT INTO t VALUES (1,,2);", 1, 25},
		{"INSERT INTO t VALUES (1 2);", 1, 25},
		{"INSERT INTO t VALUES (1),(2),;", 1, 30},
		{"INSERT INTO t VALUES (1) WHERE a = 1;", 1, 26},
		{"INSERT INTO t.a VALUES (1);", 1, 14},
		{"INSERT INTO t VALUES (1)\n(2);", 2, 1},
	})
}

// A statement cut off by EOF is "unterminated" at its first token (the
// statement rule from Step 21).
func TestInsertUnterminatedStatement(t *testing.T) {
	expect(t, "INSERT INTO t VALUES (1)", perr(1, 1, "unterminated"))
	expect(t, "DROP TABLE a;\n  INSERT INTO t VALUES (1), (2", drop("a"), perr(2, 3, "unterminated"))
}

// ---- Acceptance 7: forms outside the grammar ----

func TestInsertOutsideGrammar(t *testing.T) {
	runErrCases(t, []errCase{
		{"INSERT INTO t SELECT * FROM u;", 1, 15},
		{"INSERT t VALUES (1);", 1, 8},
		{"INSERT INTO t DEFAULT VALUES;", 1, 15},
		{"INSERT INTO t (t.a) VALUES (1);", 1, 17},
		{"INSERT INTO select VALUES (1);", 1, 13},
		{"INSERT INTO t VALUES (1) RETURNING a;", 1, 26},
	})
}

func TestInsertOutsideGrammarMore(t *testing.T) {
	runErrCases(t, []errCase{
		{"INSERT INTO t (a) SELECT a FROM u;", 1, 19},
		{"INSERT INTO t VALUE (1);", 1, 15},
		{"INSERT INTO VALUES (1);", 1, 13},
		{"INSERT INTO t VALUES (1) ON CONFLICT DO NOTHING;", 1, 26},
		{"INSERT OR REPLACE INTO t VALUES (1);", 1, 8},
		{"INSERT INTO 'x' VALUES (1);", 1, 13},
		{"INSERT INTO t AS x VALUES (1);", 1, 15},
	})
}

// The error message quotes the offending token's text (Step 21's message
// rule), so the user sees which word was rejected.
func TestInsertErrorMessageNamesToken(t *testing.T) {
	expect(t, "INSERT INTO t VALUES (1) RETURNING a;", perr(1, 26, "RETURNING"))
	expect(t, "INSERT INTO t SELECT * FROM u;", perr(1, 15, "SELECT"))
	expect(t, "INSERT INTO t VALUES (DEFAULT);", perr(1, 23, "DEFAULT"))
}

// ---- Recovery after an INSERT error ----

func TestInsertRecovery(t *testing.T) {
	src := "INSERT INTO t VALUES (a); INSERT INTO t VALUES (1); INSERT t VALUES (2); DROP TABLE z;"
	got := parser.ParseScript(src)
	if len(got) != 4 {
		t.Fatalf("ParseScript(%q): want 4 results, got %d", src, len(got))
	}
	checkResult(t, src, 0, got[0], perr(1, 23, "a"))
	checkInsertResult(t, src, 1, got[1], ast.Insert{Table: "t", Rows: [][]value.Value{row(vi(1))}})
	checkResult(t, src, 2, got[2], perr(1, 60, "t"))
	checkResult(t, src, 3, got[3], drop("z"))

	// A ';' inside a string after the error does not end the statement.
	expect(t, "INSERT INTO t VALUES (a, 'x;y'); DROP TABLE c;", perr(1, 23, "a"), drop("c"))
	// INSERT mixed with SELECT and DROP keeps source order.
	src = "SELECT * FROM a; INSERT INTO b VALUES (1); DROP TABLE c;"
	got = parser.ParseScript(src)
	if len(got) != 3 {
		t.Fatalf("ParseScript(%q): want 3 results, got %d", src, len(got))
	}
	asSelect(t, src, 0, got[0])
	checkInsertResult(t, src, 1, got[1], ast.Insert{Table: "b", Rows: [][]value.Value{row(vi(1))}})
	checkResult(t, src, 2, got[2], drop("c"))
}

// ---- Acceptance 8: large INSERTs ----

func TestInsertThousandRows(t *testing.T) {
	var b strings.Builder
	b.WriteString("INSERT INTO t VALUES ")
	want := ast.Insert{Table: "t"}
	for i := 0; i < 1000; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "(%d,'r%d',%v)", i, i, i%2 == 0)
		want.Rows = append(want.Rows, row(vi(int64(i)), vt(fmt.Sprintf("r%d", i)), vb(i%2 == 0)))
	}
	b.WriteString(";")
	expectInsert(t, b.String(), want)
}

func TestInsertThousandValueRow(t *testing.T) {
	var b strings.Builder
	b.WriteString("INSERT INTO t VALUES (")
	var r []value.Value
	for i := 0; i < 1000; i++ {
		if i > 0 {
			b.WriteString(", ")
		}
		if i%3 == 0 {
			fmt.Fprintf(&b, "'v%d'", i)
			r = append(r, vt(fmt.Sprintf("v%d", i)))
		} else {
			fmt.Fprintf(&b, "%d", 1000-i)
			r = append(r, vi(int64(1000-i)))
		}
	}
	b.WriteString(");")
	expectInsert(t, b.String(), ast.Insert{Table: "t", Rows: [][]value.Value{r}})

	// The same with a 1000-name column list.
	b.Reset()
	b.WriteString("INSERT INTO t (")
	cols := make([]string, 1000)
	for i := range cols {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "C%d", i)
		cols[i] = fmt.Sprintf("c%d", i)
	}
	b.WriteString(") VALUES (1);")
	expectInsert(t, b.String(), ast.Insert{Table: "t", Columns: cols, Rows: [][]value.Value{row(vi(1))}})
}

// ---- Acceptance 9: ';' and '--' inside strings ----

func TestInsertStringsHoldSemicolonAndComment(t *testing.T) {
	expectInsert(t, "INSERT INTO t VALUES ('a;b',\n'c -- d');", ast.Insert{
		Table: "t", Rows: [][]value.Value{row(vt("a;b"), vt("c -- d"))},
	})
	// A string spanning lines keeps the newline.
	expectInsert(t, "INSERT INTO t VALUES ('x\n;y');", ast.Insert{
		Table: "t", Rows: [][]value.Value{row(vt("x\n;y"))},
	})
}

// ---- Acceptance 10: unterminated string ----

func TestInsertUnterminatedString(t *testing.T) {
	expect(t, "INSERT INTO t VALUES ('x); DROP TABLE t;", perr(1, 23, "unterminated"))
	expect(t, "INSERT INTO t VALUES (1),\n ('ab''c);", perr(2, 3, "unterminated"))
	expect(t, "DROP TABLE a; INSERT INTO t (a) VALUES (1, 'x", drop("a"), perr(1, 44, "unterminated"))
}

// ---- Acceptance 11: the battery's INSERTs ----

func TestInsertBatteryLines(t *testing.T) {
	lines := batteryLines(t)
	for _, n := range []int{42, 43, 44, 54, 57, 58, 175, 180, 182, 195, 197, 219, 220} {
		src := batteryRange(t, lines, n, n)
		got := parser.ParseScript(src)
		if len(got) != 1 {
			t.Errorf("battery line %d %q: want 1 result, got %d", n, src, len(got))
			continue
		}
		asInsert(t, src, 0, got[0])
	}
	expectInsert(t, batteryRange(t, lines, 42, 42), ast.Insert{Table: "users", Rows: [][]value.Value{
		row(vi(1), vt("Ada"), vi(30), vi(10)),
		row(vi(2), vt("Ben"), vn(), vi(10)),
		row(vi(3), vt("Cy"), vi(40), vi(20)),
		row(vi(1000), vt("Zoe"), vi(30), vn()),
	}})
	expectInsert(t, batteryRange(t, lines, 57, 57), ast.Insert{Table: "t", Rows: [][]value.Value{row(vi(2), vt("y"), vb(true))}})
	expectInsert(t, batteryRange(t, lines, 58, 58), ast.Insert{Table: "t", Rows: [][]value.Value{row(vi(3), vt("z"), vb(false))}})
	expectInsert(t, batteryRange(t, lines, 182, 182), ast.Insert{
		Table: "users", Columns: []string{"id", "name"}, Rows: [][]value.Value{row(vi(5), vt("Eve"))},
	})
	expectInsert(t, batteryRange(t, lines, 197, 197), ast.Insert{Table: "cities", Rows: [][]value.Value{row(vi(40), vt("L'Aquila"))}})

	// Lines 42-44 together give three Inserts in source order.
	src := batteryRange(t, lines, 42, 44)
	got := parser.ParseScript(src)
	if len(got) != 3 {
		t.Fatalf("battery 42-44: want 3 results, got %d", len(got))
	}
	for i, table := range []string{"users", "cities", "orders"} {
		if s, ok := asInsert(t, src, i, got[i]); ok && s.Table != table {
			t.Errorf("battery 42-44[%d]: want Table %q, got %q", i, table, s.Table)
		}
	}
}
