package parser_test

import (
	"strings"
	"testing"

	"lusql/internal/ast"
	"lusql/internal/value"
)

// ---- Acceptance 8: §5 joins, operators, clauses and select-list forms ----

func TestGrammar5JoinWords(t *testing.T) {
	for _, w := range []string{"INNER", "LEFT", "RIGHT", "FULL", "OUTER", "CROSS", "NATURAL"} {
		expect(t, "SELECT * FROM a "+w+" JOIN b ON a.x = b.x;", perr(1, 17, w))
		// Any letter case, since keywords are case-insensitive.
		lw := strings.ToLower(w)
		expect(t, "SELECT * FROM a "+lw+" JOIN b ON a.x = b.x;", perr(1, 17, lw))
	}
}

func TestGrammar5JoinsAndSelectList(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"SELECT * FROM a AS x;", 1, 17, "AS"},
		{"SELECT * FROM a JOIN b AS y ON a.x = y.x;", 1, 24, "AS"},
		{"SELECT a AS b FROM t;", 1, 10, "AS"},
		{"SELECT * FROM a, b;", 1, 16, ","},
		{"SELECT count(*) FROM t;", 1, 13, "("},
		{"SELECT DISTINCT a FROM t;", 1, 8, "DISTINCT"},
		{"SELECT * FROM (SELECT * FROM t);", 1, 15, "("},
		{"INSERT INTO t SELECT * FROM u;", 1, 15, "SELECT"},
		{"SELECT 1 FROM t;", 1, 8, "1"},
		{"SELECT 'x' FROM t;", 1, 8, "'x'"},
		{"SELECT a = 1 FROM t;", 1, 10, "="},
		{"SELECT t.* FROM t;", 1, 10, "*"},
		{"SELECT 1;", 1, 8, "1"},
		{"SELECT a;", 1, 9, ";"},
	})
}

func TestGrammar5WhereOperators(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"SELECT * FROM t WHERE NOT a = 1;", 1, 23, "NOT"},
	})
	const prefix = "SELECT * FROM t WHERE "
	cases := []struct {
		rest string
		col  int
		tok  string
	}{
		{"a NOT BETWEEN 1 AND 2;", 25, "NOT"},
		{"a LIKE 'x';", 25, "LIKE"},
		{"a IN (1, 2);", 25, "IN"},
		{"a != 1;", 25, "!"},
		{"a = b + 1;", 29, "+"},
		{"a = b - 1;", 29, "-"},
		{"a = b * 2;", 29, "*"},
		{"a = b / 2;", 29, "/"},
		{"a = b-1;", 28, "-1"},
		{"a IN (SELECT b FROM u);", 25, "IN"},
		{"a = (SELECT b FROM u);", 28, "SELECT"},
		{"EXISTS (SELECT b FROM u);", 23, "EXISTS"},
	}
	for _, c := range cases {
		expect(t, prefix+c.rest, perr(1, c.col, c.tok))
	}
}

func TestGrammar5Clauses(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"SELECT * FROM t GROUP BY a;", 1, 17, "GROUP"},
		{"SELECT * FROM t HAVING a = 1;", 1, 17, "HAVING"},
		{"SELECT * FROM t LIMIT 5;", 1, 17, "LIMIT"},
		{"SELECT * FROM t OFFSET 1;", 1, 17, "OFFSET"},
		{"SELECT * FROM t ORDER BY a LIMIT 1;", 1, 28, "LIMIT"},
	})
}

// ---- Acceptance 9: §5 DML, DDL, transaction and lexical forms ----

func TestGrammar5DML(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"UPDATE t SET a = a + 1;", 1, 18, "a"},
		{"UPDATE t SET a = (1);", 1, 18, "("},
		{"INSERT INTO t VALUES (1 + 2);", 1, 25, "+"},
		{"INSERT INTO t VALUES (a);", 1, 23, "a"},
	})
}

func TestGrammar5Constraints(t *testing.T) {
	for _, x := range []string{"PRIMARY KEY", "NOT NULL", "UNIQUE", "DEFAULT 0", "CHECK (a > 0)"} {
		first := strings.Fields(x)[0]
		expect(t, "CREATE TABLE t (a INTEGER "+x+");", perr(1, 27, first))
	}
	runTokErrs(t, []tokErr{
		{"CREATE TABLE t (a INTEGER, PRIMARY KEY (a));", 1, 28, "PRIMARY"},
		{"ALTER TABLE t ADD COLUMN c INTEGER NOT NULL;", 1, 36, "NOT"},
	})
}

func TestGrammar5IndexAlterAndTransactions(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"DROP INDEX i;", 1, 6, "INDEX"},
		{"CREATE INDEX i ON t(a, b) USING BTREE;", 1, 22, ","},
		{"CREATE INDEX i ON t(a);", 1, 23, ";"},
		{"ALTER TABLE t DROP COLUMN c;", 1, 15, "DROP"},
		{"ALTER TABLE t RENAME TO u;", 1, 15, "RENAME"},
		{"BEGIN;", 1, 1, "BEGIN"},
		{"COMMIT;", 1, 1, "COMMIT"},
		{"ROLLBACK;", 1, 1, "ROLLBACK"},
		{"BEGIN TRANSACTION;", 1, 1, "BEGIN"},
		{"START TRANSACTION;", 1, 1, "START"},
	})
}

func TestGrammar5TypesAndLexical(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"CREATE TABLE t (a DOUBLE PRECISION);", 1, 26, "PRECISION"},
		{"CREATE TABLE t (a NUMERIC(10, 2));", 1, 26, "("},
		{"CREATE TABLE t (a INTEGER(5));", 1, 26, "("},
		{`SELECT "a" FROM t;`, 1, 8, `"`},
		{`CREATE TABLE "t" (a INTEGER);`, 1, 14, `"`},
		{"SELECT * /* c */ FROM t;", 1, 10, "/"},
		{"SELECT * FROM t WHERE a = E'x';", 1, 28, "'x'"},
	})
	// The string closes after the backslash; the error is at the s that
	// follows, and the trailing quote opens an unterminated string that
	// swallows the `;`, so there is exactly one Result.
	expect(t, `SELECT * FROM t WHERE a = 'it\'s';`, perr(1, 32, "s"))
}

func TestGrammar5ReadingsThatParse(t *testing.T) {
	// §5 "types other than those in §2" is read through §4: an unknown
	// identifier type parses.
	expectMixed(t, "CREATE TABLE t (a FOO);", ast.CreateTable{Name: "t", Columns: cdefs(cdef("a", "foo"))})
	// §5 "escape sequences other than ''" is read through §1: a backslash
	// is an ordinary string character.
	ins, ok := parseOneInsert(t, `INSERT INTO t VALUES ('a\nb');`)
	if ok {
		want := value.Text("a\\nb")
		if len(ins.Rows) != 1 || len(ins.Rows[0]) != 1 || ins.Rows[0][0] != want || len(ins.Rows[0][0].S) != 4 {
			t.Errorf("INSERT 'a\\nb': want one row holding the 4 bytes a \\ n b, got %#v", ins.Rows)
		}
	}
	expectMixed(t, `SELECT * FROM t WHERE a = 'a\';`,
		ast.Select{Star: true, From: tref("t", ""), Where: eq(col("a"), tlit(`a\`))})
	expectMixed(t, `UPDATE t SET a = '\', b = '\\''';`,
		ast.Update{Table: "t", Set: asns(asn("a", value.Text(`\`)), asn("b", value.Text(`\\'`)))})
}
