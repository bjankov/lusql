package parser_test

import (
	"reflect"
	"strings"
	"testing"

	"lusql/internal/ast"
	"lusql/internal/parser"
	"lusql/internal/value"
)

// Compile-time checks of the Step 28 interface: Plan and Exit are values
// that implement the sealed ast.Statement, with the named fields and types.
var (
	_ ast.Statement = ast.Plan{Select: ast.Select{}}
	_ ast.Statement = ast.Exit{}
)

// ---- helpers ----

// looseEqual is reflect.DeepEqual except that a nil slice equals an empty
// one (the step treats them alike). Interfaces must hold the same dynamic
// type, so a pointer never equals a value.
func looseEqual(a, b reflect.Value) bool {
	if !a.IsValid() || !b.IsValid() {
		return a.IsValid() == b.IsValid()
	}
	if a.Type() != b.Type() {
		return false
	}
	switch a.Kind() {
	case reflect.Interface, reflect.Pointer:
		if a.IsNil() || b.IsNil() {
			return a.IsNil() && b.IsNil()
		}
		return looseEqual(a.Elem(), b.Elem())
	case reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}
		for i := 0; i < a.Len(); i++ {
			if !looseEqual(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	case reflect.Struct:
		for i := 0; i < a.NumField(); i++ {
			if !looseEqual(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	case reflect.String:
		return a.String() == b.String()
	case reflect.Bool:
		return a.Bool() == b.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return a.Int() == b.Int()
	default:
		return a.Equal(b)
	}
}

// stmtEqual compares two statements with looseEqual.
func stmtEqual(got, want ast.Statement) bool {
	return looseEqual(reflect.ValueOf(&got).Elem(), reflect.ValueOf(&want).Elem())
}

// checkStmtResult checks that r succeeded with a Stmt loosely equal to want.
func checkStmtResult(t *testing.T, src string, i int, r parser.Result, want ast.Statement) {
	t.Helper()
	if r.Err != nil {
		t.Errorf("ParseScript(%q)[%d]: want %#v, got error %v", src, i, want, r.Err)
		return
	}
	if !stmtEqual(r.Stmt, want) {
		t.Errorf("ParseScript(%q)[%d]:\n want %T %#v\n  got %T %#v", src, i, want, want, r.Stmt, r.Stmt)
	}
}

// expectMixed runs ParseScript(src) and checks the whole result list. Each
// item is either a want built by perr (an expected ParseError) or an
// ast.Statement (an expected success, compared with looseEqual).
func expectMixed(t *testing.T, src string, items ...any) {
	t.Helper()
	got, ok := parseN(t, src, len(items))
	if !ok {
		return
	}
	for i, it := range items {
		switch w := it.(type) {
		case want:
			checkResult(t, src, i, got[i], w)
		case ast.Statement:
			checkStmtResult(t, src, i, got[i], w)
		default:
			t.Fatalf("expectMixed: bad item %T", it)
		}
	}
}

// selectOf returns the Select that ParseScript gives for src (one
// statement), failing the test otherwise.
func selectOf(t *testing.T, src string) ast.Select {
	t.Helper()
	s, ok := parseOneSelect(t, src)
	if !ok {
		t.Fatalf("selectOf(%q): expected value could not be built", src)
	}
	return s
}

// expectPlanOf checks that ParseScript(src) gives exactly one Result,
// Plan{Select: S}, where S is what ParseScript gives for selectSrc.
func expectPlanOf(t *testing.T, src, selectSrc string) {
	t.Helper()
	expectMixed(t, src, ast.Plan{Select: selectOf(t, selectSrc)})
}

func exitStmt() ast.Statement { return ast.Exit{} }

// ---- Acceptance 1: .plan ----

func TestPlanExampleFromStep(t *testing.T) {
	sel := "SELECT * FROM users WHERE id = 1000;"
	// The expected Select itself, written out, so that a wrong SELECT
	// parse cannot make both sides agree.
	want := ast.Select{Star: true, From: tref("users", ""), Where: eq(col("id"), ilit(1000))}
	if s := selectOf(t, sel); !sameSelect(s, want) {
		t.Fatalf("ParseScript(%q) = %#v, want %#v", sel, s, want)
	}
	expectPlanOf(t, ".plan "+sel, sel)
	expectMixed(t, ".plan "+sel, ast.Plan{Select: want})
}

func TestPlanCaseAndLayoutFromStep(t *testing.T) {
	cases := []struct{ src, sel string }{
		{".PLAN select * from users;", "select * from users;"},
		{".Plan SELECT a FROM t;", "SELECT a FROM t;"},
		{".plan\nSELECT * FROM t;", "SELECT * FROM t;"},
		{"  .plan SELECT * FROM t;", "SELECT * FROM t;"},
	}
	for _, c := range cases {
		expectPlanOf(t, c.src, c.sel)
	}
	expectMixed(t, ".Plan SELECT a FROM t;", ast.Plan{Select: ast.Select{Columns: []ast.ColumnRef{cr("", "a")}, From: tref("t", "")}})
}

func TestPlanCaseAndLayoutMore(t *testing.T) {
	cases := []struct{ src, sel string }{
		{".pLaN SELECT * FROM t;", "SELECT * FROM t;"},
		{".plan SELECT * FROM t ;", "SELECT * FROM t;"},
		{".plan\tSELECT * FROM t;", "SELECT * FROM t;"},
		{".plan -- the plan ;\n SELECT * FROM t;", "SELECT * FROM t;"},
		{".plan\r\nSELECT\r\n*\r\nFROM\r\nt\r\n;", "SELECT * FROM t;"},
		{"\n\n\t.plan SELECT a, B.c FROM Users U JOIN t ON U.a = t.b WHERE a BETWEEN 1 AND 2 OR b IS NOT NULL ORDER BY a DESC, b;",
			"SELECT a, B.c FROM Users U JOIN t ON U.a = t.b WHERE a BETWEEN 1 AND 2 OR b IS NOT NULL ORDER BY a DESC, b;"},
		{".plan SELECT * FROM t WHERE (a = 1 OR b = 'x;y') AND c <> -5;", "SELECT * FROM t WHERE (a = 1 OR b = 'x;y') AND c <> -5;"},
		{".plan SELECT * FROM t WHERE a = '.exit;';", "SELECT * FROM t WHERE a = '.exit;';"},
	}
	for _, c := range cases {
		expectPlanOf(t, c.src, c.sel)
	}
}

func TestPlanBatteryLines162To167(t *testing.T) {
	lines := batteryLines(t)
	for n := 162; n <= 165; n++ {
		line := lines[n-1]
		if !strings.HasPrefix(line, ".plan ") {
			t.Fatalf("battery line %d = %q, want a .plan line", n, line)
		}
		expectPlanOf(t, line, strings.TrimPrefix(line, ".plan"))
	}
	src := batteryRange(t, lines, 166, 167)
	want := ast.Select{
		Columns: []ast.ColumnRef{cr("u", "name"), cr("o", "total")},
		From:    tref("orders", "o"),
		Joins:   []ast.Join{jn("users", "u", eq(qcol("o", "user_id"), qcol("u", "id")))},
	}
	expectMixed(t, src, ast.Plan{Select: want})
	expectPlanOf(t, src, strings.TrimPrefix(src, ".plan"))
}

// ---- Acceptance 2: .exit ----

func TestExitFromStep(t *testing.T) {
	for _, src := range []string{".exit;", ".EXIT;", ".Exit ;", ".exit\n;", ".exit; -- bye"} {
		expectMixed(t, src, exitStmt())
	}
}

func TestExitIsTheValueExit(t *testing.T) {
	got, ok := parseN(t, ".exit;", 1)
	if !ok {
		return
	}
	if got[0].Err != nil || got[0].Stmt != ast.Statement(ast.Exit{}) {
		t.Errorf("ParseScript(\".exit;\") = %s, want Stmt == ast.Exit{}", describe(got[0]))
	}
}

func TestExitMore(t *testing.T) {
	for _, src := range []string{
		".eXiT;",
		".exit\t;",
		".exit -- ;\n;",
		".exit\r\n\r\n;",
		"\n\n   .exit;\n",
		"-- c\n.exit;-- c",
	} {
		expectMixed(t, src, exitStmt())
	}
}

func TestExitDoesNotStopParsingFromStep(t *testing.T) {
	expectMixed(t, "DROP TABLE a; .exit; DROP TABLE b;",
		ast.DropTable{Name: "a"}, exitStmt(), ast.DropTable{Name: "b"})
	expect(t, "-- .exit;\n")
	expectMixed(t, "INSERT INTO t VALUES ('.exit;');",
		ast.Insert{Table: "t", Rows: [][]value.Value{{value.Text(".exit;")}}})
}

func TestExitDoesNotStopParsingMore(t *testing.T) {
	expectMixed(t, ".exit;.exit;", exitStmt(), exitStmt())
	expectMixed(t, ".exit;\nDROP TABLE b;\n.exit;", exitStmt(), ast.DropTable{Name: "b"}, exitStmt())
	expectMixed(t, ".exit; DROP TABLE b c;", exitStmt(), perr(1, 21, "c"))
	expectMixed(t, ".exit; DROP TABLE b", exitStmt(), perr(1, 8, "unterminated"))
	expectMixed(t, ".exit;;", exitStmt(), perr(1, 7))
	expect(t, "DROP TABLE a; -- .exit;\n", drop("a"))
	expectMixed(t, "SELECT * FROM t WHERE a = '.exit;';",
		ast.Select{Star: true, From: tref("t", ""), Where: eq(col("a"), tlit(".exit;"))})
}

// ---- Acceptance 3: unknown names ----

func TestMetaUnknownNameFromStep(t *testing.T) {
	cases := []struct{ src, name string }{
		{".foo;", ".foo"},
		{".planx SELECT * FROM t;", ".planx"},
		{".exit2;", ".exit2"},
		{".quit;", ".quit"},
		{".Plans;", ".Plans"},
		{".select;", ".select"},
		{".foo", ".foo"},
	}
	for _, c := range cases {
		expect(t, c.src, perr(1, 1, c.name))
	}
}

func TestMetaUnknownNameMore(t *testing.T) {
	cases := []struct{ src, name string }{
		{".EXITS;", ".EXITS"},
		{".pla SELECT * FROM t;", ".pla"},
		{".exi;", ".exi"},
		{".p;", ".p"},
		{".e;", ".e"},
		{".plan_ SELECT * FROM t;", ".plan_"},
		{".planSELECT * FROM t;", ".planSELECT"},
		{".exit_;", ".exit_"},
		{".x5;", ".x5"},
		{".FROM;", ".FROM"},
		{".help", ".help"},
		{".quit -- bye\n", ".quit"},
		{".foo SELECT * FROM t WHERE a = 1", ".foo"},
		{".foo 'x", ".foo"},
		{".foo(;", ".foo"},
	}
	for _, c := range cases {
		expect(t, c.src, perr(1, 1, c.name))
	}
	// Positions are script-relative, at the dot.
	expectMixed(t, "DROP TABLE a; .exit2;", drop("a"), perr(1, 15, ".exit2"))
	expectMixed(t, "DROP TABLE a;\n  .foo;\n.exit;", drop("a"), perr(2, 3, ".foo"), exitStmt())
	expectMixed(t, ".foo SELECT * FROM t; .exit;", perr(1, 1, ".foo"), exitStmt())
}

// ---- Acceptance 4: no word adjacent to the dot ----

func TestMetaNoAdjacentWordFromStep(t *testing.T) {
	for _, src := range []string{
		". plan SELECT * FROM t;",
		". exit;",
		".\nexit;",
		".\tplan SELECT * FROM t;",
		".;",
		".5;",
		"..plan;",
		".'exit';",
	} {
		expect(t, src, perr(1, 1, "."))
	}
}

func TestMetaNoAdjacentWordMore(t *testing.T) {
	for _, src := range []string{
		".\n exit;", // next line, but at the column after the dot
		".\r\nexit;",
		". -- c\nexit;",
		".  plan SELECT * FROM t;",
		".*;",
		".(plan);",
		".-5;",
		".=;",
		".é;",
		".\"exit\";",
		".  .exit;",
		". plan", // the name error comes before the unterminated check
		".",
		". -- c\n",
		". 'unterminated",
	} {
		expect(t, src, perr(1, 1, "."))
	}
	expectMixed(t, "DROP TABLE a; . exit;", drop("a"), perr(1, 15, "."))
	expectMixed(t, ". plan SELECT * FROM t; .exit;", perr(1, 1, "."), exitStmt())
	// The word is at the dot's column + 1, but on the next line.
	expectMixed(t, "DROP TABLE a;\n\t.\n\t exit;", drop("a"), perr(2, 2, "."))
}

// ---- Acceptance 5: what follows the name ----

func TestMetaBodyErrorsFromStep(t *testing.T) {
	runTokErrs(t, []tokErr{
		{".plan;", 1, 6, ";"},
		{".plan DROP TABLE t;", 1, 7, "DROP"},
		{".plan INSERT INTO t VALUES (1);", 1, 7, "INSERT"},
		{".plan .plan SELECT * FROM t;", 1, 7, "."},
		{".plan .exit;", 1, 7, "."},
		{".plan (SELECT * FROM t);", 1, 7, "("},
		{".plan SELECT * FROM t WHERE a != 1;", 1, 31, "!"},
		{".plan SELECT * FROM t LEFT JOIN u ON a = b;", 1, 23, "LEFT"},
		{".exit x;", 1, 7, "x"},
		{".exit SELECT * FROM t;", 1, 7, "SELECT"},
		{".exit .exit;", 1, 7, "."},
		{".exit();", 1, 6, "("},
	})
}

func TestMetaBodyErrorsMore(t *testing.T) {
	runTokErrs(t, []tokErr{
		{".plan UPDATE t SET a = 1;", 1, 7, "UPDATE"},
		{".plan DELETE FROM t;", 1, 7, "DELETE"},
		{".plan CREATE TABLE t (a INTEGER);", 1, 7, "CREATE"},
		{".plan ALTER TABLE t ADD COLUMN c INTEGER;", 1, 7, "ALTER"},
		{".plan t;", 1, 7, "t"},
		{".plan 5;", 1, 7, "5"},
		{".plan 'SELECT * FROM t';", 1, 7, "'SELECT * FROM t'"},
		{".plan SELECT * FROM t WHERE;", 1, 28, ";"},
		{".plan SELECT FROM t;", 1, 14, "FROM"},
		{".plan SELECT * FROM t extra junk;", 1, 29, "junk"},
		{".plan SELECT * FROM t ORDER BY a LIMIT 1;", 1, 34, "LIMIT"},
		{".plan\nDELETE FROM t;", 2, 1, "DELETE"},
		{".plan SELECT *\nFROM t\nWHERE a = = 1;", 3, 11, "="},
		{".exit 5;", 1, 7, "5"},
		{".exit ,;", 1, 7, ","},
		{".exit ';';", 1, 7, "';'"},
		{".exit\n x;", 2, 2, "x"},
		{".exit exit;", 1, 7, "exit"},
		{".exit.exit;", 1, 6, "."},
		{".exit!;", 1, 6, "!"},
	})
	// Recovery resumes after the `;` at or after the offending token.
	expectMixed(t, ".plan DROP TABLE t; DROP TABLE u;", perr(1, 7, "DROP"), drop("u"))
	expectMixed(t, ".exit x y z; .exit;", perr(1, 7, "x"), exitStmt())
	expectMixed(t, "DROP TABLE a;\n.plan UPDATE t SET a = 1;", drop("a"), perr(2, 7, "UPDATE"))
	expectMixed(t, ".plan SELECT * FROM t;;", ast.Plan{Select: selectOf(t, "SELECT * FROM t;")}, perr(1, 23))
}

// ---- Acceptance 6: early end of input and alternation ----

func TestMetaUnterminatedFromStep(t *testing.T) {
	for _, src := range []string{
		".exit",
		".plan",
		".plan SELECT * FROM t",
		".plan SELECT * FROM t WHERE a =",
	} {
		expect(t, src, perr(1, 1, "unterminated"))
	}
	expectMixed(t, "DROP TABLE a; .exit", drop("a"), perr(1, 15, "unterminated"))
	expect(t, ".plan SELECT * FROM t WHERE a = 'x; .exit;", perr(1, 33, "unterminated"))
}

func TestMetaUnterminatedMore(t *testing.T) {
	for _, src := range []string{
		".EXIT",
		".exit -- ;\n",
		".exit\n\n",
		".Plan ",
		".plan -- SELECT * FROM t;\n",
		".plan SELECT",
		".plan SELECT *",
		".plan SELECT * FROM",
		".plan SELECT * FROM t JOIN u ON",
		".plan SELECT * FROM t ORDER BY a",
		".plan SELECT * FROM t ORDER BY a DESC,",
		".plan SELECT * FROM t WHERE a BETWEEN 1 AND",
	} {
		expect(t, src, perr(1, 1, "unterminated"))
	}
	expectMixed(t, "DROP TABLE a;\n  .plan SELECT * FROM t", drop("a"), perr(2, 3, "unterminated"))
	expectMixed(t, ".exit;\n.exit", exitStmt(), perr(2, 1, "unterminated"))
	// An earlier error in the statement wins over the unterminated rule.
	expect(t, ".exit x", perr(1, 7, "x"))
	expect(t, ".plan DROP TABLE t", perr(1, 7, "DROP"))
	expect(t, ".exit 'x;", perr(1, 7, "unterminated"))
}

func TestMetaAlternationFromStep(t *testing.T) {
	sel := selectOf(t, "SELECT * FROM t;")
	expectMixed(t, ".plan SELECT * FROM t; .exit; SELECT * FROM t;", ast.Plan{Select: sel}, exitStmt(), sel)
	expectMixed(t, ".foo; .exit;", perr(1, 1, ".foo"), exitStmt())
	expectMixed(t, ".plan DROP TABLE t; .exit;", perr(1, 7, "DROP"), exitStmt())
}

func TestMetaAlternationMore(t *testing.T) {
	sel := selectOf(t, "SELECT * FROM t;")
	expectMixed(t, "SELECT * FROM t;.plan SELECT * FROM t;.exit;", sel, ast.Plan{Select: sel}, exitStmt())
	expectMixed(t, "DROP TABLE a;\n.plan\nSELECT *\nFROM t\n;\n.exit\n;\nDROP TABLE b;",
		drop("a"), ast.Plan{Select: sel}, exitStmt(), drop("b"))
	expectMixed(t, ".plan SELECT * FROM t; . plan SELECT * FROM t; .exit;",
		ast.Plan{Select: sel}, perr(1, 24, "."), exitStmt())
	expectMixed(t, "UPDATE t SET a = 1; .exit; DELETE FROM t;",
		ast.Update{Table: "t", Set: asns(asn("a", value.Int(1)))}, exitStmt(), ast.Delete{Table: "t"})
	expectMixed(t, "CREATE TABLE t (a INTEGER);\n.exit;\nCREATE INDEX i ON t(a) USING HASH;\nALTER TABLE t ADD COLUMN b TEXT;",
		ast.CreateTable{Name: "t", Columns: cdefs(cdef("a", "integer"))}, exitStmt(),
		ast.CreateIndex{Name: "i", Table: "t", Column: "a", Method: ast.IndexHash},
		ast.AddColumn{Table: "t", Column: cdef("b", "text")})
}
