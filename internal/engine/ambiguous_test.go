package engine_test

import (
	"fmt"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// --- helpers (Step 42) ---

func ambMsg(col string) string { return fmt.Sprintf("bind error: column %q is ambiguous", col) }

func repMsg(name string) string {
	return fmt.Sprintf("bind error: table name %q specified more than once", name)
}

// aErr requires sql to give an Err of kind E with Error() msg (Tag
// TagSelect, Rows len 0, Count 0) on the battery fixture and on its empty
// tables, and `.plan` of it the same Err with Tag TagPlan and Plan len 0.
func aErr[E error](t *testing.T, sql, msg string) {
	t.Helper()
	for _, e := range []*engine.Engine{battery(t), jEmpty(t)} {
		tcErr[E](t, e, sql, msg)
		planErr[E](t, e, ".plan "+sql, msg)
	}
}

// --- acceptance 1: battery line 215 ---

func TestAmbiguousBatteryLine215(t *testing.T) {
	sql := batteryLine(t, 215)
	if want := "SELECT name FROM users JOIN cities ON users.city_id = cities.id;"; len(sql) < len(want) || sql[:len(want)] != want {
		t.Fatalf("battery line 215 is %q", sql)
	}
	aErr[*dberr.BindError](t, sql, ambMsg("name"))
}

// --- acceptance 2: a bare column two joined tables have ---

func TestAmbiguousBareColumnInEveryClause(t *testing.T) {
	const from = "FROM users u JOIN cities c ON u.city_id = c.id"
	for _, sql := range []string{
		"SELECT id " + from + ";",
		"SELECT u.name FROM users u JOIN cities c ON id = 1;",
		"SELECT u.name " + from + " WHERE id = 1;",
		"SELECT u.name " + from + " ORDER BY id;",
		"SELECT u.name " + from + " ORDER BY u.id, id DESC;",
		"SELECT u.id, id " + from + ";",
		"SELECT * " + from + " WHERE id IS NULL;",
		"SELECT * " + from + " ORDER BY id;",
		"SELECT u.name FROM users u JOIN cities c ON c.id = u.city_id AND id > 0;",
	} {
		aErr[*dberr.BindError](t, sql, ambMsg("id"))
	}
	// The name is reported folded.
	aErr[*dberr.BindError](t, "SELECT NAME FROM users JOIN cities ON TRUE;", ambMsg("name"))
	aErr[*dberr.BindError](t, "SELECT u.id FROM users u JOIN cities c ON TRUE WHERE Name = 'Ada';", ambMsg("name"))
	aErr[*dberr.BindError](t, "SELECT u.id FROM users u JOIN cities c ON TRUE ORDER BY NaMe;", ambMsg("name"))
}

func TestAmbiguousQualifiedAndUniqueColumnsSucceed(t *testing.T) {
	e := battery(t)
	jRows(t, e, "SELECT u.id, c.name FROM users u JOIN cities c ON u.city_id = c.id;", []string{"id", "name"},
		row(I(1), S("Zagreb")), row(I(2), S("Zagreb")), row(I(3), S("Split")))
	jRows(t, e, "SELECT c.id, u.name FROM users u JOIN cities c ON u.city_id = c.id WHERE c.id = 20;", []string{"id", "name"},
		row(I(20), S("Cy")))
	r := jOK(t, e, "SELECT u.name FROM users u JOIN cities c ON u.city_id = c.id ORDER BY u.id DESC;")
	wantOrder(t, r.Rows, names("Cy", "Ben", "Ada")...)

	// Battery line 126: a bare column only users has.
	jRows(t, e, batteryLine(t, 126), []string{"name"}, names("Cy")...)
	jRows(t, e, "SELECT total FROM users u JOIN orders o ON u.id = o.user_id;", []string{"total"},
		row(I(50)), row(I(20)), row(I(99)), row(I(5)))
	// Bare columns one table has, in the ON, WHERE and ORDER BY.
	r = jOK(t, e, "SELECT age, total FROM users u JOIN orders o ON user_id = u.id AND total > 10 WHERE age IS NOT NULL ORDER BY total;")
	wantColumns(t, r.Columns, "age", "total")
	wantOrder(t, r.Rows, row(I(30), I(20)), row(I(30), I(50)), row(I(40), I(99)))
	// The same on empty tables.
	jRows(t, jEmpty(t), "SELECT total FROM users u JOIN orders o ON u.id = o.user_id;", []string{"total"})
}

// --- acceptance 3: what an ON can see decides ambiguity ---

func TestAmbiguousOnSeesOnlyEarlierTables(t *testing.T) {
	e := battery(t)
	jRows(t, e, "SELECT u.name FROM users u JOIN orders o ON o.user_id = u.id AND name = 'Ada' JOIN cities c ON c.id = u.city_id;",
		[]string{"name"}, names("Ada", "Ada")...)
	jRows(t, jEmpty(t), "SELECT u.name FROM users u JOIN orders o ON o.user_id = u.id AND name = 'Ada' JOIN cities c ON c.id = u.city_id;",
		[]string{"name"})
	// The same bare column in the cities ON or in a WHERE sees both tables.
	aErr[*dberr.BindError](t, "SELECT u.name FROM users u JOIN orders o ON o.user_id = u.id JOIN cities c ON c.id = u.city_id AND name = 'Ada';",
		ambMsg("name"))
	aErr[*dberr.BindError](t, "SELECT u.name FROM users u JOIN orders o ON o.user_id = u.id JOIN cities c ON c.id = u.city_id WHERE name = 'Ada';",
		ambMsg("name"))
	// A bare id in the first ON sees users and orders (ambiguous); a bare
	// user_id there sees only orders, even with cities joined later.
	aErr[*dberr.BindError](t, "SELECT u.name FROM users u JOIN orders o ON id = 1 JOIN cities c ON TRUE;", ambMsg("id"))
	jRows(t, e, "SELECT o.total FROM users u JOIN orders o ON user_id = u.id AND city_id = 20 JOIN cities c ON c.id = 20;",
		[]string{"total"}, row(I(99)))
	// cities' name resolves in cities' own ON when the earlier tables lack it.
	jRows(t, e, "SELECT o.total FROM orders o JOIN cities c ON name = 'Split' JOIN users u ON u.city_id = c.id AND u.id = o.user_id;",
		[]string{"total"}, row(I(99)))
	aErr[*dberr.BindError](t, "SELECT o.total FROM orders o JOIN cities c ON TRUE JOIN users u ON name = 'Split';", ambMsg("name"))
}

// --- acceptance 4: one table twice, and three tables ---

func TestAmbiguousRepeatedTable(t *testing.T) {
	aErr[*dberr.BindError](t, "SELECT name FROM users a JOIN users b ON a.id = b.id;", ambMsg("name"))
	aErr[*dberr.BindError](t, "SELECT id FROM users JOIN users u ON users.id = u.id;", ambMsg("id"))
	aErr[*dberr.BindError](t, "SELECT a.name FROM users a JOIN users b ON age = 30;", ambMsg("age"))
	aErr[*dberr.BindError](t, "SELECT a.name FROM users a JOIN users b ON a.id = b.id WHERE city_id = 10;", ambMsg("city_id"))
	aErr[*dberr.BindError](t, "SELECT a.name FROM users a JOIN users b ON a.id = b.id ORDER BY age;", ambMsg("age"))

	e := battery(t)
	jRows(t, e, "SELECT a.name FROM users a JOIN users b ON a.id = b.id;", []string{"name"},
		names("Ada", "Ben", "Cy", "Zoe")...)
	jRows(t, e, "SELECT * FROM users a JOIN users b ON a.id = b.id;",
		[]string{"id", "name", "age", "city_id", "id", "name", "age", "city_id"},
		cat(uAda, uAda), cat(uBen, uBen), cat(uCy, uCy), cat(uZoe, uZoe))
	// A column only the other table has is not ambiguous beside a self join.
	jRows(t, e, "SELECT a.name, total FROM users a JOIN users b ON a.id = b.id JOIN orders o ON o.user_id = b.id AND total > 60;",
		[]string{"name", "total"}, row(S("Cy"), I(99)))

	// A column three tables have.
	for _, sql := range []string{
		"SELECT id FROM users u JOIN cities c ON TRUE JOIN orders o ON TRUE;",
		"SELECT u.name FROM users u JOIN cities c ON TRUE JOIN orders o ON id = 1;",
		"SELECT u.name FROM users u JOIN cities c ON TRUE JOIN orders o ON TRUE WHERE id = 1;",
		"SELECT u.name FROM users u JOIN cities c ON TRUE JOIN orders o ON TRUE ORDER BY id;",
		"SELECT a.id FROM users a JOIN users b ON TRUE JOIN users x ON TRUE WHERE id > 1;",
	} {
		aErr[*dberr.BindError](t, sql, ambMsg("id"))
	}
	// Two of three tables have it.
	aErr[*dberr.BindError](t, "SELECT name FROM users u JOIN cities c ON TRUE JOIN orders o ON TRUE;", ambMsg("name"))
	aErr[*dberr.BindError](t, "SELECT u.id FROM users u JOIN orders o ON TRUE JOIN cities c ON TRUE ORDER BY name;", ambMsg("name"))
}

// --- acceptance 5: a repeated scope name ---

func TestRepeatedScopeName(t *testing.T) {
	for _, c := range []struct{ sql, name string }{
		{"SELECT * FROM users u JOIN cities u ON TRUE;", "u"},
		{"SELECT * FROM users JOIN users ON TRUE;", "users"},
		{"SELECT * FROM users JOIN cities users ON TRUE;", "users"},
		{"SELECT * FROM users u JOIN cities c ON TRUE JOIN orders U ON TRUE;", "u"},
		{"SELECT * FROM users u JOIN cities c ON TRUE JOIN orders c ON TRUE;", "c"},
		{"SELECT * FROM users u JOIN users u ON TRUE;", "u"},
		{"SELECT * FROM Users JOIN USERS ON TRUE;", "users"},
		{"SELECT * FROM cities users JOIN users ON TRUE;", "users"},
		{"SELECT u.name FROM users u JOIN cities c ON u.city_id = c.id JOIN orders o ON o.user_id = u.id JOIN users c ON TRUE;", "c"},
	} {
		aErr[*dberr.BindError](t, c.sql, repMsg(c.name))
	}
	// Tables that can't be read at all.
	e := engine.New()
	exOK(t, e, "CREATE TABLE p (x INTEGER);")
	tcErr[*dberr.BindError](t, e, "SELECT * FROM p JOIN p ON TRUE;", repMsg("p"))
	planErr[*dberr.BindError](t, e, ".plan SELECT * FROM p JOIN p ON TRUE;", repMsg("p"))
}

// --- acceptance 6: different scope names are allowed ---

func TestDistinctScopeNamesAllowed(t *testing.T) {
	e := battery(t)
	jRows(t, e, "SELECT a.id, b.id FROM users a JOIN users b ON a.id = b.id AND a.id < 3;", []string{"id", "id"},
		row(I(1), I(1)), row(I(2), I(2)))
	jRows(t, e, "SELECT users.id, u.name FROM users JOIN users u ON users.id = u.id AND u.age = 40;", []string{"id", "name"},
		row(I(3), S("Cy")))
	jRows(t, e, "SELECT users.name FROM users u JOIN cities users ON u.city_id = users.id;", []string{"name"},
		names("Zagreb", "Zagreb", "Split")...)
	// The alias "users" names cities, so users.age is not users' column.
	tcErr[*dberr.BindError](t, e, "SELECT users.age FROM users u JOIN cities users ON TRUE;", `bind error: column "users.age" does not exist`)
	// Swapped names: c is users, u is cities.
	jRows(t, e, "SELECT c.name, u.name FROM users c JOIN cities u ON c.city_id = u.id;", nn,
		pairs([2]string{"Ada", "Zagreb"}, [2]string{"Ben", "Zagreb"}, [2]string{"Cy", "Split"})...)
	jRows(t, jEmpty(t), "SELECT users.name FROM users u JOIN cities users ON u.city_id = users.id;", []string{"name"})
}

// --- acceptance 7: the Phase 5 error order ---

func TestAmbiguousErrorOrder(t *testing.T) {
	tbl := `bind error: table "nope" does not exist`
	nope := `bind error: column "nope" does not exist`
	cmpIT := cmpMsg("INTEGER", "TEXT")
	bind := []struct{ sql, msg string }{
		{"SELECT nope FROM users u JOIN cities u ON nope = 1;", repMsg("u")},
		{"SELECT * FROM nope u JOIN cities u ON TRUE;", tbl},
		{"SELECT * FROM users u JOIN nope u ON TRUE;", tbl},
		{"SELECT * FROM users u JOIN cities c ON id = 1 JOIN orders c ON TRUE;", ambMsg("id")},
		{"SELECT * FROM users u JOIN cities c ON TRUE JOIN orders u ON id = 1;", repMsg("u")},
		{"SELECT name, nope FROM users JOIN cities ON TRUE;", ambMsg("name")},
		{"SELECT nope, name FROM users JOIN cities ON TRUE;", nope},
		{"SELECT u.name FROM users u JOIN cities c ON TRUE WHERE nope = 1 ORDER BY name;", nope},
		{"SELECT u.name FROM users u JOIN cities c ON TRUE WHERE u.age = 1 ORDER BY name;", ambMsg("name")},
		// More of the same order.
		{"SELECT * FROM users u JOIN cities u ON u.nope = 1;", repMsg("u")},
		{"SELECT * FROM users u JOIN cities u ON u.id = 'x';", repMsg("u")},
		{"SELECT * FROM users u JOIN cities c ON nope = 1 JOIN orders c ON TRUE;", nope},
		{"SELECT * FROM users u JOIN cities c ON TRUE JOIN orders c ON TRUE JOIN nope n ON TRUE;", repMsg("c")},
		{"SELECT * FROM users u JOIN cities c ON TRUE JOIN nope c ON TRUE;", tbl},
		{"SELECT name FROM users u JOIN cities c ON id = 1;", ambMsg("id")},
		{"SELECT name FROM users u JOIN cities c ON TRUE WHERE u.age > 'hi';", ambMsg("name")},
		{"SELECT u.name FROM users u JOIN cities c ON TRUE WHERE id = 1 ORDER BY nope;", ambMsg("id")},
	}
	for _, c := range bind {
		aErr[*dberr.BindError](t, c.sql, c.msg)
	}
	typ := []struct{ sql, msg string }{
		{"SELECT * FROM users u JOIN cities c ON u.id = 'x' JOIN orders c ON TRUE;", cmpIT},
		{"SELECT name FROM users u JOIN cities c ON u.id = 'x';", cmpIT},
		{"SELECT u.name FROM users u JOIN cities c ON TRUE WHERE u.age > 'hi' ORDER BY name;", cmpIT},
	}
	for _, c := range typ {
		aErr[*dberr.TypeError](t, c.sql, c.msg)
	}
}

// --- acceptance 8: an ambiguous column inside an expression ---

func TestAmbiguousInsideExpression(t *testing.T) {
	const uc = "SELECT u.name FROM users u JOIN cities c"
	aErr[*dberr.BindError](t, uc+" ON TRUE WHERE name = 1;", ambMsg("name"))
	aErr[*dberr.TypeError](t, uc+" ON TRUE WHERE u.age > 'hi' AND name = 1;", cmpMsg("INTEGER", "TEXT"))
	aErr[*dberr.BindError](t, uc+" ON TRUE WHERE name = 1 AND u.age > 'hi';", ambMsg("name"))
	aErr[*dberr.TypeError](t, uc+" ON 1 AND id = 2;", argMsg("AND", "INTEGER"))
	aErr[*dberr.BindError](t, uc+" ON id = 2 AND 1;", ambMsg("id"))
	// Other expression forms bind their columns in the same pass.
	aErr[*dberr.BindError](t, uc+" ON TRUE WHERE name;", ambMsg("name"))
	aErr[*dberr.BindError](t, uc+" ON id;", ambMsg("id"))
	aErr[*dberr.BindError](t, uc+" ON TRUE WHERE 1 BETWEEN id AND 'x';", ambMsg("id"))
	aErr[*dberr.TypeError](t, uc+" ON TRUE WHERE u.id BETWEEN 'x' AND id;", cmpMsg("INTEGER", "TEXT"))
	aErr[*dberr.BindError](t, uc+" ON TRUE WHERE (id IS NULL) = 1;", ambMsg("id"))
	aErr[*dberr.BindError](t, uc+" ON TRUE WHERE FALSE OR (TRUE AND name IS NOT NULL);", ambMsg("name"))
	aErr[*dberr.TypeError](t, uc+" ON TRUE WHERE 'a' OR name = 1;", argMsg("OR", "TEXT"))
}

// --- the bare column of an ON resolves to the visible table's value ---

func TestAmbiguousVisibleColumnValue(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE p (id INTEGER, k INTEGER); CREATE TABLE q (pid INTEGER); CREATE TABLE r (id INTEGER, k INTEGER);")
	insertOK(t, e, "INSERT INTO p VALUES (1, 100), (2, 200);", 2)
	insertOK(t, e, "INSERT INTO q VALUES (1), (2), (3);", 3)
	insertOK(t, e, "INSERT INTO r VALUES (2, 1), (9, 2);", 2)
	// In q's ON, k can only be p.k; in r's ON it would be ambiguous.
	jRows(t, e, "SELECT p.id, q.pid, r.id FROM p JOIN q ON q.pid = p.id AND k = 200 JOIN r ON TRUE;",
		[]string{"id", "pid", "id"}, row(I(2), I(2), I(2)), row(I(2), I(2), I(9)))
	jRows(t, e, "SELECT q.pid FROM p JOIN q ON pid = 1 AND k = 100 JOIN r ON r.k = q.pid;",
		[]string{"pid"}, []value.Value{I(1)})
	tcErr[*dberr.BindError](t, e, "SELECT q.pid FROM p JOIN q ON TRUE JOIN r ON k = 1;", ambMsg("k"))
}
