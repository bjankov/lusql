package catalog_test

import (
	"errors"
	"fmt"
	"testing"

	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/value"
)

// --- helpers ---

func mustCreate(t *testing.T, c *catalog.Catalog, name string, cols []catalog.Column) {
	t.Helper()
	if err := c.CreateTable(name, cols); err != nil {
		t.Fatalf("CreateTable(%q): unexpected error %v", name, err)
	}
}

func mustTable(t *testing.T, c *catalog.Catalog, name string) catalog.Table {
	t.Helper()
	tbl, err := c.Table(name)
	if err != nil {
		t.Fatalf("Table(%q): unexpected error %v", name, err)
	}
	return tbl
}

func wantBindError(t *testing.T, what string, err error) {
	t.Helper()
	var be *dberr.BindError
	if !errors.As(err, &be) {
		t.Errorf("%s: got error %v (%T), want *dberr.BindError", what, err, err)
	}
}

func wantExecError(t *testing.T, what string, err error) {
	t.Helper()
	var ee *dberr.ExecError
	if !errors.As(err, &ee) {
		t.Errorf("%s: got error %v (%T), want *dberr.ExecError", what, err, err)
	}
}

func wantTypeError(t *testing.T, what string, err error) {
	t.Helper()
	var te *dberr.TypeError
	if !errors.As(err, &te) {
		t.Errorf("%s: got error %v (%T), want *dberr.TypeError", what, err, err)
	}
}

func wantAbsent(t *testing.T, c *catalog.Catalog, name string) {
	t.Helper()
	_, err := c.Table(name)
	wantBindError(t, "Table("+name+") after failed create", err)
	if names := c.TableNames(); len(names) != 0 {
		t.Errorf("TableNames() = %v after failed create, want empty", names)
	}
}

func equalCols(a, b []catalog.Column) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// --- AC1: declared order with types ---

func TestCreateTableReturnsColumnsInDeclaredOrder(t *testing.T) {
	c := catalog.New()
	cols := []catalog.Column{
		{Name: "id", Type: value.KindInt},
		{Name: "name", Type: value.KindText},
		{Name: "active", Type: value.KindBool},
		{Name: "age", Type: value.KindInt},
	}
	mustCreate(t, c, "people", cols)
	tbl := mustTable(t, c, "people")
	if tbl.Name != "people" {
		t.Errorf("Name = %q, want %q", tbl.Name, "people")
	}
	want := []catalog.Column{
		{Name: "id", Type: value.KindInt},
		{Name: "name", Type: value.KindText},
		{Name: "active", Type: value.KindBool},
		{Name: "age", Type: value.KindInt},
	}
	if !equalCols(tbl.Columns, want) {
		t.Errorf("Columns = %v, want %v", tbl.Columns, want)
	}
}

func TestCreateTableSingleColumn(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", []catalog.Column{{Name: "b", Type: value.KindBool}})
	tbl := mustTable(t, c, "t")
	want := []catalog.Column{{Name: "b", Type: value.KindBool}}
	if !equalCols(tbl.Columns, want) {
		t.Errorf("Columns = %v, want %v", tbl.Columns, want)
	}
}

func TestMultipleTablesAreIndependent(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "a", []catalog.Column{{Name: "x", Type: value.KindInt}})
	mustCreate(t, c, "b", []catalog.Column{{Name: "y", Type: value.KindText}, {Name: "z", Type: value.KindBool}})
	ta := mustTable(t, c, "a")
	tb := mustTable(t, c, "b")
	if ta.Name != "a" || !equalCols(ta.Columns, []catalog.Column{{Name: "x", Type: value.KindInt}}) {
		t.Errorf("Table(a) = %+v", ta)
	}
	if tb.Name != "b" || !equalCols(tb.Columns, []catalog.Column{{Name: "y", Type: value.KindText}, {Name: "z", Type: value.KindBool}}) {
		t.Errorf("Table(b) = %+v", tb)
	}
}

// --- AC2: case folding ---

func TestCaseFoldingExample(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "Users", []catalog.Column{{Name: "Name", Type: value.KindText}})
	tbl := mustTable(t, c, "USERS")
	if tbl.Name != "users" {
		t.Errorf("Name = %q, want %q", tbl.Name, "users")
	}
	want := []catalog.Column{{Name: "name", Type: value.KindText}}
	if !equalCols(tbl.Columns, want) {
		t.Errorf("Columns = %v, want %v", tbl.Columns, want)
	}
	idx, err := tbl.ColumnIndex("NAME")
	if err != nil {
		t.Fatalf("ColumnIndex(NAME): unexpected error %v", err)
	}
	if idx != 0 {
		t.Errorf("ColumnIndex(NAME) = %d, want 0", idx)
	}
}

func TestLookupIgnoresCaseInEveryForm(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "orders", []catalog.Column{{Name: "id", Type: value.KindInt}})
	for _, n := range []string{"orders", "ORDERS", "Orders", "oRdErS"} {
		tbl, err := c.Table(n)
		if err != nil {
			t.Errorf("Table(%q): unexpected error %v", n, err)
			continue
		}
		if tbl.Name != "orders" {
			t.Errorf("Table(%q).Name = %q, want %q", n, tbl.Name, "orders")
		}
	}
}

func TestColumnNamesStoredLowercase(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "T", []catalog.Column{
		{Name: "ID", Type: value.KindInt},
		{Name: "FirstName", Type: value.KindText},
		{Name: "isOK", Type: value.KindBool},
	})
	tbl := mustTable(t, c, "t")
	want := []catalog.Column{
		{Name: "id", Type: value.KindInt},
		{Name: "firstname", Type: value.KindText},
		{Name: "isok", Type: value.KindBool},
	}
	if !equalCols(tbl.Columns, want) {
		t.Errorf("Columns = %v, want %v", tbl.Columns, want)
	}
}

func TestColumnIndexFindsEachPositionIgnoringCase(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", []catalog.Column{
		{Name: "a", Type: value.KindInt},
		{Name: "Bb", Type: value.KindText},
		{Name: "c", Type: value.KindBool},
	})
	tbl := mustTable(t, c, "t")
	cases := []struct {
		name string
		want int
	}{
		{"a", 0}, {"A", 0},
		{"bb", 1}, {"BB", 1}, {"Bb", 1}, {"bB", 1},
		{"c", 2}, {"C", 2},
	}
	for _, cs := range cases {
		got, err := tbl.ColumnIndex(cs.name)
		if err != nil {
			t.Errorf("ColumnIndex(%q): unexpected error %v", cs.name, err)
			continue
		}
		if got != cs.want {
			t.Errorf("ColumnIndex(%q) = %d, want %d", cs.name, got, cs.want)
		}
	}
}

// --- AC3: TableNames ---

func TestTableNamesEmptyCatalog(t *testing.T) {
	c := catalog.New()
	names := c.TableNames()
	if len(names) != 0 {
		t.Errorf("TableNames() = %v, want empty", names)
	}
}

func TestTableNamesSortedLowercase(t *testing.T) {
	c := catalog.New()
	col := []catalog.Column{{Name: "x", Type: value.KindInt}}
	// "C" sorts before "a" and "b" in byte order unless folded first.
	mustCreate(t, c, "b", col)
	mustCreate(t, c, "C", col)
	mustCreate(t, c, "a", col)
	mustCreate(t, c, "Ab", col)
	got := c.TableNames()
	want := []string{"a", "ab", "b", "c"}
	if !equalStrings(got, want) {
		t.Errorf("TableNames() = %v, want %v", got, want)
	}
}

func TestTableNamesSingle(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "Only", []catalog.Column{{Name: "x", Type: value.KindInt}})
	got := c.TableNames()
	if !equalStrings(got, []string{"only"}) {
		t.Errorf("TableNames() = %v, want [only]", got)
	}
}

func TestTableNamesAfterDrop(t *testing.T) {
	c := catalog.New()
	col := []catalog.Column{{Name: "x", Type: value.KindInt}}
	mustCreate(t, c, "a", col)
	mustCreate(t, c, "b", col)
	mustCreate(t, c, "c", col)
	if err := c.DropTable("B"); err != nil {
		t.Fatalf("DropTable(B): unexpected error %v", err)
	}
	got := c.TableNames()
	if !equalStrings(got, []string{"a", "c"}) {
		t.Errorf("TableNames() = %v, want [a c]", got)
	}
	if err := c.DropTable("a"); err != nil {
		t.Fatalf("DropTable(a): unexpected error %v", err)
	}
	if err := c.DropTable("c"); err != nil {
		t.Fatalf("DropTable(c): unexpected error %v", err)
	}
	if got := c.TableNames(); len(got) != 0 {
		t.Errorf("TableNames() after dropping all = %v, want empty", got)
	}
}

// --- AC4: duplicate table name ---

func TestCreateExistingTableAnyCaseFails(t *testing.T) {
	for _, dup := range []string{"users", "USERS", "Users"} {
		c := catalog.New()
		orig := []catalog.Column{{Name: "id", Type: value.KindInt}, {Name: "name", Type: value.KindText}}
		mustCreate(t, c, "users", orig)
		err := c.CreateTable(dup, []catalog.Column{{Name: "other", Type: value.KindBool}})
		wantExecError(t, "CreateTable("+dup+") on existing table", err)
		tbl := mustTable(t, c, "users")
		if tbl.Name != "users" || !equalCols(tbl.Columns, orig) {
			t.Errorf("after duplicate CreateTable(%q): Table = %+v, want original schema %v", dup, tbl, orig)
		}
		if got := c.TableNames(); !equalStrings(got, []string{"users"}) {
			t.Errorf("after duplicate CreateTable(%q): TableNames() = %v, want [users]", dup, got)
		}
	}
}

// --- AC5: empty columns / duplicate column names ---

func TestCreateTableEmptyColumnsFails(t *testing.T) {
	for _, cols := range [][]catalog.Column{nil, {}} {
		c := catalog.New()
		err := c.CreateTable("t", cols)
		wantExecError(t, "CreateTable with no columns", err)
		wantAbsent(t, c, "t")
	}
}

func TestCreateTableDuplicateColumnFails(t *testing.T) {
	cases := [][]catalog.Column{
		{{Name: "id", Type: value.KindInt}, {Name: "ID", Type: value.KindInt}},
		{{Name: "id", Type: value.KindInt}, {Name: "id", Type: value.KindText}},
		{{Name: "a", Type: value.KindInt}, {Name: "b", Type: value.KindText}, {Name: "A", Type: value.KindBool}},
		{{Name: "a", Type: value.KindInt}, {Name: "b", Type: value.KindText}, {Name: "c", Type: value.KindBool}, {Name: "C", Type: value.KindInt}},
	}
	for i, cols := range cases {
		c := catalog.New()
		err := c.CreateTable("t", cols)
		wantExecError(t, fmt.Sprintf("CreateTable duplicate columns case %d", i), err)
		wantAbsent(t, c, "t")
	}
}

func TestFailedCreateLeavesOtherTablesIntact(t *testing.T) {
	c := catalog.New()
	orig := []catalog.Column{{Name: "x", Type: value.KindInt}}
	mustCreate(t, c, "keep", orig)
	_ = c.CreateTable("bad", []catalog.Column{{Name: "id", Type: value.KindInt}, {Name: "Id", Type: value.KindInt}})
	_ = c.CreateTable("bad2", nil)
	_ = c.CreateTable("bad3", []catalog.Column{{Name: "id", Type: value.KindNull}})
	if got := c.TableNames(); !equalStrings(got, []string{"keep"}) {
		t.Errorf("TableNames() = %v, want [keep]", got)
	}
	tbl := mustTable(t, c, "keep")
	if !equalCols(tbl.Columns, orig) {
		t.Errorf("keep.Columns = %v, want %v", tbl.Columns, orig)
	}
}

func TestDistinctColumnNamesAccepted(t *testing.T) {
	// Boundary for the duplicate check: similar but distinct names are fine.
	c := catalog.New()
	mustCreate(t, c, "t", []catalog.Column{
		{Name: "id", Type: value.KindInt},
		{Name: "id2", Type: value.KindInt},
		{Name: "i", Type: value.KindInt},
	})
	tbl := mustTable(t, c, "t")
	if len(tbl.Columns) != 3 {
		t.Errorf("len(Columns) = %d, want 3", len(tbl.Columns))
	}
}

// --- AC6: invalid column types ---

func TestCreateTableInvalidTypeFails(t *testing.T) {
	bad := []value.Kind{value.KindNull, value.Kind(-1), value.Kind(4), value.Kind(99)}
	for _, k := range bad {
		// Bad type in the only column.
		c := catalog.New()
		err := c.CreateTable("t", []catalog.Column{{Name: "x", Type: k}})
		wantTypeError(t, "CreateTable with type "+k.String(), err)
		wantAbsent(t, c, "t")

		// Bad type after valid columns.
		c = catalog.New()
		err = c.CreateTable("t", []catalog.Column{
			{Name: "a", Type: value.KindInt},
			{Name: "b", Type: value.KindText},
			{Name: "x", Type: k},
		})
		wantTypeError(t, "CreateTable with trailing type "+k.String(), err)
		wantAbsent(t, c, "t")
	}
}

func TestCreateTableAcceptsEveryValidType(t *testing.T) {
	for _, k := range []value.Kind{value.KindInt, value.KindText, value.KindBool} {
		c := catalog.New()
		mustCreate(t, c, "t", []catalog.Column{{Name: "x", Type: k}})
		tbl := mustTable(t, c, "t")
		if len(tbl.Columns) != 1 || tbl.Columns[0].Type != k {
			t.Errorf("Columns = %v, want one column of type %v", tbl.Columns, k)
		}
	}
}

// --- AC7: missing table ---

func TestTableUnknownFails(t *testing.T) {
	c := catalog.New()
	_, err := c.Table("nope")
	wantBindError(t, "Table(nope) on empty catalog", err)

	mustCreate(t, c, "users", []catalog.Column{{Name: "id", Type: value.KindInt}})
	_, err = c.Table("user")
	wantBindError(t, "Table(user)", err)
	_, err = c.Table("userss")
	wantBindError(t, "Table(userss)", err)
}

func TestDropTableUnknownFails(t *testing.T) {
	c := catalog.New()
	wantBindError(t, "DropTable(nope) on empty catalog", c.DropTable("nope"))

	mustCreate(t, c, "users", []catalog.Column{{Name: "id", Type: value.KindInt}})
	wantBindError(t, "DropTable(other)", c.DropTable("other"))
	// The failed drop must not have removed anything.
	mustTable(t, c, "users")
	if got := c.TableNames(); !equalStrings(got, []string{"users"}) {
		t.Errorf("TableNames() = %v, want [users]", got)
	}
}

// --- AC8: drop then recreate ---

func TestDropTableThenLookupFails(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "Users", []catalog.Column{{Name: "id", Type: value.KindInt}})
	if err := c.DropTable("USERS"); err != nil {
		t.Fatalf("DropTable(USERS): unexpected error %v", err)
	}
	_, err := c.Table("users")
	wantBindError(t, "Table(users) after drop", err)
	wantBindError(t, "second DropTable(users)", c.DropTable("users"))
}

func TestDropOnlyRemovesNamedTable(t *testing.T) {
	c := catalog.New()
	colsA := []catalog.Column{{Name: "x", Type: value.KindInt}}
	colsB := []catalog.Column{{Name: "y", Type: value.KindText}}
	mustCreate(t, c, "a", colsA)
	mustCreate(t, c, "b", colsB)
	if err := c.DropTable("a"); err != nil {
		t.Fatalf("DropTable(a): %v", err)
	}
	tb := mustTable(t, c, "b")
	if !equalCols(tb.Columns, colsB) {
		t.Errorf("b.Columns = %v, want %v", tb.Columns, colsB)
	}
}

func TestRecreateAfterDropWithDifferentColumns(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", []catalog.Column{{Name: "a", Type: value.KindInt}, {Name: "b", Type: value.KindInt}})
	if err := c.DropTable("t"); err != nil {
		t.Fatalf("DropTable(t): %v", err)
	}
	newCols := []catalog.Column{{Name: "c", Type: value.KindText}}
	if err := c.CreateTable("T", newCols); err != nil {
		t.Fatalf("CreateTable(T) after drop: unexpected error %v", err)
	}
	tbl := mustTable(t, c, "t")
	if tbl.Name != "t" || !equalCols(tbl.Columns, newCols) {
		t.Errorf("Table(t) = %+v, want columns %v", tbl, newCols)
	}
	if _, err := tbl.ColumnIndex("a"); err == nil {
		t.Errorf("ColumnIndex(a) on recreated table: want error, old column still visible")
	}
}

// --- AC9: unknown column ---

func TestColumnIndexUnknownFails(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", []catalog.Column{{Name: "id", Type: value.KindInt}, {Name: "name", Type: value.KindText}})
	tbl := mustTable(t, c, "t")
	for _, n := range []string{"missing", "", "i", "names", "t"} {
		_, err := tbl.ColumnIndex(n)
		wantBindError(t, "ColumnIndex("+n+")", err)
	}
}

func TestColumnIndexOnZeroTableFails(t *testing.T) {
	var tbl catalog.Table
	_, err := tbl.ColumnIndex("x")
	wantBindError(t, "ColumnIndex on zero Table", err)
}

// --- AC10: defensive copies ---

func TestModifyingInputColsDoesNotChangeSchema(t *testing.T) {
	c := catalog.New()
	cols := []catalog.Column{{Name: "id", Type: value.KindInt}, {Name: "name", Type: value.KindText}}
	mustCreate(t, c, "t", cols)
	cols[0].Name = "hacked"
	cols[1].Type = value.KindBool
	_ = append(cols[:1], catalog.Column{Name: "zz", Type: value.KindBool})

	tbl := mustTable(t, c, "t")
	want := []catalog.Column{{Name: "id", Type: value.KindInt}, {Name: "name", Type: value.KindText}}
	if !equalCols(tbl.Columns, want) {
		t.Errorf("Columns = %v, want %v", tbl.Columns, want)
	}
	if _, err := tbl.ColumnIndex("hacked"); err == nil {
		t.Errorf("ColumnIndex(hacked) succeeded; caller mutation leaked into catalog")
	}
}

func TestModifyingReturnedColumnsDoesNotChangeSchema(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", []catalog.Column{{Name: "id", Type: value.KindInt}, {Name: "name", Type: value.KindText}})
	got := mustTable(t, c, "t")
	got.Columns[0].Name = "hacked"
	got.Columns[1].Type = value.KindBool
	got.Name = "other"

	again := mustTable(t, c, "t")
	want := []catalog.Column{{Name: "id", Type: value.KindInt}, {Name: "name", Type: value.KindText}}
	if again.Name != "t" || !equalCols(again.Columns, want) {
		t.Errorf("Table(t) = %+v, want columns %v", again, want)
	}
	idx, err := again.ColumnIndex("id")
	if err != nil || idx != 0 {
		t.Errorf("ColumnIndex(id) = %d, %v; want 0, nil", idx, err)
	}
}

func TestAppendingToReturnedColumnsDoesNotChangeSchema(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", []catalog.Column{{Name: "id", Type: value.KindInt}, {Name: "name", Type: value.KindText}})
	got := mustTable(t, c, "t")
	// Re-slice to length 1 and append: writes into index 1 if the backing
	// array is shared with the catalog.
	_ = append(got.Columns[:1], catalog.Column{Name: "zz", Type: value.KindBool})

	again := mustTable(t, c, "t")
	want := []catalog.Column{{Name: "id", Type: value.KindInt}, {Name: "name", Type: value.KindText}}
	if !equalCols(again.Columns, want) {
		t.Errorf("Columns = %v, want %v", again.Columns, want)
	}
}

func TestFailedCreateWithCallerColsThenSuccess(t *testing.T) {
	// A rejected cols slice reused after fixing it must create the fixed schema.
	c := catalog.New()
	cols := []catalog.Column{{Name: "id", Type: value.KindInt}, {Name: "ID", Type: value.KindText}}
	wantExecError(t, "CreateTable with duplicate columns", c.CreateTable("t", cols))
	cols[1].Name = "name"
	mustCreate(t, c, "t", cols)
	tbl := mustTable(t, c, "t")
	want := []catalog.Column{{Name: "id", Type: value.KindInt}, {Name: "name", Type: value.KindText}}
	if !equalCols(tbl.Columns, want) {
		t.Errorf("Columns = %v, want %v", tbl.Columns, want)
	}
}
