package parser_test

import (
	"reflect"
	"testing"

	"lusql/internal/ast"
	"lusql/internal/parser"
)

// ---- helpers ----

// sameDelete compares two Deletes; a nil want.Where needs a nil interface.
func sameDelete(got, want ast.Delete) bool {
	if got.Table != want.Table {
		return false
	}
	if want.Where == nil {
		return got.Where == nil
	}
	return reflect.DeepEqual(got.Where, want.Where)
}

// asDelete checks that r is a successful Result holding an ast.Delete value.
func asDelete(t *testing.T, src string, i int, r parser.Result) (ast.Delete, bool) {
	t.Helper()
	if r.Err != nil {
		t.Errorf("ParseScript(%q)[%d]: want a Delete, got error %v", src, i, r.Err)
		return ast.Delete{}, false
	}
	s, ok := r.Stmt.(ast.Delete)
	if !ok {
		t.Errorf("ParseScript(%q)[%d]: want Stmt of type ast.Delete, got %T (%#v)", src, i, r.Stmt, r.Stmt)
		return ast.Delete{}, false
	}
	return s, true
}

func checkDeleteResult(t *testing.T, src string, i int, r parser.Result, want ast.Delete) {
	t.Helper()
	s, ok := asDelete(t, src, i, r)
	if ok && !sameDelete(s, want) {
		t.Errorf("ParseScript(%q)[%d]:\n want %#v\n  got %#v", src, i, want, s)
	}
}

// expectDelete checks that ParseScript(src) gives exactly one Delete equal
// to want.
func expectDelete(t *testing.T, src string, want ast.Delete) {
	t.Helper()
	if got, ok := parseN(t, src, 1); ok {
		checkDeleteResult(t, src, 0, got[0], want)
	}
}

// ---- Acceptance 4: DELETE examples ----

func TestDeleteExamples(t *testing.T) {
	expectDelete(t, "DELETE FROM users WHERE id = 4;", ast.Delete{Table: "users", Where: eq(col("id"), ilit(4))})
	expectDelete(t, "delete from Users;", ast.Delete{Table: "users", Where: nil})
}

func TestDeleteCaseFoldingAndLayout(t *testing.T) {
	expectDelete(t, "DELETE FROM USERS;", ast.Delete{Table: "users"})
	expectDelete(t, "DeLeTe FrOm My_T1 WhErE Id = 4 ;", ast.Delete{Table: "my_t1", Where: eq(col("id"), ilit(4))})
	expectDelete(t, "DELETE\n  FROM -- comment ;\n  t\nWHERE\n  a = 'x'\n;", ast.Delete{Table: "t", Where: eq(col("a"), tlit("x"))})
	expectDelete(t, "DELETE FROM t WHERE a=-1;", ast.Delete{Table: "t", Where: eq(col("a"), ilit(-1))})
}

// ---- Acceptance 5: WHERE equals ParseExpr ----

func TestDeleteWhereEqualsParseExpr(t *testing.T) {
	for _, e := range whereExprs {
		expectDelete(t, "DELETE FROM t WHERE "+e+";", ast.Delete{Table: "t", Where: mustExpr(t, e)})
	}
	expectDelete(t, "DELETE FROM t\nWHERE (a = 1 OR b = 2)\n  AND c <> 'x';", ast.Delete{
		Table: "t", Where: mustExpr(t, "(a = 1 OR b = 2) AND c <> 'x'"),
	})
}

// ---- Acceptance 9: DELETE errors ----

func TestDeleteErrorsFromStep(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"DELETE;", 1, 7, ";"},
		{"DELETE users;", 1, 8, "users"},
		{"DELETE * FROM t;", 1, 8, "*"},
		{"DELETE FROM;", 1, 12, ";"},
		{"DELETE FROM t u;", 1, 15, "u"},
		{"DELETE FROM t, u;", 1, 14, ","},
		{"DELETE FROM t.x;", 1, 14, "."},
		{"DELETE FROM select;", 1, 13, "select"},
		{"DELETE FROM t WHERE;", 1, 20, ";"},
		{"DELETE FROM t USING u;", 1, 15, "USING"},
		{"DELETE FROM t ORDER BY a;", 1, 15, "ORDER"},
		{"DELETE FROM t LIMIT 1;", 1, 15, "LIMIT"},
		{"DELETE FROM t WHERE a = 1 RETURNING a;", 1, 27, "RETURNING"},
		{"DELETE FROM t WHERE a = ;", 1, 25, ";"},
	})
}

func TestDeleteErrorsMore(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"DELETE ALL FROM t;", 1, 8, "ALL"},
		{"DELETE FROM FROM t;", 1, 13, "FROM"},
		{"DELETE FROM 5;", 1, 13, "5"},
		{"DELETE FROM 'q';", 1, 13, "q"},
		{"DELETE FROM t AS u;", 1, 15, "AS"},
		{"DELETE FROM t SET a = 1;", 1, 15, "SET"},
		{"DELETE FROM t WHERE a = 1 WHERE b = 2;", 1, 27, "WHERE"},
		{"DELETE FROM t WHERE a = 1 ORDER BY a;", 1, 27, "ORDER"},
		{"DELETE FROM t WHERE a = 1 LIMIT 1;", 1, 27, "LIMIT"},
		{"DELETE FROM t WHERE a = 1, b = 2;", 1, 26, ","},
		{"DELETE FROM t WHERE (a = 1 OR b = 2;", 1, 36, ";"},
		{"DELETE FROM t WHERE a != 1;", 1, 23, "!"},
		{"DELETE FROM t WHERE NOT a;", 1, 21, "NOT"},
		{"DELETE FROM t WHERE a BETWEEN 1;", 1, 32, ";"},
		{"DELETE FROM t WHERE *;", 1, 21, "*"},
		{"DELETE FROM t WHERE a = 1 + 1;", 1, 27, "+"},
	})
}

// ---- Acceptance 10: Step 21's rules for DELETE ----

func TestDeleteRulesFromStep(t *testing.T) {
	expect(t, "DELETE FROM t WHERE a =", perr(1, 1, "unterminated"))
	src := "DROP TABLE a; DELETE FROM t"
	if got, ok := parseN(t, src, 2); ok {
		checkResult(t, src, 0, got[0], drop("a"))
		checkResult(t, src, 1, got[1], perr(1, 15, "unterminated"))
	}
	// An earlier error wins over the end of input.
	expect(t, "DELETE FROM t u", perr(1, 15, "u"))
}

func TestDeleteUnterminatedMore(t *testing.T) {
	for _, src := range []string{
		"DELETE",
		"DELETE FROM",
		"DELETE FROM t",
		"DELETE FROM t WHERE",
		"DELETE FROM t WHERE a = 1",
		"DELETE FROM t WHERE a IS NOT",
		"delete from t -- ;\n",
	} {
		expect(t, src, perr(1, 1, "unterminated"))
	}
	expect(t, "DELETE FROM t WHERE a = 'x; DELETE FROM t;", perr(1, 25, "unterminated"))
	expect(t, "DELETE FROM t WHERE a = b c", perr(1, 27, "c"))
}

func TestDeleteRecovery(t *testing.T) {
	src := "DELETE FROM t u; DELETE FROM v;\nDELETE * FROM w; DELETE FROM x WHERE y = 'a;b';"
	if got, ok := parseN(t, src, 4); ok {
		checkResult(t, src, 0, got[0], perr(1, 15, "u"))
		checkDeleteResult(t, src, 1, got[1], ast.Delete{Table: "v"})
		checkResult(t, src, 2, got[2], perr(2, 8, "*"))
		checkDeleteResult(t, src, 3, got[3], ast.Delete{Table: "x", Where: eq(col("y"), tlit("a;b"))})
	}
	src = "DELETE FROM t;\n DELETE FROM u WHERE a = 1"
	if got, ok := parseN(t, src, 2); ok {
		checkDeleteResult(t, src, 0, got[0], ast.Delete{Table: "t"})
		checkResult(t, src, 1, got[1], perr(2, 2, "unterminated"))
	}
}
