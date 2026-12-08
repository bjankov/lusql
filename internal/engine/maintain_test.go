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
	"lusql/internal/value"
)

// --- helpers (Step 51) ---
//
// Step 51 keeps every index in step with its table's rows on INSERT, UPDATE
// and DELETE. SELECT doesn't use indexes yet, so the tests observe them
// through Engine.IndexLookup and compare its rows as multisets (D-45).

// mtIndex is an index a test expects: its name and its column's position.
type mtIndex struct {
	name string
	col  int
}

// mtDiff looks up, through every index in ixs, each distinct non-NULL value
// of the index's column in model, each probe of that column, and NULL. Each
// lookup must return exactly the model's rows whose value equals the key
// (none for a probe no row holds, none for NULL, D-38). It returns "" when
// all match, else a description. It is safe in goroutines.
func mtDiff(e *engine.Engine, ixs []mtIndex, model [][]value.Value, probes map[int][]value.Value) string {
	for _, ix := range ixs {
		groups := map[string][][]value.Value{}
		var keys []value.Value
		seen := map[string]bool{}
		add := func(v value.Value) {
			k := rowKey([]value.Value{v})
			if !seen[k] {
				seen[k] = true
				keys = append(keys, v)
			}
		}
		for _, r := range model {
			v := r[ix.col]
			if v.Kind == value.KindNull {
				continue
			}
			add(v)
			k := rowKey([]value.Value{v})
			groups[k] = append(groups[k], r)
		}
		for _, v := range probes[ix.col] {
			add(v)
		}
		add(N)
		for _, v := range keys {
			got, err := e.IndexLookup(ix.name, v)
			if err != nil {
				return fmt.Sprintf("IndexLookup(%q, %s): unexpected error %v", ix.name, showRow([]value.Value{v}), err)
			}
			var want [][]value.Value
			if v.Kind != value.KindNull {
				want = groups[rowKey([]value.Value{v})]
			}
			if msg := sameRows(got, want); msg != "" {
				return fmt.Sprintf("IndexLookup(%q, %s): %s", ix.name, showRow([]value.Value{v}), msg)
			}
		}
	}
	return ""
}

// mtCheck requires mtDiff to find nothing.
func mtCheck(t *testing.T, e *engine.Engine, ixs []mtIndex, model [][]value.Value, probes map[int][]value.Value) {
	t.Helper()
	if msg := mtDiff(e, ixs, model, probes); msg != "" {
		t.Fatal(msg)
	}
}

// mtTable requires SELECT * of table to be model (multiset), RowCount its
// length, and every index in ixs to agree with model (mtCheck).
func mtTable(t *testing.T, e *engine.Engine, table string, ixs []mtIndex, model [][]value.Value, probes map[int][]value.Value) {
	t.Helper()
	wantRows(t, selectAll(t, e, table).Rows, model...)
	rcOK(t, e, table, len(model))
	mtCheck(t, e, ixs, model, probes)
}

// mtCopy returns a deep copy of rows.
func mtCopy(rows [][]value.Value) [][]value.Value {
	out := make([][]value.Value, len(rows))
	for i, r := range rows {
		out[i] = append([]value.Value{}, r...)
	}
	return out
}

// mtSet applies `SET col = v, …` to the rows of model that pred matches and
// returns how many it matched.
func mtSet(model [][]value.Value, pred func([]value.Value) bool, set map[int]value.Value) int {
	n := 0
	for _, r := range model {
		if pred(r) {
			for c, v := range set {
				r[c] = v
			}
			n++
		}
	}
	return n
}

// mtDel removes the rows pred matches and returns the rest and how many it removed.
func mtDel(model [][]value.Value, pred func([]value.Value) bool) ([][]value.Value, int) {
	var kept [][]value.Value
	for _, r := range model {
		if !pred(r) {
			kept = append(kept, r)
		}
	}
	return kept, len(model) - len(kept)
}

// mtEq is a predicate: column c holds a value equal to v (never NULL).
func mtEq(c int, v value.Value) func([]value.Value) bool {
	return func(r []value.Value) bool {
		return r[c].Kind != value.KindNull && rowKey([]value.Value{r[c]}) == rowKey([]value.Value{v})
	}
}

func mtIsNull(c int) func([]value.Value) bool {
	return func(r []value.Value) bool { return r[c].Kind == value.KindNull }
}

// mtSnap records SELECT * of a table, its RowCount and, for every index and
// key in keys, what IndexLookup returns, so a test can require that a
// statement changed none of it.
type mtSnap struct {
	table string
	rows  [][]value.Value
	count int
	keys  map[string][]value.Value
	looks map[string][][]value.Value
}

func mtTake(t *testing.T, e *engine.Engine, table string, keys map[string][]value.Value) mtSnap {
	t.Helper()
	s := mtSnap{table: table, rows: selectAll(t, e, table).Rows, keys: keys, looks: map[string][][]value.Value{}}
	n, err := e.RowCount(table)
	if err != nil {
		t.Fatalf("RowCount(%q): %v", table, err)
	}
	s.count = n
	for ix, ks := range keys {
		for _, k := range ks {
			s.looks[ix+"\x00"+rowKey([]value.Value{k})] = lookup(t, e, ix, k)
		}
	}
	return s
}

// same requires the table, its RowCount and every recorded lookup to be as
// they were when s was taken.
func (s mtSnap) same(t *testing.T, e *engine.Engine) {
	t.Helper()
	if msg := sameRows(selectAll(t, e, s.table).Rows, s.rows); msg != "" {
		t.Fatalf("SELECT * FROM %s changed: %s", s.table, msg)
	}
	rcOK(t, e, s.table, s.count)
	for ix, ks := range s.keys {
		for _, k := range ks {
			got := lookup(t, e, ix, k)
			if msg := sameRows(got, s.looks[ix+"\x00"+rowKey([]value.Value{k})]); msg != "" {
				t.Fatalf("IndexLookup(%q, %s) changed: %s", ix, showRow([]value.Value{k}), msg)
			}
		}
	}
}

// mtErr runs one statement and requires tag and an Err of kind E with
// Error() msg; one() requires Count 0 and no rows.
func mtErr[E error](t *testing.T, e *engine.Engine, sql string, tag engine.Tag, msg string) {
	t.Helper()
	wantErr[E](t, one(t, e, sql), tag, msg)
}

func mtSizeErr(n int, ix string) string {
	return fmt.Sprintf("exec error: index row size %d exceeds maximum 1312 for index %q", n, ix)
}

// --- acceptance 1: battery lines 175–187 with the fixture's indexes ---

func TestMaintainBatteryDML(t *testing.T) {
	e := batteryIndexed(t)
	check := func(line int) {
		t.Helper()
		seen := map[int64]bool{}
		var keys []int64
		add := func(i int64) {
			if !seen[i] {
				seen[i] = true
				keys = append(keys, i)
			}
		}
		for _, r := range selectAll(t, e, "users").Rows {
			for _, v := range r {
				if v.Kind == value.KindInt {
					add(v.I)
				}
			}
		}
		for _, i := range []int64{4, 5, 22, 23, 31, 40} {
			add(i)
		}
		for _, ix := range []struct{ name, col string }{{"idx_users_id", "id"}, {"idx_users_age", "age"}} {
			for _, k := range keys {
				sql := fmt.Sprintf("SELECT * FROM users WHERE (%s = %d) = TRUE;", ix.col, k)
				want := ex(t, e, sql)
				if want.Err != nil {
					t.Fatalf("after line %d: %s: %v", line, sql, want.Err)
				}
				got := lookup(t, e, ix.name, I(k))
				if msg := sameRows(got, want.Rows); msg != "" {
					t.Fatalf("after line %d: IndexLookup(%q, %d): %s", line, ix.name, k, msg)
				}
			}
		}
		rcMatchesSelect(t, e, "users")
	}
	check(154)
	dee := row(I(4), S("Dee"), I(22), I(20))
	for l := 175; l <= 187; l++ {
		r := ex(t, e, batteryLine(t, l))
		if r.Err != nil {
			t.Fatalf("line %d: unexpected error %v", l, r.Err)
		}
		check(l)
		switch l {
		case 175:
			lookupIs(t, e, "idx_users_id", I(4), dee)
			lookupIs(t, e, "idx_users_age", I(22), dee)
		case 176:
			lookupIs(t, e, "idx_users_age", I(22))
			lookupIs(t, e, "idx_users_age", I(23), row(I(4), S("Dee"), I(23), I(20)))
			lookupIs(t, e, "idx_users_id", I(4), row(I(4), S("Dee"), I(23), I(20)))
		case 177:
			lookupIs(t, e, "idx_users_id", I(4))
			lookupIs(t, e, "idx_users_age", I(23))
		case 180:
			lookupIs(t, e, "idx_users_id", I(2), uBen, row(I(2), S("x"), N, I(10)))
		case 181:
			// Zoe's age is set to the 30 it already holds: found exactly once.
			lookupIs(t, e, "idx_users_age", I(30), uAda, uZoe)
		case 182:
			lookupIs(t, e, "idx_users_id", I(5), row(I(5), S("Eve"), N, N))
		case 184:
			lookupIs(t, e, "idx_users_age", I(30), uAda)
			lookupIs(t, e, "idx_users_age", I(31), row(I(1000), S("Zed"), I(31), N))
			lookupIs(t, e, "idx_users_id", I(1000), row(I(1000), S("Zed"), I(31), N))
		case 187:
			lookupIs(t, e, "idx_users_id", I(3))
			lookupIs(t, e, "idx_users_age", I(40))
		}
	}
}

// --- acceptance 2: INSERT ---

// mtGen is row i of t(id INTEGER, s TEXT, f BOOLEAN): duplicates and NULLs
// in every column, TEXT of 0 to 1312 bytes.
func mtGen(i int) []value.Value {
	id := I(int64(i % 120))
	if i%17 == 0 {
		id = N
	}
	var s value.Value
	switch {
	case i%13 == 0:
		s = N
	case i%50 == 7:
		s = S(pattern(1312, i%3))
	case i%61 == 3:
		s = S(pattern(400, i%2))
	case i%71 == 1:
		s = S("")
	default:
		s = S(fmt.Sprintf("v%d", i%90))
	}
	f := []value.Value{B(true), B(false), N}[i%3]
	return row(id, s, f)
}

// mtSixIndexes creates a HASH and a BTREE index on each column of
// t(id, s, f) and returns them.
func mtSixIndexes(t *testing.T, e *engine.Engine, table string) []mtIndex {
	t.Helper()
	var ixs []mtIndex
	for c, col := range []string{"id", "s", "f"} {
		for _, m := range []string{"HASH", "BTREE"} {
			name := fmt.Sprintf("%s_%s_%s", table, strings.ToLower(m[:1]), col)
			ciOK(t, e, fmt.Sprintf("CREATE INDEX %s ON %s(%s) USING %s;", name, table, col, m))
			ixs = append(ixs, mtIndex{name, c})
		}
	}
	return ixs
}

// mtProbes are keys of t(id, s, f)'s columns that mtGen rows rarely or never hold.
func mtProbes() map[int][]value.Value {
	return map[int][]value.Value{
		0: {I(-1), I(120), I(121), I(999999), I(1 << 40), I(0), I(1)},
		1: {S("v90"), S("V1"), S("v1 "), S(pattern(1312, 5)), S("zz"), S(""), S(pattern(400, 3))},
		2: {B(true), B(false)},
	}
}

func TestMaintainInsert(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT, f BOOLEAN);")
	ixs := mtSixIndexes(t, e, "t")
	var model [][]value.Value
	for i := 0; i < 500; i++ {
		model = append(model, mtGen(i))
	}
	insertRows(t, e, "t", model, 500) // one INSERT of 500 rows
	mtTable(t, e, "t", ixs, model, mtProbes())

	for k := 0; k < 24; k++ {
		var r []value.Value
		switch k % 3 {
		case 0:
			r = mtGen(500 + k) // values other rows hold
		case 1:
			r = row(I(int64(5000+k)), S(fmt.Sprintf("new%d", k)), N)
		default:
			r = row(N, N, B(k%2 == 0))
		}
		insertRows(t, e, "t", [][]value.Value{r}, 1)
		model = append(model, r)
		mtTable(t, e, "t", ixs, model, mtProbes())
	}
	// A NULL key finds nothing, through every index.
	for _, ix := range ixs {
		rows, err := e.IndexLookup(ix.name, value.Null())
		if err != nil || len(rows) != 0 {
			t.Fatalf("IndexLookup(%q, NULL) = %s, %v; want no rows, nil", ix.name, showRows(rows), err)
		}
	}
}

func TestMaintainInsertAfterCreateIndexOnRows(t *testing.T) {
	// An index built from existing rows keeps up with later inserts.
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT, f BOOLEAN);")
	var model [][]value.Value
	for i := 0; i < 200; i++ {
		model = append(model, mtGen(i))
	}
	insertRows(t, e, "t", model, 50)
	ixs := mtSixIndexes(t, e, "t")
	var more [][]value.Value
	for i := 200; i < 400; i++ {
		more = append(more, mtGen(i))
	}
	insertRows(t, e, "t", more, 37)
	model = append(model, more...)
	mtTable(t, e, "t", ixs, model, mtProbes())
}

// --- acceptance 3: DELETE and slot reuse (D-17) ---

func TestMaintainDelete(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT, f BOOLEAN);")
	ixs := mtSixIndexes(t, e, "t")
	var model [][]value.Value
	for i := 0; i < 300; i++ {
		model = append(model, mtGen(i))
	}
	insertRows(t, e, "t", model, 60)
	// Every value ever held stays a probe, so a deleted value is looked up too.
	probes := mtProbes()
	for _, r := range model {
		for c, v := range r {
			if v.Kind != value.KindNull {
				probes[c] = append(probes[c], v)
			}
		}
	}
	mtTable(t, e, "t", ixs, model, probes)

	inRange := func(lo, hi int64) func([]value.Value) bool {
		return func(r []value.Value) bool { return r[0].Kind == value.KindInt && r[0].I >= lo && r[0].I < hi }
	}
	steps := []struct {
		sql  string
		pred func([]value.Value) bool
	}{
		{"DELETE FROM t WHERE id >= 10 AND id < 40;", inRange(10, 40)},
		{"DELETE FROM t WHERE f IS NULL;", mtIsNull(2)},
		{"DELETE FROM t WHERE s = 'v5';", mtEq(1, S("v5"))},
		{"DELETE FROM t WHERE s = " + sqlText(pattern(1312, 1)) + ";", mtEq(1, S(pattern(1312, 1)))},
		{"DELETE FROM t WHERE id = 119;", mtEq(0, I(119))},
		{"DELETE FROM t WHERE id = 5000;", mtEq(0, I(5000))}, // matches no row
	}
	for _, s := range steps {
		var n int
		model, n = mtDel(model, s.pred)
		delCount(t, e, s.sql, n)
		mtTable(t, e, "t", ixs, model, probes)
	}
	// Every row, without WHERE.
	delCount(t, e, "DELETE FROM t;", len(model))
	mtTable(t, e, "t", ixs, nil, probes)
}

// mtWide is row i of a table whose rows are about 110 bytes, so a page
// holds a few dozen of them and the first rows inserted fill the first page.
func mtWide(id int64, i int) []value.Value {
	return row(I(id), S(fmt.Sprintf("w%d-", i)+pattern(100, i)), B(i%2 == 0))
}

func TestMaintainDeleteSlotReuse(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT, f BOOLEAN);")
	ixs := mtSixIndexes(t, e, "t")
	var model [][]value.Value
	for i := 0; i < 200; i++ {
		model = append(model, mtWide(int64(i), i))
	}
	insertRows(t, e, "t", model, 25)
	probes := map[int][]value.Value{}
	addProbes := func(rows [][]value.Value) {
		for _, r := range rows {
			for c, v := range r {
				probes[c] = append(probes[c], v)
			}
		}
	}
	addProbes(model)
	mtTable(t, e, "t", ixs, model, probes)

	// The first 60 rows include every row of the first, full page.
	low := func(r []value.Value) bool { return r[0].I < 60 }
	var n int
	model, n = mtDel(model, low)
	delCount(t, e, "DELETE FROM t WHERE id < 60;", n)
	mtTable(t, e, "t", ixs, model, probes)

	// As many new rows, with new values, reuse the freed slots.
	var fresh [][]value.Value
	for k := 0; k < 60; k++ {
		fresh = append(fresh, mtWide(int64(1000+k), 1000+k))
	}
	addProbes(fresh)
	insertRows(t, e, "t", fresh, 60)
	model = append(model, fresh...)
	mtTable(t, e, "t", ixs, model, probes)

	// Again, with new rows that hold the deleted rows' ids: each id finds
	// only its new row, once.
	model, n = mtDel(model, func(r []value.Value) bool { return r[0].I >= 1000 })
	delCount(t, e, "DELETE FROM t WHERE id >= 1000;", n)
	mtTable(t, e, "t", ixs, model, probes)
	var again [][]value.Value
	for k := 0; k < 60; k++ {
		again = append(again, mtWide(int64(k), 2000+k))
	}
	addProbes(again)
	insertRows(t, e, "t", again, 30)
	model = append(model, again...)
	mtTable(t, e, "t", ixs, model, probes)

	// Every row of every page, then as many again.
	delCount(t, e, "DELETE FROM t;", len(model))
	mtTable(t, e, "t", ixs, nil, probes)
	var last [][]value.Value
	for k := 0; k < 200; k++ {
		last = append(last, mtWide(int64(k%70), 3000+k))
	}
	addProbes(last)
	insertRows(t, e, "t", last, 50)
	mtTable(t, e, "t", ixs, last, probes)
}

// --- acceptance 4: UPDATE ---

// mtSmall is t(id INTEGER, s TEXT, f BOOLEAN, n INTEGER) with indexes on
// id, s and f (not n) and five rows.
func mtSmall(t *testing.T) (*engine.Engine, []mtIndex, [][]value.Value, map[int][]value.Value) {
	t.Helper()
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT, f BOOLEAN, n INTEGER);")
	model := [][]value.Value{
		row(I(1), S("a"), B(true), I(0)),
		row(I(2), S("b"), B(false), I(0)),
		row(I(3), N, N, I(0)),
		row(N, S("c"), B(true), I(0)),
		row(I(5), S("a"), N, I(0)),
	}
	insertRows(t, e, "t", model, 5)
	ixs := mtSixIndexes(t, e, "t")
	probes := map[int][]value.Value{
		0: {I(1), I(2), I(3), I(4), I(5), I(7), I(10), I(0)},
		1: {S("a"), S("b"), S("c"), S("q"), S("z"), S("")},
		2: {B(true), B(false)},
	}
	mtTable(t, e, "t", ixs, model, probes)
	return e, ixs, model, probes
}

func TestMaintainUpdateIndexedColumn(t *testing.T) {
	e, ixs, model, probes := mtSmall(t)
	steps := []struct {
		sql  string
		pred func([]value.Value) bool
		set  map[int]value.Value
	}{
		{"UPDATE t SET id = 10 WHERE id = 1;", mtEq(0, I(1)), map[int]value.Value{0: I(10)}},           // another value
		{"UPDATE t SET id = 2 WHERE id = 10;", mtEq(0, I(10)), map[int]value.Value{0: I(2)}},           // a value another row holds
		{"UPDATE t SET id = NULL WHERE s = 'b';", mtEq(1, S("b")), map[int]value.Value{0: N}},          // to NULL
		{"UPDATE t SET id = 7 WHERE id IS NULL;", mtIsNull(0), map[int]value.Value{0: I(7)}},           // from NULL (two rows)
		{"UPDATE t SET s = 'z' WHERE id = 7;", mtEq(0, I(7)), map[int]value.Value{1: S("z")}},          // TEXT, two rows
		{"UPDATE t SET s = NULL WHERE s = 'a';", mtEq(1, S("a")), map[int]value.Value{1: N}},           // TEXT to NULL
		{"UPDATE t SET s = 'q' WHERE s IS NULL;", mtIsNull(1), map[int]value.Value{1: S("q")}},         // TEXT from NULL
		{"UPDATE t SET f = FALSE WHERE f = TRUE;", mtEq(2, B(true)), map[int]value.Value{2: B(false)}}, // BOOLEAN
		{"UPDATE t SET f = TRUE WHERE f IS NULL;", mtIsNull(2), map[int]value.Value{2: B(true)}},       // BOOLEAN from NULL
		{"UPDATE t SET id = 1 WHERE id = 2;", mtEq(0, I(2)), map[int]value.Value{0: I(1)}},             // two rows to 1
		{"UPDATE t SET id = 2 WHERE id = 1;", mtEq(0, I(1)), map[int]value.Value{0: I(2)}},             // and back
		{"UPDATE t SET id = 1, s = 'a', f = NULL WHERE id = 2;", mtEq(0, I(2)), map[int]value.Value{0: I(1), 1: S("a"), 2: N}},
		{"UPDATE t SET id = 3, s = 'c', f = FALSE;", func([]value.Value) bool { return true }, map[int]value.Value{0: I(3), 1: S("c"), 2: B(false)}},
		{"UPDATE t SET id = 4 WHERE id = 99;", mtEq(0, I(99)), map[int]value.Value{0: I(4)}}, // no row
	}
	for _, s := range steps {
		n := mtSet(model, s.pred, s.set)
		updOK(t, e, s.sql, n)
		mtTable(t, e, "t", ixs, model, probes)
	}
}

func TestMaintainUpdateOtherColumn(t *testing.T) {
	e, ixs, model, probes := mtSmall(t)
	n := mtSet(model, mtEq(0, I(1)), map[int]value.Value{3: I(99)})
	updOK(t, e, "UPDATE t SET n = 99 WHERE id = 1;", n)
	mtTable(t, e, "t", ixs, model, probes)
	lookupIs(t, e, "t_h_id", I(1), row(I(1), S("a"), B(true), I(99)))
	lookupIs(t, e, "t_b_s", S("a"), row(I(1), S("a"), B(true), I(99)), row(I(5), S("a"), N, I(0)))
	n = mtSet(model, func([]value.Value) bool { return true }, map[int]value.Value{3: I(-4)})
	updOK(t, e, "UPDATE t SET n = -4;", n)
	mtTable(t, e, "t", ixs, model, probes)

	// The battery fixture: Ben's city changes, both indexes return the new row.
	b := batteryIndexed(t)
	updOK(t, b, "UPDATE users SET city_id = 30, name = 'Benny' WHERE id = 2;", 1)
	lookupIs(t, b, "idx_users_id", I(2), row(I(2), S("Benny"), N, I(30)))
	updOK(t, b, "UPDATE users SET name = 'Ida' WHERE age = 30;", 2)
	lookupIs(t, b, "idx_users_age", I(30), row(I(1), S("Ida"), I(30), I(10)), row(I(1000), S("Ida"), I(30), N))
	lookupIs(t, b, "idx_users_id", I(1), row(I(1), S("Ida"), I(30), I(10)))
}

func TestMaintainUpdateSameValue(t *testing.T) {
	e, ixs, model, probes := mtSmall(t)
	for _, s := range []struct {
		sql  string
		pred func([]value.Value) bool
		set  map[int]value.Value
	}{
		{"UPDATE t SET id = 1 WHERE id = 1;", mtEq(0, I(1)), map[int]value.Value{0: I(1)}},
		{"UPDATE t SET id = 1 WHERE id = 1;", mtEq(0, I(1)), map[int]value.Value{0: I(1)}},
		{"UPDATE t SET s = 'a' WHERE s = 'a';", mtEq(1, S("a")), map[int]value.Value{1: S("a")}},
		{"UPDATE t SET id = 2, s = 'b', f = FALSE WHERE id = 2;", mtEq(0, I(2)), map[int]value.Value{0: I(2), 1: S("b"), 2: B(false)}},
		{"UPDATE t SET f = TRUE WHERE f = TRUE;", mtEq(2, B(true)), map[int]value.Value{2: B(true)}},
		{"UPDATE t SET id = 3 WHERE id IS NOT NULL;", func(r []value.Value) bool { return r[0].Kind != value.KindNull }, map[int]value.Value{0: I(3)}}, // 3's row keeps 3
		{"UPDATE t SET id = 3 WHERE id = 3;", mtEq(0, I(3)), map[int]value.Value{0: I(3)}},
		{"UPDATE t SET id = 8 WHERE id = 3;", mtEq(0, I(3)), map[int]value.Value{0: I(8)}},
	} {
		n := mtSet(model, s.pred, s.set)
		updOK(t, e, s.sql, n)
		mtTable(t, e, "t", ixs, model, probes)
	}
}

func TestMaintainUpdateForwarded(t *testing.T) {
	// Rows of about 60 bytes fill the first page; growing some of them to
	// 1200 bytes forwards them (D-16). Their entries keep the home RID.
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT, f BOOLEAN);")
	ixs := mtSixIndexes(t, e, "t")
	var model [][]value.Value
	for i := 0; i < 240; i++ {
		model = append(model, row(I(int64(i)), S(fmt.Sprintf("r%03d-", i)+pattern(50, i)), B(i%3 == 0)))
	}
	insertRows(t, e, "t", model, 40)
	probes := map[int][]value.Value{0: {I(1000), I(1001)}, 1: {}, 2: {B(true), B(false)}}
	for _, r := range model {
		probes[1] = append(probes[1], r[1])
	}
	mtTable(t, e, "t", ixs, model, probes)

	grow := func(i int) string { return fmt.Sprintf("g%03d-", i) + pattern(1200, i) }
	for _, i := range []int{0, 3, 7, 20, 41} {
		g := S(grow(i))
		probes[1] = append(probes[1], g)
		n := mtSet(model, mtEq(0, I(int64(i))), map[int]value.Value{1: g})
		updOK(t, e, fmt.Sprintf("UPDATE t SET s = %s WHERE id = %d;", sqlText(g.S), i), n)
		mtTable(t, e, "t", ixs, model, probes)
		lookupIs(t, e, "t_b_s", g, row(I(int64(i)), g, B(i%3 == 0)))
		lookupIs(t, e, "t_h_id", I(int64(i)), row(I(int64(i)), g, B(i%3 == 0)))
	}
	// Update the forwarded rows again: other columns, the TEXT again, back to short.
	for _, s := range []struct {
		sql  string
		pred func([]value.Value) bool
		set  map[int]value.Value
	}{
		{"UPDATE t SET id = 1000, f = FALSE WHERE id = 3;", mtEq(0, I(3)), map[int]value.Value{0: I(1000), 2: B(false)}},
		{"UPDATE t SET s = " + sqlText(grow(99)) + " WHERE id = 7;", mtEq(0, I(7)), map[int]value.Value{1: S(grow(99))}},
		{"UPDATE t SET s = 'short' WHERE id = 20;", mtEq(0, I(20)), map[int]value.Value{1: S("short")}},
		{"UPDATE t SET s = " + sqlText(grow(98)) + " WHERE id < 2;", func(r []value.Value) bool { return r[0].I < 2 }, map[int]value.Value{1: S(grow(98))}},
	} {
		probes[1] = append(probes[1], S(grow(99)), S(grow(98)), S("short"))
		n := mtSet(model, s.pred, s.set)
		updOK(t, e, s.sql, n)
		mtTable(t, e, "t", ixs, model, probes)
	}
	// Delete a forwarded row and insert rows into the space it leaves.
	var n int
	model, n = mtDel(model, mtEq(0, I(1000)))
	delCount(t, e, "DELETE FROM t WHERE id = 1000;", n)
	mtTable(t, e, "t", ixs, model, probes)
	more := [][]value.Value{row(I(3), S("new3"), B(true)), row(I(1001), S(grow(0)), N)}
	insertRows(t, e, "t", more, 2)
	model = append(model, more...)
	probes[1] = append(probes[1], S("new3"))
	mtTable(t, e, "t", ixs, model, probes)
}

// --- acceptance 5: key size on INSERT and UPDATE ---

// mtKeyTable is t(id INTEGER, s TEXT) with a HASH index on s, the BTREE ib
// on s, then a HASH and a BTREE on id, and four rows.
func mtKeyTable(t *testing.T) (*engine.Engine, []mtIndex, [][]value.Value) {
	t.Helper()
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT);")
	model := [][]value.Value{row(I(1), S("a")), row(I(2), S("bb")), row(I(3), N), row(I(4), S("a"))}
	insertRows(t, e, "t", model, 4)
	for _, sql := range []string{
		"CREATE INDEX ih ON t(s) USING HASH;",
		"CREATE INDEX ib ON t(s) USING BTREE;",
		"CREATE INDEX hid ON t(id) USING HASH;",
		"CREATE INDEX bid ON t(id) USING BTREE;",
	} {
		ciOK(t, e, sql)
	}
	return e, []mtIndex{{"ih", 1}, {"ib", 1}, {"hid", 0}, {"bid", 0}}, model
}

// mtKeySnapKeys are the keys a key-size test records: present values and the
// values its statements try to store.
func mtKeySnapKeys(big string) map[string][]value.Value {
	ints := []value.Value{I(1), I(2), I(3), I(4), I(10), I(11), I(12), I(99)}
	texts := []value.Value{S("a"), S("bb"), S("p"), S("q"), S(big), S(big[:1312])}
	return map[string][]value.Value{"ih": texts, "ib": texts, "hid": ints, "bid": ints}
}

func TestMaintainKeyTooLarge(t *testing.T) {
	for _, size := range []int{1313, 100000} {
		big := pattern(size, 4)
		B := sqlText(big)
		for _, c := range []struct {
			sql string
			tag engine.Tag
		}{
			{"INSERT INTO t VALUES (10, " + B + ");", engine.TagInsert},
			{"INSERT INTO t VALUES (10, 'p'), (11, 'q'), (12, " + B + ");", engine.TagInsert},
			{"INSERT INTO t VALUES (10, 'p'), (12, " + B + "), (11, 'q');", engine.TagInsert},
			{"INSERT INTO t (s, id) VALUES ('p', 10), (" + B + ", 12);", engine.TagInsert},
			{"UPDATE t SET s = " + B + " WHERE id = 2;", engine.TagUpdate},
			{"UPDATE t SET s = " + B + ";", engine.TagUpdate},
			{"UPDATE t SET id = 99, s = " + B + " WHERE id >= 2;", engine.TagUpdate},
			{"UPDATE t SET s = " + B + " WHERE s IS NULL;", engine.TagUpdate},
		} {
			t.Run(fmt.Sprintf("%d/%.60s", size, c.sql), func(t *testing.T) {
				e, ixs, model := mtKeyTable(t)
				snap := mtTake(t, e, "t", mtKeySnapKeys(big))
				mtErr[*dberr.ExecError](t, e, c.sql, c.tag, fmt.Sprintf(sizeErr, size))
				snap.same(t, e)
				mtTable(t, e, "t", ixs, model, nil)
				// Nothing was left behind at the rows' would-be places: the
				// same rows without the oversized value go in and are found once.
				insertOK(t, e, "INSERT INTO t VALUES (10, 'p'), (11, 'q');", 2)
				model = append(model, row(I(10), S("p")), row(I(11), S("q")))
				n := mtSet(model, mtEq(0, I(2)), map[int]value.Value{1: S("zz")})
				updOK(t, e, "UPDATE t SET s = 'zz' WHERE id = 2;", n)
				mtTable(t, e, "t", ixs, model, map[int][]value.Value{0: {I(12), I(99)}, 1: {S("bb"), S(big[:1312])}})
			})
		}
	}
}

func TestMaintainKeySizeLimitIncluded(t *testing.T) {
	for _, c := range []struct {
		name string
		v    string
	}{
		{"1312", pattern(1312, 6)},
		{"1312 bytes in 656 runes", strings.Repeat("é", 656)},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ixs, model := mtKeyTable(t)
			insertOK(t, e, "INSERT INTO t VALUES (10, "+sqlText(c.v)+");", 1)
			model = append(model, row(I(10), S(c.v)))
			other := c.v[:len(c.v)-2] + "zz"
			n := mtSet(model, mtEq(0, I(1)), map[int]value.Value{1: S(other)})
			updOK(t, e, "UPDATE t SET s = "+sqlText(other)+" WHERE id = 1;", n)
			mtTable(t, e, "t", ixs, model, map[int][]value.Value{1: {S(c.v + "a"), S(flipLast(c.v))}})
			lookupIs(t, e, "ib", S(c.v), row(I(10), S(c.v)))
			lookupIs(t, e, "ib", S(other), row(I(1), S(other)))
			// One byte more fails.
			mtErr[*dberr.ExecError](t, e, "INSERT INTO t VALUES (11, "+sqlText(c.v+"a")+");", engine.TagInsert, fmt.Sprintf(sizeErr, 1313))
			mtErr[*dberr.ExecError](t, e, "UPDATE t SET s = "+sqlText(c.v+"a")+" WHERE id = 10;", engine.TagUpdate, fmt.Sprintf(sizeErr, 1313))
			mtTable(t, e, "t", ixs, model, nil)
		})
	}
}

func TestMaintainHashOnlyHugeText(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE h (id INTEGER, s TEXT);")
	ciOK(t, e, "CREATE INDEX hs ON h(s) USING HASH;")
	ciOK(t, e, "CREATE INDEX hs2 ON h(s) USING HASH;")
	ciOK(t, e, "CREATE INDEX bid ON h(id) USING BTREE;")
	ixs := []mtIndex{{"hs", 1}, {"hs2", 1}, {"bid", 0}}
	h1, h2 := pattern(100000, 1), pattern(100000, 2)
	insertOK(t, e, "INSERT INTO h VALUES (1, "+sqlText(h1)+"), (2, 'x');", 2)
	model := [][]value.Value{row(I(1), S(h1)), row(I(2), S("x"))}
	probes := map[int][]value.Value{1: {S(h1), S(h2), S(flipLast(h1)), S(h1[:99999]), S(h1 + "a")}}
	mtTable(t, e, "h", ixs, model, probes)
	lookupIs(t, e, "hs", S(h1), row(I(1), S(h1)))
	updOK(t, e, "UPDATE h SET s = "+sqlText(h2)+" WHERE id = 1;", 1)
	model[0][1] = S(h2)
	mtTable(t, e, "h", ixs, model, probes)
	lookupIs(t, e, "hs", S(h2), row(I(1), S(h2)))
	lookupIs(t, e, "hs", S(h1))
}

// --- acceptance 6: the key check's place in a multi-row INSERT ---

func TestMaintainKeyCheckOrderInsert(t *testing.T) {
	B := sqlText(pattern(1313, 7))
	for _, c := range []struct {
		sql  string
		want func(t *testing.T, e *engine.Engine, sql string)
	}{
		{"INSERT INTO t VALUES (1, " + B + "), (2, 'x', 3);", func(t *testing.T, e *engine.Engine, sql string) {
			mtErr[*dberr.ExecError](t, e, sql, engine.TagInsert, fmt.Sprintf(sizeErr, 1313))
		}},
		{"INSERT INTO t VALUES (1, 'x', 3), (2, " + B + ");", func(t *testing.T, e *engine.Engine, sql string) {
			mtErr[*dberr.BindError](t, e, sql, engine.TagInsert, "bind error: INSERT row 1 has 3 values, expected 2")
		}},
		{"INSERT INTO t VALUES (1, 'a'), ('x', " + B + ");", func(t *testing.T, e *engine.Engine, sql string) {
			mtErr[*dberr.TypeError](t, e, sql, engine.TagInsert, `type error: column "id" is INTEGER but the value is TEXT`)
		}},
		{"INSERT INTO t VALUES (1, " + B + "), ('x', 'a');", func(t *testing.T, e *engine.Engine, sql string) {
			mtErr[*dberr.ExecError](t, e, sql, engine.TagInsert, fmt.Sprintf(sizeErr, 1313))
		}},
		{"INSERT INTO t VALUES (1, 'a'), (2, " + B + "), (3, 'b', 4);", func(t *testing.T, e *engine.Engine, sql string) {
			mtErr[*dberr.ExecError](t, e, sql, engine.TagInsert, fmt.Sprintf(sizeErr, 1313))
		}},
		{"INSERT INTO t VALUES (1, 'a'), (2, 'b', 4), (3, " + B + ");", func(t *testing.T, e *engine.Engine, sql string) {
			mtErr[*dberr.BindError](t, e, sql, engine.TagInsert, "bind error: INSERT row 2 has 3 values, expected 2")
		}},
		{"INSERT INTO t VALUES (" + B + ", " + B + ");", func(t *testing.T, e *engine.Engine, sql string) {
			mtErr[*dberr.TypeError](t, e, sql, engine.TagInsert, `type error: column "id" is INTEGER but the value is TEXT`)
		}},
	} {
		t.Run(fmt.Sprintf("%.70s", c.sql), func(t *testing.T) {
			e := engine.New()
			exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT); INSERT INTO t VALUES (7, 'a'), (8, NULL);")
			ciOK(t, e, "CREATE INDEX ib ON t(s) USING BTREE;")
			ciOK(t, e, "CREATE INDEX hid ON t(id) USING HASH;")
			snap := mtTake(t, e, "t", map[string][]value.Value{
				"ib":  {S("a"), S("b"), S("x")},
				"hid": {I(1), I(2), I(3), I(7), I(8)},
			})
			c.want(t, e, c.sql)
			snap.same(t, e)
		})
	}
}

// --- acceptance 7: SET and WHERE errors before the key check ---

func TestMaintainKeyCheckOrderUpdate(t *testing.T) {
	B := sqlText(pattern(1313, 8))
	setup := func(t *testing.T) (*engine.Engine, mtSnap) {
		e := engine.New()
		exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT); INSERT INTO t VALUES (1, 'a'), (2, NULL), (3, 'c');")
		ciOK(t, e, "CREATE INDEX ib ON t(s) USING BTREE;")
		ciOK(t, e, "CREATE INDEX hid ON t(id) USING HASH;")
		return e, mtTake(t, e, "t", map[string][]value.Value{"ib": {S("a"), S("c")}, "hid": {I(1), I(2), I(3)}})
	}
	t.Run("set type error first", func(t *testing.T) {
		e, snap := setup(t)
		mtErr[*dberr.TypeError](t, e, "UPDATE t SET s = "+B+", id = 'x';", engine.TagUpdate, `type error: column "id" is INTEGER but the value is TEXT`)
		snap.same(t, e)
	})
	t.Run("set unknown column first", func(t *testing.T) {
		e, snap := setup(t)
		mtErr[*dberr.BindError](t, e, "UPDATE t SET s = "+B+", nope = 1;", engine.TagUpdate, `bind error: column "nope" does not exist`)
		snap.same(t, e)
	})
	t.Run("where error first", func(t *testing.T) {
		e, snap := setup(t)
		mtErr[*dberr.BindError](t, e, "UPDATE t SET s = "+B+" WHERE nope = 1;", engine.TagUpdate, `bind error: column "nope" does not exist`)
		snap.same(t, e)
	})
	t.Run("no row matched", func(t *testing.T) {
		e, snap := setup(t)
		updOK(t, e, "UPDATE t SET s = "+B+" WHERE id = 999;", 0)
		updOK(t, e, "UPDATE t SET s = "+B+" WHERE s = 'zz';", 0)
		snap.same(t, e)
	})
	t.Run("a row matched", func(t *testing.T) {
		e, snap := setup(t)
		mtErr[*dberr.ExecError](t, e, "UPDATE t SET s = "+B+" WHERE id = 3;", engine.TagUpdate, fmt.Sprintf(sizeErr, 1313))
		snap.same(t, e)
		mtErr[*dberr.ExecError](t, e, "UPDATE t SET s = "+B+" WHERE id = 2;", engine.TagUpdate, fmt.Sprintf(sizeErr, 1313))
		snap.same(t, e)
	})
}

// --- acceptance 8: several oversized B+ tree keys in one row ---

func TestMaintainKeySizeEarliestIndexNamed(t *testing.T) {
	a1400 := sqlText(pattern(1400, 1))
	b1313 := sqlText(pattern(1313, 2))
	setup := func(t *testing.T, hashFirst bool) (*engine.Engine, mtSnap) {
		e := engine.New()
		exOK(t, e, "CREATE TABLE t (id INTEGER, a TEXT, b TEXT); INSERT INTO t VALUES (1, 'x', 'y'), (2, NULL, 'y');")
		if hashFirst {
			ciOK(t, e, "CREATE INDEX ha ON t(a) USING HASH;")
		}
		ciOK(t, e, "CREATE INDEX ib ON t(b) USING BTREE;")
		ciOK(t, e, "CREATE INDEX ia ON t(a) USING BTREE;")
		keys := map[string][]value.Value{"ib": {S("y"), S("x")}, "ia": {S("x"), S("y")}}
		if hashFirst {
			keys["ha"] = []value.Value{S("x"), S(pattern(1400, 1))}
		}
		return e, mtTake(t, e, "t", keys)
	}
	for _, hashFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("hashFirst=%t", hashFirst), func(t *testing.T) {
			for _, c := range []struct {
				sql, msg string
				tag      engine.Tag
			}{
				{"INSERT INTO t VALUES (3, " + a1400 + ", " + b1313 + ");", mtSizeErr(1313, "ib"), engine.TagInsert},
				{"INSERT INTO t (b, a, id) VALUES (" + b1313 + ", " + a1400 + ", 3);", mtSizeErr(1313, "ib"), engine.TagInsert},
				{"UPDATE t SET a = " + a1400 + ", b = " + b1313 + ";", mtSizeErr(1313, "ib"), engine.TagUpdate},
				{"UPDATE t SET b = " + b1313 + ", a = " + a1400 + " WHERE id = 1;", mtSizeErr(1313, "ib"), engine.TagUpdate},
				// Only the later index's key is oversized: it is named, with its own size.
				{"INSERT INTO t VALUES (3, " + a1400 + ", 'y');", mtSizeErr(1400, "ia"), engine.TagInsert},
				{"UPDATE t SET a = " + a1400 + " WHERE id = 2;", mtSizeErr(1400, "ia"), engine.TagUpdate},
			} {
				e, snap := setup(t, hashFirst)
				mtErr[*dberr.ExecError](t, e, c.sql, c.tag, c.msg)
				snap.same(t, e)
			}
		})
	}
}

func TestMaintainKeySizeTwoBTreesOneColumn(t *testing.T) {
	big := sqlText(pattern(1313, 3))
	for _, order := range [][]string{{"zb", "ab"}, {"ab", "zb"}} {
		t.Run(order[0]+" first", func(t *testing.T) {
			e := engine.New()
			exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT); INSERT INTO t VALUES (1, 'x');")
			ciOK(t, e, "CREATE INDEX hs ON t(s) USING HASH;")
			for _, name := range order {
				ciOK(t, e, fmt.Sprintf("CREATE INDEX %s ON t(s) USING BTREE;", name))
			}
			snap := mtTake(t, e, "t", map[string][]value.Value{"zb": {S("x")}, "ab": {S("x")}, "hs": {S("x")}})
			mtErr[*dberr.ExecError](t, e, "INSERT INTO t VALUES (2, "+big+");", engine.TagInsert, mtSizeErr(1313, order[0]))
			mtErr[*dberr.ExecError](t, e, "UPDATE t SET s = "+big+";", engine.TagUpdate, mtSizeErr(1313, order[0]))
			snap.same(t, e)
		})
	}
}

// --- acceptance 9: any failing statement leaves every index as it was ---

func TestMaintainFailedStatementChangesNoIndex(t *testing.T) {
	big := sqlText(pattern(1313, 5))
	for _, c := range []struct {
		sql  string
		kind string // "bind", "type" or "exec"
		msg  string // "" checks only the kind
	}{
		{"INSERT INTO users VALUES (6, 'F', 1, 1), (7, 'G', 2);", "bind", "bind error: INSERT row 2 has 3 values, expected 4"},
		{"INSERT INTO users VALUES (6, 'F', 1, 1), (7, 'G', 'x', 2);", "type", `type error: column "age" is INTEGER but the value is TEXT`},
		{"INSERT INTO users VALUES (6, 'F', 1, 1), (7, 'G', 2, 2), (8, " + big + ", 3, 3);", "exec", mtSizeErr(1313, "b_name")},
		{"INSERT INTO users VALUES (6, " + big + ", 1, 1), (7, 'G', 2, 2);", "exec", mtSizeErr(1313, "b_name")},
		{"INSERT INTO users (id, nope) VALUES (1, 2);", "bind", `bind error: column "nope" does not exist`},
		{"UPDATE users SET age = 'x';", "type", `type error: column "age" is INTEGER but the value is TEXT`},
		{"UPDATE users SET name = " + big + " WHERE age = 30;", "exec", mtSizeErr(1313, "b_name")},
		{"UPDATE users SET age = 5, name = " + big + ";", "exec", mtSizeErr(1313, "b_name")},
		{"UPDATE users SET name = " + big + " WHERE id = 1000;", "exec", mtSizeErr(1313, "b_name")},
		{"UPDATE users SET age = 1 WHERE nope = 1;", "bind", `bind error: column "nope" does not exist`},
		{"DELETE FROM users WHERE nope = 1;", "bind", `bind error: column "nope" does not exist`},
		{"DELETE FROM users WHERE name = 1;", "type", ""},
	} {
		t.Run(fmt.Sprintf("%.60s", c.sql), func(t *testing.T) {
			e := batteryIndexed(t)
			ciOK(t, e, "CREATE INDEX b_name ON users(name) USING BTREE;")
			ciOK(t, e, "CREATE INDEX h_city ON users(city_id) USING HASH;")
			ints := []value.Value{I(1), I(2), I(3), I(4), I(5), I(6), I(7), I(8), I(10), I(20), I(30), I(40), I(1000)}
			names := []value.Value{S("Ada"), S("Ben"), S("Cy"), S("Zoe"), S("F"), S("G")}
			snap := mtTake(t, e, "users", map[string][]value.Value{
				"idx_users_id": ints, "idx_users_age": ints, "b_name": names, "h_city": ints,
			})
			r := one(t, e, c.sql)
			var err error
			switch c.kind {
			case "bind":
				var be *dberr.BindError
				if errors.As(r.Err, &be) {
					err = be
				}
			case "type":
				var te *dberr.TypeError
				if errors.As(r.Err, &te) {
					err = te
				}
			case "exec":
				var ee *dberr.ExecError
				if errors.As(r.Err, &ee) {
					err = ee
				}
			}
			if err == nil {
				t.Fatalf("Err = %v (%T), want a %s error", r.Err, r.Err, c.kind)
			}
			if c.msg != "" && r.Err.Error() != c.msg {
				t.Fatalf("Err.Error() = %q, want %q", r.Err.Error(), c.msg)
			}
			snap.same(t, e)
			wantRows(t, selectAll(t, e, "users").Rows, usersRows()...)
		})
	}
}

// --- acceptance 10: seeded random statement sequences against a model ---

type mtCol struct {
	name string
	kind value.Kind
}

type mtIx struct {
	name  string
	col   int
	btree bool
}

// mtModel is the test's model of table t: its columns, live rows and
// indexes in creation order, plus every value each column ever held.
type mtModel struct {
	cols    []mtCol
	rows    [][]value.Value
	ixs     []mtIx
	nIx     int
	ever    []map[string]value.Value
	rng     *rand.Rand
	nextCol int
}

// mtExp is what a statement must give: Err nil with Count, or an error of
// kind ("bind", "type", "exec") with Error() msg; for CREATE INDEX on
// oversized values only prefix/suffix (the size reported among several is
// left open by Step 50).
type mtExp struct {
	kind, msg      string
	prefix, suffix string
	count          int
}

func (m *mtModel) text() string {
	switch n := m.rng.Intn(10); {
	case n < 5:
		return []string{"a", "b", "c", "dd", "a b"}[m.rng.Intn(5)]
	case n < 9:
		lens := []int{1, 5, 40, 200, 700, 1311, 1312, 1313, 1320}
		return pattern(lens[m.rng.Intn(len(lens))], m.rng.Intn(2))
	default:
		return pattern(1+m.rng.Intn(1320), 2)
	}
}

func (m *mtModel) val(k value.Kind) value.Value {
	if m.rng.Intn(6) == 0 {
		return N
	}
	return m.nonNull(k)
}

func (m *mtModel) nonNull(k value.Kind) value.Value {
	switch k {
	case value.KindInt:
		return I(int64(m.rng.Intn(12)))
	case value.KindText:
		return S(m.text())
	case value.KindBool:
		return B(m.rng.Intn(2) == 0)
	}
	panic(fmt.Sprintf("test bug: kind %v", k))
}

// wrong returns a non-NULL value of a kind other than k.
func (m *mtModel) wrong(k value.Kind) value.Value {
	others := map[value.Kind][]value.Kind{
		value.KindInt:  {value.KindText, value.KindBool},
		value.KindText: {value.KindInt, value.KindBool},
		value.KindBool: {value.KindInt, value.KindText},
	}[k]
	o := others[m.rng.Intn(2)]
	if o == value.KindText {
		return S("x")
	}
	return m.nonNull(o)
}

func mtFits(c mtCol, v value.Value) string {
	if v.Kind != value.KindNull && v.Kind != c.kind {
		return fmt.Sprintf("type error: column %q is %v but the value is %v", c.name, c.kind, v.Kind)
	}
	return ""
}

// keyErr is the key-size error a new row image gives: the earliest created
// B+ tree index whose value is oversized, with its size; "" if none.
func (m *mtModel) keyErr(r []value.Value) string {
	for _, ix := range m.ixs {
		v := r[ix.col]
		if ix.btree && v.Kind == value.KindText && len(v.S) > 1312 {
			return mtSizeErr(len(v.S), ix.name)
		}
	}
	return ""
}

func (m *mtModel) insert() (string, mtExp, func()) {
	positions := make([]int, len(m.cols))
	for i := range positions {
		positions[i] = i
	}
	list := ""
	if m.rng.Intn(5) == 0 {
		perm := m.rng.Perm(len(m.cols))
		positions = perm[:1+m.rng.Intn(len(perm))]
		var names []string
		for _, p := range positions {
			names = append(names, m.cols[p].name)
		}
		list = " (" + strings.Join(names, ", ") + ")"
	}
	var exp mtExp
	var added [][]value.Value
	var parts []string
	n := 1 + m.rng.Intn(4)
	for k := 1; k <= n; k++ {
		cnt := len(positions)
		if m.rng.Intn(25) == 0 {
			cnt++
		} else if m.rng.Intn(25) == 0 && cnt > 1 {
			cnt--
		}
		vals := make([]value.Value, cnt)
		for i := range vals {
			if i < len(positions) {
				vals[i] = m.val(m.cols[positions[i]].kind)
			} else {
				vals[i] = I(1)
			}
		}
		if cnt == len(positions) && m.rng.Intn(25) == 0 {
			i := m.rng.Intn(cnt)
			vals[i] = m.wrong(m.cols[positions[i]].kind)
		}
		lits := make([]string, cnt)
		for i, v := range vals {
			lits[i] = lit(v)
		}
		parts = append(parts, "("+strings.Join(lits, ", ")+")")
		if exp.kind != "" {
			continue
		}
		if cnt != len(positions) {
			exp = mtExp{kind: "bind", msg: fmt.Sprintf("bind error: INSERT row %d has %d values, expected %d", k, cnt, len(positions))}
			continue
		}
		full := make([]value.Value, len(m.cols))
		for i := range full {
			full[i] = N
		}
		for i, v := range vals {
			if msg := mtFits(m.cols[positions[i]], v); msg != "" && exp.kind == "" {
				exp = mtExp{kind: "type", msg: msg}
			}
			full[positions[i]] = v
		}
		if exp.kind != "" {
			continue
		}
		if msg := m.keyErr(full); msg != "" {
			exp = mtExp{kind: "exec", msg: msg}
			continue
		}
		added = append(added, full)
	}
	sql := "INSERT INTO t" + list + " VALUES " + strings.Join(parts, ", ") + ";"
	if exp.kind != "" {
		return sql, exp, func() {}
	}
	return sql, mtExp{count: len(added)}, func() { m.rows = append(m.rows, added...) }
}

// where returns a WHERE clause (maybe empty), its predicate under SQL
// three-valued logic (a NULL operand never matches), and whether it names
// a missing column.
func (m *mtModel) where() (string, func([]value.Value) bool, bool) {
	switch m.rng.Intn(20) {
	case 0:
		return " WHERE nope = 1", nil, true
	case 1:
		return "", func([]value.Value) bool { return true }, false
	}
	c := m.rng.Intn(len(m.cols))
	col := m.cols[c]
	notNull := func(r []value.Value) bool { return r[c].Kind != value.KindNull }
	switch m.rng.Intn(8) {
	case 0:
		return " WHERE " + col.name + " IS NULL", func(r []value.Value) bool { return !notNull(r) }, false
	case 1:
		return " WHERE " + col.name + " IS NOT NULL", notNull, false
	}
	switch col.kind {
	case value.KindInt:
		v := int64(m.rng.Intn(13))
		switch m.rng.Intn(4) {
		case 0:
			return fmt.Sprintf(" WHERE %s < %d", col.name, v), func(r []value.Value) bool { return notNull(r) && r[c].I < v }, false
		case 1:
			return fmt.Sprintf(" WHERE %s >= %d", col.name, v), func(r []value.Value) bool { return notNull(r) && r[c].I >= v }, false
		case 2:
			return fmt.Sprintf(" WHERE %s <> %d", col.name, v), func(r []value.Value) bool { return notNull(r) && r[c].I != v }, false
		default:
			return fmt.Sprintf(" WHERE %s = %d", col.name, v), func(r []value.Value) bool { return notNull(r) && r[c].I == v }, false
		}
	case value.KindText:
		v := m.text()
		if m.rng.Intn(3) == 0 {
			return fmt.Sprintf(" WHERE %s <> %s", col.name, sqlText(v)), func(r []value.Value) bool { return notNull(r) && r[c].S != v }, false
		}
		return fmt.Sprintf(" WHERE %s = %s", col.name, sqlText(v)), func(r []value.Value) bool { return notNull(r) && r[c].S == v }, false
	default:
		v := m.rng.Intn(2) == 0
		return fmt.Sprintf(" WHERE %s = %s", col.name, lit(B(v))), func(r []value.Value) bool { return notNull(r) && r[c].B == v }, false
	}
}

func (m *mtModel) update(t *testing.T) (string, mtExp, func()) {
	nset := 1
	if len(m.cols) > 1 && m.rng.Intn(2) == 0 {
		nset = 2
	}
	perm := m.rng.Perm(len(m.cols))[:nset]
	var items []string
	var exp mtExp
	set := map[int]value.Value{}
	for _, c := range perm {
		col := m.cols[c]
		if m.rng.Intn(30) == 0 {
			items = append(items, "nope = 1")
			if exp.kind == "" {
				exp = mtExp{kind: "bind", msg: `bind error: column "nope" does not exist`}
			}
			continue
		}
		v := m.val(col.kind)
		if m.rng.Intn(20) == 0 {
			v = m.wrong(col.kind)
		}
		items = append(items, col.name+" = "+lit(v))
		if msg := mtFits(col, v); msg != "" && exp.kind == "" {
			exp = mtExp{kind: "type", msg: msg}
		}
		set[c] = v
	}
	w, pred, bad := m.where()
	sql := "UPDATE t SET " + strings.Join(items, ", ") + w + ";"
	if exp.kind != "" {
		return sql, exp, func() {}
	}
	if bad {
		return sql, mtExp{kind: "bind", msg: `bind error: column "nope" does not exist`}, func() {}
	}
	n := 0
	keyMsgs := map[string]bool{}
	for _, r := range m.rows {
		if !pred(r) {
			continue
		}
		n++
		img := append([]value.Value{}, r...)
		for c, v := range set {
			img[c] = v
		}
		if msg := m.keyErr(img); msg != "" {
			keyMsgs[msg] = true
		}
	}
	if len(keyMsgs) > 1 {
		t.Fatalf("test bug: matched rows give different key-size errors %v", keyMsgs)
	}
	for msg := range keyMsgs {
		return sql, mtExp{kind: "exec", msg: msg}, func() {}
	}
	return sql, mtExp{count: n}, func() { mtSet(m.rows, pred, set) }
}

func (m *mtModel) delete() (string, mtExp, func()) {
	w, pred, bad := m.where()
	if w == "" && m.rng.Intn(3) != 0 {
		// Keep DELETE without WHERE rarer, so tables grow.
		w, pred, bad = " WHERE id IS NULL", mtIsNull(0), false
	}
	sql := "DELETE FROM t" + w + ";"
	if bad {
		return sql, mtExp{kind: "bind", msg: `bind error: column "nope" does not exist`}, func() {}
	}
	kept, n := mtDel(m.rows, pred)
	return sql, mtExp{count: n}, func() { m.rows = kept }
}

func (m *mtModel) alter() (string, mtExp, func()) {
	kind := []value.Kind{value.KindInt, value.KindText, value.KindBool}[m.rng.Intn(3)]
	name := fmt.Sprintf("c%d", m.nextCol)
	m.nextCol++
	sql := fmt.Sprintf("ALTER TABLE t ADD COLUMN %s %v;", name, kind)
	return sql, mtExp{}, func() {
		m.cols = append(m.cols, mtCol{name, kind})
		m.ever = append(m.ever, map[string]value.Value{})
		for i := range m.rows {
			m.rows[i] = append(m.rows[i], N)
		}
	}
}

func (m *mtModel) createIndex() (string, mtExp, func()) {
	c := m.rng.Intn(len(m.cols))
	btree := m.rng.Intn(2) == 0
	name := fmt.Sprintf("x%d", m.nIx)
	m.nIx++
	method := "HASH"
	if btree {
		method = "BTREE"
	}
	sql := fmt.Sprintf("CREATE INDEX %s ON t(%s) USING %s;", name, m.cols[c].name, method)
	if btree {
		for _, r := range m.rows {
			if v := r[c]; v.Kind == value.KindText && len(v.S) > 1312 {
				return sql, mtExp{kind: "exec", prefix: "exec error: index row size ", suffix: fmt.Sprintf(" exceeds maximum 1312 for index %q", name)}, func() {}
			}
		}
	}
	return sql, mtExp{}, func() { m.ixs = append(m.ixs, mtIx{name, c, btree}) }
}

func (m *mtModel) noteValues() {
	for _, r := range m.rows {
		for c, v := range r {
			if v.Kind != value.KindNull {
				m.ever[c][rowKey([]value.Value{v})] = v
			}
		}
	}
}

// probes are every value a column ever held plus 5 values no generated row holds.
func (m *mtModel) probes() map[int][]value.Value {
	out := map[int][]value.Value{}
	for c, col := range m.cols {
		var ps []value.Value
		for _, v := range m.ever[c] {
			ps = append(ps, v)
		}
		switch col.kind {
		case value.KindInt:
			ps = append(ps, I(12), I(13), I(-1), I(100), I(1<<40))
		case value.KindText:
			ps = append(ps, S("zz"), S("A"), S("a  "), S(pattern(1312, 5)), S(pattern(40, 6)))
		case value.KindBool:
			ps = append(ps, B(true), B(false))
		}
		out[c] = ps
	}
	return out
}

func (m *mtModel) indexes() []mtIndex {
	out := make([]mtIndex, len(m.ixs))
	for i, ix := range m.ixs {
		out[i] = mtIndex{ix.name, ix.col}
	}
	return out
}

func mtExpect(t *testing.T, step int, sql string, r engine.Result, exp mtExp) {
	t.Helper()
	ctx := fmt.Sprintf("statement %d %.100q", step, sql)
	if exp.kind == "" {
		if r.Err != nil {
			t.Fatalf("%s: unexpected error %v", ctx, r.Err)
		}
		if r.Count != exp.count {
			t.Fatalf("%s: Count = %d, want %d", ctx, r.Count, exp.count)
		}
		return
	}
	var ok bool
	switch exp.kind {
	case "bind":
		var be *dberr.BindError
		ok = errors.As(r.Err, &be)
	case "type":
		var te *dberr.TypeError
		ok = errors.As(r.Err, &te)
	case "exec":
		var ee *dberr.ExecError
		ok = errors.As(r.Err, &ee)
	}
	if !ok {
		t.Fatalf("%s: Err = %v (%T), want a %s error %q", ctx, r.Err, r.Err, exp.kind, exp.msg+exp.prefix)
	}
	got := r.Err.Error()
	if exp.msg != "" && got != exp.msg {
		t.Fatalf("%s: Err.Error() = %q, want %q", ctx, got, exp.msg)
	}
	if exp.msg == "" && (!strings.HasPrefix(got, exp.prefix) || !strings.HasSuffix(got, exp.suffix)) {
		t.Fatalf("%s: Err.Error() = %q, want %q…%q", ctx, got, exp.prefix, exp.suffix)
	}
	if r.Count != 0 {
		t.Fatalf("%s: Count = %d with an error, want 0", ctx, r.Count)
	}
}

func TestMaintainRandomSequences(t *testing.T) {
	for seed := 0; seed < 300; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			m := &mtModel{
				cols: []mtCol{{"id", value.KindInt}, {"s", value.KindText}, {"f", value.KindBool}},
				ever: []map[string]value.Value{{}, {}, {}},
				rng:  rand.New(rand.NewSource(int64(5100 + seed))),
			}
			e := engine.New()
			exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT, f BOOLEAN);")
			create := func(name string, c int, btree bool) {
				method := "HASH"
				if btree {
					method = "BTREE"
				}
				ciOK(t, e, fmt.Sprintf("CREATE INDEX %s ON t(%s) USING %s;", name, m.cols[c].name, method))
				m.ixs = append(m.ixs, mtIx{name, c, btree})
			}
			// Half the seeds have a second BTREE on s: created first or last.
			if seed%4 == 2 {
				create("bs2", 1, true)
			}
			for c, col := range []string{"id", "s", "f"} {
				create("h_"+col, c, false)
				create("b_"+col, c, true)
			}
			if seed%4 == 3 {
				create("bs2", 1, true)
			}
			for step := 0; step < 40; step++ {
				var sql string
				var exp mtExp
				var apply func()
				switch r := m.rng.Intn(100); {
				case r < 42:
					sql, exp, apply = m.insert()
				case r < 66:
					sql, exp, apply = m.update(t)
				case r < 82:
					sql, exp, apply = m.delete()
				case r < 88 && m.nextCol < 3:
					sql, exp, apply = m.alter()
				case r < 96:
					sql, exp, apply = m.createIndex()
				default:
					sql, exp, apply = m.insert()
				}
				rs := e.Execute(sql)
				if len(rs) != 1 {
					t.Fatalf("statement %d %.100q: %d results, want 1", step, sql, len(rs))
				}
				mtExpect(t, step, sql, rs[0], exp)
				if exp.kind == "" {
					apply()
				}
				m.noteValues()
				wantRows(t, selectAll(t, e, "t").Rows, m.rows...)
				rcOK(t, e, "t", len(m.rows))
				if msg := mtDiff(e, m.indexes(), m.rows, m.probes()); msg != "" {
					t.Fatalf("after statement %d %.100q: %s", step, sql, msg)
				}
			}
		})
	}
}

// --- acceptance 11: DROP TABLE and ALTER TABLE on indexed tables ---

func TestMaintainAfterDropAndRecreate(t *testing.T) {
	e := batteryIndexed(t)
	ciOK(t, e, "CREATE INDEX o_user ON orders(user_id) USING HASH;")
	ciOK(t, e, "CREATE INDEX o_total ON orders(total) USING BTREE;")
	orders := [][]value.Value{row(I(1), I(1), I(50)), row(I(2), I(1), I(20)), row(I(3), I(3), I(99)), row(I(4), I(1000), I(5))}
	oIxs := []mtIndex{{"o_user", 1}, {"o_total", 2}}
	oProbes := map[int][]value.Value{1: {I(1), I(3), I(1000), I(7)}, 2: {I(50), I(20), I(99), I(5), I(0), I(77)}}

	wantOK(t, one(t, e, "DROP TABLE users;"), engine.TagDropTable)
	exOK(t, e, batteryLine(t, 39))
	// An old name on another column, and a new name on the old column.
	ciOK(t, e, "CREATE INDEX idx_users_id ON users(name) USING BTREE;")
	ciOK(t, e, "CREATE INDEX n_age ON users(age) USING HASH;")
	uIxs := []mtIndex{{"idx_users_id", 1}, {"n_age", 2}}
	uProbes := map[int][]value.Value{1: {S("Al"), S("Bo"), S("Ci"), S("Zoe"), S("Ada")}, 2: {I(30), I(31), I(50), I(40)}}
	noIndex(t, e, "idx_users_age", "idx_users_age")

	users := [][]value.Value{row(I(1), S("Al"), I(50), I(10)), row(I(7), S("Bo"), I(30), N), row(I(7), S("Ci"), N, I(20))}
	insertRows(t, e, "users", users, 3)
	mtTable(t, e, "users", uIxs, users, uProbes)
	noIndex(t, e, "idx_users_age", "idx_users_age")

	n := mtSet(users, mtEq(1, S("Bo")), map[int]value.Value{2: I(31)})
	updOK(t, e, "UPDATE users SET age = 31 WHERE name = 'Bo';", n)
	mtTable(t, e, "users", uIxs, users, uProbes)
	users, n = mtDel(users, mtEq(0, I(1)))
	delCount(t, e, "DELETE FROM users WHERE id = 1;", n)
	mtTable(t, e, "users", uIxs, users, uProbes)
	insertOK(t, e, "INSERT INTO users VALUES (1000, 'Zoe', 30, NULL), (1, 'Ada', 30, 10);", 2)
	users = append(users, row(I(1000), S("Zoe"), I(30), N), row(I(1), S("Ada"), I(30), I(10)))
	mtTable(t, e, "users", uIxs, users, uProbes)
	mtTable(t, e, "orders", oIxs, orders, oProbes)

	// DML on orders leaves the users indexes alone, and keeps its own.
	n = mtSet(orders, mtEq(0, I(1)), map[int]value.Value{2: I(0)})
	updOK(t, e, "UPDATE orders SET total = 0 WHERE id = 1;", n)
	insertOK(t, e, "INSERT INTO orders VALUES (5, 7, 77), (6, 1, 5);", 2)
	orders = append(orders, row(I(5), I(7), I(77)), row(I(6), I(1), I(5)))
	orders, n = mtDel(orders, mtEq(0, I(3)))
	delCount(t, e, "DELETE FROM orders WHERE id = 3;", n)
	mtTable(t, e, "orders", oIxs, orders, oProbes)
	mtTable(t, e, "users", uIxs, users, uProbes)
	exOK(t, e, "INSERT INTO cities VALUES (40, 'Pula'); UPDATE cities SET name = 'Zoe' WHERE id = 10; DELETE FROM cities WHERE id = 20;")
	mtTable(t, e, "users", uIxs, users, uProbes)
	mtTable(t, e, "orders", oIxs, orders, oProbes)
}

func TestMaintainAfterAlter(t *testing.T) {
	e := batteryIndexed(t)
	wantOK(t, one(t, e, "ALTER TABLE users ADD COLUMN email TEXT;"), engine.TagAlterTable)
	ext := func(r []value.Value, extra ...value.Value) []value.Value {
		return append(append([]value.Value{}, r...), extra...)
	}
	users := [][]value.Value{ext(uAda, N), ext(uBen, N), ext(uCy, N), ext(uZoe, N)}
	ixs := []mtIndex{{"idx_users_id", 0}, {"idx_users_age", 2}}
	probes := map[int][]value.Value{0: {I(5), I(6), I(4)}, 2: {I(30), I(41), I(22)}, 4: {S("ada@x"), S("z"), S("e@x")}}
	mtTable(t, e, "users", ixs, users, probes)

	insertOK(t, e, "INSERT INTO users VALUES (5, 'Eve', 30, 10, 'e@x'), (6, 'F', NULL, NULL, NULL);", 2)
	users = append(users, row(I(5), S("Eve"), I(30), I(10), S("e@x")), row(I(6), S("F"), N, N, N))
	mtTable(t, e, "users", ixs, users, probes)

	n := mtSet(users, mtEq(0, I(1)), map[int]value.Value{4: S("ada@x")})
	updOK(t, e, "UPDATE users SET email = 'ada@x' WHERE id = 1;", n)
	mtTable(t, e, "users", ixs, users, probes)
	lookupIs(t, e, "idx_users_id", I(1), row(I(1), S("Ada"), I(30), I(10), S("ada@x")))

	n = mtSet(users, mtEq(0, I(1000)), map[int]value.Value{2: I(41), 4: S("z")})
	updOK(t, e, "UPDATE users SET age = 41, email = 'z' WHERE id = 1000;", n)
	mtTable(t, e, "users", ixs, users, probes)
	lookupIs(t, e, "idx_users_age", I(41), row(I(1000), S("Zoe"), I(41), N, S("z")))

	// Indexes on the new column are maintained too.
	ciOK(t, e, "CREATE INDEX h_email ON users(email) USING HASH;")
	ciOK(t, e, "CREATE INDEX b_email ON users(email) USING BTREE;")
	ixs = append(ixs, mtIndex{"h_email", 4}, mtIndex{"b_email", 4})
	users, n = mtDel(users, mtEq(0, I(2)))
	delCount(t, e, "DELETE FROM users WHERE id = 2;", n)
	mtTable(t, e, "users", ixs, users, probes)

	wantOK(t, one(t, e, "ALTER TABLE users ADD COLUMN ok BOOLEAN;"), engine.TagAlterTable)
	for i := range users {
		users[i] = append(users[i], N)
	}
	mtTable(t, e, "users", ixs, users, probes)
	n = mtSet(users, mtEq(2, I(30)), map[int]value.Value{5: B(true), 4: S("e@x")})
	updOK(t, e, "UPDATE users SET ok = TRUE, email = 'e@x' WHERE age = 30;", n)
	mtTable(t, e, "users", ixs, users, probes)
	insertOK(t, e, "INSERT INTO users VALUES (4, 'Dee', 22, 20, 'z', FALSE);", 1)
	users = append(users, row(I(4), S("Dee"), I(22), I(20), S("z"), B(false)))
	mtTable(t, e, "users", ixs, users, probes)
}

// --- acceptance 12: concurrency (D-41) ---

func TestMaintainConcurrent(t *testing.T) {
	e := batteryIndexed(t)
	stop := make(chan struct{})
	var readers, writers sync.WaitGroup
	fixed := []struct {
		ix   string
		key  value.Value
		want [][]value.Value
	}{
		{"idx_users_id", I(1000), [][]value.Value{uZoe}},
		{"idx_users_id", I(2), [][]value.Value{uBen}},
		{"idx_users_age", I(30), [][]value.Value{uAda, uZoe}},
		{"idx_users_age", I(40), [][]value.Value{uCy}},
		{"idx_users_age", I(31), nil},
	}
	for k := 0; k < 4; k++ {
		readers.Add(1)
		go func(k int) {
			defer readers.Done()
			for n := 0; ; n++ {
				if n > 0 {
					select {
					case <-stop:
						return
					default:
					}
				}
				for _, f := range fixed {
					rows, err := e.IndexLookup(f.ix, f.key)
					if msg := sameRows(rows, f.want); err != nil || msg != "" {
						t.Errorf("reader %d: IndexLookup(%s, %s): %v %s", k, f.ix, showRow([]value.Value{f.key}), err, msg)
						return
					}
				}
			}
		}(k)
	}
	for g := 0; g < 2; g++ {
		writers.Add(1)
		go func(g int) {
			defer writers.Done()
			tb := fmt.Sprintf("cw%d", g)
			for i, res := range e.Execute(fmt.Sprintf("CREATE TABLE %[1]s (a INTEGER, b TEXT);"+
				" CREATE INDEX %[1]s_h ON %[1]s(a) USING HASH;"+
				" CREATE INDEX %[1]s_b ON %[1]s(b) USING BTREE;", tb)) {
				if res.Err != nil {
					t.Errorf("writer %d setup %d: %v", g, i, res.Err)
					return
				}
			}
			ixs := []mtIndex{{tb + "_h", 0}, {tb + "_b", 1}}
			var model [][]value.Value
			probes := map[int][]value.Value{}
			do := func(r int, sql string, count int) bool {
				rs := e.Execute(sql)
				if len(rs) != 1 || rs[0].Err != nil || rs[0].Count != count {
					t.Errorf("writer %d round %d: %s: %+v, want Count %d", g, r, sql, rs, count)
					return false
				}
				for _, row := range model {
					for c, v := range row {
						if v.Kind != value.KindNull {
							probes[c] = append(probes[c], v)
						}
					}
				}
				if msg := mtDiff(e, ixs, model, probes); msg != "" {
					t.Errorf("writer %d round %d after %s: %s", g, r, sql, msg)
					return false
				}
				return true
			}
			for r := 0; r < 25; r++ {
				id := int64(g*1000 + r)
				name := fmt.Sprintf("g%dr%d", g, r)
				model = append(model, row(I(id), S(name)), row(I(id), S("common")), row(N, S(name)))
				if !do(r, fmt.Sprintf("INSERT INTO %s VALUES (%d, '%s'), (%d, 'common'), (NULL, '%s');", tb, id, name, id, name), 3) {
					return
				}
				n := mtSet(model, mtEq(1, S(name)), map[int]value.Value{0: I(id + 500)})
				if !do(r, fmt.Sprintf("UPDATE %s SET a = %d WHERE b = '%s';", tb, id+500, name), n) {
					return
				}
				var d int
				model, d = mtDel(model, mtEq(0, I(id)))
				if !do(r, fmt.Sprintf("DELETE FROM %s WHERE a = %d;", tb, id), d) {
					return
				}
			}
		}(g)
	}
	writers.Wait()
	close(stop)
	readers.Wait()
	lookupIs(t, e, "idx_users_id", I(1000), uZoe)
	lookupIs(t, e, "idx_users_age", I(30), uAda, uZoe)
}
