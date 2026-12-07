package parser_test

import (
	"fmt"
	"strings"
	"testing"

	"lusql/internal/ast"
	"lusql/internal/parser"
)

// Compile-time checks of the Step 26 interface: CreateTable and AddColumn are
// values that implement the sealed ast.Statement, and both use ColumnDef.
var (
	_ ast.Statement = ast.CreateTable{Name: "", Columns: []ast.ColumnDef{{Name: "", Type: ""}}}
	_ ast.Statement = ast.AddColumn{Table: "", Column: ast.ColumnDef{Name: "", Type: ""}}
)

// ---- helpers ----

func cdef(name, typ string) ast.ColumnDef { return ast.ColumnDef{Name: name, Type: typ} }

func cdefs(cs ...ast.ColumnDef) []ast.ColumnDef { return cs }

func sameCreate(got, want ast.CreateTable) bool {
	if got.Name != want.Name || len(got.Columns) != len(want.Columns) {
		return false
	}
	for i := range want.Columns {
		if got.Columns[i] != want.Columns[i] {
			return false
		}
	}
	return true
}

// asCreate checks that r is a successful Result holding an ast.CreateTable value.
func asCreate(t *testing.T, src string, i int, r parser.Result) (ast.CreateTable, bool) {
	t.Helper()
	if r.Err != nil {
		t.Errorf("ParseScript(%q)[%d]: want a CreateTable, got error %v", src, i, r.Err)
		return ast.CreateTable{}, false
	}
	s, ok := r.Stmt.(ast.CreateTable)
	if !ok {
		t.Errorf("ParseScript(%q)[%d]: want Stmt of type ast.CreateTable, got %T (%#v)", src, i, r.Stmt, r.Stmt)
		return ast.CreateTable{}, false
	}
	return s, true
}

func checkCreateResult(t *testing.T, src string, i int, r parser.Result, want ast.CreateTable) {
	t.Helper()
	s, ok := asCreate(t, src, i, r)
	if ok && !sameCreate(s, want) {
		t.Errorf("ParseScript(%q)[%d]:\n want %#v\n  got %#v", src, i, want, s)
	}
}

// expectCreate checks that ParseScript(src) gives exactly one CreateTable
// equal to want.
func expectCreate(t *testing.T, src string, want ast.CreateTable) {
	t.Helper()
	if got, ok := parseN(t, src, 1); ok {
		checkCreateResult(t, src, 0, got[0], want)
	}
}

// ---- column_def cases shared with the ALTER TABLE tests ----

// The prefixes a column_def text is put after. ALTER's is 9 characters
// longer, so an error inside the def moves 9 columns right.
const (
	createPrefix = "CREATE TABLE t ("
	alterPrefix  = "ALTER TABLE t ADD COLUMN "
)

// goodDef is a column_def text and the ColumnDef it gives.
type goodDef struct {
	def  string
	want ast.ColumnDef
}

var goodDefs = []goodDef{
	// Acceptance 1.
	{"id INTEGER", cdef("id", "integer")},
	{"name TEXT", cdef("name", "text")},
	{"A BIGINT", cdef("a", "bigint")},
	{"B VarChar(255)", cdef("b", "varchar")},
	{"C boolean", cdef("c", "boolean")},
	{"D Text", cdef("d", "text")},
	// Acceptance 2: non-reserved identifiers as types, kept as written (folded).
	{"a FOO", cdef("a", "foo")},
	{"b Int", cdef("b", "int")},
	{"c date", cdef("c", "date")},
	{"int INT", cdef("int", "int")},
	{"Col_1 MyType_2", cdef("col_1", "mytype_2")},
	{"_ x", cdef("_", "x")},
	{"plan exit", cdef("plan", "exit")},
	{"date date", cdef("date", "date")},
	{"a float", cdef("a", "float")},
	{"a DOUBLE", cdef("a", "double")},
	{"a varchar2", cdef("a", "varchar2")},
	{"a integer", cdef("a", "integer")},
	{"a InTeGeR", cdef("a", "integer")},
	{"a BOOLEAN", cdef("a", "boolean")},
	{"a VARCHAR", cdef("a", "varchar")},
	{"a bigint", cdef("a", "bigint")},
	// Acceptance 3: valid VARCHAR lengths are dropped.
	{"a VARCHAR(0)", cdef("a", "varchar")},
	{"a VARCHAR(007)", cdef("a", "varchar")},
	{"a VARCHAR (10)", cdef("a", "varchar")},
	{"a varchar( 10 )", cdef("a", "varchar")},
	{"a VARCHAR(9223372036854775807)", cdef("a", "varchar")},
	{"a VARCHAR(1)", cdef("a", "varchar")},
	{"a VARCHAR(00)", cdef("a", "varchar")},
	{"a VARCHAR(9223372036854775806)", cdef("a", "varchar")},
	{"a VARCHAR(0009223372036854775807)", cdef("a", "varchar")},
	{"a VARCHAR\n(\n10\n)", cdef("a", "varchar")},
	{"a VARCHAR -- c\n( -- d\n10 -- e\n)", cdef("a", "varchar")},
	{"C VarChar(10)", cdef("c", "varchar")},
}

// badDef is a column_def text that fails, with the column of the error in
// createPrefix+def+");" and the text Msg must contain. If the error column
// is past the def, the offending token is the one after it: ")" in CREATE
// and ";" in ALTER.
type badDef struct {
	def string
	col int
	tok string
}

var badDefs = []badDef{
	// Acceptance 4: invalid VARCHAR lengths.
	{"a VARCHAR(-1)", 27, "-1"},
	{"a VARCHAR(-0)", 27, "-0"},
	{"a VARCHAR(9223372036854775808)", 27, "9223372036854775808"},
	{"a VARCHAR()", 27, ")"},
	{"a VARCHAR(a)", 27, "a"},
	{"a VARCHAR('5')", 27, "5"},
	{"a VARCHAR(5, 2)", 28, ","},
	{"a VARCHAR(5)(5)", 29, "("},
	// More invalid lengths.
	{"a VARCHAR(-9223372036854775808)", 27, "-9223372036854775808"},
	{"a VARCHAR(-5)", 27, "-5"},
	{"a VARCHAR(18446744073709551616)", 27, "18446744073709551616"},
	{"a VARCHAR(99999999999999999999)", 27, "99999999999999999999"},
	{"a VARCHAR(- 1)", 27, "-"},
	{"a VARCHAR(1.5)", 28, "."},
	{"a VARCHAR(5abc)", 28, "abc"},
	{"a VARCHAR(5 5)", 29, "5"},
	{"a VARCHAR(TRUE)", 27, "TRUE"},
	{"a VARCHAR(NULL)", 27, "NULL"},
	{"a VARCHAR((5))", 27, "("},
	{"a VARCHAR(*)", 27, "*"},
	{"a VARCHAR(max)", 27, "max"},
	{"a VARCHAR 10", 27, "10"},
	{"a VARCHAR(10)[]", 30, "["},
	{"a VARCHAR(10) NOT NULL", 31, "NOT"},
	// Acceptance 5: a length after any other type, at its "(".
	{"a INTEGER(5)", 26, "("},
	{"a BIGINT(5)", 25, "("},
	{"a TEXT(5)", 23, "("},
	{"a FOO(5)", 22, "("},
	{"a BOOLEAN(1)", 26, "("},
	{"a int(11)", 22, "("},
	{"a varchar2(10)", 27, "("},
	{"a TEXT ()", 24, "("},
	// Acceptance 6: not a type, or more than one word.
	{"a NULL", 19, "NULL"},
	{"a SELECT", 19, "SELECT"},
	{"a 'x'", 19, "x"},
	{"a t.b", 20, "."},
	{"a DOUBLE PRECISION", 26, "PRECISION"},
	{"a INTEGER[]", 26, "["},
	{"a KEY", 19, "KEY"},
	{"a INDEX", 19, "INDEX"},
	{"a HASH", 19, "HASH"},
	{"a btree", 19, "btree"},
	{"a TABLE", 19, "TABLE"},
	{"a COLUMN", 19, "COLUMN"},
	{"a TRUE", 19, "TRUE"},
	{"a DEFAULT", 19, "DEFAULT"},
	{"a PRIMARY", 19, "PRIMARY"},
	{"a NOT", 19, "NOT"},
	{"a 5", 19, "5"},
	{"a -5", 19, "-5"},
	{"a *", 19, "*"},
	{"a =", 19, "="},
	{"a !", 19, "!"},
	{"a FOO BAR", 23, "BAR"},
	{"a INTEGER INTEGER", 27, "INTEGER"},
	{"a TEXT COLLATE x", 24, "COLLATE"},
	{"a VARCHAR VARYING", 27, "VARYING"},
	// Acceptance 7: column constraints (GRAMMAR §5).
	{"a INTEGER PRIMARY KEY", 27, "PRIMARY"},
	{"a INTEGER NOT NULL", 27, "NOT"},
	{"a INTEGER NULL", 27, "NULL"},
	{"a INTEGER UNIQUE", 27, "UNIQUE"},
	{"a INTEGER DEFAULT 0", 27, "DEFAULT"},
	{"a INTEGER CHECK (a > 0)", 27, "CHECK"},
	{"a INTEGER REFERENCES u(id)", 27, "REFERENCES"},
	{"a FOO NOT NULL", 23, "NOT"},
	// Acceptance 8: a missing type, a reserved or non-identifier column name.
	{"a", 18, ")"},
	{"text TEXT", 17, "text"},
	{"select INTEGER", 17, "select"},
	{"integer INTEGER", 17, "integer"},
	{"Key TEXT", 17, "Key"},
	{"'a' INTEGER", 17, "a"},
	{"5 INTEGER", 17, "5"},
	{"t.a INTEGER", 18, "."},
	{"INTEGER", 17, "INTEGER"},
	{"a INTEGER b TEXT", 27, "b"},
}

// ---- Acceptance 1: examples ----

func TestCreateTableExamples(t *testing.T) {
	lines := batteryLines(t)
	expectCreate(t, batteryRange(t, lines, 39, 39), ast.CreateTable{
		Name: "users",
		Columns: cdefs(cdef("id", "integer"), cdef("name", "text"),
			cdef("age", "integer"), cdef("city_id", "integer")),
	})
	expectCreate(t, "CREATE TABLE T (A BIGINT, B VarChar(255), C boolean, D Text);", ast.CreateTable{
		Name: "t",
		Columns: cdefs(cdef("a", "bigint"), cdef("b", "varchar"),
			cdef("c", "boolean"), cdef("d", "text")),
	})
}

// Keywords in any case, names folded, layout and comments anywhere.
func TestCreateTableCaseFoldingAndLayout(t *testing.T) {
	expectCreate(t, "create table My_Tab2 (ID integer);", ast.CreateTable{
		Name: "my_tab2", Columns: cdefs(cdef("id", "integer")),
	})
	expectCreate(t, "CrEaTe TaBlE x(a INTEGER,b TEXT);", ast.CreateTable{
		Name: "x", Columns: cdefs(cdef("a", "integer"), cdef("b", "text")),
	})
	expectCreate(t, "CREATE\n  TABLE -- c ;\n  t\n(\n  a INTEGER, -- one\n  b TEXT\n)\n;", ast.CreateTable{
		Name: "t", Columns: cdefs(cdef("a", "integer"), cdef("b", "text")),
	})
	expectCreate(t, "CREATE TABLE t ( a INTEGER , b VARCHAR ( 5 ) , c FOO ) ;", ast.CreateTable{
		Name: "t", Columns: cdefs(cdef("a", "integer"), cdef("b", "varchar"), cdef("c", "foo")),
	})
	// Non-reserved words as table names.
	expectCreate(t, "CREATE TABLE plan (a INTEGER);", ast.CreateTable{Name: "plan", Columns: cdefs(cdef("a", "integer"))})
	expectCreate(t, "CREATE TABLE int (a INTEGER);", ast.CreateTable{Name: "int", Columns: cdefs(cdef("a", "integer"))})
}

// ---- Acceptance 2: identifier types, duplicates, 1000 columns ----

func TestCreateTableIdentifierTypes(t *testing.T) {
	expectCreate(t, "CREATE TABLE t (a FOO, b Int, c date, int INT);", ast.CreateTable{
		Name: "t",
		Columns: cdefs(cdef("a", "foo"), cdef("b", "int"),
			cdef("c", "date"), cdef("int", "int")),
	})
	lines := batteryLines(t)
	expectCreate(t, batteryRange(t, lines, 211, 211), ast.CreateTable{
		Name: "t", Columns: cdefs(cdef("a", "integer"), cdef("a", "text")),
	})
	expectCreate(t, batteryRange(t, lines, 212, 212), ast.CreateTable{
		Name: "t", Columns: cdefs(cdef("a", "foo")),
	})
	// Duplicates in any case, in source order.
	expectCreate(t, "CREATE TABLE t (A TEXT, a INTEGER, a TEXT);", ast.CreateTable{
		Name: "t", Columns: cdefs(cdef("a", "text"), cdef("a", "integer"), cdef("a", "text")),
	})
}

func TestCreateTableThousandColumns(t *testing.T) {
	types := []struct{ src, want string }{
		{"INTEGER", "integer"}, {"text", "text"}, {"VarChar(12)", "varchar"},
		{"Boolean", "boolean"}, {"BIGINT", "bigint"}, {"Foo_9", "foo_9"},
		{"VARCHAR", "varchar"},
	}
	var b strings.Builder
	want := ast.CreateTable{Name: "wide"}
	b.WriteString("CREATE TABLE wide (")
	for i := 0; i < 1000; i++ {
		if i > 0 {
			b.WriteString(", ")
		}
		name := fmt.Sprintf("C%d", 999-i)
		ty := types[i%len(types)]
		fmt.Fprintf(&b, "%s %s", name, ty.src)
		want.Columns = append(want.Columns, cdef(strings.ToLower(name), ty.want))
	}
	b.WriteString(");")
	expectCreate(t, b.String(), want)
}

// ---- Every column_def case, alone in a CREATE TABLE ----

func TestCreateTableGoodColumnDefs(t *testing.T) {
	for _, c := range goodDefs {
		expectCreate(t, createPrefix+c.def+");", ast.CreateTable{Name: "t", Columns: cdefs(c.want)})
	}
}

func TestCreateTableBadColumnDefs(t *testing.T) {
	for _, c := range badDefs {
		expect(t, createPrefix+c.def+");", perr(1, c.col, c.tok))
	}
}

// The same defs after a good column, so the error moves by that column's
// width: the second column parses exactly as the first.
func TestCreateTableColumnDefsInSecondPlace(t *testing.T) {
	const first = "z BOOLEAN, " // 11 characters
	for _, c := range goodDefs {
		expectCreate(t, createPrefix+first+c.def+");", ast.CreateTable{
			Name: "t", Columns: cdefs(cdef("z", "boolean"), c.want),
		})
	}
	for _, c := range badDefs {
		expect(t, createPrefix+first+c.def+");", perr(1, c.col+len(first), c.tok))
	}
}

// ---- Acceptance 3: valid VARCHAR lengths, in full statements ----

func TestCreateTableVarcharLengthsFromStep(t *testing.T) {
	for _, ty := range []string{"VARCHAR(0)", "VARCHAR(007)", "VARCHAR (10)", "varchar( 10 )", "VARCHAR(9223372036854775807)"} {
		expectCreate(t, "CREATE TABLE t (a "+ty+");", ast.CreateTable{Name: "t", Columns: cdefs(cdef("a", "varchar"))})
	}
	// Lengths on several columns; the length never leaks into the next column.
	expectCreate(t, "CREATE TABLE t (a VARCHAR(5), b VARCHAR, c VARCHAR (7) , d TEXT, e VarChar(0));", ast.CreateTable{
		Name: "t",
		Columns: cdefs(cdef("a", "varchar"), cdef("b", "varchar"), cdef("c", "varchar"),
			cdef("d", "text"), cdef("e", "varchar")),
	})
}

// ---- Acceptance 4: invalid VARCHAR lengths ----

func TestCreateTableVarcharLengthErrorsFromStep(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"CREATE TABLE t (a VARCHAR(-1));", 1, 27, "-1"},
		{"CREATE TABLE t (a VARCHAR(-0));", 1, 27, "-0"},
		{"CREATE TABLE t (a VARCHAR(9223372036854775808));", 1, 27, "9223372036854775808"},
		{"CREATE TABLE t (a VARCHAR());", 1, 27, ")"},
		{"CREATE TABLE t (a VARCHAR(a));", 1, 27, "a"},
		{"CREATE TABLE t (a VARCHAR('5'));", 1, 27, "5"},
		{"CREATE TABLE t (a VARCHAR(5, 2));", 1, 28, ","},
		{"CREATE TABLE t (a VARCHAR(5);", 1, 29, ";"},
		{"CREATE TABLE t (a VARCHAR(5)(5));", 1, 29, "("},
	})
}

func TestCreateTableVarcharLengthErrorsMore(t *testing.T) {
	runTokErrs(t, []tokErr{
		// The unclosed length runs into the next column.
		{"CREATE TABLE t (a VARCHAR(5, b TEXT);", 1, 28, ","},
		{"CREATE TABLE t (a VARCHAR(5 b TEXT);", 1, 29, "b"},
		{"CREATE TABLE t (a VARCHAR(;", 1, 27, ";"},
		// In a later column.
		{"CREATE TABLE t (a INTEGER, b VARCHAR(-1));", 1, 38, "-1"},
		{"CREATE TABLE t (a INTEGER, b VARCHAR(9223372036854775808), c TEXT);", 1, 38, "9223372036854775808"},
	})
}

// An overflowing length is reported like an out-of-range literal, and the
// next statement still parses.
func TestCreateTableVarcharOverflowRecovers(t *testing.T) {
	src := "CREATE TABLE t (a VARCHAR(9223372036854775808)); DROP TABLE t;"
	expect(t, src, perr(1, 27, "9223372036854775808"), drop("t"))
	src = "CREATE TABLE t (a VARCHAR(-1));\nCREATE TABLE u (a VARCHAR(1));"
	if got, ok := parseN(t, src, 2); ok {
		checkResult(t, src, 0, got[0], perr(1, 27, "-1"))
		checkCreateResult(t, src, 1, got[1], ast.CreateTable{Name: "u", Columns: cdefs(cdef("a", "varchar"))})
	}
}

// ---- Acceptance 5: a length after any other type ----

func TestCreateTableLengthOnOtherTypesFromStep(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"CREATE TABLE t (a INTEGER(5));", 1, 26, "("},
		{"CREATE TABLE t (a BIGINT(5));", 1, 25, "("},
		{"CREATE TABLE t (a TEXT(5));", 1, 23, "("},
		{"CREATE TABLE t (a FOO(5));", 1, 22, "("},
	})
}

// ---- Acceptance 6: bad type position ----

func TestCreateTableBadTypesFromStep(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"CREATE TABLE t (a NULL);", 1, 19, "NULL"},
		{"CREATE TABLE t (a SELECT);", 1, 19, "SELECT"},
		{"CREATE TABLE t (a 'x');", 1, 19, "x"},
		{"CREATE TABLE t (a t.b);", 1, 20, "."},
		{"CREATE TABLE t (a DOUBLE PRECISION);", 1, 26, "PRECISION"},
		{"CREATE TABLE t (a INTEGER[]);", 1, 26, "["},
	})
}

// ---- Acceptance 7: constraints ----

func TestCreateTableConstraintsFromStep(t *testing.T) {
	for _, x := range []struct{ src, tok string }{
		{"PRIMARY KEY", "PRIMARY"},
		{"NOT NULL", "NOT"},
		{"NULL", "NULL"},
		{"UNIQUE", "UNIQUE"},
		{"DEFAULT 0", "DEFAULT"},
		{"CHECK (a > 0)", "CHECK"},
		{"REFERENCES u(id)", "REFERENCES"},
	} {
		expect(t, "CREATE TABLE t (a INTEGER "+x.src+");", perr(1, 27, x.tok))
	}
	expect(t, "CREATE TABLE t (a INTEGER, PRIMARY KEY (a));", perr(1, 28, "PRIMARY"))
}

func TestCreateTableConstraintsMore(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"CREATE TABLE t (a INTEGER, b TEXT, PRIMARY KEY (a, b));", 1, 36, "PRIMARY"},
		{"CREATE TABLE t (a INTEGER, UNIQUE (a));", 1, 28, "UNIQUE"},
		{"CREATE TABLE t (a INTEGER, CHECK (a > 0));", 1, 28, "CHECK"},
		{"CREATE TABLE t (a INTEGER, CONSTRAINT pk PRIMARY KEY (a));", 1, 42, "PRIMARY"},
		{"CREATE TABLE t (a INTEGER, FOREIGN KEY (a) REFERENCES u(id));", 1, 36, "KEY"},
		{"CREATE TABLE t (a VARCHAR(5) NOT NULL, b TEXT);", 1, 30, "NOT"},
		{"CREATE TABLE t (a BOOLEAN DEFAULT TRUE);", 1, 27, "DEFAULT"},
	})
}

// ---- Acceptance 8: malformed CREATE TABLE ----

func TestCreateTableMalformedFromStep(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"CREATE TABLE t ();", 1, 17, ")"},
		{"CREATE TABLE t;", 1, 15, ";"},
		{"CREATE TABLE t (a);", 1, 18, ")"},
		{"CREATE TABLE t (a, b INTEGER);", 1, 18, ","},
		{"CREATE TABLE t (a INTEGER,);", 1, 27, ")"},
		{"CREATE TABLE t (a INTEGER b TEXT);", 1, 27, "b"},
		{"CREATE TABLE t (a INTEGER) x;", 1, 28, "x"},
		{"CREATE TABLE t (a INTEGER;", 1, 26, ";"},
		{"CREATE TABLE t a INTEGER;", 1, 16, "a"},
		{"CREATE TABLE t.u (a INTEGER);", 1, 15, "."},
		{"CREATE TABLE 't' (a INTEGER);", 1, 14, "t"},
		{"CREATE TABLE select (a INTEGER);", 1, 14, "select"},
		{"CREATE TABLE t (text TEXT);", 1, 17, "text"},
		{"CREATE TABLE IF NOT EXISTS t (a INTEGER);", 1, 14, "IF"},
		{"CREATE TABLE t AS SELECT * FROM u;", 1, 16, "AS"},
		{"CREATE t (a INTEGER);", 1, 8, "t"},
		{"CREATE TEMP TABLE t (a INTEGER);", 1, 8, "TEMP"},
		{"CREATE VIEW v;", 1, 8, "VIEW"},
		{"CREATE;", 1, 7, ";"},
	})
}

func TestCreateTableMalformedMore(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"CREATE TABLE t (a INTEGER,, b TEXT);", 1, 27, ","},
		{"CREATE TABLE t (, a INTEGER);", 1, 17, ","},
		{"CREATE TABLE t ((a INTEGER));", 1, 17, "("},
		{"CREATE TABLE t (a INTEGER));", 1, 27, ")"},
		{"CREATE TABLE t (a INTEGER), (b TEXT);", 1, 27, ","},
		{"CREATE TABLE t (a INTEGER) (b TEXT);", 1, 28, "("},
		{"CREATE TABLE t (a INTEGER b);", 1, 27, "b"},
		{"CREATE TABLE t (a INTEGER, b);", 1, 29, ")"},
		{"CREATE TABLE t (a INTEGER, b TEXT,);", 1, 35, ")"},
		{"CREATE TABLE t (a INTEGER, select TEXT);", 1, 28, "select"},
		{"CREATE TABLE t (a INTEGER, b SELECT);", 1, 30, "SELECT"},
		{"CREATE TABLE (a INTEGER);", 1, 14, "("},
		{"CREATE TABLE;", 1, 13, ";"},
		{"CREATE TABLE TABLE t (a INTEGER);", 1, 14, "TABLE"},
		{"CREATE TABLE 5 (a INTEGER);", 1, 14, "5"},
		{"CREATE TABLE t u (a INTEGER);", 1, 16, "u"},
		{"CREATE TABLE t (a INTEGER) WITHOUT ROWID;", 1, 28, "WITHOUT"},
		{"CREATE TABLE t (a INTEGER) AS SELECT * FROM u;", 1, 28, "AS"},
		{"CREATE TABLE t (a INTEGER) (b TEXT);", 1, 28, "("},
		{"CREATE TABLE t [a INTEGER];", 1, 16, "["},
		{"CREATE TABLE t (a INTEGER] ;", 1, 26, "]"},
		{"CREATE TABLES t (a INTEGER);", 1, 8, "TABLES"},
		{"CREATE CREATE TABLE t (a INTEGER);", 1, 8, "CREATE"},
		{"CREATE OR REPLACE TABLE t (a INTEGER);", 1, 8, "OR"},
		{"CREATE TEMPORARY TABLE t (a INTEGER);", 1, 8, "TEMPORARY"},
		{"CREATE 'x';", 1, 8, "x"},
		{"CREATE 5;", 1, 8, "5"},
		{"CREATE (a INTEGER);", 1, 8, "("},
		{"CREATE DATABASE d;", 1, 8, "DATABASE"},
		{"CREATE TABLE IF EXISTS t (a INTEGER);", 1, 14, "IF"},
		{"CREATE TABLE t (a INTEGER, b TEXT) x;", 1, 36, "x"},
		{"CREATE TABLE t ( a INTEGER b );", 1, 28, "b"},
	})
}

// ---- Acceptance 10: Step 21's rules for CREATE TABLE ----

func TestCreateTableRulesFromStep(t *testing.T) {
	expect(t, "CREATE TABLE t (a INTEGER", perr(1, 1, "unterminated"))
	src := "CREATE TABLE t (a FOO(5)); CREATE TABLE u (b TEXT);"
	if got, ok := parseN(t, src, 2); ok {
		checkResult(t, src, 0, got[0], perr(1, 22, "("))
		checkCreateResult(t, src, 1, got[1], ast.CreateTable{Name: "u", Columns: cdefs(cdef("b", "text"))})
	}
	expect(t, "CREATE TABLE t (\n  a INTEGER,\n  b TEXT NOT NULL\n);", perr(3, 10, "NOT"))
}

func TestCreateTableUnterminatedMore(t *testing.T) {
	for _, src := range []string{
		"CREATE",
		"create",
		"CREATE TABLE",
		"CREATE TABLE t",
		"CREATE TABLE t (",
		"CREATE TABLE t (a",
		"CREATE TABLE t (a INTEGER,",
		"CREATE TABLE t (a INTEGER, b",
		"CREATE TABLE t (a VARCHAR",
		"CREATE TABLE t (a VARCHAR(",
		"CREATE TABLE t (a VARCHAR(5",
		"CREATE TABLE t (a VARCHAR(5)",
		"CREATE TABLE t (a INTEGER)",
		"CREATE TABLE t (a INTEGER) -- ;",
		"CREATE TABLE t (a INTEGER)\n",
	} {
		expect(t, src, perr(1, 1, "unterminated"))
	}
	expect(t, "DROP TABLE a;\n  CREATE TABLE t (a INTEGER)", drop("a"), perr(2, 3, "unterminated"))
	// An earlier error wins over the end of input.
	expect(t, "CREATE TABLE t (a INTEGER(5)", perr(1, 26, "("))
	expect(t, "CREATE TABLE t (a VARCHAR(-1", perr(1, 27, "-1"))
	expect(t, "CREATE TABLE t (a INTEGER NOT NULL", perr(1, 27, "NOT"))
	expect(t, "CREATE TABLE t u", perr(1, 16, "u"))
	expect(t, "CREATE VIEW", perr(1, 8, "VIEW"))
	// Unterminated strings, wherever they start.
	expect(t, "CREATE TABLE t (a VARCHAR('5); DROP TABLE x;", perr(1, 27, "unterminated"))
}

func TestCreateTableRecovery(t *testing.T) {
	src := "CREATE TABLE t (a NULL); CREATE TABLE u (b TEXT, c VARCHAR(3));\nDROP TABLE z; CREATE TABLE; CREATE TABLE v (d FOO);"
	if got, ok := parseN(t, src, 5); ok {
		checkResult(t, src, 0, got[0], perr(1, 19, "NULL"))
		checkCreateResult(t, src, 1, got[1], ast.CreateTable{Name: "u", Columns: cdefs(cdef("b", "text"), cdef("c", "varchar"))})
		checkResult(t, src, 2, got[2], drop("z"))
		checkResult(t, src, 3, got[3], perr(2, 27, ";"))
		checkCreateResult(t, src, 4, got[4], ast.CreateTable{Name: "v", Columns: cdefs(cdef("d", "foo"))})
	}
	// Errors inside the parentheses skip to the next ';', not the next ')'.
	src = "CREATE TABLE t (a INTEGER(5), b TEXT); DROP TABLE q;"
	expect(t, src, perr(1, 26, "("), drop("q"))
	// An empty statement after a CREATE TABLE.
	src = "CREATE TABLE t (a INTEGER);;"
	if got, ok := parseN(t, src, 2); ok {
		checkCreateResult(t, src, 0, got[0], ast.CreateTable{Name: "t", Columns: cdefs(cdef("a", "integer"))})
		checkResult(t, src, 1, got[1], perr(1, 28))
	}
}
