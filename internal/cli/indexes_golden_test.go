package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lusql/internal/cli"
	"lusql/internal/engine"
)

// Step 55, acceptance 1: indexes.sql through one Execute call with Format
// concatenated, and through Run in script mode, gives exactly indexes.out.
// (TestGolden and TestRunScriptGolden glob it too; this test makes sure the
// file exists, so it cannot drop out of their globs unnoticed.)
func TestIndexesGolden(t *testing.T) {
	sql, err := os.ReadFile(filepath.Join("testdata", "indexes.sql"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "indexes.out"))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i, r := range engine.New().Execute(string(sql)) {
		s, err := cli.Format(r)
		if err != nil {
			t.Fatalf("result %d: Format error %v", i, err)
		}
		b.WriteString(s)
	}
	if got := b.String(); got != string(want) {
		t.Fatalf("Execute+Format output differs from indexes.out\n%s", firstDiff(got, string(want)))
	}
	got, err := run(t, engine.New(), string(sql), false)
	if err != nil {
		t.Fatalf("Run error %v, want nil", err)
	}
	if got != string(want) {
		t.Fatalf("Run output differs from indexes.out\n%s", firstDiff(got, string(want)))
	}
}

// Step 55, acceptance 2: indexes.sql starts with battery lines 39–44 and
// 153–154, and indexes.out covers what the step lists.
func TestIndexesGoldenCoverage(t *testing.T) {
	sqlb, err := os.ReadFile(filepath.Join("testdata", "indexes.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sql := string(sqlb)
	battery, err := os.ReadFile(filepath.Join("..", "..", "acceptance", "battery.sql"))
	if err != nil {
		t.Fatal(err)
	}
	bl := strings.Split(string(battery), "\n")
	head := strings.Join(bl[38:44], "\n") + "\n" + strings.Join(bl[152:154], "\n") + "\n"
	if !strings.HasPrefix(sql, head) {
		t.Fatalf("indexes.sql does not start with battery lines 39-44 and 153-154:\n%s", head)
	}
	stmt := func(n int) string {
		s := strings.TrimSpace(strings.SplitN(bl[n-1], "--", 2)[0])
		return strings.TrimSuffix(s, ";")
	}
	// Battery lines 156–160 and 185–188, the SELECTs with an ORDER BY added.
	for _, n := range []int{156, 157, 158, 159, 160, 185, 186, 188} {
		if !strings.Contains(sql, stmt(n)+" ORDER BY ") {
			t.Errorf("indexes.sql lacks battery line %d %q with an ORDER BY", n, stmt(n))
		}
	}
	if !strings.Contains(sql, stmt(187)+";") {
		t.Errorf("indexes.sql lacks battery line 187 %q", stmt(187))
	}
	// `.plan` of battery lines 162–166.
	for _, n := range []int{162, 163, 164, 165, 166} {
		if !strings.Contains(sql, stmt(n)) {
			t.Errorf("indexes.sql lacks battery line %d %q", n, stmt(n))
		}
	}

	outb, err := os.ReadFile(filepath.Join("testdata", "indexes.out"))
	if err != nil {
		t.Fatal(err)
	}
	o := string(outb)
	usersProject := "Project users.id, users.name, users.age, users.city_id\n"
	for what, s := range map[string]string{
		"line 162":           usersProject + "  IndexScan users USING idx_users_id (HASH): users.id = 1000\n",
		"line 163":           usersProject + "  Filter users.name = 'Ada'\n    SeqScan users\n",
		"line 164":           usersProject + "  IndexScan users USING idx_users_age (BTREE): users.age >= 30\n",
		"line 165":           usersProject + "  Filter users.id > 2\n    SeqScan users\n",
		"line 166":           "Project u.name, o.total\n  NestedLoopJoin\n    SeqScan orders o\n    IndexScan users u USING idx_users_id (HASH): u.id = o.user_id\n",
		"hash = with Filter": "  Filter users.age > 20\n    IndexScan users USING idx_users_id (HASH): users.id = 3\n",
		"btree = with range": "    Filter users.age > 20\n      IndexScan users USING idx_users_age (BTREE): users.age = 30\n",
		"merged range":       "  Filter users.name <> 'x'\n    IndexScan users USING idx_users_age (BTREE): users.age > 20 AND users.age < 40\n",
		"BETWEEN":            "  IndexScan users USING idx_users_age (BTREE): users.age BETWEEN 20 AND 40\n",
		"literal first":      "  IndexScan users USING idx_users_age (BTREE): users.age > 30\n",
		"top OR":             "  Filter users.id = 1 OR users.id = 2\n    SeqScan users\n",
		"IS NULL":            "  Filter users.age IS NULL\n    SeqScan users\n",
		"join, ON left":      "  NestedLoopJoin o.total > 10\n    SeqScan orders o\n    IndexScan users u USING idx_users_id (HASH): u.id = o.user_id\n",
		"line 187-188":       "DELETE 1\nid | name | age | city_id\n---+------+-----+--------\n(0 rows)\n",
		"line 186":           "1000 | Zed  | 31  | NULL\n(1 row)\n",
	} {
		if !strings.Contains(o, s) {
			t.Errorf("indexes.out lacks %s: %q", what, s)
		}
	}
	// Step 54's reorder: users is written first, yet goes inner.
	if !strings.Contains(sql, ".plan SELECT u.name, o.total FROM users u JOIN orders o ON o.user_id = u.id;") {
		t.Errorf("indexes.sql lacks the join Step 54 reorders")
	}
	lines := strings.Split(o, "\n")
	count := func(s string) int {
		n := 0
		for _, l := range lines {
			if l == s {
				n++
			}
		}
		return n
	}
	for _, s := range []string{
		`exec error: index "idx_users_id" already exists`,
		`exec error: table "users" already exists`,
		`exec error: index "idx_users_age" already exists`,
		`bind error: table "nope" does not exist`,
		`bind error: column "nope" does not exist`,
	} {
		if count(s) == 0 {
			t.Errorf("indexes.out has no line %q", s)
		}
	}
	// The key-size error from CREATE INDEX, INSERT and UPDATE.
	if n := count(`exec error: index row size 1313 exceeds maximum 1312 for index "big_s"`); n != 3 {
		t.Errorf("indexes.out has %d key-size error lines, want 3 (CREATE INDEX, INSERT, UPDATE)", n)
	}
	for _, s := range []string{"CREATE INDEX big_s ON big(s) USING BTREE;", "INSERT INTO big VALUES (2, '", "UPDATE big SET s = '"} {
		if !strings.Contains(sql, s) {
			t.Errorf("indexes.sql lacks %q", s)
		}
	}
	// DROP TABLE of an indexed table, then CREATE TABLE under its index's name.
	if !strings.Contains(sql, "DROP TABLE big;\nCREATE TABLE big_s (a INTEGER);\n") ||
		!strings.Contains(o, "DROP TABLE\nCREATE TABLE\n") {
		t.Errorf("indexes.sql/indexes.out lack DROP TABLE big followed by CREATE TABLE big_s")
	}
	if strings.Contains(o, "not supported yet") {
		t.Errorf("indexes.out contains a Phase 4 'not supported yet' error")
	}
}
