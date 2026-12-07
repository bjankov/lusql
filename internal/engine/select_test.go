package engine_test

import (
	"fmt"
	"strings"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// --- helpers (Step 32) ---

// selectOK runs one SELECT and requires Tag TagSelect and Err nil.
func selectOK(t *testing.T, e *engine.Engine, sql string) engine.Result {
	t.Helper()
	r := ex(t, e, sql)
	if r.Err != nil {
		t.Fatalf("Execute(%.80q): unexpected error %v", sql, r.Err)
	}
	if r.Tag != engine.TagSelect {
		t.Fatalf("Execute(%.80q): Tag = %v, want TagSelect", sql, r.Tag)
	}
	return r
}

// selectErr runs one SELECT and requires Tag TagSelect and an Err of kind E
// whose Error() is msg.
func selectErr[E error](t *testing.T, e *engine.Engine, sql, msg string) {
	t.Helper()
	r := ex(t, e, sql)
	if r.Err == nil {
		t.Fatalf("Execute(%.80q): Err nil, want %q", sql, msg)
	}
	wantErr[E](t, r, engine.TagSelect, msg)
}

// battery returns an engine with battery lines 39–44 run: users, cities and
// orders with their rows.
func battery(t *testing.T) *engine.Engine {
	t.Helper()
	e := engine.New()
	for n := 39; n <= 44; n++ {
		exOK(t, e, batteryLine(t, n))
	}
	return e
}

// batteryLines returns lines from..to (1-based, inclusive) of the battery,
// joined by newlines.
func batteryLines(t *testing.T, from, to int) string {
	t.Helper()
	var lines []string
	for n := from; n <= to; n++ {
		lines = append(lines, batteryLine(t, n))
	}
	return strings.Join(lines, "\n")
}

// The users rows of battery line 42, by column.
var (
	uAda = []value.Value{I(1), S("Ada"), I(30), I(10)}
	uBen = []value.Value{I(2), S("Ben"), N, I(10)}
	uCy  = []value.Value{I(3), S("Cy"), I(40), I(20)}
	uZoe = []value.Value{I(1000), S("Zoe"), I(30), N}
)

// project picks the given column positions of each row.
func project(rows [][]value.Value, idx ...int) [][]value.Value {
	out := make([][]value.Value, len(rows))
	for i, r := range rows {
		p := make([]value.Value, len(idx))
		for j, k := range idx {
			p[j] = r[k]
		}
		out[i] = p
	}
	return out
}

func usersRows() [][]value.Value { return [][]value.Value{uAda, uBen, uCy, uZoe} }

const (
	cID = iota
	cName
	cAge
	cCity
)

// --- acceptance 1: SELECT age, name ---

func TestSelectColumnsBattery(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT age, name FROM users;")
	wantColumns(t, r.Columns, "age", "name")
	wantRows(t, r.Rows,
		row(I(30), S("Ada")), row(N, S("Ben")), row(I(40), S("Cy")), row(I(30), S("Zoe")))
}

func TestSelectSingleColumnEachPosition(t *testing.T) {
	e := battery(t)
	for i, name := range []string{"id", "name", "age", "city_id"} {
		r := selectOK(t, e, "SELECT "+name+" FROM users;")
		wantColumns(t, r.Columns, name)
		wantRows(t, r.Rows, project(usersRows(), i)...)
	}
}

func TestSelectColumnsAnyCase(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "select AGE, Name from USERS;")
	wantColumns(t, r.Columns, "age", "name")
	wantRows(t, r.Rows, project(usersRows(), cAge, cName)...)
}

// --- acceptance 2: repeated and reordered columns ---

func TestSelectRepeatedColumn(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT name, id, name FROM users;")
	wantColumns(t, r.Columns, "name", "id", "name")
	wantRows(t, r.Rows,
		row(S("Ada"), I(1), S("Ada")), row(S("Ben"), I(2), S("Ben")),
		row(S("Cy"), I(3), S("Cy")), row(S("Zoe"), I(1000), S("Zoe")))
}

func TestSelectReversedAndRepeated(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT city_id, age, name, id FROM users;")
	wantColumns(t, r.Columns, "city_id", "age", "name", "id")
	wantRows(t, r.Rows, project(usersRows(), cCity, cAge, cName, cID)...)

	r = selectOK(t, e, "SELECT age, age, age FROM users;")
	wantColumns(t, r.Columns, "age", "age", "age")
	wantRows(t, r.Rows, project(usersRows(), cAge, cAge, cAge)...)

	r = selectOK(t, e, "SELECT id, name, age, city_id, id FROM users;")
	wantColumns(t, r.Columns, "id", "name", "age", "city_id", "id")
	wantRows(t, r.Rows, project(usersRows(), cID, cName, cAge, cCity, cID)...)
}

func TestSelectOtherTable(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT name FROM cities;")
	wantColumns(t, r.Columns, "name")
	wantRows(t, r.Rows, row(S("Zagreb")), row(S("Split")), row(S("Rijeka")))
	r = selectOK(t, e, "SELECT total, user_id FROM orders;")
	wantColumns(t, r.Columns, "total", "user_id")
	wantRows(t, r.Rows, row(I(50), I(1)), row(I(20), I(1)), row(I(99), I(3)), row(I(5), I(1000)))
}

// --- acceptance 3: qualified columns and aliases ---

func TestSelectQualifiedByTableName(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT users.name FROM users;")
	wantColumns(t, r.Columns, "name")
	wantRows(t, r.Rows, project(usersRows(), cName)...)

	r = selectOK(t, e, "SELECT USERS.Name, users.age FROM Users;")
	wantColumns(t, r.Columns, "name", "age")
	wantRows(t, r.Rows, project(usersRows(), cName, cAge)...)
}

func TestSelectQualifiedByAlias(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT u.name, U.AGE FROM Users u;")
	wantColumns(t, r.Columns, "name", "age")
	wantRows(t, r.Rows, project(usersRows(), cName, cAge)...)

	r = selectOK(t, e, "SELECT u.name FROM users U;")
	wantColumns(t, r.Columns, "name")
	wantRows(t, r.Rows, project(usersRows(), cName)...)
}

func TestSelectMixedQualifiedAndBare(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT id, u.name, age, u.id FROM users u;")
	wantColumns(t, r.Columns, "id", "name", "age", "id")
	wantRows(t, r.Rows, project(usersRows(), cID, cName, cAge, cID)...)

	r = selectOK(t, e, "SELECT city_id, users.id FROM users;")
	wantColumns(t, r.Columns, "city_id", "id")
	wantRows(t, r.Rows, project(usersRows(), cCity, cID)...)
}

func TestSelectStarWithAlias(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT * FROM users u;")
	wantColumns(t, r.Columns, "id", "name", "age", "city_id")
	wantRows(t, r.Rows, usersRows()...)
}

func TestSelectAliasSameAsTableName(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT users.name FROM users users;")
	wantColumns(t, r.Columns, "name")
	wantRows(t, r.Rows, project(usersRows(), cName)...)
}

// --- acceptance 4: unknown qualifiers ---

func TestSelectTableNameAfterAlias(t *testing.T) {
	e := battery(t)
	selectErr[*dberr.BindError](t, e, "SELECT users.name FROM users u;",
		`bind error: unknown table or alias "users"`)
	selectErr[*dberr.BindError](t, e, "SELECT USERS.NAME FROM users U;",
		`bind error: unknown table or alias "users"`)
	// The bare column and the alias still work in the same FROM.
	r := selectOK(t, e, "SELECT name FROM users u;")
	wantColumns(t, r.Columns, "name")
	wantRows(t, r.Rows, project(usersRows(), cName)...)
}

func TestSelectUnknownQualifier(t *testing.T) {
	e := battery(t)
	selectErr[*dberr.BindError](t, e, "SELECT x.name FROM users;",
		`bind error: unknown table or alias "x"`)
	selectErr[*dberr.BindError](t, e, "SELECT X.name FROM users;",
		`bind error: unknown table or alias "x"`)
	// Another table that exists is still not in scope.
	selectErr[*dberr.BindError](t, e, "SELECT cities.name FROM users;",
		`bind error: unknown table or alias "cities"`)
	selectErr[*dberr.BindError](t, e, "SELECT x.name FROM users u;",
		`bind error: unknown table or alias "x"`)
	// A wrong qualifier is reported even when the column is unknown too.
	selectErr[*dberr.BindError](t, e, "SELECT x.nope FROM users;",
		`bind error: unknown table or alias "x"`)
	selectErr[*dberr.BindError](t, e, "SELECT users.nope FROM users u;",
		`bind error: unknown table or alias "users"`)
}

// --- acceptance 5: unknown columns ---

func TestSelectUnknownColumnBatteryLine216(t *testing.T) {
	e := battery(t)
	selectErr[*dberr.BindError](t, e, batteryLine(t, 216), `bind error: column "nope" does not exist`)
}

func TestSelectUnknownColumnFolded(t *testing.T) {
	e := battery(t)
	selectErr[*dberr.BindError](t, e, "SELECT u.NOPE FROM users u;", `bind error: column "u.nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT U.nope FROM users u;", `bind error: column "u.nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT NoPe FROM users;", `bind error: column "nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT users.nope FROM users;", `bind error: column "users.nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT Users.Nope FROM USERS;", `bind error: column "users.nope" does not exist`)
	// A column of another table isn't one of users'.
	selectErr[*dberr.BindError](t, e, "SELECT total FROM users;", `bind error: column "total" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT u.total FROM users u;", `bind error: column "u.total" does not exist`)
	// The table name or alias is not a column.
	selectErr[*dberr.BindError](t, e, "SELECT users FROM users;", `bind error: column "users" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT u FROM users u;", `bind error: column "u" does not exist`)
}

func TestSelectUnknownColumnAfterValidOnes(t *testing.T) {
	e := battery(t)
	selectErr[*dberr.BindError](t, e, "SELECT id, name, age, city_id, nope FROM users;",
		`bind error: column "nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT u.id, u.nope2 FROM users u;",
		`bind error: column "u.nope2" does not exist`)
}

// --- acceptance 6: unknown table, and the leftmost error ---

func TestSelectUnknownTableBatteryLine217(t *testing.T) {
	e := battery(t)
	selectErr[*dberr.BindError](t, e, batteryLine(t, 217), `bind error: table "nope" does not exist`)
}

func TestSelectUnknownTableBeforeColumns(t *testing.T) {
	e := battery(t)
	selectErr[*dberr.BindError](t, e, "SELECT nope FROM nope;", `bind error: table "nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT x.a FROM nope;", `bind error: table "nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT n.a, b FROM NOPE n;", `bind error: table "nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT * FROM nope u;", `bind error: table "nope" does not exist`)
	// A column the missing table would plausibly have, and one that exists elsewhere.
	selectErr[*dberr.BindError](t, e, "SELECT name FROM nope;", `bind error: table "nope" does not exist`)
	// On an empty engine too.
	selectErr[*dberr.BindError](t, engine.New(), "SELECT a FROM t;", `bind error: table "t" does not exist`)
}

func TestSelectLeftmostErrorWins(t *testing.T) {
	e := battery(t)
	selectErr[*dberr.BindError](t, e, "SELECT x.a, nope FROM users;", `bind error: unknown table or alias "x"`)
	selectErr[*dberr.BindError](t, e, "SELECT nope, x.a FROM users;", `bind error: column "nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT name, nope1, nope2 FROM users;", `bind error: column "nope1" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT u.nope, x.a FROM users u;", `bind error: column "u.nope" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT id, users.a, u.b FROM users u;", `bind error: unknown table or alias "users"`)
	selectErr[*dberr.BindError](t, e, "SELECT id, u.b, users.a FROM users u;", `bind error: column "u.b" does not exist`)
}

// --- acceptance 7: shared names ---

func TestSelectColumnTableAndAliasShareName(t *testing.T) {
	e := engine.New()
	rs := e.Execute("CREATE TABLE t (t INTEGER); INSERT INTO t VALUES (7); SELECT t, t.t FROM t;")
	if len(rs) != 3 {
		t.Fatalf("got %d results, want 3", len(rs))
	}
	for i, r := range rs {
		checkErrShape(t, r)
		if r.Err != nil {
			t.Fatalf("result %d: unexpected error %v", i, r.Err)
		}
	}
	if rs[2].Tag != engine.TagSelect {
		t.Fatalf("Tag = %v, want TagSelect", rs[2].Tag)
	}
	wantColumns(t, rs[2].Columns, "t", "t")
	wantRows(t, rs[2].Rows, row(I(7), I(7)))

	r := selectOK(t, e, "SELECT t.t FROM t t;")
	wantColumns(t, r.Columns, "t")
	wantRows(t, r.Rows, row(I(7)))
}

func TestSelectAliasNamedAfterOtherTable(t *testing.T) {
	e := battery(t)
	r := selectOK(t, e, "SELECT cities.name FROM users cities;")
	wantColumns(t, r.Columns, "name")
	wantRows(t, r.Rows, project(usersRows(), cName)...)

	// cities.id resolves to users.id through the alias, not to cities.
	r = selectOK(t, e, "SELECT cities.id, cities.age FROM users cities;")
	wantColumns(t, r.Columns, "id", "age")
	wantRows(t, r.Rows, project(usersRows(), cID, cAge)...)

	// The real name of the aliased table is out of scope.
	selectErr[*dberr.BindError](t, e, "SELECT users.name FROM users cities;",
		`bind error: unknown table or alias "users"`)
	// A column cities has but users lacks is unknown through the alias.
	selectErr[*dberr.BindError](t, e, "SELECT cities.total FROM users cities;",
		`bind error: column "cities.total" does not exist`)
}

// --- acceptance 8: joins (Phase 4) ---

func TestSelectJoinBatteryLines112To142(t *testing.T) {
	e := battery(t)
	rs := e.Execute(batteryLines(t, 112, 142))
	if len(rs) != 8 {
		t.Fatalf("got %d results, want 8", len(rs))
	}
	for i, r := range rs {
		checkErrShape(t, r)
		if r.Tag != engine.TagSelect {
			t.Errorf("result %d: Tag = %v, want TagSelect", i, r.Tag)
		}
		wantErr[*dberr.ExecError](t, r, engine.TagSelect, "exec error: joins are not supported yet")
	}
}

func TestSelectJoinBatteryLine215(t *testing.T) {
	e := battery(t)
	selectErr[*dberr.ExecError](t, e, batteryLine(t, 215), "exec error: joins are not supported yet")
}

func TestSelectJoinBeforeBinding(t *testing.T) {
	e := battery(t)
	for _, sql := range []string{
		"SELECT nope FROM nope JOIN x ON a = b;",
		"SELECT * FROM nope JOIN x ON a = b;",
		"SELECT x.a FROM users JOIN nope ON a = b;",
		"SELECT nope FROM users u JOIN cities c ON u.city_id = c.id;",
		"SELECT u.name FROM users u JOIN cities c ON u.city_id = c.id;",
		"SELECT * FROM users JOIN cities ON 1 = 'x';",
		"SELECT * FROM users u JOIN cities c ON u.city_id = c.id JOIN nope n ON n.a = u.id;",
	} {
		selectErr[*dberr.ExecError](t, e, sql, "exec error: joins are not supported yet")
	}
	selectErr[*dberr.ExecError](t, engine.New(), "SELECT nope FROM nope JOIN x ON a = b;",
		"exec error: joins are not supported yet")
}

// --- acceptance 9: ALTER and DROP/CREATE rebind (D-13) ---

func TestSelectAfterAlterAddColumn(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 'x'), (2, NULL);", 2)
	selectErr[*dberr.BindError](t, e, "SELECT c FROM t;", `bind error: column "c" does not exist`)
	exOK(t, e, "ALTER TABLE t ADD COLUMN c BOOLEAN;")

	r := selectOK(t, e, "SELECT c FROM t;")
	wantColumns(t, r.Columns, "c")
	wantRows(t, r.Rows, row(N), row(N))

	insertOK(t, e, "INSERT INTO t VALUES (3, 'y', true), (4, 'z', false);", 2)
	r = selectOK(t, e, "SELECT c, a, t.b FROM t;")
	wantColumns(t, r.Columns, "c", "a", "b")
	wantRows(t, r.Rows,
		row(N, I(1), S("x")), row(N, I(2), N),
		row(B(true), I(3), S("y")), row(B(false), I(4), S("z")))
}

func TestSelectSameTextAfterDropAndCreate(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 'x');", 1)
	const q = "SELECT b FROM t;"
	r := selectOK(t, e, q)
	wantColumns(t, r.Columns, "b")
	wantRows(t, r.Rows, row(S("x")))

	exOK(t, e, "DROP TABLE t;")
	selectErr[*dberr.BindError](t, e, q, `bind error: table "t" does not exist`)

	// b moves to position 0 and changes type; a is gone.
	exOK(t, e, "CREATE TABLE t (b BOOLEAN, z INTEGER);")
	r = selectOK(t, e, q)
	wantColumns(t, r.Columns, "b")
	wantRows(t, r.Rows)
	insertOK(t, e, "INSERT INTO t VALUES (true, 5);", 1)
	r = selectOK(t, e, q)
	wantColumns(t, r.Columns, "b")
	wantRows(t, r.Rows, row(B(true)))
	selectErr[*dberr.BindError](t, e, "SELECT a FROM t;", `bind error: column "a" does not exist`)
	r = selectOK(t, e, "SELECT z, b FROM t;")
	wantColumns(t, r.Columns, "z", "b")
	wantRows(t, r.Rows, row(I(5), B(true)))
}

func TestSelectRebindsWithinOneScript(t *testing.T) {
	e := engine.New()
	rs := e.Execute("CREATE TABLE t (a INTEGER); INSERT INTO t VALUES (1); SELECT c FROM t; " +
		"ALTER TABLE t ADD COLUMN c TEXT; SELECT c FROM t;")
	if len(rs) != 5 {
		t.Fatalf("got %d results, want 5", len(rs))
	}
	checkErrShape(t, rs[2])
	wantErr[*dberr.BindError](t, rs[2], engine.TagSelect, `bind error: column "c" does not exist`)
	if rs[4].Err != nil || rs[4].Tag != engine.TagSelect {
		t.Fatalf("last SELECT: Tag %v Err %v, want TagSelect and nil", rs[4].Tag, rs[4].Err)
	}
	wantColumns(t, rs[4].Columns, "c")
	wantRows(t, rs[4].Rows, row(N))
}

// --- acceptance 10: many pages, large TEXT, empty table ---

func bigText(i, n int) string {
	p := fmt.Sprintf("%04d:", i)
	if n <= len(p) {
		return p[:n]
	}
	return p + pattern(n-len(p), i)
}

func TestSelectManyRowsAndLargeText(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT, c BOOLEAN);")
	const total = 1000
	var wantB, wantBA [][]value.Value
	for start := 0; start < total; start += 100 {
		var vals []string
		for i := start; i < start+100; i++ {
			var b value.Value
			switch {
			case i == 0 || i == 500 || i == 999:
				b = S(bigText(i, 100000))
			case i == 1:
				b = S("")
			case i == 2:
				b = N
			default:
				b = S(bigText(i, 5+(i*37)%300))
			}
			lit := "NULL"
			if b.Kind == value.KindText {
				lit = sqlText(b.S)
			}
			vals = append(vals, fmt.Sprintf("(%d, %s, %t)", i, lit, i%2 == 0))
			wantB = append(wantB, row(b))
			wantBA = append(wantBA, row(b, I(int64(i))))
		}
		insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(vals, ", ")+";", 100)
	}

	r := selectOK(t, e, "SELECT b FROM t;")
	wantColumns(t, r.Columns, "b")
	if len(r.Rows) != total {
		t.Fatalf("got %d rows, want %d", len(r.Rows), total)
	}
	wantRows(t, r.Rows, wantB...)

	r = selectOK(t, e, "SELECT b, a FROM t x;")
	wantColumns(t, r.Columns, "b", "a")
	wantRows(t, r.Rows, wantBA...)
}

func TestSelectEmptyTable(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	r := selectOK(t, e, "SELECT a FROM t;")
	wantColumns(t, r.Columns, "a")
	if len(r.Rows) != 0 {
		t.Fatalf("Rows = %v, want none", r.Rows)
	}
	r = selectOK(t, e, "SELECT b, x.a, b FROM t x;")
	wantColumns(t, r.Columns, "b", "a", "b")
	if len(r.Rows) != 0 {
		t.Fatalf("Rows = %v, want none", r.Rows)
	}
	// Binding still happens on an empty table.
	selectErr[*dberr.BindError](t, e, "SELECT c FROM t;", `bind error: column "c" does not exist`)
	selectErr[*dberr.BindError](t, e, "SELECT t.a FROM t x;", `bind error: unknown table or alias "t"`)
}
