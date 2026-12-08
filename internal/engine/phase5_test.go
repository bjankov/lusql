package engine_test

import (
	"errors"
	"fmt"
	"math/rand"
	"regexp"
	"strings"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// Step 45, acceptance 4: 5000 seeded random scripts of 1–8 statements on
// fresh engines holding battery lines 39–44, with SELECT and `.plan` having
// 0–3 JOINs mixed with INSERT, UPDATE, DELETE, CREATE and DROP.

// p5Forms are the message forms of the Phase 4 and Phase 5 conventions
// tables, without `joins are not supported yet` (gone since Step 44) and
// without the row-too-large ExecError (never provoked here).
var p5Forms = []*regexp.Regexp{
	regexp.MustCompile(`^exec error: table "[a-z_][a-z0-9_]*" already exists$`),
	regexp.MustCompile(`^exec error: column "[a-z_][a-z0-9_]*" specified more than once in table "[a-z_][a-z0-9_]*"$`),
	regexp.MustCompile(`^exec error: column "[a-z_][a-z0-9_]*" of table "[a-z_][a-z0-9_]*" already exists$`),
	regexp.MustCompile(`^exec error: CREATE INDEX is not supported yet$`),
	regexp.MustCompile(`^bind error: table "[a-z_][a-z0-9_]*" does not exist$`),
	regexp.MustCompile(`^bind error: column "([a-z_][a-z0-9_]*\.)?[a-z_][a-z0-9_]*" does not exist$`),
	regexp.MustCompile(`^bind error: unknown table or alias "[a-z_][a-z0-9_]*"$`),
	regexp.MustCompile(`^bind error: column "[a-z_][a-z0-9_]*" specified more than once$`),
	regexp.MustCompile(`^bind error: INSERT row [1-9][0-9]* has [0-9]+ values, expected [0-9]+$`),
	regexp.MustCompile(`^type error: unknown type "[a-z_][a-z0-9_]*"$`),
	regexp.MustCompile(`^type error: column "[a-z_][a-z0-9_]*" is (INTEGER|TEXT|BOOLEAN) but the value is (INTEGER|TEXT|BOOLEAN)$`),
	regexp.MustCompile(`^type error: cannot compare (INTEGER|TEXT|BOOLEAN) with (INTEGER|TEXT|BOOLEAN)$`),
	regexp.MustCompile(`^type error: argument of (WHERE|ON|AND|OR) must be BOOLEAN, not (INTEGER|TEXT)$`),
	regexp.MustCompile(`^bind error: column "[a-z_][a-z0-9_]*" is ambiguous$`),
	regexp.MustCompile(`^bind error: table name "[a-z_][a-z0-9_]*" specified more than once$`),
}

// p5Required are the Phase 5 table's forms; each must occur at least once.
// The bare `column "x" does not exist` is the Phase 5 "now also" row.
var p5Required = map[string]*regexp.Regexp{
	"ambiguous":           regexp.MustCompile(`^bind error: column "[a-z_][a-z0-9_]*" is ambiguous$`),
	"repeated scope":      regexp.MustCompile(`^bind error: table name "[a-z_][a-z0-9_]*" specified more than once$`),
	"unknown alias":       regexp.MustCompile(`^bind error: unknown table or alias "[a-z_][a-z0-9_]*"$`),
	"bare no column":      regexp.MustCompile(`^bind error: column "[a-z_][a-z0-9_]*" does not exist$`),
	"qualified no column": regexp.MustCompile(`^bind error: column "[a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*" does not exist$`),
	"argument of ON":      regexp.MustCompile(`^type error: argument of ON must be BOOLEAN, not (INTEGER|TEXT)$`),
}

type p5Col struct {
	name string
	kind value.Kind
}

// p5Schema is the fixture's schema (battery lines 39–41). Scripts may drop
// and recreate tables, after which the generator's typing can be wrong; that
// only gives more errors.
var p5Schema = map[string][]p5Col{
	"users":  {{"id", value.KindInt}, {"name", value.KindText}, {"age", value.KindInt}, {"city_id", value.KindInt}},
	"cities": {{"id", value.KindInt}, {"name", value.KindText}},
	"orders": {{"id", value.KindInt}, {"user_id", value.KindInt}, {"total", value.KindInt}},
}

type p5Scope struct{ table, alias string }

func (s p5Scope) name() string {
	if s.alias != "" {
		return s.alias
	}
	return strings.ToLower(s.table)
}

func (s p5Scope) sql() string {
	if s.alias != "" {
		return s.table + " " + s.alias
	}
	return s.table
}

func (s p5Scope) cols() []p5Col { return p5Schema[strings.ToLower(s.table)] }

// p5Select is a generated SELECT kept in parts, so that the D-11 rewrite can
// be built from it.
type p5Select struct {
	list    string // "*" or a column list
	scopes  []p5Scope
	ons     []string // ons[i] is the ON of the JOIN of scopes[i+1]
	rest    string   // " WHERE …" and " ORDER BY …", possibly empty
	onBare  map[string]bool
	hasStar bool
}

func (q p5Select) sql() string {
	var b strings.Builder
	b.WriteString("SELECT " + q.list + " FROM " + q.scopes[0].sql())
	for i, s := range q.scopes[1:] {
		b.WriteString(" JOIN " + s.sql() + " ON " + q.ons[i])
	}
	return b.String() + q.rest + ";"
}

// reversed is the same statement with its tables in reverse written order,
// every ON ANDed (in written order) into the last JOIN's ON and ON TRUE
// before it (D-11, acceptance 4).
func (q p5Select) reversed() string {
	n := len(q.scopes)
	var b strings.Builder
	b.WriteString("SELECT " + q.list + " FROM " + q.scopes[n-1].sql())
	for i := n - 2; i >= 0; i-- {
		on := "TRUE"
		if i == 0 {
			parts := make([]string, len(q.ons))
			for k, o := range q.ons {
				parts[k] = "(" + o + ")"
			}
			on = strings.Join(parts, " AND ")
		}
		b.WriteString(" JOIN " + q.scopes[i].sql() + " ON " + on)
	}
	return b.String() + q.rest + ";"
}

type p5Gen struct {
	rng  *rand.Rand
	seen map[string]int
}

func (g *p5Gen) pick(xs ...string) string { return xs[g.rng.Intn(len(xs))] }
func (g *p5Gen) one(n int) bool           { return g.rng.Intn(n) == 0 }

func (g *p5Gen) table() string {
	return g.pick("users", "cities", "orders", "users", "cities", "orders", "Users", "t", "nope")
}

func (g *p5Gen) anyColumn() string {
	return g.pick("id", "name", "age", "city_id", "user_id", "total", "a", "nope")
}

func (g *p5Gen) intLit() string {
	return g.pick("1", "3", "10", "20", "30", "40", "1000", "-1", "NULL")
}
func (g *p5Gen) textLit() string {
	return g.pick("'Ada'", "'Zagreb'", "'Cy'", "''", "'L''Aquila'", "NULL")
}

func (g *p5Gen) lit(k value.Kind) string {
	if k == value.KindText {
		return g.textLit()
	}
	return g.intLit()
}

// col picks a column of scope s (a random one if its schema is unknown) and
// its kind (KindNull if unknown).
func (g *p5Gen) col(s p5Scope) (string, value.Kind) {
	cs := s.cols()
	if len(cs) == 0 {
		return g.anyColumn(), value.KindNull
	}
	c := cs[g.rng.Intn(len(cs))]
	return c.name, c.kind
}

func (g *p5Gen) colOfKind(s p5Scope, k value.Kind) (string, bool) {
	var ok []string
	for _, c := range s.cols() {
		if c.kind == k {
			ok = append(ok, c.name)
		}
	}
	if len(ok) == 0 {
		return "", false
	}
	return ok[g.rng.Intn(len(ok))], true
}

// typedCond is a well-typed condition over the given scopes (well-typed as
// far as the fixture's schema goes). bare, when non-nil, collects the bare
// column names it uses.
func (g *p5Gen) typedCond(vis []p5Scope, prefer int, bare map[string]bool) string {
	ref := func(s p5Scope, c string) string {
		if bare != nil && g.one(6) {
			g.seen["bare in cond"]++
			bare[c] = true
			return c
		}
		return s.name() + "." + c
	}
	s1 := vis[prefer]
	s2 := vis[g.rng.Intn(len(vis))]
	switch g.rng.Intn(10) {
	case 0:
		return g.pick("TRUE", "1 = 1", "NULL", "FALSE")
	case 1:
		c, _ := g.col(s1)
		return ref(s1, c) + g.pick(" IS NULL", " IS NOT NULL")
	case 2:
		if c, ok := g.colOfKind(s1, value.KindText); ok {
			return ref(s1, c) + " " + g.pick("=", "<>", "<") + " " + g.textLit()
		}
	case 3:
		if c, ok := g.colOfKind(s1, value.KindInt); ok {
			return ref(s1, c) + " " + g.pick(">", "<=", "=") + " " + g.intLit()
		}
	case 4:
		a := g.typedCond(vis, prefer, bare)
		b := g.typedCond(vis, g.rng.Intn(len(vis)), bare)
		return a + g.pick(" AND ", " OR ") + b
	case 5:
		if c1, ok := g.colOfKind(s1, value.KindText); ok {
			if c2, ok := g.colOfKind(s2, value.KindText); ok {
				return ref(s1, c1) + " " + g.pick("=", "<>") + " " + ref(s2, c2)
			}
		}
	}
	c1, ok1 := g.colOfKind(s1, value.KindInt)
	c2, ok2 := g.colOfKind(s2, value.KindInt)
	if !ok1 || !ok2 {
		return "TRUE"
	}
	return ref(s1, c1) + " " + g.pick("=", "=", "=", "<>", "<", ">=") + " " + ref(s2, c2)
}

// on is the ON of the JOIN of scopes[i] (i >= 1).
func (g *p5Gen) on(scopes []p5Scope, i int, bare map[string]bool) string {
	vis := scopes[:i+1]
	switch g.rng.Intn(20) {
	case 0:
		if i+1 < len(scopes) {
			g.seen["later-table ON"]++
			later := scopes[i+1+g.rng.Intn(len(scopes)-i-1)]
			c, _ := g.col(later)
			return later.name() + "." + c + " = " + vis[0].name() + "." + g.anyColumn()
		}
	case 1:
		g.seen["mistyped ON"]++
		s := vis[g.rng.Intn(len(vis))]
		if c, ok := g.colOfKind(s, value.KindInt); ok {
			return g.pick(s.name()+"."+c, s.name()+"."+c+" = 'x'", "1", "'x'", "1 AND TRUE", "TRUE OR "+s.name()+"."+c)
		}
		return g.pick("1", "'x'")
	case 2:
		g.seen["unknown column in ON"]++
		return g.pick(vis[i].name()+".nope = 1", "nope = 1", "zz.id = 1")
	case 3:
		g.seen["bare ON"]++
		c := g.pick("id", "name", "total", "age", "city_id", "user_id")
		bare[c] = true
		return c + " IS NOT NULL"
	}
	return g.typedCond(vis, i, bare)
}

func (g *p5Gen) listItem(scopes []p5Scope) string {
	s := scopes[g.rng.Intn(len(scopes))]
	switch g.rng.Intn(12) {
	case 0:
		g.seen["bare select"]++
		return g.pick("name", "id", "total", "age", "user_id", "city_id")
	case 1:
		g.seen["unknown select"]++
		return g.pick("nope", "zz.name", s.name()+".nope")
	}
	c, _ := g.col(s)
	return s.name() + "." + c
}

func (g *p5Gen) selectStmt() p5Select {
	var q p5Select
	q.onBare = map[string]bool{}
	joins := g.rng.Intn(4)
	g.seen[fmt.Sprintf("%d joins", joins)]++
	used := map[string]bool{}
	tables := map[string]bool{}
	for i := 0; i <= joins; i++ {
		s := p5Scope{table: g.table()}
		switch r := g.rng.Intn(10); {
		case r < 2:
			// no alias: the scope name is the table's name
		case r == 2 && i > 0:
			g.seen["repeated alias"]++
			s.alias = q.scopes[g.rng.Intn(i)].name()
		default:
			for _, a := range []string{"u", "c", "o", "a", "b", "d", "x"} {
				if !used[a] && g.one(3) {
					s.alias = a
					break
				}
			}
			if s.alias == "" {
				s.alias = g.pick("u", "c", "o", "a")
			}
			if !used[s.alias] {
				g.seen["fresh alias"]++
			}
		}
		if tables[strings.ToLower(s.table)] {
			g.seen["self-join"]++
		}
		tables[strings.ToLower(s.table)] = true
		used[s.name()] = true
		q.scopes = append(q.scopes, s)
	}
	for i := 1; i <= joins; i++ {
		q.ons = append(q.ons, g.on(q.scopes, i, q.onBare))
	}
	if g.one(4) {
		q.list, q.hasStar = "*", true
	} else {
		items := make([]string, 1+g.rng.Intn(3))
		for i := range items {
			items[i] = g.listItem(q.scopes)
		}
		q.list = strings.Join(items, ", ")
	}
	if g.one(2) {
		q.rest = " WHERE " + g.typedCond(q.scopes, g.rng.Intn(len(q.scopes)), nil)
		if g.one(8) {
			g.seen["bare where"]++
			q.rest += " AND " + g.pick("name", "id", "total") + " IS NULL"
		}
	}
	if g.one(3) {
		s := q.scopes[g.rng.Intn(len(q.scopes))]
		c, _ := g.col(s)
		q.rest += " ORDER BY " + s.name() + "." + c + g.pick("", " ASC", " DESC")
	}
	return q
}

func (g *p5Gen) insert() string {
	g.seen["insert"]++
	tab := g.pick("users", "cities", "orders", "t")
	n := 1 + g.rng.Intn(3)
	rows := make([]string, n)
	for i := range rows {
		var vs []string
		switch tab {
		case "users":
			vs = []string{g.pick("1", "2", "3", "5", "1000"), g.textLit(), g.intLit(), g.pick("10", "20", "30", "40", "NULL")}
		case "cities":
			vs = []string{g.pick("10", "20", "30", "40", "NULL"), g.textLit()}
		case "orders":
			vs = []string{g.pick("1", "5", "6"), g.pick("1", "3", "5", "1000", "NULL"), g.intLit()}
		default:
			vs = []string{g.intLit(), g.textLit()}
		}
		if g.one(10) {
			vs = vs[:len(vs)-1]
		}
		if g.one(10) {
			vs[0] = "'x'"
		}
		rows[i] = "(" + strings.Join(vs, ", ") + ")"
	}
	return "INSERT INTO " + tab + " VALUES " + strings.Join(rows, ", ") + ";"
}

func (g *p5Gen) statement() (string, *p5Select) {
	switch g.rng.Intn(16) {
	case 0:
		g.seen["create"]++
		return "CREATE TABLE " + g.pick("t", "users", "n", "cities") + " (" +
			g.pick("a INTEGER", "id INTEGER, name TEXT", "a INTEGER, a TEXT", "a foo", "id INTEGER, total INTEGER") + ");", nil
	case 1:
		g.seen["drop"]++
		return "DROP TABLE " + g.pick("", "IF EXISTS ") + g.pick("t", "n", "nope", "cities", "orders") + ";", nil
	case 2, 3:
		return g.insert(), nil
	case 4:
		g.seen["update"]++
		tab := g.pick("users", "cities", "orders")
		s := p5Scope{table: tab}
		c, k := g.col(s)
		set := c + " = " + g.lit(k)
		if g.one(8) {
			set = c + " = 'x'"
		}
		where := ""
		if g.one(2) {
			where = " WHERE " + g.typedCond([]p5Scope{s}, 0, nil)
		}
		return "UPDATE " + tab + " SET " + set + where + ";", nil
	case 5:
		g.seen["delete"]++
		tab := g.pick("users", "cities", "orders", "t")
		where := ""
		if !g.one(4) {
			where = " WHERE " + g.typedCond([]p5Scope{{table: tab}}, 0, nil)
		}
		return "DELETE FROM " + tab + where + ";", nil
	case 6, 7, 8, 9, 10, 11:
		g.seen["select"]++
		q := g.selectStmt()
		return q.sql(), &q
	case 12, 13:
		g.seen["plan"]++
		q := g.selectStmt()
		return ".plan " + q.sql(), nil
	case 14:
		if g.one(3) {
			g.seen["broken"]++
			return g.pick("SELECT * FROM users JOIN;", "SELECT * FROM users u JOIN cities c;",
				"SELECT * FROM users u JOIN cities c ON u.id = c.id WHERE;"), nil
		}
	}
	g.seen["select"]++
	q := g.selectStmt()
	return q.sql(), &q
}

func TestPhase5RandomScripts(t *testing.T) {
	setup := batteryLines(t, 39, 44)
	g := &p5Gen{rng: rand.New(rand.NewSource(4545)), seen: map[string]int{}}
	formSeen := map[string]int{}
	stats := map[string]int{}
	for s := 0; s < 5000; s++ {
		e := engine.New()
		for i, r := range e.Execute(setup) {
			if r.Err != nil {
				t.Fatalf("setup statement %d: %v", i, r.Err)
			}
		}
		var script []string
		for n := 1 + g.rng.Intn(8); n > 0; n-- {
			stmt, q := g.statement()
			script = append(script, stmt)
			fail := func(format string, args ...any) {
				t.Helper()
				t.Fatalf("script %d, statement %d:\n%s\n%s", s, len(script), strings.Join(script, "\n"), fmt.Sprintf(format, args...))
			}
			check := func(sql string, r engine.Result) {
				t.Helper()
				if r.Err != nil {
					kinds := errKinds(r.Err)
					if len(kinds) != 1 || !strings.HasPrefix(r.Err.Error(), kindPrefix[kinds[0]]) {
						fail("%s: Err %q (%T) is kinds %v", sql, r.Err, r.Err, kinds)
					}
					if kinds[0] == "parse" {
						stats["parse"]++
					} else {
						matched := false
						for _, re := range p5Forms {
							if re.MatchString(r.Err.Error()) {
								matched = true
							}
						}
						if !matched {
							fail("%s: Err %q matches no form in the Phase 4 or Phase 5 tables", sql, r.Err)
						}
						for name, re := range p5Required {
							if re.MatchString(r.Err.Error()) {
								formSeen[name]++
							}
						}
					}
				}
				switch r.Tag {
				case engine.TagSelect:
					if r.Count != len(r.Rows) {
						fail("%s: Count %d, len(Rows) %d", sql, r.Count, len(r.Rows))
					}
					for j, row := range r.Rows {
						if len(row) != len(r.Columns) {
							fail("%s: row %d has %d values, %d Columns", sql, j, len(row), len(r.Columns))
						}
					}
				case engine.TagPlan:
					if len(r.Columns) != 0 || len(r.Rows) != 0 || r.Count != 0 || (r.Err != nil && len(r.Plan) != 0) {
						fail("%s: .plan Result Columns %q Rows %d Count %d Plan %q Err %v",
							sql, r.Columns, len(r.Rows), r.Count, r.Plan, r.Err)
					}
					if r.Err == nil {
						stats["plan ok"]++
					}
				}
			}
			rs := fzExecute(t, e, stmt)
			if len(rs) != 1 {
				fail("got %d results, want 1", len(rs))
			}
			r := rs[0]
			check(stmt, r)
			if q == nil || r.Err != nil || r.Tag != engine.TagSelect || len(q.ons) == 0 || q.hasStar {
				continue
			}
			stats["join select ok"]++
			// D-11: the reversed form, run right after it, returns the same
			// multiset. Moving an ON into the last JOIN lets it see every
			// table, so a bare column that only one table it could see has
			// may now be in several: then the rewrite's Err is that column's
			// ambiguity BindError (Phase 5 column resolution), and nothing
			// else.
			rev := q.reversed()
			rs2 := fzExecute(t, e, rev)
			if len(rs2) != 1 {
				fail("reversed %s: got %d results, want 1", rev, len(rs2))
			}
			r2 := rs2[0]
			check(rev, r2)
			if r2.Err != nil {
				var be *dberr.BindError
				m := regexp.MustCompile(`^bind error: column "([a-z_][a-z0-9_]*)" is ambiguous$`).FindStringSubmatch(r2.Err.Error())
				if !errors.As(r2.Err, &be) || m == nil || !q.onBare[m[1]] {
					fail("%s succeeded but its reversed form\n%s\ngave %v", stmt, rev, r2.Err)
				}
				stats["reversed ambiguous"]++
				continue
			}
			if r2.Tag != engine.TagSelect || strings.Join(r2.Columns, ",") != strings.Join(r.Columns, ",") {
				fail("reversed %s: Tag %v Columns %q, want TagSelect and %q", rev, r2.Tag, r2.Columns, r.Columns)
			}
			if !rjSameRows(r2.Rows, r.Rows) {
				fail("%s gave %s\nreversed %s gave %s", stmt, showRows(r.Rows), rev, showRows(r2.Rows))
			}
			stats["d11 compared"]++
			if len(r.Rows) > 0 {
				stats["d11 compared nonempty"]++
			}
		}
	}
	for _, f := range []string{"create", "drop", "insert", "update", "delete", "select", "plan", "broken",
		"0 joins", "1 joins", "2 joins", "3 joins", "self-join", "repeated alias", "fresh alias",
		"later-table ON", "mistyped ON", "unknown column in ON", "bare ON", "bare select", "unknown select",
		"bare in cond", "bare where"} {
		if g.seen[f] == 0 {
			t.Errorf("generator never produced %q", f)
		}
	}
	for name := range p5Required {
		if formSeen[name] == 0 {
			t.Errorf("no error matched the Phase 5 form %q (%s)", name, p5Required[name])
		}
	}
	for k, min := range map[string]int{"parse": 20, "plan ok": 200, "join select ok": 500,
		"d11 compared": 500, "d11 compared nonempty": 200} {
		if stats[k] < min {
			t.Errorf("only %d of %q, want at least %d", stats[k], k, min)
		}
	}
	t.Logf("generator %v\nforms %v\nstats %v", g.seen, formSeen, stats)
}
