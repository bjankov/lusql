package engine_test

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// Step 54: index-aware join order. The tables are sorted: every table no ON
// conjunct `T.c = X.d` (X another scope, T.c indexed) can reach before every
// table one can, then by current row count descending (D-13), then in
// written order. ON placement and Step 53's IndexScan rule apply to that
// order. Results are compared as multisets against the reference (each ON
// written `ON (<on>) = TRUE`), never sorted (D-45).

// --- helpers (Step 54) ---

// ioUO is `SELECT <sel> FROM users u JOIN orders o ON <on>`: users written first.
func ioUO(sel, on string) ijQ {
	return ijQ{head: "SELECT " + sel + " FROM users u", joins: [][2]string{ijJ("orders o", on)}}
}

// ioRowsOK runs q, compares it with its reference and requires want.
func ioRowsOK(t *testing.T, e *engine.Engine, q ijQ, want ...[]value.Value) {
	t.Helper()
	ijWant(t, q.sql(false), ijSame(t, e, q), want...)
}

const ioSeqU = "    SeqScan users u"

// --- acceptance 1: users written first goes inner once its index reaches it ---

func TestIndexJoinOrderUsersWrittenFirst(t *testing.T) {
	q := ioUO("u.name, o.total", "o.user_id = u.id")
	e := batteryIndexed(t)
	rcAll(t, e, map[string]int{"users": 4, "orders": 4})
	ijCheck(t, e, q, ijP166, "  NestedLoopJoin", ijSeqO, ijIdxID)
	ioRowsOK(t, e, q, line166Rows()...)
	// Written either way round, and with the equality either way round.
	ijCheck(t, e, ioUO("u.name, o.total", "u.id = o.user_id"), ijP166, "  NestedLoopJoin", ijSeqO, ijIdxID)
	ijCheck(t, e, ijOU("u.name, o.total", "o.user_id = u.id"), ijP166, "  NestedLoopJoin", ijSeqO, ijIdxID)

	// Without the index users stays outer, as in Phase 5.
	e = battery(t)
	ijCheck(t, e, q, ijP166, "  NestedLoopJoin o.user_id = u.id", ioSeqU, "    SeqScan orders o")
	ioRowsOK(t, e, q, line166Rows()...)
	// Only line 154's B+ tree on age, which no conjunct here equates: still Phase 5.
	ciOK(t, e, batteryLine(t, 154))
	ijCheck(t, e, q, ijP166, "  NestedLoopJoin o.user_id = u.id", ioSeqU, "    SeqScan orders o")
	// Line 153 next: the very next statement sees the index (D-13).
	rs := e.Execute(batteryLine(t, 153) + "\n.plan " + q.sql(false))
	if len(rs) != 2 || rs[0].Err != nil {
		t.Fatalf("CREATE INDEX then .plan: %+v", rs)
	}
	samePlan(t, "after CREATE INDEX in one script", rs[1], []string{ijP166, "  NestedLoopJoin", ijSeqO, ijIdxID})
}

// A B+ tree reaches a table just as a hash index does.
func TestIndexJoinOrderBTreeReaches(t *testing.T) {
	e := ijEngine(t, "CREATE INDEX bo ON orders(user_id) USING BTREE;")
	q := ioUO("u.name, o.total", "o.user_id = u.id")
	plan := []string{ijP166, "  NestedLoopJoin", ioSeqU, "    IndexScan orders o USING bo (BTREE): o.user_id = u.id"}
	ijCheck(t, e, q, plan...)
	// Orders made much larger still go inner.
	insertOK(t, e, "INSERT INTO orders VALUES (5, 2, 7), (6, 2, 8), (7, 9, 1), (8, NULL, 2), (9, 3, 3), (10, 1, 4);", 6)
	ijCheck(t, e, q, plan...)
	ioRowsOK(t, e, q, append(line166Rows(), row(S("Ben"), I(7)), row(S("Ben"), I(8)), row(S("Cy"), I(3)), row(S("Ada"), I(4)))...)
}

// --- acceptance 2: a larger reachable table still goes inner ---

// ioManyUsers adds 1000 users (ids 2000–2999) whose city_id cycles through
// NULL, 10, 20, 30 and 40, and creates ix_city.
func ioManyUsers(t *testing.T) *engine.Engine {
	t.Helper()
	e := battery(t)
	cities := []value.Value{N, I(10), I(20), I(30), I(40)}
	var rows [][]value.Value
	for i := 0; i < 1000; i++ {
		rows = append(rows, row(I(int64(2000+i)), S(fmt.Sprintf("n%d", i)), I(int64(i%50)), cities[i%5]))
	}
	insertRows(t, e, "users", rows, 100)
	ciOK(t, e, "CREATE INDEX ix_city ON users(city_id) USING HASH;")
	rcAll(t, e, map[string]int{"users": 1004, "cities": 3})
	return e
}

func TestIndexJoinOrderLargerReachableGoesInner(t *testing.T) {
	e := ioManyUsers(t)
	inner := "    IndexScan users USING ix_city (HASH): users.city_id = cities.id"
	for _, q := range []ijQ{
		{head: "SELECT users.name FROM users", joins: [][2]string{ijJ("cities", "cities.id = users.city_id")}},
		{head: "SELECT users.name FROM users", joins: [][2]string{ijJ("cities", "users.city_id = cities.id")}},
		{head: "SELECT users.name FROM cities", joins: [][2]string{ijJ("users", "cities.id = users.city_id")}},
	} {
		ijCheck(t, e, q, "Project users.name", "  NestedLoopJoin", "    SeqScan cities", inner)
		// Ada, Ben, Cy, and the 600 new users in cities 10, 20 and 30.
		if rows := ijSame(t, e, q); len(rows) != 603 {
			t.Fatalf("%s: %d rows, want 603", q.sql(false), len(rows))
		}
	}
	// The acceptance line's exact statement.
	planOK(t, e, ".plan SELECT users.name FROM users JOIN cities ON cities.id = users.city_id;",
		"Project users.name", "  NestedLoopJoin", "    SeqScan cities", inner)

	// An empty unreachable table still goes outer.
	delCount(t, e, "DELETE FROM cities;", 3)
	q := ijQ{head: "SELECT users.name FROM users", joins: [][2]string{ijJ("cities", "cities.id = users.city_id")}}
	ijCheck(t, e, q, "Project users.name", "  NestedLoopJoin", "    SeqScan cities", inner)
	ioRowsOK(t, e, q)
}

// --- acceptance 3: both reachable: row count descending, then written order ---

func TestIndexJoinOrderBothReachable(t *testing.T) {
	e := ijEngine(t, batteryLine(t, 153), "CREATE INDEX io_uid ON orders(user_id) USING HASH;")
	uFirst := ioUO("u.name, o.total", "o.user_id = u.id")
	oFirst := ijOU("u.name, o.total", "o.user_id = u.id")
	usersOuter := []string{ijP166, "  NestedLoopJoin", ioSeqU, "    IndexScan orders o USING io_uid (HASH): o.user_id = u.id"}
	ordersOuter := []string{ijP166, "  NestedLoopJoin", ijSeqO, ijIdxID}

	// 4 and 4: the one written first is outer.
	rcAll(t, e, map[string]int{"users": 4, "orders": 4})
	ijCheck(t, e, uFirst, usersOuter...)
	ijCheck(t, e, oFirst, ordersOuter...)
	ioRowsOK(t, e, uFirst, line166Rows()...)
	ioRowsOK(t, e, oFirst, line166Rows()...)

	// orders 5 > users 4: orders outer however written.
	insertOK(t, e, "INSERT INTO orders VALUES (5, 2, 7);", 1)
	ijCheck(t, e, uFirst, ordersOuter...)
	ijCheck(t, e, oFirst, ordersOuter...)
	ioRowsOK(t, e, uFirst, append(line166Rows(), row(S("Ben"), I(7)))...)

	// users 6 > orders 5: users outer however written.
	insertOK(t, e, "INSERT INTO users VALUES (7, 'Eve', 20, 10), (8, 'Fay', NULL, NULL);", 2)
	ijCheck(t, e, uFirst, usersOuter...)
	ijCheck(t, e, oFirst, usersOuter...)
	ioRowsOK(t, e, oFirst, append(line166Rows(), row(S("Ben"), I(7)))...)

	// A self-join: both scopes reachable, equal counts, written order.
	e = batteryIndexed(t)
	ijCheck(t, e, ijQ{head: "SELECT a.name, b.name FROM users a", joins: [][2]string{ijJ("users b", "a.id = b.id")}},
		"Project a.name, b.name", "  NestedLoopJoin", "    SeqScan users a", "    IndexScan users b USING idx_users_id (HASH): b.id = a.id")
	ijCheck(t, e, ijQ{head: "SELECT a.name, b.name FROM users b", joins: [][2]string{ijJ("users a", "a.id = b.id")}},
		"Project a.name, b.name", "  NestedLoopJoin", "    SeqScan users b", "    IndexScan users a USING idx_users_id (HASH): a.id = b.id")
}

// --- acceptance 4: what reaches a table and what doesn't ---

// With idx_users_id, users written first and 4 rows each, Phase 5 puts users
// outer; it moves inner exactly when a conjunct reaches it.
func TestIndexJoinOrderUnreachableForms(t *testing.T) {
	e := ijEngine(t, batteryLine(t, 153))
	for _, on := range []string{
		"o.user_id = u.id OR o.total = u.age",
		"o.user_id = u.id OR FALSE",
		"(o.user_id = u.id AND o.total > 1) OR o.id = 99",
		"u.id > o.user_id",
		"u.id >= o.user_id AND u.id <= o.user_id",
		"o.user_id < u.id",
		"u.id <> o.user_id",
		"u.id BETWEEN o.user_id AND o.total",
		"u.id = 1",
		"1000 = u.id AND o.user_id > 0",
		"u.id = NULL",
		"u.id = u.age AND o.total > 1",
		"u.age = u.id",
		"(u.id = o.user_id) = TRUE",
		"o.user_id = o.id AND u.name = 'Ada'",
	} {
		t.Run(on, func(t *testing.T) {
			q := ioUO("u.name, o.total", on)
			r := ex(t, e, ".plan "+q.sql(false))
			if r.Err != nil {
				// A form the grammar lacks is a test bug, not a finding.
				t.Fatalf("test bug? %q: %v", on, r.Err)
			}
			if len(r.Plan) != 4 || r.Plan[2] != ioSeqU || r.Plan[3] != "    SeqScan orders o" {
				t.Fatalf("%q: users must stay outer, both SeqScans:%s", on, showPlan(r.Plan))
			}
			ijSame(t, e, q)
		})
	}

	// The same users made reachable by one more conjunct, plain or in
	// parentheses (a parenthesized AND still splits at the top level).
	for _, c := range []struct{ on, join string }{
		{"o.total > 1 AND u.id = o.user_id", "  NestedLoopJoin o.total > 1"},
		{"(o.total > 1 AND o.user_id = u.id)", "  NestedLoopJoin o.total > 1"},
		{"(o.user_id = u.id OR o.total = u.age) AND o.user_id = u.id", "  NestedLoopJoin o.user_id = u.id OR o.total = u.age"},
		{"u.id = 1 AND u.id = o.user_id", "  NestedLoopJoin u.id = 1"},
	} {
		ijCheck(t, e, ioUO("u.name, o.total", c.on), ijP166, c.join, ijSeqO, ijIdxID)
	}
}

// A conjunct in any ON counts, not only in the reached table's own JOIN.
func TestIndexJoinOrderAnyOnCounts(t *testing.T) {
	e := batteryIndexed(t)
	rcAll(t, e, map[string]int{"users": 4, "orders": 4, "cities": 3})
	// users is reached by orders' ON; users' own ON (on cities) reaches
	// nothing. Unreachable orders (4) and cities (3) first, by count.
	q := ijQ{head: "SELECT u.name, c.name, o.total FROM users u",
		joins: [][2]string{ijJ("cities c", "c.id = u.city_id"), ijJ("orders o", "o.user_id = u.id")}}
	ijCheck(t, e, q, "Project u.name, c.name, o.total", "  NestedLoopJoin c.id = u.city_id", "    NestedLoopJoin",
		"      SeqScan orders o", "      SeqScan cities c", "    IndexScan users u USING idx_users_id (HASH): u.id = o.user_id")
	ioRowsOK(t, e, q, row(S("Ada"), S("Zagreb"), I(50)), row(S("Ada"), S("Zagreb"), I(20)), row(S("Cy"), S("Split"), I(99)))

	// A self-join under two aliases reaches b; cities, unreachable, goes outer
	// although smaller.
	q = ijQ{head: "SELECT a.name, b.name, c.name FROM users a",
		joins: [][2]string{ijJ("users b", "b.id = a.id"), ijJ("cities c", "c.id = b.city_id")}}
	ijCheck(t, e, q, "Project a.name, b.name, c.name", "  NestedLoopJoin c.id = b.city_id", "    NestedLoopJoin",
		"      SeqScan cities c", "      SeqScan users a", "    IndexScan users b USING idx_users_id (HASH): b.id = a.id")
	ioRowsOK(t, e, q, row(S("Ada"), S("Ada"), S("Zagreb")), row(S("Ben"), S("Ben"), S("Zagreb")), row(S("Cy"), S("Cy"), S("Split")))
}

// --- acceptance 5: a, b, c with ib_y and ic_z ---

func TestIndexJoinOrderABC(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE a (x INTEGER); CREATE TABLE b (y INTEGER, w INTEGER); CREATE TABLE c (z INTEGER);")
	var as, bs, cs [][]value.Value
	for i := 0; i < 10; i++ {
		x := I(int64(i % 4))
		if i == 9 {
			x = N
		}
		as = append(as, row(x))
	}
	for i := 0; i < 5; i++ {
		bs = append(bs, row(I(int64(i)), I(int64(i%3))))
	}
	bs[4][1] = N
	for i := 0; i < 20; i++ {
		cs = append(cs, row(I(int64(i%6))))
	}
	cs[19][0] = N
	insertRows(t, e, "a", as, 10)
	insertRows(t, e, "b", bs, 10)
	insertRows(t, e, "c", cs, 10)
	ciOK(t, e, "CREATE INDEX ib_y ON b(y) USING HASH;")
	ciOK(t, e, "CREATE INDEX ic_z ON c(z) USING HASH;")
	rcAll(t, e, map[string]int{"a": 10, "b": 5, "c": 20})

	planOK(t, e, ".plan SELECT a.x FROM a JOIN b ON a.x = b.y JOIN c ON c.z = b.w;",
		"Project a.x", "  NestedLoopJoin c.z = b.w", "    NestedLoopJoin", "      SeqScan a", "      SeqScan c",
		"    IndexScan b USING ib_y (HASH): b.y = a.x")
	// The written-order model.
	var want [][]value.Value
	for _, ar := range as {
		for _, br := range bs {
			for _, cr := range cs {
				if ar[0].Kind != value.KindNull && br[1].Kind != value.KindNull && cr[0].Kind != value.KindNull &&
					ar[0].I == br[0].I && cr[0].I == br[1].I {
					want = append(want, row(ar[0]))
				}
			}
		}
	}
	if len(want) == 0 {
		t.Fatalf("test bug: the model is empty")
	}
	q := ijQ{head: "SELECT a.x FROM a", joins: [][2]string{ijJ("b", "a.x = b.y"), ijJ("c", "c.z = b.w")}}
	ioRowsOK(t, e, q, want...)

	// A B+ tree on c.z instead reaches c just the same.
	e2 := engine.New()
	exOK(t, e2, "CREATE TABLE a (x INTEGER); CREATE TABLE b (y INTEGER, w INTEGER); CREATE TABLE c (z INTEGER);")
	insertRows(t, e2, "a", as, 10)
	insertRows(t, e2, "b", bs, 10)
	insertRows(t, e2, "c", cs, 10)
	ciOK(t, e2, "CREATE INDEX ib_y ON b(y) USING HASH;")
	ciOK(t, e2, "CREATE INDEX ic_z ON c(z) USING BTREE;")
	ijCheck(t, e2, q, "Project a.x", "  NestedLoopJoin c.z = b.w", "    NestedLoopJoin", "      SeqScan a", "      SeqScan c",
		"    IndexScan b USING ib_y (HASH): b.y = a.x")
	ioRowsOK(t, e2, q, want...)
}

// --- acceptance 6: DML changes the counts; the next execution follows (D-13) ---

func TestIndexJoinOrderFollowsDML(t *testing.T) {
	e := ijEngine(t, batteryLine(t, 153), "CREATE INDEX io_uid ON orders(user_id) USING HASH;")
	q := ioUO("u.name, o.total", "o.user_id = u.id")
	p := ".plan " + q.sql(false)
	usersOuter := []string{ijP166, "  NestedLoopJoin", ioSeqU, "    IndexScan orders o USING io_uid (HASH): o.user_id = u.id"}
	ordersOuter := []string{ijP166, "  NestedLoopJoin", ijSeqO, ijIdxID}
	planOK(t, e, p, usersOuter...)

	// One script: each `.plan` reads the counts as they are when it runs.
	rs := e.Execute(p + " INSERT INTO orders VALUES (5, 2, 7); " + p + " DELETE FROM orders WHERE id = 5; " + p)
	if len(rs) != 5 {
		t.Fatalf("got %d results, want 5", len(rs))
	}
	samePlan(t, "before INSERT", rs[0], usersOuter)
	samePlan(t, "after INSERT", rs[2], ordersOuter)
	samePlan(t, "after DELETE", rs[4], usersOuter)

	// A failed INSERT counts nothing.
	failsAs[*dberr.TypeError](t, e, "INSERT INTO orders VALUES (5, 2, 7), ('x', 1, 1);")
	rcOK(t, e, "orders", 4)
	planOK(t, e, p, usersOuter...)
	// An UPDATE changes no count.
	exOK(t, e, "UPDATE orders SET user_id = 2 WHERE id = 4;")
	planOK(t, e, p, usersOuter...)
	ioRowsOK(t, e, q, row(S("Ada"), I(50)), row(S("Ada"), I(20)), row(S("Cy"), I(99)), row(S("Ben"), I(5)))
	// Deleting users flips the order.
	delCount(t, e, "DELETE FROM users WHERE id = 1000;", 1)
	planOK(t, e, p, ordersOuter...)
	ioRowsOK(t, e, q, row(S("Ada"), I(50)), row(S("Ada"), I(20)), row(S("Cy"), I(99)), row(S("Ben"), I(5)))

	// Reachability beats any count change: with only idx_users_id, users stays
	// inner while it shrinks to 0 and grows past orders.
	e = batteryIndexed(t)
	for _, step := range []string{"", "DELETE FROM orders;", "INSERT INTO users VALUES (5, 'E', 1, 1), (6, 'F', 1, 1);", "DELETE FROM users;"} {
		if step != "" {
			exOK(t, e, step)
		}
		planOK(t, e, p, ordersOuter...)
		ijSame(t, e, q)
	}
}

// --- acceptance 7: 300 random SELECTs, every written order ---

// ioRefs adds the scope name of every column n references to set.
func ioRefs(n *rjNode, set map[string]bool) {
	if n.op == "col" {
		set[n.text[:strings.IndexByte(n.text, '.')]] = true
	}
	for _, k := range n.kids {
		ioRefs(k, set)
	}
}

// ioScanScope is the scope name a SeqScan or IndexScan line names, or "".
func ioScanScope(line string) string {
	f := strings.Fields(line)
	if len(f) < 2 || (f[0] != "SeqScan" && f[0] != "IndexScan") {
		return ""
	}
	if len(f) >= 3 && f[2] != "USING" {
		return f[2]
	}
	return f[1]
}

func TestIndexJoinOrderRandom(t *testing.T) {
	g := &ijRGen{rng: rand.New(rand.NewSource(5454))}
	e := engine.New()
	const maxRows = 200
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
		for n > 0 {
			k := min(n, 100)
			var vs []string
			for i := 0; i < k; i++ {
				var ls []string
				for _, kd := range tab.kinds {
					ls = append(ls, g.val(kd))
				}
				vs = append(vs, "("+strings.Join(ls, ", ")+")")
			}
			insertOK(t, e, "INSERT INTO "+tab.name+" VALUES "+strings.Join(vs, ", ")+";", k)
			n -= k
		}
	}
	insert(ijTables[0], maxRows)
	insert(ijTables[1], g.rng.Intn(30))
	insert(ijTables[2], g.rng.Intn(10))
	var ixs []ijIndex
	createIndex := func() {
		tab := ijTables[g.rng.Intn(len(ijTables))]
		j := g.rng.Intn(len(tab.cols))
		kind := []string{"HASH", "BTREE"}[g.rng.Intn(2)]
		ix := ijIndex{fmt.Sprintf("ix%d", len(ixs)), tab.name, tab.cols[j], kind}
		ciOK(t, e, "CREATE INDEX "+ix.name+" ON "+ix.table+"("+ix.col+") USING "+kind+";")
		ixs = append(ixs, ix)
	}
	for i := 0; i < 3; i++ {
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
	for q := 0; q < 300; {
		if g.rng.Intn(4) == 0 {
			tab := ijTables[g.rng.Intn(len(ijTables))]
			switch r := g.rng.Intn(10); {
			case r < 4:
				insert(tab, min(1+g.rng.Intn(40), maxRows-count(tab.name)))
			case r < 7:
				exOK(t, e, fmt.Sprintf("DELETE FROM %s WHERE %s = %s;", tab.name, tab.cols[0], g.val(tab.kinds[0])))
			case r < 8:
				if tab.name != "t1" {
					exOK(t, e, "DELETE FROM "+tab.name+";")
				}
			default:
				if len(ixs) < 10 {
					createIndex()
				}
			}
			continue
		}

		// 2–4 scopes (1–3 JOINs) within a work budget.
		var scopes []rjScope
		for try := 0; ; try++ {
			n := 2 + g.rng.Intn(3)
			if try > 20 {
				n = 2
			}
			scopes = nil
			used := map[string]bool{}
			work, off := 1, 0
			for i := 0; i < n; i++ {
				tab := ijTables[g.rng.Intn(len(ijTables))]
				if n > 2 && tab.name == "t1" && g.rng.Intn(3) > 0 {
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
			if work <= 6000 || (try > 20 && work <= 40000) {
				break
			}
		}
		n := len(scopes)
		stats[fmt.Sprint(n, " tables")]++
		for _, s := range scopes {
			switch c := count(s.tab.name); {
			case c == 0:
				stats["empty table"]++
			case c == maxRows:
				stats["200 rows"]++
			}
		}

		// ONs as written, and the groups they are made of with the scopes
		// each references.
		ons := make([]*rjNode, n)
		refs := make([]map[string]bool, n)
		for i := 1; i < n; i++ {
			ons[i] = g.on(scopes[:i+1])
			refs[i] = map[string]bool{}
			ioRefs(ons[i], refs[i])
		}
		var where *rjNode
		if g.rng.Intn(4) == 0 {
			where = g.on(scopes)
		}
		var sel []string
		for _, s := range scopes {
			for _, c := range s.tab.cols {
				sel = append(sel, s.scope+"."+c)
			}
		}
		ref := func(s rjScope) string {
			if s.scope != s.tab.name {
				return s.tab.name + " " + s.scope
			}
			return s.tab.name
		}
		build := func(perm []int) ijQ {
			// Each ON goes on the first JOIN of perm that sees every scope it names.
			at := make([][]string, n)
			for i := 1; i < n; i++ {
				k := 1
				for p, si := range perm {
					if refs[i][scopes[si].scope] && p > k {
						k = p
					}
				}
				at[k] = append(at[k], ons[i].sql())
			}
			q := ijQ{head: "SELECT " + strings.Join(sel, ", ") + " FROM " + ref(scopes[perm[0]])}
			for k := 1; k < n; k++ {
				on := "TRUE"
				if len(at[k]) == 1 {
					on = at[k][0]
				} else if len(at[k]) > 1 {
					on = "(" + strings.Join(at[k], ") AND (") + ")"
				}
				q.joins = append(q.joins, ijJ(ref(scopes[perm[k]]), on))
			}
			if where != nil {
				q.tail = " WHERE " + where.sql()
			}
			return q
		}
		written := make([]int, n)
		for i := range written {
			written[i] = i
		}
		base := ijQ{head: "SELECT " + strings.Join(sel, ", ") + " FROM " + ref(scopes[0])}
		for i := 1; i < n; i++ {
			base.joins = append(base.joins, ijJ(ref(scopes[i]), ons[i].sql()))
		}
		if where != nil {
			base.tail = " WHERE " + where.sql()
		}
		want := ijSame(t, e, base)
		if len(want) > 0 {
			stats["nonempty"]++
		}

		// Reachability per scope, and per table: the exact order is checked
		// only where the two agree.
		reach := map[string]bool{}
		tabReach := map[string]bool{}
		for i := 1; i < n; i++ {
			for _, c := range ijConjuncts(ons[i]) {
				if c.op != "cmp" || c.cmp != "=" || c.kids[0].op != "col" || c.kids[1].op != "col" {
					continue
				}
				var sides [2][2]string
				for k := 0; k < 2; k++ {
					txt := c.kids[k].text
					dot := strings.IndexByte(txt, '.')
					sides[k] = [2]string{txt[:dot], txt[dot+1:]}
				}
				if sides[0][0] == sides[1][0] {
					continue
				}
				for _, sd := range sides {
					for _, s := range scopes {
						if s.scope == sd[0] && indexed(s.tab.name, sd[1]) {
							reach[s.scope] = true
							tabReach[s.tab.name] = true
						}
					}
				}
			}
		}
		agree := true
		for _, s := range scopes {
			if reach[s.scope] != tabReach[s.tab.name] {
				agree = false
			}
		}

		for _, perm := range jpPerms(n) {
			pq := build(perm)
			sql := pq.sql(false)
			r := selectOK(t, e, sql)
			if msg := sameRows(r.Rows, want); msg != "" {
				t.Fatalf("query %d: %s\nvs reference %s:\n%s", q, sql, base.sql(true), msg)
			}
			stats["permutations"]++

			pl := isPlanText(t, e, sql)
			var got []string
			for _, l := range pl {
				if s := ioScanScope(l); s != "" {
					got = append(got, s)
				}
			}
			if len(got) != n {
				t.Fatalf("query %d: .plan %s: %d scans, want %d:%s", q, sql, len(got), n, showPlan(pl))
			}
			if !agree {
				stats["order unchecked"]++
				continue
			}
			order := append([]int{}, perm...)
			sort.SliceStable(order, func(x, y int) bool {
				a, b := scopes[order[x]], scopes[order[y]]
				if reach[a.scope] != reach[b.scope] {
					return !reach[a.scope]
				}
				return count(a.tab.name) > count(b.tab.name)
			})
			for k, si := range order {
				if got[k] != scopes[si].scope {
					t.Fatalf("query %d: .plan %s\nPlan:%s\nwant scan order %v", q, sql, showPlan(pl), func() []string {
						var w []string
						for _, si := range order {
							w = append(w, scopes[si].scope)
						}
						return w
					}())
				}
			}
			stats["order checked"]++
			for x := 0; x < n; x++ {
				for y := x + 1; y < n; y++ {
					a, b := scopes[order[x]], scopes[order[y]]
					if !reach[a.scope] && reach[b.scope] && count(b.tab.name) > count(a.tab.name) {
						stats["reachable inner of smaller unreachable"]++
					}
				}
			}
		}
		q++
	}
	t.Logf("stats %v", stats)
	for k, least := range map[string]int{"2 tables": 60, "3 tables": 40, "4 tables": 20, "nonempty": 60, "empty table": 10, "200 rows": 20,
		"order checked": 300, "reachable inner of smaller unreachable": 1} {
		if stats[k] < least {
			t.Errorf("only %d of %q, want at least %d (stats %v)", stats[k], k, least, stats)
		}
	}
}
