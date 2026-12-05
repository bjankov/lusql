package catalog_test

import (
	"testing"

	"lusql/internal/catalog"
	"lusql/internal/value"
)

// Step 6: ALTER TABLE ADD COLUMN in the catalog (D-18, D-04, D-46).

func baseAB() []catalog.Column {
	return []catalog.Column{
		{Name: "a", Type: value.KindInt},
		{Name: "b", Type: value.KindText},
	}
}

func mustAdd(t *testing.T, c *catalog.Catalog, table string, col catalog.Column) {
	t.Helper()
	if err := c.AddColumn(table, col); err != nil {
		t.Fatalf("AddColumn(%q, %+v): unexpected error %v", table, col, err)
	}
}

func wantSchema(t *testing.T, c *catalog.Catalog, table string, wantName string, want []catalog.Column) {
	t.Helper()
	tbl := mustTable(t, c, table)
	if tbl.Name != wantName {
		t.Errorf("Table(%q).Name = %q, want %q", table, tbl.Name, wantName)
	}
	if !equalCols(tbl.Columns, want) {
		t.Errorf("Table(%q).Columns = %v, want %v", table, tbl.Columns, want)
	}
}

func wantIndex(t *testing.T, tbl catalog.Table, col string, want int) {
	t.Helper()
	got, err := tbl.ColumnIndex(col)
	if err != nil {
		t.Errorf("ColumnIndex(%q): unexpected error %v", col, err)
		return
	}
	if got != want {
		t.Errorf("ColumnIndex(%q) = %d, want %d", col, got, want)
	}
}

// --- AC1: example ---

func TestAddColumnAppendsTrailingColumn(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", baseAB())
	mustAdd(t, c, "t", catalog.Column{Name: "c", Type: value.KindBool})
	want := []catalog.Column{
		{Name: "a", Type: value.KindInt},
		{Name: "b", Type: value.KindText},
		{Name: "c", Type: value.KindBool},
	}
	wantSchema(t, c, "t", "t", want)
	tbl := mustTable(t, c, "t")
	wantIndex(t, tbl, "c", 2)
	wantIndex(t, tbl, "a", 0)
	wantIndex(t, tbl, "b", 1)
}

func TestAddColumnAcceptsEveryValidType(t *testing.T) {
	for _, k := range []value.Kind{value.KindInt, value.KindText, value.KindBool} {
		c := catalog.New()
		mustCreate(t, c, "t", baseAB())
		if err := c.AddColumn("t", catalog.Column{Name: "n", Type: k}); err != nil {
			t.Errorf("AddColumn with type %v: unexpected error %v", k, err)
			continue
		}
		want := append(baseAB(), catalog.Column{Name: "n", Type: k})
		wantSchema(t, c, "t", "t", want)
	}
}

func TestAddColumnToSingleColumnTable(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", []catalog.Column{{Name: "x", Type: value.KindBool}})
	mustAdd(t, c, "t", catalog.Column{Name: "y", Type: value.KindInt})
	wantSchema(t, c, "t", "t", []catalog.Column{
		{Name: "x", Type: value.KindBool},
		{Name: "y", Type: value.KindInt},
	})
}

// --- AC2: repeated appends ---

func TestAddColumnSeveralTimesAppendsInOrder(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", baseAB())
	adds := []catalog.Column{
		{Name: "c", Type: value.KindBool},
		{Name: "d", Type: value.KindInt},
		{Name: "e", Type: value.KindText},
		{Name: "f", Type: value.KindBool},
	}
	want := baseAB()
	for _, col := range adds {
		mustAdd(t, c, "t", col)
		want = append(want, col)
		// After every step the full schema, including all earlier columns,
		// must be exactly the prefix built so far.
		wantSchema(t, c, "t", "t", want)
	}
	tbl := mustTable(t, c, "t")
	for i, col := range want {
		wantIndex(t, tbl, col.Name, i)
	}
}

func TestAddColumnNameSortingDoesNotReorder(t *testing.T) {
	// A column whose name sorts before the existing ones still goes last.
	c := catalog.New()
	mustCreate(t, c, "t", []catalog.Column{
		{Name: "m", Type: value.KindText},
		{Name: "z", Type: value.KindInt},
	})
	mustAdd(t, c, "t", catalog.Column{Name: "a", Type: value.KindBool})
	mustAdd(t, c, "t", catalog.Column{Name: "b", Type: value.KindInt})
	wantSchema(t, c, "t", "t", []catalog.Column{
		{Name: "m", Type: value.KindText},
		{Name: "z", Type: value.KindInt},
		{Name: "a", Type: value.KindBool},
		{Name: "b", Type: value.KindInt},
	})
}

// --- AC3: case folding ---

func TestAddColumnIgnoresCaseOfTableAndLowercasesColumn(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", baseAB())
	mustAdd(t, c, "T", catalog.Column{Name: "C", Type: value.KindBool})
	want := append(baseAB(), catalog.Column{Name: "c", Type: value.KindBool})
	wantSchema(t, c, "t", "t", want)
	if got := c.TableNames(); !equalStrings(got, []string{"t"}) {
		t.Errorf("TableNames() = %v, want [t]", got)
	}
	tbl := mustTable(t, c, "T")
	wantIndex(t, tbl, "C", 2)
	wantIndex(t, tbl, "c", 2)
}

func TestAddColumnMixedCaseNames(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "Orders", []catalog.Column{{Name: "id", Type: value.KindInt}})
	mustAdd(t, c, "oRdErS", catalog.Column{Name: "ShipDate", Type: value.KindText})
	wantSchema(t, c, "orders", "orders", []catalog.Column{
		{Name: "id", Type: value.KindInt},
		{Name: "shipdate", Type: value.KindText},
	})
}

// --- AC4: unknown table ---

func TestAddColumnUnknownTableFails(t *testing.T) {
	c := catalog.New()
	err := c.AddColumn("nope", catalog.Column{Name: "c", Type: value.KindBool})
	wantBindError(t, "AddColumn on missing table in empty catalog", err)
	if names := c.TableNames(); len(names) != 0 {
		t.Errorf("TableNames() = %v, want empty", names)
	}
	if _, err := c.Table("nope"); err == nil {
		t.Errorf("Table(nope) succeeded after failed AddColumn; no table should be created")
	}
}

func TestAddColumnUnknownTableLeavesOthersUnchanged(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", baseAB())
	err := c.AddColumn("u", catalog.Column{Name: "c", Type: value.KindBool})
	wantBindError(t, "AddColumn on missing table", err)
	if got := c.TableNames(); !equalStrings(got, []string{"t"}) {
		t.Errorf("TableNames() = %v, want [t]", got)
	}
	wantSchema(t, c, "t", "t", baseAB())
}

func TestAddColumnOnDroppedTableFails(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", baseAB())
	if err := c.DropTable("t"); err != nil {
		t.Fatalf("DropTable(t): unexpected error %v", err)
	}
	err := c.AddColumn("t", catalog.Column{Name: "c", Type: value.KindBool})
	wantBindError(t, "AddColumn on dropped table", err)
	if names := c.TableNames(); len(names) != 0 {
		t.Errorf("TableNames() = %v, want empty", names)
	}
}

// --- AC5: duplicate column name ---

func TestAddColumnDuplicateNameFails(t *testing.T) {
	cases := []struct {
		name string
		typ  value.Kind
	}{
		{"A", value.KindInt},  // first column, other case, same type
		{"a", value.KindBool}, // first column, exact case, other type
		{"B", value.KindText}, // last column
		{"b", value.KindInt},
	}
	for _, cs := range cases {
		c := catalog.New()
		mustCreate(t, c, "t", baseAB())
		err := c.AddColumn("t", catalog.Column{Name: cs.name, Type: cs.typ})
		wantExecError(t, "AddColumn duplicate "+cs.name, err)
		wantSchema(t, c, "t", "t", baseAB())
	}
}

func TestAddColumnDuplicateOfAddedColumnFails(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", baseAB())
	mustAdd(t, c, "t", catalog.Column{Name: "c", Type: value.KindBool})
	mustAdd(t, c, "t", catalog.Column{Name: "d", Type: value.KindInt})
	want := append(baseAB(),
		catalog.Column{Name: "c", Type: value.KindBool},
		catalog.Column{Name: "d", Type: value.KindInt})
	for _, dup := range []string{"C", "c", "D"} {
		err := c.AddColumn("T", catalog.Column{Name: dup, Type: value.KindText})
		wantExecError(t, "AddColumn duplicate of added column "+dup, err)
		wantSchema(t, c, "t", "t", want)
	}
}

func TestAddColumnAfterFailedAddStillWorks(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", baseAB())
	wantExecError(t, "AddColumn duplicate", c.AddColumn("t", catalog.Column{Name: "a", Type: value.KindInt}))
	wantTypeError(t, "AddColumn bad type", c.AddColumn("t", catalog.Column{Name: "x", Type: value.KindNull}))
	mustAdd(t, c, "t", catalog.Column{Name: "x", Type: value.KindInt})
	wantSchema(t, c, "t", "t", append(baseAB(), catalog.Column{Name: "x", Type: value.KindInt}))
}

// --- AC6: invalid type ---

func TestAddColumnInvalidTypeFails(t *testing.T) {
	for _, k := range []value.Kind{value.KindNull, value.Kind(4), value.Kind(99), value.Kind(-1)} {
		c := catalog.New()
		mustCreate(t, c, "t", baseAB())
		err := c.AddColumn("t", catalog.Column{Name: "c", Type: k})
		wantTypeError(t, "AddColumn with type "+k.String(), err)
		wantSchema(t, c, "t", "t", baseAB())
		if _, err := mustTable(t, c, "t").ColumnIndex("c"); err == nil {
			t.Errorf("type %v: column c exists after failed AddColumn", k)
		}
	}
}

// --- AC7: copy semantics ---

func TestTableHeldBeforeAddColumnIsUnchanged(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", baseAB())
	before := mustTable(t, c, "t")
	mustAdd(t, c, "t", catalog.Column{Name: "c", Type: value.KindBool})
	mustAdd(t, c, "t", catalog.Column{Name: "d", Type: value.KindInt})
	if !equalCols(before.Columns, baseAB()) {
		t.Errorf("held Table.Columns = %v after AddColumn, want %v", before.Columns, baseAB())
	}
	if _, err := before.ColumnIndex("c"); err == nil {
		t.Errorf("held Table resolves column c added later")
	}
}

func TestTableHeldBetweenAddsIsUnchanged(t *testing.T) {
	// Repeated appends may reuse spare slice capacity; a copy taken in
	// between must not see the later column.
	c := catalog.New()
	mustCreate(t, c, "t", baseAB())
	mustAdd(t, c, "t", catalog.Column{Name: "c", Type: value.KindBool})
	mid := mustTable(t, c, "t")
	midWant := append(baseAB(), catalog.Column{Name: "c", Type: value.KindBool})
	mustAdd(t, c, "t", catalog.Column{Name: "d", Type: value.KindInt})
	if !equalCols(mid.Columns, midWant) {
		t.Errorf("held Table.Columns = %v, want %v", mid.Columns, midWant)
	}
	// And appending to the held copy must not leak into the catalog.
	mid.Columns = append(mid.Columns, catalog.Column{Name: "zz", Type: value.KindText})
	wantSchema(t, c, "t", "t", append(midWant, catalog.Column{Name: "d", Type: value.KindInt}))
}

func TestModifyingTableAfterAddColumnDoesNotChangeSchema(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", baseAB())
	mustAdd(t, c, "t", catalog.Column{Name: "c", Type: value.KindBool})
	want := append(baseAB(), catalog.Column{Name: "c", Type: value.KindBool})

	got := mustTable(t, c, "t")
	got.Name = "other"
	got.Columns[0] = catalog.Column{Name: "zzz", Type: value.KindBool}
	got.Columns[2] = catalog.Column{Name: "yyy", Type: value.KindInt}
	got.Columns = append(got.Columns, catalog.Column{Name: "extra", Type: value.KindText})

	wantSchema(t, c, "t", "t", want)
	// A further add must still append right after c.
	mustAdd(t, c, "t", catalog.Column{Name: "d", Type: value.KindText})
	wantSchema(t, c, "t", "t", append(want, catalog.Column{Name: "d", Type: value.KindText}))
}

// --- AC8: other tables unchanged ---

func TestAddColumnLeavesOtherTablesUnchanged(t *testing.T) {
	c := catalog.New()
	other := []catalog.Column{{Name: "x", Type: value.KindText}, {Name: "y", Type: value.KindBool}}
	mustCreate(t, c, "t", baseAB())
	mustCreate(t, c, "t2", other)
	mustCreate(t, c, "u", baseAB()) // same columns as t
	mustAdd(t, c, "t", catalog.Column{Name: "c", Type: value.KindBool})
	wantSchema(t, c, "t", "t", append(baseAB(), catalog.Column{Name: "c", Type: value.KindBool}))
	wantSchema(t, c, "t2", "t2", other)
	wantSchema(t, c, "u", "u", baseAB())
	if got := c.TableNames(); !equalStrings(got, []string{"t", "t2", "u"}) {
		t.Errorf("TableNames() = %v, want [t t2 u]", got)
	}
	// The same column name may be added to another table independently.
	mustAdd(t, c, "u", catalog.Column{Name: "c", Type: value.KindInt})
	wantSchema(t, c, "u", "u", append(baseAB(), catalog.Column{Name: "c", Type: value.KindInt}))
	wantSchema(t, c, "t", "t", append(baseAB(), catalog.Column{Name: "c", Type: value.KindBool}))
}

// --- AC9: drop and recreate ---

func TestRecreateAfterAddColumnHasOnlyNewColumns(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", baseAB())
	mustAdd(t, c, "t", catalog.Column{Name: "c", Type: value.KindBool})
	if err := c.DropTable("t"); err != nil {
		t.Fatalf("DropTable(t): unexpected error %v", err)
	}
	mustCreate(t, c, "T", baseAB())
	wantSchema(t, c, "t", "t", baseAB())
	tbl := mustTable(t, c, "t")
	if _, err := tbl.ColumnIndex("c"); err == nil {
		t.Errorf("recreated table still has column c")
	}
	// The dropped column's name is free again.
	mustAdd(t, c, "t", catalog.Column{Name: "c", Type: value.KindText})
	wantSchema(t, c, "t", "t", append(baseAB(), catalog.Column{Name: "c", Type: value.KindText}))
}

func TestRecreateAfterAddColumnWithDifferentColumns(t *testing.T) {
	c := catalog.New()
	mustCreate(t, c, "t", baseAB())
	mustAdd(t, c, "t", catalog.Column{Name: "c", Type: value.KindBool})
	if err := c.DropTable("t"); err != nil {
		t.Fatalf("DropTable(t): unexpected error %v", err)
	}
	mustCreate(t, c, "t", []catalog.Column{{Name: "z", Type: value.KindInt}})
	wantSchema(t, c, "t", "t", []catalog.Column{{Name: "z", Type: value.KindInt}})
}
