package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lusql/internal/cli"
	"lusql/internal/engine"
)

// Step 45, acceptance 1: joins.sql through one Execute call with Format
// concatenated, and through Run in script mode, gives exactly joins.out.
// (TestGolden and TestRunScriptGolden glob it too; this test makes sure the
// file exists, so it cannot drop out of their globs unnoticed.)
func TestJoinsGolden(t *testing.T) {
	sql, err := os.ReadFile(filepath.Join("testdata", "joins.sql"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "joins.out"))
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
		t.Fatalf("Execute+Format output differs from joins.out\n%s", firstDiff(got, string(want)))
	}
	got, err := run(t, engine.New(), string(sql), false)
	if err != nil {
		t.Fatalf("Run error %v, want nil", err)
	}
	if got != string(want) {
		t.Fatalf("Run output differs from joins.out\n%s", firstDiff(got, string(want)))
	}
}

// Step 45, acceptance 2: joins.sql starts with battery lines 39–44, and
// joins.out covers what the step lists.
func TestJoinsGoldenCoverage(t *testing.T) {
	sql, err := os.ReadFile(filepath.Join("testdata", "joins.sql"))
	if err != nil {
		t.Fatal(err)
	}
	battery, err := os.ReadFile(filepath.Join("..", "..", "acceptance", "battery.sql"))
	if err != nil {
		t.Fatal(err)
	}
	fixture := strings.Join(strings.Split(string(battery), "\n")[38:44], "\n") + "\n"
	if !strings.HasPrefix(string(sql), fixture) {
		t.Fatalf("joins.sql does not start with battery lines 39-44:\n%s", fixture)
	}
	// Every battery line 112–139 statement is there (first line of each).
	for _, n := range []int{112, 115, 119, 122, 126, 131, 135, 139} {
		first := strings.Split(string(battery), "\n")[n-1]
		first = strings.TrimSpace(strings.SplitN(first, "--", 2)[0])
		first = strings.TrimSuffix(first, ";")
		if !strings.Contains(string(sql), first) {
			t.Errorf("joins.sql lacks battery line %d %q", n, first)
		}
	}

	out, err := os.ReadFile(filepath.Join("testdata", "joins.out"))
	if err != nil {
		t.Fatal(err)
	}
	o := string(out)
	lines := strings.Split(o, "\n")
	hasLine := func(s string) {
		t.Helper()
		for _, l := range lines {
			if l == s {
				return
			}
		}
		t.Errorf("joins.out has no line %q", s)
	}
	for _, s := range []string{
		"name | name\n-----+-------\nAda  | Zagreb\nBen  | Zagreb\nCy   | Split\n(3 rows)\n",
		"name | name\n-----+-----\n(0 rows)\n",
		"Project u.name, o.total\n  NestedLoopJoin o.user_id = u.id\n    SeqScan orders o\n    SeqScan users u\n",
		"Project u.name, c.name, o.total\n  NestedLoopJoin u.city_id = c.id\n    NestedLoopJoin o.user_id = u.id\n" +
			"      SeqScan users u\n      SeqScan orders o\n    SeqScan cities c\n",
	} {
		if !strings.Contains(o, s) {
			t.Errorf("joins.out lacks %q", s)
		}
	}
	hasLine("id | name | age  | city_id | id | name")
	hasLine("2  | Ben  | NULL | 10      | 10 | Zagreb")
	// The header exactly as the step writes it, with a NULL below it.
	if !strings.Contains(o, "id | name | age | city_id | id | name\n---+------+-----+---------+----+-----\n3  | Cy   | 40  | 20      | 60 | NULL\n(1 row)\n") {
		t.Errorf("joins.out lacks the unpadded SELECT * header block with a NULL")
	}
	hasLine("    NestedLoopJoin")
	hasLine(`bind error: column "name" is ambiguous`)
	hasLine(`bind error: table name "u" specified more than once`)
	hasLine(`type error: argument of ON must be BOOLEAN, not INTEGER`)
	hasLine(`bind error: unknown table or alias "o"`)
	if !strings.Contains(string(sql), "JOIN notes") || !strings.Contains(o, "id | note | id | name | age | city_id\n") {
		t.Errorf("joins.sql/joins.out lack a join with the empty table notes")
	}
	if strings.Contains(o, "joins are not supported yet") {
		t.Errorf("joins.out contains the Phase 4 joins error")
	}
}
