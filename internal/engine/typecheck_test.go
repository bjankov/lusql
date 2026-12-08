package engine_test

import (
	"fmt"
	"math/rand"
	"regexp"
	"strings"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// --- helpers (Step 35) ---

// typedUsers returns the battery fixture (lines 39–44) with a BOOLEAN column
// c added to users and two more rows, so that every type has a column:
// age INTEGER, name TEXT, c BOOLEAN.
func typedUsers(t *testing.T) *engine.Engine {
	t.Helper()
	e := battery(t)
	exOK(t, e, "ALTER TABLE users ADD COLUMN c BOOLEAN;")
	insertOK(t, e, "INSERT INTO users VALUES (5, 'Eve', 25, 30, TRUE), (6, 'Fay', NULL, NULL, FALSE);", 2)
	return e
}

// typedUsersEmpty has the same users schema as typedUsers and no rows.
func typedUsersEmpty(t *testing.T) *engine.Engine {
	t.Helper()
	e := engine.New()
	exOK(t, e, "CREATE TABLE users (id INTEGER, name TEXT, age INTEGER, city_id INTEGER, c BOOLEAN);")
	return e
}

var (
	uAdaC = []value.Value{I(1), S("Ada"), I(30), I(10), N}
	uBenC = []value.Value{I(2), S("Ben"), N, I(10), N}
	uCyC  = []value.Value{I(3), S("Cy"), I(40), I(20), N}
	uZoeC = []value.Value{I(1000), S("Zoe"), I(30), N, N}
	uEveC = []value.Value{I(5), S("Eve"), I(25), I(30), B(true)}
	uFayC = []value.Value{I(6), S("Fay"), N, N, B(false)}
)

// tcErr runs sql on e and requires Tag TagSelect, an Err of kind E with
// Error() msg, Rows len 0 and Count 0.
func tcErr[E error](t *testing.T, e *engine.Engine, sql, msg string) {
	t.Helper()
	r := ex(t, e, sql)
	if r.Err == nil {
		t.Fatalf("Execute(%.120q): Err nil, want %q", sql, msg)
	}
	wantErr[E](t, r, engine.TagSelect, msg)
	if len(r.Rows) != 0 || r.Count != 0 {
		t.Fatalf("Execute(%.120q): Rows len %d, Count %d, want 0 and 0", sql, len(r.Rows), r.Count)
	}
}

// tcErrBoth runs sql on the typed fixture and on the empty typed table and
// requires the same Err on both (the table's contents never change it).
func tcErrBoth[E error](t *testing.T, sql, msg string) {
	t.Helper()
	tcErr[E](t, typedUsers(t), sql, msg)
	tcErr[E](t, typedUsersEmpty(t), sql, msg)
}

// tcOKBoth requires Err nil and Count == len(Rows) on both tables, and
// returns the fixture's Result.
func tcOKBoth(t *testing.T, sql string) engine.Result {
	t.Helper()
	r := selectOK(t, typedUsersEmpty(t), sql)
	if len(r.Rows) != 0 || r.Count != 0 {
		t.Fatalf("%s on the empty table: %d rows, Count %d", sql, len(r.Rows), r.Count)
	}
	r = selectOK(t, typedUsers(t), sql)
	if r.Count != len(r.Rows) {
		t.Fatalf("%s: Count %d, len(Rows) %d", sql, r.Count, len(r.Rows))
	}
	return r
}

func cmpMsg(l, r string) string { return "type error: cannot compare " + l + " with " + r }

func argMsg(where, typ string) string {
	return "type error: argument of " + where + " must be BOOLEAN, not " + typ
}

const nopeMsg = `bind error: column "nope" does not exist`

// --- acceptance 1: battery line 214 ---

func TestTypeCheckBatteryLine214(t *testing.T) {
	sql := batteryLine(t, 214)
	if !strings.Contains(sql, "age > 'hi'") {
		t.Fatalf("battery line 214 is %q", sql)
	}
	msg := cmpMsg("INTEGER", "TEXT")
	tcErr[*dberr.TypeError](t, battery(t), sql, msg)
	e := engine.New()
	exOK(t, e, batteryLine(t, 39))
	tcErr[*dberr.TypeError](t, e, sql, msg)
}

// The failed SELECT leaves the table as it was, and the engine still works.
func TestTypeCheckErrorLeavesEngineUsable(t *testing.T) {
	e := battery(t)
	rs := e.Execute("SELECT * FROM users WHERE age > 'hi'; SELECT * FROM users WHERE age = 30;")
	if len(rs) != 2 {
		t.Fatalf("got %d results, want 2", len(rs))
	}
	wantErr[*dberr.TypeError](t, rs[0], engine.TagSelect, cmpMsg("INTEGER", "TEXT"))
	if rs[1].Err != nil {
		t.Fatalf("second statement: %v", rs[1].Err)
	}
	wantRows(t, rs[1].Rows, uAda, uZoe)
	wantRows(t, selectAll(t, e, "users").Rows, usersRows()...)
}

// --- acceptance 2: every operator, every ordered pair, every position ---

func TestTypeCheckComparisonMismatch(t *testing.T) {
	type side struct{ col, lit, name string }
	sides := []side{
		{"age", "1", "INTEGER"},
		{"name", "'x'", "TEXT"},
		{"c", "TRUE", "BOOLEAN"},
	}
	ops := []string{"=", "<>", "<", "<=", ">", ">="}
	full, empty := typedUsers(t), typedUsersEmpty(t)
	for _, l := range sides {
		for _, r := range sides {
			if l.name == r.name {
				continue
			}
			for _, op := range ops {
				for _, pair := range [][2]string{
					{l.col, r.lit}, {l.lit, r.col}, {l.col, r.col}, {l.lit, r.lit},
				} {
					sql := "SELECT * FROM users WHERE " + pair[0] + " " + op + " " + pair[1] + ";"
					msg := cmpMsg(l.name, r.name)
					tcErr[*dberr.TypeError](t, full, sql, msg)
					tcErr[*dberr.TypeError](t, empty, sql, msg)
				}
			}
		}
	}
}

func TestTypeCheckComparisonMismatchExamples(t *testing.T) {
	cases := []struct{ cond, l, r string }{
		{"1 = 'x'", "INTEGER", "TEXT"},
		{"'x' = 1", "TEXT", "INTEGER"},
		{"c < 1", "BOOLEAN", "INTEGER"},
		{"FALSE >= 'x'", "BOOLEAN", "TEXT"},
		{"name <> age", "TEXT", "INTEGER"},
		{"(age) = (name)", "INTEGER", "TEXT"},
		{"users.age = users.name", "INTEGER", "TEXT"},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) {
			tcErrBoth[*dberr.TypeError](t, "SELECT * FROM users WHERE "+c.cond+";", cmpMsg(c.l, c.r))
		})
	}
	// Qualified by an alias, and with a select list.
	tcErrBoth[*dberr.TypeError](t, "SELECT u.name FROM users u WHERE u.age > 'hi';", cmpMsg("INTEGER", "TEXT"))
	tcErrBoth[*dberr.TypeError](t, "SELECT name, age FROM users WHERE TRUE = name;", cmpMsg("BOOLEAN", "TEXT"))
}

// Same types compare without error, for every type and operator.
func TestTypeCheckSameTypesAccepted(t *testing.T) {
	for _, cond := range []string{
		"age = 30", "30 <> age", "age < city_id", "1 <= 2",
		"name > 'B'", "'a' >= name", "name = name", "'a' < 'b'",
		"c = TRUE", "FALSE < c", "c >= c", "TRUE <> FALSE",
	} {
		tcOKBoth(t, "SELECT * FROM users WHERE "+cond+";")
	}
}

// --- acceptance 3: NULL meets any type ---

func TestTypeCheckNullCompatible(t *testing.T) {
	for _, cond := range []string{
		"age = NULL", "NULL = name", "NULL <> c", "NULL = NULL",
		"age BETWEEN NULL AND 5", "NULL BETWEEN 'a' AND 'b'", "NULL BETWEEN 1 AND 'x'",
		"NULL", "NULL AND c", "c OR NULL", "(NULL) IS NULL",
		"(NULL)", "NULL AND NULL", "NULL OR NULL", "c < NULL", "NULL >= age",
		"name BETWEEN NULL AND NULL", "age BETWEEN 1 AND NULL", "NULL BETWEEN NULL AND NULL",
		"NULL BETWEEN TRUE AND 'x'", "NULL IS NOT NULL",
	} {
		t.Run(cond, func(t *testing.T) {
			r := tcOKBoth(t, "SELECT * FROM users WHERE "+cond+";")
			wantColumns(t, r.Columns, "id", "name", "age", "city_id", "c")
		})
	}
}

// --- acceptance 4: comparison, IS [NOT] NULL and BETWEEN are BOOLEAN ---

func TestTypeCheckPredicatesAreBoolean(t *testing.T) {
	cases := []struct {
		cond string
		want [][]value.Value
	}{
		{"(age = 30) = TRUE", rowsOf(uAdaC, uZoeC)},
		{"(age IS NULL) = FALSE", rowsOf(uAdaC, uCyC, uZoeC, uEveC)},
		{"(age BETWEEN 1 AND 2) <> c", rowsOf(uEveC)},
		{"c = (name IS NOT NULL)", rowsOf(uEveC)},
		// A comparison with a NULL operand is still BOOLEAN, not NULL.
		{"(age = NULL) IS NULL", rowsOf(uAdaC, uBenC, uCyC, uZoeC, uEveC, uFayC)},
		{"(NULL IS NULL) = TRUE", rowsOf(uAdaC, uBenC, uCyC, uZoeC, uEveC, uFayC)},
		{"(age = 30) AND (name IS NOT NULL)", rowsOf(uAdaC, uZoeC)},
		{"(age BETWEEN 1 AND 30) BETWEEN FALSE AND TRUE", rowsOf(uAdaC, uCyC, uZoeC, uEveC)},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) {
			r := tcOKBoth(t, "SELECT * FROM users WHERE "+c.cond+";")
			if len(r.Rows) != len(c.want) {
				t.Fatalf("got %d rows %s, want %d %s", len(r.Rows), showRows(r.Rows), len(c.want), showRows(c.want))
			}
			wantRows(t, r.Rows, c.want...)
		})
	}
}

func TestTypeCheckPredicateOperandMismatch(t *testing.T) {
	cases := []struct{ cond, msg string }{
		{"(age = 30) = 1", cmpMsg("BOOLEAN", "INTEGER")},
		{"'x' < (age IS NULL)", cmpMsg("TEXT", "BOOLEAN")},
		{"(age = 30) BETWEEN 1 AND 2", cmpMsg("BOOLEAN", "INTEGER")},
		{"(NULL = 1) = 'x'", cmpMsg("BOOLEAN", "TEXT")},
		{"(NULL IS NULL) = 1", cmpMsg("BOOLEAN", "INTEGER")},
		{"1 = (NULL BETWEEN 1 AND 'x')", cmpMsg("INTEGER", "BOOLEAN")},
		{"(age = 1 AND c) = name", cmpMsg("BOOLEAN", "TEXT")},
		{"(c OR NULL) > 0", cmpMsg("BOOLEAN", "INTEGER")},
		{"name BETWEEN (age IS NULL) AND 'z'", cmpMsg("TEXT", "BOOLEAN")},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) {
			tcErrBoth[*dberr.TypeError](t, "SELECT * FROM users WHERE "+c.cond+";", c.msg)
		})
	}
}

// --- acceptance 5: BETWEEN bounds against x ---

func TestTypeCheckBetweenBounds(t *testing.T) {
	cases := []struct{ cond, msg string }{
		{"age BETWEEN 'a' AND 5", cmpMsg("INTEGER", "TEXT")},
		{"age BETWEEN 1 AND 'z'", cmpMsg("INTEGER", "TEXT")},
		{"name BETWEEN 1 AND 2", cmpMsg("TEXT", "INTEGER")},
		{"c BETWEEN FALSE AND 1", cmpMsg("BOOLEAN", "INTEGER")},
		// x's type is named first, also when x is the literal.
		{"1 BETWEEN age AND name", cmpMsg("INTEGER", "TEXT")},
		{"'m' BETWEEN 'a' AND c", cmpMsg("TEXT", "BOOLEAN")},
		// The low bound is checked before the high one.
		{"age BETWEEN 'a' AND TRUE", cmpMsg("INTEGER", "TEXT")},
		{"age BETWEEN TRUE AND 'a'", cmpMsg("INTEGER", "BOOLEAN")},
		{"age BETWEEN NULL AND 'z'", cmpMsg("INTEGER", "TEXT")},
		{"name BETWEEN 'a' AND age", cmpMsg("TEXT", "INTEGER")},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) {
			tcErrBoth[*dberr.TypeError](t, "SELECT * FROM users WHERE "+c.cond+";", c.msg)
		})
	}
	for _, cond := range []string{"age BETWEEN 1 AND city_id", "name BETWEEN 'a' AND name", "c BETWEEN FALSE AND c"} {
		tcOKBoth(t, "SELECT * FROM users WHERE "+cond+";")
	}
}

// --- acceptance 6: WHERE, AND and OR need BOOLEAN ---

func TestTypeCheckConditionNotBoolean(t *testing.T) {
	cases := []struct{ cond, msg string }{
		{"age", argMsg("WHERE", "INTEGER")},
		{"1", argMsg("WHERE", "INTEGER")},
		{"(age)", argMsg("WHERE", "INTEGER")},
		{"name", argMsg("WHERE", "TEXT")},
		{"'x'", argMsg("WHERE", "TEXT")},
		{"((name))", argMsg("WHERE", "TEXT")},
		{"age IS NULL AND name", argMsg("AND", "TEXT")},
		{"1 OR c", argMsg("OR", "INTEGER")},
		{"c AND age", argMsg("AND", "INTEGER")},
		{"name OR c", argMsg("OR", "TEXT")},
		{"c AND c AND 0", argMsg("AND", "INTEGER")},
		{"c OR c OR ''", argMsg("OR", "TEXT")},
		{"c OR c AND 'x'", argMsg("AND", "TEXT")},
		{"(age = 1 OR name) AND c", argMsg("OR", "TEXT")},
		{"c AND (1 OR c)", argMsg("OR", "INTEGER")},
		{"c OR (c AND age)", argMsg("AND", "INTEGER")},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) {
			tcErrBoth[*dberr.TypeError](t, "SELECT * FROM users WHERE "+c.cond+";", c.msg)
		})
	}
}

func TestTypeCheckBooleanConditionsAccepted(t *testing.T) {
	cases := []struct {
		cond string
		want [][]value.Value
	}{
		{"c AND c OR c", rowsOf(uEveC)},
		{"age IS NULL", rowsOf(uBenC, uFayC)},
		{"c", rowsOf(uEveC)},
		{"(c)", rowsOf(uEveC)},
		{"TRUE", rowsOf(uAdaC, uBenC, uCyC, uZoeC, uEveC, uFayC)},
		{"FALSE", nil},
		{"c OR age = 40", rowsOf(uCyC, uEveC)},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) {
			r := tcOKBoth(t, "SELECT * FROM users WHERE "+c.cond+";")
			if len(r.Rows) != len(c.want) {
				t.Fatalf("got %d rows %s, want %d %s", len(r.Rows), showRows(r.Rows), len(c.want), showRows(c.want))
			}
			wantRows(t, r.Rows, c.want...)
		})
	}
}

// --- acceptance 7: errors where the value could never decide the result ---

func TestTypeCheckDeadBranchStillChecked(t *testing.T) {
	cases := []struct{ cond, msg string }{
		{"FALSE AND age > 'hi'", cmpMsg("INTEGER", "TEXT")},
		{"TRUE OR age > 'hi'", cmpMsg("INTEGER", "TEXT")},
		{"age IS NULL OR 1", argMsg("OR", "INTEGER")},
		{"NULL AND name", argMsg("AND", "TEXT")},
		{"FALSE AND name", argMsg("AND", "TEXT")},
		{"TRUE OR 'x' = 1", cmpMsg("TEXT", "INTEGER")},
		{"name IS NOT NULL OR (age = 'x') IS NULL", cmpMsg("INTEGER", "TEXT")},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) {
			tcErrBoth[*dberr.TypeError](t, "SELECT * FROM users WHERE "+c.cond+";", c.msg)
		})
	}
}

// On a table whose only rows are NULL in the compared column, the type error
// is still reported (no row ever reaches value.Compare).
func TestTypeCheckAllNullRows(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (NULL, NULL), (NULL, NULL);", 2)
	tcErr[*dberr.TypeError](t, e, "SELECT * FROM t WHERE a = b;", cmpMsg("INTEGER", "TEXT"))
	tcErr[*dberr.TypeError](t, e, "SELECT * FROM t WHERE b;", argMsg("WHERE", "TEXT"))
	tcErr[*dberr.TypeError](t, e, "SELECT a FROM t WHERE a IS NULL AND a;", argMsg("AND", "INTEGER"))
}

// --- acceptance 8: order of errors within WHERE ---

func TestTypeCheckErrorOrderInWhere(t *testing.T) {
	cmpIT := cmpMsg("INTEGER", "TEXT")
	cases := []struct {
		cond, msg string
		bind      bool
	}{
		{"age > 'hi' AND nope = 1", cmpIT, false},
		{"nope = 1 AND age > 'hi'", nopeMsg, true},
		{"1 AND age > 'hi'", argMsg("AND", "INTEGER"), false},
		{"age > 'hi' AND 1", cmpIT, false},
		{"'x' = nope", nopeMsg, true},
		{"age BETWEEN 'a' AND nope", cmpIT, false},
		{"name BETWEEN nope AND 1", nopeMsg, true},
		{"(age > 'hi') IS NULL", cmpIT, false},
		// More of the same rule.
		{"nope BETWEEN 'a' AND 1", nopeMsg, true},
		{"1 = nope", nopeMsg, true},
		{"nope", nopeMsg, true},
		{"name AND nope = 1", argMsg("AND", "TEXT"), false},
		{"nope = 1 AND name", nopeMsg, true},
		{"c AND nope", nopeMsg, true},
		{"age OR nope", argMsg("OR", "INTEGER"), false},
		{"(age = 'x' AND nope = 1) OR 1", cmpIT, false},
		{"(c AND nope) OR 1", nopeMsg, true},
		{"c OR 1 AND nope = 1", argMsg("AND", "INTEGER"), false},
		{"(1 OR c) AND 'x' = 1", argMsg("OR", "INTEGER"), false},
		{"age = 1 AND (c OR 'x' = 1) AND nope = 2", cmpMsg("TEXT", "INTEGER"), false},
		{"x.age = 'a'", `bind error: unknown table or alias "x"`, true},
		{"age = 'a' OR x.age = 1", cmpIT, false},
		{"(age = 1) = 'x' AND nope", cmpMsg("BOOLEAN", "TEXT"), false},
		{"(nope = 1) = 'x'", nopeMsg, true},
	}
	for _, c := range cases {
		t.Run(c.cond, func(t *testing.T) {
			sql := "SELECT * FROM users WHERE " + c.cond + ";"
			if c.bind {
				tcErrBoth[*dberr.BindError](t, sql, c.msg)
			} else {
				tcErrBoth[*dberr.TypeError](t, sql, c.msg)
			}
		})
	}
}

// --- acceptance 9: order of clauses ---

func TestTypeCheckClauseOrder(t *testing.T) {
	cmpIT := cmpMsg("INTEGER", "TEXT")
	tcErrBoth[*dberr.BindError](t, "SELECT nope FROM users WHERE age > 'hi';", nopeMsg)
	tcErrBoth[*dberr.TypeError](t, "SELECT * FROM users WHERE age > 'hi' ORDER BY nope;", cmpIT)
	tcErrBoth[*dberr.TypeError](t, "SELECT * FROM users WHERE age ORDER BY nope;", argMsg("WHERE", "INTEGER"))
	tcErrBoth[*dberr.BindError](t, "SELECT * FROM nope WHERE 1;", `bind error: table "nope" does not exist`)
	tcErrBoth[*dberr.ExecError](t, "SELECT name FROM users JOIN c ON 1 WHERE age > 'hi';", "exec error: joins are not supported yet")
	// More of the same order.
	tcErrBoth[*dberr.BindError](t, "SELECT name, x.age FROM users WHERE 1;", `bind error: unknown table or alias "x"`)
	tcErrBoth[*dberr.TypeError](t, "SELECT name FROM users WHERE name = 1 ORDER BY x.age;", cmpMsg("TEXT", "INTEGER"))
	tcErrBoth[*dberr.BindError](t, "SELECT * FROM nope WHERE age > 'hi' ORDER BY nope;", `bind error: table "nope" does not exist`)
	tcErrBoth[*dberr.ExecError](t, "SELECT nope FROM nope JOIN cities ON 'x' WHERE 1;", "exec error: joins are not supported yet")
	// A well-typed WHERE before a bad ORDER BY key: the key's error.
	tcErrBoth[*dberr.BindError](t, "SELECT * FROM users WHERE age > 1 ORDER BY nope;", nopeMsg)
}

// --- acceptance 10: seeded random WHERE expressions ---

// tcNode is a random expression tree over t(i INTEGER, s TEXT, b BOOLEAN).
type tcNode struct {
	form  string // col, lit, cmp, and, or, is, between
	qual  string // col: qualifier as written, "" if none
	name  string // col: column name
	sql   string // lit: the literal's text
	kind  value.Kind
	op    string // cmp operator, or " IS NULL" / " IS NOT NULL"
	kids  []*tcNode
	paren bool // atom written in redundant parentheses
}

func (n *tcNode) atom() bool { return n.form == "col" || n.form == "lit" }

// tcWant is an expected outcome: kind "" for Err nil, else "bind" or "type"
// and the whole Error() text.
type tcWant struct{ kind, msg string }

// tcCheck is the test's own checker, following the Phase 4 conventions'
// type rules: one depth-first, left-to-right pass; each operand of AND/OR
// checked fully and then against its parent before the next; a comparison's
// mismatch found after both operands; BETWEEN as x, a, x vs a, b, x vs b.
type tcCheck struct {
	scope string
	cols  map[string]value.Kind
}

func (c tcCheck) check(n *tcNode) (value.Kind, *tcWant) {
	switch n.form {
	case "col":
		written := n.name
		if n.qual != "" {
			if n.qual != c.scope {
				return 0, &tcWant{"bind", fmt.Sprintf("bind error: unknown table or alias %q", n.qual)}
			}
			written = n.qual + "." + n.name
		}
		k, ok := c.cols[n.name]
		if !ok {
			return 0, &tcWant{"bind", fmt.Sprintf("bind error: column %q does not exist", written)}
		}
		return k, nil
	case "lit":
		return n.kind, nil
	case "cmp":
		l, w := c.check(n.kids[0])
		if w != nil {
			return 0, w
		}
		r, w := c.check(n.kids[1])
		if w != nil {
			return 0, w
		}
		if w := tcMismatch(l, r); w != nil {
			return 0, w
		}
		return value.KindBool, nil
	case "is":
		if _, w := c.check(n.kids[0]); w != nil {
			return 0, w
		}
		return value.KindBool, nil
	case "between":
		x, w := c.check(n.kids[0])
		if w != nil {
			return 0, w
		}
		for _, bound := range n.kids[1:] {
			k, w := c.check(bound)
			if w != nil {
				return 0, w
			}
			if w := tcMismatch(x, k); w != nil {
				return 0, w
			}
		}
		return value.KindBool, nil
	case "and", "or":
		for _, kid := range n.kids {
			k, w := c.check(kid)
			if w != nil {
				return 0, w
			}
			if w := tcArg(strings.ToUpper(n.form), k); w != nil {
				return 0, w
			}
		}
		return value.KindBool, nil
	}
	panic("unknown form " + n.form)
}

func (c tcCheck) where(n *tcNode) *tcWant {
	k, w := c.check(n)
	if w != nil {
		return w
	}
	return tcArg("WHERE", k)
}

func tcMismatch(l, r value.Kind) *tcWant {
	if l == value.KindNull || r == value.KindNull || l == r {
		return nil
	}
	return &tcWant{"type", cmpMsg(l.String(), r.String())}
}

func tcArg(where string, k value.Kind) *tcWant {
	if k == value.KindBool || k == value.KindNull {
		return nil
	}
	return &tcWant{"type", argMsg(where, k.String())}
}

type tcGen struct {
	rng   *rand.Rand
	quals []string
	seen  map[string]int
}

var tcKinds = []value.Kind{value.KindInt, value.KindText, value.KindBool}

// pick returns want most of the time, and sometimes any type, so that
// well-typed and mistyped expressions both come up often.
func (g *tcGen) pick(want value.Kind) value.Kind {
	if g.rng.Intn(7) == 0 {
		return tcKinds[g.rng.Intn(3)]
	}
	return want
}

func (g *tcGen) atom(want value.Kind) *tcNode {
	k := g.pick(want)
	n := &tcNode{paren: g.rng.Intn(10) == 0}
	if n.paren {
		g.seen["paren"]++
	}
	if g.rng.Intn(9) == 0 {
		g.seen["lit null"]++
		n.form, n.sql, n.kind = "lit", "NULL", value.KindNull
		return n
	}
	if g.rng.Intn(2) == 0 {
		n.form, n.kind = "lit", k
		switch k {
		case value.KindInt:
			n.sql = []string{"0", "1", "7", "-3", "9223372036854775807"}[g.rng.Intn(5)]
		case value.KindText:
			n.sql = []string{"''", "'a'", "'z'", "'it''s'"}[g.rng.Intn(4)]
		default:
			n.sql = []string{"TRUE", "FALSE"}[g.rng.Intn(2)]
		}
		g.seen["lit "+k.String()]++
		return n
	}
	n.form = "col"
	n.name = map[value.Kind]string{value.KindInt: "i", value.KindText: "s", value.KindBool: "b"}[k]
	if g.rng.Intn(25) == 0 {
		n.name = "nope"
		g.seen["col unknown"]++
	}
	if g.rng.Intn(6) == 0 {
		n.qual = g.quals[g.rng.Intn(len(g.quals))]
		g.seen["qualified"]++
	}
	g.seen["col "+n.name]++
	return n
}

// gen returns an expression of depth at most d that is usually of type want.
func (g *tcGen) gen(want value.Kind, d int) *tcNode {
	if d == 0 || g.rng.Intn(4) == 0 {
		return g.atom(want)
	}
	if g.pick(want) != value.KindBool {
		return g.atom(want)
	}
	switch g.rng.Intn(6) {
	case 0, 1:
		form := []string{"and", "or"}[g.rng.Intn(2)]
		g.seen[form]++
		return &tcNode{form: form, kids: []*tcNode{g.gen(value.KindBool, d-1), g.gen(value.KindBool, d-1)}}
	case 2, 3:
		k := tcKinds[g.rng.Intn(3)]
		op := []string{"=", "<>", "<", "<=", ">", ">="}[g.rng.Intn(6)]
		g.seen["op "+op]++
		return &tcNode{form: "cmp", op: op, kids: []*tcNode{g.gen(k, d-1), g.gen(k, d-1)}}
	case 4:
		op := []string{" IS NULL", " IS NOT NULL"}[g.rng.Intn(2)]
		g.seen[op]++
		return &tcNode{form: "is", op: op, kids: []*tcNode{g.gen(tcKinds[g.rng.Intn(3)], d-1)}}
	}
	k := tcKinds[g.rng.Intn(3)]
	g.seen["between"]++
	return &tcNode{form: "between", kids: []*tcNode{g.gen(k, d-1), g.gen(k, d-1), g.gen(k, d-1)}}
}

// render writes n as SQL, adding the parentheses GRAMMAR §2 needs and,
// where it allows, sometimes leaving them out.
func (g *tcGen) render(n *tcNode) string {
	switch n.form {
	case "col":
		s := n.name
		if n.qual != "" {
			s = n.qual + "." + n.name
		}
		if n.paren {
			return "(" + s + ")"
		}
		return s
	case "lit":
		if n.paren {
			return "(" + n.sql + ")"
		}
		return n.sql
	case "cmp":
		return g.operand(n.kids[0]) + " " + n.op + " " + g.operand(n.kids[1])
	case "is":
		return g.operand(n.kids[0]) + n.op
	case "between":
		return g.operand(n.kids[0]) + " BETWEEN " + g.operand(n.kids[1]) + " AND " + g.operand(n.kids[2])
	}
	word := strings.ToUpper(n.form)
	return g.logical(n.kids[0], n.form, false) + " " + word + " " + g.logical(n.kids[1], n.form, true)
}

// operand renders an operand of a comparison, IS or BETWEEN: only a column,
// a literal or a parenthesized expression.
func (g *tcGen) operand(n *tcNode) string {
	if n.atom() {
		return g.render(n)
	}
	g.seen["paren"]++
	return "(" + g.render(n) + ")"
}

// logical renders an operand of AND/OR (parent), on the right if right.
func (g *tcGen) logical(n *tcNode, parent string, right bool) string {
	bare := false
	switch n.form {
	case "col", "lit", "cmp", "is", "between":
		bare = true
	case "and":
		bare = parent == "or" || !right
	case "or":
		bare = parent == "or" && !right
	}
	if bare && (n.atom() || g.rng.Intn(2) == 0) {
		return g.render(n)
	}
	g.seen["paren"]++
	return "(" + g.render(n) + ")"
}

var tcPinned = []*regexp.Regexp{
	regexp.MustCompile(`^bind error: column "[a-z_.]+" does not exist$`),
	regexp.MustCompile(`^bind error: unknown table or alias "[a-z_]+"$`),
	regexp.MustCompile(`^type error: cannot compare (INTEGER|TEXT|BOOLEAN) with (INTEGER|TEXT|BOOLEAN)$`),
	regexp.MustCompile(`^type error: argument of (WHERE|AND|OR) must be BOOLEAN, not (INTEGER|TEXT)$`),
}

// tcOutcome reduces a Result's Err to a tcWant.
func tcOutcome(t *testing.T, r engine.Result, sql string) tcWant {
	t.Helper()
	if r.Tag != engine.TagSelect {
		t.Fatalf("%s: Tag %v, want TagSelect", sql, r.Tag)
	}
	if r.Err == nil {
		if r.Count != len(r.Rows) {
			t.Fatalf("%s: Count %d, len(Rows) %d", sql, r.Count, len(r.Rows))
		}
		return tcWant{}
	}
	if len(r.Rows) != 0 || r.Count != 0 {
		t.Fatalf("%s: Err %v with %d rows, Count %d", sql, r.Err, len(r.Rows), r.Count)
	}
	kinds := errKinds(r.Err)
	if len(kinds) != 1 || (kinds[0] != "bind" && kinds[0] != "type") {
		t.Fatalf("%s: Err %v (%T) is %v, want exactly one of bind, type", sql, r.Err, r.Err, kinds)
	}
	msg := r.Err.Error()
	if strings.Contains(msg, "kind") {
		t.Fatalf("%s: Err %q contains \"kind\"", sql, msg)
	}
	pinned := false
	for _, re := range tcPinned {
		pinned = pinned || re.MatchString(msg)
	}
	if !pinned {
		t.Fatalf("%s: Err %q matches no pinned message", sql, msg)
	}
	return tcWant{kinds[0], msg}
}

func TestTypeCheckRandomExpressions(t *testing.T) {
	const ddl = "CREATE TABLE t (i INTEGER, s TEXT, b BOOLEAN);"
	empty := engine.New()
	exOK(t, empty, ddl)
	full := engine.New()
	exOK(t, full, ddl)
	insertOK(t, full, "INSERT INTO t VALUES (NULL, NULL, NULL), (1, 'a', TRUE), (NULL, NULL, NULL), "+
		"(0, '', FALSE), (-3, 'z', NULL), (NULL, 'it''s', TRUE), (7, NULL, FALSE), (NULL, NULL, NULL);", 8)

	g := &tcGen{rng: rand.New(rand.NewSource(35)), quals: []string{"t", "u", "x"}, seen: map[string]int{}}
	cols := map[string]value.Kind{"i": value.KindInt, "s": value.KindText, "b": value.KindBool}
	outcomes := map[string]int{}
	for q := 0; q < 2000; q++ {
		from, scope := "t", "t"
		if g.rng.Intn(3) == 0 {
			from, scope = "t u", "u"
			g.seen["alias"]++
		}
		root := g.gen(value.KindBool, 3)
		sql := "SELECT * FROM " + from + " WHERE " + g.render(root) + ";"
		var want tcWant
		if w := (tcCheck{scope: scope, cols: cols}).where(root); w != nil {
			want = *w
		}
		gotEmpty := tcOutcome(t, ex(t, empty, sql), sql)
		gotFull := tcOutcome(t, ex(t, full, sql), sql)
		if gotEmpty != gotFull {
			t.Fatalf("query %d: %s\nempty table: %+v\nfull table:  %+v", q, sql, gotEmpty, gotFull)
		}
		if gotFull != want {
			t.Fatalf("query %d: %s\ngot  %+v\nwant %+v", q, sql, gotFull, want)
		}
		switch {
		case want.kind == "":
			outcomes["ok"]++
		case strings.Contains(want.msg, "cannot compare"):
			outcomes["compare"]++
		case strings.Contains(want.msg, "argument of WHERE"):
			outcomes["where"]++
		case strings.Contains(want.msg, "argument of"):
			outcomes["andor"]++
		default:
			outcomes["bind"]++
		}
	}
	for _, o := range []string{"ok", "compare", "where", "andor", "bind"} {
		if outcomes[o] < 40 {
			t.Errorf("only %d of 2000 queries had outcome %q (%v)", outcomes[o], o, outcomes)
		}
	}
	for _, form := range []string{"and", "or", "op =", "op <>", "op <", "op <=", "op >", "op >=",
		" IS NULL", " IS NOT NULL", "between", "paren", "col i", "col s", "col b", "col unknown",
		"qualified", "alias", "lit INTEGER", "lit TEXT", "lit BOOLEAN", "lit null"} {
		if g.seen[form] == 0 {
			t.Errorf("generator never produced %q", form)
		}
	}
}
