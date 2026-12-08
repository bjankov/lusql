package engine_test

import (
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/storage"
)

// --- helpers (Step 43) ---

// rcOK requires RowCount(table) to return want with a nil error.
func rcOK(t *testing.T, e *engine.Engine, table string, want int) {
	t.Helper()
	n, err := e.RowCount(table)
	if err != nil {
		t.Fatalf("RowCount(%q): unexpected error %v", table, err)
	}
	if n != want {
		t.Fatalf("RowCount(%q) = %d, want %d", table, n, want)
	}
}

// rcMissing requires RowCount(table) to fail with the catalog's
// *dberr.BindError for a missing table. msgName is the name the message
// carries (the catalog reports the lowercase name); "" checks only the kind.
func rcMissing(t *testing.T, e *engine.Engine, table, msgName string) {
	t.Helper()
	n, err := e.RowCount(table)
	var be *dberr.BindError
	if !errors.As(err, &be) {
		t.Fatalf("RowCount(%q) = %d, %v (%T), want *dberr.BindError", table, n, err, err)
	}
	if n != 0 {
		t.Errorf("RowCount(%q) returned %d with its error, want 0", table, n)
	}
	if msgName == "" {
		return
	}
	want := fmt.Sprintf("bind error: table %q does not exist", msgName)
	if err.Error() != want {
		t.Fatalf("RowCount(%q): Error() = %q, want %q", table, err.Error(), want)
	}
}

// rcMatchesSelect requires RowCount(table) to equal len(Rows) of
// `SELECT * FROM table` and returns it.
func rcMatchesSelect(t *testing.T, e *engine.Engine, table string) int {
	t.Helper()
	want := len(selectAll(t, e, table).Rows)
	rcOK(t, e, table, want)
	return want
}

// rcAll requires each table's RowCount to be the given value.
func rcAll(t *testing.T, e *engine.Engine, want map[string]int) {
	t.Helper()
	for tb, n := range want {
		rcOK(t, e, tb, n)
	}
}

// batteryCounts are the counts after battery lines 39–44.
func batteryCounts() map[string]int {
	return map[string]int{"users": 4, "cities": 3, "orders": 4}
}

// delCount runs one DELETE and requires Tag TagDelete, Err nil and Count n.
func delCount(t *testing.T, e *engine.Engine, sql string, n int) {
	t.Helper()
	r := ex(t, e, sql)
	if r.Err != nil {
		t.Fatalf("Execute(%.120q): unexpected error %v", sql, r.Err)
	}
	if r.Tag != engine.TagDelete || r.Count != n {
		t.Fatalf("Execute(%.120q): Tag %v Count %d, want TagDelete Count %d", sql, r.Tag, r.Count, n)
	}
}

// failsAs runs one statement and requires an Err of kind E.
func failsAs[E error](t *testing.T, e *engine.Engine, sql string) {
	t.Helper()
	r := ex(t, e, sql)
	var target E
	if !errors.As(r.Err, &target) {
		t.Fatalf("Execute(%.120q): Err = %v (%T), want %T", sql, r.Err, r.Err, target)
	}
}

// --- acceptance 1: battery counts, a new table, a missing table ---

func TestRowCountBattery(t *testing.T) {
	rcMissing(t, engine.New(), "nope", "nope")

	e := battery(t)
	rcOK(t, e, "users", 4)
	rcOK(t, e, "cities", 3)
	rcOK(t, e, "orders", 4)
	rcOK(t, e, "USERS", 4)
	rcOK(t, e, "Users", 4)
	rcOK(t, e, "ORDERS", 4)
	rcMissing(t, e, "nope", "nope")
	rcMissing(t, e, "NOPE", "")

	exOK(t, e, "CREATE TABLE fresh (a INTEGER);")
	rcOK(t, e, "fresh", 0)
	rcOK(t, e, "FRESH", 0)
	rcAll(t, e, batteryCounts())

	// The same, with the battery's six lines run in one Execute call.
	e2 := engine.New()
	exOK(t, e2, batteryLines(t, 39, 44))
	rcAll(t, e2, batteryCounts())
	rcOK(t, e2, "USERS", 4)
}

// --- acceptance 2: INSERT grows the count by exactly n ---

func TestRowCountInsertGrowsByN(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT, c BOOLEAN);")
	rcOK(t, e, "t", 0)

	insertOK(t, e, "INSERT INTO t VALUES (1, 'x', true);", 1)
	rcOK(t, e, "t", 1)
	insertOK(t, e, "INSERT INTO t VALUES (2, 'y', false), (3, NULL, NULL), (NULL, NULL, NULL);", 3)
	rcOK(t, e, "t", 4)

	var vals []string
	for i := 0; i < 1000; i++ {
		vals = append(vals, fmt.Sprintf("(%d, %s, true)", 100+i, sqlText(bigText(i, 100))))
	}
	insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(vals, ", ")+";", 1000)
	rcOK(t, e, "t", 1004)

	insertOK(t, e, fmt.Sprintf("INSERT INTO t VALUES (5000, %s, true), (5001, %s, false);",
		sqlText(bigText(1, 100000)), sqlText(bigText(2, 100000))), 2)
	rcOK(t, e, "t", 1006)
	insertOK(t, e, fmt.Sprintf("INSERT INTO t VALUES (5002, %s, NULL);", sqlText(bigText(3, 100000))), 1)
	rcOK(t, e, "t", 1007)

	insertOK(t, e, "INSERT INTO t (a) VALUES (6000);", 1)
	rcOK(t, e, "t", 1008)
	insertOK(t, e, "INSERT INTO t (c, a) VALUES (true, 6001), (false, 6002);", 2)
	rcOK(t, e, "t", 1010)
	rcMatchesSelect(t, e, "t")

	// A one-row INSERT into another table leaves t.
	exOK(t, e, "CREATE TABLE u (a INTEGER);")
	insertOK(t, e, "INSERT INTO u VALUES (1);", 1)
	rcOK(t, e, "u", 1)
	rcOK(t, e, "t", 1010)
}

// --- acceptance 3: UPDATE never changes the count ---

func TestRowCountUpdateUnchanged(t *testing.T) {
	e := battery(t)
	updOK(t, e, "UPDATE users SET age = 1 WHERE id = 999;", 0)
	rcAll(t, e, batteryCounts())
	updOK(t, e, "UPDATE users SET age = 41 WHERE id = 3;", 1)
	rcAll(t, e, batteryCounts())
	updOK(t, e, "UPDATE users SET name = 'n' WHERE id >= 1;", 4)
	rcAll(t, e, batteryCounts())
	updOK(t, e, "UPDATE users SET age = NULL, city_id = 7;", 4)
	rcAll(t, e, batteryCounts())
	// age is NULL everywhere now, so this WHERE is UNKNOWN for every row.
	updOK(t, e, "UPDATE users SET name = 'q' WHERE age > 0;", 0)
	rcAll(t, e, batteryCounts())
	updOK(t, e, "UPDATE cities SET name = 'c';", 3)
	rcAll(t, e, batteryCounts())
	for tb := range batteryCounts() {
		rcMatchesSelect(t, e, tb)
	}
}

func TestRowCountUpdateForwardingUnchanged(t *testing.T) {
	const rows = 400
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	var vals []string
	for a := 0; a < rows; a++ {
		vals = append(vals, fmt.Sprintf("(%d, %s)", a, sqlText(bigText(a, 10))))
	}
	insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(vals, ", ")+";", rows)
	rcOK(t, e, "t", rows)

	long := sqlText(pattern(1000, 3))
	updOK(t, e, "UPDATE t SET b = "+long+" WHERE a >= 0;", rows)
	rcOK(t, e, "t", rows)
	rcMatchesSelect(t, e, "t")
	updOK(t, e, "UPDATE t SET b = "+long+" WHERE a >= 0;", rows)
	rcOK(t, e, "t", rows)
	updOK(t, e, "UPDATE t SET b = 'x';", rows)
	rcOK(t, e, "t", rows)
	rcMatchesSelect(t, e, "t")
	updOK(t, e, "UPDATE t SET b = "+long+";", rows)
	rcOK(t, e, "t", rows)
	updOK(t, e, "UPDATE t SET a = 7 WHERE a >= 200;", rows/2)
	rcOK(t, e, "t", rows)
	rcMatchesSelect(t, e, "t")
}

func TestRowCountUpdateSpilledTextUnchanged(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT, c INTEGER);")
	for a := 1; a <= 3; a++ {
		insertOK(t, e, fmt.Sprintf("INSERT INTO t VALUES (%d, %s, 0);", a, sqlText(bigText(a, 100000))), 1)
	}
	rcOK(t, e, "t", 3)
	updOK(t, e, "UPDATE t SET c = 7 WHERE a = 1;", 1)
	rcOK(t, e, "t", 3)
	for i, s := range []string{bigText(11, 100000), "short", bigText(12, 100000), ""} {
		updOK(t, e, fmt.Sprintf("UPDATE t SET b = %s WHERE a = 2;", sqlText(s)), 1)
		rcOK(t, e, "t", 3)
		if i%2 == 1 {
			rcMatchesSelect(t, e, "t")
		}
	}
	updOK(t, e, fmt.Sprintf("UPDATE t SET b = %s;", sqlText(bigText(13, 100000))), 3)
	rcOK(t, e, "t", 3)
	rcMatchesSelect(t, e, "t")
}

// --- acceptance 4: DELETE lowers the count by exactly k ---

func TestRowCountDeleteFallsByK(t *testing.T) {
	e := battery(t)
	delCount(t, e, "DELETE FROM users WHERE id = 999;", 0)
	rcAll(t, e, batteryCounts())
	delCount(t, e, "DELETE FROM orders WHERE id = 2;", 1)
	rcAll(t, e, map[string]int{"users": 4, "cities": 3, "orders": 3})

	// Ages 30, NULL, 40, 30: TRUE for Ada and Zoe, UNKNOWN for Ben.
	delCount(t, e, "DELETE FROM users WHERE age < 35;", 2)
	rcAll(t, e, map[string]int{"users": 2, "cities": 3, "orders": 3})
	// UNKNOWN for Ben, FALSE for Cy: nothing.
	delCount(t, e, "DELETE FROM users WHERE age <> 40;", 0)
	rcOK(t, e, "users", 2)
	rcMatchesSelect(t, e, "users")

	delCount(t, e, "DELETE FROM users;", 2)
	rcAll(t, e, map[string]int{"users": 0, "cities": 3, "orders": 3})
	delCount(t, e, "DELETE FROM users;", 0)
	rcOK(t, e, "users", 0)
	delCount(t, e, "DELETE FROM cities WHERE id >= 10;", 3)
	rcAll(t, e, map[string]int{"users": 0, "cities": 0, "orders": 3})

	// The count climbs again from 0.
	insertOK(t, e, batteryLine(t, 42), 4)
	rcOK(t, e, "users", 4)
	rcMatchesSelect(t, e, "users")
}

func TestRowCountDeleteForwardedRows(t *testing.T) {
	const rows = 400
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	var vals []string
	for a := 0; a < rows; a++ {
		vals = append(vals, fmt.Sprintf("(%d, %s)", a, sqlText(bigText(a, 10))))
	}
	insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(vals, ", ")+";", rows)
	updOK(t, e, "UPDATE t SET b = "+sqlText(pattern(1000, 5))+";", rows)
	rcOK(t, e, "t", rows)

	delCount(t, e, "DELETE FROM t WHERE a < 100;", 100)
	rcOK(t, e, "t", 300)
	rcMatchesSelect(t, e, "t")
	delCount(t, e, "DELETE FROM t WHERE a BETWEEN 100 AND 109 OR a = 399;", 11)
	rcOK(t, e, "t", 289)
	delCount(t, e, "DELETE FROM t;", 289)
	rcOK(t, e, "t", 0)
	rcMatchesSelect(t, e, "t")
}

func TestRowCountDeleteInsertRounds(t *testing.T) {
	const rows, half, rounds = 1000, 500, 5
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, g INTEGER, s TEXT);")
	ins := func(from, n, g int) string {
		var vals []string
		for i := 0; i < n; i++ {
			id := from + i
			vals = append(vals, fmt.Sprintf("(%d, %d, %s)", id, g, sqlText(bigText(id, 100))))
		}
		return "INSERT INTO t VALUES " + strings.Join(vals, ", ") + ";"
	}
	insertOK(t, e, ins(0, half, 0), half)
	insertOK(t, e, ins(half, half, 1), half)
	rcOK(t, e, "t", rows)
	next := rows
	for r := 0; r < rounds; r++ {
		g := r % 2
		delCount(t, e, fmt.Sprintf("DELETE FROM t WHERE g = %d;", g), half)
		rcOK(t, e, "t", half)
		insertOK(t, e, ins(next, half, g), half)
		next += half
		rcOK(t, e, "t", rows)
	}
	rcMatchesSelect(t, e, "t")
}

// --- acceptance 5: a failing statement leaves the count ---

func TestRowCountFailedInsertUnchanged(t *testing.T) {
	for _, empty := range []bool{false, true} {
		t.Run(fmt.Sprintf("empty=%v", empty), func(t *testing.T) {
			e := engine.New()
			exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
			exOK(t, e, wideDDL())
			want := 0
			if !empty {
				insertOK(t, e, "INSERT INTO t VALUES (1, 'a'), (2, 'b');", 2)
				pre, _ := sizedRow(t, 100, 300, 1)
				insertOK(t, e, "INSERT INTO w VALUES "+pre+";", 1)
				want = 2
			}
			wantW := want / 2

			failsAs[*dberr.TypeError](t, e, "INSERT INTO t VALUES (3, 'c'), (4, 'd'), ('x', 'e');")
			rcOK(t, e, "t", want)
			failsAs[*dberr.TypeError](t, e, "INSERT INTO t VALUES (3, 'c'), (4, 5);")
			rcOK(t, e, "t", want)
			failsAs[*dberr.BindError](t, e, "INSERT INTO t VALUES (3, 'c'), (4, 'd'), (5);")
			rcOK(t, e, "t", want)
			failsAs[*dberr.BindError](t, e, "INSERT INTO t VALUES (3, 'c'), (4, 'd', 6);")
			rcOK(t, e, "t", want)
			failsAs[*dberr.TypeError](t, e, "INSERT INTO t (b, a) VALUES ('c', 3), ('d', 'x');")
			rcOK(t, e, "t", want)

			for k := 2; k <= 3; k++ {
				var lits []string
				for i := 1; i < k; i++ {
					l, _ := sizedRow(t, int64(i), storage.MaxRowSize, i)
					lits = append(lits, l)
				}
				big, _ := sizedRow(t, 99, storage.MaxRowSize+1, 7)
				lits = append(lits, big)
				failsAs[*dberr.ExecError](t, e, "INSERT INTO w VALUES "+strings.Join(lits, ", ")+";")
				rcOK(t, e, "w", wantW)
			}
			rcOK(t, e, "t", want)

			// Valid statements still count exactly their rows afterwards.
			insertOK(t, e, "INSERT INTO t VALUES (7, 'g'), (8, 'h'), (9, 'i');", 3)
			rcOK(t, e, "t", want+3)
			post, _ := sizedRow(t, 200, storage.MaxRowSize, 3)
			insertOK(t, e, "INSERT INTO w VALUES "+post+";", 1)
			rcOK(t, e, "w", wantW+1)
			rcMatchesSelect(t, e, "t")
			rcMatchesSelect(t, e, "w")
		})
	}
}

func TestRowCountFailedUpdateUnchanged(t *testing.T) {
	c1 := pattern(storage.InlineTextSize, 99)
	e := engine.New()
	exOK(t, e, wideDDL())
	sizes := map[int64]int{0: 600, 1: 1000, 2: storage.MaxRowSize + 1, 3: storage.MaxRowSize - 1, 4: storage.MaxRowSize}
	var lits []string
	for id := int64(0); id <= 4; id++ {
		l, _, _ := wideUpdRow(t, id, sizes[id], int(id)*3, c1)
		lits = append(lits, l)
	}
	insertOK(t, e, "INSERT INTO w VALUES "+strings.Join(lits, ", ")+";", 5)
	rcOK(t, e, "w", 5)
	failsAs[*dberr.ExecError](t, e, "UPDATE w SET c1 = "+sqlText(c1)+" WHERE id >= 1;")
	rcOK(t, e, "w", 5)
	failsAs[*dberr.ExecError](t, e, "UPDATE w SET c1 = "+sqlText(c1)+";")
	rcOK(t, e, "w", 5)
	updOK(t, e, "UPDATE w SET c1 = "+sqlText(c1)+" WHERE id <> 2;", 4)
	rcOK(t, e, "w", 5)
	rcMatchesSelect(t, e, "w")

	b := battery(t)
	for _, c := range []struct {
		sql  string
		bind bool
	}{
		{"UPDATE users SET nope = 1;", true},
		{"UPDATE users SET age = 1 WHERE nope = 1;", true},
		{"UPDATE nope SET age = 1;", true},
		{"UPDATE users SET age = 'x';", false},
		{"UPDATE users SET age = 1 WHERE name = 1;", false},
		{"UPDATE users SET age = 1 WHERE age;", false},
	} {
		if c.bind {
			failsAs[*dberr.BindError](t, b, c.sql)
		} else {
			failsAs[*dberr.TypeError](t, b, c.sql)
		}
		rcAll(t, b, batteryCounts())
	}
}

func TestRowCountFailedDeleteUnchanged(t *testing.T) {
	e := battery(t)
	for _, c := range []struct {
		sql  string
		bind bool
	}{
		{"DELETE FROM users WHERE nope = 1;", true},
		{"DELETE FROM users WHERE u.id = 1;", true},
		{"DELETE FROM nope;", true},
		{"DELETE FROM users WHERE age > 'hi';", false},
		{"DELETE FROM users WHERE TRUE OR age = 'x';", false},
		{"DELETE FROM users WHERE name;", false},
	} {
		if c.bind {
			failsAs[*dberr.BindError](t, e, c.sql)
		} else {
			failsAs[*dberr.TypeError](t, e, c.sql)
		}
		rcAll(t, e, batteryCounts())
	}
	for tb := range batteryCounts() {
		rcMatchesSelect(t, e, tb)
	}
}

// --- acceptance 6: DDL ---

func TestRowCountAlterUnchanged(t *testing.T) {
	e := battery(t)
	exOK(t, e, "ALTER TABLE users ADD COLUMN c BOOLEAN;")
	rcAll(t, e, batteryCounts())
	exOK(t, e, "ALTER TABLE CITIES ADD COLUMN pop INTEGER;")
	rcAll(t, e, batteryCounts())
	insertOK(t, e, "INSERT INTO users VALUES (5, 'Eve', 22, 10, true);", 1)
	rcOK(t, e, "users", 5)
	insertOK(t, e, "INSERT INTO users (id) VALUES (6);", 1)
	rcOK(t, e, "users", 6)
	rcMatchesSelect(t, e, "users")
	delCount(t, e, "DELETE FROM users WHERE c IS NULL;", 5)
	rcOK(t, e, "users", 1)
}

func TestRowCountDropAndRecreate(t *testing.T) {
	e := battery(t)
	exOK(t, e, "DROP TABLE users;")
	rcMissing(t, e, "users", "users")
	rcMissing(t, e, "USERS", "")
	rcAll(t, e, map[string]int{"cities": 3, "orders": 4})

	exOK(t, e, "CREATE TABLE Users (id INTEGER, name TEXT);")
	rcOK(t, e, "users", 0)
	rcOK(t, e, "USERS", 0)
	insertOK(t, e, "INSERT INTO users VALUES (1, 'a'), (2, 'b');", 2)
	rcOK(t, e, "users", 2)
	rcMatchesSelect(t, e, "users")

	exOK(t, e, "DROP TABLE USERS;")
	rcMissing(t, e, "users", "users")
	exOK(t, e, "CREATE TABLE users (id INTEGER);")
	rcOK(t, e, "users", 0)
	rcAll(t, e, map[string]int{"cities": 3, "orders": 4})
}

func TestRowCountFailedCreate(t *testing.T) {
	e := battery(t)
	failsAs[*dberr.TypeError](t, e, "CREATE TABLE z (a FOO);")
	rcMissing(t, e, "z", "z")
	failsAs[*dberr.TypeError](t, e, "CREATE TABLE z (a INTEGER, b FOO);")
	rcMissing(t, e, "z", "z")
	rcAll(t, e, batteryCounts())

	// After a dropped table's failed re-creation the name is still missing.
	exOK(t, e, "DROP TABLE orders;")
	failsAs[*dberr.TypeError](t, e, "CREATE TABLE orders (a FOO);")
	rcMissing(t, e, "orders", "orders")

	// A CREATE of an existing name fails and leaves that table's count.
	r := ex(t, e, "CREATE TABLE users (a INTEGER);")
	if r.Err == nil {
		t.Fatalf("CREATE TABLE users: Err nil, want an error")
	}
	rcOK(t, e, "users", 4)
	rcOK(t, e, "cities", 3)
}

func TestRowCountOtherTablesUnchanged(t *testing.T) {
	e := battery(t)
	exOK(t, e, "DROP TABLE IF EXISTS nope;")
	rcAll(t, e, batteryCounts())
	rcMissing(t, e, "nope", "nope")

	steps := []struct {
		sql   string
		count int // users' count after the statement
	}{
		{"INSERT INTO users VALUES (5, 'Eve', 1, 1), (6, 'Fay', 2, 2);", 6},
		{"UPDATE users SET age = 9 WHERE id = 5;", 6},
		{"DELETE FROM users WHERE id BETWEEN 5 AND 6;", 4},
		{"ALTER TABLE users ADD COLUMN c INTEGER;", 4},
		{"DELETE FROM users;", 0},
		{"DROP TABLE users;", -1},
		{"CREATE TABLE users (a INTEGER);", 0},
	}
	for _, s := range steps {
		exOK(t, e, s.sql)
		if s.count < 0 {
			rcMissing(t, e, "users", "users")
		} else {
			rcOK(t, e, "users", s.count)
		}
		rcAll(t, e, map[string]int{"cities": 3, "orders": 4})
	}
	exOK(t, e, "DROP TABLE IF EXISTS cities;")
	rcMissing(t, e, "cities", "cities")
	rcAll(t, e, map[string]int{"users": 0, "orders": 4})
}

// --- acceptance 7: reads never change counts ---

func TestRowCountReadsUnchanged(t *testing.T) {
	e := battery(t)
	for _, q := range []string{
		"SELECT * FROM users;",
		"SELECT name FROM users WHERE age > 25;",
		"SELECT * FROM users ORDER BY age DESC;",
		"SELECT u.name, c.name FROM users u JOIN cities c ON u.city_id = c.id;",
		"SELECT * FROM users JOIN orders ON users.id = orders.user_id WHERE orders.total > 10 ORDER BY orders.total;",
		"SELECT * FROM users JOIN cities ON users.city_id = cities.id JOIN orders ON orders.user_id = users.id;",
		".plan SELECT * FROM users WHERE age > 25 ORDER BY name;",
		".plan SELECT name FROM cities WHERE id = 10;",
	} {
		exOK(t, e, q)
		rcAll(t, e, batteryCounts())
	}
	for _, q := range []string{"SELECT nope FROM users;", "SELECT * FROM users WHERE age = 'x';", "SELECT * FROM nope;"} {
		r := ex(t, e, q)
		if r.Err == nil {
			t.Fatalf("%s: Err nil, want an error", q)
		}
		rcAll(t, e, batteryCounts())
	}
}

// --- acceptance 8: one Execute call, each statement on its own (D-42) ---

func TestRowCountScriptEachStatement(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER);")
	rs := e.Execute("INSERT INTO t VALUES (1), (2); INSERT INTO t VALUES (3), ('x'); DELETE FROM t WHERE a = 1; UPDATE t SET a = 5;")
	if len(rs) != 4 {
		t.Fatalf("got %d results, want 4", len(rs))
	}
	var te *dberr.TypeError
	if rs[0].Err != nil || rs[2].Err != nil || rs[3].Err != nil || !errors.As(rs[1].Err, &te) {
		t.Fatalf("errors %v / %v / %v / %v, want nil / TypeError / nil / nil", rs[0].Err, rs[1].Err, rs[2].Err, rs[3].Err)
	}
	rcOK(t, e, "t", 1)
	rcMatchesSelect(t, e, "t")
}

// --- acceptance 9: a seeded random statement sequence ---

func TestRowCountRandomStatements(t *testing.T) {
	const stmts = 2000
	rng := rand.New(rand.NewSource(43))
	e := engine.New()
	exOK(t, e, "CREATE TABLE v (id INTEGER, s TEXT, b BOOLEAN);")
	exOK(t, e, wideDDL())
	big, _ := sizedRow(t, 99, storage.MaxRowSize+1, 7)
	next := 0
	size := map[string]int{"v": 0, "w": 0}

	id := func() string {
		if rng.Intn(8) == 0 {
			return "NULL"
		}
		next++
		return fmt.Sprint(next)
	}
	vRow := func() string {
		return fmt.Sprintf("(%s, %s, %s)", id(), sqlText(pattern(rng.Intn(40), next)), []string{"true", "false", "NULL"}[rng.Intn(3)])
	}
	wRow := func() string {
		vals := []string{id()}
		for i := 1; i <= 20; i++ {
			if i <= 3 {
				vals = append(vals, sqlText(pattern(rng.Intn(60), next+i)))
			} else {
				vals = append(vals, "''")
			}
		}
		return "(" + strings.Join(vals, ", ") + ")"
	}
	rows := func(f func() string, n int) string {
		var rs []string
		for i := 0; i < n; i++ {
			rs = append(rs, f())
		}
		return strings.Join(rs, ", ")
	}
	lo := func() int { return rng.Intn(next + 2) }
	where := func() string {
		a := lo()
		switch rng.Intn(5) {
		case 0:
			return fmt.Sprintf(" WHERE id BETWEEN %d AND %d", a, a+rng.Intn(8))
		case 1:
			return fmt.Sprintf(" WHERE id > %d", next-rng.Intn(6))
		case 2:
			return " WHERE id IS NULL"
		case 3:
			return fmt.Sprintf(" WHERE id = %d OR id < %d", a, rng.Intn(4))
		default:
			return fmt.Sprintf(" WHERE id <> %d AND id < %d", a, a+3)
		}
	}

	valid := func(tb string) string {
		k := rng.Intn(10)
		if size[tb] > 120 {
			k = 9
		}
		switch {
		case k < 4:
			if tb == "v" {
				if rng.Intn(4) == 0 {
					return fmt.Sprintf("INSERT INTO v (b, id) VALUES (true, %s), (NULL, %s);", id(), id())
				}
				return "INSERT INTO v VALUES " + rows(vRow, 1+rng.Intn(4)) + ";"
			}
			if rng.Intn(4) == 0 {
				return fmt.Sprintf("INSERT INTO w (id, c5) VALUES (%s, 'cl');", id())
			}
			return "INSERT INTO w VALUES " + rows(wRow, 1+rng.Intn(4)) + ";"
		case k < 6:
			col := map[string]string{"v": "s", "w": "c2"}[tb]
			val := sqlText(pattern(rng.Intn(200), next))
			if rng.Intn(6) == 0 {
				return fmt.Sprintf("UPDATE %s SET %s = %s;", tb, col, val)
			}
			return fmt.Sprintf("UPDATE %s SET %s = %s%s;", tb, col, val, where())
		default:
			if rng.Intn(40) == 0 {
				return "DELETE FROM " + tb + ";"
			}
			return "DELETE FROM " + tb + where() + ";"
		}
	}
	failing := func(tb string) string {
		good := map[string]func() string{"v": vRow, "w": wRow}[tb]
		switch rng.Intn(9) {
		case 0: // wrong type in the last row
			if tb == "v" {
				return "INSERT INTO v VALUES " + joinRows(rows(vRow, rng.Intn(3)), "('x', 's', true)") + ";"
			}
			return "INSERT INTO w (id, c1) VALUES (1, 'a'), (2, 3);"
		case 1: // wrong number of values in the last row
			return "INSERT INTO " + tb + " VALUES " + rows(good, 1+rng.Intn(3)) + ", (1, 'a');"
		case 2: // unknown column
			return "INSERT INTO " + tb + " (id, nope) VALUES (1, 2);"
		case 3:
			return "UPDATE " + tb + " SET nope = 1" + where() + ";"
		case 4:
			return "DELETE FROM " + tb + " WHERE nope = 1;"
		case 5: // mistyped WHERE
			return "DELETE FROM " + tb + " WHERE id = 'x';"
		case 6:
			return "UPDATE " + tb + " SET id = 1 WHERE id > 'x';"
		case 7: // mistyped SET
			return "UPDATE " + tb + " SET id = 'x'" + where() + ";"
		default: // a row of MaxRowSize+1 bytes after valid ones
			return "INSERT INTO w VALUES " + joinRows(rows(wRow, rng.Intn(3)), big) + ";"
		}
	}

	fails := 0
	for i := 0; i < stmts; i++ {
		tb := []string{"v", "w"}[rng.Intn(2)]
		bad := rng.Intn(5) == 0
		var sql string
		if bad {
			sql = failing(tb)
			fails++
		} else {
			sql = valid(tb)
		}
		r := ex(t, e, sql)
		if bad && r.Err == nil {
			t.Fatalf("stmt %d %.200q: Err nil, want an error", i, sql)
		}
		if !bad && r.Err != nil {
			t.Fatalf("stmt %d %.200q: unexpected error %v", i, sql, r.Err)
		}
		for _, name := range []string{"v", "w"} {
			want := len(selectAll(t, e, name).Rows)
			n, err := e.RowCount(name)
			if err != nil || n != want {
				t.Fatalf("after stmt %d %.200q: RowCount(%q) = %d, %v; SELECT * gives %d rows", i, sql, name, n, err, want)
			}
			size[name] = want
		}
	}
	if fails < stmts/8 || fails > stmts/3 {
		t.Fatalf("%d of %d statements were built to fail, want about one in five", fails, stmts)
	}
}

// joinRows appends last to a possibly empty, comma-separated list of rows.
func joinRows(list, last string) string {
	if list == "" {
		return last
	}
	return list + ", " + last
}

// --- acceptance 10: concurrency (D-41) and separate engines ---

func TestRowCountConcurrent(t *testing.T) {
	const rows, writers, rounds, readers, group = 300, 2, 25, 4, 10
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, g INTEGER, s TEXT);")
	var vals []string
	for id := 0; id < rows; id++ {
		vals = append(vals, fmt.Sprintf("(%d, 0, %s)", id, sqlText(bigText(id, 100))))
	}
	insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(vals, ", ")+";", rows)
	rcOK(t, e, "t", rows)

	var wg sync.WaitGroup
	done := make(chan struct{})
	errs := make(chan string, 1000)
	report := func(format string, args ...any) {
		select {
		case errs <- fmt.Sprintf(format, args...):
		default:
		}
	}
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for r := 0; r < rounds; r++ {
				g := 1 + w*rounds + r
				var ins []string
				for i := 0; i < group; i++ {
					ins = append(ins, fmt.Sprintf("(%d, %d, 'w')", 10000+g*group+i, g))
				}
				rs := e.Execute("INSERT INTO t VALUES " + strings.Join(ins, ", ") + ";")
				if len(rs) != 1 || rs[0].Err != nil || rs[0].Count != group {
					report("writer %d round %d insert: %+v", w, r, rs)
				}
				rs = e.Execute(fmt.Sprintf("DELETE FROM t WHERE g = %d;", g))
				if len(rs) != 1 || rs[0].Err != nil || rs[0].Count != group {
					report("writer %d round %d delete: %+v", w, r, rs)
				}
			}
		}(w)
	}
	var rg sync.WaitGroup
	for r := 0; r < readers; r++ {
		rg.Add(1)
		go func(r int) {
			defer rg.Done()
			for {
				n, err := e.RowCount("t")
				if err != nil || n < rows || n > rows+writers*group || (n-rows)%group != 0 {
					report("reader %d: RowCount = %d, %v, want %d plus a multiple of %d", r, n, err, rows, group)
				}
				rs := e.Execute("SELECT * FROM t;")
				if len(rs) != 1 || rs[0].Err != nil || len(rs[0].Rows) < rows || (len(rs[0].Rows)-rows)%group != 0 {
					report("reader %d: SELECT gave %d results", r, len(rs))
				}
				if n, err := e.RowCount("T"); err != nil || (n-rows)%group != 0 {
					report("reader %d: RowCount(T) = %d, %v", r, n, err)
				}
				select {
				case <-done:
					return
				default:
				}
			}
		}(r)
	}
	wg.Wait()
	close(done)
	rg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
	rcOK(t, e, "t", rows)
	rcMatchesSelect(t, e, "t")
}

func TestRowCountEnginesIndependent(t *testing.T) {
	e1, e2 := engine.New(), engine.New()
	exOK(t, e1, "CREATE TABLE t (a INTEGER);")
	exOK(t, e2, "CREATE TABLE t (a INTEGER);")
	insertOK(t, e1, "INSERT INTO t VALUES (1), (2), (3);", 3)
	rcOK(t, e1, "t", 3)
	rcOK(t, e2, "t", 0)
	insertOK(t, e2, "INSERT INTO t VALUES (1);", 1)
	delCount(t, e1, "DELETE FROM t WHERE a = 1;", 1)
	rcOK(t, e1, "t", 2)
	rcOK(t, e2, "t", 1)
	exOK(t, e1, "CREATE TABLE only1 (a INTEGER);")
	rcMissing(t, e2, "only1", "only1")
	exOK(t, e2, "DROP TABLE t;")
	rcOK(t, e1, "t", 2)
	rcMissing(t, e2, "t", "t")
}
