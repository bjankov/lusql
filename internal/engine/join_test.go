package engine_test

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// --- helpers (Step 41) ---

// jOK runs one SELECT and requires Tag TagSelect, Err nil, Count == len(Rows)
// and every row as wide as Columns.
func jOK(t *testing.T, e *engine.Engine, sql string) engine.Result {
	t.Helper()
	r := selectOK(t, e, sql)
	if r.Count != len(r.Rows) {
		t.Fatalf("%.120q: Count = %d, len(Rows) = %d", sql, r.Count, len(r.Rows))
	}
	for i, rw := range r.Rows {
		if len(rw) != len(r.Columns) {
			t.Fatalf("%.120q: row %d has %d values, Columns %q", sql, i, len(rw), r.Columns)
		}
	}
	return r
}

// jRows runs one SELECT and requires Columns cols and the rows want as a
// multiset (D-45: never sorted).
func jRows(t *testing.T, e *engine.Engine, sql string, cols []string, want ...[]value.Value) {
	t.Helper()
	r := jOK(t, e, sql)
	wantColumns(t, r.Columns, cols...)
	if len(r.Rows) != len(want) {
		t.Fatalf("%.160q: got %d rows %s, want %d %s", sql, len(r.Rows), jShow(r.Rows), len(want), jShow(want))
	}
	wantRows(t, r.Rows, want...)
}

// jShow prints up to 20 rows.
func jShow(rows [][]value.Value) string {
	if len(rows) > 20 {
		return showRows(rows[:20]) + "…"
	}
	return showRows(rows)
}

// jEmpty returns an engine with the battery's tables (lines 39–41) and no rows.
func jEmpty(t *testing.T) *engine.Engine {
	t.Helper()
	e := engine.New()
	exOK(t, e, batteryLines(t, 39, 41))
	return e
}

// jErrBoth requires the same Err (kind E, Error() msg, Rows len 0, Count 0)
// on the battery fixture and on its empty tables.
func jErrBoth[E error](t *testing.T, sql, msg string) {
	t.Helper()
	tcErr[E](t, battery(t), sql, msg)
	tcErr[E](t, jEmpty(t), sql, msg)
}

// cat concatenates rows into one combined row.
func cat(parts ...[]value.Value) []value.Value {
	var out []value.Value
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

var (
	cZag = []value.Value{I(10), S("Zagreb")}
	cSpl = []value.Value{I(20), S("Split")}
	oA50 = []value.Value{I(1), I(1), I(50)}
	oA20 = []value.Value{I(2), I(1), I(20)}
	oC99 = []value.Value{I(3), I(3), I(99)}

	nn    = []string{"name", "name"}
	nnt   = []string{"name", "name", "total"}
	ucCol = []string{"id", "name", "age", "city_id", "id", "name"}
)

func pairs(ps ...[2]string) [][]value.Value {
	out := make([][]value.Value, len(ps))
	for i, p := range ps {
		out[i] = row(S(p[0]), S(p[1]))
	}
	return out
}

// line112Rows are battery line 112's rows.
func line112Rows() [][]value.Value {
	return pairs([2]string{"Ada", "Zagreb"}, [2]string{"Ben", "Zagreb"}, [2]string{"Cy", "Split"})
}

// --- acceptance 1: battery lines 112–142 ---

func TestJoinBatteryLines112To142(t *testing.T) {
	e := battery(t)
	three := [][]value.Value{
		row(S("Ada"), S("Zagreb"), I(50)), row(S("Ada"), S("Zagreb"), I(20)), row(S("Cy"), S("Split"), I(99)),
	}
	for _, c := range []struct {
		from, to int
		cols     []string
		want     [][]value.Value
	}{
		{112, 113, nn, line112Rows()},
		{115, 117, nn, pairs([2]string{"Ada", "Zagreb"}, [2]string{"Cy", "Split"})},
		{119, 120, nn, line112Rows()},
		{122, 124, nn, nil},
		{126, 126, []string{"name"}, names("Cy")},
		{131, 133, nnt, three},
		{135, 137, nnt, three},
		{139, 142, nnt, grp(row(S("Ada"), S("Zagreb"), I(50)))},
	} {
		sql := batteryLines(t, c.from, c.to)
		if !strings.Contains(sql, "JOIN") {
			t.Fatalf("battery lines %d–%d are %q", c.from, c.to, sql)
		}
		t.Run(fmt.Sprint(c.from), func(t *testing.T) {
			jRows(t, e, sql, c.cols, c.want...)
		})
	}
}

// --- acceptance 2: SELECT * ---

func TestJoinSelectStarColumns(t *testing.T) {
	e := battery(t)
	jRows(t, e, "SELECT * FROM users u JOIN cities c ON u.city_id = c.id;", ucCol,
		cat(uAda, cZag), cat(uBen, cZag), cat(uCy, cSpl))
	jRows(t, e, "SELECT * FROM cities c JOIN users u ON u.city_id = c.id;",
		[]string{"id", "name", "id", "name", "age", "city_id"},
		cat(cZag, uAda), cat(cZag, uBen), cat(cSpl, uCy))
	nine := []string{"id", "name", "age", "city_id", "id", "name", "id", "user_id", "total"}
	jRows(t, e, "SELECT * FROM users u JOIN cities c ON u.city_id = c.id JOIN orders o ON o.user_id = u.id;", nine,
		cat(uAda, cZag, oA50), cat(uAda, cZag, oA20), cat(uCy, cSpl, oC99))
	jRows(t, e, "SELECT * FROM orders o JOIN users u ON o.user_id = u.id JOIN cities c ON u.city_id = c.id;",
		[]string{"id", "user_id", "total", "id", "name", "age", "city_id", "id", "name"},
		cat(oA50, uAda, cZag), cat(oA20, uAda, cZag), cat(oC99, uCy, cSpl))
	jRows(t, e, "SELECT * FROM cities c JOIN orders o ON c.id = 20 JOIN users u ON o.user_id = u.id AND u.id = 3;",
		[]string{"id", "name", "id", "user_id", "total", "id", "name", "age", "city_id"},
		cat(cSpl, oC99, uCy))
}

func TestJoinSelectStarAfterAlter(t *testing.T) {
	e := battery(t)
	const q = "SELECT * FROM users u JOIN cities c ON u.city_id = c.id;"
	exOK(t, e, "ALTER TABLE cities ADD COLUMN pop INTEGER;")
	jRows(t, e, q, []string{"id", "name", "age", "city_id", "id", "name", "pop"},
		cat(uAda, cZag, row(N)), cat(uBen, cZag, row(N)), cat(uCy, cSpl, row(N)))
	updOK(t, e, "UPDATE cities SET pop = 5 WHERE id = 20;", 1)
	exOK(t, e, "ALTER TABLE users ADD COLUMN vip BOOLEAN;")
	insertOK(t, e, "INSERT INTO users VALUES (7, 'Eve', 22, 20, TRUE);", 1)
	jRows(t, e, q, []string{"id", "name", "age", "city_id", "vip", "id", "name", "pop"},
		cat(uAda, row(N), cZag, row(N)), cat(uBen, row(N), cZag, row(N)),
		cat(uCy, row(N), cSpl, row(I(5))), row(I(7), S("Eve"), I(22), I(20), B(true), I(20), S("Split"), I(5)))
	// The added columns resolve in ON, WHERE and the select list.
	jRows(t, e, "SELECT u.name, pop FROM users u JOIN cities c ON u.city_id = c.id AND vip IS NULL WHERE c.pop IS NOT NULL;",
		[]string{"name", "pop"}, row(S("Cy"), I(5)))
}

func TestJoinSelectStarAfterDropAndCreate(t *testing.T) {
	e := battery(t)
	const q = "SELECT * FROM users u JOIN cities c ON u.city_id = c.id;"
	jRows(t, e, q, ucCol, cat(uAda, cZag), cat(uBen, cZag), cat(uCy, cSpl))
	exOK(t, e, "DROP TABLE cities;")
	tcErr[*dberr.BindError](t, e, q, `bind error: table "cities" does not exist`)
	exOK(t, e, "CREATE TABLE cities (id INTEGER, label TEXT);")
	jRows(t, e, q, []string{"id", "name", "age", "city_id", "id", "label"})
	insertOK(t, e, "INSERT INTO cities VALUES (10, 'Z'), (30, 'R');", 2)
	jRows(t, e, q, []string{"id", "name", "age", "city_id", "id", "label"},
		cat(uAda, row(I(10), S("Z"))), cat(uBen, row(I(10), S("Z"))))
	tcErr[*dberr.BindError](t, e, "SELECT u.name, c.name FROM users u JOIN cities c ON u.city_id = c.id;",
		`bind error: column "c.name" does not exist`)
	jRows(t, e, "SELECT u.name, label FROM users u JOIN cities c ON u.city_id = c.id;",
		[]string{"name", "label"}, pairs([2]string{"Ada", "Z"}, [2]string{"Ben", "Z"})...)
}

// --- acceptance 3: every combination, many pages, duplicates ---

func TestJoinOnTrueEveryCombination(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE p (x INTEGER); CREATE TABLE q (y TEXT);")
	insertOK(t, e, "INSERT INTO p VALUES (1), (2), (3);", 3)
	insertOK(t, e, "INSERT INTO q VALUES ('a'), ('b');", 2)
	var px, qp [][]value.Value
	for _, x := range []int64{1, 2, 3} {
		for _, y := range []string{"a", "b"} {
			px = append(px, row(I(x), S(y)))
			qp = append(qp, row(S(y), I(x)))
		}
	}
	for _, on := range []string{"TRUE", "1 = 1", "'a' < 'b'", "NULL IS NULL", "(TRUE)"} {
		jRows(t, e, "SELECT * FROM p JOIN q ON "+on+";", []string{"x", "y"}, px...)
		jRows(t, e, "SELECT * FROM q JOIN p ON "+on+";", []string{"y", "x"}, qp...)
	}
	// Three tables: 3 × 2 × 3.
	var three [][]value.Value
	for _, x := range []int64{1, 2, 3} {
		for _, y := range []string{"a", "b"} {
			for _, z := range []int64{1, 2, 3} {
				three = append(three, row(I(x), S(y), I(z)))
			}
		}
	}
	jRows(t, e, "SELECT a.x, y, b.x FROM p a JOIN q ON TRUE JOIN p b ON TRUE;", []string{"x", "y", "x"}, three...)
}

func TestJoinInnerReadWholeForEachOuterRow(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE o (oid INTEGER); CREATE TABLE big (id INTEGER, s TEXT);")
	insertOK(t, e, "INSERT INTO o VALUES (1), (2), (3), (4);", 4)
	text := map[int64]string{}
	for lo := 0; lo < 340; lo += 85 {
		var vals []string
		for i := lo; i < lo+85; i++ {
			text[int64(i)] = bigText(i, 100)
			vals = append(vals, fmt.Sprintf("(%d, %s)", i, sqlText(text[int64(i)])))
		}
		insertOK(t, e, "INSERT INTO big VALUES "+strings.Join(vals, ", ")+";", 85)
	}
	text[340] = bigText(340, 100000)
	insertOK(t, e, "INSERT INTO big VALUES (340, "+sqlText(text[340])+");", 1)
	// Deleted slots: 41 rows, leaving 300.
	delOK(t, e, "DELETE FROM big WHERE id BETWEEN 100 AND 140;", 41)
	for i := int64(100); i <= 140; i++ {
		delete(text, i)
	}
	// Rows forwarded by a growing UPDATE (still inline: at most 256 bytes).
	for i := int64(200); i < 230; i++ {
		text[i] = bigText(int(i), 250)
		updOK(t, e, fmt.Sprintf("UPDATE big SET s = %s WHERE id = %d;", sqlText(text[i]), i), 1)
	}
	if len(text) != 300 {
		t.Fatalf("test bug: %d inner rows", len(text))
	}
	var want, wantRev [][]value.Value
	for oid := int64(1); oid <= 4; oid++ {
		for id, s := range text {
			want = append(want, row(I(oid), I(id), S(s)))
			wantRev = append(wantRev, row(I(id), S(s), I(oid)))
		}
	}
	jRows(t, e, "SELECT o.oid, b.id, b.s FROM o JOIN big b ON TRUE;", []string{"oid", "id", "s"}, want...)
	// The same pairs with the big table outermost.
	jRows(t, e, "SELECT * FROM big JOIN o ON TRUE;", []string{"id", "s", "oid"}, wantRev...)
	// An ON that keeps a few inner rows per outer row still reads the inner whole.
	var few [][]value.Value
	for oid := int64(1); oid <= 4; oid++ {
		few = append(few, row(I(oid), I(oid)), row(I(oid), I(340)), row(I(oid), I(229)))
	}
	jRows(t, e, "SELECT oid, id FROM o JOIN big ON id = oid OR id = 340 OR id = 229;", []string{"oid", "id"}, few...)
}

func TestJoinDuplicateRowsMultiply(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE a (k INTEGER, n TEXT); CREATE TABLE b (k INTEGER, m TEXT);")
	insertOK(t, e, "INSERT INTO a VALUES (1, 'x'), (2, 'z'), (1, 'x');", 3)
	insertOK(t, e, "INSERT INTO b VALUES (1, 'y'), (3, 'w'), (1, 'y'), (1, 'y');", 4)
	want := make([][]value.Value, 6)
	for i := range want {
		want[i] = row(I(1), S("x"), I(1), S("y"))
	}
	jRows(t, e, "SELECT * FROM a JOIN b ON a.k = b.k;", []string{"k", "n", "k", "m"}, want...)
	jRows(t, e, "SELECT b.m, a.n FROM b JOIN a ON a.k = b.k;", []string{"m", "n"},
		row(S("y"), S("x")), row(S("y"), S("x")), row(S("y"), S("x")),
		row(S("y"), S("x")), row(S("y"), S("x")), row(S("y"), S("x")))
}

// --- acceptance 4: empty sides and ONs no pair passes ---

func TestJoinEmptySides(t *testing.T) {
	e := battery(t)
	exOK(t, e, "CREATE TABLE e1 (id INTEGER, v TEXT); CREATE TABLE e2 (id INTEGER, w TEXT);")
	for _, c := range []struct {
		sql  string
		cols []string
	}{
		{"SELECT * FROM e1 JOIN cities c ON TRUE;", []string{"id", "v", "id", "name"}},
		{"SELECT * FROM cities c JOIN e1 ON TRUE;", []string{"id", "name", "id", "v"}},
		{"SELECT * FROM e1 JOIN e2 ON TRUE;", []string{"id", "v", "id", "w"}},
		{"SELECT * FROM users u JOIN e1 ON TRUE JOIN cities c ON TRUE;",
			[]string{"id", "name", "age", "city_id", "id", "v", "id", "name"}},
		{"SELECT u.name, v, c.name FROM users u JOIN e1 ON e1.id = u.id JOIN cities c ON TRUE;", []string{"name", "v", "name"}},
		{"SELECT u.name, e1.v FROM users u JOIN e1 ON TRUE;", []string{"name", "v"}},
		{"SELECT * FROM users u JOIN cities c ON FALSE;", ucCol},
		{"SELECT * FROM users u JOIN cities c ON NULL;", ucCol},
		{"SELECT * FROM users u JOIN cities c ON u.city_id = NULL;", ucCol},
		{"SELECT u.name, c.name FROM users u JOIN cities c ON NULL = NULL;", nn},
		{"SELECT u.name, c.name FROM users u JOIN cities c ON u.city_id = c.id JOIN orders o ON FALSE;", nn},
		{"SELECT u.name, c.name FROM users u JOIN cities c ON u.city_id = c.id WHERE FALSE;", nn},
	} {
		jRows(t, e, c.sql, c.cols)
	}
	// All of the battery's tables empty.
	jRows(t, jEmpty(t), "SELECT * FROM users u JOIN cities c ON u.city_id = c.id;", ucCol)
	jRows(t, jEmpty(t), "SELECT u.name, c.name, o.total FROM users u JOIN cities c ON TRUE JOIN orders o ON TRUE;", nnt)
}

// --- acceptance 5: NULL keys and value equality ---

// nullKeys holds a(k, n) and b(k, m), each with NULL keys.
func nullKeys(t *testing.T) *engine.Engine {
	t.Helper()
	e := engine.New()
	exOK(t, e, "CREATE TABLE a (k INTEGER, n TEXT); CREATE TABLE b (k INTEGER, m TEXT);")
	insertOK(t, e, "INSERT INTO a VALUES (1, 'a1'), (NULL, 'a2'), (2, 'a3'), (NULL, 'a4');", 4)
	insertOK(t, e, "INSERT INTO b VALUES (1, 'b1'), (NULL, 'b2'), (3, 'b3'), (1, 'b4');", 4)
	return e
}

func TestJoinNullKeysNeverMatch(t *testing.T) {
	e := nullKeys(t)
	nm := []string{"n", "m"}
	jRows(t, e, "SELECT a.n, b.m FROM a JOIN b ON a.k = b.k;", nm,
		pairs([2]string{"a1", "b1"}, [2]string{"a1", "b4"})...)
	jRows(t, e, "SELECT n, m FROM b JOIN a ON b.k = a.k;", nm,
		pairs([2]string{"a1", "b1"}, [2]string{"a1", "b4"})...)
	jRows(t, e, "SELECT a.n, b.m FROM a JOIN b ON a.k <> b.k;", nm,
		pairs([2]string{"a1", "b3"}, [2]string{"a3", "b1"}, [2]string{"a3", "b3"}, [2]string{"a3", "b4"})...)
	// UNKNOWN is not FALSE: (a.k = b.k) = FALSE keeps only the decided pairs.
	jRows(t, e, "SELECT a.n, b.m FROM a JOIN b ON (a.k = b.k) = FALSE;", nm,
		pairs([2]string{"a1", "b3"}, [2]string{"a3", "b1"}, [2]string{"a3", "b3"}, [2]string{"a3", "b4"})...)
	var isNull [][]value.Value
	for _, n := range []string{"a2", "a4"} {
		for _, m := range []string{"b1", "b2", "b3", "b4"} {
			isNull = append(isNull, row(S(n), S(m)))
		}
	}
	jRows(t, e, "SELECT a.n, b.m FROM a JOIN b ON a.k IS NULL;", nm, isNull...)
	either := append(append([][]value.Value{}, isNull...), pairs([2]string{"a1", "b2"}, [2]string{"a3", "b2"})...)
	jRows(t, e, "SELECT a.n, b.m FROM a JOIN b ON (a.k = b.k) IS NULL;", nm, either...)
	jRows(t, e, "SELECT a.n, b.m FROM a JOIN b ON a.k IS NOT NULL AND b.k IS NULL;", nm,
		pairs([2]string{"a1", "b2"}, [2]string{"a3", "b2"})...)
	// A NULL key never matches in a WHERE across the join either.
	jRows(t, e, "SELECT a.n, b.m FROM a JOIN b ON TRUE WHERE a.k = b.k;", nm,
		pairs([2]string{"a1", "b1"}, [2]string{"a1", "b4"})...)
	jRows(t, e, "SELECT a.n, b.m FROM a JOIN b ON TRUE WHERE a.k = b.k OR a.k IS NULL AND b.k IS NULL;", nm,
		pairs([2]string{"a1", "b1"}, [2]string{"a1", "b4"}, [2]string{"a2", "b2"}, [2]string{"a4", "b2"})...)
}

func TestJoinIntegerKeysByValue(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE a (k INTEGER); CREATE TABLE b (k INTEGER);")
	insertOK(t, e, "INSERT INTO a VALUES (-9223372036854775808), (-1), (0), (9223372036854775807);", 4)
	insertOK(t, e, "INSERT INTO b VALUES (9223372036854775806), (9223372036854775807), (1), (0), (-1), "+
		"(-9223372036854775807), (-9223372036854775808), (NULL), (-2), (256), (-256);", 11)
	want := [][]value.Value{
		row(I(-9223372036854775808), I(-9223372036854775808)), row(I(-1), I(-1)),
		row(I(0), I(0)), row(I(9223372036854775807), I(9223372036854775807)),
	}
	jRows(t, e, "SELECT a.k, b.k FROM a JOIN b ON a.k = b.k;", []string{"k", "k"}, want...)
	jRows(t, e, "SELECT a.k, b.k FROM b JOIN a ON b.k = a.k;", []string{"k", "k"}, want...)
}

func TestJoinTextKeysByValue(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE a (id INTEGER, s TEXT); CREATE TABLE b (id INTEGER, s TEXT);")
	insertOK(t, e, "INSERT INTO a VALUES (1, ''), (2, 'a'), (3, NULL), (4, 'ab');", 4)
	insertOK(t, e, "INSERT INTO b VALUES (10, NULL), (20, 'A'), (30, ''), (40, 'a'), (50, 'a '), (60, 'b');", 6)
	ii := []string{"id", "id"}
	jRows(t, e, "SELECT a.id, b.id FROM a JOIN b ON a.s = b.s;", ii, row(I(1), I(30)), row(I(2), I(40)))

	// Two 100000-byte values that share their first 256 bytes.
	prefix := pattern(256, 9)
	x1 := prefix + pattern(100000-256, 1)
	x2 := prefix + pattern(100000-256, 2)
	if x1 == x2 || x1[:256] != x2[:256] || len(x1) != 100000 || len(x2) != 100000 {
		t.Fatal("test bug: x1 and x2")
	}
	// x3 differs from x1 only in its last byte.
	x3 := x1[:len(x1)-1] + "!"
	e2 := engine.New()
	exOK(t, e2, "CREATE TABLE a (id INTEGER, s TEXT); CREATE TABLE b (id INTEGER, s TEXT);")
	insertOK(t, e2, "INSERT INTO a VALUES (1, "+sqlText(x1)+"), (2, "+sqlText(x2)+");", 2)
	insertOK(t, e2, "INSERT INTO b VALUES (20, "+sqlText(x2)+"), (30, "+sqlText(x3)+"), (40, "+
		sqlText(prefix)+"), (10, "+sqlText(x1)+");", 4)
	jRows(t, e2, "SELECT a.id, b.id FROM a JOIN b ON a.s = b.s;", ii, row(I(1), I(10)), row(I(2), I(20)))
	jRows(t, e2, "SELECT a.id, b.id FROM a JOIN b ON a.s <> b.s AND b.id <> 40;", ii,
		row(I(1), I(20)), row(I(1), I(30)), row(I(2), I(10)), row(I(2), I(30)))
	// A matching pair carries both whole values.
	jRows(t, e2, "SELECT a.s, b.s FROM a JOIN b ON a.s = b.s AND a.id = 1;", []string{"s", "s"}, row(S(x1), S(x1)))
}

func TestJoinBooleanKeys(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE a (id INTEGER, k BOOLEAN); CREATE TABLE b (id INTEGER, k BOOLEAN);")
	insertOK(t, e, "INSERT INTO a VALUES (1, TRUE), (2, FALSE), (3, NULL);", 3)
	insertOK(t, e, "INSERT INTO b VALUES (10, FALSE), (20, TRUE), (30, NULL), (40, FALSE);", 4)
	ii := []string{"id", "id"}
	jRows(t, e, "SELECT a.id, b.id FROM a JOIN b ON a.k = b.k;", ii, row(I(1), I(20)), row(I(2), I(10)), row(I(2), I(40)))
	jRows(t, e, "SELECT a.id, b.id FROM a JOIN b ON a.k < b.k;", ii, row(I(2), I(20)))
	// A BOOLEAN column is a condition by itself.
	jRows(t, e, "SELECT a.id, b.id FROM a JOIN b ON b.k;", ii, row(I(1), I(20)), row(I(2), I(20)), row(I(3), I(20)))
	jRows(t, e, "SELECT a.id, b.id FROM a JOIN b ON a.k AND b.k;", ii, row(I(1), I(20)))
}

func TestJoinBetweenAndLessThan(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE a (id INTEGER, lo INTEGER, hi INTEGER, x INTEGER); CREATE TABLE b (v INTEGER, y INTEGER);")
	insertOK(t, e, "INSERT INTO a VALUES (1, 1, 3, 1), (2, 5, 5, NULL), (3, 4, 2, 5), (4, NULL, 10, NULL), (5, 0, NULL, NULL);", 5)
	insertOK(t, e, "INSERT INTO b VALUES (1, 2), (2, 5), (3, NULL), (5, NULL), (NULL, NULL), (0, NULL), (10, NULL);", 7)
	iv := []string{"id", "v"}
	jRows(t, e, "SELECT a.id, b.v FROM a JOIN b ON b.v BETWEEN a.lo AND a.hi;", iv,
		row(I(1), I(1)), row(I(1), I(2)), row(I(1), I(3)), row(I(2), I(5)))
	// The UNKNOWN pairs: an end or v is NULL and the other half doesn't decide FALSE.
	var unknown [][]value.Value
	for _, v := range []value.Value{I(1), I(2), I(3), I(5), N, I(0), I(10)} {
		unknown = append(unknown, row(I(4), v), row(I(5), v))
	}
	unknown = append(unknown, row(I(1), N), row(I(2), N), row(I(3), N))
	jRows(t, e, "SELECT a.id, b.v FROM a JOIN b ON (b.v BETWEEN a.lo AND a.hi) IS NULL;", iv, unknown...)
	jRows(t, e, "SELECT a.x, b.y FROM a JOIN b ON a.x < b.y;", []string{"x", "y"}, row(I(1), I(2)), row(I(1), I(5)))
	jRows(t, e, "SELECT a.x, b.y FROM a JOIN b ON a.x >= b.y;", []string{"x", "y"}, row(I(5), I(2)), row(I(5), I(5)))
}

// --- acceptance 6: more tables, repeated tables, any case ---

func TestJoinFourTables(t *testing.T) {
	e := battery(t)
	exOK(t, e, "CREATE TABLE items (order_id INTEGER, sku TEXT);")
	insertOK(t, e, "INSERT INTO items VALUES (1, 'p'), (1, 'q'), (3, 'r'), (9, 's');", 4)
	jRows(t, e, "SELECT u.name, c.name, o.total, i.sku FROM users u JOIN cities c ON u.city_id = c.id "+
		"JOIN orders o ON o.user_id = u.id JOIN items i ON i.order_id = o.id;",
		[]string{"name", "name", "total", "sku"},
		row(S("Ada"), S("Zagreb"), I(50), S("p")), row(S("Ada"), S("Zagreb"), I(50), S("q")),
		row(S("Cy"), S("Split"), I(99), S("r")))
}

func TestJoinSameTableDistinctScopes(t *testing.T) {
	e := battery(t)
	jRows(t, e, "SELECT a.name, b.name FROM users a JOIN users b ON a.age = b.age;", nn,
		pairs([2]string{"Ada", "Ada"}, [2]string{"Ada", "Zoe"}, [2]string{"Zoe", "Ada"},
			[2]string{"Zoe", "Zoe"}, [2]string{"Cy", "Cy"})...)
	jRows(t, e, "SELECT users.name, u.name FROM users JOIN users u ON users.id = u.id;", nn,
		pairs([2]string{"Ada", "Ada"}, [2]string{"Ben", "Ben"}, [2]string{"Cy", "Cy"}, [2]string{"Zoe", "Zoe"})...)
	jRows(t, e, "SELECT a.name, b.name, x.name FROM users a JOIN users b ON a.id = b.id JOIN users x ON x.id = b.id "+
		"JOIN cities c ON c.id = a.city_id JOIN orders o ON o.user_id = x.id;",
		[]string{"name", "name", "name"},
		row(S("Ada"), S("Ada"), S("Ada")), row(S("Ada"), S("Ada"), S("Ada")), row(S("Cy"), S("Cy"), S("Cy")))
	// Each scope reads its own row: a's and b's ids differ.
	jRows(t, e, "SELECT a.id, b.id FROM users a JOIN users b ON a.id < b.id AND b.id < 3;", []string{"id", "id"},
		row(I(1), I(2)))
	jRows(t, e, "SELECT * FROM users a JOIN users b ON a.id = b.id AND a.id = 3;",
		[]string{"id", "name", "age", "city_id", "id", "name", "age", "city_id"}, cat(uCy, uCy))
}

func TestJoinNamesAnyCase(t *testing.T) {
	e := battery(t)
	jRows(t, e, "SELECT U.NAME, C.Name FROM Users U JOIN CITIES c ON U.city_id = C.ID;", nn, line112Rows()...)
	jRows(t, e, "select u.Name, CITIES.name from USERS u join Cities on u.CITY_ID = cities.Id;", nn, line112Rows()...)
}

// --- acceptance 7: WHERE and ORDER BY over the combined rows ---

func TestJoinWhere(t *testing.T) {
	e := battery(t)
	jRows(t, e, "SELECT u.name FROM users u JOIN cities c ON u.city_id = c.id WHERE c.name = 'Zagreb' AND u.age IS NULL;",
		[]string{"name"}, names("Ben")...)
	// UNKNOWN drops a row: Ben's age is NULL.
	jRows(t, e, "SELECT u.name FROM users u JOIN cities c ON u.city_id = c.id WHERE c.name = 'Zagreb' AND u.age > 20;",
		[]string{"name"}, names("Ada")...)
	jRows(t, e, "SELECT c.name FROM users u JOIN cities c ON TRUE WHERE u.city_id = c.id OR c.id = 30 AND u.id = 1;",
		[]string{"name"}, names("Zagreb", "Zagreb", "Split", "Rijeka")...)
	jRows(t, e, "SELECT u.name, o.total FROM users u JOIN orders o ON o.user_id = u.id WHERE o.total BETWEEN 5 AND 20;",
		[]string{"name", "total"}, row(S("Ada"), I(20)), row(S("Zoe"), I(5)))
}

func TestJoinOrderBy(t *testing.T) {
	e := battery(t)
	r := jOK(t, e, "SELECT u.name, c.name FROM users u JOIN cities c ON u.city_id = c.id ORDER BY c.name, u.name DESC;")
	wantColumns(t, r.Columns, nn...)
	wantOrder(t, r.Rows, pairs([2]string{"Cy", "Split"}, [2]string{"Ben", "Zagreb"}, [2]string{"Ada", "Zagreb"})...)
	r = jOK(t, e, "SELECT u.name FROM users u JOIN cities c ON u.city_id = c.id ORDER BY u.age DESC;")
	wantColumns(t, r.Columns, "name")
	wantOrder(t, r.Rows, names("Ben", "Cy", "Ada")...)
	// A key of the inner table that isn't selected.
	r = jOK(t, e, "SELECT u.name FROM users u JOIN cities c ON u.city_id = c.id ORDER BY c.id DESC, u.id;")
	wantOrder(t, r.Rows, names("Cy", "Ada", "Ben")...)
	r = jOK(t, e, "SELECT o.total FROM users u JOIN orders o ON o.user_id = u.id JOIN cities c ON u.city_id = c.id "+
		"ORDER BY c.name DESC, o.total;")
	wantOrder(t, r.Rows, row(I(20)), row(I(50)), row(I(99)))
	// Ties on every key keep only their positions.
	r = jOK(t, e, "SELECT c.name, o.total FROM users u JOIN cities c ON u.city_id = c.id JOIN orders o ON o.user_id = u.id ORDER BY c.id;")
	wantGroups(t, r.Rows, grp(row(S("Zagreb"), I(50)), row(S("Zagreb"), I(20))), grp(row(S("Split"), I(99))))
}

// --- acceptance 8: wrong names ---

func TestJoinWrongNames(t *testing.T) {
	unknown := func(x string) string { return fmt.Sprintf("bind error: unknown table or alias %q", x) }
	jErrBoth[*dberr.BindError](t, "SELECT * FROM users JOIN nope ON TRUE;", `bind error: table "nope" does not exist`)
	jErrBoth[*dberr.BindError](t, "SELECT * FROM users u JOIN cities c ON TRUE JOIN nope n ON TRUE;", `bind error: table "nope" does not exist`)
	jErrBoth[*dberr.BindError](t, "SELECT * FROM users u JOIN NOPE ON TRUE;", `bind error: table "nope" does not exist`)
	for _, sql := range []string{
		"SELECT x.name FROM users u JOIN cities c ON TRUE;",
		"SELECT u.name FROM users u JOIN cities c ON x.id = 1;",
		"SELECT u.name FROM users u JOIN cities c ON u.city_id = X.id;",
		"SELECT u.name FROM users u JOIN cities c ON TRUE WHERE x.id = 1;",
		"SELECT u.name FROM users u JOIN cities c ON TRUE ORDER BY x.id;",
		"SELECT u.name FROM users u JOIN cities c ON TRUE JOIN orders o ON x.id = o.id;",
	} {
		jErrBoth[*dberr.BindError](t, sql, unknown("x"))
	}
	jErrBoth[*dberr.BindError](t, "SELECT users.name FROM users u JOIN cities c ON TRUE;", unknown("users"))
	jErrBoth[*dberr.BindError](t, "SELECT u.name FROM users u JOIN cities c ON users.city_id = c.id;", unknown("users"))
	jErrBoth[*dberr.BindError](t, "SELECT u.name FROM users u JOIN cities c ON TRUE WHERE cities.id = 1;", unknown("cities"))
	jErrBoth[*dberr.BindError](t, "SELECT u.name FROM users u JOIN cities c ON TRUE ORDER BY cities.name;", unknown("cities"))
	// A table that exists but isn't in the FROM/JOIN list.
	jErrBoth[*dberr.BindError](t, "SELECT orders.total FROM users u JOIN cities c ON TRUE;", unknown("orders"))

	jErrBoth[*dberr.BindError](t, "SELECT c.age FROM users u JOIN cities c ON TRUE;", `bind error: column "c.age" does not exist`)
	jErrBoth[*dberr.BindError](t, "SELECT u.name FROM users u JOIN cities c ON C.AGE = 1;", `bind error: column "c.age" does not exist`)
	jErrBoth[*dberr.BindError](t, "SELECT u.name FROM users u JOIN cities c ON TRUE WHERE u.total = 1;", `bind error: column "u.total" does not exist`)
	jErrBoth[*dberr.BindError](t, "SELECT u.name FROM users u JOIN cities c ON TRUE ORDER BY c.city_id;", `bind error: column "c.city_id" does not exist`)
	for _, sql := range []string{
		"SELECT nope FROM users u JOIN cities c ON TRUE;",
		"SELECT NOPE FROM users u JOIN cities c ON TRUE;",
		"SELECT u.name FROM users u JOIN cities c ON nope = 1;",
		"SELECT u.name FROM users u JOIN cities c ON TRUE WHERE nope IS NULL;",
		"SELECT u.name FROM users u JOIN cities c ON TRUE ORDER BY nope;",
	} {
		jErrBoth[*dberr.BindError](t, sql, `bind error: column "nope" does not exist`)
	}
}

// --- acceptance 9: what an ON can see ---

func TestJoinOnVisibility(t *testing.T) {
	jErrBoth[*dberr.BindError](t, "SELECT * FROM users u JOIN cities c ON o.user_id = u.id JOIN orders o ON TRUE;",
		`bind error: unknown table or alias "o"`)
	jErrBoth[*dberr.BindError](t, "SELECT * FROM users u JOIN cities c ON total > 1 JOIN orders o ON TRUE;",
		`bind error: column "total" does not exist`)
	jErrBoth[*dberr.BindError](t, "SELECT * FROM users u JOIN cities c ON user_id = u.id JOIN orders o ON TRUE;",
		`bind error: column "user_id" does not exist`)
	// The FROM table's ON-less position: the first ON can't see the third table by its name either.
	jErrBoth[*dberr.BindError](t, "SELECT * FROM users JOIN cities ON orders.id = 1 JOIN orders ON TRUE;",
		`bind error: unknown table or alias "orders"`)

	e := battery(t)
	jRows(t, e, "SELECT u.name FROM users u JOIN cities c ON u.city_id = c.id JOIN orders o ON o.user_id = u.id AND total > 30;",
		[]string{"name"}, names("Ada", "Cy")...)
	r := jOK(t, e, "SELECT o.user_id, total FROM users u JOIN cities c ON u.city_id = c.id JOIN orders o ON o.user_id = u.id "+
		"WHERE total > 30 AND o.id > 0 ORDER BY o.total;")
	wantColumns(t, r.Columns, "user_id", "total")
	wantOrder(t, r.Rows, row(I(1), I(50)), row(I(3), I(99)))
	r = jOK(t, e, "SELECT total FROM users u JOIN cities c ON u.city_id = c.id JOIN orders o ON o.user_id = u.id ORDER BY total DESC;")
	wantOrder(t, r.Rows, row(I(99)), row(I(50)), row(I(20)))

	// An ON naming only the FROM table, and one naming no table.
	jRows(t, e, "SELECT u.name, c.name FROM users u JOIN cities c ON u.age > 35;", nn,
		pairs([2]string{"Cy", "Zagreb"}, [2]string{"Cy", "Split"}, [2]string{"Cy", "Rijeka"})...)
	jRows(t, e, "SELECT c.name FROM users u JOIN cities c ON age > 35 AND c.name = 'Rijeka';", []string{"name"}, names("Rijeka")...)
	var all [][]value.Value
	for _, u := range []string{"Ada", "Ben", "Cy", "Zoe"} {
		for _, c := range []string{"Zagreb", "Split", "Rijeka"} {
			all = append(all, row(S(u), S(c)))
		}
	}
	jRows(t, e, "SELECT u.name, c.name FROM users u JOIN cities c ON 'a' < 'b';", nn, all...)
	// The second ON sees the FROM table, the first JOIN's table and its own.
	jRows(t, e, "SELECT o.total FROM users u JOIN cities c ON TRUE JOIN orders o ON o.user_id = u.id AND c.id = u.city_id AND city_id = 20;",
		[]string{"total"}, row(I(99)))
	// A bare column of the FROM table in the first ON.
	jRows(t, e, "SELECT c.name FROM users u JOIN cities c ON city_id = c.id AND age IS NULL;", []string{"name"}, names("Zagreb")...)
}

// --- acceptance 10: mistyped ON ---

func TestJoinOnTypeErrors(t *testing.T) {
	for _, c := range []struct{ sql, msg string }{
		{"SELECT * FROM users u JOIN cities c ON u.id;", argMsg("ON", "INTEGER")},
		{"SELECT * FROM users u JOIN cities c ON c.name;", argMsg("ON", "TEXT")},
		{"SELECT * FROM users u JOIN cities c ON 5;", argMsg("ON", "INTEGER")},
		{"SELECT * FROM users u JOIN cities c ON 'x';", argMsg("ON", "TEXT")},
		{"SELECT * FROM users u JOIN cities c ON (u.id);", argMsg("ON", "INTEGER")},
		{"SELECT * FROM users u JOIN cities c ON u.id = c.name;", cmpMsg("INTEGER", "TEXT")},
		{"SELECT * FROM users u JOIN cities c ON c.name = u.id;", cmpMsg("TEXT", "INTEGER")},
		{"SELECT * FROM users u JOIN cities c ON 1 AND TRUE;", argMsg("AND", "INTEGER")},
		{"SELECT * FROM users u JOIN cities c ON TRUE AND c.name;", argMsg("AND", "TEXT")},
		{"SELECT * FROM users u JOIN cities c ON FALSE OR u.age;", argMsg("OR", "INTEGER")},
		{"SELECT * FROM users u JOIN cities c ON u.age BETWEEN 1 AND c.name;", cmpMsg("INTEGER", "TEXT")},
		{"SELECT * FROM users u JOIN cities c ON (u.id = c.id) = 1;", cmpMsg("BOOLEAN", "INTEGER")},
		{"SELECT * FROM users u JOIN cities c ON TRUE JOIN orders o ON o.total;", argMsg("ON", "INTEGER")},
		{"SELECT * FROM users u JOIN cities c ON TRUE JOIN orders o ON c.name;", argMsg("ON", "TEXT")},
		{"SELECT * FROM users u JOIN cities c ON TRUE JOIN orders o ON o.id = c.name;", cmpMsg("INTEGER", "TEXT")},
		{"SELECT * FROM users u JOIN cities c ON TRUE JOIN orders o ON o.id AND TRUE;", argMsg("AND", "INTEGER")},
		{"SELECT * FROM users u JOIN cities c ON FALSE AND u.id > 'x';", cmpMsg("INTEGER", "TEXT")},
		{"SELECT * FROM users u JOIN cities c ON FALSE JOIN orders o ON o.id > 'x';", cmpMsg("INTEGER", "TEXT")},
		{"SELECT * FROM users u JOIN cities c ON TRUE OR u.id > 'x';", cmpMsg("INTEGER", "TEXT")},
	} {
		jErrBoth[*dberr.TypeError](t, c.sql, c.msg)
	}
	// Tables that can't be read at all still give the TypeError.
	e := engine.New()
	exOK(t, e, "CREATE TABLE p (x INTEGER); CREATE TABLE q (y TEXT);")
	tcErr[*dberr.TypeError](t, e, "SELECT * FROM p JOIN q ON x = y;", cmpMsg("INTEGER", "TEXT"))
	tcErr[*dberr.TypeError](t, e, "SELECT * FROM p JOIN q ON y;", argMsg("ON", "TEXT"))
}

func TestJoinOnWellTyped(t *testing.T) {
	for _, e := range []*engine.Engine{battery(t), jEmpty(t)} {
		jOK(t, e, "SELECT * FROM users u JOIN cities c ON NULL;")
		jOK(t, e, "SELECT * FROM users u JOIN cities c ON c.id = NULL;")
		jOK(t, e, "SELECT * FROM users u JOIN cities c ON u.age IS NULL;")
		jOK(t, e, "SELECT * FROM users u JOIN cities c ON NULL AND NULL OR NULL;")
		jOK(t, e, "SELECT * FROM users u JOIN cities c ON (u.age = c.id) = NULL;")
		jOK(t, e, "SELECT * FROM users u JOIN cities c ON NULL BETWEEN 1 AND 'x';")
	}
	e := battery(t)
	jRows(t, e, "SELECT * FROM users u JOIN cities c ON c.id = NULL;", ucCol)
	jRows(t, e, "SELECT u.name, c.name FROM users u JOIN cities c ON u.age IS NULL;", nn,
		pairs([2]string{"Ben", "Zagreb"}, [2]string{"Ben", "Split"}, [2]string{"Ben", "Rijeka"})...)
	// A BOOLEAN column as the whole ON.
	e = typedUsers(t)
	jRows(t, e, "SELECT u.name, x.name FROM users u JOIN cities x ON u.c;", nn,
		pairs([2]string{"Eve", "Zagreb"}, [2]string{"Eve", "Split"}, [2]string{"Eve", "Rijeka"})...)
}

// --- acceptance 11: several errors, and `.plan` ---

func TestJoinErrorOrder(t *testing.T) {
	tbl := `bind error: table "nope" does not exist`
	cmpIT := cmpMsg("INTEGER", "TEXT")
	cases := []struct {
		sql, msg string
		bind     bool
	}{
		{"SELECT nope FROM nope JOIN x ON a = b;", tbl, true},
		{"SELECT nope FROM users u JOIN nope n ON n.a = 1;", tbl, true},
		{"SELECT x.a FROM users u JOIN cities c ON TRUE JOIN nope n ON nope = 1 WHERE 1;", tbl, true},
		{"SELECT nope FROM users u JOIN cities c ON u.id = 'x';", cmpIT, false},
		{"SELECT * FROM users u JOIN cities c ON u.id = 'x' JOIN nope n ON TRUE;", cmpIT, false},
		{"SELECT * FROM users u JOIN cities c ON c.nope = 1 JOIN orders o ON o.id = 'x';", `bind error: column "c.nope" does not exist`, true},
		{"SELECT * FROM users u JOIN cities c ON c.id = 1 JOIN orders o ON o.id = 'x' WHERE nope;", cmpIT, false},
		{"SELECT x.a FROM users u JOIN cities c ON TRUE WHERE u.age > 'hi';", `bind error: unknown table or alias "x"`, true},
		{"SELECT u.name FROM users u JOIN cities c ON TRUE WHERE u.age > 'hi' ORDER BY nope;", cmpIT, false},
		{"SELECT u.name FROM users u JOIN cities c ON TRUE WHERE u.nope > 'hi' ORDER BY x.a;", `bind error: column "u.nope" does not exist`, true},
		{"SELECT u.name FROM users u JOIN cities c ON TRUE WHERE u.age > 1 ORDER BY x.a;", `bind error: unknown table or alias "x"`, true},
		{"SELECT u.name FROM users u JOIN cities c ON 1 AND u.nope;", argMsg("AND", "INTEGER"), false},
		{"SELECT u.name FROM users u JOIN cities c ON u.nope AND 1;", `bind error: column "u.nope" does not exist`, true},
	}
	for _, c := range cases {
		for _, e := range []*engine.Engine{battery(t), jEmpty(t)} {
			if c.bind {
				tcErr[*dberr.BindError](t, e, c.sql, c.msg)
				planErr[*dberr.BindError](t, e, ".plan "+c.sql, c.msg)
			} else {
				tcErr[*dberr.TypeError](t, e, c.sql, c.msg)
				planErr[*dberr.TypeError](t, e, ".plan "+c.sql, c.msg)
			}
		}
	}
	tcErr[*dberr.BindError](t, engine.New(), "SELECT nope FROM nope JOIN x ON a = b;", tbl)
	planErr[*dberr.BindError](t, engine.New(), ".plan SELECT nope FROM nope JOIN x ON a = b;", tbl)
}

// TestJoinPlanNotYet holds every assertion about `.plan` of a join that
// binds (Step 44 supersedes it).
func TestJoinPlanNotYet(t *testing.T) {
	const msg = "exec error: joins are not supported yet"
	for _, e := range []*engine.Engine{battery(t), jEmpty(t)} {
		planErr[*dberr.ExecError](t, e, batteryLines(t, 166, 167), msg)
		planErr[*dberr.ExecError](t, e, ".plan SELECT * FROM users u JOIN cities c ON u.city_id = c.id;", msg)
		planErr[*dberr.ExecError](t, e, ".plan SELECT u.name FROM users u JOIN cities c ON TRUE JOIN orders o "+
			"ON o.user_id = u.id WHERE o.total > 1 ORDER BY c.name;", msg)
	}
	// The `.plan` reads nothing and changes nothing: the SELECT still works.
	e := battery(t)
	planErr[*dberr.ExecError](t, e, ".plan SELECT u.name, c.name FROM users u JOIN cities c ON u.city_id = c.id;", msg)
	jRows(t, e, batteryLines(t, 112, 113), nn, line112Rows()...)
}

// --- acceptance 12: seeded random joins against a nested-loop model ---

// rjTable is one of the random test's tables.
type rjTable struct {
	name  string
	cols  []string
	kinds []value.Kind
}

var rjTables = []rjTable{
	{"t1", []string{"a", "b"}, []value.Kind{value.KindInt, value.KindText}},
	{"t2", []string{"c", "d"}, []value.Kind{value.KindInt, value.KindBool}},
	{"t3", []string{"e", "f"}, []value.Kind{value.KindInt, value.KindText}},
}

// rjScope is a table in a query's FROM/JOIN list: its scope name and the
// offset of its first column in the combined row.
type rjScope struct {
	tab   rjTable
	scope string
	off   int
}

// rjNode is a well-typed expression the model evaluates itself.
type rjNode struct {
	op   string // col, lit, cmp, is, isnot, between, and, or
	cmp  string
	idx  int
	lit  value.Value
	text string
	kids []*rjNode
}

func (n *rjNode) sql() string {
	sub := func(k *rjNode) string {
		if k.op == "col" || k.op == "lit" {
			return k.text
		}
		return "(" + k.sql() + ")"
	}
	switch n.op {
	case "col", "lit":
		return n.text
	case "cmp":
		return sub(n.kids[0]) + " " + n.cmp + " " + sub(n.kids[1])
	case "is":
		return sub(n.kids[0]) + " IS NULL"
	case "isnot":
		return sub(n.kids[0]) + " IS NOT NULL"
	case "between":
		return sub(n.kids[0]) + " BETWEEN " + sub(n.kids[1]) + " AND " + sub(n.kids[2])
	case "and":
		return sub(n.kids[0]) + " AND " + sub(n.kids[1])
	case "or":
		return sub(n.kids[0]) + " OR " + sub(n.kids[1])
	}
	panic("test bug: op " + n.op)
}

// rjCompare orders two non-NULL values of one kind: integers numerically,
// TEXT byte by byte, FALSE before TRUE.
func rjCompare(l, r value.Value) int {
	switch l.Kind {
	case value.KindInt:
		switch {
		case l.I < r.I:
			return -1
		case l.I > r.I:
			return 1
		}
		return 0
	case value.KindText:
		return strings.Compare(l.S, r.S)
	case value.KindBool:
		switch {
		case l.B == r.B:
			return 0
		case !l.B:
			return -1
		}
		return 1
	}
	panic(fmt.Sprintf("test bug: compare %v with %v", l, r))
}

func rjCmp(op string, l, r value.Value) value.Value {
	if l.Kind == value.KindNull || r.Kind == value.KindNull {
		return value.Null()
	}
	if l.Kind != r.Kind {
		panic(fmt.Sprintf("test bug: compare %v with %v", l, r))
	}
	c := rjCompare(l, r)
	switch op {
	case "=":
		return value.Bool(c == 0)
	case "<>":
		return value.Bool(c != 0)
	case "<":
		return value.Bool(c < 0)
	case "<=":
		return value.Bool(c <= 0)
	case ">":
		return value.Bool(c > 0)
	case ">=":
		return value.Bool(c >= 0)
	}
	panic("test bug: cmp " + op)
}

func rjIsFalse(v value.Value) bool { return v.Kind == value.KindBool && !v.B }
func rjIsTrue(v value.Value) bool  { return v.Kind == value.KindBool && v.B }

func rjAnd(l, r value.Value) value.Value {
	switch {
	case rjIsFalse(l) || rjIsFalse(r):
		return value.Bool(false)
	case l.Kind == value.KindNull || r.Kind == value.KindNull:
		return value.Null()
	}
	return value.Bool(true)
}

func rjOr(l, r value.Value) value.Value {
	switch {
	case rjIsTrue(l) || rjIsTrue(r):
		return value.Bool(true)
	case l.Kind == value.KindNull || r.Kind == value.KindNull:
		return value.Null()
	}
	return value.Bool(false)
}

// eval gives the expression's value on a combined row with SQL
// three-valued logic (UNKNOWN is NULL).
func (n *rjNode) eval(rw []value.Value) value.Value {
	switch n.op {
	case "col":
		return rw[n.idx]
	case "lit":
		return n.lit
	case "cmp":
		return rjCmp(n.cmp, n.kids[0].eval(rw), n.kids[1].eval(rw))
	case "is":
		return value.Bool(n.kids[0].eval(rw).Kind == value.KindNull)
	case "isnot":
		return value.Bool(n.kids[0].eval(rw).Kind != value.KindNull)
	case "between":
		x := n.kids[0].eval(rw)
		return rjAnd(rjCmp(">=", x, n.kids[1].eval(rw)), rjCmp("<=", x, n.kids[2].eval(rw)))
	case "and":
		return rjAnd(n.kids[0].eval(rw), n.kids[1].eval(rw))
	case "or":
		return rjOr(n.kids[0].eval(rw), n.kids[1].eval(rw))
	}
	panic("test bug: op " + n.op)
}

type rjGen struct {
	rng     *rand.Rand
	qualify bool // every column reference qualified (a table under two aliases)
}

func (g *rjGen) lit(k value.Kind) *rjNode {
	if g.rng.Intn(8) == 0 {
		return &rjNode{op: "lit", lit: value.Null(), text: "NULL"}
	}
	switch k {
	case value.KindInt:
		i := int64(g.rng.Intn(4))
		return &rjNode{op: "lit", lit: value.Int(i), text: fmt.Sprint(i)}
	case value.KindText:
		s := []string{"", "x", "y", "x y"}[g.rng.Intn(4)]
		return &rjNode{op: "lit", lit: value.Text(s), text: sqlText(s)}
	case value.KindBool:
		b := g.rng.Intn(2) == 0
		return &rjNode{op: "lit", lit: value.Bool(b), text: strings.ToUpper(fmt.Sprint(b))}
	}
	panic("test bug: kind")
}

// col picks a column of kind k from the visible scopes, or nil if none has one.
func (g *rjGen) col(vis []rjScope, k value.Kind) *rjNode {
	type cand struct {
		s rjScope
		j int
	}
	var cs []cand
	for _, s := range vis {
		for j, ck := range s.tab.kinds {
			if ck == k {
				cs = append(cs, cand{s, j})
			}
		}
	}
	if len(cs) == 0 {
		return nil
	}
	c := cs[g.rng.Intn(len(cs))]
	return &rjNode{op: "col", idx: c.s.off + c.j, text: g.ref(c.s, c.j)}
}

// ref writes a column reference, qualified by the scope name when needed or
// at random.
func (g *rjGen) ref(s rjScope, j int) string {
	if g.qualify || g.rng.Intn(2) == 0 {
		return s.scope + "." + s.tab.cols[j]
	}
	return s.tab.cols[j]
}

func (g *rjGen) operand(vis []rjScope, k value.Kind) *rjNode {
	if g.rng.Intn(10) < 7 {
		if c := g.col(vis, k); c != nil {
			return c
		}
	}
	return g.lit(k)
}

func (g *rjGen) kind() value.Kind {
	return []value.Kind{value.KindInt, value.KindInt, value.KindText, value.KindBool}[g.rng.Intn(4)]
}

// cond is a random BOOLEAN expression over vis, up to depth d.
func (g *rjGen) cond(vis []rjScope, d int) *rjNode {
	r := g.rng.Intn(10)
	if d == 0 {
		r = 3 + g.rng.Intn(4) // cmp, is, between or a leaf
	}
	ops := []string{"=", "<>", "<", "<=", ">", ">="}
	switch r {
	case 0, 1:
		return &rjNode{op: "and", kids: []*rjNode{g.cond(vis, d-1), g.cond(vis, d-1)}}
	case 2:
		return &rjNode{op: "or", kids: []*rjNode{g.cond(vis, d-1), g.cond(vis, d-1)}}
	case 3, 4:
		k := g.kind()
		return &rjNode{op: "cmp", cmp: ops[g.rng.Intn(len(ops))], kids: []*rjNode{g.operand(vis, k), g.operand(vis, k)}}
	case 5:
		op := []string{"is", "isnot"}[g.rng.Intn(2)]
		if d > 0 && g.rng.Intn(2) == 0 {
			return &rjNode{op: op, kids: []*rjNode{g.cond(vis, d-1)}}
		}
		return &rjNode{op: op, kids: []*rjNode{g.operand(vis, g.kind())}}
	case 6:
		if g.rng.Intn(3) == 0 {
			if c := g.col(vis, value.KindBool); c != nil {
				return c
			}
			return g.lit(value.KindBool)
		}
		k := []value.Kind{value.KindInt, value.KindText}[g.rng.Intn(2)]
		return &rjNode{op: "between", kids: []*rjNode{g.operand(vis, k), g.operand(vis, k), g.operand(vis, k)}}
	case 7, 8:
		k := g.kind()
		return &rjNode{op: "cmp", cmp: ops[g.rng.Intn(len(ops))], kids: []*rjNode{g.operand(vis, k), g.operand(vis, k)}}
	}
	// A condition compared with a BOOLEAN operand: (x) = FALSE and the like.
	return &rjNode{op: "cmp", cmp: ops[g.rng.Intn(2)], kids: []*rjNode{g.cond(vis, d-1), g.operand(vis, value.KindBool)}}
}

func (g *rjGen) value(k value.Kind) (value.Value, string) {
	if g.rng.Intn(4) == 0 {
		return value.Null(), "NULL"
	}
	switch k {
	case value.KindInt:
		i := int64(g.rng.Intn(4))
		return value.Int(i), fmt.Sprint(i)
	case value.KindText:
		s := []string{"", "x", "y", "x y"}[g.rng.Intn(4)]
		return value.Text(s), sqlText(s)
	case value.KindBool:
		b := g.rng.Intn(2) == 0
		return value.Bool(b), strings.ToUpper(fmt.Sprint(b))
	}
	panic("test bug: kind")
}

// data gives a table 0–6 rows, with duplicates and NULLs, and the INSERT
// that stores them ("" for none).
func (g *rjGen) data(tab rjTable) ([][]value.Value, string) {
	n := g.rng.Intn(7)
	var rows [][]value.Value
	var lits []string
	for i := 0; i < n; i++ {
		if i > 0 && g.rng.Intn(3) == 0 {
			j := g.rng.Intn(i)
			rows = append(rows, rows[j])
			lits = append(lits, lits[j])
			continue
		}
		var rw []value.Value
		var ls []string
		for _, k := range tab.kinds {
			v, l := g.value(k)
			rw = append(rw, v)
			ls = append(ls, l)
		}
		rows = append(rows, rw)
		lits = append(lits, "("+strings.Join(ls, ", ")+")")
	}
	if n == 0 {
		return nil, ""
	}
	return rows, "INSERT INTO " + tab.name + " VALUES " + strings.Join(lits, ", ") + ";"
}

func rjSameRows(got, want [][]value.Value) bool {
	if len(got) != len(want) {
		return false
	}
	counts := map[string]int{}
	for _, w := range want {
		counts[rowKey(w)]++
	}
	for _, r := range got {
		k := rowKey(r)
		if counts[k] == 0 {
			return false
		}
		counts[k]--
	}
	return true
}

func TestJoinRandomAgainstNestedLoopModel(t *testing.T) {
	g := &rjGen{rng: rand.New(rand.NewSource(4141))}
	stats := map[string]int{}
	for q := 0; q < 300; q++ {
		// The FROM/JOIN list: 2 or 3 distinct tables, or one table twice.
		var scopes []rjScope
		g.qualify = g.rng.Intn(4) == 0
		if g.qualify {
			stats["self"]++
			tab := rjTables[g.rng.Intn(3)]
			first := "p"
			if g.rng.Intn(3) == 0 {
				first = tab.name
			}
			scopes = []rjScope{{tab, first, 0}, {tab, "q", len(tab.cols)}}
		} else {
			n := 2 + g.rng.Intn(2)
			stats[fmt.Sprint(n, " tables")]++
			off := 0
			for i, ti := range g.rng.Perm(3)[:n] {
				tab := rjTables[ti]
				scope := tab.name
				if g.rng.Intn(2) == 0 {
					scope = []string{"p", "q", "r"}[i]
				}
				scopes = append(scopes, rjScope{tab, scope, off})
				off += len(tab.cols)
			}
		}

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
		if g.rng.Intn(2) == 0 {
			stats["where"]++
			where = g.cond(scopes, g.rng.Intn(3))
		}
		var sel []string
		var idx []int
		var wantCols []string
		if g.rng.Intn(3) == 0 {
			stats["star"]++
			sel = []string{"*"}
			for _, s := range scopes {
				for j, c := range s.tab.cols {
					idx = append(idx, s.off+j)
					wantCols = append(wantCols, c)
				}
			}
		} else {
			for n := 1 + g.rng.Intn(4); n > 0; n-- {
				s := scopes[g.rng.Intn(len(scopes))]
				j := g.rng.Intn(len(s.tab.cols))
				sel = append(sel, g.ref(s, j))
				idx = append(idx, s.off+j)
				wantCols = append(wantCols, s.tab.cols[j])
			}
		}
		sql := "SELECT " + strings.Join(sel, ", ") + from.String()
		if where != nil {
			sql += " WHERE " + where.sql()
		}
		sql += ";"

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
	for k, min := range map[string]int{"self": 40, "2 tables": 60, "3 tables": 60, "where": 100, "star": 60, "nonempty": 60} {
		if stats[k] < min {
			t.Errorf("only %d queries of kind %q, want at least %d (stats %v)", stats[k], k, min, stats)
		}
	}
}
