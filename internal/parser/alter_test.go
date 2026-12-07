package parser_test

import (
	"testing"

	"lusql/internal/ast"
	"lusql/internal/parser"
)

// asAddColumn checks that r is a successful Result holding an ast.AddColumn value.
func asAddColumn(t *testing.T, src string, i int, r parser.Result) (ast.AddColumn, bool) {
	t.Helper()
	if r.Err != nil {
		t.Errorf("ParseScript(%q)[%d]: want an AddColumn, got error %v", src, i, r.Err)
		return ast.AddColumn{}, false
	}
	s, ok := r.Stmt.(ast.AddColumn)
	if !ok {
		t.Errorf("ParseScript(%q)[%d]: want Stmt of type ast.AddColumn, got %T (%#v)", src, i, r.Stmt, r.Stmt)
		return ast.AddColumn{}, false
	}
	return s, true
}

func checkAddColumnResult(t *testing.T, src string, i int, r parser.Result, want ast.AddColumn) {
	t.Helper()
	s, ok := asAddColumn(t, src, i, r)
	if ok && s != want {
		t.Errorf("ParseScript(%q)[%d]:\n want %#v\n  got %#v", src, i, want, s)
	}
}

// expectAddColumn checks that ParseScript(src) gives exactly one AddColumn
// equal to want.
func expectAddColumn(t *testing.T, src string, want ast.AddColumn) {
	t.Helper()
	if got, ok := parseN(t, src, 1); ok {
		checkAddColumnResult(t, src, 0, got[0], want)
	}
}

// ---- Acceptance 9: ALTER TABLE ADD COLUMN examples ----

func TestAlterAddColumnExamples(t *testing.T) {
	lines := batteryLines(t)
	expectAddColumn(t, batteryRange(t, lines, 55, 55), ast.AddColumn{Table: "t", Column: cdef("c", "boolean")})
	expectAddColumn(t, "alter table T add column C VarChar(10);", ast.AddColumn{Table: "t", Column: cdef("c", "varchar")})
	expectAddColumn(t, "ALTER TABLE t ADD COLUMN c FOO;", ast.AddColumn{Table: "t", Column: cdef("c", "foo")})
}

func TestAlterAddColumnCaseFoldingAndLayout(t *testing.T) {
	expectAddColumn(t, "AlTeR TaBlE My_Tab2 AdD CoLuMn Col_1 BigInt;", ast.AddColumn{Table: "my_tab2", Column: cdef("col_1", "bigint")})
	expectAddColumn(t, "ALTER\n  TABLE -- ;\n users\nADD\nCOLUMN\n  age INTEGER\n;", ast.AddColumn{Table: "users", Column: cdef("age", "integer")})
	expectAddColumn(t, "ALTER TABLE plan ADD COLUMN int int;", ast.AddColumn{Table: "plan", Column: cdef("int", "int")})
	expectAddColumn(t, "ALTER TABLE t ADD COLUMN c VARCHAR ( 5 ) ;", ast.AddColumn{Table: "t", Column: cdef("c", "varchar")})
}

// Every column_def that parses in CREATE TABLE gives the same ColumnDef in
// ALTER TABLE ADD COLUMN.
func TestAlterAddColumnGoodDefsMatchCreate(t *testing.T) {
	for _, c := range goodDefs {
		csrc := createPrefix + c.def + ");"
		cr, ok := parseN(t, csrc, 1)
		if !ok {
			continue
		}
		ct, ok := asCreate(t, csrc, 0, cr[0])
		if !ok || len(ct.Columns) != 1 {
			t.Errorf("ParseScript(%q): want one column, got %#v", csrc, ct)
			continue
		}
		if ct.Columns[0] != c.want {
			t.Errorf("ParseScript(%q): column %#v, want %#v", csrc, ct.Columns[0], c.want)
		}
		expectAddColumn(t, alterPrefix+c.def+";", ast.AddColumn{Table: "t", Column: ct.Columns[0]})
	}
}

// Every column_def that fails in CREATE TABLE fails in ALTER TABLE ADD
// COLUMN, at the same token: 9 columns further right. An error past the def
// is at the token after it, ";" here.
func TestAlterAddColumnBadDefsFailToo(t *testing.T) {
	shift := len(alterPrefix) - len(createPrefix)
	for _, c := range badDefs {
		tok := c.tok
		if c.col > len(createPrefix)+len(c.def) {
			tok = ";"
		}
		expect(t, alterPrefix+c.def+";", perr(1, c.col+shift, tok))
	}
}

// ---- Acceptance 10: ALTER TABLE errors ----

func TestAlterErrorsFromStep(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"ALTER TABLE t ADD c INTEGER;", 1, 19, "c"},
		{"ALTER TABLE t DROP COLUMN c;", 1, 15, "DROP"},
		{"ALTER TABLE t RENAME TO u;", 1, 15, "RENAME"},
		{"ALTER TABLE t ALTER COLUMN c TYPE TEXT;", 1, 15, "ALTER"},
		{"ALTER TABLE t ADD COLUMN c;", 1, 27, ";"},
		{"ALTER TABLE t ADD COLUMN;", 1, 25, ";"},
		{"ALTER TABLE t ADD COLUMN c INTEGER NOT NULL;", 1, 36, "NOT"},
		{"ALTER TABLE t ADD COLUMN c INTEGER DEFAULT 0;", 1, 36, "DEFAULT"},
		{"ALTER TABLE t ADD COLUMN c INTEGER x;", 1, 36, "x"},
		{"ALTER TABLE t ADD COLUMN c INTEGER, ADD COLUMN d TEXT;", 1, 35, ","},
		{"ALTER TABLE t ADD COLUMN c INTEGER(5);", 1, 35, "("},
		{"ALTER TABLE t ADD COLUMN c VARCHAR(-1);", 1, 36, "-1"},
		{"ALTER TABLE t ADD COLUMN IF NOT EXISTS c INTEGER;", 1, 26, "IF"},
		{"ALTER TABLE t ADD COLUMN select INTEGER;", 1, 26, "select"},
		{"ALTER TABLE t;", 1, 14, ";"},
		{"ALTER TABLE;", 1, 12, ";"},
		{"ALTER t ADD COLUMN c INTEGER;", 1, 7, "t"},
		{"ALTER INDEX i RENAME TO j;", 1, 7, "INDEX"},
	})
}

func TestAlterErrorsMore(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"ALTER;", 1, 6, ";"},
		{"ALTER TABLE select ADD COLUMN c INTEGER;", 1, 13, "select"},
		{"ALTER TABLE 't' ADD COLUMN c INTEGER;", 1, 13, "t"},
		{"ALTER TABLE 5 ADD COLUMN c INTEGER;", 1, 13, "5"},
		{"ALTER TABLE t.u ADD COLUMN c INTEGER;", 1, 14, "."},
		{"ALTER TABLE ADD COLUMN c INTEGER;", 1, 13, "ADD"},
		{"ALTER TABLE IF EXISTS t ADD COLUMN c INTEGER;", 1, 13, "IF"},
		{"ALTER TABLE t u ADD COLUMN c INTEGER;", 1, 15, "u"},
		{"ALTER TABLE t ADD;", 1, 18, ";"},
		{"ALTER TABLE t ADD CONSTRAINT x UNIQUE (a);", 1, 19, "CONSTRAINT"},
		{"ALTER TABLE t ADD COLUMN COLUMN c INTEGER;", 1, 26, "COLUMN"},
		{"ALTER TABLE t ADD ADD COLUMN c INTEGER;", 1, 19, "ADD"},
		{"ALTER TABLE t ADD COLUMN (c INTEGER);", 1, 26, "("},
		{"ALTER TABLE t ADD COLUMN 'c' INTEGER;", 1, 26, "c"},
		{"ALTER TABLE t ADD COLUMN c.d INTEGER;", 1, 27, "."},
		{"ALTER TABLE t ADD COLUMN c INTEGER c2 TEXT;", 1, 36, "c2"},
		{"ALTER TABLE t ADD COLUMN c TEXT DROP COLUMN d;", 1, 33, "DROP"},
		{"ALTER TABLE t ADD COLUMN c INTEGER);", 1, 35, ")"},
		{"ALTER TABLE t ADD COLUMN c INTEGER PRIMARY KEY;", 1, 36, "PRIMARY"},
		{"ALTER TABLE t ADD COLUMN c VARCHAR(5) NOT NULL;", 1, 39, "NOT"},
		{"ALTER TABLE t ADD COLUMN c VARCHAR(9223372036854775808);", 1, 36, "9223372036854775808"},
		{"ALTER TABLE t ADD COLUMN c VARCHAR(5;", 1, 37, ";"},
		{"ALTER TABLE t ADD COLUMN c VARCHAR(5)(5);", 1, 38, "("},
		{"ALTER TABLE t ADD COLUMN c NULL;", 1, 28, "NULL"},
		{"ALTER TABLE t ADD COLUMN text TEXT;", 1, 26, "text"},
		{"ALTER TABLES t ADD COLUMN c INTEGER;", 1, 7, "TABLES"},
		{"ALTER ALTER TABLE t ADD COLUMN c INTEGER;", 1, 7, "ALTER"},
		{"ALTER 'x';", 1, 7, "x"},
	})
}

// ---- Acceptance 11: Step 21's rules for ALTER TABLE ----

func TestAlterRulesFromStep(t *testing.T) {
	expect(t, "ALTER TABLE t ADD COLUMN c VARCHAR(5", perr(1, 1, "unterminated"))
}

func TestAlterUnterminatedMore(t *testing.T) {
	for _, src := range []string{
		"ALTER",
		"alter",
		"ALTER TABLE",
		"ALTER TABLE t",
		"ALTER TABLE t ADD",
		"ALTER TABLE t ADD COLUMN",
		"ALTER TABLE t ADD COLUMN c",
		"ALTER TABLE t ADD COLUMN c INTEGER",
		"ALTER TABLE t ADD COLUMN c VARCHAR",
		"ALTER TABLE t ADD COLUMN c VARCHAR(",
		"ALTER TABLE t ADD COLUMN c VARCHAR(5)",
		"ALTER TABLE t ADD COLUMN c INTEGER -- ;",
		"ALTER TABLE t ADD COLUMN c INTEGER\n",
	} {
		expect(t, src, perr(1, 1, "unterminated"))
	}
	expect(t, "DROP TABLE a;\n ALTER TABLE t ADD COLUMN c INTEGER", drop("a"), perr(2, 2, "unterminated"))
	// An earlier error wins over the end of input.
	expect(t, "ALTER TABLE t ADD c", perr(1, 19, "c"))
	expect(t, "ALTER TABLE t ADD COLUMN c INTEGER x", perr(1, 36, "x"))
	expect(t, "ALTER TABLE t ADD COLUMN c VARCHAR(-1", perr(1, 36, "-1"))
	expect(t, "ALTER TABLE t ADD COLUMN c VARCHAR('5", perr(1, 36, "unterminated"))
}

func TestAlterRecovery(t *testing.T) {
	src := "ALTER TABLE t ADD COLUMN c INTEGER x; ALTER TABLE u ADD COLUMN d TEXT;\nDROP TABLE z; ALTER TABLE; CREATE TABLE v (e VARCHAR(2));"
	if got, ok := parseN(t, src, 5); ok {
		checkResult(t, src, 0, got[0], perr(1, 36, "x"))
		checkAddColumnResult(t, src, 1, got[1], ast.AddColumn{Table: "u", Column: cdef("d", "text")})
		checkResult(t, src, 2, got[2], drop("z"))
		checkResult(t, src, 3, got[3], perr(2, 26, ";"))
		checkCreateResult(t, src, 4, got[4], ast.CreateTable{Name: "v", Columns: cdefs(cdef("e", "varchar"))})
	}
	src = "ALTER TABLE t ADD COLUMN c INTEGER;;"
	if got, ok := parseN(t, src, 2); ok {
		checkAddColumnResult(t, src, 0, got[0], ast.AddColumn{Table: "t", Column: cdef("c", "integer")})
		checkResult(t, src, 1, got[1], perr(1, 36))
	}
	// CREATE TABLE then ALTER, as in the battery.
	src = "CREATE TABLE t (a INTEGER);\nALTER TABLE t ADD COLUMN b BOOLEAN;"
	if got, ok := parseN(t, src, 2); ok {
		checkCreateResult(t, src, 0, got[0], ast.CreateTable{Name: "t", Columns: cdefs(cdef("a", "integer"))})
		checkAddColumnResult(t, src, 1, got[1], ast.AddColumn{Table: "t", Column: cdef("b", "boolean")})
	}
}
