package engine_test

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/parser"
	"lusql/internal/value"
)

// --- helpers ---

// batteryLine returns line n (1-based) of acceptance/battery.sql.
func batteryLine(t *testing.T, n int) string {
	t.Helper()
	data, err := os.ReadFile("../../acceptance/battery.sql")
	if err != nil {
		t.Fatalf("reading battery: %v", err)
	}
	lines := strings.Split(string(data), "\n")
	if n < 1 || n > len(lines) {
		t.Fatalf("battery has no line %d", n)
	}
	return lines[n-1]
}

// errKinds lists which dberr kinds errors.As finds in err.
func errKinds(err error) []string {
	var kinds []string
	var pe *dberr.ParseError
	var be *dberr.BindError
	var te *dberr.TypeError
	var ee *dberr.ExecError
	if errors.As(err, &pe) {
		kinds = append(kinds, "parse")
	}
	if errors.As(err, &be) {
		kinds = append(kinds, "bind")
	}
	if errors.As(err, &te) {
		kinds = append(kinds, "type")
	}
	if errors.As(err, &ee) {
		kinds = append(kinds, "exec")
	}
	return kinds
}

var kindPrefix = map[string]string{
	"parse": "parse error at ",
	"bind":  "bind error: ",
	"type":  "type error: ",
	"exec":  "exec error: ",
}

// checkResult checks the invariants every Result of this step has: no
// columns, rows, plan or count, and an Err that is exactly one dberr kind
// whose Error() starts with that kind's prefix.
func checkResult(t *testing.T, i int, r engine.Result) {
	t.Helper()
	if len(r.Columns) != 0 || len(r.Rows) != 0 || len(r.Plan) != 0 || r.Count != 0 {
		t.Errorf("result %d: Columns=%v Rows=%v Plan=%v Count=%d, want all empty and 0",
			i, r.Columns, r.Rows, r.Plan, r.Count)
	}
	if r.Err == nil {
		return
	}
	kinds := errKinds(r.Err)
	if len(kinds) != 1 {
		t.Errorf("result %d: Err %v (%T) matches kinds %v, want exactly one", i, r.Err, r.Err, kinds)
		return
	}
	if !strings.HasPrefix(r.Err.Error(), kindPrefix[kinds[0]]) {
		t.Errorf("result %d: Err.Error() = %q, want prefix %q", i, r.Err.Error(), kindPrefix[kinds[0]])
	}
}

// run executes sql and checks the invariants of every Result.
func run(t *testing.T, e *engine.Engine, sql string) []engine.Result {
	t.Helper()
	rs := e.Execute(sql)
	for i, r := range rs {
		checkResult(t, i, r)
	}
	return rs
}

// one executes sql, which must give exactly one Result, and returns it.
func one(t *testing.T, e *engine.Engine, sql string) engine.Result {
	t.Helper()
	rs := run(t, e, sql)
	if len(rs) != 1 {
		t.Fatalf("Execute(%q) gave %d results, want 1: %+v", sql, len(rs), rs)
	}
	return rs[0]
}

// mustOK executes sql and requires every Result to have Err nil.
func mustOK(t *testing.T, e *engine.Engine, sql string) {
	t.Helper()
	for i, r := range run(t, e, sql) {
		if r.Err != nil {
			t.Fatalf("Execute(%q) result %d: unexpected error %v", sql, i, r.Err)
		}
	}
}

func cols(spec ...any) []catalog.Column {
	var out []catalog.Column
	for i := 0; i < len(spec); i += 2 {
		out = append(out, catalog.Column{Name: spec[i].(string), Type: spec[i+1].(value.Kind)})
	}
	return out
}

// wantSchema requires Table(name) to succeed with exactly want, in order.
func wantSchema(t *testing.T, e *engine.Engine, name string, want []catalog.Column) {
	t.Helper()
	tbl, err := e.Table(name)
	if err != nil {
		t.Fatalf("Table(%q): unexpected error %v", name, err)
	}
	if len(tbl.Columns) != len(want) {
		t.Fatalf("Table(%q).Columns = %v, want %v", name, tbl.Columns, want)
	}
	for i := range want {
		if tbl.Columns[i] != want[i] {
			t.Fatalf("Table(%q).Columns = %v, want %v", name, tbl.Columns, want)
		}
	}
}

// wantNoTable requires Table(name) to give a *dberr.BindError.
func wantNoTable(t *testing.T, e *engine.Engine, name string) {
	t.Helper()
	_, err := e.Table(name)
	var be *dberr.BindError
	if !errors.As(err, &be) {
		t.Fatalf("Table(%q): err = %v (%T), want *dberr.BindError", name, err, err)
	}
}

// wantErr requires r to have tag and an Err of kind target with Error() msg.
func wantErr[E error](t *testing.T, r engine.Result, tag engine.Tag, msg string) {
	t.Helper()
	if r.Tag != tag {
		t.Errorf("Tag = %v, want %v", r.Tag, tag)
	}
	var target E
	if !errors.As(r.Err, &target) {
		t.Fatalf("Err = %v (%T), want %T", r.Err, r.Err, target)
	}
	if r.Err.Error() != msg {
		t.Fatalf("Err.Error() = %q, want %q", r.Err.Error(), msg)
	}
}

func wantOK(t *testing.T, r engine.Result, tag engine.Tag) {
	t.Helper()
	if r.Err != nil {
		t.Fatalf("Err = %v, want nil", r.Err)
	}
	if r.Tag != tag {
		t.Fatalf("Tag = %v, want %v", r.Tag, tag)
	}
}

var usersCols = cols("id", value.KindInt, "name", value.KindText, "age", value.KindInt, "city_id", value.KindInt)

// --- CREATE TABLE ---

func TestCreateTableBatteryLine39(t *testing.T) {
	e := engine.New()
	wantOK(t, one(t, e, batteryLine(t, 39)), engine.TagCreateTable)
	wantSchema(t, e, "users", usersCols)
	tbl, _ := e.Table("users")
	if tbl.Name != "users" {
		t.Errorf("Table(\"users\").Name = %q, want %q", tbl.Name, "users")
	}
}

func TestCreateTableTypeAliasesAndCase(t *testing.T) {
	e := engine.New()
	wantOK(t, one(t, e, "CREATE TABLE T (A BIGINT, B VARCHAR(10), C boolean, D Text);"), engine.TagCreateTable)
	wantSchema(t, e, "t", cols("a", value.KindInt, "b", value.KindText, "c", value.KindBool, "d", value.KindText))
}

func TestCreateTableEveryTypeSpelling(t *testing.T) {
	e := engine.New()
	wantOK(t, one(t, e, "CREATE TABLE t (a integer, b TEXT, c BOOLEAN, d bigint, e varchar, f VarChar(0), g INTEGER);"), engine.TagCreateTable)
	wantSchema(t, e, "t", cols("a", value.KindInt, "b", value.KindText, "c", value.KindBool,
		"d", value.KindInt, "e", value.KindText, "f", value.KindText, "g", value.KindInt))
}

func TestCreateTableExistsAnyCase(t *testing.T) {
	for _, stmt := range []string{
		"CREATE TABLE t (b TEXT);",
		"CREATE TABLE T (b TEXT);",
		"create table t (a INTEGER);",
	} {
		t.Run(stmt, func(t *testing.T) {
			e := engine.New()
			mustOK(t, e, "CREATE TABLE t (a INTEGER, z BOOLEAN);")
			wantErr[*dberr.ExecError](t, one(t, e, stmt), engine.TagCreateTable, `exec error: table "t" already exists`)
			wantSchema(t, e, "t", cols("a", value.KindInt, "z", value.KindBool))
		})
	}
}

func TestCreateTableDuplicateColumnBatteryLine211(t *testing.T) {
	e := engine.New()
	wantErr[*dberr.ExecError](t, one(t, e, batteryLine(t, 211)), engine.TagCreateTable,
		`exec error: column "a" specified more than once in table "t"`)
	wantNoTable(t, e, "t")
}

func TestCreateTableDuplicateColumnAnyCase(t *testing.T) {
	e := engine.New()
	wantErr[*dberr.ExecError](t, one(t, e, "CREATE TABLE t (b TEXT, a INTEGER, A BOOLEAN);"), engine.TagCreateTable,
		`exec error: column "a" specified more than once in table "t"`)
	wantNoTable(t, e, "t")
}

func TestCreateTableUnknownTypeBatteryLine212(t *testing.T) {
	e := engine.New()
	wantErr[*dberr.TypeError](t, one(t, e, batteryLine(t, 212)), engine.TagCreateTable, `type error: unknown type "foo"`)
	wantNoTable(t, e, "t")
}

func TestCreateTableUnknownTypeBeforeExistingTable(t *testing.T) {
	e := engine.New()
	mustOK(t, e, batteryLine(t, 39))
	wantErr[*dberr.TypeError](t, one(t, e, "CREATE TABLE users (a FOO);"), engine.TagCreateTable, `type error: unknown type "foo"`)
	wantSchema(t, e, "users", usersCols)
}

func TestCreateTableUnknownTypeBeforeDuplicateColumn(t *testing.T) {
	e := engine.New()
	wantErr[*dberr.TypeError](t, one(t, e, "CREATE TABLE t (a INTEGER, a FOO);"), engine.TagCreateTable, `type error: unknown type "foo"`)
	wantNoTable(t, e, "t")
}

func TestCreateTableUnknownTypeAfterValidColumns(t *testing.T) {
	// A bad type in the last column still creates nothing.
	e := engine.New()
	wantErr[*dberr.TypeError](t, one(t, e, "CREATE TABLE t (a INTEGER, b TEXT, c Foo);"), engine.TagCreateTable, `type error: unknown type "foo"`)
	wantNoTable(t, e, "t")
}

func TestCreateTableTypesResolvedLeftToRight(t *testing.T) {
	e := engine.New()
	wantErr[*dberr.TypeError](t, one(t, e, "CREATE TABLE t (a FOO, b BAR);"), engine.TagCreateTable, `type error: unknown type "foo"`)
	wantErr[*dberr.TypeError](t, one(t, e, "CREATE TABLE t (a INTEGER, b BAR, c FOO);"), engine.TagCreateTable, `type error: unknown type "bar"`)
	wantNoTable(t, e, "t")
}

// --- DROP TABLE ---

func TestDropTableExisting(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	wantOK(t, one(t, e, "DROP TABLE t;"), engine.TagDropTable)
	wantNoTable(t, e, "t")
	wantOK(t, one(t, e, "CREATE TABLE t (x BOOLEAN);"), engine.TagCreateTable)
	wantSchema(t, e, "t", cols("x", value.KindBool))
}

func TestDropTableAnyCase(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER);")
	wantOK(t, one(t, e, "DROP TABLE T;"), engine.TagDropTable)
	wantNoTable(t, e, "t")
}

func TestDropTableLeavesOtherTables(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER); CREATE TABLE u (b TEXT);")
	wantOK(t, one(t, e, "DROP TABLE t;"), engine.TagDropTable)
	wantNoTable(t, e, "t")
	wantSchema(t, e, "u", cols("b", value.KindText))
}

func TestDropTableMissingBatteryLine210(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER);")
	wantErr[*dberr.BindError](t, one(t, e, batteryLine(t, 210)), engine.TagDropTable, `bind error: table "nope" does not exist`)
	wantSchema(t, e, "t", cols("a", value.KindInt))
}

func TestDropTableTwice(t *testing.T) {
	e := engine.New()
	rs := run(t, e, "CREATE TABLE t (a INTEGER); DROP TABLE t; DROP TABLE t;")
	if len(rs) != 3 {
		t.Fatalf("got %d results, want 3", len(rs))
	}
	wantOK(t, rs[1], engine.TagDropTable)
	wantErr[*dberr.BindError](t, rs[2], engine.TagDropTable, `bind error: table "t" does not exist`)
}

func TestDropTableIfExistsMissing(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER);")
	wantOK(t, one(t, e, "DROP TABLE IF EXISTS nope;"), engine.TagDropTable)
	wantSchema(t, e, "t", cols("a", value.KindInt))
}

func TestDropTableIfExistsOnEmptyEngine(t *testing.T) {
	e := engine.New()
	wantOK(t, one(t, e, "DROP TABLE IF EXISTS nope;"), engine.TagDropTable)
	wantNoTable(t, e, "nope")
}

func TestDropTableIfExistsExisting(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER); CREATE TABLE u (b TEXT);")
	wantOK(t, one(t, e, "DROP TABLE IF EXISTS T;"), engine.TagDropTable)
	wantNoTable(t, e, "t")
	wantSchema(t, e, "u", cols("b", value.KindText))
	mustOK(t, e, "CREATE TABLE t (c TEXT, d BOOLEAN);")
	wantSchema(t, e, "t", cols("c", value.KindText, "d", value.KindBool))
}

// --- ALTER TABLE ADD COLUMN ---

func TestAlterAddColumn(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER);")
	wantOK(t, one(t, e, "ALTER TABLE t ADD COLUMN b VARCHAR(5);"), engine.TagAlterTable)
	wantSchema(t, e, "t", cols("a", value.KindInt, "b", value.KindText))
	wantOK(t, one(t, e, "ALTER TABLE T ADD COLUMN C bigint;"), engine.TagAlterTable)
	wantOK(t, one(t, e, "alter table t add column d Boolean;"), engine.TagAlterTable)
	wantSchema(t, e, "t", cols("a", value.KindInt, "b", value.KindText, "c", value.KindInt, "d", value.KindBool))
}

func TestAlterOnlyTouchesNamedTable(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER); CREATE TABLE u (a INTEGER);")
	wantOK(t, one(t, e, "ALTER TABLE u ADD COLUMN b TEXT;"), engine.TagAlterTable)
	wantSchema(t, e, "t", cols("a", value.KindInt))
	wantSchema(t, e, "u", cols("a", value.KindInt, "b", value.KindText))
}

func TestAlterMissingTable(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER);")
	wantErr[*dberr.BindError](t, one(t, e, "ALTER TABLE nope ADD COLUMN c INTEGER;"), engine.TagAlterTable,
		`bind error: table "nope" does not exist`)
	wantNoTable(t, e, "nope")
	wantSchema(t, e, "t", cols("a", value.KindInt))
}

func TestAlterExistingColumnAnyCase(t *testing.T) {
	for _, stmt := range []string{
		"ALTER TABLE t ADD COLUMN a INTEGER;",
		"ALTER TABLE t ADD COLUMN A TEXT;",
		"ALTER TABLE T ADD COLUMN a BOOLEAN;",
	} {
		t.Run(stmt, func(t *testing.T) {
			e := engine.New()
			mustOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
			wantErr[*dberr.ExecError](t, one(t, e, stmt), engine.TagAlterTable,
				`exec error: column "a" of table "t" already exists`)
			wantSchema(t, e, "t", cols("a", value.KindInt, "b", value.KindText))
		})
	}
}

func TestAlterExistingLastColumn(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	wantErr[*dberr.ExecError](t, one(t, e, "ALTER TABLE t ADD COLUMN b TEXT;"), engine.TagAlterTable,
		`exec error: column "b" of table "t" already exists`)
	wantSchema(t, e, "t", cols("a", value.KindInt, "b", value.KindText))
}

func TestAlterUnknownType(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER);")
	wantErr[*dberr.TypeError](t, one(t, e, "ALTER TABLE t ADD COLUMN c FOO;"), engine.TagAlterTable, `type error: unknown type "foo"`)
	wantSchema(t, e, "t", cols("a", value.KindInt))
}

func TestAlterUnknownTypeBeforeMissingTable(t *testing.T) {
	e := engine.New()
	wantErr[*dberr.TypeError](t, one(t, e, "ALTER TABLE nope ADD COLUMN c FOO;"), engine.TagAlterTable, `type error: unknown type "foo"`)
	wantNoTable(t, e, "nope")
}

func TestAlterUnknownTypeBeforeExistingColumn(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER);")
	wantErr[*dberr.TypeError](t, one(t, e, "ALTER TABLE t ADD COLUMN a FOO;"), engine.TagAlterTable, `type error: unknown type "foo"`)
	wantSchema(t, e, "t", cols("a", value.KindInt))
}

// --- scripts ---

func TestScriptResultsInSourceOrderAndErrorsDontStop(t *testing.T) {
	e := engine.New()
	sql := "CREATE TABLE a (x INTEGER);\n" +
		"DROP TABLE nope;\n" +
		"CREATE TABLE b (y FOO);\n" +
		"CREATE TABLE a (z TEXT);\n" +
		"ALTER TABLE a ADD COLUMN x TEXT;\n" +
		"CREATE INDEX i ON a(x) USING HASH;\n" +
		"ALTER TABLE a ADD COLUMN w BOOLEAN;\n" +
		"CREATE TABLE b (y BIGINT);\n"
	rs := run(t, e, sql)
	if len(rs) != 8 {
		t.Fatalf("got %d results, want 8: %+v", len(rs), rs)
	}
	wantOK(t, rs[0], engine.TagCreateTable)
	wantErr[*dberr.BindError](t, rs[1], engine.TagDropTable, `bind error: table "nope" does not exist`)
	wantErr[*dberr.TypeError](t, rs[2], engine.TagCreateTable, `type error: unknown type "foo"`)
	wantErr[*dberr.ExecError](t, rs[3], engine.TagCreateTable, `exec error: table "a" already exists`)
	wantErr[*dberr.ExecError](t, rs[4], engine.TagAlterTable, `exec error: column "x" of table "a" already exists`)
	wantErr[*dberr.ExecError](t, rs[5], engine.TagCreateIndex, `exec error: CREATE INDEX is not supported yet`)
	wantOK(t, rs[6], engine.TagAlterTable)
	wantOK(t, rs[7], engine.TagCreateTable)
	wantSchema(t, e, "a", cols("x", value.KindInt, "w", value.KindBool))
	wantSchema(t, e, "b", cols("y", value.KindInt))
}

func TestScriptParseErrorKeepsPositionAndMsg(t *testing.T) {
	e := engine.New()
	sql := "CREATE TABLE a (x INTEGER);\n" +
		"CREATE TABLE b (y TEXT);\n" +
		"SELET * FROM a;\n" +
		"CREATE TABLE c (z BOOLEAN);\n"
	rs := run(t, e, sql)
	if len(rs) != 4 {
		t.Fatalf("got %d results, want 4: %+v", len(rs), rs)
	}
	wantOK(t, rs[0], engine.TagCreateTable)
	wantOK(t, rs[1], engine.TagCreateTable)
	wantErr[*dberr.ParseError](t, rs[2], engine.TagNone, `parse error at 3:1: unexpected "SELET"`)
	var pe *dberr.ParseError
	errors.As(rs[2].Err, &pe)
	if pe.Line != 3 || pe.Col != 1 || pe.Msg != `unexpected "SELET"` {
		t.Errorf("ParseError = %+v, want Line 3, Col 1, Msg %q", *pe, `unexpected "SELET"`)
	}
	wantOK(t, rs[3], engine.TagCreateTable)
	wantSchema(t, e, "c", cols("z", value.KindBool))
}

func TestScriptParseErrorsMatchParser(t *testing.T) {
	// Every failed parse is passed through unchanged: same position and Msg.
	sql := "CREATE TABLE a (x INTEGER);  CREATE TABLE (y INT);\n" +
		";\n" +
		"  DROP TABLE a b;\n" +
		"CREATE TABLE b (s 'x');\n" +
		".foo;\n" +
		"CREATE TABLE c (n INTEGER);\n" +
		"CREATE TABLE d (q TEXT)"
	want := parser.ParseScript(sql)
	e := engine.New()
	rs := run(t, e, sql)
	if len(rs) != len(want) {
		t.Fatalf("got %d results, want %d (one per parse result)", len(rs), len(want))
	}
	for i, w := range want {
		if w.Err == nil {
			if rs[i].Err != nil {
				t.Errorf("result %d: Err = %v, want nil", i, rs[i].Err)
			}
			continue
		}
		var wpe *dberr.ParseError
		if !errors.As(w.Err, &wpe) {
			t.Fatalf("parser result %d: %T is not a ParseError", i, w.Err)
		}
		if rs[i].Tag != engine.TagNone {
			t.Errorf("result %d: Tag = %v, want TagNone", i, rs[i].Tag)
		}
		var pe *dberr.ParseError
		if !errors.As(rs[i].Err, &pe) {
			t.Fatalf("result %d: Err = %v (%T), want *dberr.ParseError", i, rs[i].Err, rs[i].Err)
		}
		if *pe != *wpe {
			t.Errorf("result %d: ParseError = %+v, want %+v", i, *pe, *wpe)
		}
	}
	wantSchema(t, e, "a", cols("x", value.KindInt))
	wantSchema(t, e, "c", cols("n", value.KindInt))
	wantNoTable(t, e, "b")
	wantNoTable(t, e, "d")
}

func TestScriptEmptyGivesNoResults(t *testing.T) {
	for _, sql := range []string{
		"",
		" ",
		"\n\t \r\n",
		"-- just a comment",
		"-- one; two\n  -- three;\n",
	} {
		e := engine.New()
		rs := e.Execute(sql)
		if len(rs) != 0 {
			t.Errorf("Execute(%q) gave %d results, want 0: %+v", sql, len(rs), rs)
		}
	}
}

func TestScriptBindsAgainstEarlierStatements(t *testing.T) {
	e := engine.New()
	rs := run(t, e, "CREATE TABLE t (a INTEGER); ALTER TABLE t ADD COLUMN b TEXT; DROP TABLE t; CREATE TABLE t (c BOOLEAN);")
	if len(rs) != 4 {
		t.Fatalf("got %d results, want 4", len(rs))
	}
	tags := []engine.Tag{engine.TagCreateTable, engine.TagAlterTable, engine.TagDropTable, engine.TagCreateTable}
	for i, r := range rs {
		wantOK(t, r, tags[i])
	}
	wantSchema(t, e, "t", cols("c", value.KindBool))
}

func TestStateCarriesAcrossExecuteCalls(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER);")
	mustOK(t, e, "ALTER TABLE t ADD COLUMN b TEXT;")
	wantErr[*dberr.ExecError](t, one(t, e, "CREATE TABLE t (z INTEGER);"), engine.TagCreateTable, `exec error: table "t" already exists`)
	wantSchema(t, e, "t", cols("a", value.KindInt, "b", value.KindText))
}

// --- .exit ---

func TestExitStopsScript(t *testing.T) {
	e := engine.New()
	rs := run(t, e, "CREATE TABLE a (x INTEGER);\n.exit;\nCREATE TABLE z (a INTEGER);\nSELET;\nDROP TABLE a;")
	if len(rs) != 2 {
		t.Fatalf("got %d results, want 2: %+v", len(rs), rs)
	}
	wantOK(t, rs[0], engine.TagCreateTable)
	wantOK(t, rs[1], engine.TagExit)
	wantSchema(t, e, "a", cols("x", value.KindInt))
	wantNoTable(t, e, "z")
}

func TestExitFirst(t *testing.T) {
	e := engine.New()
	rs := run(t, e, ".exit; CREATE TABLE z (a INTEGER);")
	if len(rs) != 1 {
		t.Fatalf("got %d results, want 1: %+v", len(rs), rs)
	}
	wantOK(t, rs[0], engine.TagExit)
	wantNoTable(t, e, "z")
}

func TestExitAlone(t *testing.T) {
	e := engine.New()
	wantOK(t, one(t, e, ".EXIT;"), engine.TagExit)
}

func TestExitAfterErrorsAndBeforeUnterminated(t *testing.T) {
	e := engine.New()
	rs := run(t, e, "SELET;\nDROP TABLE nope;\n.exit;\n.exit;\nCREATE TABLE z (a INTEGER)")
	if len(rs) != 3 {
		t.Fatalf("got %d results, want 3: %+v", len(rs), rs)
	}
	if rs[0].Tag != engine.TagNone || rs[0].Err == nil {
		t.Errorf("result 0 = %+v, want TagNone with a ParseError", rs[0])
	}
	wantErr[*dberr.BindError](t, rs[1], engine.TagDropTable, `bind error: table "nope" does not exist`)
	wantOK(t, rs[2], engine.TagExit)
	wantNoTable(t, e, "z")
}

// --- CREATE INDEX ---

func TestCreateIndexBatteryLine153(t *testing.T) {
	e := engine.New()
	mustOK(t, e, batteryLine(t, 39))
	wantErr[*dberr.ExecError](t, one(t, e, batteryLine(t, 153)), engine.TagCreateIndex, `exec error: CREATE INDEX is not supported yet`)
	wantSchema(t, e, "users", usersCols)
}

func TestCreateIndexMissingTable(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER);")
	wantErr[*dberr.ExecError](t, one(t, e, "CREATE INDEX i ON nope(a) USING BTREE;"), engine.TagCreateIndex,
		`exec error: CREATE INDEX is not supported yet`)
	wantNoTable(t, e, "nope")
	wantNoTable(t, e, "i")
	wantSchema(t, e, "t", cols("a", value.KindInt))
}

// --- Result and Tag ---

func TestTagNoneIsZero(t *testing.T) {
	var r engine.Result
	if r.Tag != engine.TagNone {
		t.Fatalf("zero Result has Tag %v, want TagNone", r.Tag)
	}
	if engine.Tag(0) != engine.TagNone {
		t.Fatalf("Tag(0) != TagNone")
	}
	tags := []engine.Tag{engine.TagNone, engine.TagCreateTable, engine.TagDropTable, engine.TagAlterTable,
		engine.TagCreateIndex, engine.TagInsert, engine.TagUpdate, engine.TagDelete, engine.TagSelect,
		engine.TagPlan, engine.TagExit}
	for i, tag := range tags {
		if tag != engine.Tag(i) {
			t.Errorf("tag %d has value %d, want %d", i, int(tag), i)
		}
	}
}

func TestEveryDDLResultIsEmpty(t *testing.T) {
	// run checks Columns, Rows, Plan, Count and the error kind of each Result.
	e := engine.New()
	rs := run(t, e, "CREATE TABLE t (a INTEGER); CREATE TABLE t (a INTEGER); CREATE TABLE u (a X);"+
		"ALTER TABLE t ADD COLUMN b TEXT; ALTER TABLE t ADD COLUMN b TEXT; ALTER TABLE nope ADD COLUMN b TEXT;"+
		"CREATE INDEX i ON t(a) USING HASH; DROP TABLE nope; DROP TABLE IF EXISTS nope; DROP TABLE t; SELET; .exit;")
	if len(rs) != 12 {
		t.Fatalf("got %d results, want 12", len(rs))
	}
}

// --- Table ---

func TestTableAnyCase(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE Users (Id INTEGER);")
	for _, name := range []string{"users", "USERS", "Users", "uSeRs"} {
		wantSchema(t, e, name, cols("id", value.KindInt))
	}
}

func TestTableMissing(t *testing.T) {
	e := engine.New()
	wantNoTable(t, e, "nope")
	mustOK(t, e, "CREATE TABLE t (a INTEGER);")
	wantNoTable(t, e, "nope")
	wantNoTable(t, e, "")
}

func TestTableReturnsCopy(t *testing.T) {
	e := engine.New()
	mustOK(t, e, "CREATE TABLE t (a INTEGER, b TEXT);")
	tbl, err := e.Table("t")
	if err != nil {
		t.Fatal(err)
	}
	tbl.Columns[0] = catalog.Column{Name: "zz", Type: value.KindBool}
	tbl.Columns[1].Name = "yy"
	tbl.Columns = append(tbl.Columns, catalog.Column{Name: "ww", Type: value.KindInt})
	wantSchema(t, e, "t", cols("a", value.KindInt, "b", value.KindText))
	// ALTER after the caller grew its copy must not expose the caller's column.
	mustOK(t, e, "ALTER TABLE t ADD COLUMN c BOOLEAN;")
	wantSchema(t, e, "t", cols("a", value.KindInt, "b", value.KindText, "c", value.KindBool))
}

func TestEnginesAreIndependent(t *testing.T) {
	e1, e2 := engine.New(), engine.New()
	mustOK(t, e1, "CREATE TABLE t (a INTEGER);")
	wantNoTable(t, e2, "t")
	mustOK(t, e2, "CREATE TABLE t (b TEXT);")
	wantSchema(t, e1, "t", cols("a", value.KindInt))
	wantSchema(t, e2, "t", cols("b", value.KindText))
	mustOK(t, e1, "DROP TABLE t;")
	wantSchema(t, e2, "t", cols("b", value.KindText))
}

// --- concurrency (D-41) ---

func TestConcurrentDDL(t *testing.T) {
	e := engine.New()
	const workers, calls = 8, 50
	var wg sync.WaitGroup
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			a := fmt.Sprintf("g%d_a", g)
			keep := fmt.Sprintf("G%d_Keep", g)
			keepCols := cols("id", value.KindInt)
			for i := 0; i < calls; i++ {
				k := i / 5
				var sql string
				var wantA []catalog.Column // nil: a must not exist
				switch i % 5 {
				case 0:
					sql = fmt.Sprintf("CREATE TABLE %s (x INTEGER);", a)
					if i == 0 {
						sql = fmt.Sprintf("CREATE TABLE %s (id INTEGER); %s", keep, sql)
					}
					wantA = cols("x", value.KindInt)
				case 1:
					sql = fmt.Sprintf("ALTER TABLE %s ADD COLUMN y TEXT;", a)
					wantA = cols("x", value.KindInt, "y", value.KindText)
				case 2:
					sql = fmt.Sprintf("ALTER TABLE %s ADD COLUMN c%d BOOLEAN;", keep, k)
					keepCols = append(keepCols, catalog.Column{Name: fmt.Sprintf("c%d", k), Type: value.KindBool})
					wantA = cols("x", value.KindInt, "y", value.KindText)
				case 3:
					sql = fmt.Sprintf("DROP TABLE %s;", a)
				case 4:
					sql = fmt.Sprintf("DROP TABLE IF EXISTS %s; CREATE TABLE %s (z BOOLEAN); DROP TABLE %s;", a, a, a)
				}
				for j, r := range e.Execute(sql) {
					if r.Err != nil {
						t.Errorf("goroutine %d call %d result %d: %v", g, i, j, r.Err)
					}
				}
				tbl, err := e.Table(a)
				if wantA == nil {
					var be *dberr.BindError
					if !errors.As(err, &be) {
						t.Errorf("goroutine %d call %d: Table(%q) err = %v, want BindError", g, i, a, err)
					}
				} else if err != nil || fmt.Sprint(tbl.Columns) != fmt.Sprint(wantA) {
					t.Errorf("goroutine %d call %d: Table(%q) = %v, %v; want %v", g, i, a, tbl.Columns, err, wantA)
				}
				kt, err := e.Table(strings.ToUpper(keep))
				if err != nil || fmt.Sprint(kt.Columns) != fmt.Sprint(keepCols) {
					t.Errorf("goroutine %d call %d: Table(%q) = %v, %v; want %v", g, i, keep, kt.Columns, err, keepCols)
				}
			}
		}(g)
	}
	wg.Wait()
	for g := 0; g < workers; g++ {
		wantNoTable(t, e, fmt.Sprintf("g%d_a", g))
		want := cols("id", value.KindInt)
		for k := 0; k < calls/5; k++ {
			want = append(want, catalog.Column{Name: fmt.Sprintf("c%d", k), Type: value.KindBool})
		}
		wantSchema(t, e, fmt.Sprintf("g%d_keep", g), want)
	}
}
