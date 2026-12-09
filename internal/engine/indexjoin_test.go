package engine_test

import (
	"fmt"
	"math/rand"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"lusql/internal/engine"
	"lusql/internal/value"
)

// Step 53: index nested loop on an indexed inner join column.
//
// Every plan asserted here uses a setup where Phase 5's order (row count
// descending, then written order) already puts each table Step 54 counts as
// reachable after each table it doesn't, except
// TestIndexNestedLoopOuterColumnOnlyIndexed, which Step 54 supersedes. Results
// are compared as multisets (Phase 4 result-order rule) against the
// reference: the same SELECT with each ON written `ON (<on>) = TRUE`, which no
// index serves (its own `.plan` is checked to hold no IndexScan).

// --- helpers (Step 53) ---

// ijQ is a SELECT with JOINs: head is `SELECT … FROM <table>`, each join is
// {table reference, ON}, and tail is “ or ` WHERE …` (without `;`).
type ijQ struct {
	head  string
	joins [][2]string
	tail  string
}

func (q ijQ) sql(ref bool) string {
	var b strings.Builder
	b.WriteString(q.head)
	for _, j := range q.joins {
		on := j[1]
		if ref {
			on = "(" + on + ") = TRUE"
		}
		b.WriteString(" JOIN " + j[0] + " ON " + on)
	}
	return b.String() + q.tail + ";"
}

func ijJ(table, on string) [2]string { return [2]string{table, on} }

// ijSame runs q and its reference and requires the same Columns and the same
// rows as a multiset; it returns the rows.
func ijSame(t *testing.T, e *engine.Engine, q ijQ) [][]value.Value {
	t.Helper()
	sql, ref := q.sql(false), q.sql(true)
	for _, l := range isPlanText(t, e, ref) {
		if strings.Contains(l, "IndexScan") {
			t.Fatalf("test bug: reference %.200q plans an IndexScan: %q", ref, l)
		}
	}
	got := selectOK(t, e, sql)
	want := selectOK(t, e, ref)
	if got.Count != len(got.Rows) {
		t.Fatalf("%.200q: Count = %d, len(Rows) = %d", sql, got.Count, len(got.Rows))
	}
	wantColumns(t, got.Columns, want.Columns...)
	if msg := sameRows(got.Rows, want.Rows); msg != "" {
		t.Fatalf("%.200q vs its reference: %s", sql, msg)
	}
	return got.Rows
}

// ijCheck requires `.plan` of q to print exactly plan and q to return what
// its reference returns; it returns the rows.
func ijCheck(t *testing.T, e *engine.Engine, q ijQ, plan ...string) [][]value.Value {
	t.Helper()
	planOK(t, e, ".plan "+q.sql(false), plan...)
	return ijSame(t, e, q)
}

// ijWant requires rows to equal want as a multiset.
func ijWant(t *testing.T, what string, rows [][]value.Value, want ...[]value.Value) {
	t.Helper()
	if msg := sameRows(rows, want); msg != "" {
		t.Fatalf("%s: %s", what, msg)
	}
}

// ijEngine is the battery fixture (lines 39–44) with the given statements run.
func ijEngine(t *testing.T, stmts ...string) *engine.Engine {
	t.Helper()
	e := battery(t)
	for _, s := range stmts {
		exOK(t, e, s)
	}
	return e
}

func ijRows(rows ...[]value.Value) [][]value.Value { return rows }

const (
	ijP166  = "Project u.name, o.total"
	ijSeqO  = "    SeqScan orders o"
	ijSeqU  = "    SeqScan users u"
	ijIdxID = "    IndexScan users u USING idx_users_id (HASH): u.id = o.user_id"
)

// ijOU is `SELECT <sel> FROM orders o JOIN users u ON <on>`.
func ijOU(sel, on string) ijQ {
	return ijQ{head: "SELECT " + sel + " FROM orders o", joins: [][2]string{ijJ("users u", on)}}
}

// line166Rows are battery line 166's rows without `.plan`.
func line166Rows() [][]value.Value {
	return ijRows(row(S("Ada"), I(50)), row(S("Ada"), I(20)), row(S("Cy"), I(99)), row(S("Zoe"), I(5)))
}

// --- acceptance 1: battery line 166 ---

func TestIndexNestedLoopBatteryLine166(t *testing.T) {
	e := batteryIndexed(t)
	rcAll(t, e, map[string]int{"orders": 4, "users": 4})
	line := batteryLines(t, 166, 167)
	planOK(t, e, line, ijP166, "  NestedLoopJoin", ijSeqO, ijIdxID)

	sel := strings.TrimPrefix(line, ".plan ")
	if sel == line {
		t.Fatalf("test bug: line 166 %q has no .plan prefix", line)
	}
	r := selectOK(t, e, sel)
	wantColumns(t, r.Columns, "name", "total")
	ijWant(t, "line 166 without .plan", r.Rows, line166Rows()...)
	rows := ijSame(t, e, ijOU("u.name, o.total", "o.user_id = u.id"))
	ijWant(t, "line 166's query", rows, line166Rows()...)

	// The whole battery up to line 166 in one script gives the same plan.
	rs := e.Execute(batteryLines(t, 166, 167) + "\n" + sel)
	if len(rs) != 2 || rs[0].Err != nil || rs[1].Err != nil {
		t.Fatalf("plan and select in one script: %+v", rs)
	}
	ijWant(t, "line 166 after its plan", rs[1].Rows, line166Rows()...)
}

// --- acceptance 2: the choice among usable conjuncts ---

func TestIndexNestedLoopChoiceHashBeforeBTree(t *testing.T) {
	q := ijOU("u.name", "o.user_id = u.id AND o.total = u.age")
	e := ijEngine(t, "CREATE INDEX bu_id ON users(id) USING BTREE;", "CREATE INDEX hu_age ON users(age) USING HASH;")
	hashPlan := []string{"Project u.name", "  NestedLoopJoin o.user_id = u.id", ijSeqO,
		"    IndexScan users u USING hu_age (HASH): u.age = o.total"}
	ijCheck(t, e, q, hashPlan...)
	// Orders whose total is their user's age: the join returns them.
	insertOK(t, e, "INSERT INTO orders VALUES (5, 1, 30), (6, 3, 30), (7, 1000, 30), (8, 2, 30);", 4)
	rows := ijCheck(t, e, q, hashPlan...)
	ijWant(t, "after INSERT", rows, row(S("Ada")), row(S("Zoe")))

	// With hu_age dropped from the setup, the B+ tree on id is used.
	e = ijEngine(t, "CREATE INDEX bu_id ON users(id) USING BTREE;")
	btreePlan := []string{"Project u.name", "  NestedLoopJoin o.total = u.age", ijSeqO,
		"    IndexScan users u USING bu_id (BTREE): u.id = o.user_id"}
	ijCheck(t, e, q, btreePlan...)
	insertOK(t, e, "INSERT INTO orders VALUES (5, 1, 30), (6, 3, 30), (7, 1000, 30), (8, 2, 30);", 4)
	rows = ijCheck(t, e, q, btreePlan...)
	ijWant(t, "after INSERT", rows, row(S("Ada")), row(S("Zoe")))

	// The hash index wins whatever the creation order and wherever its
	// conjunct is written.
	e = ijEngine(t, "CREATE INDEX hu_age ON users(age) USING HASH;", "CREATE INDEX bu_id ON users(id) USING BTREE;")
	ijCheck(t, e, ijOU("u.name", "u.id = o.user_id AND u.age = o.total"), "Project u.name",
		"  NestedLoopJoin u.id = o.user_id", ijSeqO, "    IndexScan users u USING hu_age (HASH): u.age = o.total")
	ijCheck(t, e, ijOU("u.name", "o.total = u.age AND u.id = o.user_id"), "Project u.name",
		"  NestedLoopJoin u.id = o.user_id", ijSeqO, "    IndexScan users u USING hu_age (HASH): u.age = o.total")
}

func TestIndexNestedLoopChoiceTiesGoToTheFirstWritten(t *testing.T) {
	for _, kind := range []string{"HASH", "BTREE"} {
		t.Run(kind, func(t *testing.T) {
			// Indexes created age first, id second: creation order between
			// columns plays no part.
			e := ijEngine(t, "CREATE INDEX x_age ON users(age) USING "+kind+";", "CREATE INDEX x_id ON users(id) USING "+kind+";")
			ijCheck(t, e, ijOU("u.name, o.total", "o.user_id = u.id AND o.total = u.age"), ijP166,
				"  NestedLoopJoin o.total = u.age", ijSeqO, "    IndexScan users u USING x_id ("+kind+"): u.id = o.user_id")
			ijCheck(t, e, ijOU("u.name, o.total", "o.total = u.age AND o.user_id = u.id"), "Project u.name, o.total",
				"  NestedLoopJoin o.user_id = u.id", ijSeqO, "    IndexScan users u USING x_age ("+kind+"): u.age = o.total")
			// Two conjuncts on one inner column: the first written is used.
			rows := ijCheck(t, e, ijOU("u.name, o.total", "o.id = u.id AND o.user_id = u.id"), "Project u.name, o.total",
				"  NestedLoopJoin o.user_id = u.id", ijSeqO, "    IndexScan users u USING x_id ("+kind+"): u.id = o.id")
			ijWant(t, "o.id = u.id AND o.user_id = u.id", rows, row(S("Ada"), I(50)), row(S("Cy"), I(99)))
			rows = ijCheck(t, e, ijOU("u.name, o.total", "u.id = o.user_id AND u.id = o.id"), "Project u.name, o.total",
				"  NestedLoopJoin u.id = o.id", ijSeqO, "    IndexScan users u USING x_id ("+kind+"): u.id = o.user_id")
			ijWant(t, "u.id = o.user_id AND u.id = o.id", rows, row(S("Ada"), I(50)), row(S("Cy"), I(99)))
		})
	}
}

func TestIndexNestedLoopChoiceEarliestCreatedIndex(t *testing.T) {
	q := ijOU("u.name, o.total", "o.user_id = u.id")
	for _, c := range []struct {
		stmts []string
		scan  string
	}{
		{[]string{"CREATE INDEX zz ON users(id) USING HASH;", "CREATE INDEX aa ON users(id) USING HASH;"}, "zz (HASH)"},
		{[]string{"CREATE INDEX aa ON users(id) USING HASH;", "CREATE INDEX zz ON users(id) USING HASH;"}, "aa (HASH)"},
		{[]string{"CREATE INDEX zb ON users(id) USING BTREE;", "CREATE INDEX ab ON users(id) USING BTREE;"}, "zb (BTREE)"},
		{[]string{"CREATE INDEX ab ON users(id) USING BTREE;", "CREATE INDEX zb ON users(id) USING BTREE;"}, "ab (BTREE)"},
		// A hash index beats an earlier B+ tree on the same column.
		{[]string{"CREATE INDEX b1 ON users(id) USING BTREE;", "CREATE INDEX h1 ON users(id) USING HASH;", "CREATE INDEX h2 ON users(id) USING HASH;"}, "h1 (HASH)"},
		{[]string{"CREATE INDEX h1 ON users(id) USING HASH;", "CREATE INDEX b1 ON users(id) USING BTREE;"}, "h1 (HASH)"},
	} {
		t.Run(strings.Join(c.stmts, " "), func(t *testing.T) {
			e := ijEngine(t, c.stmts...)
			rows := ijCheck(t, e, q, ijP166, "  NestedLoopJoin", ijSeqO, "    IndexScan users u USING "+c.scan+": u.id = o.user_id")
			ijWant(t, "rows", rows, line166Rows()...)
		})
	}
}

func TestIndexNestedLoopInnerColumnPrintsFirst(t *testing.T) {
	e := batteryIndexed(t)
	for _, on := range []string{"o.user_id = u.id", "u.id = o.user_id"} {
		rows := ijCheck(t, e, ijOU("u.name, o.total", on), ijP166, "  NestedLoopJoin", ijSeqO, ijIdxID)
		ijWant(t, on, rows, line166Rows()...)
	}
	for _, on := range []string{"o.total = u.age", "u.age = o.total"} {
		ijCheck(t, e, ijOU("u.name, o.total", on), ijP166, "  NestedLoopJoin", ijSeqO,
			"    IndexScan users u USING idx_users_age (BTREE): u.age = o.total")
	}
}

// --- acceptance 3: the conjuncts left on the join line ---

func TestIndexNestedLoopRemainingConjuncts(t *testing.T) {
	e := batteryIndexed(t)
	for _, c := range []struct {
		on, join string
		want     [][]value.Value
	}{
		{"o.user_id = u.id AND o.total > 10", "o.total > 10",
			ijRows(row(S("Ada"), I(50)), row(S("Ada"), I(20)), row(S("Cy"), I(99)))},
		{"o.total > 10 AND o.user_id = u.id", "o.total > 10",
			ijRows(row(S("Ada"), I(50)), row(S("Ada"), I(20)), row(S("Cy"), I(99)))},
		{"(o.total > 10 AND o.user_id = u.id)", "o.total > 10",
			ijRows(row(S("Ada"), I(50)), row(S("Ada"), I(20)), row(S("Cy"), I(99)))},
		{"(o.total > 10) AND (o.user_id = u.id)", "o.total > 10",
			ijRows(row(S("Ada"), I(50)), row(S("Ada"), I(20)), row(S("Cy"), I(99)))},
		// A lone remaining OR prints without parentheses.
		{"o.user_id = u.id AND (o.total > 30 OR u.name = 'Zoe')", "o.total > 30 OR u.name = 'Zoe'",
			ijRows(row(S("Ada"), I(50)), row(S("Cy"), I(99)), row(S("Zoe"), I(5)))},
		// Several, in written order, an OR among them in parentheses.
		{"u.name <> 'Cy' AND o.user_id = u.id AND (o.total > 30 OR u.age IS NULL) AND o.id < 4",
			"u.name <> 'Cy' AND (o.total > 30 OR u.age IS NULL) AND o.id < 4", ijRows(row(S("Ada"), I(50)))},
		{"(o.total < 30 OR o.total > 90) AND u.age >= 30 AND u.id = o.user_id",
			"(o.total < 30 OR o.total > 90) AND u.age >= 30", ijRows(row(S("Ada"), I(20)), row(S("Cy"), I(99)), row(S("Zoe"), I(5)))},
		{"o.user_id = u.id AND u.city_id IS NULL AND TRUE", "u.city_id IS NULL AND TRUE", ijRows(row(S("Zoe"), I(5)))},
	} {
		rows := ijCheck(t, e, ijOU("u.name, o.total", c.on), ijP166, "  NestedLoopJoin "+c.join, ijSeqO, ijIdxID)
		ijWant(t, c.on, rows, c.want...)
	}
}

func TestIndexNestedLoopSeveralOnsOnOneJoin(t *testing.T) {
	// users 4, cities 5, orders 6: orders, cities, then users innermost, so
	// both ONs land on the second join.
	e := ijEngine(t, batteryLine(t, 153), batteryLine(t, 154),
		"INSERT INTO cities VALUES (40, 'Pula'), (50, 'Zadar');", "INSERT INTO orders VALUES (5, 2, 7), (6, 9, 8);")
	rcAll(t, e, map[string]int{"users": 4, "cities": 5, "orders": 6})
	head := "SELECT u.name, c.name, o.total FROM users u"
	plan := func(join string) []string {
		return []string{"Project u.name, c.name, o.total", "  NestedLoopJoin" + join, "    NestedLoopJoin",
			"      SeqScan orders o", "      SeqScan cities c",
			"    IndexScan users u USING idx_users_id (HASH): u.id = o.user_id"}
	}
	for _, c := range []struct {
		on1, on2, join string
		want           [][]value.Value
	}{
		{"o.user_id = u.id", "c.id = u.city_id", " c.id = u.city_id", ijRows(
			row(S("Ada"), S("Zagreb"), I(50)), row(S("Ada"), S("Zagreb"), I(20)), row(S("Cy"), S("Split"), I(99)),
			row(S("Ben"), S("Zagreb"), I(7)))},
		{"o.user_id = u.id", "c.id = u.city_id OR u.age > 35", " c.id = u.city_id OR u.age > 35", nil},
		{"o.user_id = u.id", "c.id = u.city_id AND (c.name = 'Split' OR o.total < 30)",
			" c.id = u.city_id AND (c.name = 'Split' OR o.total < 30)", ijRows(
				row(S("Ada"), S("Zagreb"), I(20)), row(S("Cy"), S("Split"), I(99)), row(S("Ben"), S("Zagreb"), I(7)))},
		{"o.total > 6 AND u.id = o.user_id", "c.id = u.city_id", " o.total > 6 AND c.id = u.city_id", ijRows(
			row(S("Ada"), S("Zagreb"), I(50)), row(S("Ada"), S("Zagreb"), I(20)), row(S("Cy"), S("Split"), I(99)),
			row(S("Ben"), S("Zagreb"), I(7)))},
		{"o.total > 6 OR u.id = o.user_id", "u.id = o.user_id", " o.total > 6 OR u.id = o.user_id", nil},
	} {
		q := ijQ{head: head, joins: [][2]string{ijJ("orders o", c.on1), ijJ("cities c", c.on2)}}
		rows := ijCheck(t, e, q, plan(c.join)...)
		if c.want != nil {
			ijWant(t, q.sql(false), rows, c.want...)
		}
	}
}

// --- acceptance 4: an unusable equality keeps Phase 5's plan ---

func TestIndexNestedLoopUnusableConjuncts(t *testing.T) {
	e := batteryIndexed(t)
	for _, c := range []struct{ on, join string }{
		{"u.id > o.user_id", "u.id > o.user_id"},
		{"o.user_id < u.id", "o.user_id < u.id"},
		{"u.id <> o.user_id", "u.id <> o.user_id"},
		{"u.age >= o.total", "u.age >= o.total"},
		{"u.age BETWEEN o.id AND o.total", "u.age BETWEEN o.id AND o.total"},
		{"u.id = 5", "u.id = 5"},
		{"1000 = u.id", "1000 = u.id"},
		{"u.age = 30", "u.age = 30"},
		{"u.id = NULL", "u.id = NULL"},
		{"u.id = u.age", "u.id = u.age"},
		{"u.age = u.id", "u.age = u.id"},
		{"o.user_id = u.id OR o.total = u.age", "o.user_id = u.id OR o.total = u.age"},
		{"(o.user_id = u.id AND o.total > 10) OR o.id = 99", "o.user_id = u.id AND o.total > 10 OR o.id = 99"},
		{"(u.id = o.user_id) = TRUE", "(u.id = o.user_id) = TRUE"},
		{"o.user_id = o.id AND u.id = 1", "o.user_id = o.id AND u.id = 1"},
		{"u.name = 'Ada' AND u.id > o.user_id", "u.name = 'Ada' AND u.id > o.user_id"},
	} {
		ijCheck(t, e, ijOU("u.name, o.total", c.on), ijP166, "  NestedLoopJoin "+c.join, ijSeqO, ijSeqU)
	}

	// cities.id has no index, though users.id (a column of the same name in
	// another table) has one.
	ijCheck(t, e, ijQ{head: "SELECT u.name, c.name FROM users u", joins: [][2]string{ijJ("cities c", "c.id = u.city_id")}},
		"Project u.name, c.name", "  NestedLoopJoin c.id = u.city_id", ijSeqU, "    SeqScan cities c")
}

func TestIndexNestedLoopOuterColumnOnlyIndexed(t *testing.T) {
	e := ijEngine(t, "CREATE INDEX io_uid ON orders(user_id) USING HASH;")
	ijCheck(t, e, ijOU("u.name", "o.user_id = u.city_id"), "Project u.name", "  NestedLoopJoin", "    SeqScan users u", "    IndexScan orders o USING io_uid (HASH): o.user_id = u.city_id")
}

// --- acceptance 5: NULL outer keys and B+ tree duplicates ---

func TestIndexNestedLoopNullOuterKeys(t *testing.T) {
	for _, kind := range []string{"HASH", "BTREE"} {
		t.Run(kind, func(t *testing.T) {
			// users 4 > cities 3: cities is inner; Zoe's city_id is NULL.
			e := ijEngine(t, "CREATE INDEX ic ON cities(id) USING "+kind+";")
			rows := ijCheck(t, e, ijQ{head: "SELECT u.name, c.name FROM users u", joins: [][2]string{ijJ("cities c", "c.id = u.city_id")}},
				"Project u.name, c.name", "  NestedLoopJoin", ijSeqU, "    IndexScan cities c USING ic ("+kind+"): c.id = u.city_id")
			ijWant(t, "users JOIN cities", rows, row(S("Ada"), S("Zagreb")), row(S("Ben"), S("Zagreb")), row(S("Cy"), S("Split")))

			// Many NULLs on both sides; NULL never pairs, NULL included.
			e = engine.New()
			exOK(t, e, "CREATE TABLE p (k INTEGER, s TEXT); CREATE TABLE q (k INTEGER, s TEXT);")
			insertOK(t, e, "INSERT INTO p VALUES (1, 'a'), (NULL, 'b'), (2, NULL), (NULL, NULL), (1, 'b'), (3, '');", 6)
			insertOK(t, e, "INSERT INTO q VALUES (1, 'a'), (NULL, NULL), (2, ''), (1, 'b');", 4)
			ciOK(t, e, "CREATE INDEX qk ON q(k) USING "+kind+";")
			ciOK(t, e, "CREATE INDEX qs ON q(s) USING "+kind+";")
			pq := func(on string) ijQ {
				return ijQ{head: "SELECT p.k, p.s, q.k, q.s FROM p", joins: [][2]string{ijJ("q", on)}}
			}
			rows = ijCheck(t, e, pq("q.k = p.k"), "Project p.k, p.s, q.k, q.s", "  NestedLoopJoin", "    SeqScan p",
				"    IndexScan q USING qk ("+kind+"): q.k = p.k")
			ijWant(t, "q.k = p.k", rows,
				row(I(1), S("a"), I(1), S("a")), row(I(1), S("a"), I(1), S("b")),
				row(I(2), N, I(2), S("")),
				row(I(1), S("b"), I(1), S("a")), row(I(1), S("b"), I(1), S("b")))
			rows = ijCheck(t, e, pq("p.s = q.s"), "Project p.k, p.s, q.k, q.s", "  NestedLoopJoin", "    SeqScan p",
				"    IndexScan q USING qs ("+kind+"): q.s = p.s")
			ijWant(t, "p.s = q.s", rows,
				row(I(1), S("a"), I(1), S("a")), row(N, S("b"), I(1), S("b")),
				row(I(1), S("b"), I(1), S("b")), row(I(3), S(""), I(2), S("")))
			// Every outer key NULL: no row at all.
			exOK(t, e, "UPDATE p SET k = NULL;")
			rows = ijCheck(t, e, pq("q.k = p.k"), "Project p.k, p.s, q.k, q.s", "  NestedLoopJoin", "    SeqScan p",
				"    IndexScan q USING qk ("+kind+"): q.k = p.k")
			ijWant(t, "all outer keys NULL", rows)
		})
	}
}

func TestIndexNestedLoopBTreeDuplicates(t *testing.T) {
	e := batteryIndexed(t)
	rows := ijCheck(t, e, ijQ{head: "SELECT a.name, b.name FROM users a", joins: [][2]string{ijJ("users b", "b.age = a.age")}},
		"Project a.name, b.name", "  NestedLoopJoin", "    SeqScan users a",
		"    IndexScan users b USING idx_users_age (BTREE): b.age = a.age")
	ijWant(t, "b.age = a.age", rows, row(S("Ada"), S("Ada")), row(S("Ada"), S("Zoe")), row(S("Zoe"), S("Ada")),
		row(S("Zoe"), S("Zoe")), row(S("Cy"), S("Cy")))
}

// TestIndexNestedLoopManyDuplicates joins on keys that repeat across many
// index pages: 1000-byte TEXT keys, 25, 30 and 20 copies of three values.
func TestIndexNestedLoopManyDuplicates(t *testing.T) {
	keys := []string{strings.Repeat("A", 999) + "1", strings.Repeat("A", 999) + "2", strings.Repeat("A", 999) + "3", strings.Repeat("A", 999) + "0"}
	for _, kind := range []string{"BTREE", "HASH"} {
		t.Run(kind, func(t *testing.T) {
			e := engine.New()
			exOK(t, e, "CREATE TABLE outr (n INTEGER, k TEXT); CREATE TABLE inr (m INTEGER, k TEXT);")
			ciOK(t, e, "CREATE INDEX ik ON inr(k) USING "+kind+";")
			counts := []int{25, 30, 20}
			var inner [][]value.Value
			for i, left := 0, append([]int{}, counts...); ; i++ {
				j := i % 3
				if left[0]+left[1]+left[2] == 0 {
					break
				}
				if left[j] == 0 {
					continue
				}
				left[j]--
				inner = append(inner, row(I(int64(i)), S(keys[j])))
			}
			insertRows(t, e, "inr", inner, 10)
			var outer [][]value.Value
			for i := 0; i < 80; i++ {
				k := S(keys[i%4])
				if i%5 == 4 {
					k = N
				}
				outer = append(outer, row(I(int64(i)), k))
			}
			insertRows(t, e, "outr", outer, 10)
			var want [][]value.Value
			for _, o := range outer {
				for _, in := range inner {
					if o[1].Kind != value.KindNull && o[1].S == in[1].S {
						want = append(want, row(o[0], in[0]))
					}
				}
			}
			rows := ijCheck(t, e, ijQ{head: "SELECT o.n, i.m FROM outr o", joins: [][2]string{ijJ("inr i", "i.k = o.k")}},
				"Project o.n, i.m", "  NestedLoopJoin", "    SeqScan outr o", "    IndexScan inr i USING ik ("+kind+"): i.k = o.k")
			ijWant(t, "i.k = o.k", rows, want...)
		})
	}
}

// --- acceptance 6: three tables and self-joins ---

func TestIndexNestedLoopThreeTables(t *testing.T) {
	rows3 := ijRows(row(S("Ada"), I(50), S("Zagreb")), row(S("Ada"), I(20), S("Zagreb")), row(S("Cy"), I(99), S("Split")))
	// users 4, orders 4, cities 3: cities is innermost.
	e := ijEngine(t, "CREATE INDEX hc ON cities(id) USING HASH;")
	// The other side is the outermost table.
	rows := ijCheck(t, e, ijQ{head: "SELECT u.name, o.total, c.name FROM users u",
		joins: [][2]string{ijJ("orders o", "o.user_id = u.id"), ijJ("cities c", "c.id = u.city_id")}},
		"Project u.name, o.total, c.name", "  NestedLoopJoin", "    NestedLoopJoin o.user_id = u.id",
		"      SeqScan users u", "      SeqScan orders o", "    IndexScan cities c USING hc (HASH): c.id = u.city_id")
	ijWant(t, "outermost", rows, rows3...)
	// The other side is the first join's inner table.
	orderFirst := ijQ{head: "SELECT u.name, o.total, c.name FROM orders o",
		joins: [][2]string{ijJ("users u", "u.id = o.user_id"), ijJ("cities c", "u.city_id = c.id")}}
	rows = ijCheck(t, e, orderFirst,
		"Project u.name, o.total, c.name", "  NestedLoopJoin", "    NestedLoopJoin u.id = o.user_id",
		"      SeqScan orders o", "      SeqScan users u", "    IndexScan cities c USING hc (HASH): c.id = u.city_id")
	ijWant(t, "middle", rows, rows3...)
	// Both sides usable at join 2: the first written wins.
	ijCheck(t, e, ijQ{head: "SELECT u.name, o.total, c.name FROM orders o",
		joins: [][2]string{ijJ("users u", "u.id = o.user_id"), ijJ("cities c", "c.id = o.user_id AND c.id = u.city_id")}},
		"Project u.name, o.total, c.name", "  NestedLoopJoin c.id = u.city_id", "    NestedLoopJoin u.id = o.user_id",
		"      SeqScan orders o", "      SeqScan users u", "    IndexScan cities c USING hc (HASH): c.id = o.user_id")
	ijCheck(t, e, ijQ{head: "SELECT u.name, o.total, c.name FROM orders o",
		joins: [][2]string{ijJ("users u", "u.id = o.user_id"), ijJ("cities c", "c.id = u.city_id AND c.id = o.user_id")}},
		"Project u.name, o.total, c.name", "  NestedLoopJoin c.id = o.user_id", "    NestedLoopJoin u.id = o.user_id",
		"      SeqScan orders o", "      SeqScan users u", "    IndexScan cities c USING hc (HASH): c.id = u.city_id")
	// A hash index on cities.id beats a B+ tree on cities.name written first.
	ciOK(t, e, "CREATE INDEX bcn ON cities(name) USING BTREE;")
	ijCheck(t, e, ijQ{head: "SELECT u.name, o.total, c.name FROM orders o",
		joins: [][2]string{ijJ("users u", "u.id = o.user_id"), ijJ("cities c", "c.name = u.name AND u.city_id = c.id")}},
		"Project u.name, o.total, c.name", "  NestedLoopJoin c.name = u.name", "    NestedLoopJoin u.id = o.user_id",
		"      SeqScan orders o", "      SeqScan users u", "    IndexScan cities c USING hc (HASH): c.id = u.city_id")

	// An IndexScan at both joins.
	e = ijEngine(t, "CREATE INDEX hu ON users(id) USING HASH;", "CREATE INDEX bc ON cities(id) USING BTREE;")
	rows = ijCheck(t, e, orderFirst,
		"Project u.name, o.total, c.name", "  NestedLoopJoin", "    NestedLoopJoin",
		"      SeqScan orders o", "      IndexScan users u USING hu (HASH): u.id = o.user_id",
		"    IndexScan cities c USING bc (BTREE): c.id = u.city_id")
	ijWant(t, "both joins", rows, rows3...)
}

func TestIndexNestedLoopSelfJoin(t *testing.T) {
	e := batteryIndexed(t)
	for _, on := range []string{"b.id = a.id", "a.id = b.id"} {
		rows := ijCheck(t, e, ijQ{head: "SELECT a.name, b.name FROM users a", joins: [][2]string{ijJ("users b", on)}},
			"Project a.name, b.name", "  NestedLoopJoin", "    SeqScan users a",
			"    IndexScan users b USING idx_users_id (HASH): b.id = a.id")
		ijWant(t, on, rows, row(S("Ada"), S("Ada")), row(S("Ben"), S("Ben")), row(S("Cy"), S("Cy")), row(S("Zoe"), S("Zoe")))
	}
	// The table under its own name and an alias.
	rows := ijCheck(t, e, ijQ{head: "SELECT users.name, u.name FROM users", joins: [][2]string{ijJ("users u", "users.id = u.id")}},
		"Project users.name, u.name", "  NestedLoopJoin", "    SeqScan users",
		"    IndexScan users u USING idx_users_id (HASH): u.id = users.id")
	ijWant(t, "users JOIN users u", rows, row(S("Ada"), S("Ada")), row(S("Ben"), S("Ben")), row(S("Cy"), S("Cy")), row(S("Zoe"), S("Zoe")))
	// Three scopes of one table, a hash and a B+ tree join.
	rows = ijCheck(t, e, ijQ{head: "SELECT a.name, b.name, x.name FROM users a",
		joins: [][2]string{ijJ("users b", "b.id = a.id"), ijJ("users x", "x.age = b.age")}},
		"Project a.name, b.name, x.name", "  NestedLoopJoin", "    NestedLoopJoin", "      SeqScan users a",
		"      IndexScan users b USING idx_users_id (HASH): b.id = a.id",
		"    IndexScan users x USING idx_users_age (BTREE): x.age = b.age")
	ijWant(t, "three scopes", rows, row(S("Ada"), S("Ada"), S("Ada")), row(S("Ada"), S("Ada"), S("Zoe")),
		row(S("Cy"), S("Cy"), S("Cy")), row(S("Zoe"), S("Zoe"), S("Ada")), row(S("Zoe"), S("Zoe"), S("Zoe")))
}

// --- acceptance 7: WHERE stays a Filter; the outermost table scans ---

func TestIndexNestedLoopWhereStaysFilter(t *testing.T) {
	e := batteryIndexed(t)
	rows := ijCheck(t, e, ijQ{head: "SELECT u.name, o.total FROM orders o", joins: [][2]string{ijJ("users u", "o.user_id = u.id")},
		tail: " WHERE u.id = 1 AND o.total > 30"},
		ijP166, "  Filter u.id = 1 AND o.total > 30", "    NestedLoopJoin", "      SeqScan orders o",
		"      IndexScan users u USING idx_users_id (HASH): u.id = o.user_id")
	ijWant(t, "WHERE u.id = 1", rows, row(S("Ada"), I(50)))

	// A usable WHERE conjunct on the outermost table's indexed column.
	for _, c := range []struct {
		where, filter string
		want          [][]value.Value
	}{
		{"a.id = 1000", "a.id = 1000", ijRows(row(S("Zoe"), S("Zoe")))},
		{"a.age >= 30", "a.age >= 30", ijRows(row(S("Ada"), S("Ada")), row(S("Cy"), S("Cy")), row(S("Zoe"), S("Zoe")))},
		{"a.age BETWEEN 35 AND 45 AND b.id = 3", "a.age BETWEEN 35 AND 45 AND b.id = 3", ijRows(row(S("Cy"), S("Cy")))},
	} {
		rows := ijCheck(t, e, ijQ{head: "SELECT a.name, b.name FROM users a", joins: [][2]string{ijJ("users b", "b.id = a.id")},
			tail: " WHERE " + c.where},
			"Project a.name, b.name", "  Filter "+c.filter, "    NestedLoopJoin", "      SeqScan users a",
			"      IndexScan users b USING idx_users_id (HASH): b.id = a.id")
		ijWant(t, c.where, rows, c.want...)
	}

	// An equality in WHERE is never an index join.
	rows = ijCheck(t, e, ijQ{head: "SELECT u.name, o.total FROM orders o", joins: [][2]string{ijJ("users u", "TRUE")},
		tail: " WHERE u.id = o.user_id"},
		ijP166, "  Filter u.id = o.user_id", "    NestedLoopJoin TRUE", "      SeqScan orders o", "      SeqScan users u")
	ijWant(t, "WHERE u.id = o.user_id", rows, line166Rows()...)
	// With ORDER BY: Project, Sort, Filter, then the join.
	planOK(t, e, ".plan SELECT u.name, o.total FROM orders o JOIN users u ON u.id = o.user_id WHERE o.total > 10 ORDER BY o.total;",
		ijP166, "  Sort o.total ASC", "    Filter o.total > 10", "      NestedLoopJoin", "        SeqScan orders o",
		"        IndexScan users u USING idx_users_id (HASH): u.id = o.user_id")
	r := selectOK(t, e, "SELECT u.name, o.total FROM orders o JOIN users u ON u.id = o.user_id WHERE o.total > 10 ORDER BY o.total;")
	wantOrder(t, r.Rows, row(S("Ada"), I(20)), row(S("Ada"), I(50)), row(S("Cy"), I(99)))
}

// --- index/table sync: the join reads the index as DML left it ---

func TestIndexNestedLoopAfterDML(t *testing.T) {
	e := batteryIndexed(t)
	q := ijOU("u.name, o.total", "o.user_id = u.id")
	plan := []string{ijP166, "  NestedLoopJoin", ijSeqO, ijIdxID}
	exOK(t, e, "UPDATE users SET id = 7 WHERE id = 3;")
	ijWant(t, "after users.id 3 → 7", ijCheck(t, e, q, plan...), row(S("Ada"), I(50)), row(S("Ada"), I(20)), row(S("Zoe"), I(5)))
	exOK(t, e, "UPDATE orders SET user_id = 7 WHERE id = 3;")
	ijWant(t, "after orders.user_id 3 → 7", ijCheck(t, e, q, plan...), line166Rows()...)
	exOK(t, e, "DELETE FROM users WHERE id = 1;")
	ijWant(t, "after DELETE", ijCheck(t, e, q, plan...), row(S("Cy"), I(99)), row(S("Zoe"), I(5)))
	insertOK(t, e, "INSERT INTO users VALUES (1, 'Ann', 5, NULL);", 1)
	ijWant(t, "after INSERT", ijCheck(t, e, q, plan...),
		row(S("Ann"), I(50)), row(S("Ann"), I(20)), row(S("Cy"), I(99)), row(S("Zoe"), I(5)))
	exOK(t, e, "UPDATE users SET id = NULL WHERE name = 'Zoe';")
	ijWant(t, "after id NULL", ijCheck(t, e, q, plan...), row(S("Ann"), I(50)), row(S("Ann"), I(20)), row(S("Cy"), I(99)))
	// A failed UPDATE changes nothing.
	r := ex(t, e, "UPDATE users SET id = 'x' WHERE id = 1;")
	if r.Err == nil {
		t.Fatalf("UPDATE users SET id = 'x': Err nil, want a TypeError")
	}
	ijWant(t, "after a failed UPDATE", ijCheck(t, e, q, plan...), row(S("Ann"), I(50)), row(S("Ann"), I(20)), row(S("Cy"), I(99)))
}

func TestIndexNestedLoopEmptySides(t *testing.T) {
	for _, kind := range []string{"HASH", "BTREE"} {
		e := engine.New()
		exOK(t, e, "CREATE TABLE p (k INTEGER); CREATE TABLE q (k INTEGER);")
		ciOK(t, e, "CREATE INDEX qk ON q(k) USING "+kind+";")
		q := ijQ{head: "SELECT p.k, q.k FROM p", joins: [][2]string{ijJ("q", "q.k = p.k")}}
		plan := []string{"Project p.k, q.k", "  NestedLoopJoin", "    SeqScan p", "    IndexScan q USING qk (" + kind + "): q.k = p.k"}
		ijWant(t, "both empty", ijCheck(t, e, q, plan...))
		insertOK(t, e, "INSERT INTO p VALUES (1), (2);", 2)
		ijWant(t, "inner empty", ijCheck(t, e, q, plan...))
		insertOK(t, e, "INSERT INTO q VALUES (2), (3);", 2)
		ijWant(t, "both filled", ijCheck(t, e, q, plan...), row(I(2), I(2)))
		exOK(t, e, "DELETE FROM q WHERE k = 2;")
		ijWant(t, "match deleted", ijCheck(t, e, q, plan...))
	}
}

// --- acceptance 8: 200 seeded random joins against their references ---

var ijTables = []rjTable{
	{"t1", []string{"a", "b", "c"}, []value.Kind{value.KindInt, value.KindText, value.KindInt}},
	{"t2", []string{"a", "b", "d"}, []value.Kind{value.KindInt, value.KindText, value.KindInt}},
	{"t3", []string{"c", "d", "e"}, []value.Kind{value.KindInt, value.KindInt, value.KindText}},
}

// ijMax is each table's row cap: t1 reaches 300.
var ijMax = map[string]int{"t1": 300, "t2": 16, "t3": 16}

type ijIndex struct{ name, table, col, kind string }

type ijRGen struct {
	rng *rand.Rand
}

func (g *ijRGen) val(k value.Kind) string {
	if g.rng.Intn(8) == 0 {
		return "NULL"
	}
	if k == value.KindInt {
		return fmt.Sprint(g.rng.Intn(6))
	}
	return sqlText([]string{"", "x", "y", "xy"}[g.rng.Intn(4)])
}

func (g *ijRGen) litNode(k value.Kind) *rjNode {
	s := g.val(k)
	if s == "NULL" {
		s = fmt.Sprint(g.rng.Intn(6))
		if k == value.KindText {
			s = "'x'"
		}
	}
	return &rjNode{op: "lit", text: s}
}

func ijCol(s rjScope, j int) *rjNode {
	return &rjNode{op: "col", idx: s.off + j, text: s.scope + "." + s.tab.cols[j]}
}

// colOf picks a column of kind k in s, or -1.
func (g *ijRGen) colOf(s rjScope, k value.Kind) int {
	var js []int
	for j, ck := range s.tab.kinds {
		if ck == k {
			js = append(js, j)
		}
	}
	if len(js) == 0 {
		return -1
	}
	return js[g.rng.Intn(len(js))]
}

func (g *ijRGen) kind() value.Kind {
	if g.rng.Intn(3) == 0 {
		return value.KindText
	}
	return value.KindInt
}

func cmpNode(op string, l, r *rjNode) *rjNode {
	return &rjNode{op: "cmp", cmp: op, kids: []*rjNode{l, r}}
}

// term is one comparison over vis, whose last scope is the JOIN's own table.
func (g *ijRGen) term(vis []rjScope) *rjNode {
	ti := len(vis) - 1
	T := vis[ti]
	other := func() rjScope {
		if ti == 0 {
			return T
		}
		return vis[g.rng.Intn(ti)]
	}
	k := g.kind()
	swap := func(l, r *rjNode) (*rjNode, *rjNode) {
		if g.rng.Intn(2) == 0 {
			return r, l
		}
		return l, r
	}
	switch r := g.rng.Intn(20); {
	case r < 9: // T.c = X.d
		X := other()
		l, rr := swap(ijCol(T, g.colOf(T, k)), ijCol(X, g.colOf(X, k)))
		return cmpNode("=", l, rr)
	case r < 12: // a range or <> between columns
		X := other()
		l, rr := swap(ijCol(T, g.colOf(T, k)), ijCol(X, g.colOf(X, k)))
		return cmpNode([]string{"<", "<=", ">", ">=", "<>"}[g.rng.Intn(5)], l, rr)
	case r < 15: // a literal comparison
		s := vis[g.rng.Intn(len(vis))]
		l, rr := swap(ijCol(s, g.colOf(s, k)), g.litNode(k))
		return cmpNode([]string{"=", "=", "<", ">=", "<>"}[g.rng.Intn(5)], l, rr)
	case r < 16: // T.c = T.e
		a, b := g.colOf(T, value.KindInt), g.colOf(T, value.KindInt)
		return cmpNode("=", ijCol(T, a), ijCol(T, b))
	case r < 18: // an equality between two scopes, neither of them T
		if ti >= 2 {
			X, Y := vis[g.rng.Intn(ti)], vis[g.rng.Intn(ti)]
			return cmpNode("=", ijCol(X, g.colOf(X, k)), ijCol(Y, g.colOf(Y, k)))
		}
		X := other()
		return cmpNode("=", ijCol(T, g.colOf(T, k)), ijCol(X, g.colOf(X, k)))
	case r < 19:
		X := other()
		return &rjNode{op: "between", kids: []*rjNode{ijCol(T, g.colOf(T, value.KindInt)), g.litNode(value.KindInt), ijCol(X, g.colOf(X, value.KindInt))}}
	}
	s := vis[g.rng.Intn(len(vis))]
	return &rjNode{op: []string{"is", "isnot"}[g.rng.Intn(2)], kids: []*rjNode{ijCol(s, g.rng.Intn(3))}}
}

// on is an AND of 1–3 terms, some of them ORs, or now and then an OR at the top.
func (g *ijRGen) on(vis []rjScope) *rjNode {
	conj := func() *rjNode {
		n := g.term(vis)
		for i := g.rng.Intn(3); i > 0; i-- {
			t := g.term(vis)
			if g.rng.Intn(5) == 0 {
				t = &rjNode{op: "or", kids: []*rjNode{t, g.term(vis)}}
			}
			n = &rjNode{op: "and", kids: []*rjNode{n, t}}
		}
		return n
	}
	if g.rng.Intn(10) == 0 {
		return &rjNode{op: "or", kids: []*rjNode{conj(), conj()}}
	}
	return conj()
}

// ijConjuncts splits n at top-level AND, in written order.
func ijConjuncts(n *rjNode) []*rjNode {
	if n.op == "and" {
		return append(ijConjuncts(n.kids[0]), ijConjuncts(n.kids[1])...)
	}
	return []*rjNode{n}
}

// ijEq returns the scope indexes and column indexes of a column = column
// conjunct, or ok false.
func ijEq(pr jpPrinter, n *rjNode) (s1, c1, s2, c2 int, ok bool) {
	if n.op != "cmp" || n.cmp != "=" || n.kids[0].op != "col" || n.kids[1].op != "col" {
		return 0, 0, 0, 0, false
	}
	s1, s2 = pr.scopeOf(n.kids[0].idx), pr.scopeOf(n.kids[1].idx)
	return s1, n.kids[0].idx - pr.scopes[s1].off, s2, n.kids[1].idx - pr.scopes[s2].off, true
}

// ijFirstIndex is the earliest created index of kind on table.col, or "".
func ijFirstIndex(ixs []ijIndex, table, col, kind string) string {
	for _, ix := range ixs {
		if ix.table == table && ix.col == col && ix.kind == kind {
			return ix.name
		}
	}
	return ""
}

var ijScanLine = regexp.MustCompile(`^ *IndexScan ([a-z0-9_]+)( [a-z0-9_]+)? USING ([a-z0-9_]+) \((HASH|BTREE)\): ([a-z0-9_]+)\.([a-z0-9_]+) = ([a-z0-9_]+)\.([a-z0-9_]+)$`)

func TestIndexNestedLoopRandom(t *testing.T) {
	g := &ijRGen{rng: rand.New(rand.NewSource(5353))}
	e := engine.New()
	for _, tab := range ijTables {
		var cols []string
		for j, c := range tab.cols {
			cols = append(cols, c+" "+tab.kinds[j].String())
		}
		exOK(t, e, "CREATE TABLE "+tab.name+" ("+strings.Join(cols, ", ")+");")
	}
	count := func(table string) int {
		n, err := e.RowCount(table)
		if err != nil {
			t.Fatalf("RowCount(%s): %v", table, err)
		}
		return n
	}
	insert := func(tab rjTable, n int) {
		var vs []string
		for i := 0; i < n; i++ {
			var ls []string
			for _, k := range tab.kinds {
				ls = append(ls, g.val(k))
			}
			vs = append(vs, "("+strings.Join(ls, ", ")+")")
		}
		if n > 0 {
			insertOK(t, e, "INSERT INTO "+tab.name+" VALUES "+strings.Join(vs, ", ")+";", n)
		}
	}
	for _, tab := range ijTables {
		n := ijMax[tab.name]
		if tab.name != "t1" {
			n = g.rng.Intn(n + 1)
		}
		for n > 0 {
			k := min(n, 100)
			insert(tab, k)
			n -= k
		}
	}
	var ixs []ijIndex
	createIndex := func() {
		tab := ijTables[g.rng.Intn(len(ijTables))]
		j := g.rng.Intn(len(tab.cols))
		kind := []string{"HASH", "BTREE"}[(len(ixs)+g.rng.Intn(3))%2]
		ix := ijIndex{fmt.Sprintf("ix%d", len(ixs)), tab.name, tab.cols[j], kind}
		ciOK(t, e, "CREATE INDEX "+ix.name+" ON "+ix.table+"("+ix.col+") USING "+kind+";")
		ixs = append(ixs, ix)
	}
	for i := 0; i < 4; i++ {
		createIndex()
	}
	indexed := func(table, col string) bool {
		for _, ix := range ixs {
			if ix.table == table && ix.col == col {
				return true
			}
		}
		return false
	}

	stats := map[string]int{}
	for q := 0; q < 200; {
		// DML in between.
		if g.rng.Intn(5) < 2 {
			tab := ijTables[g.rng.Intn(len(ijTables))]
			j := g.rng.Intn(len(tab.cols))
			switch r := g.rng.Intn(10); {
			case r < 4:
				insert(tab, min(1+g.rng.Intn(8), ijMax[tab.name]-count(tab.name)))
			case r < 6:
				exOK(t, e, fmt.Sprintf("UPDATE %s SET %s = %s WHERE %s = %s;", tab.name, tab.cols[j], g.val(tab.kinds[j]),
					tab.cols[(j+1)%3], g.val(tab.kinds[(j+1)%3])))
			case r < 8:
				where := fmt.Sprintf("%s = %s AND %s = %s", tab.cols[0], g.val(tab.kinds[0]), tab.cols[1], g.val(tab.kinds[1]))
				if tab.name != "t1" && g.rng.Intn(4) == 0 {
					where = tab.cols[j] + " IS NULL OR " + tab.cols[0] + " < 3"
				}
				exOK(t, e, "DELETE FROM "+tab.name+" WHERE "+where+";")
			case r < 9:
				if tab.name != "t1" && g.rng.Intn(3) > 0 {
					exOK(t, e, "DELETE FROM "+tab.name+";")
				} else {
					insert(tab, min(20, ijMax[tab.name]-count(tab.name)))
				}
			default:
				if len(ixs) < 14 {
					createIndex()
				}
			}
			continue
		}

		// The FROM/JOIN list: 2–4 scopes within a work budget.
		var scopes []rjScope
		for try := 0; ; try++ {
			n := 2 + g.rng.Intn(3)
			if try > 10 {
				n = 2
			}
			scopes = nil
			used := map[string]bool{}
			work, off := 1, 0
			for i := 0; i < n; i++ {
				tab := ijTables[g.rng.Intn(len(ijTables))]
				if n > 2 && tab.name == "t1" && g.rng.Intn(4) > 0 {
					tab = ijTables[1+g.rng.Intn(2)]
				}
				scope := []string{"p", "q", "r", "s"}[i]
				if !used[tab.name] && g.rng.Intn(2) == 0 {
					scope = tab.name
				}
				used[tab.name] = true
				scopes = append(scopes, rjScope{tab, scope, off})
				off += len(tab.cols)
				work *= max(count(tab.name), 1)
			}
			if work <= 15000 {
				break
			}
		}
		n := len(scopes)
		stats[fmt.Sprint(n, " tables")]++
		for _, s := range scopes {
			switch c := count(s.tab.name); {
			case c == 0:
				stats["empty table"]++
			case c == 300:
				stats["300 rows"]++
			}
		}
		pr := jpPrinter{scopes}
		var ons []*rjNode
		var where *rjNode
		var joins [][2]string
		for i := 1; i < n; i++ {
			on := g.on(scopes[:i+1])
			ons = append(ons, on)
			ref := scopes[i].tab.name
			if scopes[i].scope != ref {
				ref += " " + scopes[i].scope
			}
			joins = append(joins, ijJ(ref, on.sql()))
		}
		head := "SELECT * FROM " + scopes[0].tab.name
		if scopes[0].scope != scopes[0].tab.name {
			head += " " + scopes[0].scope
		}
		tail := ""
		if g.rng.Intn(3) == 0 {
			where = g.on(scopes)
			tail = " WHERE " + where.sql()
		}
		query := ijQ{head: head, joins: joins, tail: tail}
		sql := query.sql(false)

		// The plan: always checked for its shape, and exactly when Phase 5's
		// order already puts every reachable table after every other
		// (counting reachability per scope and per table alike).
		pl := isPlanText(t, e, sql)
		seenOuter := false
		for _, l := range pl {
			s := strings.TrimLeft(l, " ")
			if !strings.HasPrefix(s, "SeqScan ") && !strings.HasPrefix(s, "IndexScan ") {
				continue
			}
			if !seenOuter {
				seenOuter = true
				if !strings.HasPrefix(s, "SeqScan ") {
					t.Fatalf("query %d: %s\nouter table not a SeqScan:%s", q, sql, showPlan(pl))
				}
				continue
			}
			if strings.HasPrefix(s, "IndexScan ") {
				m := ijScanLine.FindStringSubmatch(l)
				if m == nil || m[5] == m[7] {
					t.Fatalf("query %d: %s\nbad IndexScan line %q", q, sql, l)
				}
				stats["IndexScan "+m[4]]++
			}
		}
		order := make([]int, n)
		for i := range order {
			order[i] = i
		}
		sort.SliceStable(order, func(x, y int) bool {
			return count(scopes[order[x]].tab.name) > count(scopes[order[y]].tab.name)
		})
		reach := make([]bool, n)
		tabReach := map[string]bool{}
		for _, on := range ons {
			for _, c := range ijConjuncts(on) {
				s1, c1, s2, c2, ok := ijEq(pr, c)
				if !ok || s1 == s2 {
					continue
				}
				for _, sc := range [][2]int{{s1, c1}, {s2, c2}} {
					tab := scopes[sc[0]].tab
					if indexed(tab.name, tab.cols[sc[1]]) {
						reach[sc[0]] = true
						tabReach[tab.name] = true
					}
				}
			}
		}
		safe := true
		for x := 0; x < n; x++ {
			for y := x + 1; y < n; y++ {
				a, b := order[x], order[y]
				if (reach[a] && !reach[b]) || (tabReach[scopes[a].tab.name] && !tabReach[scopes[b].tab.name]) {
					safe = false
				}
			}
		}
		if safe {
			stats["exact plan"]++
			want := ijWantPlan(pr, scopes, order, ons, where, ixs, stats)
			if strings.Join(pl, "\n") != strings.Join(want, "\n") {
				t.Fatalf("query %d: .plan %s\nPlan:%s\nwant:%s", q, sql, showPlan(pl), showPlan(want))
			}
		}

		rows := ijSame(t, e, query)
		if len(rows) > 0 {
			stats["nonempty"]++
		}
		q++
	}
	t.Logf("stats %v", stats)
	for k, least := range map[string]int{"2 tables": 40, "3 tables": 20, "4 tables": 5, "empty table": 10, "300 rows": 10,
		"IndexScan HASH": 10, "IndexScan BTREE": 10, "exact plan": 60, "exact HASH": 5, "exact BTREE": 5,
		"exact remaining": 5, "exact bare": 5, "nonempty": 40} {
		if stats[k] < least {
			t.Errorf("only %d of %q, want at least %d (stats %v)", stats[k], k, least, stats)
		}
	}
}

// ijWantPlan is the Step 53 plan of a random join in physical order order.
func ijWantPlan(pr jpPrinter, scopes []rjScope, order []int, ons []*rjNode, where *rjNode, ixs []ijIndex, stats map[string]int) []string {
	n := len(scopes)
	pos := make([]int, n)
	for p, si := range order {
		pos[si] = p
	}
	byJoin := make([][]*rjNode, n)
	for _, on := range ons {
		set := map[int]bool{}
		pr.refs(on, set)
		lvl := 1
		for si := range set {
			if pos[si] > lvl {
				lvl = pos[si]
			}
		}
		byJoin[lvl] = append(byJoin[lvl], ijConjuncts(on)...)
	}
	plan := []string{}
	var projected []string
	for _, s := range scopes {
		for j := range s.tab.cols {
			projected = append(projected, s.scope+"."+s.tab.cols[j])
		}
	}
	plan = append(plan, "Project "+strings.Join(projected, ", "))
	base := 1
	if where != nil {
		plan = append(plan, "  Filter "+pr.text(where))
		base = 2
	}
	ref := func(s rjScope) string {
		if s.scope != s.tab.name {
			return s.tab.name + " " + s.scope
		}
		return s.tab.name
	}
	inner := make([]string, n)
	inner[0] = "SeqScan " + ref(scopes[order[0]])
	var joinLines []string
	for k := 1; k < n; k++ {
		ti := order[k]
		T := scopes[ti]
		inner[k] = "SeqScan " + ref(T)
		chosen := -1
		for _, kind := range []string{"HASH", "BTREE"} {
			for i, c := range byJoin[k] {
				s1, c1, s2, c2, ok := ijEq(pr, c)
				if !ok || s1 == s2 {
					continue
				}
				if s2 == ti {
					s1, c1, s2, c2 = s2, c2, s1, c1
				}
				if s1 != ti {
					continue
				}
				if ix := ijFirstIndex(ixs, T.tab.name, T.tab.cols[c1], kind); ix != "" {
					chosen = i
					inner[k] = "IndexScan " + ref(T) + " USING " + ix + " (" + kind + "): " +
						T.scope + "." + T.tab.cols[c1] + " = " + scopes[s2].scope + "." + scopes[s2].tab.cols[c2]
					stats["exact "+kind]++
					break
				}
			}
			if chosen >= 0 {
				break
			}
		}
		var rest []*rjNode
		for i, c := range byJoin[k] {
			if i != chosen {
				rest = append(rest, c)
			}
		}
		line := "NestedLoopJoin"
		switch {
		case len(rest) == 1:
			line += " " + pr.text(rest[0])
		case len(rest) > 1:
			var parts []string
			for _, c := range rest {
				parts = append(parts, pr.andOperand(c))
			}
			line += " " + strings.Join(parts, " AND ")
		}
		if chosen >= 0 && len(rest) > 0 {
			stats["exact remaining"]++
		}
		if chosen >= 0 && len(rest) == 0 {
			stats["exact bare"]++
		}
		joinLines = append(joinLines, line)
	}
	for k := n - 1; k >= 1; k-- {
		plan = append(plan, strings.Repeat("  ", base+n-1-k)+joinLines[k-1])
	}
	plan = append(plan, strings.Repeat("  ", base+n-1)+inner[0])
	for k := 1; k < n; k++ {
		plan = append(plan, strings.Repeat("  ", base+n-k)+inner[k])
	}
	return plan
}

// --- acceptance 9: concurrency (D-41) ---

func TestIndexNestedLoopConcurrent(t *testing.T) {
	e := batteryIndexed(t)
	for w := 0; w < 2; w++ {
		exOK(t, e, fmt.Sprintf("CREATE TABLE w%da (id INTEGER, v INTEGER); CREATE TABLE w%db (id INTEGER, k INTEGER);", w, w))
		ciOK(t, e, fmt.Sprintf("CREATE INDEX w%da_h ON w%da(id) USING HASH;", w, w))
		ciOK(t, e, fmt.Sprintf("CREATE INDEX w%db_b ON w%db(id) USING BTREE;", w, w))
	}
	sel := strings.TrimPrefix(batteryLines(t, 166, 167), ".plan ")
	errs := make(chan string, 64)
	report := func(format string, args ...any) {
		select {
		case errs <- fmt.Sprintf(format, args...):
		default:
		}
	}
	query := func(sql string, want [][]value.Value) {
		rs := e.Execute(sql)
		if len(rs) != 1 || rs[0].Err != nil {
			report("%s: %d results %+v", sql, len(rs), rs)
			return
		}
		if msg := sameRows(rs[0].Rows, want); msg != "" {
			report("%s: %s", sql, msg)
		}
	}
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				query(sel, line166Rows())
				rs := e.Execute(".plan " + sel)
				if len(rs) != 1 || rs[0].Err != nil || len(rs[0].Plan) != 4 || rs[0].Plan[3] != ijIdxID {
					report("plan: %+v", rs)
				}
			}
		}()
	}
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			ta, tb := fmt.Sprintf("w%da", w), fmt.Sprintf("w%db", w)
			var as, bs [][]value.Value
			exec := func(sql string) {
				rs := e.Execute(sql)
				if len(rs) != 1 || rs[0].Err != nil {
					report("%s: %+v", sql, rs)
				}
			}
			for r := int64(0); r < 25; r++ {
				exec(fmt.Sprintf("INSERT INTO %s VALUES (%d, %d), (%d, %d);", ta, r, r*10, r, r*10+1))
				as = append(as, row(I(r), I(r*10)), row(I(r), I(r*10+1)))
				exec(fmt.Sprintf("INSERT INTO %s VALUES (%d, %d), (NULL, %d);", tb, r, r*100, r))
				bs = append(bs, row(I(r), I(r*100)), row(N, I(r)))
				exec(fmt.Sprintf("UPDATE %s SET v = %d WHERE id = %d AND v = %d;", ta, r*10+5, r, r*10))
				for _, m := range as {
					if m[0].I == r && m[1].I == r*10 {
						m[1] = I(r*10 + 5)
					}
				}
				if r > 0 {
					exec(fmt.Sprintf("DELETE FROM %s WHERE id = %d AND v = %d;", ta, r-1, (r-1)*10+5))
					var kept [][]value.Value
					for _, m := range as {
						if !(m[0].I == r-1 && m[1].I == (r-1)*10+5) {
							kept = append(kept, m)
						}
					}
					as = kept
				}
				if r%3 == 0 {
					exec(fmt.Sprintf("UPDATE %s SET id = %d WHERE id = %d;", tb, r+1000, r))
					for _, m := range bs {
						if m[0].Kind == value.KindInt && m[0].I == r {
							m[0] = I(r + 1000)
						}
					}
				}
				var want [][]value.Value
				for _, a := range as {
					for _, b := range bs {
						if b[0].Kind == value.KindInt && b[0].I == a[0].I {
							want = append(want, row(a[0], a[1], b[1]))
						}
					}
				}
				sql := fmt.Sprintf("SELECT a.id, a.v, b.k FROM %s a JOIN %s b ON b.id = a.id;", ta, tb)
				query(sql, want)
				rs := e.Execute(".plan " + sql)
				if len(rs) != 1 || rs[0].Err != nil || !strings.Contains(strings.Join(rs[0].Plan, "\n"), "IndexScan") {
					report("plan %s: %+v", sql, rs)
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
	ijWant(t, "after", selectOK(t, e, sel).Rows, line166Rows()...)
}
