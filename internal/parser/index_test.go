package parser_test

import (
	"testing"

	"lusql/internal/ast"
	"lusql/internal/parser"
)

// Compile-time checks of the Step 27 interface: CreateIndex is a value that
// implements the sealed ast.Statement, with the named fields, and Method is
// an ast.IndexMethod.
var (
	_ ast.Statement   = ast.CreateIndex{Name: "", Table: "", Column: "", Method: ast.IndexHash}
	_ ast.IndexMethod = ast.IndexBTree
)

// ---- helpers ----

func cidx(name, table, column string, m ast.IndexMethod) ast.CreateIndex {
	return ast.CreateIndex{Name: name, Table: table, Column: column, Method: m}
}

// checkIndexResult checks that r is a successful Result whose Stmt is the
// value ast.CreateIndex equal to want.
func checkIndexResult(t *testing.T, src string, i int, r parser.Result, want ast.CreateIndex) {
	t.Helper()
	if r.Err != nil {
		t.Errorf("ParseScript(%q)[%d]: want %#v, got error %v", src, i, want, r.Err)
		return
	}
	s, ok := r.Stmt.(ast.CreateIndex)
	if !ok {
		t.Errorf("ParseScript(%q)[%d]: want Stmt of type ast.CreateIndex, got %T (%#v)", src, i, r.Stmt, r.Stmt)
		return
	}
	if s != want {
		t.Errorf("ParseScript(%q)[%d]:\n want %#v\n  got %#v", src, i, want, s)
	}
}

// expectIndex checks that ParseScript(src) gives exactly one CreateIndex
// equal to want.
func expectIndex(t *testing.T, src string, want ast.CreateIndex) {
	t.Helper()
	if got, ok := parseN(t, src, 1); ok {
		checkIndexResult(t, src, 0, got[0], want)
	}
}

// ---- Acceptance 1: battery examples and constant values ----

func TestCreateIndexBattery(t *testing.T) {
	lines := batteryLines(t)
	expectIndex(t, batteryRange(t, lines, 153, 153), cidx("idx_users_id", "users", "id", ast.IndexHash))
	expectIndex(t, batteryRange(t, lines, 154, 154), cidx("idx_users_age", "users", "age", ast.IndexBTree))
	expectIndex(t, "CREATE INDEX idx_t_id ON t(id) USING HASH;", cidx("idx_t_id", "t", "id", ast.IndexHash))
}

func TestIndexMethodValues(t *testing.T) {
	if int(ast.IndexHash) != 0 {
		t.Errorf("IndexHash = %d, want 0", int(ast.IndexHash))
	}
	if int(ast.IndexBTree) != 1 {
		t.Errorf("IndexBTree = %d, want 1", int(ast.IndexBTree))
	}
}

// ---- Acceptance 2: case, spacing, lines, repeated names ----

func TestCreateIndexCaseAndLayout(t *testing.T) {
	expectIndex(t, "create index I ON Users ( Age ) using btree;", cidx("i", "users", "age", ast.IndexBTree))
	expectIndex(t, "CREATE INDEX i\nON t (a)\nUSING\nHash;", cidx("i", "t", "a", ast.IndexHash))
	expectIndex(t, "CREATE INDEX t ON t(t) USING BTREE;", cidx("t", "t", "t", ast.IndexBTree))
	// HASH and BTREE in any case.
	expectIndex(t, "CREATE INDEX i ON t(a) USING hash;", cidx("i", "t", "a", ast.IndexHash))
	expectIndex(t, "CREATE INDEX i ON t(a) USING HaSh;", cidx("i", "t", "a", ast.IndexHash))
	expectIndex(t, "CREATE INDEX i ON t(a) USING BTree;", cidx("i", "t", "a", ast.IndexBTree))
	expectIndex(t, "CREATE INDEX i ON t(a) USING btree;", cidx("i", "t", "a", ast.IndexBTree))
	// Mixed-case names fold to lowercase.
	expectIndex(t, "CrEaTe InDeX Idx_A1 oN My_Tab ( Col_1 ) UsInG BtReE ;", cidx("idx_a1", "my_tab", "col_1", ast.IndexBTree))
	// Comments, tabs and CRLF between tokens.
	expectIndex(t, "CREATE -- c\nINDEX\ti\r\nON t -- d\n(\na\n)\nUSING -- e\nHASH\n;", cidx("i", "t", "a", ast.IndexHash))
	// Index and column share a name; index and table share a name.
	expectIndex(t, "CREATE INDEX a ON t(a) USING HASH;", cidx("a", "t", "a", ast.IndexHash))
	expectIndex(t, "CREATE INDEX users ON users(id) USING BTREE;", cidx("users", "users", "id", ast.IndexBTree))
	// Non-reserved identifiers that look like words elsewhere.
	expectIndex(t, "CREATE INDEX plan ON exit(date) USING HASH;", cidx("plan", "exit", "date", ast.IndexHash))
}

// ---- Acceptance 3: USING missing or wrong ----

func TestCreateIndexUsingErrors(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"CREATE INDEX i ON t(a);", 1, 23, ";"},
		{"CREATE INDEX i ON t(a) USING;", 1, 29, ";"},
		{"CREATE INDEX i ON t(a) USING GIST;", 1, 30, "GIST"},
		{"CREATE INDEX i ON t(a) USING 'hash';", 1, 30, "hash"},
		{"CREATE INDEX i ON t(a) USING HASH BTREE;", 1, 35, "BTREE"},
		{"CREATE INDEX i ON t(a) USING HASH, BTREE;", 1, 34, ","},
		{"CREATE INDEX i ON t(a) USING HASH x;", 1, 35, "x"},
		// More: other wrong methods and trailing tokens.
		{"CREATE INDEX i ON t(a) USING BTREE x;", 1, 36, "x"},
		{"CREATE INDEX i ON t(a) USING HASH HASH;", 1, 35, "HASH"},
		{"CREATE INDEX i ON t(a) USING B TREE;", 1, 30, "B"},
		{"CREATE INDEX i ON t(a) USING INDEX;", 1, 30, "INDEX"},
		{"CREATE INDEX i ON t(a) USING (HASH);", 1, 30, "("},
		{"CREATE INDEX i ON t(a) USING 1;", 1, 30, "1"},
		{"CREATE INDEX i ON t(a) HASH;", 1, 24, "HASH"},
		{"CREATE INDEX i ON t(a) BTREE;", 1, 24, "BTREE"},
		{"CREATE INDEX i ON t(a) USING HASH USING BTREE;", 1, 35, "USING"},
		{"CREATE INDEX i ON t(a) x USING HASH;", 1, 24, "x"},
		{"CREATE INDEX i ON t(a) USING HASH);", 1, 34, ")"},
	})
}

// ---- Acceptance 4: column list not exactly one identifier ----

func TestCreateIndexColumnErrors(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"CREATE INDEX i ON t(a, b) USING BTREE;", 1, 22, ","},
		{"CREATE INDEX i ON t() USING HASH;", 1, 21, ")"},
		{"CREATE INDEX i ON t(t.a) USING HASH;", 1, 22, "."},
		{"CREATE INDEX i ON t((a)) USING HASH;", 1, 21, "("},
		{"CREATE INDEX i ON t(a DESC) USING BTREE;", 1, 23, "DESC"},
		{"CREATE INDEX i ON t(a USING HASH;", 1, 23, "USING"},
		{"CREATE INDEX i ON t(select) USING HASH;", 1, 21, "select"},
		{"CREATE INDEX i ON t USING HASH (a);", 1, 21, "USING"},
		{"CREATE INDEX i ON t a USING HASH;", 1, 21, "a"},
		// More: other non-identifiers in the column position.
		{"CREATE INDEX i ON t(*) USING HASH;", 1, 21, "*"},
		{"CREATE INDEX i ON t(1) USING HASH;", 1, 21, "1"},
		{"CREATE INDEX i ON t('a') USING HASH;", 1, 21, "a"},
		{"CREATE INDEX i ON t(hash) USING HASH;", 1, 21, "hash"},
		{"CREATE INDEX i ON t(a ASC) USING BTREE;", 1, 23, "ASC"},
		{"CREATE INDEX i ON t(a b) USING BTREE;", 1, 23, "b"},
		{"CREATE INDEX i ON t(a,) USING BTREE;", 1, 22, ","},
		{"CREATE INDEX i ON t(a)) USING BTREE;", 1, 23, ")"},
		{"CREATE INDEX i ON t(a;", 1, 22, ";"},
		{"CREATE INDEX i ON t(;", 1, 21, ";"},
		{"CREATE INDEX i ON t;", 1, 20, ";"},
	})
}

// ---- Acceptance 5: malformed head ----

func TestCreateIndexHeadErrors(t *testing.T) {
	runTokErrs(t, []tokErr{
		{"CREATE INDEX;", 1, 13, ";"},
		{"CREATE INDEX ON t(a) USING HASH;", 1, 14, "ON"},
		{"CREATE INDEX i t(a) USING HASH;", 1, 16, "t"},
		{"CREATE INDEX i ON (a) USING HASH;", 1, 19, "("},
		{"CREATE INDEX i ON select(a) USING HASH;", 1, 19, "select"},
		{"CREATE INDEX hash ON t(a) USING HASH;", 1, 14, "hash"},
		{"CREATE INDEX i.j ON t(a) USING HASH;", 1, 15, "."},
		{"CREATE INDEX IF NOT EXISTS i ON t(a) USING HASH;", 1, 14, "IF"},
		{"CREATE UNIQUE INDEX i ON t(a) USING HASH;", 1, 8, "UNIQUE"},
		// More: other wrong tokens in the head.
		{"CREATE INDEX 'i' ON t(a) USING HASH;", 1, 14, "i"},
		{"CREATE INDEX 5 ON t(a) USING HASH;", 1, 14, "5"},
		{"CREATE INDEX i ON 't'(a) USING HASH;", 1, 19, "t"},
		{"CREATE INDEX i ON t.u(a) USING HASH;", 1, 20, "."},
		{"CREATE INDEX i ON ON t(a) USING HASH;", 1, 19, "ON"},
		{"CREATE INDEX i i ON t(a) USING HASH;", 1, 16, "i"},
		{"CREATE INDEX i FROM t(a) USING HASH;", 1, 16, "FROM"},
		{"CREATE INDEX i USING HASH ON t(a);", 1, 16, "USING"},
		{"CREATE INDEX INDEX i ON t(a) USING HASH;", 1, 14, "INDEX"},
		{"CREATE INDEXES i ON t(a) USING HASH;", 1, 8, "INDEXES"},
		{"CREATE i ON t(a) USING HASH;", 1, 8, "i"},
		{"CREATE INDEX i ON btree(a) USING HASH;", 1, 19, "btree"},
	})
}

// ---- Acceptance 6: DROP INDEX, mixing with CREATE TABLE, recovery ----

func TestDropIndexStillFails(t *testing.T) {
	src := "DROP INDEX i; CREATE INDEX i ON t(a) USING HASH;"
	got, ok := parseN(t, src, 2)
	if !ok {
		return
	}
	checkResult(t, src, 0, got[0], perr(1, 6, "INDEX"))
	checkIndexResult(t, src, 1, got[1], cidx("i", "t", "a", ast.IndexHash))
}

func TestCreateTableAndIndexMixed(t *testing.T) {
	src := "CREATE TABLE t (a INTEGER); CREATE INDEX i ON t(a) USING HASH;"
	got, ok := parseN(t, src, 2)
	if !ok {
		return
	}
	checkCreateResult(t, src, 0, got[0], ast.CreateTable{Name: "t", Columns: cdefs(cdef("a", "integer"))})
	checkIndexResult(t, src, 1, got[1], cidx("i", "t", "a", ast.IndexHash))

	// The other order, and two indexes in a row.
	src = "CREATE INDEX i ON t(a) USING BTREE; CREATE TABLE u (b TEXT);\nCREATE INDEX j ON u(b) USING HASH;"
	got, ok = parseN(t, src, 3)
	if !ok {
		return
	}
	checkIndexResult(t, src, 0, got[0], cidx("i", "t", "a", ast.IndexBTree))
	checkCreateResult(t, src, 1, got[1], ast.CreateTable{Name: "u", Columns: cdefs(cdef("b", "text"))})
	checkIndexResult(t, src, 2, got[2], cidx("j", "u", "b", ast.IndexHash))
}

// A failed CREATE INDEX recovers past its `;` (Step 21's rule), so the next
// statement parses, and an error on line 2 reports line 2.
func TestCreateIndexRecovery(t *testing.T) {
	src := "CREATE INDEX i ON t(a); CREATE INDEX j ON t(b) USING BTREE;"
	got, ok := parseN(t, src, 2)
	if ok {
		checkResult(t, src, 0, got[0], perr(1, 23, ";"))
		checkIndexResult(t, src, 1, got[1], cidx("j", "t", "b", ast.IndexBTree))
	}

	src = "CREATE INDEX i ON t(a, b) USING HASH; DROP TABLE t;"
	got, ok = parseN(t, src, 2)
	if ok {
		checkResult(t, src, 0, got[0], perr(1, 22, ","))
		checkResult(t, src, 1, got[1], drop("t"))
	}

	src = "DROP TABLE t;\n  CREATE INDEX i ON t(a) USING GIST;"
	got, ok = parseN(t, src, 2)
	if ok {
		checkResult(t, src, 0, got[0], drop("t"))
		checkResult(t, src, 1, got[1], perr(2, 32, "GIST"))
	}
}

// ---- Acceptance 7: input ends early ----

func TestCreateIndexUnterminated(t *testing.T) {
	expect(t, "CREATE INDEX i ON t(a) USING HASH", perr(1, 1, "unterminated"))
	expect(t, "CREATE INDEX i ON t(a", perr(1, 1, "unterminated"))
	// More cut points: every prefix of a valid statement ends early.
	for _, src := range []string{
		"CREATE INDEX",
		"CREATE INDEX i",
		"CREATE INDEX i ON",
		"CREATE INDEX i ON t",
		"CREATE INDEX i ON t(",
		"CREATE INDEX i ON t(a)",
		"CREATE INDEX i ON t(a) USING",
		"CREATE INDEX i ON t(a) USING BTREE -- no semicolon",
		"CREATE INDEX i ON t(a) USING\nHASH\n",
	} {
		expect(t, src, perr(1, 1, "unterminated"))
	}
	// After a complete statement, the cut statement reports its own start.
	src := "CREATE INDEX i ON t(a) USING HASH;\n  CREATE INDEX j ON t(b) USING"
	got, ok := parseN(t, src, 2)
	if ok {
		checkIndexResult(t, src, 0, got[0], cidx("i", "t", "a", ast.IndexHash))
		checkResult(t, src, 1, got[1], perr(2, 3, "unterminated"))
	}
}
