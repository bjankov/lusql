package engine_test

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"strings"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/value"
)

// --- helpers (Step 50) ---
//
// Until Step 51, INSERT, UPDATE and DELETE don't maintain indexes, so no test
// here looks an index up after DML that ran after its CREATE INDEX.

// ciOK runs one CREATE INDEX and requires Tag TagCreateIndex and Err nil.
// one() already requires Columns, Rows and Plan of len 0 and Count 0.
func ciOK(t *testing.T, e *engine.Engine, sql string) {
	t.Helper()
	r := one(t, e, sql)
	if r.Err != nil {
		t.Fatalf("Execute(%.120q): unexpected error %v", sql, r.Err)
	}
	if r.Tag != engine.TagCreateIndex {
		t.Fatalf("Execute(%.120q): Tag = %v, want TagCreateIndex", sql, r.Tag)
	}
}

// ciErr runs one statement and requires tag and an Err of kind E with
// Error() msg (one() checks the empty Result fields).
func ciErr[E error](t *testing.T, e *engine.Engine, sql string, tag engine.Tag, msg string) {
	t.Helper()
	wantErr[E](t, one(t, e, sql), tag, msg)
}

// lookup calls IndexLookup and requires a nil error.
func lookup(t *testing.T, e *engine.Engine, index string, key value.Value) [][]value.Value {
	t.Helper()
	rows, err := e.IndexLookup(index, key)
	if err != nil {
		t.Fatalf("IndexLookup(%q, %s): unexpected error %v", index, showRow([]value.Value{key}), err)
	}
	return rows
}

// lookupIs requires IndexLookup(index, key) to return want as a multiset.
func lookupIs(t *testing.T, e *engine.Engine, index string, key value.Value, want ...[]value.Value) {
	t.Helper()
	got := lookup(t, e, index, key)
	if msg := sameRows(got, want); msg != "" {
		t.Fatalf("IndexLookup(%q, %s): %s", index, showRow([]value.Value{key}), msg)
	}
}

// lookupErr requires IndexLookup to fail with kind E, Error() msg and no rows.
func lookupErr[E error](t *testing.T, e *engine.Engine, index string, key value.Value, msg string) {
	t.Helper()
	rows, err := e.IndexLookup(index, key)
	var target E
	if !errors.As(err, &target) {
		t.Fatalf("IndexLookup(%q, %s): err = %v (%T), want %T", index, showRow([]value.Value{key}), err, err, target)
	}
	if err.Error() != msg {
		t.Fatalf("IndexLookup(%q, %s): Error() = %q, want %q", index, showRow([]value.Value{key}), err.Error(), msg)
	}
	if len(rows) != 0 {
		t.Fatalf("IndexLookup(%q, %s): %d rows with its error, want 0", index, showRow([]value.Value{key}), len(rows))
	}
}

// noIndex requires IndexLookup(name, …) to give the catalog's BindError for
// a missing index; msgName is the (lowercase) name the message carries.
func noIndex(t *testing.T, e *engine.Engine, name, msgName string) {
	t.Helper()
	lookupErr[*dberr.BindError](t, e, name, I(1), fmt.Sprintf("bind error: index %q does not exist", msgName))
}

// sameRows compares got and want as multisets (never sorted, D-45) and
// returns "" when they match, else a description. It is safe in goroutines.
func sameRows(got, want [][]value.Value) string {
	counts := map[string]int{}
	for _, w := range want {
		counts[rowKey(w)]++
	}
	for _, g := range got {
		k := rowKey(g)
		if counts[k] == 0 {
			return fmt.Sprintf("got %d rows %s, want %d rows %s (unexpected %s)",
				len(got), showSome(got), len(want), showSome(want), showRow(g))
		}
		counts[k]--
	}
	for _, n := range counts {
		if n != 0 {
			return fmt.Sprintf("got %d rows %s, want %d rows %s", len(got), showSome(got), len(want), showSome(want))
		}
	}
	return ""
}

func showSome(rows [][]value.Value) string {
	if len(rows) > 8 {
		return showRows(rows[:8]) + "…"
	}
	return showRows(rows)
}

// lit renders v as a SQL literal.
func lit(v value.Value) string {
	switch v.Kind {
	case value.KindNull:
		return "NULL"
	case value.KindInt:
		return fmt.Sprint(v.I)
	case value.KindText:
		return sqlText(v.S)
	case value.KindBool:
		if v.B {
			return "TRUE"
		}
		return "FALSE"
	}
	panic(fmt.Sprintf("test bug: kind %v", v.Kind))
}

// flipLast returns s with its last byte changed.
func flipLast(s string) string {
	b := []byte(s)
	b[len(b)-1] ^= 1
	return string(b)
}

// insertRows inserts rows into table in multi-row INSERTs of at most batch rows.
func insertRows(t *testing.T, e *engine.Engine, table string, rows [][]value.Value, batch int) {
	t.Helper()
	for i := 0; i < len(rows); i += batch {
		end := min(i+batch, len(rows))
		var parts []string
		for _, r := range rows[i:end] {
			vs := make([]string, len(r))
			for j, v := range r {
				vs[j] = lit(v)
			}
			parts = append(parts, "("+strings.Join(vs, ", ")+")")
		}
		insertOK(t, e, "INSERT INTO "+table+" VALUES "+strings.Join(parts, ", ")+";", end-i)
	}
}

// batteryIndexed is the battery fixture (lines 39–44) with lines 153 and 154.
func batteryIndexed(t *testing.T) *engine.Engine {
	t.Helper()
	e := battery(t)
	ciOK(t, e, batteryLine(t, 153))
	ciOK(t, e, batteryLine(t, 154))
	return e
}

// --- acceptance 1: battery lines 153 and 154 ---

func TestCreateIndexBatteryLines153And154(t *testing.T) {
	e := battery(t)
	for _, l := range []int{153, 154} {
		r := one(t, e, batteryLine(t, l))
		if r.Err != nil || r.Tag != engine.TagCreateIndex {
			t.Fatalf("line %d: Tag %v Err %v, want TagCreateIndex and nil", l, r.Tag, r.Err)
		}
		if len(r.Columns) != 0 || len(r.Rows) != 0 || len(r.Plan) != 0 || r.Count != 0 {
			t.Fatalf("line %d: Columns %q Rows %d Plan %q Count %d, want all empty", l, r.Columns, len(r.Rows), r.Plan, r.Count)
		}
	}
	lookupIs(t, e, "idx_users_id", I(1000), uZoe)
	lookupIs(t, e, "idx_users_id", I(1), uAda)
	lookupIs(t, e, "idx_users_id", I(2), uBen)
	lookupIs(t, e, "idx_users_id", I(3), uCy)
	lookupIs(t, e, "IDX_USERS_AGE", I(30), uAda, uZoe)
	lookupIs(t, e, "idx_users_age", I(40), uCy)
	lookupIs(t, e, "idx_users_id", I(999))
	lookupIs(t, e, "idx_users_age", I(31))
	lookupIs(t, e, "idx_users_age", I(29))
	lookupIs(t, e, "Idx_Users_Id", I(1000), uZoe)

	wantRows(t, selectAll(t, e, "users").Rows, usersRows()...)
	rcAll(t, e, batteryCounts())
	wantSchema(t, e, "users", usersCols)
	wantRows(t, selectAll(t, e, "orders").Rows, row(I(1), I(1), I(50)), row(I(2), I(1), I(20)), row(I(3), I(3), I(99)), row(I(4), I(1000), I(5)))
}

func TestCreateIndexBatteryLineResultsInOneScript(t *testing.T) {
	// Both lines in one Execute call, as the battery runs them.
	e := battery(t)
	rs := run(t, e, batteryLines(t, 153, 154))
	if len(rs) != 2 {
		t.Fatalf("got %d results, want 2", len(rs))
	}
	for _, r := range rs {
		wantOK(t, r, engine.TagCreateIndex)
	}
	lookupIs(t, e, "idx_users_id", I(1000), uZoe)
	lookupIs(t, e, "idx_users_age", I(30), uAda, uZoe)
}

// --- acceptance 2: existing rows, NULLs, slot reuse, forwarding, long TEXT ---

// ixGen is row i of the many-rows table t(id INTEGER, s TEXT, f BOOLEAN):
// duplicates in every column, NULLs in every column, TEXT of 0, 300 and 1312
// bytes, and (huge) 100000-byte TEXT.
func ixGen(i int, huge bool) []value.Value {
	id := I(int64(i % 700))
	if i%37 == 0 {
		id = N
	}
	var s value.Value
	switch {
	case i%41 == 0:
		s = N
	case i%97 == 5:
		s = S(pattern(300, i%4))
	case i%89 == 3:
		s = S(pattern(1312, i%3))
	case huge && i%151 == 9:
		s = S(pattern(100000, i%2))
	case i%113 == 7:
		s = S("")
	default:
		s = S(fmt.Sprintf("s%d", i%450))
	}
	var f value.Value
	switch i % 3 {
	case 0:
		f = B(true)
	case 1:
		f = B(false)
	default:
		f = N
	}
	return row(id, s, f)
}

// buildIndexTable creates table(id INTEGER, s TEXT, f BOOLEAN) and fills it
// to exactly 1000 rows over several pages: inserts, a DELETE that frees
// slots, a growing UPDATE that forwards rows (D-16), and INSERTs that reuse
// the freed slots. It returns the test's model of the live rows.
func buildIndexTable(t *testing.T, e *engine.Engine, table string, huge bool) [][]value.Value {
	t.Helper()
	exOK(t, e, "CREATE TABLE "+table+" (id INTEGER, s TEXT, f BOOLEAN);")
	var model [][]value.Value
	for i := 0; i < 1000; i++ {
		model = append(model, ixGen(i, huge))
	}
	insertRows(t, e, table, model, 50)

	inRange := func(v value.Value, lo, hi int64) bool { return v.Kind == value.KindInt && v.I >= lo && v.I < hi }

	// Free slots on several pages.
	var kept [][]value.Value
	for _, r := range model {
		if !inRange(r[0], 100, 160) {
			kept = append(kept, r)
		}
	}
	delCount(t, e, "DELETE FROM "+table+" WHERE id >= 100 AND id < 160;", len(model)-len(kept))
	model = kept
	kept = nil
	for _, r := range model {
		if !(r[0].Kind == value.KindNull && r[2].Kind == value.KindBool && r[2].B) {
			kept = append(kept, r)
		}
	}
	delCount(t, e, "DELETE FROM "+table+" WHERE id IS NULL AND f = TRUE;", len(model)-len(kept))
	model = kept

	// Grow rows on full pages so they are forwarded, and set some NULLs.
	grown := pattern(1000, 7)
	n := 0
	for _, r := range model {
		if inRange(r[0], 300, 330) {
			r[1] = S(grown)
			n++
		}
	}
	updOK(t, e, "UPDATE "+table+" SET s = "+sqlText(grown)+" WHERE id >= 300 AND id < 330;", n)
	n = 0
	for _, r := range model {
		if inRange(r[0], 400, 410) {
			r[2] = N
			n++
		}
	}
	updOK(t, e, "UPDATE "+table+" SET f = NULL WHERE id >= 400 AND id < 410;", n)

	// Refill to 1000 rows, reusing the freed slots.
	var more [][]value.Value
	for k := 0; len(model)+len(more) < 1000; k++ {
		more = append(more, ixGen(1000+k, huge))
	}
	insertRows(t, e, table, more, 40)
	model = append(model, more...)

	rcOK(t, e, table, 1000)
	wantRows(t, selectAll(t, e, table).Rows, model...)
	return model
}

// checkIndex looks up every non-NULL value of column col in model through
// index, then each absent key (which must be absent from the column), then
// NULL. Each lookup must return the model's rows whose value equals the key.
func checkIndex(t *testing.T, e *engine.Engine, index string, col int, model [][]value.Value, absent []value.Value) {
	t.Helper()
	groups := map[string][][]value.Value{}
	var order []value.Value
	for _, r := range model {
		v := r[col]
		if v.Kind == value.KindNull {
			continue
		}
		k := rowKey([]value.Value{v})
		if _, ok := groups[k]; !ok {
			order = append(order, v)
		}
		groups[k] = append(groups[k], r)
	}
	if len(order) < 2 {
		t.Fatalf("test bug: column %d has %d distinct values", col, len(order))
	}
	for _, v := range order {
		lookupIs(t, e, index, v, groups[rowKey([]value.Value{v})]...)
	}
	for _, v := range absent {
		if _, ok := groups[rowKey([]value.Value{v})]; ok {
			t.Fatalf("test bug: absent key %s is present", showRow([]value.Value{v}))
		}
		lookupIs(t, e, index, v)
	}
	lookupIs(t, e, index, N)
}

func absentInts(model [][]value.Value) []value.Value {
	present := map[int64]bool{}
	for _, r := range model {
		if r[0].Kind == value.KindInt {
			present[r[0].I] = true
		}
	}
	var out []value.Value
	for _, c := range []int64{math.MinInt64, -1, 100, 101, 130, 159, 700, 701, 999, 1000, 1999, 2000, 4096,
		-700, 1 << 32, 1<<32 + 1, -(1 << 40), 123456789, math.MaxInt64 - 1, math.MaxInt64} {
		if !present[c] {
			out = append(out, I(c))
		}
	}
	return out
}

func absentTexts(huge bool) []value.Value {
	p300 := pattern(300, 0)
	p1312 := pattern(1312, 0)
	out := []value.Value{
		S("s450"), S("s-1"), S("S1"), S("s1 "), S(" s1"), S("s"), S("x"),
		S(p300[:299]), S(p300 + "a"), S(flipLast(p300)),
		S(p1312[:1311]), S(flipLast(p1312)), S(p1312 + "a"),
		S(flipLast(pattern(1000, 7))), S(pattern(1000, 7)[:999]),
		S(pattern(1313, 0)), S(pattern(100001, 0)),
		S("é"), S("s1\x00"), S("ss1"),
	}
	if huge {
		h := pattern(100000, 0)
		out = append(out, S(flipLast(h)), S(h[:99999]), S(h+"a"))
	}
	return out
}

func TestCreateIndexCoversExistingRows(t *testing.T) {
	e := engine.New()
	model := buildIndexTable(t, e, "t", false)
	for _, c := range []struct {
		col  int
		name string
	}{{0, "id"}, {1, "s"}, {2, "f"}} {
		ciOK(t, e, fmt.Sprintf("CREATE INDEX h_%s ON t(%s) USING HASH;", c.name, c.name))
		ciOK(t, e, fmt.Sprintf("CREATE INDEX b_%s ON t(%s) USING BTREE;", c.name, c.name))
	}
	ints := absentInts(model)
	if len(ints) < 20 {
		t.Fatalf("test bug: only %d absent INTEGER keys", len(ints))
	}
	texts := absentTexts(false)
	if len(texts) < 20 {
		t.Fatalf("test bug: only %d absent TEXT keys", len(texts))
	}
	for _, kind := range []string{"h", "b"} {
		t.Run(kind, func(t *testing.T) {
			checkIndex(t, e, kind+"_id", 0, model, ints)
			checkIndex(t, e, kind+"_s", 1, model, texts)
			checkIndex(t, e, kind+"_f", 2, model, nil)
		})
	}
	rcOK(t, e, "t", 1000)
	wantRows(t, selectAll(t, e, "t").Rows, model...)
}

func TestCreateIndexHashCoversHugeText(t *testing.T) {
	e := engine.New()
	model := buildIndexTable(t, e, "big", true)
	nHuge := 0
	for _, r := range model {
		if r[1].Kind == value.KindText && len(r[1].S) == 100000 {
			nHuge++
		}
	}
	if nHuge < 3 {
		t.Fatalf("test bug: %d rows with 100000-byte values", nHuge)
	}
	ciOK(t, e, "CREATE INDEX big_s ON big(s) USING HASH;")
	checkIndex(t, e, "big_s", 1, model, absentTexts(true))
}

func TestIndexLookupNullKey(t *testing.T) {
	e := batteryIndexed(t)
	for _, ix := range []string{"idx_users_id", "idx_users_age", "IDX_USERS_ID"} {
		rows, err := e.IndexLookup(ix, value.Null())
		if err != nil || len(rows) != 0 {
			t.Fatalf("IndexLookup(%q, NULL) = %s, %v; want no rows and nil", ix, showRows(rows), err)
		}
	}
	// Ben's age is NULL: no index entry and no lookup finds him.
	lookupIs(t, e, "idx_users_age", I(0))
}

// --- acceptance 3: empty table, all-NULL column ---

func TestCreateIndexEmptyTable(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT, c BOOLEAN);")
	for _, c := range []string{"a", "b", "c"} {
		ciOK(t, e, fmt.Sprintf("CREATE INDEX h%s ON t(%s) USING HASH;", c, c))
		ciOK(t, e, fmt.Sprintf("CREATE INDEX b%s ON t(%s) USING BTREE;", c, c))
	}
	for _, p := range []string{"h", "b"} {
		for _, k := range []value.Value{I(0), I(1), I(-1), I(math.MaxInt64), N} {
			lookupIs(t, e, p+"a", k)
		}
		for _, k := range []value.Value{S(""), S("x"), N} {
			lookupIs(t, e, p+"b", k)
		}
		for _, k := range []value.Value{B(true), B(false), N} {
			lookupIs(t, e, p+"c", k)
		}
	}
	rcOK(t, e, "t", 0)
}

func TestCreateIndexOnColumnAddedByAlter(t *testing.T) {
	e := battery(t)
	exOK(t, e, "ALTER TABLE users ADD COLUMN d INTEGER; ALTER TABLE users ADD COLUMN e TEXT; ALTER TABLE users ADD COLUMN g BOOLEAN;")
	for _, c := range []string{"d", "e", "g"} {
		ciOK(t, e, fmt.Sprintf("CREATE INDEX h%s ON users(%s) USING HASH;", c, c))
		ciOK(t, e, fmt.Sprintf("CREATE INDEX b%s ON users(%s) USING BTREE;", c, c))
	}
	for _, p := range []string{"h", "b"} {
		for _, k := range []value.Value{I(0), I(1), I(30), I(1000), N} {
			lookupIs(t, e, p+"d", k)
		}
		for _, k := range []value.Value{S(""), S("Ada"), S("NULL"), N} {
			lookupIs(t, e, p+"e", k)
		}
		for _, k := range []value.Value{B(true), B(false), N} {
			lookupIs(t, e, p+"g", k)
		}
	}
	rcOK(t, e, "users", 4)
}

// --- acceptance 4: missing table or column, bind order ---

func TestCreateIndexBindErrors(t *testing.T) {
	tableErr := `bind error: table "nope" does not exist`
	colErr := `bind error: column "nope" does not exist`
	for _, c := range []struct {
		sql, msg, name string
	}{
		{"CREATE INDEX i ON nope(id) USING HASH;", tableErr, "i"},
		{"CREATE INDEX i ON NOPE(id) USING BTREE;", tableErr, "i"},
		{"CREATE INDEX i ON nope(nope) USING BTREE;", tableErr, "i"},
		{"CREATE INDEX i ON users(nope) USING HASH;", colErr, "i"},
		{"CREATE INDEX i ON users(NOPE) USING HASH;", colErr, "i"},
		{"CREATE INDEX i ON users(nope) USING BTREE;", colErr, "i"},
		{"CREATE INDEX i ON orders(name) USING HASH;", `bind error: column "name" does not exist`, "i"},
		{"CREATE INDEX idx_users_id ON nope(nope) USING HASH;", tableErr, "idx_users_id"},
		{"CREATE INDEX users ON users(nope) USING HASH;", colErr, "users"},
		{"CREATE INDEX cities ON nope(id) USING BTREE;", tableErr, "cities"},
	} {
		t.Run(c.sql, func(t *testing.T) {
			e := battery(t)
			ciOK(t, e, batteryLine(t, 153))
			ciErr[*dberr.BindError](t, e, c.sql, engine.TagCreateIndex, c.msg)
			noIndex(t, e, "i", "i")
			noIndex(t, e, "users", "users")
			noIndex(t, e, "cities", "cities")
			lookupIs(t, e, "idx_users_id", I(1000), uZoe)
			wantNoTable(t, e, "nope")
			wantNoTable(t, e, "i")
			wantSchema(t, e, "users", usersCols)
			rcAll(t, e, batteryCounts())
			// The name stays free, for an index and for a table.
			if c.name == "i" {
				ciOK(t, e, "CREATE INDEX i ON users(age) USING BTREE;")
				lookupIs(t, e, "i", I(30), uAda, uZoe)
				ciErr[*dberr.ExecError](t, e, "CREATE TABLE I (a INTEGER);", engine.TagCreateTable, `exec error: index "i" already exists`)
			}
		})
	}
}

func TestCreateIndexFailedNameFreeForTable(t *testing.T) {
	e := battery(t)
	ciErr[*dberr.BindError](t, e, "CREATE INDEX j ON users(nope) USING HASH;", engine.TagCreateIndex, `bind error: column "nope" does not exist`)
	ciErr[*dberr.BindError](t, e, "CREATE INDEX k ON nope(id) USING BTREE;", engine.TagCreateIndex, `bind error: table "nope" does not exist`)
	wantOK(t, one(t, e, "CREATE TABLE j (a INTEGER);"), engine.TagCreateTable)
	wantOK(t, one(t, e, "CREATE TABLE K (a INTEGER);"), engine.TagCreateTable)
	noIndex(t, e, "j", "j")
	noIndex(t, e, "K", "k")
}

// --- acceptance 5: taken names ---

func TestCreateIndexNameTakenByIndex(t *testing.T) {
	for _, sql := range []string{
		"CREATE INDEX idx_users_id ON users(id) USING HASH;",
		"CREATE INDEX IDX_USERS_ID ON users(id) USING BTREE;",
		"CREATE INDEX idx_users_id ON users(age) USING HASH;",
		"CREATE INDEX Idx_Users_Id ON orders(user_id) USING HASH;",
		"CREATE INDEX idx_users_id ON orders(user_id) USING BTREE;",
		"CREATE INDEX idx_users_id ON cities(name) USING HASH;",
	} {
		t.Run(sql, func(t *testing.T) {
			e := batteryIndexed(t)
			ciErr[*dberr.ExecError](t, e, sql, engine.TagCreateIndex, `exec error: index "idx_users_id" already exists`)
			lookupIs(t, e, "idx_users_id", I(1000), uZoe)
			lookupIs(t, e, "idx_users_id", I(1), uAda)
			lookupIs(t, e, "idx_users_id", I(30))
			lookupIs(t, e, "idx_users_age", I(30), uAda, uZoe)
			lookupErr[*dberr.TypeError](t, e, "idx_users_id", S("Zoe"), `type error: cannot compare INTEGER with TEXT`)
			wantNoTable(t, e, "idx_users_id")
			rcAll(t, e, batteryCounts())
		})
	}
}

func TestCreateIndexNameTakenByTable(t *testing.T) {
	for _, sql := range []string{
		"CREATE INDEX cities ON users(id) USING HASH;",
		"CREATE INDEX CITIES ON users(age) USING BTREE;",
		"CREATE INDEX cities ON cities(id) USING HASH;",
	} {
		t.Run(sql, func(t *testing.T) {
			e := batteryIndexed(t)
			ciErr[*dberr.ExecError](t, e, sql, engine.TagCreateIndex, `exec error: table "cities" already exists`)
			noIndex(t, e, "cities", "cities")
			wantSchema(t, e, "cities", cols("id", value.KindInt, "name", value.KindText))
			wantRows(t, selectAll(t, e, "cities").Rows, row(I(10), S("Zagreb")), row(I(20), S("Split")), row(I(30), S("Rijeka")))
			lookupIs(t, e, "idx_users_id", I(1000), uZoe)
			rcAll(t, e, batteryCounts())
		})
	}
}

func TestCreateTableNameTakenByIndex(t *testing.T) {
	e := batteryIndexed(t)
	for _, sql := range []string{
		"CREATE TABLE IDX_users_age (a INTEGER);",
		"CREATE TABLE idx_users_age (a INTEGER, a TEXT);",
		"CREATE TABLE idx_users_id (id INTEGER);",
	} {
		r := one(t, e, sql)
		name := "idx_users_age"
		if strings.Contains(sql, "idx_users_id") {
			name = "idx_users_id"
		}
		wantErr[*dberr.ExecError](t, r, engine.TagCreateTable, fmt.Sprintf("exec error: index %q already exists", name))
	}
	wantNoTable(t, e, "idx_users_age")
	wantNoTable(t, e, "idx_users_id")
	rcMissing(t, e, "idx_users_age", "idx_users_age")
	ciErr[*dberr.TypeError](t, e, "CREATE TABLE idx_users_age (a FOO);", engine.TagCreateTable, `type error: unknown type "foo"`)
	wantNoTable(t, e, "idx_users_age")
	lookupIs(t, e, "idx_users_age", I(30), uAda, uZoe)
	lookupIs(t, e, "idx_users_id", I(3), uCy)
}

// --- acceptance 6: an index name used as a table ---

func TestIndexNameIsNotATable(t *testing.T) {
	e := batteryIndexed(t)
	msg := `bind error: table "idx_users_id" does not exist`
	for _, c := range []struct {
		sql string
		tag engine.Tag
	}{
		{"DROP TABLE idx_users_id;", engine.TagDropTable},
		{"DROP TABLE IDX_USERS_ID;", engine.TagDropTable},
		{"ALTER TABLE idx_users_id ADD COLUMN x INTEGER;", engine.TagAlterTable},
		{"SELECT * FROM idx_users_id;", engine.TagSelect},
		{"SELECT id FROM idx_users_id WHERE id = 1000;", engine.TagSelect},
		{".plan SELECT * FROM idx_users_id WHERE id = 1000;", engine.TagPlan},
	} {
		ciErr[*dberr.BindError](t, e, c.sql, c.tag, msg)
	}
	wantOK(t, one(t, e, "DROP TABLE IF EXISTS idx_users_id;"), engine.TagDropTable)
	wantOK(t, one(t, e, "DROP TABLE IF EXISTS Idx_Users_Age;"), engine.TagDropTable)
	lookupIs(t, e, "idx_users_id", I(1000), uZoe)
	lookupIs(t, e, "idx_users_age", I(30), uAda, uZoe)
	wantSchema(t, e, "users", usersCols)

	_, err := e.Table("idx_users_id")
	var be *dberr.BindError
	if !errors.As(err, &be) || err.Error() != msg {
		t.Fatalf("Table(\"idx_users_id\"): err = %v (%T), want BindError %q", err, err, msg)
	}
	rcMissing(t, e, "idx_users_id", "idx_users_id")

	// DML last: no lookup follows it (Step 51 maintains indexes).
	for _, c := range []struct {
		sql string
		tag engine.Tag
	}{
		{"INSERT INTO idx_users_id VALUES (5, 'Eve', 20, NULL);", engine.TagInsert},
		{"UPDATE idx_users_id SET id = 1;", engine.TagUpdate},
		{"DELETE FROM idx_users_id;", engine.TagDelete},
		{"DELETE FROM idx_users_id WHERE id = 1;", engine.TagDelete},
	} {
		ciErr[*dberr.BindError](t, e, c.sql, c.tag, msg)
	}
	rcAll(t, e, batteryCounts())
	wantRows(t, selectAll(t, e, "users").Rows, usersRows()...)
}

// --- acceptance 7: several indexes on one column ---

func TestSeveralIndexesOnOneColumn(t *testing.T) {
	e := battery(t)
	rs := run(t, e, "CREATE INDEX h1 ON users(id) USING HASH; CREATE INDEX h2 ON users(id) USING HASH; CREATE INDEX b1 ON users(id) USING BTREE;")
	if len(rs) != 3 {
		t.Fatalf("got %d results, want 3", len(rs))
	}
	for _, r := range rs {
		wantOK(t, r, engine.TagCreateIndex)
	}
	ciOK(t, e, "CREATE INDEX b2 ON users(id) USING BTREE;")
	for _, ix := range []string{"h1", "h2", "b1", "b2", "H1", "B1"} {
		lookupIs(t, e, ix, I(1), uAda)
		lookupIs(t, e, ix, I(2), uBen)
		lookupIs(t, e, ix, I(3), uCy)
		lookupIs(t, e, ix, I(1000), uZoe)
		lookupIs(t, e, ix, I(4))
		lookupIs(t, e, ix, I(0))
	}
}

// --- acceptance 8: DROP TABLE drops the table's indexes ---

func TestDropTableDropsItsIndexes(t *testing.T) {
	for _, drop := range []string{"DROP TABLE users;", "DROP TABLE IF EXISTS USERS;"} {
		t.Run(drop, func(t *testing.T) {
			e := batteryIndexed(t)
			ciOK(t, e, "CREATE INDEX idx_orders_user ON orders(user_id) USING HASH;")
			ciOK(t, e, "CREATE INDEX b_orders_total ON orders(total) USING BTREE;")
			wantOK(t, one(t, e, drop), engine.TagDropTable)
			noIndex(t, e, "idx_users_id", "idx_users_id")
			noIndex(t, e, "IDX_USERS_AGE", "idx_users_age")
			// Other tables' indexes are unchanged.
			lookupIs(t, e, "idx_orders_user", I(1), row(I(1), I(1), I(50)), row(I(2), I(1), I(20)))
			lookupIs(t, e, "idx_orders_user", I(1000), row(I(4), I(1000), I(5)))
			lookupIs(t, e, "b_orders_total", I(99), row(I(3), I(3), I(99)))
			// The names are free for CREATE INDEX on another table and for CREATE TABLE.
			ciOK(t, e, "CREATE INDEX idx_users_age ON orders(total) USING BTREE;")
			lookupIs(t, e, "idx_users_age", I(20), row(I(2), I(1), I(20)))
			lookupIs(t, e, "idx_users_age", I(30))
			wantOK(t, one(t, e, "CREATE TABLE idx_users_id (a INTEGER);"), engine.TagCreateTable)
			noIndex(t, e, "idx_users_id", "idx_users_id")
			lookupIs(t, e, "idx_orders_user", I(3), row(I(3), I(3), I(99)))
		})
	}
}

// TestDropTableFreesIndexFiles repeats creating a table with several large
// B+ tree indexes and dropping it. The step says DROP TABLE drops the
// table's indexes with their pool files, so live memory must stay flat
// across rounds; leaking any index's pages grows it by megabytes per round.
// (Not parallel: no other test runs while a sequential top-level test does.)
func TestDropTableFreesIndexFiles(t *testing.T) {
	const (
		rowsPerTable = 400
		indexes      = 6
		rounds       = 10
		warmup       = 2
		slack        = 8 << 20 // bytes; a leak here is over 30 MiB
	)
	rows := make([][]value.Value, rowsPerTable)
	for i := range rows {
		rows[i] = row(I(int64(i)), S(fmt.Sprintf("%05d", i)+strings.Repeat("k", 1295)))
	}
	e := engine.New()
	live := func() uint64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	var base uint64
	for r := 0; r < rounds; r++ {
		exOK(t, e, "CREATE TABLE big (id INTEGER, s TEXT);")
		insertRows(t, e, "big", rows, 50)
		for k := 0; k < indexes; k++ {
			ciOK(t, e, fmt.Sprintf("CREATE INDEX big_s%d ON big(s) USING BTREE;", k))
		}
		lookupIs(t, e, "big_s5", rows[7][1], rows[7])
		wantOK(t, one(t, e, "DROP TABLE big;"), engine.TagDropTable)
		for k := 0; k < indexes; k++ {
			noIndex(t, e, fmt.Sprintf("big_s%d", k), fmt.Sprintf("big_s%d", k))
		}
		if r == warmup-1 {
			base = live()
		}
	}
	got := live()
	runtime.KeepAlive(e) // the engine, and any leaked file, must be live when measured
	if got > base+slack {
		t.Fatalf("live heap grew by %d bytes over %d create/index/drop rounds, want at most %d: dropped indexes' pool files were not freed",
			got-base, rounds-warmup, slack)
	}
}

func TestDroppedTableRecreatedHasNoIndexes(t *testing.T) {
	e := batteryIndexed(t)
	ciOK(t, e, "CREATE INDEX idx_orders_user ON orders(user_id) USING BTREE;")
	wantOK(t, one(t, e, "DROP TABLE users;"), engine.TagDropTable)
	exOK(t, e, batteryLine(t, 39))
	noIndex(t, e, "idx_users_id", "idx_users_id")
	noIndex(t, e, "idx_users_age", "idx_users_age")
	insertOK(t, e, "INSERT INTO users VALUES (1, 'Al', 50, 10), (7, 'Bo', 30, NULL), (7, 'Ci', NULL, 20);", 3)
	noIndex(t, e, "idx_users_id", "idx_users_id")
	noIndex(t, e, "idx_users_age", "idx_users_age")
	// A CREATE INDEX under an old name indexes the new table's rows only.
	ciOK(t, e, "CREATE INDEX idx_users_id ON users(id) USING HASH;")
	ciOK(t, e, "CREATE INDEX idx_users_age ON users(age) USING BTREE;")
	lookupIs(t, e, "idx_users_id", I(1000))
	lookupIs(t, e, "idx_users_id", I(1), row(I(1), S("Al"), I(50), I(10)))
	lookupIs(t, e, "idx_users_id", I(7), row(I(7), S("Bo"), I(30), N), row(I(7), S("Ci"), N, I(20)))
	lookupIs(t, e, "idx_users_age", I(30), row(I(7), S("Bo"), I(30), N))
	lookupIs(t, e, "idx_users_age", I(40))
	lookupIs(t, e, "idx_orders_user", I(1), row(I(1), I(1), I(50)), row(I(2), I(1), I(20)))
}

// --- acceptance 9: ALTER on an indexed table ---

func TestAlterKeepsIndexesWorking(t *testing.T) {
	e := batteryIndexed(t)
	wantOK(t, one(t, e, "ALTER TABLE users ADD COLUMN email TEXT;"), engine.TagAlterTable)
	ext := func(r []value.Value, extra ...value.Value) []value.Value {
		return append(append([]value.Value{}, r...), extra...)
	}
	lookupIs(t, e, "idx_users_id", I(1000), ext(uZoe, N))
	lookupIs(t, e, "idx_users_age", I(30), ext(uAda, N), ext(uZoe, N))
	wantOK(t, one(t, e, "ALTER TABLE USERS ADD COLUMN ok BOOLEAN;"), engine.TagAlterTable)
	lookupIs(t, e, "idx_users_id", I(1), ext(uAda, N, N))
	lookupIs(t, e, "idx_users_id", I(1000), ext(uZoe, N, N))
	lookupIs(t, e, "idx_users_age", I(40), ext(uCy, N, N))
	lookupIs(t, e, "idx_users_age", I(30), ext(uAda, N, N), ext(uZoe, N, N))
	lookupIs(t, e, "idx_users_age", I(31))
	// A new index after the ALTER covers the old columns too.
	ciOK(t, e, "CREATE INDEX h_name ON users(name) USING HASH;")
	lookupIs(t, e, "h_name", S("Ben"), ext(uBen, N, N))
}

// --- acceptance 10: B+ tree key size ---

const sizeErr = `exec error: index row size %d exceeds maximum 1312 for index "ib"`

func keySizeTable(t *testing.T, big string) *engine.Engine {
	t.Helper()
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 'a'), (2, 'bb'), (3, NULL), (4, "+sqlText(big)+"), (5, 'a');", 5)
	return e
}

func TestCreateIndexBTreeKeyTooLarge(t *testing.T) {
	for _, c := range []struct {
		name string
		big  string
		size int
	}{
		{"1313", pattern(1313, 1), 1313},
		{"100000", pattern(100000, 2), 100000},
		{"1314 bytes in 657 runes", strings.Repeat("é", 657), 1314},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := keySizeTable(t, c.big)
			ciErr[*dberr.ExecError](t, e, "CREATE INDEX ib ON t(s) USING BTREE;", engine.TagCreateIndex, fmt.Sprintf(sizeErr, c.size))
			ciErr[*dberr.ExecError](t, e, "CREATE INDEX IB ON T(S) USING BTREE;", engine.TagCreateIndex, fmt.Sprintf(sizeErr, c.size))
			noIndex(t, e, "ib", "ib")
			wantNoTable(t, e, "ib")
			rcOK(t, e, "t", 5)
			// The limit applies to the indexed column only.
			ciOK(t, e, "CREATE INDEX ic ON t(id) USING BTREE;")
			lookupIs(t, e, "ic", I(4), row(I(4), S(c.big)))
			// A hash index has no limit.
			ciOK(t, e, "CREATE INDEX ih ON t(s) USING HASH;")
			lookupIs(t, e, "ih", S(c.big), row(I(4), S(c.big)))
			lookupIs(t, e, "ih", S(flipLast(c.big)))
			lookupIs(t, e, "ih", S(c.big[:len(c.big)-1]))
			lookupIs(t, e, "ih", S("a"), row(I(1), S("a")), row(I(5), S("a")))
			// The name comes first.
			ciErr[*dberr.ExecError](t, e, "CREATE INDEX ih ON t(s) USING BTREE;", engine.TagCreateIndex, `exec error: index "ih" already exists`)
			ciErr[*dberr.ExecError](t, e, "CREATE INDEX t ON t(s) USING BTREE;", engine.TagCreateIndex, `exec error: table "t" already exists`)
			lookupIs(t, e, "ih", S(c.big), row(I(4), S(c.big)))
			// The column comes before the size.
			ciErr[*dberr.BindError](t, e, "CREATE INDEX ib ON t(nope) USING BTREE;", engine.TagCreateIndex, `bind error: column "nope" does not exist`)
			noIndex(t, e, "ib", "ib")

			// After the oversized row is deleted the same statement succeeds.
			// (No lookup on ic or ih follows this DELETE.)
			delCount(t, e, "DELETE FROM t WHERE id = 4;", 1)
			ciOK(t, e, "CREATE INDEX ib ON t(s) USING BTREE;")
			lookupIs(t, e, "ib", S("a"), row(I(1), S("a")), row(I(5), S("a")))
			lookupIs(t, e, "ib", S("bb"), row(I(2), S("bb")))
			lookupIs(t, e, "ib", S(c.big))
			lookupIs(t, e, "ib", N)
		})
	}
}

func TestCreateIndexBTreeKeySizeLimitIncluded(t *testing.T) {
	for _, c := range []struct {
		name string
		big  string
	}{
		{"1312", pattern(1312, 3)},
		{"1312 bytes in 656 runes", strings.Repeat("é", 656)},
		{"1311", pattern(1311, 4)},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := keySizeTable(t, c.big)
			ciOK(t, e, "CREATE INDEX ib ON t(s) USING BTREE;")
			lookupIs(t, e, "ib", S(c.big), row(I(4), S(c.big)))
			lookupIs(t, e, "ib", S(flipLast(c.big)))
			lookupIs(t, e, "ib", S(c.big[:len(c.big)-1]))
			lookupIs(t, e, "ib", S(c.big+"a"))
			lookupIs(t, e, "ib", S("a"), row(I(1), S("a")), row(I(5), S("a")))
		})
	}
}

func TestCreateIndexBTreeTooLargeAmongMany(t *testing.T) {
	// One oversized value after many short ones, on later pages: still nothing is created.
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT);")
	var rows [][]value.Value
	for i := 0; i < 600; i++ {
		rows = append(rows, row(I(int64(i)), S(pattern(1312, i))))
	}
	insertRows(t, e, "t", rows, 20)
	insertOK(t, e, "INSERT INTO t VALUES (600, "+sqlText(pattern(1313, 9))+");", 1)
	ciErr[*dberr.ExecError](t, e, "CREATE INDEX ib ON t(s) USING BTREE;", engine.TagCreateIndex, fmt.Sprintf(sizeErr, 1313))
	noIndex(t, e, "ib", "ib")
	wantOK(t, one(t, e, "CREATE TABLE ib (a INTEGER);"), engine.TagCreateTable)
	noIndex(t, e, "ib", "ib")
	rcOK(t, e, "t", 601)
}

// --- acceptance 11: IndexLookup errors ---

func TestIndexLookupKindMismatch(t *testing.T) {
	e := batteryIndexed(t)
	ciOK(t, e, "CREATE INDEX h_name ON users(name) USING HASH;")
	ciOK(t, e, "CREATE INDEX b_name ON users(name) USING BTREE;")
	exOK(t, e, "CREATE TABLE fl (f BOOLEAN); INSERT INTO fl VALUES (TRUE), (FALSE), (NULL);")
	ciOK(t, e, "CREATE INDEX h_f ON fl(f) USING HASH;")
	ciOK(t, e, "CREATE INDEX b_f ON fl(f) USING BTREE;")
	for _, c := range []struct {
		index string
		key   value.Value
		msg   string
	}{
		{"idx_users_id", S("1000"), "type error: cannot compare INTEGER with TEXT"},
		{"idx_users_id", B(true), "type error: cannot compare INTEGER with BOOLEAN"},
		{"IDX_USERS_AGE", S("30"), "type error: cannot compare INTEGER with TEXT"},
		{"idx_users_age", B(false), "type error: cannot compare INTEGER with BOOLEAN"},
		{"h_name", I(1), "type error: cannot compare TEXT with INTEGER"},
		{"b_name", B(true), "type error: cannot compare TEXT with BOOLEAN"},
		{"h_f", I(1), "type error: cannot compare BOOLEAN with INTEGER"},
		{"b_f", S("TRUE"), "type error: cannot compare BOOLEAN with TEXT"},
	} {
		lookupErr[*dberr.TypeError](t, e, c.index, c.key, c.msg)
	}
	lookupIs(t, e, "h_name", S("Ada"), uAda)
	lookupIs(t, e, "b_name", S("Zoe"), uZoe)
	lookupIs(t, e, "h_f", B(true), row(B(true)))
	lookupIs(t, e, "b_f", B(false), row(B(false)))
}

func TestIndexLookupUnknownIndex(t *testing.T) {
	e := batteryIndexed(t)
	msg := `bind error: index "nope" does not exist`
	for _, name := range []string{"nope", "NOPE", "Nope"} {
		for _, k := range []value.Value{I(1), S("x"), B(true), N} {
			lookupErr[*dberr.BindError](t, e, name, k, msg)
		}
	}
	// A table's name is not an index.
	noIndex(t, e, "users", "users")
	lookupErr[*dberr.BindError](t, e, "USERS", N, `bind error: index "users" does not exist`)
	lookupErr[*dberr.BindError](t, engine.New(), "nope", I(1), msg)
}

// --- acceptance 12: concurrency (D-41) ---

func TestIndexLookupConcurrent(t *testing.T) {
	e := batteryIndexed(t)
	stop := make(chan struct{})
	var readers, writers sync.WaitGroup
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
				rows, err := e.IndexLookup("idx_users_id", I(1000))
				if msg := sameRows(rows, [][]value.Value{uZoe}); err != nil || msg != "" {
					t.Errorf("reader %d: IndexLookup(idx_users_id, 1000): %v %s", k, err, msg)
					return
				}
				rows, err = e.IndexLookup("IDX_USERS_AGE", I(30))
				if msg := sameRows(rows, [][]value.Value{uAda, uZoe}); err != nil || msg != "" {
					t.Errorf("reader %d: IndexLookup(idx_users_age, 30): %v %s", k, err, msg)
					return
				}
				rs := e.Execute("SELECT * FROM users;")
				if len(rs) != 1 || rs[0].Err != nil {
					t.Errorf("reader %d: SELECT: %+v", k, rs)
					return
				}
				if msg := sameRows(rs[0].Rows, usersRows()); msg != "" {
					t.Errorf("reader %d: SELECT: %s", k, msg)
					return
				}
			}
		}(k)
	}
	for g := 0; g < 2; g++ {
		writers.Add(1)
		go func(g int) {
			defer writers.Done()
			tb := fmt.Sprintf("w%d", g)
			for r := 0; r < 25; r++ {
				id := int64(g*1000 + r)
				name := fmt.Sprintf("g%dr%d", g, r)
				sql := fmt.Sprintf("CREATE TABLE %[1]s (a INTEGER, b TEXT);"+
					" INSERT INTO %[1]s VALUES (%[2]d, '%[3]s'), (%[2]d, 'other'), (NULL, '%[3]s'), (%[4]d, NULL);"+
					" CREATE INDEX %[1]s_h ON %[1]s(a) USING HASH;"+
					" CREATE INDEX %[1]s_b ON %[1]s(b) USING BTREE;", tb, id, name, id+1)
				for i, res := range e.Execute(sql) {
					if res.Err != nil {
						t.Errorf("writer %d round %d result %d: %v", g, r, i, res.Err)
						return
					}
				}
				rows, err := e.IndexLookup(tb+"_h", I(id))
				if msg := sameRows(rows, [][]value.Value{row(I(id), S(name)), row(I(id), S("other"))}); err != nil || msg != "" {
					t.Errorf("writer %d round %d: hash lookup: %v %s", g, r, err, msg)
					return
				}
				rows, err = e.IndexLookup(strings.ToUpper(tb)+"_B", S(name))
				if msg := sameRows(rows, [][]value.Value{row(I(id), S(name)), row(N, S(name))}); err != nil || msg != "" {
					t.Errorf("writer %d round %d: btree lookup: %v %s", g, r, err, msg)
					return
				}
				if res := e.Execute("DROP TABLE " + tb + ";"); len(res) != 1 || res[0].Err != nil {
					t.Errorf("writer %d round %d: DROP: %+v", g, r, res)
					return
				}
				if _, err := e.IndexLookup(tb+"_h", I(id)); err == nil {
					t.Errorf("writer %d round %d: lookup after DROP succeeded", g, r)
					return
				}
			}
		}(g)
	}
	writers.Wait()
	close(stop)
	readers.Wait()
	lookupIs(t, e, "idx_users_id", I(1000), uZoe)
	noIndex(t, e, "w0_h", "w0_h")
	noIndex(t, e, "w1_b", "w1_b")
}
