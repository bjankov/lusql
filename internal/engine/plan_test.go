package engine_test

import (
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// --- helpers (Step 38) ---

// planShape requires the shape every `.plan` Result has (Phase 4
// conventions): Tag TagPlan, Count 0, Columns and Rows of length 0, and Plan
// of length 0 when Err is set.
func planShape(t *testing.T, sql string, r engine.Result) {
	t.Helper()
	if r.Tag != engine.TagPlan {
		t.Fatalf("%.120q: Tag = %v, want TagPlan", sql, r.Tag)
	}
	if len(r.Columns) != 0 || len(r.Rows) != 0 || r.Count != 0 {
		t.Fatalf("%.120q: Columns=%q Rows=%d Count=%d, want len 0, len 0, 0",
			sql, r.Columns, len(r.Rows), r.Count)
	}
	if r.Err != nil && len(r.Plan) != 0 {
		t.Fatalf("%.120q: Err %v with Plan %q, want Plan len 0", sql, r.Err, r.Plan)
	}
}

func showPlan(p []string) string {
	var b strings.Builder
	for _, l := range p {
		fmt.Fprintf(&b, "\n    %q", l)
	}
	return b.String()
}

// planOK runs one `.plan` statement and requires Err nil and Plan exactly want.
func planOK(t *testing.T, e *engine.Engine, sql string, want ...string) {
	t.Helper()
	r := ex(t, e, sql)
	planShape(t, sql, r)
	if r.Err != nil {
		t.Fatalf("%.120q: unexpected error %v", sql, r.Err)
	}
	if len(r.Plan) != len(want) {
		t.Fatalf("%.120q:\nPlan:%s\nwant:%s", sql, showPlan(r.Plan), showPlan(want))
	}
	for i := range want {
		if r.Plan[i] != want[i] {
			t.Fatalf("%.120q:\nPlan:%s\nwant:%s", sql, showPlan(r.Plan), showPlan(want))
		}
	}
}

// planErr runs one `.plan` statement and requires an Err of kind E with
// Error() msg, and Plan of len 0.
func planErr[E error](t *testing.T, e *engine.Engine, sql, msg string) {
	t.Helper()
	r := ex(t, e, sql)
	planShape(t, sql, r)
	if r.Err == nil {
		t.Fatalf("%.120q: Err nil (Plan %q), want %q", sql, r.Plan, msg)
	}
	wantErr[E](t, r, engine.TagPlan, msg)
}

const usersProject = "Project users.id, users.name, users.age, users.city_id"

// planT returns an engine holding t(a INTEGER, b TEXT, c BOOLEAN) with rows,
// NULLs included.
func planT(t *testing.T) *engine.Engine {
	t.Helper()
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT, c BOOLEAN);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 'x', TRUE), (2, '', FALSE), (NULL, NULL, NULL), (3, 'L''Aquila', NULL);", 4)
	return e
}

// filterT plans `SELECT * FROM t WHERE <cond>` and requires the Filter line
// to print want.
func filterT(t *testing.T, e *engine.Engine, cond, want string) {
	t.Helper()
	planOK(t, e, ".plan SELECT * FROM t WHERE "+cond+";",
		"Project t.a, t.b, t.c", "  Filter "+want, "    SeqScan t")
}

// --- acceptance 1: battery lines 162–165 ---

func TestPlanBatteryLines162To165(t *testing.T) {
	cases := []struct {
		line   int
		filter string
	}{
		{162, "users.id = 1000"},
		{163, "users.name = 'Ada'"},
		{164, "users.age >= 30"},
		{165, "users.id > 2"},
	}
	for _, c := range cases {
		t.Run(fmt.Sprint(c.line), func(t *testing.T) {
			e := battery(t)
			planOK(t, e, batteryLine(t, c.line), usersProject, "  Filter "+c.filter, "    SeqScan users")
		})
	}
}

func TestPlanBatteryLines162To165InOneScript(t *testing.T) {
	e := battery(t)
	rs := e.Execute(batteryLines(t, 162, 165))
	if len(rs) != 4 {
		t.Fatalf("got %d results, want 4", len(rs))
	}
	filters := []string{"users.id = 1000", "users.name = 'Ada'", "users.age >= 30", "users.id > 2"}
	for i, r := range rs {
		planShape(t, "battery 162–165", r)
		want := []string{usersProject, "  Filter " + filters[i], "    SeqScan users"}
		if r.Err != nil || strings.Join(r.Plan, "\n") != strings.Join(want, "\n") {
			t.Fatalf("result %d: Err %v Plan:%s\nwant:%s", i, r.Err, showPlan(r.Plan), showPlan(want))
		}
	}
}

// --- acceptance 2: node chain, aliases, SELECT * ---

func TestPlanNoWhereNoOrderBy(t *testing.T) {
	e := battery(t)
	planOK(t, e, ".plan SELECT name, name FROM users;", "Project users.name, users.name", "  SeqScan users")
	planOK(t, e, ".plan SELECT * FROM users;", usersProject, "  SeqScan users")
	planOK(t, e, ".plan SELECT * FROM cities;", "Project cities.id, cities.name", "  SeqScan cities")
	planOK(t, e, ".plan SELECT total, id FROM orders;", "Project orders.total, orders.id", "  SeqScan orders")
}

func TestPlanAliasWhereOrderBy(t *testing.T) {
	e := battery(t)
	planOK(t, e, ".plan select u.name from users u where age > 1 order by age desc, u.name;",
		"Project u.name", "  Sort u.age DESC, u.name ASC", "    Filter u.age > 1", "      SeqScan users u")
}

func TestPlanOrderByWithoutWhere(t *testing.T) {
	e := battery(t)
	planOK(t, e, ".plan SELECT name FROM users ORDER BY id;",
		"Project users.name", "  Sort users.id ASC", "    SeqScan users")
	planOK(t, e, ".plan SELECT * FROM users ORDER BY age DESC, name ASC, id;",
		usersProject, "  Sort users.age DESC, users.name ASC, users.id ASC", "    SeqScan users")
	planOK(t, e, ".plan SELECT id FROM users u ORDER BY u.city_id DESC;",
		"Project u.id", "  Sort u.city_id DESC", "    SeqScan users u")
}

func TestPlanStarOnAliasedTable(t *testing.T) {
	e := battery(t)
	planOK(t, e, ".plan SELECT * FROM users u;",
		"Project u.id, u.name, u.age, u.city_id", "  SeqScan users u")
	planOK(t, e, ".plan SELECT * FROM users u WHERE u.age = 30 ORDER BY name;",
		"Project u.id, u.name, u.age, u.city_id", "  Sort u.name ASC", "    Filter u.age = 30", "      SeqScan users u")
}

func TestPlanQualifiedByTableNameAndFolded(t *testing.T) {
	e := battery(t)
	planOK(t, e, ".plan SELECT users.name, age FROM users WHERE users.id = 1;",
		"Project users.name, users.age", "  Filter users.id = 1", "    SeqScan users")
	planOK(t, e, ".PLAN SELECT U.NAME FROM USERS U WHERE AGE = 1 ORDER BY U.ID DESC;",
		"Project u.name", "  Sort u.id DESC", "    Filter u.age = 1", "      SeqScan users u")
	planOK(t, e, ".plan SELECT Name FROM Users;", "Project users.name", "  SeqScan users")
}

func TestPlanWhereWithoutOrderBy(t *testing.T) {
	e := battery(t)
	planOK(t, e, ".plan SELECT name FROM users WHERE age IS NULL;",
		"Project users.name", "  Filter users.age IS NULL", "    SeqScan users")
}

// D-13: `.plan` binds against the catalog as it is now.
func TestPlanRebindsAfterAlterAndDrop(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER);")
	planOK(t, e, ".plan SELECT * FROM t;", "Project t.a", "  SeqScan t")
	exOK(t, e, "ALTER TABLE t ADD COLUMN b TEXT;")
	planOK(t, e, ".plan SELECT * FROM t;", "Project t.a, t.b", "  SeqScan t")
	exOK(t, e, "DROP TABLE t; CREATE TABLE t (z BOOLEAN, y INTEGER);")
	planOK(t, e, ".plan SELECT * FROM t;", "Project t.z, t.y", "  SeqScan t")
	planErr[*dberr.BindError](t, e, ".plan SELECT a FROM t;", `bind error: column "a" does not exist`)
}

func TestPlanInScriptWithOtherStatements(t *testing.T) {
	e := engine.New()
	rs := e.Execute("CREATE TABLE t (a INTEGER); .plan SELECT * FROM t; ALTER TABLE t ADD COLUMN b TEXT; " +
		".plan SELECT b FROM t WHERE a = 1; .exit; .plan SELECT * FROM t;")
	if len(rs) != 5 {
		t.Fatalf("got %d results, want 5", len(rs))
	}
	for i, want := range [][]string{
		1: {"Project t.a", "  SeqScan t"},
		3: {"Project t.b", "  Filter t.a = 1", "    SeqScan t"},
	} {
		if want == nil {
			continue
		}
		planShape(t, "script", rs[i])
		if rs[i].Err != nil || strings.Join(rs[i].Plan, "\n") != strings.Join(want, "\n") {
			t.Fatalf("result %d: Err %v Plan:%s\nwant:%s", i, rs[i].Err, showPlan(rs[i].Plan), showPlan(want))
		}
	}
	if rs[4].Tag != engine.TagExit {
		t.Fatalf("result 4: Tag %v, want TagExit", rs[4].Tag)
	}
}

// --- acceptance 3: literals and predicates ---

func TestPlanLiteralsAndPredicates(t *testing.T) {
	e := planT(t)
	for _, c := range [][2]string{
		{"a = -9223372036854775808", "t.a = -9223372036854775808"},
		{"a = 9223372036854775807", "t.a = 9223372036854775807"},
		{"a = 0", "t.a = 0"},
		{"a = -5", "t.a = -5"},
		{"a = 007", "t.a = 7"},
		{"b = 'L''Aquila'", "t.b = 'L''Aquila'"},
		{"b = ''", "t.b = ''"},
		{"b = ''''", "t.b = ''''"},
		{"b = 'it''s ''q'''", "t.b = 'it''s ''q'''"},
		{"b = 'a;--b'", "t.b = 'a;--b'"},
		{`b = 'a\nb'`, `t.b = 'a\nb'`},
		{"b = 'é \t x'", "t.b = 'é \t x'"},
		{"b = 'MiXeD'", "t.b = 'MiXeD'"},
		{"c = true", "t.c = TRUE"},
		{"c <> false", "t.c <> FALSE"},
		{"c = True", "t.c = TRUE"},
		{"a = null", "t.a = NULL"},
		{"NULL = b", "NULL = t.b"},
		{"b is not null", "t.b IS NOT NULL"},
		{"a is null", "t.a IS NULL"},
		{"a IS  NOT\nNULL", "t.a IS NOT NULL"},
		{"a between 1 and 2", "t.a BETWEEN 1 AND 2"},
		{"b BETWEEN '' AND 'z'", "t.b BETWEEN '' AND 'z'"},
		{"NULL BETWEEN 1 AND 'x'", "NULL BETWEEN 1 AND 'x'"},
		{"a = 1", "t.a = 1"},
		{"a <> 1", "t.a <> 1"},
		{"a < 1", "t.a < 1"},
		{"a <= 1", "t.a <= 1"},
		{"a > 1", "t.a > 1"},
		{"a >= 1", "t.a >= 1"},
		{"a=1", "t.a = 1"},
		{"a<>1", "t.a <> 1"},
		{"a  >=\t1", "t.a >= 1"},
		{"1 = a", "1 = t.a"},
		{"'x' < b", "'x' < t.b"},
		{"a = a", "t.a = t.a"},
		{"T.A = 1", "t.a = 1"},
		{"(c)", "t.c"},
		{"((c))", "t.c"},
		{"c", "t.c"},
		{"(NULL)", "NULL"},
		{"NULL", "NULL"},
		{"TRUE", "TRUE"},
		{"false", "FALSE"},
		{"NULL IS NULL", "NULL IS NULL"},
		{"1 = 1", "1 = 1"},
		{"(a) = (1)", "t.a = 1"},
	} {
		filterT(t, e, c[0], c[1])
	}
}

// A newline inside a TEXT literal stays inside its Plan element.
func TestPlanNewlineInLiteralStaysInOneElement(t *testing.T) {
	e := planT(t)
	filterT(t, e, "b = 'x\ny'", "t.b = 'x\ny'")
	filterT(t, e, "b = '\r\n'", "t.b = '\r\n'")
}

func TestPlanAliasQualifiesFilterColumns(t *testing.T) {
	e := planT(t)
	planOK(t, e, ".plan SELECT a FROM t q WHERE b = 'x' AND q.c;",
		"Project q.a", "  Filter q.b = 'x' AND q.c", "    SeqScan t q")
}

// --- acceptance 4: parentheses ---

func TestPlanParenthesesBatteryLines91And92(t *testing.T) {
	e := battery(t)
	planOK(t, e, ".plan "+batteryLine(t, 91), usersProject,
		"  Filter users.age = 40 OR users.age = 30 AND users.city_id = 10", "    SeqScan users")
	planOK(t, e, ".plan "+batteryLine(t, 92), usersProject,
		"  Filter (users.age = 40 OR users.age = 30) AND users.city_id = 10", "    SeqScan users")
}

func TestPlanParentheses(t *testing.T) {
	e := planT(t)
	for _, c := range [][2]string{
		// From the acceptance line.
		{"a = 1 AND (b = 'x' AND c)", "t.a = 1 AND t.b = 'x' AND t.c"},
		{"(a = 1 OR b = 'x') OR c", "t.a = 1 OR t.b = 'x' OR t.c"},
		{"a = 1 OR (b = 'x' AND c)", "t.a = 1 OR t.b = 'x' AND t.c"},
		{"(a = 1) = TRUE", "(t.a = 1) = TRUE"},
		{"(a IS NULL) IS NULL", "(t.a IS NULL) IS NULL"},
		{"c = (a BETWEEN 1 AND 2)", "t.c = (t.a BETWEEN 1 AND 2)"},
		{"c BETWEEN (a = 1) AND (a = 2 OR c)", "t.c BETWEEN (t.a = 1) AND (t.a = 2 OR t.c)"},
		{"(c AND c) IS NULL", "(t.c AND t.c) IS NULL"},
		// The same rule: an OR under AND, on either side.
		{"(a = 1 OR c) AND c", "(t.a = 1 OR t.c) AND t.c"},
		{"c AND (a = 1 OR c)", "t.c AND (t.a = 1 OR t.c)"},
		{"(a = 1 OR c) AND (b = 'x' OR c)", "(t.a = 1 OR t.c) AND (t.b = 'x' OR t.c)"},
		// AND under OR, AND under AND, OR under OR: no parentheses.
		{"(a = 1 AND c) OR c", "t.a = 1 AND t.c OR t.c"},
		{"(a = 1 AND c) AND c", "t.a = 1 AND t.c AND t.c"},
		{"a = 1 OR (b = 'x' OR c)", "t.a = 1 OR t.b = 'x' OR t.c"},
		{"(c AND c) OR (c AND c)", "t.c AND t.c OR t.c AND t.c"},
		// Comparisons, IS and BETWEEN under AND/OR: no parentheses.
		{"(a = 1) AND (b IS NULL)", "t.a = 1 AND t.b IS NULL"},
		{"(a BETWEEN 1 AND 2) OR (c)", "t.a BETWEEN 1 AND 2 OR t.c"},
		{"c AND a BETWEEN 1 AND 2", "t.c AND t.a BETWEEN 1 AND 2"},
		{"a IS NULL AND b IS NOT NULL OR c", "t.a IS NULL AND t.b IS NOT NULL OR t.c"},
		// Anything but a column or literal under a comparison, IS or BETWEEN.
		{"c = ((a = 1))", "t.c = (t.a = 1)"},
		{"(a = 1) = (b = 'x')", "(t.a = 1) = (t.b = 'x')"},
		{"NULL = (c AND c)", "NULL = (t.c AND t.c)"},
		{"c <> (c OR c)", "t.c <> (t.c OR t.c)"},
		{"c = (b IS NOT NULL)", "t.c = (t.b IS NOT NULL)"},
		{"(c = c) IS NOT NULL", "(t.c = t.c) IS NOT NULL"},
		{"(c OR c) IS NULL", "(t.c OR t.c) IS NULL"},
		{"(a BETWEEN 1 AND 2) IS NULL", "(t.a BETWEEN 1 AND 2) IS NULL"},
		{"(a BETWEEN 1 AND 2) BETWEEN c AND c", "(t.a BETWEEN 1 AND 2) BETWEEN t.c AND t.c"},
		{"c BETWEEN (b IS NULL) AND TRUE", "t.c BETWEEN (t.b IS NULL) AND TRUE"},
		{"c BETWEEN FALSE AND (c AND c)", "t.c BETWEEN FALSE AND (t.c AND t.c)"},
		{"(c AND (a = 1 OR c)) = FALSE", "(t.c AND (t.a = 1 OR t.c)) = FALSE"},
	} {
		filterT(t, e, c[0], c[1])
	}
}

// --- acceptance 5: printing keeps the meaning ---

// planFilterText plans `SELECT * FROM t WHERE <cond>` over wGen's table and
// returns the text after "Filter ".
func planFilterText(t *testing.T, e *engine.Engine, cond string) string {
	t.Helper()
	sql := ".plan SELECT * FROM t WHERE " + cond + ";"
	r := ex(t, e, sql)
	planShape(t, sql, r)
	if r.Err != nil {
		t.Fatalf("%.300s: unexpected error %v", sql, r.Err)
	}
	if len(r.Plan) != 3 || r.Plan[0] != "Project t.id, t.k, t.s, t.f" ||
		!strings.HasPrefix(r.Plan[1], "  Filter ") || r.Plan[2] != "    SeqScan t" {
		t.Fatalf("%.300s:\nPlan:%s", sql, showPlan(r.Plan))
	}
	return strings.TrimPrefix(r.Plan[1], "  Filter ")
}

func TestPlanRandomFiltersKeepMeaning(t *testing.T) {
	rng := rand.New(rand.NewSource(38))
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, k INTEGER, s TEXT, f BOOLEAN);")
	ks := []string{"NULL", "-5", "-1", "0", "1", "2", "5", "-9223372036854775808", "9223372036854775807"}
	ss := []string{"NULL", "''", "'a'", "'ab'", "'B'", "'it''s'", "'zz'", "'é'"}
	fs := []string{"NULL", "TRUE", "FALSE"}
	var lits []string
	for i := 0; i < 60; i++ {
		lits = append(lits, fmt.Sprintf("(%d, %s, %s, %s)", i, ks[rng.Intn(len(ks))], ss[rng.Intn(len(ss))], fs[rng.Intn(len(fs))]))
	}
	insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(lits, ", ")+";", 60)

	g := &wGen{
		t:     t,
		rng:   rng,
		ints:  []int64{-5, -1, 0, 1, 2, 5, 30, -9223372036854775808, 9223372036854775807},
		texts: []string{"", "a", "ab", "B", "it's", "zz", "é", "''"},
		seen:  map[string]int{},
	}
	partial, rewritten := 0, 0
	for q := 0; q < 500; q++ {
		x := g.boolean(3)
		orig := selectOK(t, e, "SELECT * FROM t WHERE "+x.sql+";")
		printed := planFilterText(t, e, x.sql)
		if printed != x.sql {
			rewritten++
		}
		again := selectOK(t, e, "SELECT * FROM t WHERE "+printed+";")
		if len(again.Rows) != len(orig.Rows) {
			t.Fatalf("query %d:\noriginal: %s (%d rows)\nprinted:  %s (%d rows)",
				q, x.sql, len(orig.Rows), printed, len(again.Rows))
		}
		wantRows(t, again.Rows, orig.Rows...)
		if len(orig.Rows) > 0 && len(orig.Rows) < 60 {
			partial++
		}
	}
	for _, form := range []string{"and", "or", "op =", "op <>", "op <", "op <=", "op >", "op >=",
		" IS NULL", " IS NOT NULL", "between", "paren", "col id", "col k", "col s", "col f",
		"lit int", "lit text", "lit bool", "null"} {
		if g.seen[form] == 0 {
			t.Errorf("generator never produced %q", form)
		}
	}
	if partial < 100 {
		t.Errorf("only %d of 500 queries match some but not all rows", partial)
	}
	if rewritten < 300 {
		t.Errorf("only %d of 500 printed filters differ from the input text", rewritten)
	}
}

// --- acceptance 6: nothing is executed or changed ---

func TestPlanDoesNotDependOnOrChangeRows(t *testing.T) {
	const ddl = "CREATE TABLE t (id INTEGER, s TEXT, f BOOLEAN);"
	empty := engine.New()
	exOK(t, empty, ddl)
	full := engine.New()
	exOK(t, full, ddl)
	var want [][]value.Value
	for start := 0; start < 1000; start += 100 {
		var lits []string
		for i := start; i < start+100; i++ {
			s := pattern(100, i)
			lits = append(lits, fmt.Sprintf("(%d, '%s', %v)", i, s, i%2 == 0))
			want = append(want, row(I(int64(i)), S(s), B(i%2 == 0)))
		}
		insertOK(t, full, "INSERT INTO t VALUES "+strings.Join(lits, ", ")+";", 100)
	}
	for _, q := range []string{
		".plan SELECT * FROM t;",
		".plan SELECT s FROM t WHERE id > 500;",
		".plan SELECT id FROM t ORDER BY s DESC;",
		".plan SELECT * FROM t x WHERE f AND x.id BETWEEN 1 AND 10 ORDER BY id;",
		".plan SELECT * FROM t WHERE id = 'x';",
		".plan SELECT nope FROM t;",
	} {
		re := ex(t, empty, q)
		rf := ex(t, full, q)
		planShape(t, q, re)
		planShape(t, q, rf)
		if strings.Join(re.Plan, "\n") != strings.Join(rf.Plan, "\n") || fmt.Sprint(re.Err) != fmt.Sprint(rf.Err) {
			t.Fatalf("%s:\nempty: Err %v Plan:%s\nfull:  Err %v Plan:%s", q, re.Err, showPlan(re.Plan), rf.Err, showPlan(rf.Plan))
		}
	}
	planOK(t, full, ".plan SELECT * FROM t x WHERE f AND x.id BETWEEN 1 AND 10 ORDER BY id;",
		"Project x.id, x.s, x.f", "  Sort x.id ASC", "    Filter x.f AND x.id BETWEEN 1 AND 10", "      SeqScan t x")
	r := selectAll(t, full, "t")
	wantRows(t, r.Rows, want...)
	r = selectAll(t, empty, "t")
	wantRows(t, r.Rows)
}

// `.plan` never runs its SELECT, so planning a table changes nothing that a
// later statement in the same script sees.
func TestPlanLeavesLaterStatementsUnaffected(t *testing.T) {
	e := battery(t)
	rs := e.Execute(".plan SELECT * FROM users WHERE age = 30; DELETE FROM users WHERE age = 30; " +
		".plan SELECT * FROM users WHERE age = 30; SELECT * FROM users;")
	if len(rs) != 4 {
		t.Fatalf("got %d results, want 4", len(rs))
	}
	for _, i := range []int{0, 2} {
		planShape(t, "script", rs[i])
		want := []string{usersProject, "  Filter users.age = 30", "    SeqScan users"}
		if rs[i].Err != nil || strings.Join(rs[i].Plan, "\n") != strings.Join(want, "\n") {
			t.Fatalf("result %d: Err %v Plan:%s", i, rs[i].Err, showPlan(rs[i].Plan))
		}
	}
	if rs[1].Err != nil || rs[1].Count != 2 {
		t.Fatalf("DELETE: Err %v Count %d, want nil, 2", rs[1].Err, rs[1].Count)
	}
	wantRows(t, rs[3].Rows, uBen, uCy)
}

// D-41: `.plan` takes the read lock, so it runs alongside writers without a
// data race.
func TestPlanConcurrentWithWriters(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT);")
	var wg sync.WaitGroup
	errs := make(chan string, 16)
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				rs := e.Execute(fmt.Sprintf("INSERT INTO t VALUES (%d, '%s');", w*100+i, pattern(100, i)))
				if len(rs) != 1 || rs[0].Err != nil {
					errs <- fmt.Sprintf("insert: %+v", rs)
					return
				}
			}
		}(w)
	}
	want := "Project t.s\n  Sort t.id DESC\n    Filter t.id > 3\n      SeqScan t"
	for p := 0; p < 4; p++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				rs := e.Execute(".plan SELECT s FROM t WHERE id > 3 ORDER BY id DESC;")
				if len(rs) != 1 || rs[0].Err != nil || strings.Join(rs[0].Plan, "\n") != want {
					errs <- fmt.Sprintf("plan: %+v", rs)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
	if r := selectAll(t, e, "t"); len(r.Rows) != 50 {
		t.Fatalf("got %d rows, want 50", len(r.Rows))
	}
}

// --- acceptance 7: errors ---

func TestPlanErrors(t *testing.T) {
	e := battery(t)
	planErr[*dberr.BindError](t, e, ".plan SELECT * FROM nope;", `bind error: table "nope" does not exist`)
	planErr[*dberr.BindError](t, e, ".plan SELECT nope FROM users;", `bind error: column "nope" does not exist`)
	planErr[*dberr.TypeError](t, e, ".plan SELECT * FROM users WHERE age > 'hi';", "type error: cannot compare INTEGER with TEXT")
	planErr[*dberr.ExecError](t, e, batteryLines(t, 166, 167), "exec error: joins are not supported yet")
}

// The Err of `.plan` is the one its SELECT gives, whatever the error and
// wherever it is.
func TestPlanErrorsMatchSelect(t *testing.T) {
	full := battery(t)
	empty := engine.New()
	exOK(t, empty, batteryLines(t, 39, 41))
	for _, sel := range []string{
		"SELECT * FROM nope",
		"SELECT nope FROM nope WHERE 1",
		"SELECT nope FROM users",
		"SELECT u.nope FROM users u",
		"SELECT x.name FROM users",
		"SELECT users.name FROM users u",
		"SELECT name FROM users ORDER BY nope",
		"SELECT name FROM users u ORDER BY users.age",
		"SELECT * FROM users WHERE nope = 1",
		"SELECT * FROM users u WHERE users.age = 30",
		"SELECT * FROM users WHERE age > 'hi'",
		"SELECT * FROM users WHERE 'x' = 1",
		"SELECT * FROM users WHERE age",
		"SELECT * FROM users WHERE (name)",
		"SELECT * FROM users WHERE age IS NULL AND name",
		"SELECT * FROM users WHERE 1 OR age IS NULL",
		"SELECT * FROM users WHERE FALSE AND age > 'hi'",
		"SELECT * FROM users WHERE age BETWEEN 'a' AND 5",
		"SELECT * FROM users WHERE (age = 30) = 1",
		"SELECT nope FROM users WHERE age > 'hi'",
		"SELECT * FROM users WHERE age > 'hi' ORDER BY nope",
		"SELECT * FROM users WHERE nope = 1 AND age > 'hi'",
		"SELECT name FROM users JOIN c ON 1 WHERE age > 'hi'",
		"SELECT nope FROM nope JOIN x ON a = b",
		batteryLine(t, 215),
	} {
		sel = strings.TrimSuffix(strings.TrimSpace(sel), ";")
		if i := strings.Index(sel, ";"); i >= 0 {
			sel = sel[:i]
		}
		for name, e := range map[string]*engine.Engine{"fixture": full, "empty": empty} {
			s := ex(t, e, sel+";")
			if s.Err == nil {
				t.Fatalf("%s %q: SELECT gave no error", name, sel)
			}
			p := ex(t, e, ".plan "+sel+";")
			planShape(t, sel, p)
			if p.Err == nil {
				t.Fatalf("%s .plan %q: Err nil (Plan %q), want %v", name, sel, p.Plan, s.Err)
			}
			if fmt.Sprintf("%T", p.Err) != fmt.Sprintf("%T", s.Err) || p.Err.Error() != s.Err.Error() {
				t.Fatalf("%s .plan %q: Err %v (%T), want %v (%T)", name, sel, p.Err, p.Err, s.Err, s.Err)
			}
		}
	}
}

func TestPlanErrorLeavesEngineUsable(t *testing.T) {
	e := battery(t)
	rs := e.Execute(".plan SELECT * FROM users WHERE age > 'hi'; .plan SELECT name FROM users WHERE id = 3; " +
		"SELECT name FROM users WHERE id = 3;")
	if len(rs) != 3 {
		t.Fatalf("got %d results, want 3", len(rs))
	}
	planShape(t, "script", rs[0])
	planShape(t, "script", rs[1])
	if rs[0].Err == nil || rs[1].Err != nil {
		t.Fatalf("Errs %v, %v; want TypeError, nil", rs[0].Err, rs[1].Err)
	}
	want := "Project users.name\n  Filter users.id = 3\n    SeqScan users"
	if got := strings.Join(rs[1].Plan, "\n"); got != want {
		t.Fatalf("Plan:%s", showPlan(rs[1].Plan))
	}
	wantRows(t, rs[2].Rows, row(S("Cy")))
}
