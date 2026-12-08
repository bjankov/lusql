package engine_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// --- helpers (Step 37) ---

// delOK runs one DELETE and requires Tag TagDelete, Err nil and Count n.
func delOK(t *testing.T, e *engine.Engine, sql string, n int) {
	t.Helper()
	r := ex(t, e, sql)
	if r.Err != nil {
		t.Fatalf("Execute(%.120q): unexpected error %v", sql, r.Err)
	}
	if r.Tag != engine.TagDelete {
		t.Fatalf("Execute(%.120q): Tag = %v, want TagDelete", sql, r.Tag)
	}
	if r.Count != n {
		t.Fatalf("Execute(%.120q): Count = %d, want %d", sql, r.Count, n)
	}
}

// delErr runs one DELETE on e and requires Tag TagDelete and an Err of kind
// E whose Error() is msg. Every table named in tables must hold exactly the
// rows it held before (nothing deleted).
func delErr[E error](t *testing.T, e *engine.Engine, sql, msg string, tables ...string) {
	t.Helper()
	before := map[string][][]value.Value{}
	for _, tb := range tables {
		before[tb] = selectAll(t, e, tb).Rows
	}
	r := ex(t, e, sql)
	if r.Err == nil {
		t.Fatalf("Execute(%.120q): Err nil, want %q", sql, msg)
	}
	wantErr[E](t, r, engine.TagDelete, msg)
	for _, tb := range tables {
		wantRows(t, selectAll(t, e, tb).Rows, before[tb]...)
	}
}

// --- acceptance 1: battery DELETE lines ---

func TestDeleteBatteryLine177(t *testing.T) {
	e := battery(t)
	insertOK(t, e, batteryLine(t, 175), 1)
	usersAre(t, e, uAda, uBen, uCy, uZoe, row(I(4), S("Dee"), I(22), I(20)))
	delOK(t, e, batteryLine(t, 177), 1)
	usersAre(t, e, uAda, uBen, uCy, uZoe)
	whereUsers(t, e, "id = 4")
	whereUsers(t, e, "name = 'Dee'")
	othersUnchanged(t, e)
}

func TestDeleteBatteryLine177AfterUpdate176(t *testing.T) {
	e := battery(t)
	insertOK(t, e, batteryLine(t, 175), 1)
	updOK(t, e, batteryLine(t, 176), 1)
	delOK(t, e, batteryLine(t, 177), 1)
	usersAre(t, e, uAda, uBen, uCy, uZoe)
	othersUnchanged(t, e)
}

func TestDeleteBatteryLine179NoMatch(t *testing.T) {
	e := battery(t)
	delOK(t, e, batteryLine(t, 179), 0)
	usersAre(t, e, uAda, uBen, uCy, uZoe)
	othersUnchanged(t, e)
}

func TestDeleteBatteryLine187Then188(t *testing.T) {
	e := battery(t)
	delOK(t, e, batteryLine(t, 187), 1)
	r := whereRows(t, e, batteryLine(t, 188))
	wantColumns(t, r.Columns, "id", "name", "age", "city_id")
	usersAre(t, e, uAda, uBen, uZoe)
	othersUnchanged(t, e)
}

func TestDeleteBatteryLine226Then227(t *testing.T) {
	e := battery(t)
	delOK(t, e, batteryLine(t, 226), 4)
	r := ex(t, e, batteryLine(t, 227))
	if r.Err != nil || r.Tag != engine.TagSelect {
		t.Fatalf("line 227: Tag %v Err %v, want TagSelect and nil", r.Tag, r.Err)
	}
	wantColumns(t, r.Columns, "id", "name", "age", "city_id")
	if len(r.Rows) != 0 || r.Count != 0 {
		t.Fatalf("line 227: %d rows, Count %d, want 0", len(r.Rows), r.Count)
	}
	usersAre(t, e)
	wantSchema(t, e, "users", usersCols)
	othersUnchanged(t, e)
}

// TestDeleteBatterySection6Then9 runs section 6 in order, then lines 226–227.
func TestDeleteBatterySection6Then9(t *testing.T) {
	e := battery(t)
	insertOK(t, e, batteryLine(t, 175), 1)
	updOK(t, e, batteryLine(t, 176), 1)
	delOK(t, e, batteryLine(t, 177), 1)
	updOK(t, e, batteryLine(t, 178), 0)
	delOK(t, e, batteryLine(t, 179), 0)
	insertOK(t, e, batteryLine(t, 180), 1)
	updOK(t, e, batteryLine(t, 181), 1)
	insertOK(t, e, batteryLine(t, 182), 1)
	updOK(t, e, batteryLine(t, 183), 4)
	updOK(t, e, batteryLine(t, 184), 1)
	whereRows(t, e, batteryLine(t, 185), uCy)
	whereRows(t, e, batteryLine(t, 186), row(I(1000), S("Zed"), I(31), N))
	delOK(t, e, batteryLine(t, 187), 1)
	whereRows(t, e, batteryLine(t, 188))
	usersAre(t, e, uAda, uBen,
		row(I(1000), S("Zed"), I(31), N),
		row(I(2), S("x"), N, I(10)),
		row(I(5), S("Eve"), N, N))
	delOK(t, e, batteryLine(t, 226), 5)
	whereRows(t, e, batteryLine(t, 227))
	usersAre(t, e)
	wantSchema(t, e, "users", usersCols)
	wantRows(t, selectAll(t, e, "cities").Rows, cZagreb, cSplit, cRijeka)
}

// --- acceptance 2: UNKNOWN keeps the row ---

func TestDeleteWhereNotEqualKeepsNull(t *testing.T) {
	e := battery(t)
	delOK(t, e, "DELETE FROM users WHERE age <> 30;", 1)
	usersAre(t, e, uAda, uBen, uZoe)
}

func TestDeleteWhereOrWithUnknown(t *testing.T) {
	e := battery(t)
	delOK(t, e, "DELETE FROM users WHERE age > 35 OR city_id = 10;", 3)
	usersAre(t, e, uZoe)
}

func TestDeleteWhereNull(t *testing.T) {
	for _, cond := range []string{"NULL", "age = NULL", "NULL = NULL", "age <> NULL", "NULL OR FALSE", "NULL AND TRUE", "FALSE", "city_id > NULL OR age = NULL"} {
		t.Run(cond, func(t *testing.T) {
			e := battery(t)
			delOK(t, e, "DELETE FROM users WHERE "+cond+";", 0)
			usersAre(t, e, uAda, uBen, uCy, uZoe)
		})
	}
}

func TestDeleteWhereIsNull(t *testing.T) {
	e := battery(t)
	delOK(t, e, "DELETE FROM users WHERE age IS NULL;", 1)
	usersAre(t, e, uAda, uCy, uZoe)
	e = battery(t)
	delOK(t, e, "DELETE FROM users WHERE city_id IS NOT NULL;", 3)
	usersAre(t, e, uZoe)
}

func TestDeleteWhereEqualsTwoRows(t *testing.T) {
	e := battery(t)
	delOK(t, e, "DELETE FROM users WHERE age = 30;", 2)
	usersAre(t, e, uBen, uCy)
	othersUnchanged(t, e)
}

func TestDeleteWhereTrueMatchesAll(t *testing.T) {
	e := battery(t)
	delOK(t, e, "DELETE FROM users WHERE TRUE;", 4)
	usersAre(t, e)
	othersUnchanged(t, e)
}

func TestDeleteWhereBetweenAndOr(t *testing.T) {
	e := battery(t)
	delOK(t, e, "DELETE FROM users WHERE age BETWEEN 30 AND 39 AND name <> 'Zoe' OR id = 3;", 2)
	usersAre(t, e, uBen, uZoe)
}

// --- acceptance 3: DELETE without WHERE ---

func TestDeleteNoWhereKeepsTable(t *testing.T) {
	e := typedUsers(t)
	before, err := e.Table("users")
	if err != nil {
		t.Fatalf("Table: %v", err)
	}
	delOK(t, e, "DELETE FROM users;", 6)
	wantSchema(t, e, "users", before.Columns)
	r := selectAll(t, e, "users")
	wantColumns(t, r.Columns, "id", "name", "age", "city_id", "c")
	if len(r.Rows) != 0 || r.Count != 0 {
		t.Fatalf("SELECT *: %d rows, Count %d, want 0", len(r.Rows), r.Count)
	}
	othersUnchanged(t, e)

	insertOK(t, e, "INSERT INTO users VALUES (7, 'Gus', 9, 10, TRUE), (8, 'Hal', NULL, NULL, NULL);", 2)
	wantRows(t, selectAll(t, e, "users").Rows, row(I(7), S("Gus"), I(9), I(10), B(true)), row(I(8), S("Hal"), N, N, N))
	whereRows(t, e, "SELECT name FROM users WHERE id = 7;", row(S("Gus")))
	delOK(t, e, "DELETE FROM users;", 2)
	usersAreEmptyC(t, e)
}

func usersAreEmptyC(t *testing.T, e *engine.Engine) {
	t.Helper()
	r := selectAll(t, e, "users")
	wantColumns(t, r.Columns, "id", "name", "age", "city_id", "c")
	wantRows(t, r.Rows)
}

func TestDeleteEmptyTableAndRepeated(t *testing.T) {
	e := usersBattery(t)
	delOK(t, e, "DELETE FROM users;", 0)
	delOK(t, e, "DELETE FROM users WHERE id = 1;", 0)
	delOK(t, e, "DELETE FROM users WHERE TRUE;", 0)
	usersAre(t, e)

	e = battery(t)
	delOK(t, e, "DELETE FROM users WHERE city_id = 10;", 2)
	delOK(t, e, "DELETE FROM users WHERE city_id = 10;", 0)
	usersAre(t, e, uCy, uZoe)
	delOK(t, e, "DELETE FROM users;", 2)
	delOK(t, e, "DELETE FROM users;", 0)
	delOK(t, e, "DELETE FROM users WHERE id IS NULL OR id IS NOT NULL;", 0)
	usersAre(t, e)
	wantSchema(t, e, "users", usersCols)
}

func TestDeleteOnlyTouchesNamedTable(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE a (x INTEGER); CREATE TABLE b (x INTEGER);")
	insertOK(t, e, "INSERT INTO a VALUES (1), (2);", 2)
	insertOK(t, e, "INSERT INTO b VALUES (1), (2);", 2)
	delOK(t, e, "DELETE FROM a WHERE x = 1;", 1)
	wantRows(t, selectAll(t, e, "a").Rows, row(I(2)))
	wantRows(t, selectAll(t, e, "b").Rows, row(I(1)), row(I(2)))
	delOK(t, e, "DELETE FROM b;", 2)
	wantRows(t, selectAll(t, e, "a").Rows, row(I(2)))
	wantRows(t, selectAll(t, e, "b").Rows)
	delOK(t, e, "DELETE FROM A;", 1)
	wantRows(t, selectAll(t, e, "a").Rows)
}

// --- acceptance 4: bind errors delete nothing ---

func TestDeleteBindErrors(t *testing.T) {
	const noTable = `bind error: table "nope" does not exist`
	for _, c := range []struct {
		name, sql, msg string
	}{
		{"missing table", "DELETE FROM nope;", noTable},
		{"missing table upper", "DELETE FROM NOPE WHERE id = 1;", noTable},
		{"missing table before mistyped where", "DELETE FROM nope WHERE age > 'hi';", noTable},
		{"missing table before unknown column", "DELETE FROM nope WHERE nope = 1;", noTable},
		{"unknown column", "DELETE FROM users WHERE nope = 1;", nopeMsg},
		{"unknown column upper", "DELETE FROM users WHERE NOPE IS NULL;", nopeMsg},
		{"unknown column nested", "DELETE FROM users WHERE id = 1 AND (age > 2 OR nope IS NULL);", nopeMsg},
		{"unknown column before type error", "DELETE FROM users WHERE nope = 1 AND age > 'hi';", nopeMsg},
		{"unknown qualified column", "DELETE FROM users WHERE users.nope = 1;", `bind error: column "users.nope" does not exist`},
		{"unknown qualifier", "DELETE FROM users WHERE u.id = 1;", `bind error: unknown table or alias "u"`},
		{"other table qualifier", "DELETE FROM users WHERE orders.id = 1;", `bind error: unknown table or alias "orders"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := battery(t)
			delErr[*dberr.BindError](t, e, c.sql, c.msg, "users", "cities", "orders")
			usersAre(t, e, uAda, uBen, uCy, uZoe)
			delOK(t, e, "DELETE FROM users WHERE id = 3;", 1)
			usersAre(t, e, uAda, uBen, uZoe)
		})
	}
}

func TestDeleteBindErrorsOnEmptyTable(t *testing.T) {
	for _, c := range []struct {
		sql, msg string
	}{
		{"DELETE FROM nope WHERE age > 'hi';", `bind error: table "nope" does not exist`},
		{"DELETE FROM users WHERE nope = 1;", nopeMsg},
		{"DELETE FROM users WHERE u.id = 1;", `bind error: unknown table or alias "u"`},
	} {
		t.Run(c.sql, func(t *testing.T) {
			delErr[*dberr.BindError](t, usersBattery(t), c.sql, c.msg, "users")
		})
	}
}

func TestDeleteWhereQualifiedByTableName(t *testing.T) {
	e := battery(t)
	delOK(t, e, "DELETE FROM users WHERE users.id = 1;", 1)
	usersAre(t, e, uBen, uCy, uZoe)
	delOK(t, e, "DELETE FROM users WHERE USERS.ID = 3 OR Users.age IS NULL;", 2)
	usersAre(t, e, uZoe)
}

func TestDeleteWhereTypeErrors(t *testing.T) {
	for _, c := range []struct {
		name, sql, msg string
	}{
		{"compare mismatch", "DELETE FROM users WHERE age > 'hi';", cmpMsg("INTEGER", "TEXT")},
		{"where not boolean", "DELETE FROM users WHERE age;", argMsg("WHERE", "INTEGER")},
		{"dead branch", "DELETE FROM users WHERE FALSE AND age > 'hi';", cmpMsg("INTEGER", "TEXT")},
		{"where text", "DELETE FROM users WHERE name;", argMsg("WHERE", "TEXT")},
		{"where literal", "DELETE FROM users WHERE 1;", argMsg("WHERE", "INTEGER")},
		{"and operand", "DELETE FROM users WHERE c AND age;", argMsg("AND", "INTEGER")},
		{"or operand", "DELETE FROM users WHERE name OR c;", argMsg("OR", "TEXT")},
		{"text left", "DELETE FROM users WHERE 'hi' < age;", cmpMsg("TEXT", "INTEGER")},
		{"between bound", "DELETE FROM users WHERE age BETWEEN 1 AND 'z';", cmpMsg("INTEGER", "TEXT")},
		{"bool vs int", "DELETE FROM users WHERE c = 1;", cmpMsg("BOOLEAN", "INTEGER")},
		{"type error before unknown column", "DELETE FROM users WHERE age > 'hi' AND nope = 1;", cmpMsg("INTEGER", "TEXT")},
		{"true or mistyped", "DELETE FROM users WHERE TRUE OR age = 'x';", cmpMsg("INTEGER", "TEXT")},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := typedUsers(t)
			delErr[*dberr.TypeError](t, e, c.sql, c.msg, "users", "cities", "orders")
			wantRows(t, selectAll(t, e, "users").Rows, uAdaC, uBenC, uCyC, uZoeC, uEveC, uFayC)
			delErr[*dberr.TypeError](t, typedUsersEmpty(t), c.sql, c.msg, "users")
		})
	}
}

// The battery fixture itself (no c column) gives the same TypeErrors.
func TestDeleteWhereTypeErrorsBatteryFixture(t *testing.T) {
	for _, c := range []struct {
		sql, msg string
	}{
		{"DELETE FROM users WHERE age > 'hi';", cmpMsg("INTEGER", "TEXT")},
		{"DELETE FROM users WHERE age;", argMsg("WHERE", "INTEGER")},
		{"DELETE FROM users WHERE FALSE AND age > 'hi';", cmpMsg("INTEGER", "TEXT")},
	} {
		t.Run(c.sql, func(t *testing.T) {
			e := battery(t)
			delErr[*dberr.TypeError](t, e, c.sql, c.msg, "users", "cities", "orders")
			usersAre(t, e, uAda, uBen, uCy, uZoe)
			delErr[*dberr.TypeError](t, usersBattery(t), c.sql, c.msg, "users")
		})
	}
}

func TestDeleteWhereWellTypedAccepted(t *testing.T) {
	e := typedUsers(t)
	delOK(t, e, "DELETE FROM users WHERE c;", 1)
	wantRows(t, selectAll(t, e, "users").Rows, uAdaC, uBenC, uCyC, uZoeC, uFayC)
	delOK(t, e, "DELETE FROM users WHERE c = FALSE OR NULL;", 1)
	wantRows(t, selectAll(t, e, "users").Rows, uAdaC, uBenC, uCyC, uZoeC)
	delOK(t, e, "DELETE FROM users WHERE NULL BETWEEN 1 AND 'x' OR id = NULL OR age IS NULL;", 1)
	wantRows(t, selectAll(t, e, "users").Rows, uAdaC, uCyC, uZoeC)
}

// --- acceptance 5: many pages and slot reuse (D-17) ---

func TestDeleteManyPagesSlotReuse(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, g INTEGER, s TEXT);")
	live := map[int64]int64{} // id → g
	next := int64(0)
	insert := func(n int) {
		t.Helper()
		for done := 0; done < n; {
			k := min(100, n-done)
			var vals []string
			for i := 0; i < k; i++ {
				id := next
				next++
				live[id] = id % 2
				vals = append(vals, fmt.Sprintf("(%d, %d, %s)", id, id%2, sqlText(bigText(int(id), 100))))
			}
			insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(vals, ", ")+";", k)
			done += k
		}
	}
	check := func(step string) {
		t.Helper()
		r := selectAll(t, e, "t")
		wantColumns(t, r.Columns, "id", "g", "s")
		if len(r.Rows) != len(live) || r.Count != len(live) {
			t.Fatalf("%s: %d rows (Count %d), want %d", step, len(r.Rows), r.Count, len(live))
		}
		var want [][]value.Value
		for id, g := range live {
			want = append(want, row(I(id), I(g), S(bigText(int(id), 100))))
		}
		wantRows(t, r.Rows, want...)
	}
	del := func(g int64) {
		t.Helper()
		n := 0
		for id, gg := range live {
			if gg == g {
				delete(live, id)
				n++
			}
		}
		delOK(t, e, fmt.Sprintf("DELETE FROM t WHERE g = %d;", g), n)
	}

	insert(1000)
	check("initial")
	delOK(t, e, "DELETE FROM t WHERE g = 0;", 500)
	for id, g := range live {
		if g == 0 {
			delete(live, id)
		}
	}
	check("after first delete")
	insert(500)
	check("after first insert")
	for round := 0; round < 5; round++ {
		del(int64(round % 2))
		check(fmt.Sprintf("round %d delete", round))
		insert(500)
		check(fmt.Sprintf("round %d insert", round))
	}
}

// --- acceptance 6: spilled TEXT (D-22) ---

func TestDeleteSpilledText(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	live := map[int64]string{}
	put := func(a int64, s string) {
		t.Helper()
		insertOK(t, e, fmt.Sprintf("INSERT INTO t VALUES (%d, %s);", a, sqlText(s)), 1)
		live[a] = s
	}
	check := func(step string) {
		t.Helper()
		var want [][]value.Value
		for a, s := range live {
			want = append(want, row(I(a), S(s)))
		}
		r := selectAll(t, e, "t")
		if len(r.Rows) != len(want) {
			t.Fatalf("%s: %d rows, want %d", step, len(r.Rows), len(want))
		}
		wantRows(t, r.Rows, want...)
	}
	for a := int64(1); a <= 8; a++ {
		put(a, bigText(int(a), 100000))
	}
	// Row 9 differs from row 2 only in its last byte.
	v2 := live[2]
	put(9, v2[:len(v2)-1]+string(rune(v2[len(v2)-1]^1)))
	check("initial")

	delOK(t, e, "DELETE FROM t WHERE a = 1 OR a = 4 OR a = 6;", 3)
	delete(live, 1)
	delete(live, 4)
	delete(live, 6)
	check("after deleting three")

	delOK(t, e, "DELETE FROM t WHERE b = "+sqlText(v2)+";", 1)
	delete(live, 2)
	check("after deleting by whole value")

	for a := int64(10); a <= 13; a++ {
		put(a, bigText(int(a)+50, 100000))
	}
	check("after new inserts")

	delOK(t, e, "DELETE FROM t;", len(live))
	live = map[int64]string{}
	check("after deleting all")
	for a := int64(20); a <= 24; a++ {
		put(a, bigText(int(a)+90, 100000))
	}
	put(25, "short")
	check("after inserting again")
	delOK(t, e, "DELETE FROM t WHERE a >= 22;", 4)
	for a := int64(22); a <= 25; a++ {
		delete(live, a)
	}
	check("final")
}

// --- acceptance 7: forwarded rows (D-16) ---

func TestDeleteForwardedRows(t *testing.T) {
	for _, n := range []int{1000, 250} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			const rows = 400
			e := engine.New()
			exOK(t, e, "CREATE TABLE t (a INTEGER, g INTEGER, b TEXT);")
			var vals []string
			for a := 0; a < rows; a++ {
				vals = append(vals, fmt.Sprintf("(%d, %d, %s)", a, a%2, sqlText(bigText(a, 10))))
			}
			insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(vals, ", ")+";", rows)
			long := func(a int64) string { return fmt.Sprintf("%04d:", a) + pattern(n-5, int(a)) }
			// Grow each row to its own long value, one statement per group of
			// 50 so the values differ (most rows move and leave a forward).
			for lo := 0; lo < rows; lo += 50 {
				var stmts []string
				for a := lo; a < lo+50; a++ {
					stmts = append(stmts, fmt.Sprintf("UPDATE t SET b = %s WHERE a = %d;", sqlText(long(int64(a))), a))
				}
				for i, r := range e.Execute(strings.Join(stmts, "\n")) {
					if r.Err != nil || r.Count != 1 {
						t.Fatalf("grow a=%d: Count %d Err %v", lo+i, r.Count, r.Err)
					}
				}
			}
			survivors := func(b func(a int64) string) [][]value.Value {
				var want [][]value.Value
				for a := int64(1); a < rows; a += 2 {
					want = append(want, row(I(a), I(1), S(b(a))))
				}
				return want
			}
			delOK(t, e, "DELETE FROM t WHERE g = 0;", rows/2)
			wantRows(t, selectAll(t, e, "t").Rows, survivors(long)...)
			whereRows(t, e, "SELECT a FROM t WHERE g = 0;")
			whereRows(t, e, "SELECT b FROM t WHERE a = 7;", row(S(long(7))))

			updOK(t, e, "UPDATE t SET b = 'y';", rows/2)
			wantRows(t, selectAll(t, e, "t").Rows, survivors(func(int64) string { return "y" })...)

			var more []string
			var want [][]value.Value
			want = append(want, survivors(func(int64) string { return "y" })...)
			for a := int64(rows); a < rows+200; a++ {
				more = append(more, fmt.Sprintf("(%d, 2, %s)", a, sqlText(long(a))))
				want = append(want, row(I(a), I(2), S(long(a))))
			}
			insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(more, ", ")+";", 200)
			wantRows(t, selectAll(t, e, "t").Rows, want...)

			// Grow the survivors again and delete them: only the new rows stay.
			updOK(t, e, "UPDATE t SET b = "+sqlText(pattern(n, 5))+" WHERE g = 1;", rows/2)
			delOK(t, e, "DELETE FROM t WHERE g = 1;", rows/2)
			wantRows(t, selectAll(t, e, "t").Rows, want[rows/2:]...)
		})
	}
}

// --- acceptance 8: deleted rows are gone for every later statement ---

func TestDeletedRowsAreGone(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 10), (2, 20), (1, 11), (3, 30);", 4)
	delOK(t, e, "DELETE FROM t WHERE a = 1;", 2)
	updOK(t, e, "UPDATE t SET b = 0 WHERE a = 1;", 0)
	delOK(t, e, "DELETE FROM t WHERE a = 1;", 0)
	whereRows(t, e, "SELECT * FROM t WHERE a = 1;")
	wantRows(t, selectAll(t, e, "t").Rows, row(I(2), I(20)), row(I(3), I(30)))
	updOK(t, e, "UPDATE t SET b = 5;", 2)
	wantRows(t, selectAll(t, e, "t").Rows, row(I(2), I(5)), row(I(3), I(5)))

	insertOK(t, e, "INSERT INTO t VALUES (1, 10), (1, 11);", 2)
	wantRows(t, selectAll(t, e, "t").Rows, row(I(2), I(5)), row(I(3), I(5)), row(I(1), I(10)), row(I(1), I(11)))
	whereRows(t, e, "SELECT b FROM t WHERE a = 1;", row(I(10)), row(I(11)))
	updOK(t, e, "UPDATE t SET b = 0 WHERE a = 1;", 2)
	whereRows(t, e, "SELECT b FROM t WHERE a = 1;", row(I(0)), row(I(0)))
	delOK(t, e, "DELETE FROM t WHERE a = 1;", 2)
	wantRows(t, selectAll(t, e, "t").Rows, row(I(2), I(5)), row(I(3), I(5)))
}

// --- acceptance 9: rows written before ALTER (D-18) ---

func TestDeleteAfterAlterAddColumn(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 'x'), (2, 'y'), (3, 'z');", 3)
	exOK(t, e, "ALTER TABLE t ADD COLUMN c BOOLEAN;")
	insertOK(t, e, "INSERT INTO t VALUES (4, 'w', FALSE), (5, 'v', TRUE);", 2)
	delOK(t, e, "DELETE FROM t WHERE c IS NULL;", 3)
	r := selectAll(t, e, "t")
	wantColumns(t, r.Columns, "a", "b", "c")
	wantRows(t, r.Rows, row(I(4), S("w"), B(false)), row(I(5), S("v"), B(true)))
	delOK(t, e, "DELETE FROM t WHERE c IS NULL;", 0)
	delOK(t, e, "DELETE FROM t WHERE c;", 1)
	wantRows(t, selectAll(t, e, "t").Rows, row(I(4), S("w"), B(false)))
}

func TestDeleteAfterAlterExplicitNullKept(t *testing.T) {
	// A row given c = NULL explicitly also has c IS NULL.
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1), (2);", 2)
	exOK(t, e, "ALTER TABLE t ADD COLUMN c BOOLEAN;")
	insertOK(t, e, "INSERT INTO t VALUES (3, NULL), (4, TRUE);", 2)
	delOK(t, e, "DELETE FROM t WHERE c = TRUE OR a = 1;", 2)
	wantRows(t, selectAll(t, e, "t").Rows, row(I(2), N), row(I(3), N))
	delOK(t, e, "DELETE FROM t WHERE c IS NULL;", 2)
	wantRows(t, selectAll(t, e, "t").Rows)
}

// --- acceptance 10: concurrent DELETEs and SELECTs (D-41) ---

func TestDeleteConcurrentWithSelect(t *testing.T) {
	const rows, writers, rounds, readers, group = 300, 2, 25, 4, 10
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, g INTEGER, s TEXT);")
	var vals []string
	for id := 0; id < rows; id++ {
		vals = append(vals, fmt.Sprintf("(%d, 0, %s)", id, sqlText(bigText(id, 100))))
	}
	insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(vals, ", ")+";", rows)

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
				if len(rs) != 1 || rs[0].Err != nil || rs[0].Tag != engine.TagDelete || rs[0].Count != group {
					report("writer %d round %d delete: %+v", w, r, rs)
				}
			}
		}(w)
	}
	check := func(who string, rs []engine.Result) {
		if len(rs) != 1 || rs[0].Err != nil {
			report("%s: %+v", who, rs)
			return
		}
		r := rs[0]
		if r.Count != len(r.Rows) || r.Count < rows || (r.Count-rows)%group != 0 {
			report("%s: Count %d, len(Rows) %d, want %d plus a multiple of %d", who, r.Count, len(r.Rows), rows, group)
			return
		}
		seen := map[int64]int{}
		groups := map[int64]int{}
		for _, rw := range r.Rows {
			if len(rw) != 3 || rw[0].Kind != value.KindInt || rw[1].Kind != value.KindInt {
				report("%s: bad row %s", who, showRow(rw))
				return
			}
			if rw[1].I == 0 {
				if rw[2] != value.Text(bigText(int(rw[0].I), 100)) {
					report("%s: bad row %s", who, showRow(rw))
					return
				}
				seen[rw[0].I]++
			} else {
				groups[rw[1].I]++
			}
		}
		for id := int64(0); id < rows; id++ {
			if seen[id] != 1 {
				report("%s: id %d seen %d times", who, id, seen[id])
				return
			}
		}
		for g, n := range groups {
			if n != group {
				report("%s: group %d has %d rows, want %d", who, g, n, group)
				return
			}
		}
	}
	var rg sync.WaitGroup
	for r := 0; r < readers; r++ {
		rg.Add(1)
		go func(r int) {
			defer rg.Done()
			for {
				check(fmt.Sprintf("reader %d", r), e.Execute("SELECT * FROM t;"))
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
	final := selectAll(t, e, "t")
	if len(final.Rows) != rows {
		t.Fatalf("final: %d rows, want %d", len(final.Rows), rows)
	}
	check("final", []engine.Result{final})
}

// --- acceptance 11: autocommit per statement, binding per execution (D-13, D-42) ---

func TestDeleteScriptEachStatementAtomic(t *testing.T) {
	const script = "DELETE FROM t WHERE a = 1; DELETE FROM t WHERE a = 'x'; DELETE FROM t WHERE a = 2;"
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 10), (2, 20), (3, 30), (1, 40);", 4)
	rs := e.Execute(script)
	if len(rs) != 3 {
		t.Fatalf("%d results, want 3", len(rs))
	}
	for i, r := range rs {
		checkErrShape(t, r)
		if r.Tag != engine.TagDelete {
			t.Fatalf("result %d: Tag = %v, want TagDelete", i, r.Tag)
		}
	}
	if rs[0].Err != nil || rs[0].Count != 2 || rs[2].Err != nil || rs[2].Count != 1 {
		t.Fatalf("results 0 and 2: %+v, %+v; want Err nil and Counts 2, 1", rs[0], rs[2])
	}
	wantErr[*dberr.TypeError](t, rs[1], engine.TagDelete, cmpMsg("INTEGER", "TEXT"))
	wantRows(t, selectAll(t, e, "t").Rows, row(I(3), I(30)))

	// The same text binds to the new schema (D-13).
	exOK(t, e, "DROP TABLE t;")
	exOK(t, e, "CREATE TABLE t (b INTEGER, a TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 'x'), (2, 'y'), (3, 'x');", 3)
	rs = e.Execute(script)
	if len(rs) != 3 {
		t.Fatalf("%d results, want 3", len(rs))
	}
	wantErr[*dberr.TypeError](t, rs[0], engine.TagDelete, cmpMsg("TEXT", "INTEGER"))
	if rs[1].Err != nil || rs[1].Tag != engine.TagDelete || rs[1].Count != 2 {
		t.Fatalf("result 1: %+v, want TagDelete Count 2", rs[1])
	}
	wantErr[*dberr.TypeError](t, rs[2], engine.TagDelete, cmpMsg("TEXT", "INTEGER"))
	r := selectAll(t, e, "t")
	wantColumns(t, r.Columns, "b", "a")
	wantRows(t, r.Rows, row(I(2), S("y")))

	exOK(t, e, "DROP TABLE t;")
	exOK(t, e, "CREATE TABLE t (z INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1);", 1)
	rs = e.Execute(script)
	if len(rs) != 3 {
		t.Fatalf("%d results, want 3", len(rs))
	}
	for _, r := range rs {
		wantErr[*dberr.BindError](t, r, engine.TagDelete, `bind error: column "a" does not exist`)
	}
	wantRows(t, selectAll(t, e, "t").Rows, row(I(1)))

	exOK(t, e, "DROP TABLE t;")
	rs = e.Execute(script)
	if len(rs) != 3 {
		t.Fatalf("%d results, want 3", len(rs))
	}
	for _, r := range rs {
		wantErr[*dberr.BindError](t, r, engine.TagDelete, `bind error: table "t" does not exist`)
	}
}

func TestDeleteSeesAlterInSameScript(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1), (2), (3);", 3)
	rs := e.Execute("DELETE FROM t WHERE c; ALTER TABLE t ADD COLUMN c BOOLEAN; UPDATE t SET c = TRUE WHERE a = 2; DELETE FROM t WHERE c; DELETE FROM t WHERE c IS NULL AND a = 1;")
	if len(rs) != 5 {
		t.Fatalf("%d results, want 5", len(rs))
	}
	wantErr[*dberr.BindError](t, rs[0], engine.TagDelete, `bind error: column "c" does not exist`)
	if rs[1].Err != nil || rs[2].Err != nil || rs[2].Count != 1 {
		t.Fatalf("results 1, 2: %+v, %+v", rs[1], rs[2])
	}
	for _, i := range []int{3, 4} {
		if rs[i].Err != nil || rs[i].Tag != engine.TagDelete || rs[i].Count != 1 {
			t.Fatalf("result %d: %+v, want TagDelete Count 1", i, rs[i])
		}
	}
	wantRows(t, selectAll(t, e, "t").Rows, row(I(3), N))
}

// DELETE then INSERT in one script: each statement sees the earlier ones.
func TestDeleteThenInsertSameScript(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1), (2);", 2)
	rs := e.Execute("DELETE FROM t; INSERT INTO t VALUES (3); DELETE FROM t WHERE a = 1; DELETE FROM t WHERE a = 3; INSERT INTO t VALUES (4);")
	if len(rs) != 5 {
		t.Fatalf("%d results, want 5", len(rs))
	}
	want := []int{2, 1, 0, 1, 1}
	for i, r := range rs {
		if r.Err != nil || r.Count != want[i] {
			t.Fatalf("result %d: %+v, want Count %d", i, r, want[i])
		}
	}
	wantRows(t, selectAll(t, e, "t").Rows, row(I(4)))
}
