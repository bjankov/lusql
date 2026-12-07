package engine_test

import (
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// --- helpers (Step 33) ---

// wantGroups requires got to be the groups in order: the first len(groups[0])
// rows are groups[0] as a multiset, the next ones groups[1], and so on. A
// group holds rows that tie on every ORDER BY key, so only the positions they
// occupy are fixed (GRAMMAR §3). Rows are never sorted (D-45).
func wantGroups(t *testing.T, got [][]value.Value, groups ...[][]value.Value) {
	t.Helper()
	n := 0
	for _, g := range groups {
		n += len(g)
	}
	if len(got) != n {
		t.Fatalf("got %d rows, want %d", len(got), n)
	}
	pos := 0
	for gi, g := range groups {
		part := got[pos : pos+len(g)]
		counts := map[string]int{}
		for _, w := range g {
			counts[rowKey(w)]++
		}
		for i, r := range part {
			k := rowKey(r)
			if counts[k] == 0 {
				t.Fatalf("row %d = %s, want one of group %d %s", pos+i, showRow(r), gi, showRows(g))
			}
			counts[k]--
		}
		pos += len(g)
	}
}

// wantOrder requires got to be exactly want, row by row.
func wantOrder(t *testing.T, got [][]value.Value, want ...[]value.Value) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d", len(got), len(want))
	}
	for i := range want {
		if rowKey(got[i]) != rowKey(want[i]) {
			t.Fatalf("row %d = %s, want %s", i, showRow(got[i]), showRow(want[i]))
		}
	}
}

func showRows(rows [][]value.Value) string {
	parts := make([]string, len(rows))
	for i, r := range rows {
		parts[i] = showRow(r)
	}
	return "{" + strings.Join(parts, " ") + "}"
}

func grp(rows ...[]value.Value) [][]value.Value { return rows }

// names turns names into one-column rows.
func names(ns ...string) [][]value.Value {
	out := make([][]value.Value, len(ns))
	for i, n := range ns {
		out[i] = row(S(n))
	}
	return out
}

// selectStarOK runs a SELECT * and also requires Count == len(Rows).
func selectStarOK(t *testing.T, e *engine.Engine, sql string) engine.Result {
	t.Helper()
	r := selectOK(t, e, sql)
	if r.Count != len(r.Rows) {
		t.Fatalf("%s: Count = %d, len(Rows) = %d", sql, r.Count, len(r.Rows))
	}
	return r
}

// --- acceptance 1: ORDER BY id / id DESC on the battery ---

func TestOrderByIDBatteryLine101(t *testing.T) {
	e := battery(t)
	r := selectStarOK(t, e, batteryLine(t, 101))
	wantColumns(t, r.Columns, "id", "name", "age", "city_id")
	wantOrder(t, r.Rows, uAda, uBen, uCy, uZoe)
	if r.Count != 4 {
		t.Fatalf("Count = %d, want 4", r.Count)
	}
}

func TestOrderByIDDesc(t *testing.T) {
	e := battery(t)
	r := selectStarOK(t, e, "SELECT * FROM users ORDER BY id DESC;")
	wantColumns(t, r.Columns, "id", "name", "age", "city_id")
	wantOrder(t, r.Rows, uZoe, uCy, uBen, uAda)
}

func TestOrderByExplicitAscAndCase(t *testing.T) {
	e := battery(t)
	r := selectStarOK(t, e, "select * from USERS order by ID asc;")
	wantOrder(t, r.Rows, uAda, uBen, uCy, uZoe)
	r = selectStarOK(t, e, "select * from users ORDER BY Id Desc;")
	wantOrder(t, r.Rows, uZoe, uCy, uBen, uAda)
}

// Other tables, whose insert order differs from key order.
func TestOrderByOtherTables(t *testing.T) {
	e := battery(t)
	r := selectStarOK(t, e, "SELECT * FROM orders ORDER BY total;")
	wantOrder(t, r.Rows,
		row(I(4), I(1000), I(5)), row(I(2), I(1), I(20)), row(I(1), I(1), I(50)), row(I(3), I(3), I(99)))
	r = selectStarOK(t, e, "SELECT * FROM cities ORDER BY name;")
	wantOrder(t, r.Rows, row(I(30), S("Rijeka")), row(I(20), S("Split")), row(I(10), S("Zagreb")))
	r = selectStarOK(t, e, "SELECT * FROM cities ORDER BY name DESC;")
	wantOrder(t, r.Rows, row(I(10), S("Zagreb")), row(I(20), S("Split")), row(I(30), S("Rijeka")))
}

// Sorting doesn't change the table, and the same ORDER BY gives the same
// result again (the operator is re-run from scratch).
func TestOrderByRepeatable(t *testing.T) {
	e := battery(t)
	for i := 0; i < 3; i++ {
		r := selectStarOK(t, e, "SELECT * FROM users ORDER BY id DESC;")
		wantOrder(t, r.Rows, uZoe, uCy, uBen, uAda)
		r = selectStarOK(t, e, "SELECT * FROM users ORDER BY id;")
		wantOrder(t, r.Rows, uAda, uBen, uCy, uZoe)
	}
	r := selectAll(t, e, "users")
	wantRows(t, r.Rows, usersRows()...)

	// Several SELECTs in one script, then rows inserted after a sort.
	rs := exOK(t, e, "SELECT * FROM users ORDER BY id DESC; SELECT * FROM users ORDER BY id;")
	if len(rs) != 2 {
		t.Fatalf("got %d results, want 2", len(rs))
	}
	wantOrder(t, rs[0].Rows, uZoe, uCy, uBen, uAda)
	wantOrder(t, rs[1].Rows, uAda, uBen, uCy, uZoe)
	insertOK(t, e, "INSERT INTO users VALUES (0, 'Al', 1, NULL), (500, 'Mo', 2, 1);", 2)
	r = selectStarOK(t, e, "SELECT * FROM users ORDER BY id;")
	wantOrder(t, r.Rows,
		row(I(0), S("Al"), I(1), N), uAda, uBen, uCy, row(I(500), S("Mo"), I(2), I(1)), uZoe)
}

// --- acceptance 2: value order per type ---

func TestOrderByIntegerExtremes(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (x INTEGER, tag TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 'one'), (9223372036854775807, 'max'), (-1, 'minus'), "+
		"(-9223372036854775808, 'min'), (0, 'zero');", 5)
	asc := []string{"min", "minus", "zero", "one", "max"}
	ascX := []int64{math.MinInt64, -1, 0, 1, math.MaxInt64}

	r := selectOK(t, e, "SELECT x FROM t ORDER BY x;")
	wantColumns(t, r.Columns, "x")
	var want [][]value.Value
	for _, x := range ascX {
		want = append(want, row(I(x)))
	}
	wantOrder(t, r.Rows, want...)

	r = selectOK(t, e, "SELECT tag FROM t ORDER BY x;")
	wantOrder(t, r.Rows, names(asc...)...)

	r = selectOK(t, e, "SELECT tag FROM t ORDER BY x DESC;")
	wantOrder(t, r.Rows, names("max", "one", "zero", "minus", "min")...)
}

// Another shuffle, so a sort that only works for one input order fails.
func TestOrderByIntegerOtherShuffle(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (x INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (9223372036854775807), (0), (-9223372036854775808), (1), (-1);", 5)
	r := selectOK(t, e, "SELECT x FROM t ORDER BY x;")
	wantOrder(t, r.Rows,
		row(I(math.MinInt64)), row(I(-1)), row(I(0)), row(I(1)), row(I(math.MaxInt64)))
	r = selectOK(t, e, "SELECT x FROM t ORDER BY x DESC;")
	wantOrder(t, r.Rows,
		row(I(math.MaxInt64)), row(I(1)), row(I(0)), row(I(-1)), row(I(math.MinInt64)))
}

func TestOrderByText(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (s TEXT, n INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES ('ab', 4), ('é', 5), ('', 1), ('a', 3), ('B', 2);", 5)
	r := selectOK(t, e, "SELECT s FROM t ORDER BY s;")
	wantOrder(t, r.Rows, names("", "B", "a", "ab", "é")...)
	r = selectOK(t, e, "SELECT n FROM t ORDER BY s;")
	wantOrder(t, r.Rows, row(I(1)), row(I(2)), row(I(3)), row(I(4)), row(I(5)))
	r = selectOK(t, e, "SELECT s FROM t ORDER BY s DESC;")
	wantOrder(t, r.Rows, names("é", "ab", "a", "B", "")...)
}

func TestOrderByBoolean(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (b BOOLEAN, n INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (TRUE, 1), (FALSE, 2);", 2)
	r := selectOK(t, e, "SELECT b FROM t ORDER BY b;")
	wantOrder(t, r.Rows, row(B(false)), row(B(true)))
	r = selectOK(t, e, "SELECT n FROM t ORDER BY b DESC;")
	wantOrder(t, r.Rows, row(I(1)), row(I(2)))

	// With duplicates and a NULL: the falses, the trues, then NULL.
	insertOK(t, e, "INSERT INTO t VALUES (NULL, 3), (TRUE, 4), (FALSE, 5);", 3)
	r = selectOK(t, e, "SELECT n FROM t ORDER BY b;")
	wantGroups(t, r.Rows, grp(row(I(2)), row(I(5))), grp(row(I(1)), row(I(4))), grp(row(I(3))))
	r = selectOK(t, e, "SELECT n FROM t ORDER BY b DESC;")
	wantGroups(t, r.Rows, grp(row(I(3))), grp(row(I(1)), row(I(4))), grp(row(I(2)), row(I(5))))
}

// --- acceptance 3: NULL keys ---

func TestOrderByNullsLastAsc(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT name FROM users ORDER BY age;")
	wantColumns(t, r.Columns, "name")
	wantGroups(t, r.Rows, names("Ada", "Zoe"), names("Cy"), names("Ben"))
	r = selectOK(t, e, "SELECT name FROM users ORDER BY age ASC;")
	wantGroups(t, r.Rows, names("Ada", "Zoe"), names("Cy"), names("Ben"))
}

func TestOrderByNullsFirstDesc(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT name FROM users ORDER BY age DESC;")
	wantColumns(t, r.Columns, "name")
	wantGroups(t, r.Rows, names("Ben"), names("Cy"), names("Ada", "Zoe"))
}

// Several NULLs, in the middle of the insert order, on TEXT and INTEGER keys.
func TestOrderByManyNulls(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, k INTEGER, s TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 5, NULL), (2, NULL, 'b'), (3, -5, ''), (4, NULL, NULL), (5, 0, 'a');", 5)
	r := selectOK(t, e, "SELECT id FROM t ORDER BY k;")
	wantGroups(t, r.Rows, grp(row(I(3))), grp(row(I(5))), grp(row(I(1))), grp(row(I(2)), row(I(4))))
	r = selectOK(t, e, "SELECT id FROM t ORDER BY k DESC;")
	wantGroups(t, r.Rows, grp(row(I(2)), row(I(4))), grp(row(I(1))), grp(row(I(5))), grp(row(I(3))))
	// '' is a value, not NULL: it sorts first in ASC.
	r = selectOK(t, e, "SELECT id FROM t ORDER BY s;")
	wantGroups(t, r.Rows, grp(row(I(3))), grp(row(I(5))), grp(row(I(2))), grp(row(I(1)), row(I(4))))
	r = selectOK(t, e, "SELECT id FROM t ORDER BY s DESC;")
	wantGroups(t, r.Rows, grp(row(I(1)), row(I(4))), grp(row(I(2))), grp(row(I(5))), grp(row(I(3))))
}

// Every key NULL: all rows tie.
func TestOrderByAllNull(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, k TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (1, NULL), (2, NULL), (3, NULL);", 3)
	for _, q := range []string{"SELECT * FROM t ORDER BY k;", "SELECT * FROM t ORDER BY k DESC;"} {
		r := selectStarOK(t, e, q)
		wantGroups(t, r.Rows, grp(row(I(1), N), row(I(2), N), row(I(3), N)))
	}
	r := selectStarOK(t, e, "SELECT * FROM t ORDER BY k, id DESC;")
	wantOrder(t, r.Rows, row(I(3), N), row(I(2), N), row(I(1), N))
}

// --- acceptance 4: several keys ---

func TestOrderByTwoKeysBattery(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT name FROM users ORDER BY age, name DESC;")
	wantOrder(t, r.Rows, names("Zoe", "Ada", "Cy", "Ben")...)
	r = selectOK(t, e, "SELECT name FROM users ORDER BY age, name;")
	wantOrder(t, r.Rows, names("Ada", "Zoe", "Cy", "Ben")...)
	r = selectOK(t, e, "SELECT name FROM users ORDER BY age DESC, name;")
	wantOrder(t, r.Rows, names("Ben", "Cy", "Ada", "Zoe")...)
	r = selectOK(t, e, "SELECT name FROM users ORDER BY age DESC, name DESC;")
	wantOrder(t, r.Rows, names("Ben", "Cy", "Zoe", "Ada")...)
}

// The first key decides; the second only breaks its ties, even where the
// second key alone would give another order.
func TestOrderByLaterKeyOnlyBreaksTies(t *testing.T) {
	e := battery(t)
	// city_id: Ada 10, Ben 10, Cy 20, Zoe NULL; id breaks the 10s.
	r := selectOK(t, e, "SELECT name FROM users ORDER BY city_id, id DESC;")
	wantOrder(t, r.Rows, names("Ben", "Ada", "Cy", "Zoe")...)
	r = selectOK(t, e, "SELECT name FROM users ORDER BY city_id DESC, name DESC;")
	wantOrder(t, r.Rows, names("Zoe", "Cy", "Ben", "Ada")...)
	// The ids are unique, so a second key changes nothing.
	r = selectOK(t, e, "SELECT name FROM users ORDER BY id DESC, age;")
	wantOrder(t, r.Rows, names("Zoe", "Cy", "Ben", "Ada")...)
}

func TestOrderByThreeKeys(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, a INTEGER, b TEXT, c INTEGER);")
	// Insert order is chosen so that sorting by c alone, by the keys in
	// reverse priority, or by fewer keys gives another order.
	insertOK(t, e, "INSERT INTO t VALUES "+
		"(1, 2, 'x', 1), (2, 1, 'y', 3), (3, 1, 'x', 9), (4, 1, 'y', 1), "+
		"(5, 1, 'y', 2), (6, 2, 'x', 0), (7, 1, 'x', 5), (8, 1, NULL, 4), (9, 1, 'y', NULL);", 9)
	ids := func(xs ...int64) [][]value.Value {
		var out [][]value.Value
		for _, x := range xs {
			out = append(out, row(I(x)))
		}
		return out
	}
	// a=1: b 'x' (c 5, 9), 'y' (c 1, 2, 3, NULL), NULL (c 4); a=2: 'x' (c 0, 1).
	r := selectOK(t, e, "SELECT id FROM t ORDER BY a, b, c;")
	wantOrder(t, r.Rows, ids(7, 3, 4, 5, 2, 9, 8, 6, 1)...)
	r = selectOK(t, e, "SELECT id FROM t ORDER BY a, b, c DESC;")
	wantOrder(t, r.Rows, ids(3, 7, 9, 2, 5, 4, 8, 1, 6)...)
	r = selectOK(t, e, "SELECT id FROM t ORDER BY a DESC, b DESC, c;")
	wantOrder(t, r.Rows, ids(6, 1, 8, 4, 5, 2, 9, 7, 3)...)
	r = selectOK(t, e, "SELECT id FROM t ORDER BY b, a DESC, c;")
	wantOrder(t, r.Rows, ids(6, 1, 7, 3, 4, 5, 2, 9, 8)...)
}

// --- acceptance 5: ORDER BY a column outside the select list ---

func TestOrderByColumnNotSelected(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT name FROM users ORDER BY id;")
	wantColumns(t, r.Columns, "name")
	wantOrder(t, r.Rows, names("Ada", "Ben", "Cy", "Zoe")...)

	r = selectOK(t, e, "SELECT age, name FROM users ORDER BY name DESC;")
	wantColumns(t, r.Columns, "age", "name")
	wantOrder(t, r.Rows, row(I(30), S("Zoe")), row(I(40), S("Cy")), row(N, S("Ben")), row(I(30), S("Ada")))

	r = selectOK(t, e, "SELECT city_id, city_id FROM users ORDER BY id DESC;")
	wantColumns(t, r.Columns, "city_id", "city_id")
	wantOrder(t, r.Rows, row(N, N), row(I(20), I(20)), row(I(10), I(10)), row(I(10), I(10)))

	r = selectOK(t, e, "SELECT id, name FROM users ORDER BY age DESC, id;")
	wantColumns(t, r.Columns, "id", "name")
	wantOrder(t, r.Rows, row(I(2), S("Ben")), row(I(3), S("Cy")), row(I(1), S("Ada")), row(I(1000), S("Zoe")))
}

// The key is the table's column, not a select-list position: with the select
// list in another order, ORDER BY name still sorts by name.
func TestOrderByKeyIsTableColumn(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 3), (2, 2), (3, 1);", 3)
	r := selectOK(t, e, "SELECT b, a FROM t ORDER BY a;")
	wantColumns(t, r.Columns, "b", "a")
	wantOrder(t, r.Rows, row(I(3), I(1)), row(I(2), I(2)), row(I(1), I(3)))
	r = selectOK(t, e, "SELECT b FROM t ORDER BY a DESC;")
	wantOrder(t, r.Rows, row(I(1)), row(I(2)), row(I(3)))
	r = selectOK(t, e, "SELECT a FROM t ORDER BY b;")
	wantOrder(t, r.Rows, row(I(3)), row(I(2)), row(I(1)))
}

// --- acceptance 6: qualified keys and bind errors ---

func TestOrderByQualified(t *testing.T) {
	e := battery(t)
	r := selectStarOK(t, e, "SELECT * FROM users u ORDER BY u.age;")
	wantColumns(t, r.Columns, "id", "name", "age", "city_id")
	wantGroups(t, r.Rows, grp(uAda, uZoe), grp(uCy), grp(uBen))

	r = selectStarOK(t, e, "SELECT * FROM users U ORDER BY u.AGE DESC, U.id;")
	wantOrder(t, r.Rows, uBen, uCy, uAda, uZoe)

	r = selectStarOK(t, e, "SELECT * FROM users ORDER BY users.id DESC;")
	wantOrder(t, r.Rows, uZoe, uCy, uBen, uAda)

	r = selectStarOK(t, e, "SELECT * FROM Users ORDER BY USERS.age, id DESC;")
	wantOrder(t, r.Rows, uZoe, uAda, uCy, uBen)

	r = selectOK(t, e, "SELECT u.name FROM users u ORDER BY name;")
	wantOrder(t, r.Rows, names("Ada", "Ben", "Cy", "Zoe")...)

	// Alias equal to the table's name.
	r = selectStarOK(t, e, "SELECT * FROM users users ORDER BY users.id DESC;")
	wantOrder(t, r.Rows, uZoe, uCy, uBen, uAda)
}

func TestOrderByTableNameAfterAlias(t *testing.T) {
	e := battery(t)
	selectErr[*dberr.BindError](t, e, "SELECT * FROM users u ORDER BY users.age;",
		`bind error: unknown table or alias "users"`)
	selectErr[*dberr.BindError](t, e, "SELECT name FROM users u ORDER BY USERS.age;",
		`bind error: unknown table or alias "users"`)
	selectErr[*dberr.BindError](t, e, "SELECT * FROM users ORDER BY x.age;",
		`bind error: unknown table or alias "x"`)
	// A qualifier naming another existing table is still unknown here.
	selectErr[*dberr.BindError](t, e, "SELECT * FROM users ORDER BY cities.name;",
		`bind error: unknown table or alias "cities"`)
}

func TestOrderByUnknownColumn(t *testing.T) {
	e := battery(t)
	selectErr[*dberr.BindError](t, e, "SELECT * FROM users ORDER BY nope;",
		`bind error: column "nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT name FROM users ORDER BY NOPE DESC;",
		`bind error: column "nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT * FROM users u ORDER BY U.Nope;",
		`bind error: column "u.nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT * FROM users ORDER BY users.nope;",
		`bind error: column "users.nope" does not exist`)
	// A column of another table.
	selectErr[*dberr.BindError](t, e, "SELECT * FROM cities ORDER BY age;",
		`bind error: column "age" does not exist`)
	// The error comes after valid keys too.
	selectErr[*dberr.BindError](t, e, "SELECT * FROM users ORDER BY id, age DESC, nope;",
		`bind error: column "nope" does not exist`)
}

// ORDER BY binds after the select list, and like it, left to right.
func TestOrderByBindOrder(t *testing.T) {
	e := battery(t)
	// Both wrong: the select list's error.
	selectErr[*dberr.BindError](t, e, "SELECT bad FROM users ORDER BY nope;",
		`bind error: column "bad" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT bad FROM users ORDER BY x.nope;",
		`bind error: column "bad" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT x.a FROM users ORDER BY nope;",
		`bind error: unknown table or alias "x"`)
	selectErr[*dberr.BindError](t, e, "SELECT name, users.id FROM users u ORDER BY nope;",
		`bind error: unknown table or alias "users"`)
	// Select list fine, several keys wrong: the leftmost key.
	selectErr[*dberr.BindError](t, e, "SELECT name FROM users ORDER BY x.a, nope;",
		`bind error: unknown table or alias "x"`)
	selectErr[*dberr.BindError](t, e, "SELECT name FROM users ORDER BY nope, x.a;",
		`bind error: column "nope" does not exist`)
	// FROM first, as in Step 32.
	selectErr[*dberr.BindError](t, e, "SELECT * FROM nope ORDER BY nope;",
		`bind error: table "nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT bad FROM nope ORDER BY x.a;",
		`bind error: table "nope" does not exist`)
}

// Binding is checked even when there are no rows to sort.
func TestOrderByBindOnEmptyTable(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER);")
	selectErr[*dberr.BindError](t, e, "SELECT * FROM t ORDER BY b;", `bind error: column "b" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT a FROM t x ORDER BY t.a;", `bind error: unknown table or alias "t"`)
}

// A column added by ALTER binds only after the ALTER (D-13).
func TestOrderByRebindsAfterAlter(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1);", 1)
	selectErr[*dberr.BindError](t, e, "SELECT a FROM t ORDER BY c;", `bind error: column "c" does not exist`)
	exOK(t, e, "ALTER TABLE t ADD COLUMN c INTEGER;")
	r := selectOK(t, e, "SELECT a FROM t ORDER BY c;")
	wantOrder(t, r.Rows, row(I(1)))
}

// --- acceptance 7: spilled TEXT and ALTERed columns ---

func TestOrderBySpilledTextFullValue(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT);")
	prefix := pattern(256, 3)
	// All share their first 256 bytes; they differ at byte 256, 257, 300
	// and 5000, and one is exactly the 256-byte prefix (not spilled).
	vals := []struct {
		id int64
		s  string
	}{
		{1, prefix + "z" + pattern(400, 1)},        // greatest at byte 256
		{2, prefix + "b" + "z" + pattern(100, 2)},  // ties 'b' at 256, greater at 257
		{3, prefix + "b" + "a" + pattern(3000, 4)}, // ties 'b' at 256, less at 257
		{4, prefix}, // a prefix of all others: least
		{5, prefix + "m" + strings.Repeat("q", 5000) + "b"},      // ties with 6 until byte 5257
		{6, prefix + "m" + strings.Repeat("q", 5000) + "a"},      // less than 5
		{7, prefix + "m" + strings.Repeat("q", 5000)},            // prefix of 5 and 6
		{8, prefix + "c" + pattern(43, 0) + "x" + pattern(9, 1)}, // between 2 and 5
	}
	var lits []string
	for _, v := range vals {
		lits = append(lits, fmt.Sprintf("(%d, %s)", v.id, sqlText(v.s)))
	}
	insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(lits, ", ")+";", len(vals))
	asc := []int64{4, 3, 2, 8, 7, 6, 5, 1}

	r := selectOK(t, e, "SELECT id FROM t ORDER BY s;")
	var want [][]value.Value
	for _, id := range asc {
		want = append(want, row(I(id)))
	}
	wantOrder(t, r.Rows, want...)

	r = selectOK(t, e, "SELECT id FROM t ORDER BY s DESC;")
	var rev [][]value.Value
	for i := len(asc) - 1; i >= 0; i-- {
		rev = append(rev, row(I(asc[i])))
	}
	wantOrder(t, r.Rows, rev...)

	// The sorted values come back whole.
	byID := map[int64]string{}
	for _, v := range vals {
		byID[v.id] = v.s
	}
	r = selectStarOK(t, e, "SELECT * FROM t ORDER BY s;")
	var full [][]value.Value
	for _, id := range asc {
		full = append(full, row(I(id), S(byID[id])))
	}
	wantOrder(t, r.Rows, full...)
}

// Two large values that differ only near the end, inserted greater first.
func TestOrderBySpilledTextTwoValues(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (s TEXT, id INTEGER);")
	common := pattern(20000, 5)
	hi, lo := common+"b", common+"a"
	insertOK(t, e, "INSERT INTO t VALUES ("+sqlText(hi)+", 1);", 1)
	insertOK(t, e, "INSERT INTO t VALUES ("+sqlText(lo)+", 2);", 1)
	r := selectOK(t, e, "SELECT id FROM t ORDER BY s;")
	wantOrder(t, r.Rows, row(I(2)), row(I(1)))
	r = selectOK(t, e, "SELECT id FROM t ORDER BY s DESC;")
	wantOrder(t, r.Rows, row(I(1)), row(I(2)))
	// Equal spilled values tie, so id decides.
	insertOK(t, e, "INSERT INTO t VALUES ("+sqlText(lo)+", 0);", 1)
	r = selectOK(t, e, "SELECT id FROM t ORDER BY s, id DESC;")
	wantOrder(t, r.Rows, row(I(2)), row(I(0)), row(I(1)))
}

func TestOrderByAlteredColumn(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1), (2), (3);", 3)
	exOK(t, e, "ALTER TABLE t ADD COLUMN c INTEGER;")
	insertOK(t, e, "INSERT INTO t VALUES (4, 20), (5, 10), (6, NULL), (7, 30);", 4)
	nulls := grp(row(I(1)), row(I(2)), row(I(3)), row(I(6)))

	r := selectOK(t, e, "SELECT id FROM t ORDER BY c;")
	wantGroups(t, r.Rows, grp(row(I(5))), grp(row(I(4))), grp(row(I(7))), nulls)
	r = selectOK(t, e, "SELECT id FROM t ORDER BY c DESC;")
	wantGroups(t, r.Rows, nulls, grp(row(I(7))), grp(row(I(4))), grp(row(I(5))))

	// Old rows read as NULL in the projection too, and id breaks the ties.
	r = selectStarOK(t, e, "SELECT * FROM t ORDER BY c DESC, id;")
	wantColumns(t, r.Columns, "id", "c")
	wantOrder(t, r.Rows, row(I(1), N), row(I(2), N), row(I(3), N), row(I(6), N),
		row(I(7), I(30)), row(I(4), I(20)), row(I(5), I(10)))
}

// A BOOLEAN column added by ALTER: old rows NULL among FALSE and TRUE.
func TestOrderByAlteredBooleanColumn(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1);", 1)
	exOK(t, e, "ALTER TABLE t ADD COLUMN b BOOLEAN;")
	insertOK(t, e, "INSERT INTO t VALUES (2, TRUE), (3, FALSE);", 2)
	r := selectOK(t, e, "SELECT id FROM t ORDER BY b;")
	wantOrder(t, r.Rows, row(I(3)), row(I(2)), row(I(1)))
	r = selectOK(t, e, "SELECT id FROM t ORDER BY b DESC;")
	wantOrder(t, r.Rows, row(I(1)), row(I(2)), row(I(3)))
}

// --- acceptance 8: repeated key, empty and one-row tables ---

func TestOrderBySameColumnTwice(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, id INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (2, 1), (NULL, 2), (1, 3), (3, 4), (1, 5), (2, 6);", 6)
	r := selectOK(t, e, "SELECT id FROM t ORDER BY a, a DESC;")
	wantGroups(t, r.Rows, grp(row(I(3)), row(I(5))), grp(row(I(1)), row(I(6))), grp(row(I(4))), grp(row(I(2))))
	r = selectOK(t, e, "SELECT a FROM t ORDER BY a, a DESC;")
	wantOrder(t, r.Rows, row(I(1)), row(I(1)), row(I(2)), row(I(2)), row(I(3)), row(N))
	r = selectOK(t, e, "SELECT a FROM t ORDER BY a DESC, a;")
	wantOrder(t, r.Rows, row(N), row(I(3)), row(I(2)), row(I(2)), row(I(1)), row(I(1)))
	// Bare and qualified spellings of the same column.
	r = selectOK(t, e, "SELECT a FROM t ORDER BY a, t.a DESC;")
	wantOrder(t, r.Rows, row(I(1)), row(I(1)), row(I(2)), row(I(2)), row(I(3)), row(N))
	// The repeated key doesn't stop a third key from breaking ties.
	r = selectOK(t, e, "SELECT id FROM t ORDER BY a, a DESC, id DESC;")
	wantOrder(t, r.Rows, row(I(5)), row(I(3)), row(I(6)), row(I(1)), row(I(4)), row(I(2)))
}

func TestOrderByEmptyTable(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	r := selectStarOK(t, e, "SELECT * FROM t ORDER BY a;")
	wantColumns(t, r.Columns, "a", "b")
	if len(r.Rows) != 0 || r.Count != 0 {
		t.Fatalf("Rows = %v, Count = %d, want none", r.Rows, r.Count)
	}
	r = selectOK(t, e, "SELECT b FROM t ORDER BY a DESC, b;")
	wantColumns(t, r.Columns, "b")
	if len(r.Rows) != 0 {
		t.Fatalf("Rows = %v, want none", r.Rows)
	}
}

func TestOrderByOneRow(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (7, 'x');", 1)
	for _, q := range []string{
		"SELECT * FROM t ORDER BY a;",
		"SELECT * FROM t ORDER BY a DESC;",
		"SELECT * FROM t ORDER BY b, a DESC;",
	} {
		r := selectStarOK(t, e, q)
		wantColumns(t, r.Columns, "a", "b")
		wantOrder(t, r.Rows, row(I(7), S("x")))
		if r.Count != 1 {
			t.Fatalf("%s: Count = %d, want 1", q, r.Count)
		}
	}
	r := selectOK(t, e, "SELECT b FROM t ORDER BY a;")
	wantOrder(t, r.Rows, row(S("x")))

	// A one-row table whose key is NULL.
	exOK(t, e, "CREATE TABLE n (a INTEGER, b TEXT);")
	insertOK(t, e, "INSERT INTO n VALUES (NULL, 'y');", 1)
	r = selectStarOK(t, e, "SELECT * FROM n ORDER BY a DESC;")
	wantOrder(t, r.Rows, row(N, S("y")))
}

// --- acceptance 9: 1000 rows over several pages ---

type kRow struct {
	id  int64
	k   value.Value
	pad string
}

// lessKID is ascending (k, id) with NULL k last, written out from the spec
// rather than through value.Compare.
func lessKID(a, b kRow) bool {
	an, bn := a.k.Kind == value.KindNull, b.k.Kind == value.KindNull
	switch {
	case an != bn:
		return bn
	case !an && a.k.I != b.k.I:
		return a.k.I < b.k.I
	}
	return a.id < b.id
}

func TestOrderByThousandRows(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, k INTEGER, pad TEXT);")
	rng := rand.New(rand.NewSource(33))
	const total = 1000
	rows := make([]kRow, total)
	for i := range rows {
		var k value.Value
		if i%9 == 0 {
			k = N
		} else {
			// Few distinct keys, so most keys are duplicated, and some
			// negative and large ones.
			k = I(int64(rng.Intn(40)-20) * 1000003)
		}
		rows[i] = kRow{id: int64(i*7 + 3), k: k, pad: pattern(60+rng.Intn(120), i)}
	}
	rng.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	for start := 0; start < total; start += 100 {
		var lits []string
		for _, r := range rows[start : start+100] {
			k := "NULL"
			if r.k.Kind == value.KindInt {
				k = fmt.Sprint(r.k.I)
			}
			lits = append(lits, fmt.Sprintf("(%d, %s, %s)", r.id, k, sqlText(r.pad)))
		}
		insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(lits, ", ")+";", 100)
	}

	// Expected order by insertion sort over the model: no library sort, and
	// nothing sorts the engine's output (D-45).
	sorted := append([]kRow(nil), rows...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && lessKID(sorted[j], sorted[j-1]); j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	var want, wantRev, wantProj [][]value.Value
	for _, r := range sorted {
		want = append(want, row(I(r.id), r.k, S(r.pad)))
		wantProj = append(wantProj, row(I(r.id)))
	}
	for i := len(want) - 1; i >= 0; i-- {
		wantRev = append(wantRev, want[i])
	}

	r := selectStarOK(t, e, "SELECT * FROM t ORDER BY k, id;")
	if r.Count != total {
		t.Fatalf("Count = %d, want %d", r.Count, total)
	}
	wantColumns(t, r.Columns, "id", "k", "pad")
	wantOrder(t, r.Rows, want...)
	// The NULL keys are the last ones.
	nulls := 0
	for _, x := range r.Rows {
		if x[1].Kind == value.KindNull {
			nulls++
		}
	}
	for _, x := range r.Rows[total-nulls:] {
		if x[1].Kind != value.KindNull {
			t.Fatalf("non-NULL key %s among the last %d rows", showRow(x), nulls)
		}
	}

	r = selectStarOK(t, e, "SELECT * FROM t ORDER BY k DESC, id DESC;")
	if r.Count != total {
		t.Fatalf("Count = %d, want %d", r.Count, total)
	}
	wantOrder(t, r.Rows, wantRev...)

	r = selectOK(t, e, "SELECT id FROM t ORDER BY k, id;")
	wantOrder(t, r.Rows, wantProj...)
}
