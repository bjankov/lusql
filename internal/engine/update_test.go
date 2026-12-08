package engine_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// --- helpers (Step 36) ---

// updOK runs one UPDATE and requires Tag TagUpdate, Err nil and Count n.
func updOK(t *testing.T, e *engine.Engine, sql string, n int) {
	t.Helper()
	r := ex(t, e, sql)
	if r.Err != nil {
		t.Fatalf("Execute(%.120q): unexpected error %v", sql, r.Err)
	}
	if r.Tag != engine.TagUpdate {
		t.Fatalf("Execute(%.120q): Tag = %v, want TagUpdate", sql, r.Tag)
	}
	if r.Count != n {
		t.Fatalf("Execute(%.120q): Count = %d, want %d", sql, r.Count, n)
	}
}

// updErr runs one UPDATE on e and requires Tag TagUpdate and an Err of kind
// E whose Error() is msg. Every table named in tables must hold exactly the
// rows it held before (D-09: no partial mutation).
func updErr[E error](t *testing.T, e *engine.Engine, sql, msg string, tables ...string) {
	t.Helper()
	before := map[string][][]value.Value{}
	for _, tb := range tables {
		before[tb] = selectAll(t, e, tb).Rows
	}
	r := ex(t, e, sql)
	if r.Err == nil {
		t.Fatalf("Execute(%.120q): Err nil, want %q", sql, msg)
	}
	wantErr[E](t, r, engine.TagUpdate, msg)
	for _, tb := range tables {
		wantRows(t, selectAll(t, e, tb).Rows, before[tb]...)
	}
}

// usersAre requires SELECT * FROM users to give exactly want (multiset).
func usersAre(t *testing.T, e *engine.Engine, want ...[]value.Value) {
	t.Helper()
	r := selectAll(t, e, "users")
	wantColumns(t, r.Columns, "id", "name", "age", "city_id")
	wantRows(t, r.Rows, want...)
}

var (
	cZagreb = []value.Value{I(10), S("Zagreb")}
	cSplit  = []value.Value{I(20), S("Split")}
	cRijeka = []value.Value{I(30), S("Rijeka")}
	o1      = []value.Value{I(1), I(1), I(50)}
	o2      = []value.Value{I(2), I(1), I(20)}
	o3      = []value.Value{I(3), I(3), I(99)}
	o4      = []value.Value{I(4), I(1000), I(5)}
)

// othersUnchanged requires cities and orders to hold battery line 43–44's rows.
func othersUnchanged(t *testing.T, e *engine.Engine) {
	t.Helper()
	wantRows(t, selectAll(t, e, "cities").Rows, cZagreb, cSplit, cRijeka)
	wantRows(t, selectAll(t, e, "orders").Rows, o1, o2, o3, o4)
}

// --- acceptance 1: battery UPDATE lines ---

func TestUpdateBatteryLine176(t *testing.T) {
	e := battery(t)
	insertOK(t, e, batteryLine(t, 175), 1)
	updOK(t, e, batteryLine(t, 176), 1)
	usersAre(t, e, uAda, uBen, uCy, uZoe, row(I(4), S("Dee"), I(23), I(20)))
	othersUnchanged(t, e)
}

func TestUpdateBatteryLine178NoMatch(t *testing.T) {
	e := battery(t)
	updOK(t, e, batteryLine(t, 178), 0)
	usersAre(t, e, uAda, uBen, uCy, uZoe)
	othersUnchanged(t, e)
}

func TestUpdateBatteryLine181SameValue(t *testing.T) {
	e := battery(t)
	updOK(t, e, batteryLine(t, 181), 1)
	usersAre(t, e, uAda, uBen, uCy, uZoe)
	othersUnchanged(t, e)
}

func TestUpdateBatteryLine183NoWhere(t *testing.T) {
	e := battery(t)
	updOK(t, e, batteryLine(t, 183), 4)
	wantRows(t, selectAll(t, e, "orders").Rows,
		row(I(1), I(1), I(0)), row(I(2), I(1), I(0)), row(I(3), I(3), I(0)), row(I(4), I(1000), I(0)))
	usersAre(t, e, uAda, uBen, uCy, uZoe)
	wantRows(t, selectAll(t, e, "cities").Rows, cZagreb, cSplit, cRijeka)
}

func TestUpdateBatteryLine184TwoAssignments(t *testing.T) {
	e := battery(t)
	updOK(t, e, batteryLine(t, 184), 1)
	usersAre(t, e, uAda, uBen, uCy, row(I(1000), S("Zed"), I(31), N))
	othersUnchanged(t, e)
}

// TestUpdateBatterySection6Sequence runs section 6's INSERT and UPDATE
// lines in order (DELETE is Step 37) on one engine.
func TestUpdateBatterySection6Sequence(t *testing.T) {
	e := battery(t)
	insertOK(t, e, batteryLine(t, 175), 1)
	updOK(t, e, batteryLine(t, 176), 1)
	updOK(t, e, batteryLine(t, 178), 0)
	insertOK(t, e, batteryLine(t, 180), 1)
	updOK(t, e, batteryLine(t, 181), 1)
	insertOK(t, e, batteryLine(t, 182), 1)
	updOK(t, e, batteryLine(t, 183), 4)
	updOK(t, e, batteryLine(t, 184), 1)
	usersAre(t, e, uAda, uBen, uCy,
		row(I(1000), S("Zed"), I(31), N),
		row(I(4), S("Dee"), I(23), I(20)),
		row(I(2), S("x"), N, I(10)),
		row(I(5), S("Eve"), N, N))
	whereUsers(t, e, "age = 31", row(I(1000), S("Zed"), I(31), N))
	whereUsers(t, e, "id = 2", uBen, row(I(2), S("x"), N, I(10)))
	wantRows(t, selectAll(t, e, "orders").Rows,
		row(I(1), I(1), I(0)), row(I(2), I(1), I(0)), row(I(3), I(3), I(0)), row(I(4), I(1000), I(0)))
}

// --- acceptance 2: Count is rows matched; three-valued WHERE ---

func TestUpdateMatchedWithoutChange(t *testing.T) {
	e := battery(t)
	updOK(t, e, "UPDATE users SET age = 30 WHERE age = 30;", 2)
	usersAre(t, e, uAda, uBen, uCy, uZoe)
}

func TestUpdateUnknownRowNotMatched(t *testing.T) {
	e := battery(t)
	updOK(t, e, "UPDATE users SET city_id = 99 WHERE age > 20;", 3)
	usersAre(t, e,
		row(I(1), S("Ada"), I(30), I(99)),
		uBen,
		row(I(3), S("Cy"), I(40), I(99)),
		row(I(1000), S("Zoe"), I(30), I(99)))
}

func TestUpdateWhereNullComparisonMatchesNothing(t *testing.T) {
	for _, cond := range []string{"age = NULL", "age <> NULL", "NULL = NULL", "city_id > NULL OR age = NULL"} {
		t.Run(cond, func(t *testing.T) {
			e := battery(t)
			updOK(t, e, "UPDATE users SET name = 'q' WHERE "+cond+";", 0)
			usersAre(t, e, uAda, uBen, uCy, uZoe)
		})
	}
}

func TestUpdateWhereIsNull(t *testing.T) {
	e := battery(t)
	updOK(t, e, "UPDATE users SET age = 7 WHERE age IS NULL;", 1)
	usersAre(t, e, uAda, row(I(2), S("Ben"), I(7), I(10)), uCy, uZoe)
	updOK(t, e, "UPDATE users SET name = 'nn' WHERE city_id IS NOT NULL;", 3)
	usersAre(t, e,
		row(I(1), S("nn"), I(30), I(10)),
		row(I(2), S("nn"), I(7), I(10)),
		row(I(3), S("nn"), I(40), I(20)),
		uZoe)
}

func TestUpdateWhereFalseAndNull(t *testing.T) {
	for _, cond := range []string{"FALSE", "NULL", "false", "FALSE AND TRUE", "NULL OR FALSE"} {
		t.Run(cond, func(t *testing.T) {
			e := battery(t)
			updOK(t, e, "UPDATE users SET age = 1, name = 'q' WHERE "+cond+";", 0)
			usersAre(t, e, uAda, uBen, uCy, uZoe)
		})
	}
}

func TestUpdateWhereTrueMatchesAll(t *testing.T) {
	e := battery(t)
	updOK(t, e, "UPDATE users SET city_id = 5 WHERE TRUE;", 4)
	usersAre(t, e,
		row(I(1), S("Ada"), I(30), I(5)),
		row(I(2), S("Ben"), N, I(5)),
		row(I(3), S("Cy"), I(40), I(5)),
		row(I(1000), S("Zoe"), I(30), I(5)))
}

func TestUpdateNoWhereMatchesEveryRow(t *testing.T) {
	e := battery(t)
	updOK(t, e, "UPDATE users SET age = NULL;", 4)
	usersAre(t, e,
		row(I(1), S("Ada"), N, I(10)),
		row(I(2), S("Ben"), N, I(10)),
		row(I(3), S("Cy"), N, I(20)),
		row(I(1000), S("Zoe"), N, N))
	othersUnchanged(t, e)
}

func TestUpdateEmptyTable(t *testing.T) {
	e := usersBattery(t)
	updOK(t, e, "UPDATE users SET age = 1;", 0)
	updOK(t, e, "UPDATE users SET age = 1 WHERE id = 1;", 0)
	updOK(t, e, "UPDATE users SET age = 1 WHERE TRUE;", 0)
	usersAre(t, e)
}

func TestUpdateWhereBetweenAndOr(t *testing.T) {
	e := battery(t)
	updOK(t, e, "UPDATE users SET city_id = 0 WHERE age BETWEEN 30 AND 39 AND name <> 'Zoe' OR id = 3;", 2)
	usersAre(t, e, row(I(1), S("Ada"), I(30), I(0)), uBen, row(I(3), S("Cy"), I(40), I(0)), uZoe)
}

// --- acceptance 3: values of every kind ---

func TestUpdateValuesOfEveryKind(t *testing.T) {
	const ddl = "CREATE TABLE v (k INTEGER, i INTEGER, s TEXT, b BOOLEAN);"
	other := row(I(2), I(6), S("two"), B(false))
	for _, c := range []struct {
		name, init, set string
		want            []value.Value
	}{
		{"min int", "(1, 5, 'seed', TRUE)", "i = -9223372036854775808", row(I(1), value.Int(-9223372036854775808), S("seed"), B(true))},
		{"max int", "(1, 5, 'seed', TRUE)", "i = 9223372036854775807", row(I(1), value.Int(9223372036854775807), S("seed"), B(true))},
		{"zero int", "(1, 5, 'seed', TRUE)", "i = 0", row(I(1), I(0), S("seed"), B(true))},
		{"empty text", "(1, 5, 'seed', TRUE)", "s = ''", row(I(1), I(5), S(""), B(true))},
		{"quoted text", "(1, 5, 'seed', TRUE)", "s = 'L''Aquila'", row(I(1), I(5), S("L'Aquila"), B(true))},
		{"text from NULL", "(1, 5, NULL, TRUE)", "s = 'x'", row(I(1), I(5), S("x"), B(true))},
		{"true", "(1, 5, 'seed', FALSE)", "b = TRUE", row(I(1), I(5), S("seed"), B(true))},
		{"false", "(1, 5, 'seed', TRUE)", "b = false", row(I(1), I(5), S("seed"), B(false))},
		{"true from NULL", "(1, 5, 'seed', NULL)", "b = true", row(I(1), I(5), S("seed"), B(true))},
		{"null int", "(1, 5, 'seed', TRUE)", "i = NULL", row(I(1), N, S("seed"), B(true))},
		{"null text", "(1, 5, 'seed', TRUE)", "s = NULL", row(I(1), I(5), N, B(true))},
		{"null text from empty", "(1, 5, '', TRUE)", "s = NULL", row(I(1), I(5), N, B(true))},
		{"empty text from NULL", "(1, 5, NULL, TRUE)", "s = ''", row(I(1), I(5), S(""), B(true))},
		{"null bool", "(1, 5, 'seed', TRUE)", "b = NULL", row(I(1), I(5), S("seed"), N)},
		{"null key column", "(1, 5, 'seed', TRUE)", "k = NULL", row(N, I(5), S("seed"), B(true))},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := engine.New()
			exOK(t, e, ddl)
			insertOK(t, e, "INSERT INTO v VALUES "+c.init+", (2, 6, 'two', FALSE);", 2)
			updOK(t, e, "UPDATE v SET "+c.set+" WHERE k = 1;", 1)
			r := selectAll(t, e, "v")
			wantColumns(t, r.Columns, "k", "i", "s", "b")
			// wantRows compares each value's Kind, I, S and B exactly, so
			// '' vs NULL and the int64 extremes are told apart.
			wantRows(t, r.Rows, c.want, other)
		})
	}
}

func TestUpdateEmptyTextAndNullStayDistinct(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE v (k INTEGER, s TEXT);")
	insertOK(t, e, "INSERT INTO v VALUES (1, 'a'), (2, 'b'), (3, 'c');", 3)
	updOK(t, e, "UPDATE v SET s = '' WHERE k = 1;", 1)
	updOK(t, e, "UPDATE v SET s = NULL WHERE k = 2;", 1)
	wantRows(t, selectAll(t, e, "v").Rows, row(I(1), S("")), row(I(2), N), row(I(3), S("c")))
	whereIDsK(t, e, "s IS NULL", 2)
	whereIDsK(t, e, "s = ''", 1)
	whereIDsK(t, e, "s IS NOT NULL", 1, 3)
	updOK(t, e, "UPDATE v SET s = 'z' WHERE s IS NULL;", 1)
	updOK(t, e, "UPDATE v SET s = 'y' WHERE s = '';", 1)
	wantRows(t, selectAll(t, e, "v").Rows, row(I(1), S("y")), row(I(2), S("z")), row(I(3), S("c")))
}

// whereIDsK runs `SELECT k FROM v WHERE <cond>;` and compares the keys as a
// multiset.
func whereIDsK(t *testing.T, e *engine.Engine, cond string, ks ...int64) {
	t.Helper()
	want := make([][]value.Value, len(ks))
	for i, k := range ks {
		want[i] = row(I(k))
	}
	whereRows(t, e, "SELECT k FROM v WHERE "+cond+";", want...)
}

func TestUpdateSeveralAssignmentsAnyOrderAndCase(t *testing.T) {
	e := battery(t)
	updOK(t, e, "UPDATE users SET AGE = 1, name = 'q' WHERE id = 3;", 1)
	usersAre(t, e, uAda, uBen, row(I(3), S("q"), I(1), I(20)), uZoe)
	updOK(t, e, "update USERS set City_Id = 7, NAME = 'r', Id = 8 where ID = 1;", 1)
	usersAre(t, e, row(I(8), S("r"), I(30), I(7)), uBen, row(I(3), S("q"), I(1), I(20)), uZoe)
	updOK(t, e, "UPDATE users SET city_id = NULL, age = 2, name = 's', id = 9 WHERE id = 2;", 1)
	usersAre(t, e, row(I(8), S("r"), I(30), I(7)), row(I(9), S("s"), I(2), N), row(I(3), S("q"), I(1), I(20)), uZoe)
}

func TestUpdateEveryColumnOfEveryKind(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE v (k INTEGER, i INTEGER, s TEXT, b BOOLEAN);")
	insertOK(t, e, "INSERT INTO v VALUES (1, 5, 'seed', TRUE), (2, 6, 'two', FALSE);", 2)
	updOK(t, e, "UPDATE v SET b = NULL, s = 'L''Aquila', i = -9223372036854775808 WHERE k = 2;", 1)
	wantRows(t, selectAll(t, e, "v").Rows,
		row(I(1), I(5), S("seed"), B(true)),
		row(I(2), value.Int(-9223372036854775808), S("L'Aquila"), N))
	updOK(t, e, "UPDATE v SET i = 9223372036854775807, b = FALSE, s = NULL;", 2)
	wantRows(t, selectAll(t, e, "v").Rows,
		row(I(1), value.Int(9223372036854775807), N, B(false)),
		row(I(2), value.Int(9223372036854775807), N, B(false)))
}

// --- acceptance 4: name errors ---

func TestUpdateNameErrors(t *testing.T) {
	for _, c := range []struct {
		name, sql, msg string
	}{
		{"missing table", "UPDATE nope SET a = 1;", `bind error: table "nope" does not exist`},
		{"missing table upper", "UPDATE NOPE SET a = 1 WHERE a = 1;", `bind error: table "nope" does not exist`},
		{"unknown SET column", "UPDATE users SET nope = 1;", nopeMsg},
		{"unknown SET column upper", "UPDATE users SET NOPE = 1 WHERE id = 1;", nopeMsg},
		{"unknown SET column after valid", "UPDATE users SET age = 1, name = 'a', nope = 1;", nopeMsg},
		{"repeat any case", "UPDATE users SET age = 1, AGE = 2;", `bind error: column "age" specified more than once`},
		{"repeat apart", "UPDATE users SET name = 'a', id = 1, age = 2, Name = 'b' WHERE id = 1;", `bind error: column "name" specified more than once`},
		{"repeat same value", "UPDATE users SET id = 1, id = 1;", `bind error: column "id" specified more than once`},
		{"unknown WHERE column", "UPDATE users SET age = 1 WHERE nope = 1;", nopeMsg},
		{"unknown WHERE column nested", "UPDATE users SET age = 1 WHERE id = 1 AND (age > 2 OR nope IS NULL);", nopeMsg},
		{"unknown qualified WHERE column", "UPDATE users SET age = 1 WHERE users.nope = 1;", `bind error: column "users.nope" does not exist`},
		{"unknown qualifier", "UPDATE users SET age = 1 WHERE u.id = 1;", `bind error: unknown table or alias "u"`},
		{"other table qualifier", "UPDATE users SET age = 1 WHERE orders.id = 1;", `bind error: unknown table or alias "orders"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := battery(t)
			updErr[*dberr.BindError](t, e, c.sql, c.msg, "users", "cities", "orders")
			usersAre(t, e, uAda, uBen, uCy, uZoe)
			updOK(t, e, "UPDATE users SET age = 77 WHERE id = 3;", 1)
			usersAre(t, e, uAda, uBen, row(I(3), S("Cy"), I(77), I(20)), uZoe)
		})
	}
}

func TestUpdateNameErrorsOnEmptyTable(t *testing.T) {
	for _, c := range []struct {
		sql, msg string
	}{
		{"UPDATE users SET nope = 1;", nopeMsg},
		{"UPDATE users SET age = 1, age = 2;", `bind error: column "age" specified more than once`},
		{"UPDATE users SET age = 1 WHERE nope = 1;", nopeMsg},
		{"UPDATE users SET age = 1 WHERE u.id = 1;", `bind error: unknown table or alias "u"`},
	} {
		t.Run(c.sql, func(t *testing.T) {
			updErr[*dberr.BindError](t, usersBattery(t), c.sql, c.msg, "users")
		})
	}
}

func TestUpdateWhereQualifiedByTableName(t *testing.T) {
	e := battery(t)
	updOK(t, e, "UPDATE users SET age = 41 WHERE users.id = 1;", 1)
	usersAre(t, e, row(I(1), S("Ada"), I(41), I(10)), uBen, uCy, uZoe)
	updOK(t, e, "UPDATE users SET age = 42 WHERE USERS.ID = 3 OR users.age IS NULL;", 2)
	usersAre(t, e, row(I(1), S("Ada"), I(41), I(10)), row(I(2), S("Ben"), I(42), I(10)), row(I(3), S("Cy"), I(42), I(20)), uZoe)
}

// --- acceptance 5: type errors ---

func TestUpdateTypeErrorBatteryLine213(t *testing.T) {
	const msg = `type error: column "age" is INTEGER but the value is TEXT`
	e := battery(t)
	updErr[*dberr.TypeError](t, e, batteryLine(t, 213), msg, "users", "cities", "orders")
	usersAre(t, e, uAda, uBen, uCy, uZoe)
	updErr[*dberr.TypeError](t, usersBattery(t), batteryLine(t, 213), msg, "users")
}

func TestUpdateValueTypeErrors(t *testing.T) {
	for _, c := range []struct {
		name, sql, msg string
	}{
		{"text into integer", "UPDATE users SET age = 'x';", `type error: column "age" is INTEGER but the value is TEXT`},
		{"bool into integer", "UPDATE users SET id = TRUE;", `type error: column "id" is INTEGER but the value is BOOLEAN`},
		{"int into text", "UPDATE users SET name = 1;", `type error: column "name" is TEXT but the value is INTEGER`},
		{"bool into text", "UPDATE users SET name = TRUE WHERE id = 1;", `type error: column "name" is TEXT but the value is BOOLEAN`},
		{"int into boolean", "UPDATE users SET c = 1 WHERE id = 1;", `type error: column "c" is BOOLEAN but the value is INTEGER`},
		{"text into boolean", "UPDATE users SET c = 'true';", `type error: column "c" is BOOLEAN but the value is TEXT`},
		{"after valid assignments", "UPDATE users SET age = 1, name = 'a', c = FALSE, city_id = 'x';", `type error: column "city_id" is INTEGER but the value is TEXT`},
		{"named as written upper", "UPDATE users SET AGE = 'x';", `type error: column "age" is INTEGER but the value is TEXT`},
		{"where matches nothing", "UPDATE users SET age = 'x' WHERE id = 999;", `type error: column "age" is INTEGER but the value is TEXT`},
		{"where false", "UPDATE users SET name = 2 WHERE FALSE;", `type error: column "name" is TEXT but the value is INTEGER`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := typedUsers(t)
			updErr[*dberr.TypeError](t, e, c.sql, c.msg, "users", "cities", "orders")
			wantRows(t, selectAll(t, e, "users").Rows, uAdaC, uBenC, uCyC, uZoeC, uEveC, uFayC)
			updErr[*dberr.TypeError](t, typedUsersEmpty(t), c.sql, c.msg, "users")
		})
	}
}

func TestUpdateNullFitsEveryColumn(t *testing.T) {
	e := typedUsers(t)
	updOK(t, e, "UPDATE users SET id = NULL, name = NULL, age = NULL, city_id = NULL, c = NULL WHERE id = 5;", 1)
	wantRows(t, selectAll(t, e, "users").Rows, uAdaC, uBenC, uCyC, uZoeC, row(N, N, N, N, N), uFayC)
}

func TestUpdateWhereTypeErrors(t *testing.T) {
	for _, c := range []struct {
		name, sql, msg string
	}{
		{"compare mismatch", "UPDATE users SET age = 1 WHERE age > 'hi';", cmpMsg("INTEGER", "TEXT")},
		{"where not boolean", "UPDATE users SET age = 1 WHERE age;", argMsg("WHERE", "INTEGER")},
		{"where text", "UPDATE users SET age = 1 WHERE name;", argMsg("WHERE", "TEXT")},
		{"where literal", "UPDATE users SET age = 1 WHERE 1;", argMsg("WHERE", "INTEGER")},
		{"and operand", "UPDATE users SET age = 1 WHERE c AND age;", argMsg("AND", "INTEGER")},
		{"or operand", "UPDATE users SET age = 1 WHERE name OR c;", argMsg("OR", "TEXT")},
		{"text left", "UPDATE users SET age = 1 WHERE 'hi' < age;", cmpMsg("TEXT", "INTEGER")},
		{"between bound", "UPDATE users SET age = 1 WHERE age BETWEEN 1 AND 'z';", cmpMsg("INTEGER", "TEXT")},
		{"bool vs int", "UPDATE users SET age = 1 WHERE c = 1;", cmpMsg("BOOLEAN", "INTEGER")},
		{"dead branch", "UPDATE users SET age = 1 WHERE FALSE AND name = 1;", cmpMsg("TEXT", "INTEGER")},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := typedUsers(t)
			updErr[*dberr.TypeError](t, e, c.sql, c.msg, "users", "cities", "orders")
			wantRows(t, selectAll(t, e, "users").Rows, uAdaC, uBenC, uCyC, uZoeC, uEveC, uFayC)
			updErr[*dberr.TypeError](t, typedUsersEmpty(t), c.sql, c.msg, "users")
		})
	}
}

func TestUpdateWhereWellTypedAccepted(t *testing.T) {
	e := typedUsers(t)
	updOK(t, e, "UPDATE users SET age = 2 WHERE c;", 1)
	updOK(t, e, "UPDATE users SET name = 'n' WHERE c = FALSE OR NULL;", 1)
	updOK(t, e, "UPDATE users SET city_id = 3 WHERE NULL BETWEEN 1 AND 'x' OR id = NULL OR c IS NULL;", 4)
	wantRows(t, selectAll(t, e, "users").Rows,
		row(I(1), S("Ada"), I(30), I(3), N),
		row(I(2), S("Ben"), N, I(3), N),
		row(I(3), S("Cy"), I(40), I(3), N),
		row(I(1000), S("Zoe"), I(30), I(3), N),
		row(I(5), S("Eve"), I(2), I(30), B(true)),
		row(I(6), S("n"), N, N, B(false)))
}

// --- acceptance 6: error order ---

func TestUpdateErrorOrder(t *testing.T) {
	const typeAge = `type error: column "age" is INTEGER but the value is TEXT`
	const repeatAge = `bind error: column "age" specified more than once`
	for _, c := range []struct {
		sql, msg string
		bind     bool
	}{
		{"UPDATE nope SET nope = 'x';", `bind error: table "nope" does not exist`, true},
		{"UPDATE nope SET age = 1, age = 'x' WHERE nope = 1 AND age > 'hi';", `bind error: table "nope" does not exist`, true},
		{"UPDATE users SET nope = 1, age = 'x';", nopeMsg, true},
		{"UPDATE users SET age = 'x', nope = 1;", typeAge, false},
		{"UPDATE users SET age = 1, age = 'x';", repeatAge, true},
		{"UPDATE users SET age = 'x', age = 1;", typeAge, false},
		{"UPDATE users SET age = 'x' WHERE nope = 1;", typeAge, false},
		{"UPDATE users SET nope = 1 WHERE age > 'hi';", nopeMsg, true},
		{"UPDATE users SET age = 1, nope = 2, age = 3;", nopeMsg, true},
		{"UPDATE users SET age = 1, age = 2, nope = 3;", repeatAge, true},
		{"UPDATE users SET age = 1, AGE = 'x', nope = 3;", repeatAge, true},
		{"UPDATE users SET age = 1, name = 2, age = 3;", `type error: column "name" is TEXT but the value is INTEGER`, false},
		{"UPDATE users SET age = 1 WHERE nope = 1 AND age > 'hi';", nopeMsg, true},
		{"UPDATE users SET age = 1 WHERE age > 'hi' AND nope = 1;", cmpMsg("INTEGER", "TEXT"), false},
		{"UPDATE users SET age = 1, age = 2 WHERE age > 'hi';", repeatAge, true},
		{"UPDATE users SET age = 1, nope = 2 WHERE age;", nopeMsg, true},
	} {
		t.Run(c.sql, func(t *testing.T) {
			for _, e := range []*engine.Engine{battery(t), usersBattery(t)} {
				if c.bind {
					updErr[*dberr.BindError](t, e, c.sql, c.msg, "users")
				} else {
					updErr[*dberr.TypeError](t, e, c.sql, c.msg, "users")
				}
			}
		})
	}
}

// --- acceptance 7: rows written before ALTER (D-18) ---

func TestUpdateAfterAlterAddColumn(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 'x'), (2, 'y'), (3, 'z');", 3)
	exOK(t, e, "ALTER TABLE t ADD COLUMN c BOOLEAN;")
	insertOK(t, e, "INSERT INTO t VALUES (4, 'w', FALSE);", 1)

	updOK(t, e, "UPDATE t SET c = TRUE WHERE a = 1;", 1)
	r := selectAll(t, e, "t")
	wantColumns(t, r.Columns, "a", "b", "c")
	wantRows(t, r.Rows, row(I(1), S("x"), B(true)), row(I(2), S("y"), N), row(I(3), S("z"), N), row(I(4), S("w"), B(false)))

	updOK(t, e, "UPDATE t SET a = 5 WHERE a = 2;", 1)
	wantRows(t, selectAll(t, e, "t").Rows, row(I(1), S("x"), B(true)), row(I(5), S("y"), N), row(I(3), S("z"), N), row(I(4), S("w"), B(false)))

	whereRows(t, e, "SELECT a FROM t WHERE c IS NULL;", row(I(5)), row(I(3)))
	updOK(t, e, "UPDATE t SET b = 'q' WHERE c IS NULL;", 2)
	wantRows(t, selectAll(t, e, "t").Rows, row(I(1), S("x"), B(true)), row(I(5), S("q"), N), row(I(3), S("q"), N), row(I(4), S("w"), B(false)))

	updOK(t, e, "UPDATE t SET c = FALSE WHERE c IS NULL;", 2)
	whereRows(t, e, "SELECT a FROM t WHERE c IS NULL;")
	whereRows(t, e, "SELECT a FROM t WHERE c = FALSE;", row(I(5)), row(I(3)), row(I(4)))
}

func TestUpdateAfterTwoAlters(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1), (2);", 2)
	exOK(t, e, "ALTER TABLE t ADD COLUMN b TEXT;")
	insertOK(t, e, "INSERT INTO t VALUES (3, 'three');", 1)
	exOK(t, e, "ALTER TABLE t ADD COLUMN c BOOLEAN;")
	updOK(t, e, "UPDATE t SET c = TRUE WHERE a = 1 OR a = 3;", 2)
	wantRows(t, selectAll(t, e, "t").Rows, row(I(1), N, B(true)), row(I(2), N, N), row(I(3), S("three"), B(true)))
	updOK(t, e, "UPDATE t SET b = 'bee' WHERE b IS NULL;", 2)
	wantRows(t, selectAll(t, e, "t").Rows, row(I(1), S("bee"), B(true)), row(I(2), S("bee"), N), row(I(3), S("three"), B(true)))
}

// --- acceptance 8: spilled TEXT (D-22) ---

func TestUpdateSpilledText(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT, c INTEGER);")
	big := map[int64]string{1: bigText(1, 100000), 2: bigText(2, 100000), 3: bigText(3, 100000)}
	for a := int64(1); a <= 3; a++ {
		insertOK(t, e, fmt.Sprintf("INSERT INTO t VALUES (%d, %s, 0);", a, sqlText(big[a])), 1)
	}
	c := map[int64]int64{1: 0, 2: 0, 3: 0}
	check := func(step string) {
		t.Helper()
		var want [][]value.Value
		for a := int64(1); a <= 3; a++ {
			want = append(want, row(I(a), S(big[a]), I(c[a])))
		}
		r := selectAll(t, e, "t")
		if len(r.Rows) != 3 {
			t.Fatalf("%s: %d rows, want 3", step, len(r.Rows))
		}
		wantRows(t, r.Rows, want...)
	}

	updOK(t, e, "UPDATE t SET c = 7 WHERE a = 1;", 1)
	c[1] = 7
	check("other column")
	updOK(t, e, "UPDATE t SET c = 8;", 3)
	c[1], c[2], c[3] = 8, 8, 8
	check("other column, every row")

	for i, s := range []string{bigText(11, 100000), "short", bigText(12, 300), bigText(13, 100000), "", bigText(14, 257), bigText(15, 256)} {
		updOK(t, e, fmt.Sprintf("UPDATE t SET b = %s WHERE a = 2;", sqlText(s)), 1)
		big[2] = s
		check(fmt.Sprintf("value %d (%d bytes)", i, len(s)))
	}
	updOK(t, e, fmt.Sprintf("UPDATE t SET b = %s, c = 9 WHERE a = 3 OR a = 1;", sqlText(bigText(16, 100000))), 2)
	big[1], big[3] = bigText(16, 100000), bigText(16, 100000)
	c[1], c[3] = 9, 9
	check("two rows")
	whereRows(t, e, "SELECT a FROM t WHERE b = "+sqlText(bigText(16, 100000))+";", row(I(1)), row(I(3)))
}

func TestUpdateSpilledTextRounds(t *testing.T) {
	const rows, rounds = 50, 20
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	want := map[int64]string{}
	var ins []string
	for a := int64(0); a < rows; a++ {
		want[a] = bigText(int(a), 100000)
		ins = append(ins, fmt.Sprintf("(%d, %s)", a, sqlText(want[a])))
	}
	for i := 0; i < len(ins); i += 10 {
		insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(ins[i:i+10], ", ")+";", 10)
	}
	sizes := []int{100000, 5, 300, 100000, 0, 4000}
	for r := 0; r < rounds; r++ {
		var stmts []string
		var counts []int
		// Five groups of ten rows, their boundaries shifting each round.
		shift := int64(r % 10)
		for g := int64(0); g < 5; g++ {
			lo := g*10 + shift
			hi := lo + 9
			s := fmt.Sprintf("r%02dg%d:", r, g) + pattern(sizes[(r+int(g))%len(sizes)], r*7+int(g))
			stmts = append(stmts, fmt.Sprintf("UPDATE t SET b = %s WHERE a BETWEEN %d AND %d;", sqlText(s), lo, hi))
			n := 0
			for a := lo; a <= hi; a++ {
				if a < rows {
					want[a] = s
					n++
				}
			}
			counts = append(counts, n)
		}
		// One row of its own, so no two rows share every value.
		one := int64((r * 13) % rows)
		s := fmt.Sprintf("r%02done:", r) + pattern(sizes[r%len(sizes)], r)
		stmts = append(stmts, fmt.Sprintf("UPDATE t SET b = %s WHERE a = %d;", sqlText(s), one))
		want[one] = s
		counts = append(counts, 1)

		rs := e.Execute(strings.Join(stmts, "\n"))
		if len(rs) != len(stmts) {
			t.Fatalf("round %d: %d results, want %d", r, len(rs), len(stmts))
		}
		for i, res := range rs {
			if res.Err != nil || res.Tag != engine.TagUpdate || res.Count != counts[i] {
				t.Fatalf("round %d stmt %d: Tag %v Count %d Err %v, want TagUpdate Count %d", r, i, res.Tag, res.Count, res.Err, counts[i])
			}
		}
	}
	var wantRowsList [][]value.Value
	for a := int64(0); a < rows; a++ {
		wantRowsList = append(wantRowsList, row(I(a), S(want[a])))
	}
	wantRows(t, selectAll(t, e, "t").Rows, wantRowsList...)
}

// --- acceptance 9: rows that move (D-16) and the Halloween problem ---

func TestUpdateRowsMoveForwarding(t *testing.T) {
	for _, n := range []int{1000, 250} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			const rows = 400
			e := engine.New()
			exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
			var vals []string
			for a := 0; a < rows; a++ {
				vals = append(vals, fmt.Sprintf("(%d, %s)", a, sqlText(bigText(a, 10))))
			}
			insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(vals, ", ")+";", rows)

			eachOnce := func(step string, b func(a int64) string) {
				t.Helper()
				r := selectAll(t, e, "t")
				if len(r.Rows) != rows {
					t.Fatalf("%s: %d rows, want %d", step, len(r.Rows), rows)
				}
				var want [][]value.Value
				for a := int64(0); a < rows; a++ {
					want = append(want, row(I(a), S(b(a))))
				}
				wantRows(t, r.Rows, want...)
			}

			long := pattern(n, 3)
			q := "UPDATE t SET b = " + sqlText(long) + " WHERE a >= 0;"
			updOK(t, e, q, rows)
			eachOnce("first", func(int64) string { return long })
			whereRows(t, e, "SELECT a FROM t WHERE b = "+sqlText(long)+" AND a >= 0;", ids(0, rows)...)
			updOK(t, e, q, rows)
			eachOnce("again", func(int64) string { return long })
			updOK(t, e, "UPDATE t SET b = 'x';", rows)
			eachOnce("shrink", func(int64) string { return "x" })
			updOK(t, e, q, rows)
			eachOnce("grow again", func(int64) string { return long })
			updOK(t, e, "UPDATE t SET a = 7 WHERE a >= 200;", rows/2)
			r := selectAll(t, e, "t")
			sevens := 0
			for _, rw := range r.Rows {
				if rw[0] == I(7) {
					sevens++
				}
			}
			if len(r.Rows) != rows || sevens != rows/2+1 {
				t.Fatalf("after SET a = 7: %d rows, %d with a = 7, want %d and %d", len(r.Rows), sevens, rows, rows/2+1)
			}
		})
	}
}

// ids returns rows [I(lo)] … [I(hi-1)].
func ids(lo, hi int64) [][]value.Value {
	var out [][]value.Value
	for a := lo; a < hi; a++ {
		out = append(out, row(I(a)))
	}
	return out
}

// --- acceptance 10: a too-large new image aborts the statement (D-09) ---

// wideUpdRow returns literals for a row of w(id INTEGER, c1…c20 TEXT) with
// c1 = 'o', and the values the row has once c1 is set to c1new; that new
// image's storage.EncodeRow length is exactly n. Every TEXT value is at most
// InlineTextSize bytes, so nothing spills.
func wideUpdRow(t *testing.T, id int64, n, seed int, c1new string) (string, []value.Value, []value.Value) {
	t.Helper()
	const texts = 20
	kinds := []value.Kind{value.KindInt}
	vals := []value.Value{value.Int(id), value.Text(c1new)}
	kinds = append(kinds, value.KindText)
	for i := 2; i <= texts; i++ {
		kinds = append(kinds, value.KindText)
		vals = append(vals, value.Text(""))
	}
	base, err := storage.EncodeRow(kinds, vals)
	if err != nil {
		t.Fatalf("EncodeRow: %v", err)
	}
	left := n - len(base)
	if left < 0 || left > (texts-1)*storage.InlineTextSize {
		t.Fatalf("cannot build a %d-byte row", n)
	}
	for i := 2; i <= texts; i++ {
		k := min(left, storage.InlineTextSize)
		left -= k
		vals[i] = value.Text(pattern(k, seed+i))
	}
	enc, err := storage.EncodeRow(kinds, vals)
	if err != nil || len(enc) != n {
		t.Fatalf("EncodeRow gave %d bytes (err %v), want %d", len(enc), err, n)
	}
	old := append([]value.Value(nil), vals...)
	old[1] = value.Text("o")
	lits := []string{fmt.Sprint(id)}
	for i := 1; i <= texts; i++ {
		lits = append(lits, sqlText(old[i].S))
	}
	return "(" + strings.Join(lits, ", ") + ")", old, vals
}

func TestUpdateRowOverMaxSizeAborts(t *testing.T) {
	c1 := pattern(storage.InlineTextSize, 99)
	setC1 := "UPDATE w SET c1 = " + sqlText(c1)
	for _, bad := range []int64{1, 2, 4} {
		t.Run(fmt.Sprintf("bad id %d", bad), func(t *testing.T) {
			e := engine.New()
			exOK(t, e, wideDDL())
			sizes := map[int64]int{0: 600, 1: 1000, 2: 2500, 3: storage.MaxRowSize - 1, 4: storage.MaxRowSize}
			sizes[bad] = storage.MaxRowSize + 1
			var lits []string
			olds := map[int64][]value.Value{}
			news := map[int64][]value.Value{}
			for id := int64(0); id <= 4; id++ {
				l, o, nv := wideUpdRow(t, id, sizes[id], int(id)*3, c1)
				lits = append(lits, l)
				olds[id], news[id] = o, nv
			}
			insertOK(t, e, "INSERT INTO w VALUES "+strings.Join(lits, ", ")+";", 5)
			before := [][]value.Value{olds[0], olds[1], olds[2], olds[3], olds[4]}
			wantRows(t, selectAll(t, e, "w").Rows, before...)

			r := ex(t, e, setC1+" WHERE id >= 1;")
			if r.Tag != engine.TagUpdate {
				t.Errorf("Tag = %v, want TagUpdate", r.Tag)
			}
			var ee *dberr.ExecError
			if !errors.As(r.Err, &ee) {
				t.Fatalf("Err = %v (%T), want *dberr.ExecError", r.Err, r.Err)
			}
			if !strings.HasPrefix(r.Err.Error(), "exec error: ") {
				t.Fatalf("Err.Error() = %q, want prefix %q", r.Err.Error(), "exec error: ")
			}
			wantRows(t, selectAll(t, e, "w").Rows, before...)

			// The same statement fails the same way when no WHERE is given.
			r = ex(t, e, setC1+";")
			if !errors.As(r.Err, &ee) {
				t.Fatalf("no WHERE: Err = %v (%T), want *dberr.ExecError", r.Err, r.Err)
			}
			wantRows(t, selectAll(t, e, "w").Rows, before...)

			updOK(t, e, fmt.Sprintf("%s WHERE id <> %d;", setC1, bad), 4)
			var after [][]value.Value
			for id := int64(0); id <= 4; id++ {
				if id == bad {
					after = append(after, olds[id])
				} else {
					after = append(after, news[id])
				}
			}
			wantRows(t, selectAll(t, e, "w").Rows, after...)
		})
	}
}

func TestUpdateRowAtMaxSizeStored(t *testing.T) {
	c1 := pattern(storage.InlineTextSize, 42)
	e := engine.New()
	exOK(t, e, wideDDL())
	l1, o1, n1 := wideUpdRow(t, 1, storage.MaxRowSize, 1, c1)
	l2, o2, n2 := wideUpdRow(t, 2, storage.MaxRowSize-1, 2, c1)
	l3, o3, _ := wideUpdRow(t, 3, storage.MaxRowSize+1, 3, c1)
	insertOK(t, e, "INSERT INTO w VALUES "+l1+", "+l2+", "+l3+";", 3)
	updOK(t, e, "UPDATE w SET c1 = "+sqlText(c1)+" WHERE id <= 2;", 2)
	wantRows(t, selectAll(t, e, "w").Rows, n1, n2, o3)
	// Back to the small images, then up to the limit again.
	updOK(t, e, "UPDATE w SET c1 = 'o' WHERE id <> 3;", 2)
	wantRows(t, selectAll(t, e, "w").Rows, o1, o2, o3)
	updOK(t, e, "UPDATE w SET c1 = "+sqlText(c1)+" WHERE id = 1 OR id = 2;", 2)
	wantRows(t, selectAll(t, e, "w").Rows, n1, n2, o3)
}

// --- acceptance 11: concurrent UPDATEs and SELECTs (D-41, D-42) ---

func TestUpdateConcurrentWithSelect(t *testing.T) {
	const rows, writers, stmts, readers = 300, 2, 25, 4
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT, v INTEGER);")
	var vals []string
	for id := 0; id < rows; id++ {
		vals = append(vals, fmt.Sprintf("(%d, %s, -1)", id, sqlText(bigText(id, 100))))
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
			for s := 0; s < stmts; s++ {
				k := w*stmts + s
				rs := e.Execute(fmt.Sprintf("UPDATE t SET v = %d;", k))
				if len(rs) != 1 || rs[0].Err != nil || rs[0].Tag != engine.TagUpdate || rs[0].Count != rows {
					report("writer %d stmt %d: %+v", w, s, rs)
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
		if r.Count != rows || len(r.Rows) != rows {
			report("%s: Count %d, len(Rows) %d, want %d", who, r.Count, len(r.Rows), rows)
			return
		}
		v := r.Rows[0][2]
		seen := map[int64]int{}
		for _, rw := range r.Rows {
			if len(rw) != 3 || rw[2] != v {
				report("%s: row %s, want v %s", who, showRow(rw), showRow([]value.Value{v}))
				return
			}
			if rw[0].Kind != value.KindInt || rw[1] != value.Text(bigText(int(rw[0].I), 100)) {
				report("%s: bad row %s", who, showRow(rw))
				return
			}
			seen[rw[0].I]++
		}
		for id := int64(0); id < rows; id++ {
			if seen[id] != 1 {
				report("%s: id %d seen %d times", who, id, seen[id])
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
	check("final", []engine.Result{final})
	if v := final.Rows[0][2]; v.Kind != value.KindInt || v.I < 0 || v.I >= writers*stmts {
		t.Fatalf("final v = %s, want one of the written k", showRow([]value.Value{v}))
	}
}

// --- acceptance 12: autocommit per statement, binding per execution (D-13) ---

func TestUpdateScriptEachStatementAtomic(t *testing.T) {
	const script = "UPDATE t SET a = 1; UPDATE t SET a = 'x'; UPDATE t SET b = 2;"
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (10, 20), (30, 40);", 2)
	rs := e.Execute(script)
	if len(rs) != 3 {
		t.Fatalf("%d results, want 3", len(rs))
	}
	for i, r := range rs {
		checkErrShape(t, r)
		if r.Tag != engine.TagUpdate {
			t.Fatalf("result %d: Tag = %v, want TagUpdate", i, r.Tag)
		}
	}
	if rs[0].Err != nil || rs[0].Count != 2 || rs[2].Err != nil || rs[2].Count != 2 {
		t.Fatalf("results 0 and 2: %+v, %+v; want Err nil and Count 2", rs[0], rs[2])
	}
	wantErr[*dberr.TypeError](t, rs[1], engine.TagUpdate, `type error: column "a" is INTEGER but the value is TEXT`)
	wantRows(t, selectAll(t, e, "t").Rows, row(I(1), I(2)), row(I(1), I(2)))

	// The same text binds to each new schema (D-13).
	exOK(t, e, "DROP TABLE t;")
	exOK(t, e, "CREATE TABLE t (b TEXT, a INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES ('p', 9);", 1)
	rs = e.Execute(script)
	if len(rs) != 3 {
		t.Fatalf("%d results, want 3", len(rs))
	}
	if rs[0].Err != nil || rs[0].Tag != engine.TagUpdate || rs[0].Count != 1 {
		t.Fatalf("result 0: %+v, want TagUpdate Count 1", rs[0])
	}
	wantErr[*dberr.TypeError](t, rs[1], engine.TagUpdate, `type error: column "a" is INTEGER but the value is TEXT`)
	wantErr[*dberr.TypeError](t, rs[2], engine.TagUpdate, `type error: column "b" is TEXT but the value is INTEGER`)
	r := selectAll(t, e, "t")
	wantColumns(t, r.Columns, "b", "a")
	wantRows(t, r.Rows, row(S("p"), I(1)))

	exOK(t, e, "DROP TABLE t;")
	exOK(t, e, "CREATE TABLE t (a TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES ('p'), ('q');", 2)
	rs = e.Execute(script)
	if len(rs) != 3 {
		t.Fatalf("%d results, want 3", len(rs))
	}
	wantErr[*dberr.TypeError](t, rs[0], engine.TagUpdate, `type error: column "a" is TEXT but the value is INTEGER`)
	if rs[1].Err != nil || rs[1].Tag != engine.TagUpdate || rs[1].Count != 2 {
		t.Fatalf("result 1: %+v, want TagUpdate Count 2", rs[1])
	}
	wantErr[*dberr.BindError](t, rs[2], engine.TagUpdate, `bind error: column "b" does not exist`)
	wantRows(t, selectAll(t, e, "t").Rows, row(S("x")), row(S("x")))

	exOK(t, e, "DROP TABLE t;")
	rs = e.Execute(script)
	if len(rs) != 3 {
		t.Fatalf("%d results, want 3", len(rs))
	}
	for _, r := range rs {
		wantErr[*dberr.BindError](t, r, engine.TagUpdate, `bind error: table "t" does not exist`)
	}
}

func TestUpdateSeesAlterInSameScript(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1), (2);", 2)
	rs := e.Execute("UPDATE t SET c = TRUE; ALTER TABLE t ADD COLUMN c BOOLEAN; UPDATE t SET c = TRUE WHERE a = 2; UPDATE t SET a = 3 WHERE c;")
	if len(rs) != 4 {
		t.Fatalf("%d results, want 4", len(rs))
	}
	wantErr[*dberr.BindError](t, rs[0], engine.TagUpdate, `bind error: column "c" does not exist`)
	if rs[1].Err != nil {
		t.Fatalf("ALTER: %v", rs[1].Err)
	}
	if rs[2].Err != nil || rs[2].Count != 1 || rs[3].Err != nil || rs[3].Count != 1 {
		t.Fatalf("results 2, 3: %+v, %+v; want Count 1 each", rs[2], rs[3])
	}
	wantRows(t, selectAll(t, e, "t").Rows, row(I(1), N), row(I(3), B(true)))
}

func TestUpdateOnlyTouchesNamedTable(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE a (x INTEGER); CREATE TABLE b (x INTEGER);")
	insertOK(t, e, "INSERT INTO a VALUES (1), (2);", 2)
	insertOK(t, e, "INSERT INTO b VALUES (1), (2);", 2)
	updOK(t, e, "UPDATE a SET x = 9 WHERE x = 1;", 1)
	wantRows(t, selectAll(t, e, "a").Rows, row(I(9)), row(I(2)))
	wantRows(t, selectAll(t, e, "b").Rows, row(I(1)), row(I(2)))
	updOK(t, e, "UPDATE b SET x = 5;", 2)
	wantRows(t, selectAll(t, e, "a").Rows, row(I(9)), row(I(2)))
	wantRows(t, selectAll(t, e, "b").Rows, row(I(5)), row(I(5)))
}
