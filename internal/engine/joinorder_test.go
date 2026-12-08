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

// Step 44: join order by row count, and join nodes in `.plan`.

// --- helpers (Step 44) ---

// planOf is `.plan <sql>`, for SELECT text that ends in `;`.
func planOf(sql string) string { return ".plan " + sql }

// line112 is battery lines 112–113 (users u JOIN cities c).
func line112(t *testing.T) string { return batteryLines(t, 112, 113) }

func plan112UsersFirst() []string {
	return []string{"Project u.name, c.name", "  NestedLoopJoin u.city_id = c.id", "    SeqScan users u", "    SeqScan cities c"}
}

func plan112CitiesFirst() []string {
	return []string{"Project u.name, c.name", "  NestedLoopJoin u.city_id = c.id", "    SeqScan cities c", "    SeqScan users u"}
}

// samePlan requires one Result to be a successful `.plan` with Plan exactly want.
func samePlan(t *testing.T, what string, r engine.Result, want []string) {
	t.Helper()
	planShape(t, what, r)
	if r.Err != nil || strings.Join(r.Plan, "\n") != strings.Join(want, "\n") || len(r.Plan) != len(want) {
		t.Fatalf("%s: Err %v Plan:%s\nwant:%s", what, r.Err, showPlan(r.Plan), showPlan(want))
	}
}

// abc returns an engine with a(x INTEGER), b(x INTEGER, y INTEGER) and
// c(y INTEGER) holding the given INSERT value lists ("" for no rows).
func abc(t *testing.T, aVals, bVals, cVals string) *engine.Engine {
	t.Helper()
	e := engine.New()
	exOK(t, e, "CREATE TABLE a (x INTEGER); CREATE TABLE b (x INTEGER, y INTEGER); CREATE TABLE c (y INTEGER);")
	for tb, vals := range map[string]string{"a": aVals, "b": bVals, "c": cVals} {
		if vals != "" {
			exOK(t, e, "INSERT INTO "+tb+" VALUES "+vals+";")
		}
	}
	return e
}

// abc312 is a with 3 rows, b with 1 and c with 2 (acceptance line 4).
func abc312(t *testing.T) *engine.Engine {
	t.Helper()
	e := abc(t, "(1), (2), (3)", "(1, 5)", "(5), (6)")
	rcAll(t, e, map[string]int{"a": 3, "b": 1, "c": 2})
	return e
}

// --- acceptance 1: battery lines 166–167 ---

func TestJoinPlanBatteryLine166(t *testing.T) {
	e := battery(t)
	rcAll(t, e, map[string]int{"orders": 4, "users": 4})
	sql := batteryLines(t, 166, 167)
	r := ex(t, e, sql)
	if r.Tag != engine.TagPlan || r.Err != nil {
		t.Fatalf("Tag %v Err %v, want TagPlan and nil", r.Tag, r.Err)
	}
	if len(r.Columns) != 0 || len(r.Rows) != 0 || r.Count != 0 {
		t.Fatalf("Columns %q Rows %d Count %d, want len 0, len 0, 0", r.Columns, len(r.Rows), r.Count)
	}
	samePlan(t, sql, r, []string{"Project u.name, o.total", "  NestedLoopJoin o.user_id = u.id",
		"    SeqScan orders o", "    SeqScan users u"})
}

// --- acceptance 2: battery lines 112, 126, 131, 135 and 139 ---

func TestJoinPlanBatteryLines(t *testing.T) {
	e := battery(t)
	rcAll(t, e, map[string]int{"users": 4, "cities": 3, "orders": 4})
	for _, c := range []struct {
		from, to int
		want     []string
	}{
		{112, 113, plan112UsersFirst()},
		{126, 126, []string{"Project u.name", "  Filter u.age > 30", "    NestedLoopJoin u.id = o.user_id",
			"      SeqScan users u", "      SeqScan orders o"}},
		{131, 133, []string{"Project u.name, c.name, o.total", "  NestedLoopJoin u.city_id = c.id",
			"    NestedLoopJoin o.user_id = u.id", "      SeqScan users u", "      SeqScan orders o", "    SeqScan cities c"}},
		{135, 137, []string{"Project u.name, c.name, o.total", "  NestedLoopJoin u.city_id = c.id",
			"    NestedLoopJoin o.user_id = u.id", "      SeqScan orders o", "      SeqScan users u", "    SeqScan cities c"}},
		{139, 142, []string{"Project u.name, c.name, o.total", "  Filter o.total > 30 AND c.name = 'Zagreb'",
			"    NestedLoopJoin u.city_id = c.id", "      NestedLoopJoin o.user_id = u.id",
			"        SeqScan users u", "        SeqScan orders o", "      SeqScan cities c"}},
	} {
		t.Run(fmt.Sprint(c.from), func(t *testing.T) {
			planOK(t, e, planOf(batteryLines(t, c.from, c.to)), c.want...)
		})
	}
	// Planning changed nothing.
	rcAll(t, e, map[string]int{"users": 4, "cities": 3, "orders": 4})
}

// --- acceptance 3: the order follows the current row counts (D-13) ---

func TestJoinPlanFollowsRowCounts(t *testing.T) {
	e := battery(t)
	p := planOf(line112(t))
	planOK(t, e, p, plan112UsersFirst()...)

	insertOK(t, e, "INSERT INTO cities VALUES (40, 'Pula'), (50, 'Zadar');", 2)
	rcOK(t, e, "cities", 5)
	planOK(t, e, p, plan112CitiesFirst()...)
	jRows(t, e, line112(t), nn, line112Rows()...)

	delCount(t, e, "DELETE FROM cities WHERE id >= 40;", 2)
	rcOK(t, e, "cities", 3)
	planOK(t, e, p, plan112UsersFirst()...)
	jRows(t, e, line112(t), nn, line112Rows()...)
}

// A failing INSERT counts nothing, so it can't change the order.
func TestJoinPlanFailedInsertKeepsOrder(t *testing.T) {
	e := battery(t)
	p := planOf(line112(t))
	failsAs[*dberr.TypeError](t, e, "INSERT INTO cities VALUES (60, 'Osijek'), ('x', 'y');")
	rcOK(t, e, "cities", 3)
	planOK(t, e, p, plan112UsersFirst()...)
	// With 4 cities a failing two-row INSERT would make cities larger.
	insertOK(t, e, "INSERT INTO cities VALUES (40, 'Pula');", 1)
	failsAs[*dberr.TypeError](t, e, "INSERT INTO cities VALUES (60, 'Osijek'), ('x', 'y');")
	rcOK(t, e, "cities", 4)
	planOK(t, e, p, plan112UsersFirst()...)
}

// An UPDATE changes no row count, so it can't change the order.
func TestJoinPlanUpdateKeepsOrder(t *testing.T) {
	e := battery(t)
	p := planOf(line112(t))
	r := ex(t, e, "UPDATE cities SET name = 'Q';")
	if r.Err != nil || r.Count != 3 {
		t.Fatalf("UPDATE: Err %v Count %d, want nil, 3", r.Err, r.Count)
	}
	planOK(t, e, p, plan112UsersFirst()...)
	insertOK(t, e, "INSERT INTO users VALUES (5, 'Eve', 1, 20);", 1)
	insertOK(t, e, "INSERT INTO cities VALUES (40, 'Pula'), (50, 'Zadar'), (60, 'Osijek');", 3)
	planOK(t, e, p, plan112CitiesFirst()...)
	r = ex(t, e, "UPDATE cities SET name = 'R', id = 1;")
	if r.Err != nil || r.Count != 6 {
		t.Fatalf("UPDATE: Err %v Count %d, want nil, 6", r.Err, r.Count)
	}
	planOK(t, e, p, plan112CitiesFirst()...)
}

// Equal counts keep the written order, whichever table is written first.
func TestJoinPlanTiesKeepWrittenOrder(t *testing.T) {
	cFirst := ".plan SELECT u.name, c.name FROM cities c JOIN users u ON u.city_id = c.id;"
	cFirstPlan := []string{"Project u.name, c.name", "  NestedLoopJoin u.city_id = c.id", "    SeqScan cities c", "    SeqScan users u"}

	e := battery(t)
	insertOK(t, e, "INSERT INTO cities VALUES (40, 'Pula');", 1)
	rcAll(t, e, map[string]int{"users": 4, "cities": 4})
	planOK(t, e, planOf(line112(t)), plan112UsersFirst()...)
	planOK(t, e, cFirst, cFirstPlan...)
	jRows(t, e, line112(t), nn, line112Rows()...)

	// Written cities first with fewer cities: users still go outermost.
	e = battery(t)
	planOK(t, e, cFirst, "Project u.name, c.name", "  NestedLoopJoin u.city_id = c.id", "    SeqScan users u", "    SeqScan cities c")

	// Both tables empty.
	e = battery(t)
	delCount(t, e, "DELETE FROM users;", 4)
	delCount(t, e, "DELETE FROM cities;", 3)
	rcAll(t, e, map[string]int{"users": 0, "cities": 0})
	planOK(t, e, planOf(line112(t)), plan112UsersFirst()...)
	planOK(t, e, cFirst, cFirstPlan...)
	jRows(t, e, line112(t), nn)

	// Tables that never held rows.
	e = jEmpty(t)
	planOK(t, e, planOf(line112(t)), plan112UsersFirst()...)
	planOK(t, e, cFirst, cFirstPlan...)
}

// One Execute call: each `.plan` reads the counts as they are when it runs.
func TestJoinPlanInOneScript(t *testing.T) {
	e := battery(t)
	l := strings.TrimSpace(strings.SplitN(line112(t), "--", 2)[0])
	rs := e.Execute(".plan " + l + " INSERT INTO cities VALUES (40, 'Pula'), (50, 'Zadar'); .plan " + l)
	if len(rs) != 3 {
		t.Fatalf("got %d results, want 3", len(rs))
	}
	samePlan(t, "first .plan", rs[0], plan112UsersFirst())
	if rs[1].Err != nil || rs[1].Count != 2 {
		t.Fatalf("INSERT: Err %v Count %d", rs[1].Err, rs[1].Count)
	}
	samePlan(t, "second .plan", rs[2], plan112CitiesFirst())
}

// --- acceptance 4: ON placement and printing ---

func TestJoinPlanOnPlacement(t *testing.T) {
	e := abc312(t)
	planOK(t, e, ".plan SELECT * FROM a JOIN b ON a.x = b.x JOIN c ON c.y = b.y;",
		"Project a.x, b.x, b.y, c.y", "  NestedLoopJoin a.x = b.x AND c.y = b.y", "    NestedLoopJoin",
		"      SeqScan a", "      SeqScan c", "    SeqScan b")
	planOK(t, e, ".plan SELECT * FROM a JOIN b ON a.x = b.x OR b.x IS NULL JOIN c ON c.y = b.y;",
		"Project a.x, b.x, b.y, c.y", "  NestedLoopJoin (a.x = b.x OR b.x IS NULL) AND c.y = b.y", "    NestedLoopJoin",
		"      SeqScan a", "      SeqScan c", "    SeqScan b")
	planOK(t, e, ".plan SELECT * FROM a JOIN b ON a.x = b.x AND b.y = 1 JOIN c ON c.y = b.y;",
		"Project a.x, b.x, b.y, c.y", "  NestedLoopJoin a.x = b.x AND b.y = 1 AND c.y = b.y", "    NestedLoopJoin",
		"      SeqScan a", "      SeqScan c", "    SeqScan b")
	planOK(t, e, ".plan SELECT * FROM a JOIN c ON TRUE JOIN b ON a.x = b.x;",
		"Project a.x, c.y, b.x, b.y", "  NestedLoopJoin a.x = b.x", "    NestedLoopJoin TRUE",
		"      SeqScan a", "      SeqScan c", "    SeqScan b")
	planOK(t, e, ".plan SELECT * FROM c JOIN a ON a.x > 1 JOIN b ON b.x = a.x;",
		"Project c.y, a.x, b.x, b.y", "  NestedLoopJoin b.x = a.x", "    NestedLoopJoin a.x > 1",
		"      SeqScan a", "      SeqScan c", "    SeqScan b")
}

// More of the placement rule: an ON on its own is printed as Phase 4 prints
// a condition; an OR is parenthesized only under the combining AND; an ON
// naming no table goes to the first join wherever it is written; several
// ONs on one join keep their written order; a join no ON lands on is bare.
func TestJoinPlanOnPlacementMore(t *testing.T) {
	e := abc312(t)
	for _, c := range []struct {
		sql  string
		want []string
	}{
		{".plan SELECT * FROM a JOIN b ON a.x = b.x OR b.x IS NULL JOIN c ON TRUE;", []string{
			"Project a.x, b.x, b.y, c.y", "  NestedLoopJoin a.x = b.x OR b.x IS NULL", "    NestedLoopJoin TRUE",
			"      SeqScan a", "      SeqScan c", "    SeqScan b"}},
		{".plan SELECT * FROM a JOIN b ON a.x = b.x JOIN c ON 1 = 1;", []string{
			"Project a.x, b.x, b.y, c.y", "  NestedLoopJoin a.x = b.x", "    NestedLoopJoin 1 = 1",
			"      SeqScan a", "      SeqScan c", "    SeqScan b"}},
		{".plan SELECT * FROM c JOIN a ON a.x > 1 JOIN b ON TRUE;", []string{
			"Project c.y, a.x, b.x, b.y", "  NestedLoopJoin", "    NestedLoopJoin a.x > 1 AND TRUE",
			"      SeqScan a", "      SeqScan c", "    SeqScan b"}},
		{".plan SELECT * FROM c JOIN b ON TRUE JOIN a ON a.x > 1;", []string{
			"Project c.y, b.x, b.y, a.x", "  NestedLoopJoin", "    NestedLoopJoin TRUE AND a.x > 1",
			"      SeqScan a", "      SeqScan c", "    SeqScan b"}},
		{".plan SELECT * FROM c JOIN a ON a.x = 1 OR c.y = 2 JOIN b ON c.y = 3 OR b.x = 4;", []string{
			"Project c.y, a.x, b.x, b.y", "  NestedLoopJoin c.y = 3 OR b.x = 4", "    NestedLoopJoin a.x = 1 OR c.y = 2",
			"      SeqScan a", "      SeqScan c", "    SeqScan b"}},
		{".plan SELECT * FROM b JOIN c ON b.y = c.y OR c.y IS NULL JOIN a ON a.x = 1 OR a.x = 2;", []string{
			"Project b.x, b.y, c.y, a.x", "  NestedLoopJoin b.y = c.y OR c.y IS NULL",
			"    NestedLoopJoin a.x = 1 OR a.x = 2", "      SeqScan a", "      SeqScan c", "    SeqScan b"}},
		{".plan SELECT * FROM a JOIN b ON (b.x = 1 OR a.x = 2) AND b.y > 0 JOIN c ON c.y < 9 OR b.y = 1;", []string{
			"Project a.x, b.x, b.y, c.y", "  NestedLoopJoin (b.x = 1 OR a.x = 2) AND b.y > 0 AND (c.y < 9 OR b.y = 1)",
			"    NestedLoopJoin", "      SeqScan a", "      SeqScan c", "    SeqScan b"}},
		// A bare column is qualified by the scope name of the table that has it.
		{".plan SELECT y FROM c JOIN a ON x > 1;", []string{
			"Project c.y", "  NestedLoopJoin a.x > 1", "    SeqScan a", "    SeqScan c"}},
	} {
		planOK(t, e, c.sql, c.want...)
	}
}

// Four tables: every ON lands on the lowest join where its tables are all
// present, and the outer child of each join is the tree so far.
func TestJoinPlanFourTables(t *testing.T) {
	e := battery(t)
	exOK(t, e, "CREATE TABLE items (order_id INTEGER, sku TEXT); INSERT INTO items VALUES (1, 'p'), (1, 'q'), (3, 'r'), (9, 's'), (9, 't');")
	// items 5, users 4, orders 4, cities 3.
	planOK(t, e, ".plan SELECT u.name, c.name, o.total, i.sku FROM users u JOIN cities c ON u.city_id = c.id "+
		"JOIN orders o ON o.user_id = u.id JOIN items i ON i.order_id = o.id;",
		"Project u.name, c.name, o.total, i.sku",
		"  NestedLoopJoin u.city_id = c.id",
		"    NestedLoopJoin o.user_id = u.id AND i.order_id = o.id",
		"      NestedLoopJoin",
		"        SeqScan items i",
		"        SeqScan users u",
		"      SeqScan orders o",
		"    SeqScan cities c")
	jRows(t, e, "SELECT u.name, c.name, o.total, i.sku FROM users u JOIN cities c ON u.city_id = c.id "+
		"JOIN orders o ON o.user_id = u.id JOIN items i ON i.order_id = o.id;",
		[]string{"name", "name", "total", "sku"},
		row(S("Ada"), S("Zagreb"), I(50), S("p")), row(S("Ada"), S("Zagreb"), I(50), S("q")),
		row(S("Cy"), S("Split"), I(99), S("r")))
}

// A table repeated under scope names: each SeqScan names it with its own
// scope name, and ties keep the written order.
func TestJoinPlanSameTableTwice(t *testing.T) {
	e := battery(t)
	planOK(t, e, ".plan SELECT users.name, u.name FROM users JOIN users u ON users.id = u.id;",
		"Project users.name, u.name", "  NestedLoopJoin users.id = u.id", "    SeqScan users", "    SeqScan users u")
	planOK(t, e, ".plan SELECT b.name FROM cities b JOIN users a ON a.city_id = b.id JOIN users x ON x.id = a.id;",
		"Project b.name", "  NestedLoopJoin a.city_id = b.id", "    NestedLoopJoin x.id = a.id",
		"      SeqScan users a", "      SeqScan users x", "    SeqScan cities b")
}

// --- acceptance 5: the physical order changes nothing a SELECT returns ---

// abcDistinct holds values that differ across tables: a(x) 3 rows, b(x, y)
// 1 row, c(y) 2 rows, so the physical order is a, c, b.
func abcDistinct(t *testing.T) *engine.Engine {
	t.Helper()
	return abc(t, "(1), (4), (7)", "(5, 50)", "(40), (60)")
}

func TestJoinPhysicalOrderKeepsColumnsAndValues(t *testing.T) {
	e := abcDistinct(t)
	const from = " FROM a JOIN b ON a.x <= b.x JOIN c ON c.y >= b.y"
	planOK(t, e, ".plan SELECT *"+from+";",
		"Project a.x, b.x, b.y, c.y", "  NestedLoopJoin a.x <= b.x AND c.y >= b.y", "    NestedLoopJoin",
		"      SeqScan a", "      SeqScan c", "    SeqScan b")
	jRows(t, e, "SELECT *"+from+";", []string{"x", "x", "y", "y"},
		row(I(1), I(5), I(50), I(60)), row(I(4), I(5), I(50), I(60)))
	jRows(t, e, "SELECT c.y, a.x, b.y, b.x"+from+";", []string{"y", "x", "y", "x"},
		row(I(60), I(1), I(50), I(5)), row(I(60), I(4), I(50), I(5)))
	jRows(t, e, "SELECT b.y, c.y, c.y, a.x"+from+";", []string{"y", "y", "y", "x"},
		row(I(50), I(60), I(60), I(1)), row(I(50), I(60), I(60), I(4)))
	jRows(t, e, "SELECT a.x, c.y"+from+" WHERE a.x > 1;", []string{"x", "y"}, row(I(4), I(60)))
	jRows(t, e, "SELECT c.y"+from+" WHERE a.x <> 4 AND b.y = 50;", []string{"y"}, row(I(60)))

	r := jOK(t, e, "SELECT b.x, a.x"+from+" ORDER BY a.x DESC;")
	wantColumns(t, r.Columns, "x", "x")
	wantOrder(t, r.Rows, row(I(5), I(4)), row(I(5), I(1)))
	r = jOK(t, e, "SELECT a.x, c.y FROM a JOIN b ON TRUE JOIN c ON TRUE ORDER BY c.y, a.x DESC;")
	wantOrder(t, r.Rows, row(I(7), I(40)), row(I(4), I(40)), row(I(1), I(40)),
		row(I(7), I(60)), row(I(4), I(60)), row(I(1), I(60)))
	r = jOK(t, e, "SELECT * FROM c JOIN b ON TRUE JOIN a ON a.x < c.y ORDER BY c.y DESC, a.x;")
	wantColumns(t, r.Columns, "y", "x", "y", "x")
	wantOrder(t, r.Rows,
		row(I(60), I(5), I(50), I(1)), row(I(60), I(5), I(50), I(4)), row(I(60), I(5), I(50), I(7)),
		row(I(40), I(5), I(50), I(1)), row(I(40), I(5), I(50), I(4)), row(I(40), I(5), I(50), I(7)))
}

// The battery's three-table joins return the same rows once cities is the
// largest table, so the physical order is no longer users first.
func TestJoinPhysicalOrderBatteryAfterInsert(t *testing.T) {
	e := battery(t)
	insertOK(t, e, "INSERT INTO cities VALUES (40, 'Pula'), (50, 'Zadar'), (60, 'Osijek');", 3)
	three := [][]value.Value{
		row(S("Ada"), S("Zagreb"), I(50)), row(S("Ada"), S("Zagreb"), I(20)), row(S("Cy"), S("Split"), I(99)),
	}
	planOK(t, e, planOf(batteryLines(t, 131, 133)), "Project u.name, c.name, o.total",
		"  NestedLoopJoin o.user_id = u.id", "    NestedLoopJoin u.city_id = c.id",
		"      SeqScan cities c", "      SeqScan users u", "    SeqScan orders o")
	jRows(t, e, batteryLines(t, 131, 133), nnt, three...)
	jRows(t, e, batteryLines(t, 135, 137), nnt, three...)
	jRows(t, e, batteryLines(t, 139, 142), nnt, three[0])
	jRows(t, e, line112(t), nn, line112Rows()...)
	r := jOK(t, e, "SELECT * FROM users u JOIN cities c ON u.city_id = c.id WHERE u.age IS NOT NULL;")
	wantColumns(t, r.Columns, ucCol...)
	wantRows(t, r.Rows, cat(uAda, cZag), cat(uCy, cSpl))
}

// --- acceptance 6: every FROM/JOIN order gives the same multiset (D-11) ---

func jpPerms(n int) [][]int {
	if n == 1 {
		return [][]int{{0}}
	}
	var out [][]int
	for _, p := range jpPerms(n - 1) {
		for i := 0; i <= len(p); i++ {
			q := append(append(append([]int{}, p[:i]...), n-1), p[i:]...)
			out = append(out, q)
		}
	}
	return out
}

func TestJoinEveryWrittenOrderBattery131(t *testing.T) {
	e := battery(t)
	refs := []string{"users u", "cities c", "orders o"}
	three := [][]value.Value{
		row(S("Ada"), S("Zagreb"), I(50)), row(S("Ada"), S("Zagreb"), I(20)), row(S("Cy"), S("Split"), I(99)),
	}
	perms := jpPerms(3)
	if len(perms) != 6 {
		t.Fatalf("test bug: %d permutations", len(perms))
	}
	for _, p := range perms {
		sql := fmt.Sprintf("SELECT u.name, c.name, o.total FROM %s JOIN %s ON TRUE JOIN %s ON u.city_id = c.id AND o.user_id = u.id;",
			refs[p[0]], refs[p[1]], refs[p[2]])
		jRows(t, e, sql, nnt, three...)
	}
}

// jpData gives n deterministic rows for p(k INTEGER, s TEXT),
// q(k INTEGER, m INTEGER) or r(m INTEGER, z TEXT), and their INSERT.
func jpData(tab string, n int) ([][]value.Value, string) {
	var rows [][]value.Value
	var lits []string
	for i := 0; i < n; i++ {
		var rw []value.Value
		switch tab {
		case "p":
			rw = row(I(int64(i%3)), S(fmt.Sprintf("p%d", i)))
		case "q":
			rw = row(I(int64(i%3)), I(int64(i%2)))
		case "r":
			rw = row(I(int64(i%2)), S(fmt.Sprintf("r%d", i)))
		}
		rows = append(rows, rw)
		var ls []string
		for _, v := range rw {
			if v.Kind == value.KindText {
				ls = append(ls, sqlText(v.S))
			} else {
				ls = append(ls, fmt.Sprint(v.I))
			}
		}
		lits = append(lits, "("+strings.Join(ls, ", ")+")")
	}
	if n == 0 {
		return nil, ""
	}
	return rows, "INSERT INTO " + tab + " VALUES " + strings.Join(lits, ", ") + ";"
}

func TestJoinEveryWrittenOrderSizes(t *testing.T) {
	names := []string{"p", "q", "r"}
	sizeSets := [][3]int{{0, 2, 5}, {2, 5, 0}, {5, 0, 2}, {3, 3, 3}, {5, 2, 4}, {2, 4, 5}, {4, 5, 2}, {6, 6, 6}}
	for _, sizes := range sizeSets {
		e := engine.New()
		exOK(t, e, "CREATE TABLE p (k INTEGER, s TEXT); CREATE TABLE q (k INTEGER, m INTEGER); CREATE TABLE r (m INTEGER, z TEXT);")
		data := map[string][][]value.Value{}
		for i, n := range names {
			rows, ins := jpData(n, sizes[i])
			data[n] = rows
			if ins != "" {
				exOK(t, e, ins)
			}
			rcOK(t, e, n, sizes[i])
		}
		// The written-order model of p.k = q.k AND q.m = r.m, selecting p.s, q.k, r.z.
		want := [][]value.Value{}
		for _, pr := range data["p"] {
			for _, qr := range data["q"] {
				for _, rr := range data["r"] {
					if pr[0].I == qr[0].I && qr[1].I == rr[0].I {
						want = append(want, row(pr[1], qr[0], rr[1]))
					}
				}
			}
		}
		if sizes[0]*sizes[1]*sizes[2] > 0 && len(want) == 0 {
			t.Fatalf("test bug: sizes %v give no rows", sizes)
		}
		for _, perm := range jpPerms(3) {
			sql := fmt.Sprintf("SELECT p.s, q.k, r.z FROM %s JOIN %s ON TRUE JOIN %s ON p.k = q.k AND q.m = r.m;",
				names[perm[0]], names[perm[1]], names[perm[2]])
			t.Run(fmt.Sprint(sizes, perm), func(t *testing.T) {
				jRows(t, e, sql, []string{"s", "k", "z"}, want...)
			})
		}
	}
}

// --- acceptance 7: ORDER BY, WHERE and * over a join in `.plan` ---

func TestJoinPlanChain(t *testing.T) {
	e := battery(t)
	planOK(t, e, ".plan SELECT * FROM cities c JOIN users u ON u.city_id = c.id WHERE u.age > 1 ORDER BY u.name;",
		"Project c.id, c.name, u.id, u.name, u.age, u.city_id", "  Sort u.name ASC", "    Filter u.age > 1",
		"      NestedLoopJoin u.city_id = c.id", "        SeqScan users u", "        SeqScan cities c")
	planOK(t, e, ".plan SELECT a.name FROM users a JOIN users b ON a.id = b.id ORDER BY b.name DESC;",
		"Project a.name", "  Sort b.name DESC", "    NestedLoopJoin a.id = b.id", "      SeqScan users a", "      SeqScan users b")
	// Bare columns in the select list, WHERE and ORDER BY are qualified by
	// their own table's scope name; WHERE stays one Filter above the tree.
	planOK(t, e, ".plan SELECT total, name FROM orders o JOIN cities ON TRUE WHERE total > 1 AND cities.id = 10 "+
		"ORDER BY name DESC, o.id;",
		"Project o.total, cities.name", "  Sort cities.name DESC, o.id ASC", "    Filter o.total > 1 AND cities.id = 10",
		"      NestedLoopJoin TRUE", "        SeqScan orders o", "        SeqScan cities")
	planOK(t, e, ".plan SELECT * FROM cities JOIN orders ON TRUE ORDER BY total;",
		"Project cities.id, cities.name, orders.id, orders.user_id, orders.total", "  Sort orders.total ASC",
		"    NestedLoopJoin TRUE", "      SeqScan orders", "      SeqScan cities")
}

// --- acceptance 8: `.plan` reads and changes nothing; failing SELECTs ---

func TestJoinPlanChangesNothing(t *testing.T) {
	e := battery(t)
	before := map[string][][]value.Value{}
	for _, tb := range []string{"users", "cities", "orders"} {
		before[tb] = selectAll(t, e, tb).Rows
	}
	rs := e.Execute(planOf(batteryLines(t, 131, 133)) + "\n" + planOf(batteryLines(t, 139, 142)) + "\n" +
		batteryLines(t, 166, 167) + "\n.plan SELECT * FROM users a JOIN users b ON TRUE JOIN cities c ON TRUE;")
	if len(rs) != 4 {
		t.Fatalf("got %d results, want 4", len(rs))
	}
	for i, r := range rs {
		planShape(t, fmt.Sprint("plan ", i), r)
		if r.Err != nil || len(r.Plan) == 0 {
			t.Fatalf("plan %d: Err %v Plan %q", i, r.Err, r.Plan)
		}
	}
	rcAll(t, e, map[string]int{"users": 4, "cities": 3, "orders": 4})
	for tb, rows := range before {
		wantRows(t, selectAll(t, e, tb).Rows, rows...)
	}
	jRows(t, e, line112(t), nn, line112Rows()...)
}

func TestJoinPlanErrors(t *testing.T) {
	for _, c := range []struct {
		sel string
		msg string
		typ bool
	}{
		{strings.TrimSpace(strings.SplitN(batteryLine(t, 215), "--", 2)[0]), `bind error: column "name" is ambiguous`, false},
		{"SELECT * FROM users u JOIN cities u ON TRUE;", `bind error: table name "u" specified more than once`, false},
		{"SELECT u.name FROM users u JOIN cities c ON TRUE JOIN orders c ON TRUE;", `bind error: table name "c" specified more than once`, false},
		{"SELECT * FROM users u JOIN cities c ON u.id;", "type error: argument of ON must be BOOLEAN, not INTEGER", true},
		{"SELECT * FROM users u JOIN cities c ON u.id = c.name;", "type error: cannot compare INTEGER with TEXT", true},
		{"SELECT * FROM users u JOIN cities c ON TRUE JOIN orders o ON o.total;", "type error: argument of ON must be BOOLEAN, not INTEGER", true},
		{"SELECT * FROM users u JOIN cities c ON o.user_id = u.id JOIN orders o ON TRUE;", `bind error: unknown table or alias "o"`, false},
		{"SELECT * FROM users u JOIN cities c ON total > 1 JOIN orders o ON TRUE;", `bind error: column "total" does not exist`, false},
	} {
		for name, e := range map[string]*engine.Engine{"fixture": battery(t), "empty": jEmpty(t)} {
			s := ex(t, e, c.sel)
			if s.Err == nil || s.Err.Error() != c.msg {
				t.Fatalf("%s %q: SELECT Err %v, want %q", name, c.sel, s.Err, c.msg)
			}
			if c.typ {
				planErr[*dberr.TypeError](t, e, ".plan "+c.sel, c.msg)
			} else {
				planErr[*dberr.BindError](t, e, ".plan "+c.sel, c.msg)
			}
			if p := ex(t, e, ".plan "+c.sel); fmt.Sprintf("%T", p.Err) != fmt.Sprintf("%T", s.Err) {
				t.Fatalf("%s .plan %q: Err %T, SELECT Err %T", name, c.sel, p.Err, s.Err)
			}
		}
	}
	// A failed `.plan` leaves the engine usable and the plan of a later one intact.
	e := battery(t)
	rs := e.Execute(".plan SELECT * FROM users u JOIN cities c ON u.id; " + planOf(line112(t)))
	if len(rs) != 2 || rs[0].Err == nil {
		t.Fatalf("got %d results, first Err %v", len(rs), rs[0].Err)
	}
	samePlan(t, "second .plan", rs[1], plan112UsersFirst())
}

// --- acceptance 9: 200 seeded random joins ---

var jpTables = []rjTable{
	rjTables[0], rjTables[1], rjTables[2],
	{"t4", []string{"g", "h"}, []value.Kind{value.KindInt, value.KindText}},
}

// jpPrinter prints a random condition as `.plan` does (Phase 4
// conventions): every column qualified by its table's scope name,
// parentheses around an OR under AND and around anything but a column or
// literal under a comparison, IS or BETWEEN.
type jpPrinter struct{ scopes []rjScope }

// scopeOf is the index of the scope holding combined-row position idx.
func (p jpPrinter) scopeOf(idx int) int {
	for i, s := range p.scopes {
		if idx >= s.off && idx < s.off+len(s.tab.cols) {
			return i
		}
	}
	panic(fmt.Sprintf("test bug: position %d", idx))
}

func (p jpPrinter) col(idx int) string {
	s := p.scopes[p.scopeOf(idx)]
	return s.scope + "." + s.tab.cols[idx-s.off]
}

func (p jpPrinter) text(n *rjNode) string {
	switch n.op {
	case "col":
		return p.col(n.idx)
	case "lit":
		return n.text
	case "cmp":
		return p.operand(n.kids[0]) + " " + n.cmp + " " + p.operand(n.kids[1])
	case "is":
		return p.operand(n.kids[0]) + " IS NULL"
	case "isnot":
		return p.operand(n.kids[0]) + " IS NOT NULL"
	case "between":
		return p.operand(n.kids[0]) + " BETWEEN " + p.operand(n.kids[1]) + " AND " + p.operand(n.kids[2])
	case "and":
		return p.andOperand(n.kids[0]) + " AND " + p.andOperand(n.kids[1])
	case "or":
		return p.text(n.kids[0]) + " OR " + p.text(n.kids[1])
	}
	panic("test bug: op " + n.op)
}

func (p jpPrinter) operand(n *rjNode) string {
	if n.op == "col" || n.op == "lit" {
		return p.text(n)
	}
	return "(" + p.text(n) + ")"
}

func (p jpPrinter) andOperand(n *rjNode) string {
	if n.op == "or" {
		return "(" + p.text(n) + ")"
	}
	return p.text(n)
}

// refs adds the scope index of every column n references to set.
func (p jpPrinter) refs(n *rjNode, set map[int]bool) {
	if n.op == "col" {
		set[p.scopeOf(n.idx)] = true
	}
	for _, k := range n.kids {
		p.refs(k, set)
	}
}

func TestJoinPlanRandomJoins(t *testing.T) {
	g := &rjGen{rng: rand.New(rand.NewSource(4444))}
	stats := map[string]int{}
	for q := 0; q < 200; q++ {
		// The FROM/JOIN list: 2–4 tables, any of them possibly repeated.
		n := 2 + g.rng.Intn(3)
		stats[fmt.Sprint(n, " tables")]++
		var scopes []rjScope
		used := map[string]bool{}
		repeated := false
		off := 0
		for i := 0; i < n; i++ {
			tab := jpTables[g.rng.Intn(len(jpTables))]
			scope := []string{"p", "q", "r", "s"}[i]
			if used[tab.name] {
				repeated = true
			} else if g.rng.Intn(2) == 0 {
				scope = tab.name
			}
			used[tab.name] = true
			scopes = append(scopes, rjScope{tab, scope, off})
			off += len(tab.cols)
		}
		g.qualify = repeated
		if repeated {
			stats["repeated"]++
		}
		pr := jpPrinter{scopes}

		// Data, once per distinct table.
		e := engine.New()
		data := map[string][][]value.Value{}
		var script []string
		for _, s := range scopes {
			if _, ok := data[s.tab.name]; ok {
				continue
			}
			ddl := "CREATE TABLE " + s.tab.name + " ("
			for j, c := range s.tab.cols {
				if j > 0 {
					ddl += ", "
				}
				ddl += c + " " + s.tab.kinds[j].String()
			}
			ddl += ");"
			rows, ins := g.data(s.tab)
			data[s.tab.name] = rows
			script = append(script, ddl)
			if ins != "" {
				script = append(script, ins)
			}
		}
		setup := strings.Join(script, "\n")
		exOK(t, e, setup)

		// The query.
		var from strings.Builder
		var ons []*rjNode
		for i, s := range scopes {
			ref := s.tab.name
			if s.scope != s.tab.name {
				ref += " " + s.scope
			}
			if i == 0 {
				from.WriteString(" FROM " + ref)
				continue
			}
			on := g.cond(scopes[:i+1], g.rng.Intn(3))
			ons = append(ons, on)
			from.WriteString(" JOIN " + ref + " ON " + on.sql())
		}
		var where *rjNode
		if g.rng.Intn(3) == 0 {
			where = g.cond(scopes, g.rng.Intn(3))
		}
		var sel, projected []string
		var idx []int
		var wantCols []string
		if g.rng.Intn(3) == 0 {
			sel = []string{"*"}
			for _, s := range scopes {
				for j, c := range s.tab.cols {
					idx = append(idx, s.off+j)
					wantCols = append(wantCols, c)
				}
			}
		} else {
			for k := 1 + g.rng.Intn(4); k > 0; k-- {
				s := scopes[g.rng.Intn(len(scopes))]
				j := g.rng.Intn(len(s.tab.cols))
				sel = append(sel, g.ref(s, j))
				idx = append(idx, s.off+j)
				wantCols = append(wantCols, s.tab.cols[j])
			}
		}
		for _, p := range idx {
			projected = append(projected, pr.col(p))
		}
		sql := "SELECT " + strings.Join(sel, ", ") + from.String()
		if where != nil {
			sql += " WHERE " + where.sql()
		}
		sql += ";"

		// The expected plan: tables by row count descending, ties in
		// written order; each ON on the lowest join where all its tables
		// are present (the first join when it names none, or only the
		// outermost table).
		order := make([]int, n)
		for i := range order {
			order[i] = i
		}
		sort.SliceStable(order, func(x, y int) bool {
			return len(data[scopes[order[x]].tab.name]) > len(data[scopes[order[y]].tab.name])
		})
		pos := make([]int, n)
		for p, si := range order {
			pos[si] = p
		}
		for i := 1; i < n; i++ {
			if len(data[scopes[i].tab.name]) == len(data[scopes[i-1].tab.name]) {
				stats["tie"]++
				break
			}
		}
		for p, si := range order {
			if p != si {
				stats["reordered"]++
				break
			}
		}
		wantPlan := jpWantPlan(pr, scopes, order, pos, ons, where, projected, stats)

		pl := ex(t, e, ".plan "+sql)
		planShape(t, sql, pl)
		if pl.Err != nil || strings.Join(pl.Plan, "\n") != strings.Join(wantPlan, "\n") || len(pl.Plan) != len(wantPlan) {
			t.Fatalf("query %d: .plan %s\nsetup:\n%s\nErr %v Plan:%s\nwant:%s", q, sql, setup, pl.Err, showPlan(pl.Plan), showPlan(wantPlan))
		}

		// The model: every combination in written order, kept when every ON
		// and the WHERE are TRUE.
		want := [][]value.Value{}
		var walk func(i int, combined []value.Value)
		walk = func(i int, combined []value.Value) {
			if i == len(scopes) {
				for _, on := range ons {
					if !rjIsTrue(on.eval(combined)) {
						return
					}
				}
				if where != nil && !rjIsTrue(where.eval(combined)) {
					return
				}
				out := make([]value.Value, len(idx))
				for k, p := range idx {
					out[k] = combined[p]
				}
				want = append(want, out)
				return
			}
			for _, rw := range data[scopes[i].tab.name] {
				walk(i+1, append(append([]value.Value{}, combined...), rw...))
			}
		}
		walk(0, nil)

		r := ex(t, e, sql)
		if r.Err != nil || r.Tag != engine.TagSelect {
			t.Fatalf("query %d: %s\nsetup:\n%s\nTag %v Err %v", q, sql, setup, r.Tag, r.Err)
		}
		if r.Count != len(r.Rows) {
			t.Fatalf("query %d: %s\nCount %d, len(Rows) %d", q, sql, r.Count, len(r.Rows))
		}
		if strings.Join(r.Columns, ",") != strings.Join(wantCols, ",") || len(r.Columns) != len(wantCols) {
			t.Fatalf("query %d: %s\nColumns %q, want %q", q, sql, r.Columns, wantCols)
		}
		if !rjSameRows(r.Rows, want) {
			t.Fatalf("query %d: %s\nsetup:\n%s\ngot %d rows %s\nwant %d rows %s",
				q, sql, setup, len(r.Rows), showRows(r.Rows), len(want), showRows(want))
		}
		if len(want) > 0 {
			stats["nonempty"]++
		}
	}
	for k, min := range map[string]int{"2 tables": 40, "3 tables": 40, "4 tables": 40, "repeated": 40,
		"tie": 30, "reordered": 60, "bare join": 20, "combined": 20, "lone or": 5, "or combined": 5, "nonempty": 25} {
		if stats[k] < min {
			t.Errorf("only %d queries of kind %q, want at least %d (stats %v)", stats[k], k, min, stats)
		}
	}
}

// jpWantPlan builds the Plan lines `.plan` must give for a random join:
// Project, Filter with WHERE, then the left-deep tree over order (the
// physical order, as indexes into scopes; pos is its inverse).
func jpWantPlan(pr jpPrinter, scopes []rjScope, order, pos []int, ons []*rjNode, where *rjNode,
	projected []string, stats map[string]int) []string {
	n := len(scopes)
	byJoin := make([][]*rjNode, n) // join k has the table at physical position k as its inner child
	for _, on := range ons {
		set := map[int]bool{}
		pr.refs(on, set)
		lvl := 1
		for si := range set {
			if pos[si] > lvl {
				lvl = pos[si]
			}
		}
		byJoin[lvl] = append(byJoin[lvl], on)
	}
	plan := []string{"Project " + strings.Join(projected, ", ")}
	base := 1
	if where != nil {
		plan = append(plan, "  Filter "+pr.text(where))
		base = 2
	}
	scan := func(si int) string {
		s := scopes[si]
		if s.scope != s.tab.name {
			return "SeqScan " + s.tab.name + " " + s.scope
		}
		return "SeqScan " + s.tab.name
	}
	for k := n - 1; k >= 1; k-- {
		line := strings.Repeat("  ", base+n-1-k) + "NestedLoopJoin"
		conds := byJoin[k]
		switch {
		case len(conds) == 0:
			stats["bare join"]++
		case len(conds) == 1:
			if conds[0].op == "or" {
				stats["lone or"]++
			}
			line += " " + pr.text(conds[0])
		case len(conds) > 1:
			stats["combined"]++
			var parts []string
			for _, c := range conds {
				if c.op == "or" {
					stats["or combined"]++
				}
				parts = append(parts, pr.andOperand(c))
			}
			line += " " + strings.Join(parts, " AND ")
		}
		plan = append(plan, line)
	}
	plan = append(plan, strings.Repeat("  ", base+n-1)+scan(order[0]))
	for k := 1; k < n; k++ {
		plan = append(plan, strings.Repeat("  ", base+n-k)+scan(order[k]))
	}
	return plan
}
