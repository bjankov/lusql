package engine_test

import (
	"fmt"
	"math"
	"math/rand"
	"strings"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// --- helpers (Step 52) ---
//
// Every result here is compared as a multiset (D-45, Phase 4 result-order
// rule) or, with ORDER BY, in order. The reference for a WHERE C is the same
// SELECT with `WHERE (C) = TRUE`, which no index serves; each reference's own
// `.plan` is checked to hold no IndexScan.

// isRefCond is the reference condition for cond. A bare column (`f`) would
// read `f = TRUE` once the parser drops the parentheses, which an index
// serves, so it is written `(f = TRUE) = TRUE` instead.
func isRefCond(cond string) string {
	if !strings.ContainsAny(cond, " ()") {
		return "(" + cond + " = TRUE) = TRUE"
	}
	return "(" + cond + ") = TRUE"
}

// isSelect builds `<head> WHERE <cond><tail>;`.
func isSelect(head, cond, tail string) string {
	return head + " WHERE " + cond + tail + ";"
}

// isPlanText runs `.plan sql` and returns its lines, requiring Err nil.
func isPlanText(t *testing.T, e *engine.Engine, sql string) []string {
	t.Helper()
	r := ex(t, e, ".plan "+sql)
	planShape(t, sql, r)
	if r.Err != nil {
		t.Fatalf(".plan %.200q: unexpected error %v", sql, r.Err)
	}
	return r.Plan
}

// isSame runs `<head> WHERE <cond><tail>` and its reference and requires the
// same Columns and the same rows as a multiset. It returns the rows.
func isSame(t *testing.T, e *engine.Engine, head, cond, tail string) [][]value.Value {
	t.Helper()
	sql := isSelect(head, cond, tail)
	ref := isSelect(head, isRefCond(cond), tail)
	for _, l := range isPlanText(t, e, ref) {
		if strings.Contains(l, "IndexScan") {
			t.Fatalf("test bug: reference %.200q plans an IndexScan: %q", ref, l)
		}
	}
	got := selectOK(t, e, sql)
	want := selectOK(t, e, ref)
	if got.Count != len(got.Rows) {
		t.Fatalf("%.200q: Count = %d, len(Rows) = %d", sql, got.Count, len(got.Rows))
	}
	wantColumns(t, got.Columns, want.Columns...)
	if msg := sameRows(got.Rows, want.Rows); msg != "" {
		t.Fatalf("%.200q vs its reference: %s", sql, msg)
	}
	return got.Rows
}

// isCheck requires `.plan` of `<head> WHERE <cond><tail>` to print exactly
// plan, and the SELECT to return what its reference returns; it returns the
// rows.
func isCheck(t *testing.T, e *engine.Engine, head, cond, tail string, plan ...string) [][]value.Value {
	t.Helper()
	planOK(t, e, ".plan "+isSelect(head, cond, tail), plan...)
	return isSame(t, e, head, cond, tail)
}

// isUsers checks `SELECT * FROM users WHERE <cond>`: its plan is
// usersProject over plan (indented by the caller as the Plan prints it), and
// its rows are want and its reference's.
func isUsers(t *testing.T, e *engine.Engine, cond string, want [][]value.Value, plan ...string) {
	t.Helper()
	got := isCheck(t, e, "SELECT * FROM users", cond, "", append([]string{usersProject}, plan...)...)
	if msg := sameRows(got, want); msg != "" {
		t.Fatalf("WHERE %s: %s", cond, msg)
	}
}

// isScan is the IndexScan line of users (one level below usersProject).
func isScan(index, method, cond string) string {
	return "  IndexScan users USING " + index + " (" + method + "): " + cond
}

// isScanUnder is the IndexScan line of users below a Filter.
func isScanUnder(index, method, cond string) string {
	return "    IndexScan users USING " + index + " (" + method + "): " + cond
}

func isFilter(cond string) string { return "  Filter " + cond }

var isSeq = "    SeqScan users"

func isRows(rows ...[]value.Value) [][]value.Value { return rows }

// --- a model of the conventions, for generated conditions ---

// isN is a condition node: a column, a literal, a comparison, AND, OR,
// IS [NOT] NULL or BETWEEN.
type isN struct {
	k       string // col lit cmp and or is btw
	op      string // cmp: the operator; is: "IS NULL" or "IS NOT NULL"
	name    string // col: the column
	qual    bool   // col: written qualified by the scope name
	v       value.Value
	a, b, c *isN
}

func iC(name string) *isN                 { return &isN{k: "col", name: name} }
func iL(v value.Value) *isN               { return &isN{k: "lit", v: v} }
func iCmp(l *isN, op string, r *isN) *isN { return &isN{k: "cmp", op: op, a: l, b: r} }
func iOr(l, r *isN) *isN                  { return &isN{k: "or", a: l, b: r} }
func iIs(x *isN, not bool) *isN {
	if not {
		return &isN{k: "is", op: "IS NOT NULL", a: x}
	}
	return &isN{k: "is", op: "IS NULL", a: x}
}
func iBtw(x, lo, hi *isN) *isN { return &isN{k: "btw", a: x, b: lo, c: hi} }

// iAnd ANDs xs left-associatively.
func iAnd(xs ...*isN) *isN {
	n := xs[0]
	for _, x := range xs[1:] {
		n = &isN{k: "and", a: n, b: x}
	}
	return n
}

// cl is `column op literal`; lc is `literal op column`.
func cl(col, op string, v value.Value) *isN { return iCmp(iC(col), op, iL(v)) }
func lc(v value.Value, op, col string) *isN { return iCmp(iL(v), op, iC(col)) }

func (n *isN) atom() bool { return n.k == "col" || n.k == "lit" }

// sql writes n as SQL. Operands of comparisons, IS and BETWEEN that aren't
// atoms are parenthesised, as are AND operands that are AND or OR and OR
// operands that are AND, so an AND inside parentheses occurs too.
func (n *isN) sql(sc string) string {
	wrap := func(x *isN, when ...string) string {
		s := x.sql(sc)
		if x.atom() {
			return s
		}
		if len(when) == 0 {
			return "(" + s + ")"
		}
		for _, k := range when {
			if x.k == k {
				return "(" + s + ")"
			}
		}
		return s
	}
	switch n.k {
	case "col":
		if n.qual {
			return sc + "." + n.name
		}
		return n.name
	case "lit":
		return lit(n.v)
	case "cmp":
		return wrap(n.a) + " " + n.op + " " + wrap(n.b)
	case "and":
		return wrap(n.a, "and", "or") + " AND " + wrap(n.b, "and", "or")
	case "or":
		return wrap(n.a, "and") + " OR " + wrap(n.b, "and")
	case "is":
		return wrap(n.a) + " " + n.op
	case "btw":
		return wrap(n.a) + " BETWEEN " + wrap(n.b) + " AND " + wrap(n.c)
	}
	panic("test bug: node " + n.k)
}

// show prints n in the Phase 4 SQL form: columns qualified by sc,
// parentheses only around an OR operand of AND and around a non-atom
// operand of a comparison, IS or BETWEEN.
func (n *isN) show(sc string) string {
	opnd := func(x *isN) string {
		if x.atom() {
			return x.show(sc)
		}
		return "(" + x.show(sc) + ")"
	}
	switch n.k {
	case "col":
		return sc + "." + n.name
	case "lit":
		return lit(n.v)
	case "cmp":
		return opnd(n.a) + " " + n.op + " " + opnd(n.b)
	case "and":
		return isAndOperand(n.a, sc) + " AND " + isAndOperand(n.b, sc)
	case "or":
		return n.a.show(sc) + " OR " + n.b.show(sc)
	case "is":
		return opnd(n.a) + " " + n.op
	case "btw":
		return opnd(n.a) + " BETWEEN " + opnd(n.b) + " AND " + opnd(n.c)
	}
	panic("test bug: node " + n.k)
}

func isAndOperand(n *isN, sc string) string {
	if n.k == "or" {
		return "(" + n.show(sc) + ")"
	}
	return n.show(sc)
}

// conjuncts splits n at top-level AND, in written order.
func (n *isN) conjuncts() []*isN {
	if n.k == "and" {
		return append(n.a.conjuncts(), n.b.conjuncts()...)
	}
	return []*isN{n}
}

// isUse is a usable conjunct, normalised: its column, whether it is an `=`,
// and its IndexScan text.
type isUse struct {
	col  string
	eq   bool
	text string
}

var isFlip = map[string]string{"=": "=", "<": ">", "<=": ">=", ">": "<", ">=": "<="}

// usable applies the conventions' usable-conjunct rule.
func (n *isN) usable(sc string) (isUse, bool) {
	nonNull := func(x *isN) bool { return x.k == "lit" && x.v.Kind != value.KindNull }
	switch n.k {
	case "cmp":
		if _, ok := isFlip[n.op]; !ok {
			return isUse{}, false
		}
		col, l, op := n.a, n.b, n.op
		if col.k == "lit" && l.k == "col" {
			col, l, op = l, col, isFlip[op]
		}
		if col.k != "col" || !nonNull(l) {
			return isUse{}, false
		}
		return isUse{col.name, op == "=", sc + "." + col.name + " " + op + " " + lit(l.v)}, true
	case "btw":
		if n.a.k != "col" || !nonNull(n.b) || !nonNull(n.c) {
			return isUse{}, false
		}
		return isUse{n.a.name, false, sc + "." + n.a.name + " BETWEEN " + lit(n.b.v) + " AND " + lit(n.c.v)}, true
	}
	return isUse{}, false
}

// isIx is an index of the model table, in creation order.
type isIx struct {
	name, col string
	hash      bool
}

// isWant is the Plan the conventions give a single-table SELECT on table
// (alias "" for none) with chain lines head (Project, then Sort if any) and
// WHERE where (nil for none), over indexes ixs listed in creation order. kind
// is "hash", "beq", "brange" or "" for SeqScan.
func isWant(table, alias string, head []string, where *isN, ixs []isIx) (plan []string, kind string) {
	sc := table
	if alias != "" {
		sc = alias
	}
	first := func(col string, hash bool) string {
		for _, ix := range ixs {
			if ix.col == col && ix.hash == hash {
				return ix.name
			}
		}
		return ""
	}
	var conj []*isN
	if where != nil {
		conj = where.conjuncts()
	}
	uses := make([]isUse, len(conj))
	ok := make([]bool, len(conj))
	for i, c := range conj {
		uses[i], ok[i] = c.usable(sc)
	}
	scanned := map[int]bool{}
	var scan string
	for tier := 0; tier < 3 && scan == ""; tier++ {
		for i := range conj {
			if !ok[i] || uses[i].eq != (tier < 2) {
				continue
			}
			name := first(uses[i].col, tier == 0)
			if name == "" {
				continue
			}
			method := "BTREE"
			kind = []string{"hash", "beq", "brange"}[tier]
			if tier == 0 {
				method = "HASH"
			}
			var texts []string
			if tier < 2 {
				scanned[i] = true
				texts = []string{uses[i].text}
			} else {
				for j := range conj {
					if ok[j] && !uses[j].eq && uses[j].col == uses[i].col {
						scanned[j] = true
						texts = append(texts, uses[j].text)
					}
				}
			}
			scan = "IndexScan " + table
			if alias != "" {
				scan += " " + alias
			}
			scan += " USING " + name + " (" + method + "): " + strings.Join(texts, " AND ")
			break
		}
	}
	chain := append([]string{}, head...)
	var rest []*isN
	for i, c := range conj {
		if !scanned[i] {
			rest = append(rest, c)
		}
	}
	switch {
	case len(rest) == 1:
		chain = append(chain, "Filter "+rest[0].show(sc))
	case len(rest) > 1:
		parts := make([]string, len(rest))
		for i, c := range rest {
			parts[i] = isAndOperand(c, sc)
		}
		chain = append(chain, "Filter "+strings.Join(parts, " AND "))
	}
	if scan == "" {
		scan = "SeqScan " + table
		if alias != "" {
			scan += " " + alias
		}
	}
	for i, l := range chain {
		plan = append(plan, strings.Repeat("  ", i)+l)
	}
	plan = append(plan, strings.Repeat("  ", len(chain))+scan)
	return plan, kind
}

// isCheckN checks a generated condition on `SELECT * FROM table [alias]`:
// the plan the model gives, and the reference's rows. It returns the kind of
// IndexScan.
func isCheckN(t *testing.T, e *engine.Engine, table, alias string, colNames []string, where *isN, ixs []isIx, tail, sortLine string) string {
	t.Helper()
	sc := table
	from := "SELECT * FROM " + table
	if alias != "" {
		sc = alias
		from += " " + alias
	}
	cols := make([]string, len(colNames))
	for i, c := range colNames {
		cols[i] = sc + "." + c
	}
	head := []string{"Project " + strings.Join(cols, ", ")}
	if sortLine != "" {
		head = append(head, "Sort "+sortLine)
	}
	want, kind := isWant(table, alias, head, where, ixs)
	cond := where.sql(sc)
	got := isPlanText(t, e, isSelect(from, cond, tail))
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf(".plan %.300q:\nPlan:%s\nwant:%s", isSelect(from, cond, tail), showPlan(got), showPlan(want))
	}
	isSame(t, e, from, cond, tail)
	return kind
}

// --- acceptance 1: the battery and errors.sql (battery_test.go, cli) ---

// TestIndexScanBatteryResultsAfterIndexes runs battery lines 156–160 on the
// fixture with lines 153–154 one at a time, and checks both their rows and
// their plans.
func TestIndexScanBatteryLines156To160(t *testing.T) {
	e := batteryIndexed(t)
	for _, c := range []struct {
		line int
		want [][]value.Value
	}{
		{156, isRows(uZoe)}, {157, isRows(uAda, uCy, uZoe)}, {158, isRows(uAda, uZoe)},
		{159, isRows(uAda, uCy, uZoe)}, {160, isRows(uCy, uZoe)},
	} {
		r := selectStarOK(t, e, batteryLine(t, c.line))
		wantColumns(t, r.Columns, "id", "name", "age", "city_id")
		if msg := sameRows(r.Rows, c.want); msg != "" {
			t.Fatalf("line %d: %s", c.line, msg)
		}
	}
	isUsers(t, e, "age = 30", isRows(uAda, uZoe), isScan("idx_users_age", "BTREE", "users.age = 30"))
	isUsers(t, e, "age BETWEEN 20 AND 40", isRows(uAda, uCy, uZoe), isScan("idx_users_age", "BTREE", "users.age BETWEEN 20 AND 40"))
	isUsers(t, e, "id > 2", isRows(uCy, uZoe), isFilter("users.id > 2"), isSeq)
}

func TestIndexScanBatteryPlanLines162To166(t *testing.T) {
	e := batteryIndexed(t)
	for _, c := range []struct {
		line int
		want []string
	}{
		{162, []string{usersProject, isScan("idx_users_id", "HASH", "users.id = 1000")}},
		{163, []string{usersProject, isFilter("users.name = 'Ada'"), isSeq}},
		{164, []string{usersProject, isScan("idx_users_age", "BTREE", "users.age >= 30")}},
		{165, []string{usersProject, isFilter("users.id > 2"), isSeq}},
	} {
		planOK(t, e, batteryLine(t, c.line), c.want...)
	}
	// Line 166: index nested loop (Step 53).
	planOK(t, e, batteryLines(t, 166, 167), "Project u.name, o.total", "  NestedLoopJoin", "    SeqScan orders o", "    IndexScan users u USING idx_users_id (HASH): u.id = o.user_id")
}

// TestIndexScanBatterySection6 runs lines 175–188 after lines 153–154 and
// checks the reads of lines 185, 186 and 188, which use the indexes after
// the writes maintained them.
func TestIndexScanBatterySection6(t *testing.T) {
	e := batteryIndexed(t)
	exOK(t, e, batteryLines(t, 175, 184))
	whereUsers(t, e, "id = 3", uCy)
	r := selectStarOK(t, e, batteryLine(t, 185))
	wantRows(t, r.Rows, uCy)
	r = selectStarOK(t, e, batteryLine(t, 186))
	wantRows(t, r.Rows, row(I(1000), S("Zed"), I(31), N))
	planOK(t, e, ".plan "+batteryLine(t, 186), usersProject, isScan("idx_users_age", "BTREE", "users.age = 31"))
	exOK(t, e, batteryLine(t, 187))
	r = selectStarOK(t, e, batteryLine(t, 188))
	wantRows(t, r.Rows)
	isSame(t, e, "SELECT * FROM users", "id = 2", "")
	isSame(t, e, "SELECT * FROM users", "age >= 0", "")
	isSame(t, e, "SELECT * FROM users", "age = 30", "")
}

// --- notes: binding and type checks come first, errors unchanged ---

func TestIndexScanErrorsUnchanged(t *testing.T) {
	e := batteryIndexed(t)
	msg := cmpMsg("INTEGER", "TEXT")
	selectErr[*dberr.TypeError](t, e, batteryLine(t, 214), msg)
	planErr[*dberr.TypeError](t, e, ".plan "+batteryLine(t, 214), msg)
	for _, c := range []struct{ cond, msg string }{
		{"id = 1000 AND age > 'hi'", msg},
		{"age > 'hi' AND id = 1000", msg},
		{"id = 'x'", msg},
		{"'x' = id", cmpMsg("TEXT", "INTEGER")},
		{"age BETWEEN 'a' AND 40", msg},
		{"id = 1000 AND nope = 1", nopeMsg},
		{"nope = 1 AND id = 1000", nopeMsg},
		{"id = 1000 AND age", argMsg("AND", "INTEGER")},
		{"age >= 30 AND u.age = 30", `bind error: unknown table or alias "u"`},
	} {
		sql := "SELECT * FROM users WHERE " + c.cond + ";"
		r := ex(t, e, sql)
		if r.Err == nil {
			t.Fatalf("%s: Err nil, want %q", sql, c.msg)
		}
		if r.Tag != engine.TagSelect || r.Err.Error() != c.msg || len(r.Rows) != 0 || r.Count != 0 {
			t.Fatalf("%s: Tag %v Err %q Rows %d Count %d, want TagSelect %q and no rows", sql, r.Tag, r.Err, len(r.Rows), r.Count, c.msg)
		}
		pr := ex(t, e, ".plan "+sql)
		planShape(t, sql, pr)
		if pr.Err == nil || pr.Err.Error() != c.msg {
			t.Fatalf(".plan %s: Err %v, want %q", sql, pr.Err, c.msg)
		}
	}
	selectErr[*dberr.TypeError](t, e, "SELECT * FROM users WHERE id = 'x' AND age > 'hi';", msg)
	selectErr[*dberr.BindError](t, e, "SELECT * FROM users WHERE id = 1000 ORDER BY nope;", nopeMsg)
	planErr[*dberr.BindError](t, e, ".plan SELECT nope FROM users WHERE id = 1000;", nopeMsg)
	selectErr[*dberr.BindError](t, e, "SELECT * FROM idx_users_id WHERE id = 1;", `bind error: table "idx_users_id" does not exist`)
	// Nothing changed.
	wantRows(t, selectAll(t, e, "users").Rows, usersRows()...)
}

// --- acceptance 2: the choice of conjunct and index ---

func TestIndexScanChoiceBatteryPlusBtreeOnID(t *testing.T) {
	e := batteryIndexed(t)
	ciOK(t, e, "CREATE INDEX ib_id ON users(id) USING BTREE;")
	isUsers(t, e, "age = 30 AND id = 1", isRows(uAda),
		isFilter("users.age = 30"), isScanUnder("idx_users_id", "HASH", "users.id = 1"))
	isUsers(t, e, "age > 20 AND age = 30", isRows(uAda, uZoe),
		isFilter("users.age > 20"), isScanUnder("idx_users_age", "BTREE", "users.age = 30"))
	isUsers(t, e, "age = 30 AND age = 40", nil,
		isFilter("users.age = 40"), isScanUnder("idx_users_age", "BTREE", "users.age = 30"))
	isUsers(t, e, "id > 2", isRows(uCy, uZoe), isScan("ib_id", "BTREE", "users.id > 2"))
	// = on the hash beats = on a B+ tree written first, on the same column too.
	isUsers(t, e, "id = 1000", isRows(uZoe), isScan("idx_users_id", "HASH", "users.id = 1000"))
	isUsers(t, e, "id > 2 AND id = 1000", isRows(uZoe),
		isFilter("users.id > 2"), isScanUnder("idx_users_id", "HASH", "users.id = 1000"))
	isUsers(t, e, "age = 40 AND id > 0", isRows(uCy),
		isFilter("users.id > 0"), isScanUnder("idx_users_age", "BTREE", "users.age = 40"))
	// A range written first never beats an =.
	isUsers(t, e, "id >= 1 AND age = 30", isRows(uAda, uZoe),
		isFilter("users.id >= 1"), isScanUnder("idx_users_age", "BTREE", "users.age = 30"))
	// Ranges on two B+ tree columns: the first written wins.
	isUsers(t, e, "id < 1000 AND age > 20", isRows(uAda, uCy),
		isFilter("users.age > 20"), isScanUnder("ib_id", "BTREE", "users.id < 1000"))
	isUsers(t, e, "age > 20 AND id < 1000", isRows(uAda, uCy),
		isFilter("users.id < 1000"), isScanUnder("idx_users_age", "BTREE", "users.age > 20"))

	// Later indexes of a kind already on the column are never chosen.
	ciOK(t, e, "CREATE INDEX ih_id2 ON users(id) USING HASH;")
	ciOK(t, e, "CREATE INDEX ib_id2 ON users(id) USING BTREE;")
	ciOK(t, e, "CREATE INDEX ib_age2 ON users(age) USING BTREE;")
	isUsers(t, e, "id = 1000", isRows(uZoe), isScan("idx_users_id", "HASH", "users.id = 1000"))
	isUsers(t, e, "1 = id", isRows(uAda), isScan("idx_users_id", "HASH", "users.id = 1"))
	isUsers(t, e, "id > 2", isRows(uCy, uZoe), isScan("ib_id", "BTREE", "users.id > 2"))
	isUsers(t, e, "age = 30", isRows(uAda, uZoe), isScan("idx_users_age", "BTREE", "users.age = 30"))
	isUsers(t, e, "age < 35", isRows(uAda, uZoe), isScan("idx_users_age", "BTREE", "users.age < 35"))
}

func TestIndexScanChoiceTiesGoToTheFirstWritten(t *testing.T) {
	e := batteryIndexed(t)
	ciOK(t, e, "CREATE INDEX ih_name ON users(name) USING HASH;")
	ciOK(t, e, "CREATE INDEX ib_city ON users(city_id) USING BTREE;")
	// Two hash =.
	isUsers(t, e, "name = 'Ada' AND id = 1", isRows(uAda),
		isFilter("users.id = 1"), isScanUnder("ih_name", "HASH", "users.name = 'Ada'"))
	isUsers(t, e, "id = 1 AND name = 'Ada'", isRows(uAda),
		isFilter("users.name = 'Ada'"), isScanUnder("idx_users_id", "HASH", "users.id = 1"))
	// Two B+ tree =.
	isUsers(t, e, "age = 30 AND city_id = 10", isRows(uAda),
		isFilter("users.city_id = 10"), isScanUnder("idx_users_age", "BTREE", "users.age = 30"))
	isUsers(t, e, "city_id = 10 AND age = 30", isRows(uAda),
		isFilter("users.age = 30"), isScanUnder("ib_city", "BTREE", "users.city_id = 10"))
	// Two B+ tree ranges.
	isUsers(t, e, "city_id > 5 AND age > 20", isRows(uAda, uCy),
		isFilter("users.age > 20"), isScanUnder("ib_city", "BTREE", "users.city_id > 5"))
	isUsers(t, e, "age > 20 AND city_id > 5", isRows(uAda, uCy),
		isFilter("users.city_id > 5"), isScanUnder("idx_users_age", "BTREE", "users.age > 20"))
	// = on a B+ tree beats a range written first; a hash = beats both.
	isUsers(t, e, "age > 20 AND city_id = 10", isRows(uAda),
		isFilter("users.age > 20"), isScanUnder("ib_city", "BTREE", "users.city_id = 10"))
	isUsers(t, e, "age > 20 AND city_id = 10 AND name = 'Ada'", isRows(uAda),
		isFilter("users.age > 20 AND users.city_id = 10"), isScanUnder("ih_name", "HASH", "users.name = 'Ada'"))
	// A range on a hash-only column, and = on an unindexed one, don't count.
	isUsers(t, e, "name > 'B' AND city_id < 20", isRows(uBen),
		isFilter("users.name > 'B'"), isScanUnder("ib_city", "BTREE", "users.city_id < 20"))
	exOK(t, e, "CREATE TABLE k (a INTEGER, b INTEGER);")
	insertOK(t, e, "INSERT INTO k VALUES (1, 1), (2, 2), (2, 3), (NULL, 4);", 4)
	ciOK(t, e, "CREATE INDEX kb_a ON k(a) USING BTREE;")
	got := isCheck(t, e, "SELECT * FROM k", "b = 2 AND a > 1", "",
		"Project k.a, k.b", "  Filter k.b = 2", "    IndexScan k USING kb_a (BTREE): k.a > 1")
	wantRows(t, got, row(I(2), I(2)))
}

// TestIndexScanHashBeatsAnEarlierBtree creates the B+ tree on a column
// before its hash index: an = still uses the hash, a range the B+ tree.
func TestIndexScanHashBeatsAnEarlierBtree(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE k (a INTEGER, b TEXT);")
	insertOK(t, e, "INSERT INTO k VALUES (1, 'x'), (2, 'y'), (2, NULL), (NULL, 'z'), (3, 'y');", 5)
	ciOK(t, e, "CREATE INDEX kb ON k(a) USING BTREE;")
	ciOK(t, e, "CREATE INDEX kh ON k(a) USING HASH;")
	pr := "Project k.a, k.b"
	got := isCheck(t, e, "SELECT * FROM k", "a = 2", "", pr, "  IndexScan k USING kh (HASH): k.a = 2")
	wantRows(t, got, row(I(2), S("y")), row(I(2), N))
	got = isCheck(t, e, "SELECT * FROM k", "a >= 2", "", pr, "  IndexScan k USING kb (BTREE): k.a >= 2")
	wantRows(t, got, row(I(2), S("y")), row(I(2), N), row(I(3), S("y")))
	got = isCheck(t, e, "SELECT * FROM k", "b = 'y' AND a = 3", "", pr, "  Filter k.b = 'y'", "    IndexScan k USING kh (HASH): k.a = 3")
	wantRows(t, got, row(I(3), S("y")))
}

// --- acceptance 3: literal first ---

func TestIndexScanLiteralFirst(t *testing.T) {
	e := batteryIndexed(t)
	for _, c := range []struct {
		cond, ix, method, scan string
		want                   [][]value.Value
	}{
		{"30 < age", "idx_users_age", "BTREE", "users.age > 30", isRows(uCy)},
		{"1000 = id", "idx_users_id", "HASH", "users.id = 1000", isRows(uZoe)},
		{"30 >= age", "idx_users_age", "BTREE", "users.age <= 30", isRows(uAda, uZoe)},
		{"20 <= age", "idx_users_age", "BTREE", "users.age >= 20", isRows(uAda, uCy, uZoe)},
		{"40 > age", "idx_users_age", "BTREE", "users.age < 40", isRows(uAda, uZoe)},
		{"30 = age", "idx_users_age", "BTREE", "users.age = 30", isRows(uAda, uZoe)},
		{"40 <= age", "idx_users_age", "BTREE", "users.age >= 40", isRows(uCy)},
		{"30 > age", "idx_users_age", "BTREE", "users.age < 30", nil},
		{"40 < age", "idx_users_age", "BTREE", "users.age > 40", nil},
		{"-5 = id", "idx_users_id", "HASH", "users.id = -5", nil},
	} {
		isUsers(t, e, c.cond, c.want, isScan(c.ix, c.method, c.scan))
	}
	isUsers(t, e, "30 <= age AND 40 > age", isRows(uAda, uZoe),
		isScan("idx_users_age", "BTREE", "users.age >= 30 AND users.age < 40"))
}

// --- acceptance 4: ranges ---

func TestIndexScanRangeConjunctsJoinTheScan(t *testing.T) {
	e := batteryIndexed(t)
	isUsers(t, e, "age > 20 AND name <> 'x' AND age < 40", isRows(uAda, uZoe),
		isFilter("users.name <> 'x'"), isScanUnder("idx_users_age", "BTREE", "users.age > 20 AND users.age < 40"))
	isUsers(t, e, "age BETWEEN 20 AND 40", isRows(uAda, uCy, uZoe),
		isScan("idx_users_age", "BTREE", "users.age BETWEEN 20 AND 40"))
	isUsers(t, e, "age BETWEEN 20 AND 40 AND 35 > age", isRows(uAda, uZoe),
		isScan("idx_users_age", "BTREE", "users.age BETWEEN 20 AND 40 AND users.age < 35"))
	isUsers(t, e, "name <> 'Cy' AND age >= 30 AND id <> 1 AND 40 >= age", isRows(uZoe),
		isFilter("users.name <> 'Cy' AND users.id <> 1"),
		isScanUnder("idx_users_age", "BTREE", "users.age >= 30 AND users.age <= 40"))
	// With an = chosen, ranges on its column stay in the Filter.
	isUsers(t, e, "age < 50 AND age = 30 AND age > 10", isRows(uAda, uZoe),
		isFilter("users.age < 50 AND users.age > 10"), isScanUnder("idx_users_age", "BTREE", "users.age = 30"))
}

func TestIndexScanTightestBounds(t *testing.T) {
	e := batteryIndexed(t)
	for _, c := range []struct {
		cond, scan string
		want       [][]value.Value
	}{
		{"age >= 30 AND age > 30", "users.age >= 30 AND users.age > 30", isRows(uCy)},
		{"age > 30 AND age >= 30", "users.age > 30 AND users.age >= 30", isRows(uCy)},
		{"age <= 30 AND age >= 30", "users.age <= 30 AND users.age >= 30", isRows(uAda, uZoe)},
		{"age <= 40 AND age < 40", "users.age <= 40 AND users.age < 40", isRows(uAda, uZoe)},
		{"age < 40 AND age <= 40", "users.age < 40 AND users.age <= 40", isRows(uAda, uZoe)},
		{"age >= 40 AND age <= 40", "users.age >= 40 AND users.age <= 40", isRows(uCy)},
		{"age > 20 AND age > 30", "users.age > 20 AND users.age > 30", isRows(uCy)},
		{"age > 30 AND age > 20", "users.age > 30 AND users.age > 20", isRows(uCy)},
		{"age < 40 AND age < 35", "users.age < 40 AND users.age < 35", isRows(uAda, uZoe)},
		{"age < 35 AND age < 40", "users.age < 35 AND users.age < 40", isRows(uAda, uZoe)},
		{"age BETWEEN 30 AND 40 AND age < 40", "users.age BETWEEN 30 AND 40 AND users.age < 40", isRows(uAda, uZoe)},
		{"age BETWEEN 30 AND 40 AND age > 30", "users.age BETWEEN 30 AND 40 AND users.age > 30", isRows(uCy)},
		{"age > 30 AND age BETWEEN 30 AND 40", "users.age > 30 AND users.age BETWEEN 30 AND 40", isRows(uCy)},
		{"age < 40 AND age BETWEEN 30 AND 40", "users.age < 40 AND users.age BETWEEN 30 AND 40", isRows(uAda, uZoe)},
		{"age BETWEEN 30 AND 30", "users.age BETWEEN 30 AND 30", isRows(uAda, uZoe)},
		{"age BETWEEN 0 AND 100 AND age BETWEEN 35 AND 45", "users.age BETWEEN 0 AND 100 AND users.age BETWEEN 35 AND 45", isRows(uCy)},
		// Empty ranges.
		{"age > 40 AND age < 20", "users.age > 40 AND users.age < 20", nil},
		{"age BETWEEN 40 AND 20", "users.age BETWEEN 40 AND 20", nil},
		{"age > 30 AND age < 31", "users.age > 30 AND users.age < 31", nil},
		{"age > 30 AND age <= 30", "users.age > 30 AND users.age <= 30", nil},
		{"age >= 30 AND age < 30", "users.age >= 30 AND users.age < 30", nil},
		{"age BETWEEN 31 AND 39", "users.age BETWEEN 31 AND 39", nil},
		{"age > 40", "users.age > 40", nil},
		{"age < 30", "users.age < 30", nil},
	} {
		isUsers(t, e, c.cond, c.want, isScan("idx_users_age", "BTREE", c.scan))
	}
}

// --- acceptance 5: no usable conjunct; ORs; ANDs in parentheses ---

func TestIndexScanNoUsableConjunct(t *testing.T) {
	e := batteryIndexed(t)
	for _, c := range []struct {
		cond, filter string
		want         [][]value.Value
	}{
		{"id <> 1", "users.id <> 1", isRows(uBen, uCy, uZoe)},
		{"age IS NULL", "users.age IS NULL", isRows(uBen)},
		{"age IS NOT NULL", "users.age IS NOT NULL", isRows(uAda, uCy, uZoe)},
		{"id = NULL", "users.id = NULL", nil},
		{"NULL = id", "NULL = users.id", nil},
		{"age < NULL", "users.age < NULL", nil},
		{"age BETWEEN NULL AND 40", "users.age BETWEEN NULL AND 40", nil},
		{"age BETWEEN 20 AND NULL", "users.age BETWEEN 20 AND NULL", nil},
		{"35 BETWEEN age AND 40", "35 BETWEEN users.age AND 40", isRows(uAda, uZoe)},
		{"id = age", "users.id = users.age", nil},
		{"age = age", "users.age = users.age", isRows(uAda, uCy, uZoe)},
		{"id = 1 OR id = 2", "users.id = 1 OR users.id = 2", isRows(uAda, uBen)},
		{"age = 30 OR age = 40", "users.age = 30 OR users.age = 40", isRows(uAda, uCy, uZoe)},
		{"id > 2", "users.id > 2", isRows(uCy, uZoe)},
		{"2 < id", "2 < users.id", isRows(uCy, uZoe)},
		{"id BETWEEN 1 AND 3", "users.id BETWEEN 1 AND 3", isRows(uAda, uBen, uCy)},
		{"id > 2 AND id <= 1000", "users.id > 2 AND users.id <= 1000", isRows(uCy, uZoe)},
		{"name = 'Ada'", "users.name = 'Ada'", isRows(uAda)},
		{"name = 'Ada' AND city_id = 10", "users.name = 'Ada' AND users.city_id = 10", isRows(uAda)},
		{"(age = 30) = TRUE", "(users.age = 30) = TRUE", isRows(uAda, uZoe)},
		{"(id = 1 AND age = 30) OR name = 'Cy'", "users.id = 1 AND users.age = 30 OR users.name = 'Cy'", isRows(uAda, uCy)},
		{"age <> 30 AND id <> 3", "users.age <> 30 AND users.id <> 3", nil},
	} {
		isUsers(t, e, c.cond, c.want, isFilter(c.filter), isSeq)
	}

	// A bare BOOLEAN column never uses an index.
	exOK(t, e, "CREATE TABLE bt (f BOOLEAN, g INTEGER);")
	insertOK(t, e, "INSERT INTO bt VALUES (TRUE, 1), (FALSE, 2), (NULL, 3), (TRUE, 4);", 4)
	ciOK(t, e, "CREATE INDEX bt_b ON bt(f) USING BTREE;")
	ciOK(t, e, "CREATE INDEX bt_h ON bt(f) USING HASH;")
	p := "Project bt.f, bt.g"
	got := isCheck(t, e, "SELECT * FROM bt", "f", "", p, "  Filter bt.f", "    SeqScan bt")
	wantRows(t, got, row(B(true), I(1)), row(B(true), I(4)))
	got = isCheck(t, e, "SELECT * FROM bt", "f AND g > 1", "", p, "  Filter bt.f AND bt.g > 1", "    SeqScan bt")
	wantRows(t, got, row(B(true), I(4)))
	got = isCheck(t, e, "SELECT * FROM bt", "f AND f = TRUE", "", p, "  Filter bt.f", "    IndexScan bt USING bt_h (HASH): bt.f = TRUE")
	wantRows(t, got, row(B(true), I(1)), row(B(true), I(4)))
	got = isCheck(t, e, "SELECT * FROM bt", "f IS NULL", "", p, "  Filter bt.f IS NULL", "    SeqScan bt")
	wantRows(t, got, row(N, I(3)))
}

func TestIndexScanOrConjunctsStayInTheFilter(t *testing.T) {
	e := batteryIndexed(t)
	isUsers(t, e, "(id = 1 OR id = 2) AND age = 30", isRows(uAda),
		isFilter("users.id = 1 OR users.id = 2"), isScanUnder("idx_users_age", "BTREE", "users.age = 30"))
	isUsers(t, e, "id = 1000 AND (name = 'x' OR age = 30) AND city_id IS NULL", isRows(uZoe),
		isFilter("(users.name = 'x' OR users.age = 30) AND users.city_id IS NULL"),
		isScanUnder("idx_users_id", "HASH", "users.id = 1000"))
	isUsers(t, e, "(name = 'Zoe' AND id = 1000)", isRows(uZoe),
		isFilter("users.name = 'Zoe'"), isScanUnder("idx_users_id", "HASH", "users.id = 1000"))
	isUsers(t, e, "age >= 30 AND (id = 1 OR id = 3)", isRows(uAda, uCy),
		isFilter("users.id = 1 OR users.id = 3"), isScanUnder("idx_users_age", "BTREE", "users.age >= 30"))
	isUsers(t, e, "(id = 3 OR age = 30) AND (name = 'Cy' OR name = 'Zoe') AND age > 20", isRows(uCy, uZoe),
		isFilter("(users.id = 3 OR users.age = 30) AND (users.name = 'Cy' OR users.name = 'Zoe')"),
		isScanUnder("idx_users_age", "BTREE", "users.age > 20"))
	// ANDs nested in parentheses on either side count.
	isUsers(t, e, "(name <> 'Ada' AND (age >= 30 AND city_id IS NULL)) AND (id <> 3 AND age <= 30)", isRows(uZoe),
		isFilter("users.name <> 'Ada' AND users.city_id IS NULL AND users.id <> 3"),
		isScanUnder("idx_users_age", "BTREE", "users.age >= 30 AND users.age <= 30"))
	isUsers(t, e, "((id = 1))", isRows(uAda), isScan("idx_users_id", "HASH", "users.id = 1"))
	// An AND inside an OR doesn't.
	isUsers(t, e, "(id = 1 AND age = 30) OR (id = 1000 AND age = 30)", isRows(uAda, uZoe),
		isFilter("users.id = 1 AND users.age = 30 OR users.id = 1000 AND users.age = 30"), isSeq)
}

// --- acceptance 6: Filter printing, ORDER BY, aliases ---

func TestIndexScanFilterSortAndAlias(t *testing.T) {
	e := batteryIndexed(t)
	planOK(t, e, ".plan SELECT name FROM users u WHERE u.id = 1000;",
		"Project u.name", "  IndexScan users u USING idx_users_id (HASH): u.id = 1000")
	r := selectOK(t, e, "SELECT name FROM users u WHERE u.id = 1000;")
	wantColumns(t, r.Columns, "name")
	wantRows(t, r.Rows, row(S("Zoe")))
	isCheck(t, e, "SELECT u.name, age FROM users u", "id = 1000", "",
		"Project u.name, u.age", "  IndexScan users u USING idx_users_id (HASH): u.id = 1000")
	isCheck(t, e, "SELECT * FROM users u", "30 <= u.age AND name <> 'Cy'", "",
		"Project u.id, u.name, u.age, u.city_id", "  Filter u.name <> 'Cy'",
		"    IndexScan users u USING idx_users_age (BTREE): u.age >= 30")
	isCheck(t, e, "SELECT * FROM users", "users.age = 30 AND users.name = 'Zoe'", "",
		usersProject, "  Filter users.name = 'Zoe'", "    IndexScan users USING idx_users_age (BTREE): users.age = 30")

	// ORDER BY: Project, Sort, Filter, then IndexScan.
	planOK(t, e, ".plan SELECT name FROM users WHERE age >= 30 AND name <> 'Ben' ORDER BY id DESC;",
		"Project users.name", "  Sort users.id DESC", "    Filter users.name <> 'Ben'",
		"      IndexScan users USING idx_users_age (BTREE): users.age >= 30")
	r = selectOK(t, e, "SELECT name FROM users WHERE age >= 30 AND name <> 'Ben' ORDER BY id DESC;")
	wantOrder(t, r.Rows, row(S("Zoe")), row(S("Cy")), row(S("Ada")))
	planOK(t, e, ".plan SELECT name, age FROM users u WHERE age BETWEEN 20 AND 40 ORDER BY age DESC, name;",
		"Project u.name, u.age", "  Sort u.age DESC, u.name ASC",
		"    IndexScan users u USING idx_users_age (BTREE): u.age BETWEEN 20 AND 40")
	r = selectOK(t, e, "SELECT name, age FROM users u WHERE age BETWEEN 20 AND 40 ORDER BY age DESC, name;")
	wantOrder(t, r.Rows, row(S("Cy"), I(40)), row(S("Ada"), I(30)), row(S("Zoe"), I(30)))
	planOK(t, e, ".plan SELECT id FROM users WHERE id = 1000 ORDER BY name;",
		"Project users.id", "  Sort users.name ASC", "    IndexScan users USING idx_users_id (HASH): users.id = 1000")
	planOK(t, e, ".plan SELECT id FROM users WHERE id = 2 AND (age = 1 OR age IS NULL) AND city_id = 10 ORDER BY name;",
		"Project users.id", "  Sort users.name ASC",
		"    Filter (users.age = 1 OR users.age IS NULL) AND users.city_id = 10",
		"      IndexScan users USING idx_users_id (HASH): users.id = 2")
	r = selectOK(t, e, "SELECT id FROM users WHERE id = 2 AND (age = 1 OR age IS NULL) AND city_id = 10 ORDER BY name;")
	wantOrder(t, r.Rows, row(I(2)))

	// A JOIN keeps Phase 5's plan even with a usable WHERE conjunct.
	planOK(t, e, ".plan SELECT u.name FROM users u JOIN cities c ON u.city_id = c.id WHERE u.id = 1000 AND u.age >= 30;",
		"Project u.name", "  Filter u.id = 1000 AND u.age >= 30", "    NestedLoopJoin u.city_id = c.id",
		"      SeqScan users u", "      SeqScan cities c")
}

// --- acceptance 7: tables of 0, 1 and 2000 rows ---

var isTCols = []string{"id", "s", "f"}

// isIndexT creates a HASH and a BTREE index on each of table's columns, in
// that order, and returns them.
func isIndexT(t *testing.T, e *engine.Engine, table string) []isIx {
	t.Helper()
	var ixs []isIx
	for _, c := range isTCols {
		for _, hash := range []bool{true, false} {
			method := "BTREE"
			name := table + "_b_" + c
			if hash {
				method, name = "HASH", table+"_h_"+c
			}
			ciOK(t, e, "CREATE INDEX "+name+" ON "+table+"("+c+") USING "+method+";")
			ixs = append(ixs, isIx{name, c, hash})
		}
	}
	return ixs
}

// isBigT creates table(id INTEGER, s TEXT, f BOOLEAN) with 2000 live rows:
// duplicates and NULLs in every column, TEXT of 0 to 1312 bytes, indexes
// built over existing rows and then maintained through a DELETE that frees
// slots, UPDATEs that forward rows and set NULLs, and INSERTs that reuse the
// slots. It returns the model of its rows.
func isBigT(t *testing.T, e *engine.Engine, table string) ([][]value.Value, []isIx) {
	t.Helper()
	exOK(t, e, "CREATE TABLE "+table+" (id INTEGER, s TEXT, f BOOLEAN);")
	var model [][]value.Value
	for i := 0; i < 2000; i++ {
		model = append(model, ixGen(i, false))
	}
	insertRows(t, e, table, model, 50)
	ixs := isIndexT(t, e, table)
	in := func(v value.Value, lo, hi int64) bool { return v.Kind == value.KindInt && v.I >= lo && v.I < hi }
	var kept [][]value.Value
	for _, r := range model {
		if !in(r[0], 100, 160) {
			kept = append(kept, r)
		}
	}
	delCount(t, e, "DELETE FROM "+table+" WHERE id >= 100 AND id < 160;", len(model)-len(kept))
	model = kept
	grown := pattern(1000, 7)
	n := 0
	for _, r := range model {
		if in(r[0], 300, 330) {
			r[1] = S(grown)
			n++
		}
	}
	updOK(t, e, "UPDATE "+table+" SET s = "+sqlText(grown)+" WHERE id >= 300 AND id < 330;", n)
	n = 0
	for _, r := range model {
		if in(r[0], 400, 410) {
			r[2] = N
			n++
		}
	}
	updOK(t, e, "UPDATE "+table+" SET f = NULL WHERE id >= 400 AND id < 410;", n)
	n = 0
	for _, r := range model {
		if in(r[0], 500, 505) {
			r[0] = N
			n++
		}
	}
	updOK(t, e, "UPDATE "+table+" SET id = NULL WHERE id >= 500 AND id < 505;", n)
	var more [][]value.Value
	for k := 0; len(model)+len(more) < 2000; k++ {
		r := ixGen(2000+k, false)
		if in(r[0], 100, 160) {
			r[0] = I(r[0].I + 1000)
		}
		more = append(more, r)
	}
	insertRows(t, e, table, more, 40)
	model = append(model, more...)
	rcOK(t, e, table, 2000)
	wantRows(t, selectAll(t, e, table).Rows, model...)
	return model, ixs
}

// isLits returns, for column c of model, literals present in it, absent
// from it, equal to its smallest and largest values and beyond them (fixed
// ones for an empty column).
func isLits(model [][]value.Value, c int) []value.Value {
	var min, max *value.Value
	present := map[string]bool{}
	var vals []value.Value
	for _, r := range model {
		v := r[c]
		if v.Kind == value.KindNull {
			continue
		}
		vals = append(vals, v)
		present[rowKey([]value.Value{v})] = true
		if min == nil || isCmp(v, *min) < 0 {
			vv := v
			min = &vv
		}
		if max == nil || isCmp(v, *max) > 0 {
			vv := v
			max = &vv
		}
	}
	switch c {
	case 2:
		return []value.Value{B(true), B(false)}
	case 0:
		if min == nil {
			return []value.Value{I(0), I(7), I(-1)}
		}
		out := []value.Value{*min, *max, I(min.I - 1), I(max.I + 1), vals[len(vals)/2]}
		for _, a := range []int64{130, 7, 8, math.MinInt64, math.MaxInt64} {
			if !present[rowKey([]value.Value{I(a)})] {
				out = append(out, I(a))
				break
			}
		}
		return out
	default:
		if min == nil {
			return []value.Value{S(""), S("m")}
		}
		out := []value.Value{*min, *max, S(max.S + "a"), vals[len(vals)/3]}
		if min.S != "" {
			out = append(out, S(min.S[:len(min.S)-1]))
		}
		for _, v := range vals {
			if len(v.S) == 1312 {
				out = append(out, v)
				break
			}
		}
		for _, a := range []string{"s1234", "s12a", "m0", "zz"} {
			if !present[rowKey([]value.Value{S(a)})] {
				out = append(out, S(a))
				break
			}
		}
		return out
	}
}

// isCmp orders two non-NULL values of one kind as value.Compare does.
func isCmp(a, b value.Value) int {
	c, err := value.Compare(a, b)
	if err != nil {
		panic(err)
	}
	return c
}

// isForms are the WHERE forms of acceptance lines 2–6 over column col with
// literals lits (lits[0] and lits[1] are the column's extremes when it has
// values).
func isForms(col string, lits []value.Value) []*isN {
	var out []*isN
	for i, l := range lits {
		other := lits[(i+1)%len(lits)]
		for _, op := range []string{"=", "<", "<=", ">", ">=", "<>"} {
			out = append(out, cl(col, op, l), lc(l, op, col))
		}
		out = append(out,
			iBtw(iC(col), iL(l), iL(other)),
			iBtw(iC(col), iL(other), iL(l)),
			iAnd(cl(col, ">", l), cl(col, ">=", l)),
			iAnd(cl(col, "<=", l), cl(col, ">=", l)),
			iAnd(cl(col, "<", l), lc(l, ">=", col)),
			iAnd(cl(col, ">=", l), cl(col, "<", other), iIs(iC(col), true)),
		)
	}
	out = append(out,
		iIs(iC(col), false), iIs(iC(col), true),
		cl(col, "=", N), lc(N, "<", col),
		iBtw(iC(col), iL(N), iL(lits[0])), iBtw(iC(col), iL(lits[0]), iL(N)),
		iCmp(iC(col), "=", iC(col)),
		iOr(cl(col, "=", lits[0]), cl(col, "=", lits[1])),
	)
	return out
}

// isCombos are forms mixing the columns of t, with literals of each.
func isCombos(lid, ls []value.Value) []*isN {
	a, b := lid[len(lid)-1], lid[0]
	m := ls[len(ls)-1]
	return []*isN{
		iAnd(cl("s", "=", m), cl("id", "=", a)),
		iAnd(cl("id", ">", b), cl("s", "=", m)),
		iAnd(cl("s", ">", m), cl("id", "<=", a), cl("f", "=", B(true))),
		iAnd(cl("f", "<", B(true)), cl("s", ">=", m)),
		iAnd(cl("f", "<", B(true)), cl("id", "<", a), cl("s", "<>", m)),
		iAnd(cl("id", ">", a), cl("s", "<>", S("x")), cl("id", "<", b)),
		iAnd(iBtw(iC("id"), iL(b), iL(a)), lc(a, ">", "id")),
		iAnd(iOr(cl("id", "=", a), cl("id", "=", b)), cl("s", ">", m)),
		iAnd(cl("id", "=", a), iOr(cl("s", "=", S("x")), cl("f", "=", B(false))), iIs(iC("s"), false)),
		iAnd(iAnd(cl("s", "<>", m), cl("id", ">=", b))),
		iC("f"),
		iAnd(iC("f"), cl("id", ">", b)),
		iAnd(cl("f", "=", B(true)), cl("f", ">=", B(false))),
		iAnd(cl("f", ">", B(false)), lc(B(true), ">=", "f")),
		iCmp(iC("id"), "<", iC("id")),
		iAnd(cl("s", "<", m), cl("s", ">", S("s1")), cl("s", "<=", m)),
	}
}

func TestIndexScanTablesOf0And1Rows(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t0 (id INTEGER, s TEXT, f BOOLEAN);")
	exOK(t, e, "CREATE TABLE t1 (id INTEGER, s TEXT, f BOOLEAN);")
	exOK(t, e, "CREATE TABLE tn (id INTEGER, s TEXT, f BOOLEAN);")
	insertOK(t, e, "INSERT INTO t1 VALUES (7, 'm', TRUE);", 1)
	insertOK(t, e, "INSERT INTO tn VALUES (NULL, NULL, NULL);", 1)
	tables := map[string][][]value.Value{
		"t0": nil, "t1": {row(I(7), S("m"), B(true))}, "tn": {row(N, N, N)},
	}
	for _, tab := range []string{"t0", "t1", "tn"} {
		ixs := isIndexT(t, e, tab)
		model := tables[tab]
		lid, ls := isLits(model, 0), isLits(model, 1)
		var forms []*isN
		forms = append(forms, isForms("id", lid)...)
		forms = append(forms, isForms("s", ls)...)
		forms = append(forms, isForms("f", isLits(model, 2))...)
		forms = append(forms, isCombos(lid, ls)...)
		for _, w := range forms {
			isCheckN(t, e, tab, "", isTCols, w, ixs, "", "")
		}
	}
	// Spot checks of the one-row table.
	got := isSame(t, e, "SELECT * FROM t1", "id = 7", "")
	wantRows(t, got, row(I(7), S("m"), B(true)))
	got = isSame(t, e, "SELECT * FROM t1", "s >= 'm' AND s <= 'm'", "")
	wantRows(t, got, row(I(7), S("m"), B(true)))
	got = isSame(t, e, "SELECT * FROM t1", "f > FALSE", "")
	wantRows(t, got, row(I(7), S("m"), B(true)))
	wantRows(t, isSame(t, e, "SELECT * FROM t1", "id > 7", ""))
	wantRows(t, isSame(t, e, "SELECT * FROM tn", "id >= 0 OR id < 0", ""))
}

func TestIndexScanTableOf2000Rows(t *testing.T) {
	e := engine.New()
	model, ixs := isBigT(t, e, "tb")
	lid, ls, lf := isLits(model, 0), isLits(model, 1), isLits(model, 2)
	var forms []*isN
	forms = append(forms, isForms("id", lid)...)
	forms = append(forms, isForms("s", ls)...)
	forms = append(forms, isForms("f", lf)...)
	forms = append(forms, isCombos(lid, ls)...)
	kinds := map[string]int{}
	for _, w := range forms {
		kinds[isCheckN(t, e, "tb", "", isTCols, w, ixs, "", "")]++
	}
	// Every column has a hash index, so an = always uses it.
	for _, k := range []string{"", "hash", "brange"} {
		if kinds[k] == 0 {
			t.Fatalf("test bug: no %q plan among %d forms", k, len(forms))
		}
	}

	// Exact rows from the model for a few forms, independent of the reference.
	count := func(pred func(r []value.Value) bool) [][]value.Value {
		var out [][]value.Value
		for _, r := range model {
			if pred(r) {
				out = append(out, r)
			}
		}
		return out
	}
	mid := lid[4]
	got := isSame(t, e, "SELECT * FROM tb", "id = "+lit(mid), "")
	wantRows(t, got, count(func(r []value.Value) bool { return r[0].Kind == value.KindInt && r[0].I == mid.I })...)
	got = isSame(t, e, "SELECT * FROM tb", "id > 650 AND id <= 690", "")
	wantRows(t, got, count(func(r []value.Value) bool { return r[0].Kind == value.KindInt && r[0].I > 650 && r[0].I <= 690 })...)
	got = isSame(t, e, "SELECT * FROM tb", "s BETWEEN 's1' AND 's2'", "")
	wantRows(t, got, count(func(r []value.Value) bool {
		return r[1].Kind == value.KindText && r[1].S >= "s1" && r[1].S <= "s2"
	})...)
	got = isSame(t, e, "SELECT * FROM tb", "s = 's12'", "")
	wantRows(t, got, count(func(r []value.Value) bool { return r[1].Kind == value.KindText && r[1].S == "s12" })...)
	got = isSame(t, e, "SELECT * FROM tb", "f < TRUE", "")
	wantRows(t, got, count(func(r []value.Value) bool { return r[2].Kind == value.KindBool && !r[2].B })...)
	big := pattern(1000, 7)
	got = isSame(t, e, "SELECT * FROM tb", "s = "+sqlText(big), "")
	wantRows(t, got, count(func(r []value.Value) bool { return r[1].Kind == value.KindText && r[1].S == big })...)
	if len(got) < 30 {
		t.Fatalf("test bug: %d forwarded rows", len(got))
	}
	got = isSame(t, e, "SELECT * FROM tb", "s > "+sqlText(big[:999]), "")
	wantRows(t, got, count(func(r []value.Value) bool { return r[1].Kind == value.KindText && r[1].S > big[:999] })...)

	// BOOLEAN conjuncts use indexes as INTEGER ones do.
	planOK(t, e, ".plan SELECT * FROM tb WHERE f = TRUE;", "Project tb.id, tb.s, tb.f", "  IndexScan tb USING tb_h_f (HASH): tb.f = TRUE")
	planOK(t, e, ".plan SELECT * FROM tb WHERE f < TRUE;", "Project tb.id, tb.s, tb.f", "  IndexScan tb USING tb_b_f (BTREE): tb.f < TRUE")
	planOK(t, e, ".plan SELECT * FROM tb WHERE TRUE > f;", "Project tb.id, tb.s, tb.f", "  IndexScan tb USING tb_b_f (BTREE): tb.f < TRUE")
	planOK(t, e, ".plan SELECT * FROM tb WHERE s > 'a' AND s < 'b';", "Project tb.id, tb.s, tb.f", "  IndexScan tb USING tb_b_s (BTREE): tb.s > 'a' AND tb.s < 'b'")
}

// --- acceptance 8: random DML and SELECTs ---

// isRGen generates statements over r(id INTEGER, s TEXT, f BOOLEAN, n
// INTEGER, u INTEGER), where id, s and f have both kinds of index, n only a
// B+ tree (so a B+ tree = can be chosen) and u none.
type isRGen struct {
	rng  *rand.Rand
	seen map[string]int
}

var isRTexts = []string{"", "a", "ab", "b", "it's", "s1", "s10", "s2", "Z", pattern(1312, 1), pattern(1200, 2), pattern(1312, 1)[:1311]}

func (g *isRGen) val(col string) value.Value {
	if g.rng.Intn(8) == 0 {
		return N
	}
	switch col {
	case "id", "n", "u":
		return I(int64(g.rng.Intn(12) - 2))
	case "s":
		return S(isRTexts[g.rng.Intn(len(isRTexts))])
	default:
		return B(g.rng.Intn(2) == 0)
	}
}

// lit is a non-NULL literal for col, or NULL now and then.
func (g *isRGen) lit(col string) value.Value {
	v := g.val(col)
	if v.Kind == value.KindNull && g.rng.Intn(3) != 0 {
		return g.lit(col)
	}
	return v
}

var isRCols = []string{"id", "s", "f", "n", "u"}

func (g *isRGen) col(qual bool) *isN {
	c := iC(isRCols[g.rng.Intn(len(isRCols))])
	c.qual = qual && g.rng.Intn(2) == 0
	return c
}

func (g *isRGen) atom(qual bool) *isN {
	c := g.col(qual)
	switch g.rng.Intn(10) {
	case 0, 1:
		g.seen["between"]++
		return iBtw(c, iL(g.lit(c.name)), iL(g.lit(c.name)))
	case 2:
		g.seen["is"]++
		return iIs(c, g.rng.Intn(2) == 0)
	case 3:
		// column against column of the same kind
		d := iC(c.name)
		switch c.name {
		case "id":
			d = iC("n")
		case "n":
			d = iC("u")
		}
		g.seen["colcol"]++
		return iCmp(c, []string{"=", "<", "<>"}[g.rng.Intn(3)], d)
	default:
		op := []string{"=", "=", "=", "<", "<=", ">", ">=", "<>"}[g.rng.Intn(8)]
		if g.rng.Intn(3) == 0 {
			return iCmp(iL(g.lit(c.name)), op, c)
		}
		return iCmp(c, op, iL(g.lit(c.name)))
	}
}

// cond is a random AND/OR of 1 to 4 atoms.
func (g *isRGen) cond(qual bool) *isN {
	n := 1 + g.rng.Intn(4)
	nodes := []*isN{g.atom(qual)}
	for i := 1; i < n; i++ {
		x := g.atom(qual)
		j := g.rng.Intn(len(nodes))
		if g.rng.Intn(3) == 0 {
			nodes[j] = iOr(nodes[j], x)
		} else if g.rng.Intn(2) == 0 {
			nodes[j] = iAnd(nodes[j], x)
		} else {
			nodes[j] = iAnd(x, nodes[j])
		}
	}
	return nodes[0]
}

func (g *isRGen) rowSQL() string {
	parts := make([]string, len(isRCols))
	for i, c := range isRCols {
		parts[i] = lit(g.val(c))
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

func TestIndexScanRandomSequences(t *testing.T) {
	kinds := map[string]int{}
	g := &isRGen{seen: map[string]int{}}
	selects := 0
	for seed := 0; seed < 200; seed++ {
		g.rng = rand.New(rand.NewSource(int64(seed)))
		e := engine.New()
		exOK(t, e, "CREATE TABLE r (id INTEGER, s TEXT, f BOOLEAN, n INTEGER, u INTEGER);")
		var vals []string
		for i := g.rng.Intn(15); i > 0; i-- {
			vals = append(vals, g.rowSQL())
		}
		if len(vals) > 0 {
			insertOK(t, e, "INSERT INTO r VALUES "+strings.Join(vals, ", ")+";", len(vals))
		}
		// Both kinds on id, s and f in a random order; sometimes a later
		// duplicate of one kind.
		var ixs []isIx
		var specs []isIx
		for _, c := range isTCols {
			specs = append(specs, isIx{"", c, true}, isIx{"", c, false})
		}
		specs = append(specs, isIx{"", "n", false})
		g.rng.Shuffle(len(specs), func(i, j int) { specs[i], specs[j] = specs[j], specs[i] })
		if g.rng.Intn(3) == 0 {
			specs = append(specs, specs[g.rng.Intn(len(specs))])
		}
		for i, sp := range specs {
			sp.name = fmt.Sprintf("ix%d", i)
			method := "BTREE"
			if sp.hash {
				method = "HASH"
			}
			ciOK(t, e, "CREATE INDEX "+sp.name+" ON r("+sp.col+") USING "+method+";")
			ixs = append(ixs, sp)
		}
		for step := 0; step < 30; step++ {
			switch k := g.rng.Intn(10); {
			case k < 2:
				var rows []string
				for i := 1 + g.rng.Intn(3); i > 0; i-- {
					rows = append(rows, g.rowSQL())
				}
				insertOK(t, e, "INSERT INTO r VALUES "+strings.Join(rows, ", ")+";", len(rows))
			case k == 2:
				// Failing INSERTs: an oversized B+ tree key, or a wrong type.
				rows := []string{g.rowSQL(), g.rowSQL()}
				bad := "(1, " + sqlText(pattern(1313, seed)) + ", TRUE, 1, 1)"
				if g.rng.Intn(2) == 0 {
					failsAs[*dberr.ExecError](t, e, "INSERT INTO r VALUES "+rows[0]+", "+bad+", "+rows[1]+";")
				} else {
					failsAs[*dberr.TypeError](t, e, "INSERT INTO r VALUES "+rows[0]+", ('x', 'y', TRUE, 1, 1);")
				}
			case k == 3:
				c := isRCols[g.rng.Intn(len(isRCols))]
				r := ex(t, e, "UPDATE r SET "+c+" = "+lit(g.val(c))+" WHERE "+g.cond(false).sql("r")+";")
				if r.Err != nil || r.Tag != engine.TagUpdate {
					t.Fatalf("seed %d: UPDATE: Tag %v Err %v", seed, r.Tag, r.Err)
				}
				if g.rng.Intn(4) == 0 {
					failsAs[*dberr.TypeError](t, e, "UPDATE r SET id = 'x' WHERE "+g.cond(false).sql("r")+";")
				}
			case k == 4:
				r := ex(t, e, "DELETE FROM r WHERE "+g.cond(false).sql("r")+";")
				if r.Err != nil || r.Tag != engine.TagDelete {
					t.Fatalf("seed %d: DELETE: Tag %v Err %v", seed, r.Tag, r.Err)
				}
			default:
				alias := ""
				if g.rng.Intn(3) == 0 {
					alias = "q"
				}
				sc := "r"
				if alias != "" {
					sc = alias
				}
				tail, sortLine := "", ""
				if g.rng.Intn(4) == 0 {
					tail, sortLine = " ORDER BY id DESC", sc+".id DESC"
				}
				w := g.cond(true)
				kinds[isCheckN(t, e, "r", alias, isRCols, w, ixs, tail, sortLine)]++
				selects++
			}
		}
	}
	for _, k := range []string{"hash", "beq", "brange", ""} {
		if kinds[k] == 0 {
			t.Fatalf("no %q plan among %d SELECTs (%v)", k, selects, kinds)
		}
	}
	for _, f := range []string{"between", "is", "colcol"} {
		if g.seen[f] == 0 {
			t.Fatalf("test bug: form %s never generated", f)
		}
	}
}

// --- acceptance 9: ALTER, DROP and CREATE again ---

func TestIndexScanAfterAlterAndRecreate(t *testing.T) {
	e := batteryIndexed(t)
	exOK(t, e, "ALTER TABLE users ADD COLUMN email TEXT;")
	proj := usersProject + ", users.email"
	got := isCheck(t, e, "SELECT * FROM users", "id = 1000", "", proj, isScan("idx_users_id", "HASH", "users.id = 1000"))
	wantRows(t, got, row(I(1000), S("Zoe"), I(30), N, N))
	got = isCheck(t, e, "SELECT * FROM users", "age >= 30", "", proj, isScan("idx_users_age", "BTREE", "users.age >= 30"))
	wantRows(t, got, row(I(1), S("Ada"), I(30), I(10), N), row(I(3), S("Cy"), I(40), I(20), N), row(I(1000), S("Zoe"), I(30), N, N))
	insertOK(t, e, "INSERT INTO users VALUES (7, 'Eve', 30, 10, 'e@x');", 1)
	got = isSame(t, e, "SELECT * FROM users", "age = 30", "")
	wantRows(t, got, row(I(1), S("Ada"), I(30), I(10), N), row(I(1000), S("Zoe"), I(30), N, N), row(I(7), S("Eve"), I(30), I(10), S("e@x")))
	r := selectOK(t, e, "SELECT email, name FROM users WHERE id = 7;")
	wantRows(t, r.Rows, row(S("e@x"), S("Eve")))

	exOK(t, e, "DROP TABLE users;")
	exOK(t, e, batteryLine(t, 39))
	exOK(t, e, batteryLine(t, 42))
	got = isCheck(t, e, "SELECT * FROM users", "id = 1000", "", usersProject, isFilter("users.id = 1000"), isSeq)
	wantRows(t, got, uZoe)
	isCheck(t, e, "SELECT * FROM users", "age >= 30", "", usersProject, isFilter("users.age >= 30"), isSeq)
	ciOK(t, e, "CREATE INDEX ib ON users(id) USING BTREE;")
	got = isCheck(t, e, "SELECT * FROM users", "id = 1000", "", usersProject, isScan("ib", "BTREE", "users.id = 1000"))
	wantRows(t, got, uZoe)
	// The dropped table's index names are free again; the hash is chosen
	// for = though the B+ tree is older.
	ciOK(t, e, "CREATE INDEX idx_users_id ON users(id) USING HASH;")
	got = isCheck(t, e, "SELECT * FROM users", "id = 1000", "", usersProject, isScan("idx_users_id", "HASH", "users.id = 1000"))
	wantRows(t, got, uZoe)
	isCheck(t, e, "SELECT * FROM users", "age >= 30", "", usersProject, isFilter("users.age >= 30"), isSeq)
	ciOK(t, e, "CREATE INDEX idx_users_age ON users(age) USING BTREE;")
	got = isCheck(t, e, "SELECT * FROM users", "age >= 30", "", usersProject, isScan("idx_users_age", "BTREE", "users.age >= 30"))
	wantRows(t, got, uAda, uCy, uZoe)
}

// --- acceptance 10: concurrency (D-41) ---

func TestIndexScanConcurrent(t *testing.T) {
	e := batteryIndexed(t)
	for w := 0; w < 2; w++ {
		exOK(t, e, fmt.Sprintf("CREATE TABLE w%d (id INTEGER, v INTEGER);", w))
		ciOK(t, e, fmt.Sprintf("CREATE INDEX w%d_h ON w%d(id) USING HASH;", w, w))
		ciOK(t, e, fmt.Sprintf("CREATE INDEX w%d_b ON w%d(v) USING BTREE;", w, w))
	}
	errs := make(chan string, 64)
	report := func(format string, args ...any) {
		select {
		case errs <- fmt.Sprintf(format, args...):
		default:
		}
	}
	query := func(sql string, want [][]value.Value) {
		rs := e.Execute(sql)
		if len(rs) != 1 || rs[0].Err != nil {
			report("%s: %d results %+v", sql, len(rs), rs)
			return
		}
		if msg := sameRows(rs[0].Rows, want); msg != "" {
			report("%s: %s", sql, msg)
		}
	}
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				query("SELECT * FROM users WHERE id = 1000;", isRows(uZoe))
				query("SELECT * FROM users WHERE age >= 30;", isRows(uAda, uCy, uZoe))
				query("SELECT * FROM users WHERE age = 30 AND name <> 'Ada';", isRows(uZoe))
				query("SELECT * FROM users WHERE 2 = id;", isRows(uBen))
				rs := e.Execute(".plan SELECT * FROM users WHERE id = 1000;")
				if len(rs) != 1 || rs[0].Err != nil || len(rs[0].Plan) != 2 || rs[0].Plan[1] != isScan("idx_users_id", "HASH", "users.id = 1000") {
					report("plan: %+v", rs)
				}
			}
		}()
	}
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			tab := fmt.Sprintf("w%d", w)
			var model [][]value.Value
			exec := func(sql string) {
				rs := e.Execute(sql)
				if len(rs) != 1 || rs[0].Err != nil {
					report("%s: %+v", sql, rs)
				}
			}
			for r := int64(0); r < 25; r++ {
				exec(fmt.Sprintf("INSERT INTO %s VALUES (%d, %d), (%d, %d);", tab, r, r*10, r, r*10+1))
				model = append(model, row(I(r), I(r*10)), row(I(r), I(r*10+1)))
				exec(fmt.Sprintf("UPDATE %s SET v = %d WHERE id = %d AND v = %d;", tab, r*10+5, r, r*10))
				for _, m := range model {
					if m[0].I == r && m[1].I == r*10 {
						m[1] = I(r*10 + 5)
					}
				}
				if r > 0 {
					exec(fmt.Sprintf("DELETE FROM %s WHERE id = %d AND v = %d;", tab, r-1, (r-1)*10+5))
					var kept [][]value.Value
					for _, m := range model {
						if !(m[0].I == r-1 && m[1].I == (r-1)*10+5) {
							kept = append(kept, m)
						}
					}
					model = kept
				}
				var byID, byV [][]value.Value
				lo := r*10 - 4
				for _, m := range model {
					if m[0].I == r {
						byID = append(byID, m)
					}
					if m[1].I >= lo {
						byV = append(byV, m)
					}
				}
				query(fmt.Sprintf("SELECT * FROM %s WHERE id = %d;", tab, r), byID)
				query(fmt.Sprintf("SELECT * FROM %s WHERE v >= %d;", tab, lo), byV)
				query(fmt.Sprintf("SELECT * FROM %s WHERE v BETWEEN 0 AND 1000;", tab), model)
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
	whereUsers(t, e, "id = 1000", uZoe)
}
