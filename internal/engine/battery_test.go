package engine_test

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"regexp"
	"strings"
	"testing"

	"lusql/internal/ast"
	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/parser"
	"lusql/internal/value"
)

// --- helpers (Step 38) ---

// batteryStarts lists the line each of battery.sql's 94 statements starts
// on, in file order (Step 28's acceptance line).
var batteryStarts = []int{
	39, 40, 41, 42, 43, 44,
	53, 54, 55, 56, 57, 58, 59, 60, 61,
	69, 70, 71, 74, 75, 76, 77, 78, 81, 82, 83, 84, 85, 86, 89, 90, 91, 92, 95, 96, 99, 100, 101, 102,
	112, 115, 119, 122, 126, 131, 135, 139,
	153, 154, 156, 157, 158, 159, 160, 162, 163, 164, 165, 166,
	175, 176, 177, 178, 179, 180, 181, 182, 183, 184, 185, 186, 187, 188,
	194, 195, 196, 197, 198,
	207, 208, 209, 210, 211, 212, 213, 214, 215, 216, 217, 218, 219, 220,
	226, 227,
}

// batteryRun runs the whole of battery.sql in one Execute call on a New
// engine and returns its Results keyed by starting line.
func batteryRun(t *testing.T) (*engine.Engine, map[int]engine.Result) {
	t.Helper()
	data, err := os.ReadFile("../../acceptance/battery.sql")
	if err != nil {
		t.Fatalf("reading battery: %v", err)
	}
	e := engine.New()
	rs := e.Execute(string(data))
	if len(rs) != 94 || len(batteryStarts) != 94 {
		t.Fatalf("got %d results, want 94", len(rs))
	}
	byLine := map[int]engine.Result{}
	for i, r := range rs {
		checkErrShape(t, r)
		byLine[batteryStarts[i]] = r
	}
	return e, byLine
}

func bOK(t *testing.T, rs map[int]engine.Result, line int, tag engine.Tag) engine.Result {
	t.Helper()
	r := rs[line]
	if r.Err != nil {
		t.Fatalf("line %d: unexpected error %v", line, r.Err)
	}
	if r.Tag != tag {
		t.Fatalf("line %d: Tag = %v, want %v", line, r.Tag, tag)
	}
	return r
}

func bCount(t *testing.T, rs map[int]engine.Result, line int, tag engine.Tag, n int) {
	t.Helper()
	if r := bOK(t, rs, line, tag); r.Count != n {
		t.Fatalf("line %d: Count = %d, want %d", line, r.Count, n)
	}
}

// bRows requires a successful SELECT whose rows are want as a multiset.
func bRows(t *testing.T, rs map[int]engine.Result, line int, want ...[]value.Value) engine.Result {
	t.Helper()
	r := bOK(t, rs, line, engine.TagSelect)
	if r.Count != len(r.Rows) || len(r.Rows) != len(want) {
		t.Fatalf("line %d: Count %d, rows %s, want %s", line, r.Count, showRows(r.Rows), showRows(want))
	}
	wantRows(t, r.Rows, want...)
	return r
}

func bUsers(t *testing.T, rs map[int]engine.Result, line int, want ...[]value.Value) {
	t.Helper()
	r := bRows(t, rs, line, want...)
	wantColumns(t, r.Columns, "id", "name", "age", "city_id")
}

func bErr[E error](t *testing.T, rs map[int]engine.Result, line int, tag engine.Tag, msg string) {
	t.Helper()
	r := rs[line]
	if r.Err == nil {
		t.Fatalf("line %d: Err nil, want %q", line, msg)
	}
	if len(r.Rows) != 0 || r.Count != 0 || len(r.Plan) != 0 {
		t.Fatalf("line %d: Err %v with Rows %d, Count %d, Plan %q", line, r.Err, len(r.Rows), r.Count, r.Plan)
	}
	wantErr[E](t, r, tag, msg)
}

func bPlan(t *testing.T, rs map[int]engine.Result, line int, want ...string) {
	t.Helper()
	r := rs[line]
	planShape(t, fmt.Sprintf("line %d", line), r)
	if r.Err != nil || strings.Join(r.Plan, "\n") != strings.Join(want, "\n") {
		t.Fatalf("line %d: Err %v Plan:%s\nwant:%s", line, r.Err, showPlan(r.Plan), showPlan(want))
	}
}

// --- acceptance 8: the whole battery, sections 1–3 ---

func TestBatterySections1To3(t *testing.T) {
	_, rs := batteryRun(t)
	for _, l := range []int{39, 40, 41, 53} {
		bOK(t, rs, l, engine.TagCreateTable)
	}
	bCount(t, rs, 42, engine.TagInsert, 4)
	bCount(t, rs, 43, engine.TagInsert, 3)
	bCount(t, rs, 44, engine.TagInsert, 4)
	for _, l := range []int{54, 57, 58} {
		bCount(t, rs, l, engine.TagInsert, 1)
	}
	bOK(t, rs, 55, engine.TagAlterTable)
	r := bRows(t, rs, 56, row(I(1), S("x"), N))
	wantColumns(t, r.Columns, "a", "b", "c")
	bRows(t, rs, 59, row(I(2), S("y"), B(true)))
	bOK(t, rs, 60, engine.TagDropTable)
	bOK(t, rs, 61, engine.TagDropTable)

	bUsers(t, rs, 69, uAda, uBen, uCy, uZoe)
	r = bRows(t, rs, 70, project(usersRows(), cAge, cName)...)
	wantColumns(t, r.Columns, "age", "name")
	r = bRows(t, rs, 71, row(S("Cy"), I(40)))
	wantColumns(t, r.Columns, "name", "age")
	bUsers(t, rs, 74, uAda, uZoe)
	bUsers(t, rs, 75, uCy)
	bUsers(t, rs, 76, uAda, uZoe)
	bUsers(t, rs, 77, uAda, uZoe)
	bUsers(t, rs, 78, uAda, uCy, uZoe)
	bUsers(t, rs, 81, uAda)
	bUsers(t, rs, 82, uBen, uCy, uZoe)
	bUsers(t, rs, 83, uAda, uBen)
	bUsers(t, rs, 84, uAda, uBen, uCy)
	bUsers(t, rs, 85, uZoe)
	bUsers(t, rs, 86, uCy, uZoe)
	bUsers(t, rs, 89, uAda)
	bUsers(t, rs, 90, uAda, uBen, uCy)
	bUsers(t, rs, 91, uAda, uCy)
	bUsers(t, rs, 92, uAda)
	bUsers(t, rs, 95, uZoe)
	bUsers(t, rs, 96)
	bUsers(t, rs, 99, uBen)
	bUsers(t, rs, 100, uAda, uCy, uZoe)
	r = bOK(t, rs, 101, engine.TagSelect)
	wantOrder(t, r.Rows, uAda, uBen, uCy, uZoe)
	r = bOK(t, rs, 102, engine.TagSelect)
	wantColumns(t, r.Columns, "name", "age")
	wantGroups(t, r.Rows, grp(row(S("Ada"), I(30)), row(S("Zoe"), I(30))), grp(row(S("Cy"), I(40))))
}

// --- acceptance 9: sections 4–7 ---

func TestBatterySections4To7(t *testing.T) {
	_, rs := batteryRun(t)
	three := [][]value.Value{
		row(S("Ada"), S("Zagreb"), I(50)), row(S("Ada"), S("Zagreb"), I(20)), row(S("Cy"), S("Split"), I(99)),
	}
	for _, c := range []struct {
		line int
		cols []string
		want [][]value.Value
	}{
		{112, nn, line112Rows()},
		{115, nn, pairs([2]string{"Ada", "Zagreb"}, [2]string{"Cy", "Split"})},
		{119, nn, line112Rows()},
		{122, nn, nil},
		{126, []string{"name"}, names("Cy")},
		{131, nnt, three},
		{135, nnt, three},
		{139, nnt, grp(row(S("Ada"), S("Zagreb"), I(50)))},
	} {
		r := bRows(t, rs, c.line, c.want...)
		wantColumns(t, r.Columns, c.cols...)
	}
	for _, l := range []int{153, 154} {
		bErr[*dberr.ExecError](t, rs, l, engine.TagCreateIndex, "exec error: CREATE INDEX is not supported yet")
	}
	bUsers(t, rs, 156, uZoe)
	bUsers(t, rs, 157, uAda, uCy, uZoe)
	bUsers(t, rs, 158, uAda, uZoe)
	bUsers(t, rs, 159, uAda, uCy, uZoe)
	bUsers(t, rs, 160, uCy, uZoe)
	bPlan(t, rs, 162, usersProject, "  Filter users.id = 1000", "    SeqScan users")
	bPlan(t, rs, 163, usersProject, "  Filter users.name = 'Ada'", "    SeqScan users")
	bPlan(t, rs, 164, usersProject, "  Filter users.age >= 30", "    SeqScan users")
	bPlan(t, rs, 165, usersProject, "  Filter users.id > 2", "    SeqScan users")
	bErr[*dberr.ExecError](t, rs, 166, engine.TagPlan, "exec error: joins are not supported yet")

	for _, c := range []struct {
		line int
		tag  engine.Tag
		n    int
	}{
		{175, engine.TagInsert, 1}, {176, engine.TagUpdate, 1}, {177, engine.TagDelete, 1},
		{178, engine.TagUpdate, 0}, {179, engine.TagDelete, 0}, {180, engine.TagInsert, 1},
		{181, engine.TagUpdate, 1}, {182, engine.TagInsert, 1}, {183, engine.TagUpdate, 4},
		{184, engine.TagUpdate, 1}, {187, engine.TagDelete, 1}, {195, engine.TagInsert, 2},
		{197, engine.TagInsert, 1},
	} {
		bCount(t, rs, c.line, c.tag, c.n)
	}
	bUsers(t, rs, 185, uCy)
	bUsers(t, rs, 186, row(I(1000), S("Zed"), I(31), N))
	bUsers(t, rs, 188)
	bOK(t, rs, 194, engine.TagCreateTable)
	r := bRows(t, rs, 196)
	wantColumns(t, r.Columns, "a", "b")
	r = bRows(t, rs, 198, row(S("L'Aquila")))
	wantColumns(t, r.Columns, "name")
}

// --- acceptance 10: sections 8–9 ---

func TestBatterySections8To9(t *testing.T) {
	e, rs := batteryRun(t)
	bOK(t, rs, 207, engine.TagCreateTable)
	bErr[*dberr.ExecError](t, rs, 208, engine.TagCreateTable, `exec error: table "t" already exists`)
	bOK(t, rs, 209, engine.TagDropTable)
	bErr[*dberr.BindError](t, rs, 210, engine.TagDropTable, `bind error: table "nope" does not exist`)
	bErr[*dberr.ExecError](t, rs, 211, engine.TagCreateTable, `exec error: column "a" specified more than once in table "t"`)
	bErr[*dberr.TypeError](t, rs, 212, engine.TagCreateTable, `type error: unknown type "foo"`)
	bErr[*dberr.TypeError](t, rs, 213, engine.TagUpdate, `type error: column "age" is INTEGER but the value is TEXT`)
	bErr[*dberr.TypeError](t, rs, 214, engine.TagSelect, `type error: cannot compare INTEGER with TEXT`)
	bErr[*dberr.BindError](t, rs, 216, engine.TagSelect, `bind error: column "nope" does not exist`)
	bErr[*dberr.BindError](t, rs, 217, engine.TagSelect, `bind error: table "nope" does not exist`)
	bErr[*dberr.ParseError](t, rs, 218, engine.TagNone, `parse error at 218:1: unexpected "SELET"`)
	bErr[*dberr.BindError](t, rs, 219, engine.TagInsert, `bind error: INSERT row 1 has 2 values, expected 4`)
	bErr[*dberr.TypeError](t, rs, 220, engine.TagInsert, `type error: column "id" is INTEGER but the value is TEXT`)
	bCount(t, rs, 226, engine.TagDelete, 5)
	bUsers(t, rs, 227)

	r := selectAll(t, e, "cities")
	wantRows(t, r.Rows, row(I(10), S("Zagreb")), row(I(20), S("Split")), row(I(30), S("Rijeka")), row(I(40), S("L'Aquila")))
	r = selectAll(t, e, "orders")
	wantRows(t, r.Rows, row(I(1), I(1), I(0)), row(I(2), I(1), I(0)), row(I(3), I(3), I(0)), row(I(4), I(1000), I(0)))
	r = selectAll(t, e, "users")
	wantRows(t, r.Rows)
}

// --- acceptance 11: 10000 random scripts ---

// fzPinned are the message forms of the Phase 4 conventions table (without
// the row-too-large ExecError, which the generator never provokes).
var fzPinned = []*regexp.Regexp{
	regexp.MustCompile(`^exec error: table "[a-z_][a-z0-9_]*" already exists$`),
	regexp.MustCompile(`^exec error: column "[a-z_][a-z0-9_]*" specified more than once in table "[a-z_][a-z0-9_]*"$`),
	regexp.MustCompile(`^exec error: column "[a-z_][a-z0-9_]*" of table "[a-z_][a-z0-9_]*" already exists$`),
	regexp.MustCompile(`^exec error: CREATE INDEX is not supported yet$`),
	regexp.MustCompile(`^exec error: joins are not supported yet$`),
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

// fzOptional are the forms of fzPinned that TestBatteryRandomScripts allows
// but doesn't require to be matched (Step 41: the joins message is gone from
// SELECT and only rare `.plan`s keep it; Step 42 requires the other two).
var fzOptional = map[string]bool{
	`^exec error: joins are not supported yet$`:                            true,
	`^bind error: column "[a-z_][a-z0-9_]*" is ambiguous$`:                 true,
	`^bind error: table name "[a-z_][a-z0-9_]*" specified more than once$`: true,
}

type fzGen struct {
	rng  *rand.Rand
	seen map[string]int
}

func (g *fzGen) pick(xs ...string) string { return xs[g.rng.Intn(len(xs))] }

func (g *fzGen) table() string {
	return g.pick("users", "cities", "orders", "t", "n", "nope", "Users")
}

func (g *fzGen) column() string {
	return g.pick("id", "name", "age", "city_id", "user_id", "total", "a", "b", "nope", "ID")
}

func (g *fzGen) typ() string {
	return g.pick("INTEGER", "BIGINT", "TEXT", "VARCHAR", "VARCHAR(10)", "BOOLEAN", "boolean", "foo")
}

func (g *fzGen) literal() string {
	g.seen["literal"]++
	return g.pick("0", "1", "3", "30", "1000", "-7", "9223372036854775807", "-9223372036854775808",
		"''", "'Ada'", "'x'", "'L''Aquila'", "'a;b'", "'--c'", "TRUE", "FALSE", "true", "NULL")
}

// colRef is a column, sometimes qualified by a table or alias name.
func (g *fzGen) colRef() string {
	if g.rng.Intn(4) == 0 {
		return g.pick("users", "u", "c", "o", "x", "t", "cities") + "." + g.column()
	}
	return g.column()
}

func (g *fzGen) operand(d int) string {
	switch {
	case d > 0 && g.rng.Intn(4) == 0:
		return "(" + g.expr(d-1) + ")"
	case g.rng.Intn(2) == 0:
		return g.colRef()
	}
	return g.literal()
}

// expr is a random WHERE/ON expression up to depth d from every form, typed
// or not.
func (g *fzGen) expr(d int) string {
	if d == 0 {
		return g.operand(0)
	}
	switch g.rng.Intn(7) {
	case 0:
		g.seen["and"]++
		return g.expr(d-1) + " AND " + g.expr(d-1)
	case 1:
		g.seen["or"]++
		return g.expr(d-1) + " OR " + g.expr(d-1)
	case 2, 3:
		g.seen["cmp"]++
		return g.operand(d-1) + " " + g.pick("=", "<>", "<", "<=", ">", ">=") + " " + g.operand(d-1)
	case 4:
		g.seen["is"]++
		return g.operand(d-1) + g.pick(" IS NULL", " IS NOT NULL")
	case 5:
		g.seen["between"]++
		return g.operand(d-1) + " BETWEEN " + g.operand(d-1) + " AND " + g.operand(d-1)
	}
	return g.operand(d)
}

func (g *fzGen) where() string {
	if g.rng.Intn(3) == 0 {
		return ""
	}
	return " WHERE " + g.expr(1+g.rng.Intn(3))
}

func (g *fzGen) list(n int, f func() string) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = f()
	}
	return strings.Join(parts, ", ")
}

func (g *fzGen) selectStmt() string {
	var b strings.Builder
	b.WriteString("SELECT ")
	if g.rng.Intn(3) == 0 {
		b.WriteString("*")
	} else {
		b.WriteString(g.list(1+g.rng.Intn(3), g.colRef))
	}
	b.WriteString(" FROM " + g.table())
	if g.rng.Intn(3) == 0 {
		b.WriteString(" " + g.pick("u", "c", "o", "x"))
	}
	if g.rng.Intn(8) == 0 {
		g.seen["join"]++
		b.WriteString(" JOIN " + g.table() + " " + g.pick("u", "c", "o") + " ON " + g.expr(1))
	}
	b.WriteString(g.where())
	if g.rng.Intn(3) == 0 {
		b.WriteString(" ORDER BY " + g.list(1+g.rng.Intn(2), func() string {
			return g.colRef() + g.pick("", " ASC", " DESC")
		}))
	}
	return b.String() + ";"
}

func (g *fzGen) statement() string {
	switch g.rng.Intn(13) {
	case 0:
		g.seen["create"]++
		return "CREATE TABLE " + g.table() + " (" + g.list(1+g.rng.Intn(3), func() string {
			return g.column() + " " + g.typ()
		}) + ");"
	case 1:
		g.seen["drop"]++
		return "DROP TABLE " + g.pick("", "IF EXISTS ") + g.table() + ";"
	case 2:
		g.seen["alter"]++
		return "ALTER TABLE " + g.table() + " ADD COLUMN " + g.column() + " " + g.typ() + ";"
	case 3:
		g.seen["index"]++
		return "CREATE INDEX " + g.pick("i", "idx") + " ON " + g.table() + "(" + g.column() + ") USING " +
			g.pick("HASH", "BTREE") + ";"
	case 4, 5:
		g.seen["insert"]++
		cols := ""
		n := 1 + g.rng.Intn(4)
		if g.rng.Intn(3) == 0 {
			cols = " (" + g.list(1+g.rng.Intn(3), g.column) + ")"
		}
		return "INSERT INTO " + g.table() + cols + " VALUES " + g.list(1+g.rng.Intn(3), func() string {
			k := n
			if g.rng.Intn(6) == 0 {
				k = 1 + g.rng.Intn(5)
			}
			return "(" + g.list(k, g.literal) + ")"
		}) + ";"
	case 6:
		g.seen["update"]++
		return "UPDATE " + g.table() + " SET " + g.list(1+g.rng.Intn(3), func() string {
			return g.column() + " = " + g.literal()
		}) + g.where() + ";"
	case 7:
		g.seen["delete"]++
		return "DELETE FROM " + g.table() + g.where() + ";"
	case 8, 9:
		g.seen["select"]++
		return g.selectStmt()
	case 10:
		g.seen["plan"]++
		return ".plan " + g.selectStmt()
	case 11:
		if g.rng.Intn(3) == 0 {
			g.seen["exit"]++
			return ".exit;"
		}
		g.seen["select"]++
		return g.selectStmt()
	}
	g.seen["broken"]++
	return g.pick("SELET * FROM users;", "SELECT * FROM;", "INSERT INTO users VALUES (1 + 2);",
		".foo;", "SELECT * FROM users WHERE age != 1;", "UPDATE users SET age = age;",
		"SELECT * FROM users WHERE name = 'x;")
}

func fzTag(t *testing.T, s ast.Statement) engine.Tag {
	switch s.(type) {
	case ast.CreateTable:
		return engine.TagCreateTable
	case ast.DropTable:
		return engine.TagDropTable
	case ast.AddColumn:
		return engine.TagAlterTable
	case ast.CreateIndex:
		return engine.TagCreateIndex
	case ast.Insert:
		return engine.TagInsert
	case ast.Update:
		return engine.TagUpdate
	case ast.Delete:
		return engine.TagDelete
	case ast.Select:
		return engine.TagSelect
	case ast.Plan:
		return engine.TagPlan
	case ast.Exit:
		return engine.TagExit
	}
	t.Fatalf("test bug: statement %T", s)
	return engine.TagNone
}

// fzExecute runs script, turning a panic into a test failure that names it.
func fzExecute(t *testing.T, e *engine.Engine, script string) (rs []engine.Result) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("Execute panicked: %v\nscript:\n%s", p, script)
		}
	}()
	return e.Execute(script)
}

func TestBatteryRandomScripts(t *testing.T) {
	setup := batteryLines(t, 39, 44)
	g := &fzGen{rng: rand.New(rand.NewSource(3838)), seen: map[string]int{}}
	tags := map[engine.Tag]int{}
	forms := map[int]int{}
	errSeen := map[string]int{}
	for s := 0; s < 10000; s++ {
		e := engine.New()
		for i, r := range e.Execute(setup) {
			if r.Err != nil {
				t.Fatalf("setup statement %d: %v", i, r.Err)
			}
		}
		var stmts []string
		for n := 1 + g.rng.Intn(8); n > 0; n-- {
			stmts = append(stmts, g.statement())
		}
		script := strings.Join(stmts, "\n")
		parsed := parser.ParseScript(script)
		want := len(parsed)
		for i, p := range parsed {
			if p.Err == nil {
				if _, ok := p.Stmt.(ast.Exit); ok {
					want = i + 1
					break
				}
			}
		}
		rs := fzExecute(t, e, script)
		fail := func(format string, args ...any) {
			t.Helper()
			t.Fatalf("script %d:\n%s\n%s", s, script, fmt.Sprintf(format, args...))
		}
		if len(rs) != want {
			fail("got %d results, want %d", len(rs), want)
		}
		for i, r := range rs {
			tags[r.Tag]++
			if parsed[i].Err != nil {
				var pe *dberr.ParseError
				if r.Tag != engine.TagNone || !errors.As(r.Err, &pe) || r.Err.Error() != parsed[i].Err.Error() {
					fail("result %d: Tag %v Err %v, want TagNone and the ParseError %v", i, r.Tag, r.Err, parsed[i].Err)
				}
			} else if tag := fzTag(t, parsed[i].Stmt); r.Tag != tag {
				fail("result %d: Tag %v, want %v", i, r.Tag, tag)
			}
			if r.Err != nil {
				kinds := errKinds(r.Err)
				if len(kinds) != 1 || !strings.HasPrefix(r.Err.Error(), kindPrefix[kinds[0]]) {
					fail("result %d: Err %q (%T) is kinds %v", i, r.Err, r.Err, kinds)
				}
				if kinds[0] == "parse" {
					if r.Tag != engine.TagNone {
						fail("result %d: ParseError %v with Tag %v", i, r.Err, r.Tag)
					}
					errSeen["parse"]++
				} else {
					matched := false
					for k, re := range fzPinned {
						if re.MatchString(r.Err.Error()) {
							matched = true
							forms[k]++
						}
					}
					if !matched {
						fail("result %d: Err %q matches no form in the Phase 4 conventions table", i, r.Err)
					}
				}
			}
			switch r.Tag {
			case engine.TagSelect:
				if r.Count != len(r.Rows) {
					fail("result %d: Count %d, len(Rows) %d", i, r.Count, len(r.Rows))
				}
				for j, row := range r.Rows {
					if len(row) != len(r.Columns) {
						fail("result %d row %d: %d values, %d Columns", i, j, len(row), len(r.Columns))
					}
				}
				if r.Err == nil {
					errSeen["select ok"]++
				}
			case engine.TagPlan:
				if len(r.Columns) != 0 || len(r.Rows) != 0 || r.Count != 0 {
					fail("result %d: .plan with Columns %q Rows %d Count %d", i, r.Columns, len(r.Rows), r.Count)
				}
				if r.Err != nil && len(r.Plan) != 0 {
					fail("result %d: .plan Err %v with Plan %q", i, r.Err, r.Plan)
				}
				if r.Err == nil {
					errSeen["plan ok"]++
				}
			}
		}
	}
	for _, f := range []string{"create", "drop", "alter", "index", "insert", "update", "delete", "select",
		"plan", "exit", "broken", "join", "and", "or", "cmp", "is", "between", "literal"} {
		if g.seen[f] == 0 {
			t.Errorf("generator never produced %q", f)
		}
	}
	for tag := engine.TagNone; tag <= engine.TagExit; tag++ {
		if tags[tag] == 0 {
			t.Errorf("no Result had Tag %v", tag)
		}
	}
	for k, re := range fzPinned {
		if forms[k] == 0 && !fzOptional[re.String()] {
			t.Errorf("no error matched %s", re)
		}
	}
	for _, o := range []string{"parse", "select ok", "plan ok"} {
		if errSeen[o] < 50 {
			t.Errorf("only %d results of kind %q", errSeen[o], o)
		}
	}
}
