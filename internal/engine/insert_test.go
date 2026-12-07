package engine_test

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// --- helpers (Step 31) ---

// ex executes sql, which must give exactly one Result. A non-nil Err must be
// exactly one dberr kind whose Error() starts with its prefix (Phase 4
// conventions), and Count must equal len(Rows).
func ex(t *testing.T, e *engine.Engine, sql string) engine.Result {
	t.Helper()
	rs := e.Execute(sql)
	if len(rs) != 1 {
		t.Fatalf("Execute(%.80q) gave %d results, want 1", sql, len(rs))
	}
	r := rs[0]
	checkErrShape(t, r)
	return r
}

func checkErrShape(t *testing.T, r engine.Result) {
	t.Helper()
	if r.Err == nil {
		return
	}
	kinds := errKinds(r.Err)
	if len(kinds) != 1 {
		t.Fatalf("Err %v (%T) matches kinds %v, want exactly one", r.Err, r.Err, kinds)
	}
	if !strings.HasPrefix(r.Err.Error(), kindPrefix[kinds[0]]) {
		t.Fatalf("Err.Error() = %q, want prefix %q", r.Err.Error(), kindPrefix[kinds[0]])
	}
}

// exOK executes each statement of sql and requires every Result to have Err nil.
func exOK(t *testing.T, e *engine.Engine, sql string) []engine.Result {
	t.Helper()
	rs := e.Execute(sql)
	if len(rs) == 0 {
		t.Fatalf("Execute(%.80q) gave no results", sql)
	}
	for i, r := range rs {
		if r.Err != nil {
			t.Fatalf("Execute(%.80q) result %d: unexpected error %v", sql, i, r.Err)
		}
	}
	return rs
}

// insertOK runs one INSERT and requires Tag TagInsert, Err nil and Count n.
func insertOK(t *testing.T, e *engine.Engine, sql string, n int) {
	t.Helper()
	r := ex(t, e, sql)
	if r.Err != nil {
		t.Fatalf("Execute(%.80q): unexpected error %v", sql, r.Err)
	}
	if r.Tag != engine.TagInsert {
		t.Fatalf("Execute(%.80q): Tag = %v, want TagInsert", sql, r.Tag)
	}
	if r.Count != n {
		t.Fatalf("Execute(%.80q): Count = %d, want %d", sql, r.Count, n)
	}
}

// selectAll runs `SELECT * FROM <table>;` and requires Tag TagSelect, Err nil
// and Count == len(Rows).
func selectAll(t *testing.T, e *engine.Engine, table string) engine.Result {
	t.Helper()
	r := ex(t, e, "SELECT * FROM "+table+";")
	if r.Err != nil {
		t.Fatalf("SELECT * FROM %s: unexpected error %v", table, r.Err)
	}
	if r.Tag != engine.TagSelect {
		t.Fatalf("SELECT * FROM %s: Tag = %v, want TagSelect", table, r.Tag)
	}
	if r.Count != len(r.Rows) {
		t.Fatalf("SELECT * FROM %s: Count = %d, len(Rows) = %d", table, r.Count, len(r.Rows))
	}
	return r
}

func wantColumns(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("Columns = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Columns = %q, want %q", got, want)
		}
	}
}

// rowKey is an exact, collision-free key for a row (used only for counting).
func rowKey(row []value.Value) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d:", len(row))
	for _, v := range row {
		fmt.Fprintf(&b, "%d/%d/%t/%d/%s|", v.Kind, v.I, v.B, len(v.S), v.S)
	}
	return b.String()
}

func showRow(row []value.Value) string {
	parts := make([]string, len(row))
	for i, v := range row {
		switch v.Kind {
		case value.KindNull:
			parts[i] = "NULL"
		case value.KindInt:
			parts[i] = fmt.Sprint(v.I)
		case value.KindBool:
			parts[i] = fmt.Sprint(v.B)
		case value.KindText:
			s := v.S
			if len(s) > 40 {
				s = fmt.Sprintf("%s…(%d bytes)", s[:40], len(v.S))
			}
			parts[i] = fmt.Sprintf("%q", s)
		default:
			parts[i] = fmt.Sprintf("%+v", v)
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// wantRows compares got and want as multisets: the same rows with the same
// number of occurrences, counted, never sorted (D-45).
func wantRows(t *testing.T, got [][]value.Value, want ...[]value.Value) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d", len(got), len(want))
	}
	counts := map[string]int{}
	for _, w := range want {
		counts[rowKey(w)]++
	}
	for _, g := range got {
		k := rowKey(g)
		if counts[k] == 0 {
			t.Fatalf("unexpected row %s", showRow(g))
		}
		counts[k]--
	}
	for _, w := range want {
		if counts[rowKey(w)] != 0 {
			t.Fatalf("missing row %s", showRow(w))
		}
	}
}

func row(vs ...value.Value) []value.Value { return vs }

var (
	I = func(i int64) value.Value { return value.Int(i) }
	S = value.Text
	B = value.Bool
	N = value.Null()
)

// sqlText quotes s as a SQL string literal, doubling every quote.
func sqlText(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// pattern returns n bytes that differ from position to position, so a
// truncated, shifted or repeated chunk compares unequal.
func pattern(n int, seed int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + (i*7+i/26+seed)%26)
	}
	return string(b)
}

func usersBattery(t *testing.T) *engine.Engine {
	t.Helper()
	e := engine.New()
	exOK(t, e, batteryLine(t, 39))
	return e
}

// --- acceptance 1: battery lines 39 and 42 ---

func TestInsertBatteryLine42(t *testing.T) {
	e := usersBattery(t)
	insertOK(t, e, batteryLine(t, 42), 4)
	r := selectAll(t, e, "users")
	wantColumns(t, r.Columns, "id", "name", "age", "city_id")
	if r.Count != 4 {
		t.Fatalf("Count = %d, want 4", r.Count)
	}
	wantRows(t, r.Rows,
		row(I(1), S("Ada"), I(30), I(10)),
		row(I(2), S("Ben"), N, I(10)),
		row(I(3), S("Cy"), I(40), I(20)),
		row(I(1000), S("Zoe"), I(30), N),
	)
	for _, rw := range r.Rows {
		if rw[1] == S("Ben") && rw[2] != value.Null() {
			t.Errorf("Ben's age = %+v, want value.Null()", rw[2])
		}
		if rw[1] == S("Zoe") && rw[3] != value.Null() {
			t.Errorf("Zoe's city_id = %+v, want value.Null()", rw[3])
		}
	}
}

func TestInsertTablesAreSeparate(t *testing.T) {
	e := engine.New()
	exOK(t, e, batteryLine(t, 39)+"\n"+batteryLine(t, 40)+"\n"+batteryLine(t, 41))
	insertOK(t, e, batteryLine(t, 42), 4)
	insertOK(t, e, batteryLine(t, 43), 3)
	insertOK(t, e, batteryLine(t, 44), 4)
	r := selectAll(t, e, "cities")
	wantColumns(t, r.Columns, "id", "name")
	wantRows(t, r.Rows, row(I(10), S("Zagreb")), row(I(20), S("Split")), row(I(30), S("Rijeka")))
	r = selectAll(t, e, "orders")
	wantColumns(t, r.Columns, "id", "user_id", "total")
	wantRows(t, r.Rows, row(I(1), I(1), I(50)), row(I(2), I(1), I(20)), row(I(3), I(3), I(99)), row(I(4), I(1000), I(5)))
	if r := selectAll(t, e, "users"); r.Count != 4 {
		t.Fatalf("users Count = %d, want 4", r.Count)
	}
}

func TestInsertAccumulatesAcrossStatements(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 'x');", 1)
	insertOK(t, e, "insert into T values (2, 'y'), (1, 'x');", 2)
	r := selectAll(t, e, "t")
	wantRows(t, r.Rows, row(I(1), S("x")), row(I(2), S("y")), row(I(1), S("x")))
	if r := selectAll(t, e, "T"); r.Count != 3 {
		t.Fatalf("SELECT * FROM T: Count = %d, want 3", r.Count)
	}
}

// --- acceptance 2: empty tables ---

func TestSelectEmptyNewTable(t *testing.T) {
	e := usersBattery(t)
	r := selectAll(t, e, "users")
	wantColumns(t, r.Columns, "id", "name", "age", "city_id")
	if len(r.Rows) != 0 || r.Count != 0 {
		t.Fatalf("Rows = %v, Count = %d, want none", r.Rows, r.Count)
	}
}

func TestSelectEmptyAfterOnlyInsertFailed(t *testing.T) {
	for _, ins := range []string{
		"INSERT INTO t VALUES (1, 'a', true), ('x', 'b', false);", // type error in row 2
		"INSERT INTO t VALUES (1, 'a', true), (2, 'b');",          // count error in row 2
		"INSERT INTO t (a, z) VALUES (1, 2);",                     // unknown column
	} {
		t.Run(ins, func(t *testing.T) {
			e := engine.New()
			exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT, c BOOLEAN);")
			if r := ex(t, e, ins); r.Err == nil {
				t.Fatalf("INSERT succeeded, want an error")
			}
			r := selectAll(t, e, "t")
			wantColumns(t, r.Columns, "a", "b", "c")
			if len(r.Rows) != 0 || r.Count != 0 {
				t.Fatalf("Rows = %v, Count = %d, want none", r.Rows, r.Count)
			}
		})
	}
}

// --- acceptance 3: value round trip ---

// roundTrip inserts one row of literal SQL into a fresh table and requires
// SELECT * to give exactly want.
func roundTrip(t *testing.T, ddl, literals string, want []value.Value) {
	t.Helper()
	e := engine.New()
	exOK(t, e, ddl)
	insertOK(t, e, "INSERT INTO t VALUES ("+literals+");", 1)
	r := selectAll(t, e, "t")
	if len(r.Rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(r.Rows))
	}
	got := r.Rows[0]
	if len(got) != len(want) {
		t.Fatalf("row = %s, want %s", showRow(got), showRow(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("column %d = %s, want %s", i, showRow(got[i:i+1]), showRow(want[i:i+1]))
		}
	}
}

func TestInsertIntegerValues(t *testing.T) {
	for _, c := range []struct {
		lit  string
		want value.Value
	}{
		{"-9223372036854775808", value.Int(math.MinInt64)},
		{"9223372036854775807", value.Int(math.MaxInt64)},
		{"0", value.Int(0)},
		{"-1", value.Int(-1)},
		{"NULL", value.Null()},
	} {
		t.Run(c.lit, func(t *testing.T) {
			roundTrip(t, "CREATE TABLE t (x INTEGER);", c.lit, row(c.want))
		})
	}
}

func TestInsertBooleanValues(t *testing.T) {
	for _, c := range []struct {
		lit  string
		want value.Value
	}{
		{"true", value.Bool(true)},
		{"FALSE", value.Bool(false)},
		{"NULL", value.Null()},
	} {
		t.Run(c.lit, func(t *testing.T) {
			roundTrip(t, "CREATE TABLE t (x BOOLEAN);", c.lit, row(c.want))
		})
	}
}

func TestInsertTextValues(t *testing.T) {
	every := make([]byte, 0, 255)
	for c := 1; c <= 0xFF; c++ {
		every = append(every, byte(c))
	}
	for _, c := range []struct {
		name string
		s    string
	}{
		{"empty", ""},
		{"quote", "L'Aquila"},
		{"255", pattern(255, 1)},
		{"256", pattern(256, 2)},
		{"257", pattern(257, 3)},
		{"100000", pattern(100000, 4)},
		{"every byte 0x01-0xFF", string(every)},
	} {
		t.Run(c.name, func(t *testing.T) {
			roundTrip(t, "CREATE TABLE t (x TEXT);", sqlText(c.s), row(value.Text(c.s)))
		})
	}
	t.Run("NULL", func(t *testing.T) {
		roundTrip(t, "CREATE TABLE t (x TEXT);", "NULL", row(value.Null()))
	})
}

func TestInsertEmptyTextAndNullStayDistinct(t *testing.T) {
	roundTrip(t, "CREATE TABLE t (a TEXT, b TEXT, c TEXT);", "'', NULL, ''", row(S(""), N, S("")))
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (x TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (''), (NULL), ('');", 3)
	r := selectAll(t, e, "t")
	wantRows(t, r.Rows, row(S("")), row(N), row(S("")))
}

func TestInsertMixedRowKeepsColumnPositions(t *testing.T) {
	big := pattern(5000, 9)
	roundTrip(t,
		"CREATE TABLE t (a INTEGER, b TEXT, c BOOLEAN, d TEXT, e INTEGER, f BOOLEAN, g TEXT);",
		"-7, 'first', true, "+sqlText(big)+", NULL, false, ''",
		row(I(-7), S("first"), B(true), S(big), N, B(false), S("")))
	roundTrip(t,
		"CREATE TABLE t (a INTEGER, b TEXT, c BOOLEAN);",
		"NULL, NULL, NULL",
		row(N, N, N))
}

func TestInsertManyRowsOneStatement(t *testing.T) {
	// 300 rows of ~100 bytes span several pages within one statement.
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT);")
	var vals []string
	var want [][]value.Value
	for i := 0; i < 300; i++ {
		s := pattern(100, i)
		vals = append(vals, fmt.Sprintf("(%d, %s)", i, sqlText(s)))
		want = append(want, row(I(int64(i)), S(s)))
	}
	insertOK(t, e, "INSERT INTO t VALUES "+strings.Join(vals, ", ")+";", 300)
	wantRows(t, selectAll(t, e, "t").Rows, want...)
}

// --- acceptance 4: column lists ---

func TestInsertColumnListAnyOrderAndCase(t *testing.T) {
	e := usersBattery(t)
	insertOK(t, e, "INSERT INTO users (name, ID) VALUES ('Eve', 5);", 1)
	wantRows(t, selectAll(t, e, "users").Rows, row(I(5), S("Eve"), N, N))
}

func TestInsertColumnListBatteryLine182(t *testing.T) {
	e := usersBattery(t)
	insertOK(t, e, batteryLine(t, 182), 1)
	wantRows(t, selectAll(t, e, "users").Rows, row(I(5), S("Eve"), N, N))
}

func TestInsertColumnListReversed(t *testing.T) {
	e := usersBattery(t)
	insertOK(t, e, "INSERT INTO users (city_id, age, name, id) VALUES (7, 33, 'Kim', 6), (NULL, 1, 'Lu', 8);", 2)
	wantRows(t, selectAll(t, e, "users").Rows,
		row(I(6), S("Kim"), I(33), I(7)),
		row(I(8), S("Lu"), I(1), N))
}

func TestInsertColumnListMiddleColumns(t *testing.T) {
	e := usersBattery(t)
	insertOK(t, e, "INSERT INTO users (age, name) VALUES (41, 'Mo');", 1)
	wantRows(t, selectAll(t, e, "users").Rows, row(N, S("Mo"), I(41), N))
	insertOK(t, e, "INSERT INTO users (city_id) VALUES (3);", 1)
	wantRows(t, selectAll(t, e, "users").Rows, row(N, S("Mo"), I(41), N), row(N, N, N, I(3)))
}

// --- acceptance 5: wrong value count ---

func TestInsertWrongCount(t *testing.T) {
	for _, c := range []struct {
		name, sql, msg string
	}{
		{"battery 219", "", "bind error: INSERT row 1 has 2 values, expected 4"},
		{"too many", "INSERT INTO users VALUES (1, 'a', 2, 3, 4);", "bind error: INSERT row 1 has 5 values, expected 4"},
		{"one short", "INSERT INTO users VALUES (1, 'a', 2);", "bind error: INSERT row 1 has 3 values, expected 4"},
		{"last row", "INSERT INTO users VALUES (1, 'a', 2, 3), (2, 'b', 3, 4), (3, 'c');", "bind error: INSERT row 3 has 2 values, expected 4"},
		{"middle row", "INSERT INTO users VALUES (1, 'a', 2, 3), (2, 'b', 3, 4, 5), (3, 'c', 4, 5);", "bind error: INSERT row 2 has 5 values, expected 4"},
		{"list short", "INSERT INTO users (id, name) VALUES (1);", "bind error: INSERT row 1 has 1 values, expected 2"},
		{"list long", "INSERT INTO users (id, name) VALUES (1, 'a'), (2, 'b', 3);", "bind error: INSERT row 2 has 3 values, expected 2"},
		{"list gets table count", "INSERT INTO users (id, name) VALUES (1, 'a', 2, 3);", "bind error: INSERT row 1 has 4 values, expected 2"},
		{"list of all, one short", "INSERT INTO users (city_id, age, name, id) VALUES (1, 2, 'a');", "bind error: INSERT row 1 has 3 values, expected 4"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := usersBattery(t)
			insertOK(t, e, "INSERT INTO users VALUES (77, 'pre', 1, 1);", 1)
			sql := c.sql
			if sql == "" {
				sql = batteryLine(t, 219)
			}
			wantErr[*dberr.BindError](t, ex(t, e, sql), engine.TagInsert, c.msg)
			wantRows(t, selectAll(t, e, "users").Rows, row(I(77), S("pre"), I(1), I(1)))
			insertOK(t, e, "INSERT INTO users VALUES (78, 'post', 2, 2);", 1)
			wantRows(t, selectAll(t, e, "users").Rows, row(I(77), S("pre"), I(1), I(1)), row(I(78), S("post"), I(2), I(2)))
		})
	}
}

// --- acceptance 6: missing table, missing column, duplicate column ---

func TestInsertBindErrors(t *testing.T) {
	for _, c := range []struct {
		name, sql, msg string
	}{
		{"missing table", "INSERT INTO nope VALUES (1, 'a', 2, 3);", `bind error: table "nope" does not exist`},
		{"missing table upper", "INSERT INTO NOPE VALUES (1);", `bind error: table "nope" does not exist`},
		{"missing column", "INSERT INTO users (id, nope) VALUES (1, 2);", `bind error: column "nope" does not exist`},
		{"missing column first", "INSERT INTO users (nope, id) VALUES (1, 2);", `bind error: column "nope" does not exist`},
		{"duplicate any case", "INSERT INTO users (id, ID) VALUES (1, 2);", `bind error: column "id" specified more than once`},
		{"duplicate apart", "INSERT INTO users (name, id, age, NAME) VALUES ('a', 1, 2, 'b');", `bind error: column "name" specified more than once`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := usersBattery(t)
			insertOK(t, e, "INSERT INTO users VALUES (77, 'pre', 1, 1);", 1)
			wantErr[*dberr.BindError](t, ex(t, e, c.sql), engine.TagInsert, c.msg)
			wantRows(t, selectAll(t, e, "users").Rows, row(I(77), S("pre"), I(1), I(1)))
			insertOK(t, e, "INSERT INTO users VALUES (78, 'post', 2, 2);", 1)
			if r := selectAll(t, e, "users"); r.Count != 2 {
				t.Fatalf("Count = %d, want 2", r.Count)
			}
		})
	}
}

// --- acceptance 7: type errors ---

func TestInsertTypeErrors(t *testing.T) {
	const ddl = "CREATE TABLE t (i INTEGER, s TEXT, b BOOLEAN);"
	for _, c := range []struct {
		name, sql, msg string
	}{
		{"text into integer", "INSERT INTO t VALUES ('x', 'a', true);", `type error: column "i" is INTEGER but the value is TEXT`},
		{"bool into integer", "INSERT INTO t VALUES (true, 'a', true);", `type error: column "i" is INTEGER but the value is BOOLEAN`},
		{"int into text", "INSERT INTO t VALUES (1, 2, true);", `type error: column "s" is TEXT but the value is INTEGER`},
		{"bool into text", "INSERT INTO t VALUES (1, false, true);", `type error: column "s" is TEXT but the value is BOOLEAN`},
		{"int into boolean", "INSERT INTO t VALUES (1, 'a', 1);", `type error: column "b" is BOOLEAN but the value is INTEGER`},
		{"text into boolean", "INSERT INTO t VALUES (1, 'a', 'true');", `type error: column "b" is BOOLEAN but the value is TEXT`},
		{"only last row wrong", "INSERT INTO t VALUES (1, 'a', true), (2, 'b', false), (3, 'c', 0);", `type error: column "b" is BOOLEAN but the value is INTEGER`},
		{"list names the listed column", "INSERT INTO t (s, i) VALUES (1, 2);", `type error: column "s" is TEXT but the value is INTEGER`},
		{"list second value", "INSERT INTO t (b, i) VALUES (true, 'x');", `type error: column "i" is INTEGER but the value is TEXT`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := engine.New()
			exOK(t, e, ddl)
			insertOK(t, e, "INSERT INTO t VALUES (77, 'pre', NULL);", 1)
			wantErr[*dberr.TypeError](t, ex(t, e, c.sql), engine.TagInsert, c.msg)
			wantRows(t, selectAll(t, e, "t").Rows, row(I(77), S("pre"), N))
			insertOK(t, e, "INSERT INTO t VALUES (78, 'post', true);", 1)
			wantRows(t, selectAll(t, e, "t").Rows, row(I(77), S("pre"), N), row(I(78), S("post"), B(true)))
		})
	}
}

func TestInsertTypeErrorBatteryLine220(t *testing.T) {
	e := usersBattery(t)
	wantErr[*dberr.TypeError](t, ex(t, e, batteryLine(t, 220)), engine.TagInsert,
		`type error: column "id" is INTEGER but the value is TEXT`)
	if r := selectAll(t, e, "users"); r.Count != 0 {
		t.Fatalf("Count = %d, want 0", r.Count)
	}
}

func TestInsertNullAcceptedEverywhere(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (i INTEGER, s TEXT, b BOOLEAN);")
	insertOK(t, e, "INSERT INTO t VALUES (NULL, 'a', true), (1, NULL, false), (2, 'b', NULL), (NULL, NULL, NULL);", 4)
	insertOK(t, e, "INSERT INTO t (b, s, i) VALUES (NULL, NULL, NULL);", 1)
	wantRows(t, selectAll(t, e, "t").Rows,
		row(N, S("a"), B(true)),
		row(I(1), N, B(false)),
		row(I(2), S("b"), N),
		row(N, N, N),
		row(N, N, N))
}

// --- acceptance 8: error order ---

func TestInsertErrorOrder(t *testing.T) {
	const ddl = "CREATE TABLE t (a INTEGER, b INTEGER);"
	cases := []struct {
		name, sql, msg string
		bind           bool
	}{
		{"table before list", "INSERT INTO nope (a, a) VALUES ('x');", `bind error: table "nope" does not exist`, true},
		{"unknown before duplicate", "INSERT INTO t (a, nope, a) VALUES (1);", `bind error: column "nope" does not exist`, true},
		{"duplicate before unknown", "INSERT INTO t (a, A, nope) VALUES (1);", `bind error: column "a" specified more than once`, true},
		{"list before rows", "INSERT INTO t (a, nope) VALUES ('x', 'y', 'z');", `bind error: column "nope" does not exist`, true},
		{"row 1 type before row 2 count", "INSERT INTO t VALUES (1, 'x'), ('y');", `type error: column "b" is INTEGER but the value is TEXT`, false},
		{"row 1 count before row 2", "INSERT INTO t VALUES (1), ('x', 'y', 'z');", `bind error: INSERT row 1 has 1 values, expected 2`, true},
		{"count before values", "INSERT INTO t VALUES ('x', 'y', 'z');", `bind error: INSERT row 1 has 3 values, expected 2`, true},
		{"values left to right", "INSERT INTO t VALUES ('x', true);", `type error: column "a" is INTEGER but the value is TEXT`, false},
		{"row 2 count before row 3 type", "INSERT INTO t VALUES (1, 2), (3), ('x', 'y');", `bind error: INSERT row 2 has 1 values, expected 2`, true},
		{"row 2 type before row 3 count", "INSERT INTO t VALUES (1, 2), (3, 'x'), (4);", `type error: column "b" is INTEGER but the value is TEXT`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := engine.New()
			exOK(t, e, ddl)
			r := ex(t, e, c.sql)
			if c.bind {
				wantErr[*dberr.BindError](t, r, engine.TagInsert, c.msg)
			} else {
				wantErr[*dberr.TypeError](t, r, engine.TagInsert, c.msg)
			}
			if r := selectAll(t, e, "t"); r.Count != 0 {
				t.Fatalf("Count = %d, want 0", r.Count)
			}
		})
	}
}

// --- acceptance 9: too-large rows (partial mutation on error) ---

// sizedRow returns literals and values for a row of t(id INTEGER, c1…c20
// TEXT) whose storage.EncodeRow length is exactly n, with every TEXT value at
// most 256 bytes (nothing spills).
func sizedRow(t *testing.T, id int64, n int, seed int) (string, []value.Value) {
	t.Helper()
	const texts = 20
	kinds := []value.Kind{value.KindInt}
	vals := []value.Value{value.Int(id)}
	for i := 0; i < texts; i++ {
		kinds = append(kinds, value.KindText)
		vals = append(vals, value.Text(""))
	}
	base, err := storage.EncodeRow(kinds, vals)
	if err != nil {
		t.Fatalf("EncodeRow: %v", err)
	}
	left := n - len(base)
	if left < 0 || left > texts*storage.InlineTextSize {
		t.Fatalf("cannot build a %d-byte row", n)
	}
	lits := []string{fmt.Sprint(id)}
	for i := 1; i <= texts; i++ {
		k := left
		if k > storage.InlineTextSize {
			k = storage.InlineTextSize
		}
		left -= k
		s := pattern(k, seed+i)
		vals[i] = value.Text(s)
		lits = append(lits, sqlText(s))
	}
	enc, err := storage.EncodeRow(kinds, vals)
	if err != nil || len(enc) != n {
		t.Fatalf("EncodeRow gave %d bytes (err %v), want %d", len(enc), err, n)
	}
	return "(" + strings.Join(lits, ", ") + ")", vals
}

func wideDDL() string {
	var b strings.Builder
	b.WriteString("CREATE TABLE w (id INTEGER")
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&b, ", c%d TEXT", i)
	}
	b.WriteString(");")
	return b.String()
}

func TestInsertRowAtMaxSizeStored(t *testing.T) {
	for _, n := range []int{storage.MaxRowSize, storage.MaxRowSize - 1} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			e := engine.New()
			exOK(t, e, wideDDL())
			lit1, v1 := sizedRow(t, 1, n, 0)
			lit2, v2 := sizedRow(t, 2, n, 5)
			insertOK(t, e, "INSERT INTO w VALUES "+lit1+", "+lit2+";", 2)
			wantRows(t, selectAll(t, e, "w").Rows, v1, v2)
		})
	}
}

func TestInsertRowOverMaxSizeAborts(t *testing.T) {
	for _, k := range []int{2, 3} {
		t.Run(fmt.Sprintf("row %d", k), func(t *testing.T) {
			e := engine.New()
			exOK(t, e, wideDDL())
			preLit, preVals := sizedRow(t, 100, 300, 1)
			insertOK(t, e, "INSERT INTO w VALUES "+preLit+";", 1)

			var lits []string
			for i := 1; i < k; i++ {
				l, _ := sizedRow(t, int64(i), storage.MaxRowSize, i)
				lits = append(lits, l)
			}
			big, _ := sizedRow(t, 99, storage.MaxRowSize+1, 7)
			lits = append(lits, big)
			r := ex(t, e, "INSERT INTO w VALUES "+strings.Join(lits, ", ")+";")
			if r.Tag != engine.TagInsert {
				t.Errorf("Tag = %v, want TagInsert", r.Tag)
			}
			var ee *dberr.ExecError
			if !errors.As(r.Err, &ee) {
				t.Fatalf("Err = %v (%T), want *dberr.ExecError", r.Err, r.Err)
			}
			if !strings.HasPrefix(r.Err.Error(), "exec error: ") {
				t.Fatalf("Err.Error() = %q, want prefix %q", r.Err.Error(), "exec error: ")
			}
			wantRows(t, selectAll(t, e, "w").Rows, preVals)

			postLit, postVals := sizedRow(t, 200, storage.MaxRowSize, 3)
			insertOK(t, e, "INSERT INTO w VALUES "+postLit+";", 1)
			wantRows(t, selectAll(t, e, "w").Rows, preVals, postVals)
		})
	}
}

// --- acceptance 10: ALTER pads old rows (D-18) ---

func TestInsertAfterAlterAddColumn(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 'x'), (2, NULL);", 2)
	exOK(t, e, "ALTER TABLE t ADD COLUMN c BOOLEAN;")
	r := selectAll(t, e, "t")
	wantColumns(t, r.Columns, "a", "b", "c")
	wantRows(t, r.Rows, row(I(1), S("x"), N), row(I(2), N, N))

	wantErr[*dberr.BindError](t, ex(t, e, "INSERT INTO t VALUES (3, 'y');"), engine.TagInsert,
		"bind error: INSERT row 1 has 2 values, expected 3")
	insertOK(t, e, "INSERT INTO t (a, b) VALUES (4, 'z');", 1)
	insertOK(t, e, "INSERT INTO t VALUES (5, 'w', true), (6, 'v', false);", 2)
	wantErr[*dberr.TypeError](t, ex(t, e, "INSERT INTO t VALUES (7, 'u', 'no');"), engine.TagInsert,
		`type error: column "c" is BOOLEAN but the value is TEXT`)
	r = selectAll(t, e, "t")
	wantColumns(t, r.Columns, "a", "b", "c")
	wantRows(t, r.Rows,
		row(I(1), S("x"), N), row(I(2), N, N),
		row(I(4), S("z"), N),
		row(I(5), S("w"), B(true)), row(I(6), S("v"), B(false)))
}

// --- acceptance 11: DROP / CREATE (catalog/data desync) ---

func TestInsertDropAndRecreate(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	insertOK(t, e, "INSERT INTO t VALUES (1, 'x'), (2, 'y');", 2)
	exOK(t, e, "DROP TABLE t;")
	wantErr[*dberr.BindError](t, ex(t, e, "INSERT INTO t VALUES (3, 'z');"), engine.TagInsert,
		`bind error: table "t" does not exist`)
	wantErr[*dberr.BindError](t, ex(t, e, "INSERT INTO t (a) VALUES (3);"), engine.TagInsert,
		`bind error: table "t" does not exist`)
	wantErr[*dberr.BindError](t, ex(t, e, "SELECT * FROM t;"), engine.TagSelect,
		`bind error: table "t" does not exist`)
	exOK(t, e, "CREATE TABLE t (x TEXT);")
	r := selectAll(t, e, "t")
	wantColumns(t, r.Columns, "x")
	if len(r.Rows) != 0 || r.Count != 0 {
		t.Fatalf("Rows = %v, Count = %d, want none", r.Rows, r.Count)
	}
	insertOK(t, e, "INSERT INTO t VALUES ('new');", 1)
	wantRows(t, selectAll(t, e, "t").Rows, row(S("new")))
}

func TestInsertDropLeavesOtherTableRows(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (a INTEGER); CREATE TABLE u (a INTEGER);")
	insertOK(t, e, "INSERT INTO t VALUES (1);", 1)
	insertOK(t, e, "INSERT INTO u VALUES (2), (3);", 2)
	exOK(t, e, "DROP TABLE t; CREATE TABLE t (a INTEGER);")
	if r := selectAll(t, e, "t"); r.Count != 0 {
		t.Fatalf("t Count = %d, want 0", r.Count)
	}
	wantRows(t, selectAll(t, e, "u").Rows, row(I(2)), row(I(3)))
}

func TestSelectMissingTable(t *testing.T) {
	e := engine.New()
	wantErr[*dberr.BindError](t, ex(t, e, "SELECT * FROM nope;"), engine.TagSelect,
		`bind error: table "nope" does not exist`)
}

func TestInsertAfterFailedCreate(t *testing.T) {
	e := engine.New()
	wantErr[*dberr.TypeError](t, ex(t, e, "CREATE TABLE t (a INTEGER, b FOO);"), engine.TagCreateTable,
		`type error: unknown type "foo"`)
	wantErr[*dberr.BindError](t, ex(t, e, "INSERT INTO t VALUES (1, 2);"), engine.TagInsert,
		`bind error: table "t" does not exist`)
	wantErr[*dberr.BindError](t, ex(t, e, "INSERT INTO t VALUES (1);"), engine.TagInsert,
		`bind error: table "t" does not exist`)
	wantErr[*dberr.BindError](t, ex(t, e, "SELECT * FROM t;"), engine.TagSelect,
		`bind error: table "t" does not exist`)
}

// --- acceptance 12: autocommit within a script, and concurrency ---

func TestInsertScriptAutocommit(t *testing.T) {
	e := engine.New()
	rs := e.Execute("CREATE TABLE t (a INTEGER); INSERT INTO t VALUES (1); INSERT INTO t VALUES ('x'); INSERT INTO t VALUES (2);")
	if len(rs) != 4 {
		t.Fatalf("got %d results, want 4", len(rs))
	}
	for _, i := range []int{0, 1, 3} {
		if rs[i].Err != nil {
			t.Fatalf("result %d: unexpected error %v", i, rs[i].Err)
		}
	}
	for i, tag := range []engine.Tag{engine.TagCreateTable, engine.TagInsert, engine.TagInsert, engine.TagInsert} {
		if rs[i].Tag != tag {
			t.Errorf("result %d: Tag = %v, want %v", i, rs[i].Tag, tag)
		}
	}
	if rs[1].Count != 1 || rs[3].Count != 1 {
		t.Errorf("INSERT Counts = %d, %d, want 1, 1", rs[1].Count, rs[3].Count)
	}
	checkErrShape(t, rs[2])
	wantErr[*dberr.TypeError](t, rs[2], engine.TagInsert, `type error: column "a" is INTEGER but the value is TEXT`)
	wantRows(t, selectAll(t, e, "t").Rows, row(I(1)), row(I(2)))
}

func TestInsertAndSelectInOneScript(t *testing.T) {
	e := engine.New()
	rs := e.Execute("CREATE TABLE t (a INTEGER); INSERT INTO t VALUES (1), (2); SELECT * FROM t; INSERT INTO t VALUES (3); SELECT * FROM t;")
	if len(rs) != 5 {
		t.Fatalf("got %d results, want 5", len(rs))
	}
	for i, r := range rs {
		if r.Err != nil {
			t.Fatalf("result %d: unexpected error %v", i, r.Err)
		}
	}
	if rs[2].Tag != engine.TagSelect || rs[2].Count != 2 {
		t.Fatalf("first SELECT: Tag %v Count %d, want TagSelect 2", rs[2].Tag, rs[2].Count)
	}
	wantRows(t, rs[2].Rows, row(I(1)), row(I(2)))
	wantRows(t, rs[4].Rows, row(I(1)), row(I(2)), row(I(3)))
}

func TestInsertConcurrentWithSelect(t *testing.T) {
	e := engine.New()
	exOK(t, e, "CREATE TABLE t (id INTEGER, s TEXT);")
	const writers, stmts, perStmt, readers = 4, 25, 10, 4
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
				var vals []string
				for k := 0; k < perStmt; k++ {
					id := (w*stmts+s)*perStmt + k
					vals = append(vals, fmt.Sprintf("(%d, %s)", id, sqlText(pattern(100, id))))
				}
				rs := e.Execute("INSERT INTO t VALUES " + strings.Join(vals, ", ") + ";")
				if len(rs) != 1 || rs[0].Err != nil || rs[0].Count != perStmt {
					report("writer %d stmt %d: %+v", w, s, rs)
				}
			}
		}(w)
	}
	var rg sync.WaitGroup
	for r := 0; r < readers; r++ {
		rg.Add(1)
		go func(r int) {
			defer rg.Done()
			for {
				rs := e.Execute("SELECT * FROM t;")
				if len(rs) != 1 || rs[0].Err != nil {
					report("reader %d: %+v", r, rs)
					return
				}
				if rs[0].Count%perStmt != 0 || rs[0].Count != len(rs[0].Rows) {
					report("reader %d: Count %d, len(Rows) %d", r, rs[0].Count, len(rs[0].Rows))
				}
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
	res := selectAll(t, e, "t")
	if res.Count != writers*stmts*perStmt {
		t.Fatalf("final Count = %d, want %d", res.Count, writers*stmts*perStmt)
	}
	seen := map[int64]int{}
	for _, rw := range res.Rows {
		if len(rw) != 2 || rw[0].Kind != value.KindInt {
			t.Fatalf("bad row %s", showRow(rw))
		}
		id := rw[0].I
		if rw[1] != value.Text(pattern(100, int(id))) {
			t.Fatalf("row %d has text %s", id, showRow(rw[1:]))
		}
		seen[id]++
	}
	for id := int64(0); id < writers*stmts*perStmt; id++ {
		if seen[id] != 1 {
			t.Fatalf("id %d seen %d times, want 1", id, seen[id])
		}
	}
}
