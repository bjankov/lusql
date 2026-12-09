package engine_test

import (
	"fmt"
	"math/rand"
	"regexp"
	"strings"
	"testing"

	"lusql/internal/engine"
	"lusql/internal/value"
)

// Step 55, acceptance 4: 5000 seeded random scripts of 1 to 10 statements
// on fresh engines holding battery lines 39–44, mixing CREATE INDEX, DML
// (long TEXT in B+ tree-indexed columns, failing statements), single-table
// SELECTs with random WHERE, and SELECT and `.plan` with 0 to 3 JOINs.
// Every successful SELECT must return the same multiset as the same
// statement with WHERE (<cond>) = TRUE and each ON (<on>) = TRUE, which no
// index can serve (Phase 6 conventions, Testing), and at the end of each
// script every index must find, for each value its column holds, exactly
// the rows that SELECT * … WHERE (<column> = <value>) = TRUE returns.

// p6Forms are the message forms of the Phase 4, 5 and 6 conventions tables
// that SQL can reach: without the gone `joins are not supported yet` and
// `CREATE INDEX is not supported yet`, without the row-too-large ExecError
// (no row here comes near a page), and without `index "…" does not exist`
// (Go APIs only, never from SQL).
var p6Forms = []*regexp.Regexp{
	regexp.MustCompile(`^exec error: table "[a-z_][a-z0-9_]*" already exists$`),
	regexp.MustCompile(`^exec error: column "[a-z_][a-z0-9_]*" specified more than once in table "[a-z_][a-z0-9_]*"$`),
	regexp.MustCompile(`^exec error: column "[a-z_][a-z0-9_]*" of table "[a-z_][a-z0-9_]*" already exists$`),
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
	regexp.MustCompile(`^exec error: index "[a-z_][a-z0-9_]*" already exists$`),
	regexp.MustCompile(`^exec error: index row size [0-9]+ exceeds maximum 1312 for index "[a-z_][a-z0-9_]*"$`),
}

// p6Required are the Phase 6 forms reachable from SQL; each must occur.
var p6Required = map[string]*regexp.Regexp{
	"index exists": regexp.MustCompile(`^exec error: index "[a-z_][a-z0-9_]*" already exists$`),
	"key size":     regexp.MustCompile(`^exec error: index row size [0-9]+ exceeds maximum 1312 for index "[a-z_][a-z0-9_]*"$`),
}

// p6Select is a generated SELECT kept in parts, so that its reference (each
// ON and the WHERE written `(…) = TRUE`) can be built from it.
type p6Select struct {
	list   string
	scopes []p5Scope
	ons    []string // ons[i] is the ON of the JOIN of scopes[i+1]
	where  string   // "" when there is none
	order  string   // " ORDER BY …" or ""
}

func (q p6Select) build(ref bool) string {
	wrap := func(c string) string {
		if ref {
			return "(" + c + ") = TRUE"
		}
		return c
	}
	var b strings.Builder
	b.WriteString("SELECT " + q.list + " FROM " + q.scopes[0].sql())
	for i, s := range q.scopes[1:] {
		b.WriteString(" JOIN " + s.sql() + " ON " + wrap(q.ons[i]))
	}
	if q.where != "" {
		b.WriteString(" WHERE " + wrap(q.where))
	}
	return b.String() + q.order + ";"
}

// p6Index is an index the script created successfully.
type p6Index struct{ name, table, column string }

type p6Gen struct {
	rng  *rand.Rand
	seen map[string]int
	hot  []p6Index // the indexes the script has created so far
}

func (g *p6Gen) pick(xs ...string) string { return xs[g.rng.Intn(len(xs))] }
func (g *p6Gen) one(n int) bool           { return g.rng.Intn(n) == 0 }

func (g *p6Gen) intLit() string {
	return g.pick("1", "2", "3", "5", "10", "20", "22", "30", "31", "40", "1000", "-1", "0")
}

// longText is a TEXT literal of 1 to 1320 bytes, often right at the B+ tree
// key limit of 1312.
func (g *p6Gen) longText() string {
	var n int
	switch g.rng.Intn(4) {
	case 0:
		n = 1 + g.rng.Intn(1320)
	case 1:
		n = 1300 + g.rng.Intn(21)
	case 2:
		n = 1312
	default:
		n = 1313
	}
	if n > 1312 {
		g.seen["text over 1312"]++
	}
	return "'" + strings.Repeat(g.pick("a", "b", "Z"), n) + "'"
}

func (g *p6Gen) textLit(longOK bool) string {
	if longOK && g.one(4) {
		return g.longText()
	}
	return g.pick("'Ada'", "'Ben'", "'Cy'", "'Zoe'", "'Zagreb'", "'Split'", "''", "'L''Aquila'", "'a'", "'b'")
}

// lit is a literal for a column of kind k (an INTEGER one when k is
// unknown), NULL now and then.
func (g *p6Gen) lit(k value.Kind, longOK bool) string {
	if g.one(12) {
		return "NULL"
	}
	if k == value.KindText {
		return g.textLit(longOK)
	}
	return g.intLit()
}

func (g *p6Gen) wrongLit(k value.Kind) string {
	if k == value.KindText {
		return g.intLit()
	}
	return g.textLit(false)
}

func (g *p6Gen) table() string {
	return g.pick("users", "cities", "orders", "users", "cities", "orders", "users", "Users", "nope")
}

// col picks a column of scope s, now and then an unknown one.
func (g *p6Gen) col(s p5Scope) (string, value.Kind) {
	cs := s.cols()
	if len(cs) == 0 || g.one(40) {
		return g.pick("id", "name", "nope"), value.KindNull
	}
	c := cs[g.rng.Intn(len(cs))]
	return c.name, c.kind
}

func (g *p6Gen) colOfKind(s p5Scope, k value.Kind) (string, bool) {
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

func (g *p6Gen) ref(s p5Scope, c string, bare bool) string {
	if bare && g.one(3) {
		return c
	}
	if !bare && g.one(12) {
		g.seen["bare ref"]++
		return c
	}
	return s.name() + "." + c
}

func (g *p6Gen) op() string { return g.pick("=", "=", "<", "<=", ">", ">=", "<>") }

// cond is a condition over vis, mostly about vis[prefer]. bare allows bare
// column names (single-table statements).
func (g *p6Gen) cond(vis []p5Scope, prefer, depth int, bare bool) string {
	s := vis[prefer]
	c, k := g.col(s)
	r := g.ref(s, c, bare)
	n := 14
	if depth >= 2 {
		n = 10
	}
	switch g.rng.Intn(n) {
	case 0:
		return g.pick("TRUE", "FALSE", "NULL", "1 = 1")
	case 1:
		return r + g.pick(" IS NULL", " IS NOT NULL")
	case 2, 3, 4:
		return r + " " + g.op() + " " + g.lit(k, true)
	case 5:
		g.seen["literal first"]++
		return g.lit(k, false) + " " + g.op() + " " + r
	case 6:
		g.seen["between"]++
		return r + " BETWEEN " + g.lit(k, false) + " AND " + g.lit(k, false)
	case 7:
		s2 := vis[g.rng.Intn(len(vis))]
		if c2, ok := g.colOfKind(s2, k); ok {
			return r + " " + g.pick("=", "=", "<", "<>") + " " + g.ref(s2, c2, bare)
		}
		return r + " = " + g.lit(k, false)
	case 8:
		if g.one(3) {
			g.seen["mistyped"]++
			return r + " " + g.op() + " " + g.wrongLit(k)
		}
		return r + " = " + g.lit(k, true)
	case 9:
		return r + " = " + g.lit(k, true)
	case 10, 11:
		return g.cond(vis, prefer, depth+1, bare) + " AND " + g.cond(vis, g.rng.Intn(len(vis)), depth+1, bare)
	case 12:
		g.seen["or"]++
		return g.cond(vis, prefer, depth+1, bare) + " OR " + g.cond(vis, g.rng.Intn(len(vis)), depth+1, bare)
	default:
		g.seen["parenthesised"]++
		return "(" + g.cond(vis, prefer, depth+1, bare) + g.pick(" AND ", " OR ") + g.cond(vis, prefer, depth+1, bare) +
			") AND " + g.cond(vis, prefer, depth+1, bare)
	}
}

// eq is an equality between a column of scopes[i] and one of an earlier
// scope, either side first: what an index nested loop can use.
func (g *p6Gen) eq(scopes []p5Scope, i int) string {
	t := scopes[i]
	x := scopes[g.rng.Intn(i)]
	k := value.KindInt
	if g.one(5) {
		k = value.KindText
	}
	tc, ok1 := g.colOfKind(t, k)
	xc, ok2 := g.colOfKind(x, k)
	if !ok1 || !ok2 {
		return g.cond(scopes[:i+1], i, 1, false)
	}
	a, b := t.name()+"."+tc, x.name()+"."+xc
	if g.one(2) {
		a, b = b, a
	}
	return a + " = " + b
}

func (g *p6Gen) on(scopes []p5Scope, i int) string {
	vis := scopes[:i+1]
	switch r := g.rng.Intn(10); {
	case r < 5:
		return g.eq(scopes, i)
	case r < 7:
		return g.eq(scopes, i) + " AND " + g.cond(vis, i, 1, false)
	case r < 8:
		return g.cond(vis, i, 1, false) + " AND " + g.eq(scopes, i)
	case r < 9:
		g.seen["or in ON"]++
		return g.eq(scopes, i) + " OR " + g.cond(vis, i, 1, false)
	}
	return g.cond(vis, i, 0, false)
}

func (g *p6Gen) selectStmt(joins int) p6Select {
	var q p6Select
	g.seen[fmt.Sprintf("%d joins", joins)]++
	used := map[string]bool{}
	var hot *p6Index
	if joins == 0 && len(g.hot) > 0 && g.one(2) {
		hot = &g.hot[g.rng.Intn(len(g.hot))]
	}
	for i := 0; i <= joins; i++ {
		s := p5Scope{table: g.table()}
		if hot != nil {
			s.table = hot.table
		}
		switch r := g.rng.Intn(10); {
		case r < 3 && !used[strings.ToLower(s.table)]:
			// no alias
		case r == 3 && i > 0:
			g.seen["repeated alias"]++
			s.alias = q.scopes[g.rng.Intn(i)].name()
		default:
			for _, a := range []string{"u", "c", "o", "a", "b", "x"} {
				if !used[a] {
					s.alias = a
					break
				}
			}
		}
		used[s.name()] = true
		q.scopes = append(q.scopes, s)
	}
	for i := 1; i <= joins; i++ {
		q.ons = append(q.ons, g.on(q.scopes, i))
	}
	if g.one(4) {
		q.list = "*"
	} else {
		items := make([]string, 1+g.rng.Intn(3))
		for i := range items {
			s := q.scopes[g.rng.Intn(len(q.scopes))]
			c, _ := g.col(s)
			items[i] = g.ref(s, c, joins == 0)
		}
		q.list = strings.Join(items, ", ")
	}
	if joins == 0 || g.one(2) {
		q.where = g.cond(q.scopes, g.rng.Intn(len(q.scopes)), 0, joins == 0)
	}
	if hot != nil {
		// A conjunct on the indexed column, written first or last.
		g.seen["hot where"]++
		k := value.KindInt
		if hot.column == "name" {
			k = value.KindText
		}
		var c string
		switch r := g.ref(q.scopes[0], hot.column, true); g.rng.Intn(4) {
		case 0:
			c = r + " = " + g.lit(k, true)
		case 1:
			c = r + " BETWEEN " + g.lit(k, false) + " AND " + g.lit(k, false)
		case 2:
			c = g.lit(k, false) + " " + g.op() + " " + r
		default:
			c = r + " " + g.op() + " " + g.lit(k, true)
		}
		if g.one(2) {
			q.where = c + " AND " + q.where
		} else {
			q.where = "(" + q.where + ") AND " + c
		}
	}
	if g.one(3) {
		s := q.scopes[g.rng.Intn(len(q.scopes))]
		c, _ := g.col(s)
		q.order = " ORDER BY " + s.name() + "." + c + g.pick("", " ASC", " DESC")
	}
	return q
}

var p6Cols = map[string][]string{
	"users":  {"id", "name", "age", "city_id"},
	"cities": {"id", "name"},
	"orders": {"id", "user_id", "total"},
}

func (g *p6Gen) createIndex() (string, *p6Index) {
	g.seen["create index"]++
	name := g.pick("ix_a", "ix_b", "ix_c", "ix_d", "ix_e", "ix_f", "IX_A", "ix_g")
	if g.one(20) {
		name = g.pick("users", "cities", "orders")
	}
	table := g.pick("users", "users", "cities", "orders", "Users", "nope")
	var column string
	if cs := p6Cols[strings.ToLower(table)]; len(cs) > 0 && !g.one(15) {
		column = cs[g.rng.Intn(len(cs))]
		if g.one(3) {
			column = "name" // the TEXT columns, where key sizes matter
			if strings.ToLower(table) == "orders" {
				column = "id"
			}
		}
	} else {
		column = g.pick("nope", "id")
	}
	kind := g.pick("HASH", "BTREE")
	return "CREATE INDEX " + name + " ON " + table + "(" + column + ") USING " + kind + ";",
		&p6Index{strings.ToLower(name), strings.ToLower(table), strings.ToLower(column)}
}

func (g *p6Gen) insert() string {
	g.seen["insert"]++
	tab := g.pick("users", "users", "cities", "orders")
	rows := make([]string, 1+g.rng.Intn(3))
	for i := range rows {
		var vs []string
		switch tab {
		case "users":
			vs = []string{g.pick("1", "2", "3", "5", "1000", "NULL"), g.lit(value.KindText, true), g.lit(value.KindInt, false), g.pick("10", "20", "30", "40", "NULL")}
		case "cities":
			vs = []string{g.pick("10", "20", "30", "40", "NULL"), g.lit(value.KindText, true)}
		default:
			vs = []string{g.pick("1", "5", "6"), g.pick("1", "3", "5", "1000", "NULL"), g.lit(value.KindInt, false)}
		}
		if g.one(15) {
			g.seen["insert wrong count"]++
			vs = vs[:len(vs)-1]
		}
		if g.one(15) {
			g.seen["insert wrong type"]++
			vs[0] = "'x'"
		}
		rows[i] = "(" + strings.Join(vs, ", ") + ")"
	}
	return "INSERT INTO " + tab + " VALUES " + strings.Join(rows, ", ") + ";"
}

func (g *p6Gen) update() string {
	g.seen["update"]++
	tab := g.pick("users", "users", "cities", "orders")
	s := p5Scope{table: tab}
	n := 1 + g.rng.Intn(2)
	sets := make([]string, n)
	for i := range sets {
		c, k := g.col(s)
		v := g.lit(k, true)
		if g.one(12) {
			g.seen["update wrong type"]++
			v = g.wrongLit(k)
		}
		sets[i] = c + " = " + v
	}
	where := ""
	if !g.one(3) {
		where = " WHERE " + g.cond([]p5Scope{s}, 0, 0, true)
	}
	return "UPDATE " + tab + " SET " + strings.Join(sets, ", ") + where + ";"
}

func (g *p6Gen) deleteStmt() string {
	g.seen["delete"]++
	tab := g.pick("users", "users", "cities", "orders")
	where := ""
	if !g.one(6) {
		where = " WHERE " + g.cond([]p5Scope{{table: tab}}, 0, 0, true)
	}
	return "DELETE FROM " + tab + where + ";"
}

// statement returns one statement, the SELECT it is (if it is one) and the
// index it creates if it succeeds (if it is a CREATE INDEX).
func (g *p6Gen) statement() (string, *p6Select, *p6Index) {
	switch r := g.rng.Intn(20); {
	case r < 4:
		s, ix := g.createIndex()
		return s, nil, ix
	case r < 7:
		return g.insert(), nil, nil
	case r < 9:
		return g.update(), nil, nil
	case r < 10:
		return g.deleteStmt(), nil, nil
	case r < 15:
		g.seen["single select"]++
		q := g.selectStmt(0)
		return q.build(false), &q, nil
	case r < 18:
		g.seen["join select"]++
		q := g.selectStmt(1 + g.rng.Intn(3))
		return q.build(false), &q, nil
	case r < 19:
		g.seen["plan"]++
		q := g.selectStmt(g.rng.Intn(4))
		return ".plan " + q.build(false), nil, nil
	}
	if g.one(2) {
		g.seen["create table"]++
		return "CREATE TABLE " + g.pick("ix_a", "ix_b", "users", "IX_C") + " (a INTEGER);", nil, nil
	}
	g.seen["broken"]++
	return g.pick("CREATE INDEX ix_a ON users(id);", "CREATE INDEX ON users(id) USING HASH;",
		"SELECT * FROM users WHERE;", "DROP INDEX ix_a;"), nil, nil
}

func TestPhase6RandomScripts(t *testing.T) {
	setup := batteryLines(t, 39, 44)
	g := &p6Gen{rng: rand.New(rand.NewSource(5555)), seen: map[string]int{}}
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
		var indexes []p6Index
		g.hot = nil
		fail := func(format string, args ...any) {
			t.Helper()
			t.Fatalf("script %d after:\n%s\n%s", s, strings.Join(script, "\n"), fmt.Sprintf(format, args...))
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
					return
				}
				matched := false
				for _, re := range p6Forms {
					if re.MatchString(r.Err.Error()) {
						matched = true
					}
				}
				if !matched {
					fail("%s: Err %q matches no form in the Phase 4, 5 or 6 tables", sql, r.Err)
				}
				for name, re := range p6Required {
					if re.MatchString(r.Err.Error()) {
						formSeen[name]++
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
			}
		}
		one := func(sql string) engine.Result {
			t.Helper()
			rs := fzExecute(t, e, sql)
			if len(rs) != 1 {
				fail("%s: got %d results, want 1", sql, len(rs))
			}
			check(sql, rs[0])
			return rs[0]
		}
		for n := 1 + g.rng.Intn(10); n > 0; n-- {
			stmt, q, ix := g.statement()
			script = append(script, stmt)
			r := one(stmt)
			if ix != nil && r.Err == nil {
				indexes = append(indexes, *ix)
				g.hot = indexes
				stats["index created"]++
			}
			if q == nil || r.Err != nil {
				continue
			}
			if r.Tag != engine.TagSelect {
				fail("%s: Tag %v, want TagSelect", stmt, r.Tag)
			}
			// The reference, run right after it, returns the same multiset.
			ref := q.build(true)
			r2 := one(ref)
			if r2.Err != nil || r2.Tag != engine.TagSelect {
				fail("%s succeeded but its reference\n%s\ngave Tag %v Err %v", stmt, ref, r2.Tag, r2.Err)
			}
			if strings.Join(r2.Columns, ",") != strings.Join(r.Columns, ",") {
				fail("reference %s: Columns %q, want %q", ref, r2.Columns, r.Columns)
			}
			if !rjSameRows(r.Rows, r2.Rows) {
				fail("%s gave %s\nits reference %s gave %s", stmt, showRows(r.Rows), ref, showRows(r2.Rows))
			}
			stats["compared"]++
			if len(r.Rows) > 0 {
				stats["compared nonempty"]++
			}
			// Coverage only: which access paths those comparisons exercised.
			p := one(".plan " + stmt)
			if p.Err != nil {
				fail(".plan %s: %v", stmt, p.Err)
			}
			plan := strings.Join(p.Plan, "\n")
			switch {
			case len(q.ons) == 0 && strings.Contains(plan, "(HASH)"):
				stats["compared hash scan"]++
			case len(q.ons) == 0 && strings.Contains(plan, "(BTREE): ") && strings.Contains(plan, " = "):
				stats["compared btree scan"]++
			case len(q.ons) > 0 && strings.Contains(plan, "IndexScan"):
				stats["compared index join"]++
			}
			if len(q.ons) == 0 && regexp.MustCompile(`\(BTREE\): \S+ (<|<=|>|>=|BETWEEN) `).MatchString(plan) {
				stats["compared btree range"]++
			}
		}
		// At the end of the script, every index finds, for each value its
		// column holds (and one absent value), what the reference finds.
		for _, ix := range indexes {
			vals := one("SELECT " + ix.column + " FROM " + ix.table + ";")
			if vals.Err != nil {
				fail("reading %s.%s: %v", ix.table, ix.column, vals.Err)
			}
			keys := map[string]value.Value{}
			for _, row := range vals.Rows {
				if row[0].Kind != value.KindNull {
					keys[rowKey(row)] = row[0]
				}
			}
			if len(vals.Rows) > 0 && vals.Rows[0][0].Kind == value.KindText || ix.column == "name" {
				keys["absent"] = value.Text("absent")
			} else {
				keys["absent"] = value.Int(-777)
			}
			for _, v := range keys {
				got, err := e.IndexLookup(ix.name, v)
				if err != nil {
					fail("IndexLookup(%q, %s): %v", ix.name, lit(v), err)
				}
				ref := "SELECT * FROM " + ix.table + " WHERE (" + ix.column + " = " + lit(v) + ") = TRUE;"
				want := one(ref)
				if want.Err != nil {
					fail("%s: %v", ref, want.Err)
				}
				if !rjSameRows(got, want.Rows) {
					fail("IndexLookup(%q, %s) gave %s\n%s gave %s", ix.name, lit(v), showRows(got), ref, showRows(want.Rows))
				}
				stats["lookups"]++
				if len(got) > 0 {
					stats["lookups nonempty"]++
				}
			}
		}
	}
	for _, f := range []string{"create index", "insert", "update", "delete", "single select", "join select",
		"plan", "create table", "broken", "0 joins", "1 joins", "2 joins", "3 joins", "repeated alias",
		"literal first", "between", "mistyped", "or", "parenthesised", "or in ON", "bare ref",
		"text over 1312", "hot where", "insert wrong count", "insert wrong type", "update wrong type"} {
		if g.seen[f] == 0 {
			t.Errorf("generator never produced %q", f)
		}
	}
	for name, re := range p6Required {
		if formSeen[name] == 0 {
			t.Errorf("no error matched the Phase 6 form %q (%s)", name, re)
		}
	}
	for k, min := range map[string]int{"parse": 20, "index created": 1000, "compared": 2000,
		"compared nonempty": 1000, "compared hash scan": 100, "compared btree scan": 100,
		"compared btree range": 100, "compared index join": 100, "lookups": 2000, "lookups nonempty": 1000} {
		if stats[k] < min {
			t.Errorf("only %d of %q, want at least %d", stats[k], k, min)
		}
	}
	t.Logf("generator %v\nforms %v\nstats %v", g.seen, formSeen, stats)
}
