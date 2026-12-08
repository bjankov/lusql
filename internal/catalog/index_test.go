package catalog_test

import (
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/value"
)

// Step 49: index definitions in the catalog, sharing the table namespace
// (D-33, D-39, D-43, D-46; Phase 6 conventions, names bullet).

// --- helpers ---

type errKind int

const (
	kindBind errKind = iota
	kindExec
	kindType
)

// wantErr checks err's kind with errors.As and its exact Error() text, which
// this step pins.
func wantErr(t *testing.T, what string, err error, kind errKind, msg string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: got nil error, want %q", what, msg)
		return
	}
	ok := false
	switch kind {
	case kindBind:
		var e *dberr.BindError
		ok = errors.As(err, &e)
	case kindExec:
		var e *dberr.ExecError
		ok = errors.As(err, &e)
	case kindType:
		var e *dberr.TypeError
		ok = errors.As(err, &e)
	}
	if !ok {
		t.Errorf("%s: got %v (%T), wrong error kind for %q", what, err, err, msg)
	}
	if err.Error() != msg {
		t.Errorf("%s: Error() = %q, want %q", what, err.Error(), msg)
	}
}

func usersCols() []catalog.Column {
	return []catalog.Column{
		{Name: "id", Type: value.KindInt},
		{Name: "name", Type: value.KindText},
		{Name: "age", Type: value.KindInt},
		{Name: "city_id", Type: value.KindInt},
	}
}

func citiesCols() []catalog.Column {
	return []catalog.Column{
		{Name: "id", Type: value.KindInt},
		{Name: "name", Type: value.KindText},
	}
}

// fixture returns a catalog holding users(id, name, age, city_id) and
// cities(id, name), without indexes.
func fixture(t *testing.T) *catalog.Catalog {
	t.Helper()
	c := catalog.New()
	mustCreate(t, c, "users", usersCols())
	mustCreate(t, c, "cities", citiesCols())
	return c
}

func mustIndex(t *testing.T, c *catalog.Catalog, ix catalog.Index) {
	t.Helper()
	if err := c.CreateIndex(ix); err != nil {
		t.Fatalf("CreateIndex(%+v): unexpected error %v", ix, err)
	}
}

func wantIndexes(t *testing.T, c *catalog.Catalog, table string, want []catalog.Index) {
	t.Helper()
	got, err := c.Indexes(table)
	if err != nil {
		t.Errorf("Indexes(%q): unexpected error %v", table, err)
		return
	}
	if len(got) != len(want) {
		t.Errorf("Indexes(%q) = %+v, want %+v", table, got, want)
		return
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Indexes(%q) = %+v, want %+v", table, got, want)
			return
		}
	}
}

func wantIndexDef(t *testing.T, c *catalog.Catalog, name string, want catalog.Index) {
	t.Helper()
	got, err := c.Index(name)
	if err != nil {
		t.Errorf("Index(%q): unexpected error %v", name, err)
		return
	}
	if got != want {
		t.Errorf("Index(%q) = %+v, want %+v", name, got, want)
	}
}

func wantNoIndex(t *testing.T, c *catalog.Catalog, name string) {
	t.Helper()
	_, err := c.Index(name)
	wantErr(t, "Index("+name+")", err, kindBind,
		fmt.Sprintf("bind error: index %q does not exist", strings.ToLower(name)))
}

func wantTableNames(t *testing.T, c *catalog.Catalog, want []string) {
	t.Helper()
	if got := c.TableNames(); !equalStrings(got, want) {
		t.Errorf("TableNames() = %v, want %v", got, want)
	}
}

var (
	ixUsersID   = catalog.Index{Name: "idx_users_id", Table: "users", Column: "id", Method: catalog.IndexHash}
	ixUsersAge  = catalog.Index{Name: "idx_users_age", Table: "users", Column: "age", Method: catalog.IndexBTree}
	ixCitiesID  = catalog.Index{Name: "idx_cities_id", Table: "cities", Column: "id", Method: catalog.IndexBTree}
	errIxExists = `exec error: index "idx_users_id" already exists`
)

// indexedFixture: users with idx_users_id (HASH) then idx_users_age (BTREE),
// cities with idx_cities_id (BTREE).
func indexedFixture(t *testing.T) *catalog.Catalog {
	t.Helper()
	c := fixture(t)
	mustIndex(t, c, ixUsersID)
	mustIndex(t, c, ixUsersAge)
	mustIndex(t, c, ixCitiesID)
	return c
}

// wantIndexedFixture checks that indexedFixture's state is intact.
func wantIndexedFixture(t *testing.T, c *catalog.Catalog) {
	t.Helper()
	wantIndexes(t, c, "users", []catalog.Index{ixUsersID, ixUsersAge})
	wantIndexes(t, c, "cities", []catalog.Index{ixCitiesID})
	wantIndexDef(t, c, "idx_users_id", ixUsersID)
	wantIndexDef(t, c, "idx_users_age", ixUsersAge)
	wantIndexDef(t, c, "idx_cities_id", ixCitiesID)
	wantTableNames(t, c, []string{"cities", "users"})
}

// --- AC1: create, fold to lowercase, list in creation order ---

func TestCreateIndexFoldsNamesAndIsFound(t *testing.T) {
	c := fixture(t)
	err := c.CreateIndex(catalog.Index{Name: "IDX_Users_Id", Table: "Users", Column: "ID", Method: catalog.IndexHash})
	if err != nil {
		t.Fatalf("CreateIndex: unexpected error %v", err)
	}
	wantIndexes(t, c, "USERS", []catalog.Index{ixUsersID})
	wantIndexes(t, c, "users", []catalog.Index{ixUsersID})
	wantIndexDef(t, c, "Idx_Users_Id", ixUsersID)
	wantIndexDef(t, c, "idx_users_id", ixUsersID)

	mustIndex(t, c, catalog.Index{Name: "idx_users_age", Table: "users", Column: "age", Method: catalog.IndexBTree})
	wantIndexes(t, c, "Users", []catalog.Index{ixUsersID, ixUsersAge})
	wantIndexDef(t, c, "IDX_USERS_AGE", ixUsersAge)
	wantIndexDef(t, c, "idx_users_id", ixUsersID)
	// Indexes are not tables.
	wantTableNames(t, c, []string{"cities", "users"})
}

func TestCreateIndexDoesNotChangeTableSchema(t *testing.T) {
	c := fixture(t)
	mustIndex(t, c, ixUsersID)
	wantSchema(t, c, "users", "users", usersCols())
	wantSchema(t, c, "cities", "cities", citiesCols())
}

// --- AC2: several indexes on one column; per-table lists ---

func TestSeveralIndexesOnOneColumnInCreationOrder(t *testing.T) {
	c := fixture(t)
	// Names deliberately not in alphabetical order of creation.
	a := catalog.Index{Name: "z_hash", Table: "users", Column: "age", Method: catalog.IndexHash}
	b := catalog.Index{Name: "a_hash", Table: "users", Column: "age", Method: catalog.IndexHash}
	other := catalog.Index{Name: "m_cities", Table: "cities", Column: "name", Method: catalog.IndexHash}
	d := catalog.Index{Name: "b_btree", Table: "users", Column: "age", Method: catalog.IndexBTree}
	mustIndex(t, c, a)
	mustIndex(t, c, b)
	mustIndex(t, c, other)
	mustIndex(t, c, d)
	wantIndexes(t, c, "users", []catalog.Index{a, b, d})
	wantIndexes(t, c, "cities", []catalog.Index{other})
	wantIndexDef(t, c, "z_hash", a)
	wantIndexDef(t, c, "a_hash", b)
	wantIndexDef(t, c, "b_btree", d)
	wantIndexDef(t, c, "m_cities", other)
}

func TestIndexesOfOtherTablesDoNotAppear(t *testing.T) {
	c := fixture(t)
	mustCreate(t, c, "orders", []catalog.Column{{Name: "id", Type: value.KindInt}})
	mustIndex(t, c, ixCitiesID)
	wantIndexes(t, c, "users", nil)
	mustIndex(t, c, ixUsersID)
	wantIndexes(t, c, "users", []catalog.Index{ixUsersID})
	wantIndexes(t, c, "cities", []catalog.Index{ixCitiesID})
	wantIndexes(t, c, "orders", nil)
}

// --- AC3: single faults, nothing stored, name stays free ---

func TestCreateIndexMissingTable(t *testing.T) {
	c := indexedFixture(t)
	for _, tbl := range []string{"nope", "NOPE"} {
		err := c.CreateIndex(catalog.Index{Name: "idx_new", Table: tbl, Column: "id", Method: catalog.IndexHash})
		wantErr(t, "CreateIndex on "+tbl, err, kindBind, `bind error: table "nope" does not exist`)
	}
	wantIndexedFixture(t, c)
	wantNoIndex(t, c, "idx_new")
	// The name that failed is free.
	ix := catalog.Index{Name: "idx_new", Table: "cities", Column: "name", Method: catalog.IndexHash}
	mustIndex(t, c, ix)
	wantIndexes(t, c, "cities", []catalog.Index{ixCitiesID, ix})
}

func TestCreateIndexOnIndexNameAsTable(t *testing.T) {
	c := indexedFixture(t)
	err := c.CreateIndex(catalog.Index{Name: "idx_new", Table: "IDX_Users_Id", Column: "id", Method: catalog.IndexHash})
	wantErr(t, "CreateIndex on an index name", err, kindBind, `bind error: table "idx_users_id" does not exist`)
	wantIndexedFixture(t, c)
	wantNoIndex(t, c, "idx_new")
}

func TestCreateIndexMissingColumn(t *testing.T) {
	c := indexedFixture(t)
	for _, col := range []string{"nope", "NOPE", "Nope"} {
		err := c.CreateIndex(catalog.Index{Name: "idx_new", Table: "users", Column: col, Method: catalog.IndexBTree})
		wantErr(t, "CreateIndex on column "+col, err, kindBind, `bind error: column "nope" does not exist`)
	}
	// A column of another table is not a column of this one.
	err := c.CreateIndex(catalog.Index{Name: "idx_new", Table: "cities", Column: "age", Method: catalog.IndexBTree})
	wantErr(t, "CreateIndex on another table's column", err, kindBind, `bind error: column "age" does not exist`)
	wantIndexedFixture(t, c)
	wantNoIndex(t, c, "idx_new")
	// The failed name is free for an index and for a table.
	mustCreate(t, c, "IDX_NEW", []catalog.Column{{Name: "x", Type: value.KindInt}})
	wantTableNames(t, c, []string{"cities", "idx_new", "users"})
}

func TestCreateIndexNameOfExistingIndexAnyCaseAnyTable(t *testing.T) {
	c := indexedFixture(t)
	tries := []catalog.Index{
		{Name: "idx_users_id", Table: "users", Column: "id", Method: catalog.IndexHash},    // identical
		{Name: "IDX_USERS_ID", Table: "users", Column: "name", Method: catalog.IndexBTree}, // other case, column, method
		{Name: "Idx_Users_Id", Table: "cities", Column: "id", Method: catalog.IndexHash},   // other table
	}
	for _, ix := range tries {
		wantErr(t, fmt.Sprintf("CreateIndex(%+v)", ix), c.CreateIndex(ix), kindExec, errIxExists)
	}
	wantIndexedFixture(t, c)
	// The other fixture indexes collide as well, on any table.
	err := c.CreateIndex(catalog.Index{Name: "IDX_CITIES_ID", Table: "users", Column: "age", Method: catalog.IndexHash})
	wantErr(t, "CreateIndex idx_cities_id on users", err, kindExec, `exec error: index "idx_cities_id" already exists`)
	wantIndexedFixture(t, c)
}

func TestCreateIndexNameOfExistingTable(t *testing.T) {
	c := indexedFixture(t)
	for _, name := range []string{"cities", "CITIES", "Cities"} {
		err := c.CreateIndex(catalog.Index{Name: name, Table: "users", Column: "id", Method: catalog.IndexHash})
		wantErr(t, "CreateIndex named "+name, err, kindExec, `exec error: table "cities" already exists`)
	}
	// Its own table's name too.
	err := c.CreateIndex(catalog.Index{Name: "Users", Table: "users", Column: "id", Method: catalog.IndexBTree})
	wantErr(t, "CreateIndex named users", err, kindExec, `exec error: table "users" already exists`)
	wantIndexedFixture(t, c)
	wantNoIndex(t, c, "cities")
	wantNoIndex(t, c, "users")
	wantSchema(t, c, "cities", "cities", citiesCols())
}

func TestCreateIndexUnknownMethod(t *testing.T) {
	c := indexedFixture(t)
	for _, m := range []catalog.IndexMethod{2, 7, -1} {
		err := c.CreateIndex(catalog.Index{Name: "idx_new", Table: "users", Column: "id", Method: m})
		wantErr(t, fmt.Sprintf("CreateIndex method %d", int(m)), err, kindExec,
			fmt.Sprintf("exec error: unknown index method %d", int(m)))
	}
	wantIndexedFixture(t, c)
	wantNoIndex(t, c, "idx_new")
}

func TestCreateIndexAcceptsBothMethods(t *testing.T) {
	c := fixture(t)
	h := catalog.Index{Name: "h", Table: "cities", Column: "name", Method: catalog.IndexHash}
	b := catalog.Index{Name: "b", Table: "cities", Column: "name", Method: catalog.IndexBTree}
	mustIndex(t, c, h)
	mustIndex(t, c, b)
	wantIndexes(t, c, "cities", []catalog.Index{h, b})
}

// --- AC4: fault order method, table, column, name ---

func TestCreateIndexFaultOrder(t *testing.T) {
	cases := []struct {
		ix   catalog.Index
		kind errKind
		msg  string
	}{
		// method before table
		{catalog.Index{Name: "idx_new", Table: "nope", Column: "id", Method: 7}, kindExec, "exec error: unknown index method 7"},
		// method before everything else
		{catalog.Index{Name: "idx_users_id", Table: "users", Column: "nope", Method: 7}, kindExec, "exec error: unknown index method 7"},
		{catalog.Index{Name: "cities", Table: "users", Column: "id", Method: 7}, kindExec, "exec error: unknown index method 7"},
		{catalog.Index{Name: "idx_users_id", Table: "users", Column: "id", Method: 7}, kindExec, "exec error: unknown index method 7"},
		// table before name
		{catalog.Index{Name: "cities", Table: "nope", Column: "id", Method: catalog.IndexHash}, kindBind, `bind error: table "nope" does not exist`},
		{catalog.Index{Name: "idx_users_id", Table: "nope", Column: "id", Method: catalog.IndexHash}, kindBind, `bind error: table "nope" does not exist`},
		// table before column
		{catalog.Index{Name: "idx_new", Table: "nope", Column: "nope2", Method: catalog.IndexBTree}, kindBind, `bind error: table "nope" does not exist`},
		// column before name
		{catalog.Index{Name: "idx_users_id", Table: "users", Column: "nope", Method: catalog.IndexBTree}, kindBind, `bind error: column "nope" does not exist`},
		{catalog.Index{Name: "cities", Table: "users", Column: "nope", Method: catalog.IndexHash}, kindBind, `bind error: column "nope" does not exist`},
	}
	for _, cs := range cases {
		c := indexedFixture(t)
		wantErr(t, fmt.Sprintf("CreateIndex(%+v)", cs.ix), c.CreateIndex(cs.ix), cs.kind, cs.msg)
		wantIndexedFixture(t, c)
	}
}

// --- AC5: CreateTable with an index's name ---

func TestCreateTableWithIndexNameFails(t *testing.T) {
	cases := []struct {
		label string
		name  string
		cols  []catalog.Column
	}{
		{"valid columns", "idx_users_id", []catalog.Column{{Name: "x", Type: value.KindInt}}},
		{"upper case", "IDX_USERS_ID", []catalog.Column{{Name: "x", Type: value.KindInt}}},
		{"mixed case", "Idx_Users_Id", usersCols()},
		{"nil columns", "idx_users_id", nil},
		{"empty columns", "IDX_Users_ID", []catalog.Column{}},
		{"repeated column", "idx_users_id", []catalog.Column{{Name: "a", Type: value.KindInt}, {Name: "A", Type: value.KindText}}},
		{"invalid type", "idx_users_id", []catalog.Column{{Name: "a", Type: value.KindNull}}},
	}
	for _, cs := range cases {
		c := indexedFixture(t)
		err := c.CreateTable(cs.name, cs.cols)
		wantErr(t, "CreateTable "+cs.label, err, kindExec, errIxExists)
		wantIndexedFixture(t, c)
		_, err = c.Table("idx_users_id")
		wantErr(t, "Table(idx_users_id) after "+cs.label, err, kindBind, `bind error: table "idx_users_id" does not exist`)
	}
}

func TestCreateTableWithOtherNameStillWorksBesideIndexes(t *testing.T) {
	c := indexedFixture(t)
	// A prefix or extension of an index name is a different name.
	mustCreate(t, c, "idx_users", []catalog.Column{{Name: "x", Type: value.KindInt}})
	mustCreate(t, c, "idx_users_id2", []catalog.Column{{Name: "x", Type: value.KindInt}})
	wantTableNames(t, c, []string{"cities", "idx_users", "idx_users_id2", "users"})
	wantIndexes(t, c, "idx_users", nil)
	wantIndexDef(t, c, "idx_users_id", ixUsersID)
}

func TestCreateTableExistingTableErrorUnchanged(t *testing.T) {
	c := indexedFixture(t)
	err := c.CreateTable("USERS", []catalog.Column{{Name: "x", Type: value.KindInt}})
	wantErr(t, "CreateTable users", err, kindExec, `exec error: table "users" already exists`)
	wantIndexedFixture(t, c)
}

// --- AC6: DropTable drops the table's indexes ---

func TestDropTableDropsItsIndexes(t *testing.T) {
	c := indexedFixture(t)
	if err := c.DropTable("Users"); err != nil {
		t.Fatalf("DropTable(Users): unexpected error %v", err)
	}
	wantNoIndex(t, c, "idx_users_id")
	wantNoIndex(t, c, "idx_users_age")
	wantNoIndex(t, c, "IDX_USERS_AGE")
	wantIndexes(t, c, "cities", []catalog.Index{ixCitiesID})
	wantIndexDef(t, c, "idx_cities_id", ixCitiesID)
	wantTableNames(t, c, []string{"cities"})
	_, err := c.Indexes("users")
	wantErr(t, "Indexes(users) after drop", err, kindBind, `bind error: table "users" does not exist`)
}

func TestDroppedIndexNamesAreFree(t *testing.T) {
	c := indexedFixture(t)
	if err := c.DropTable("users"); err != nil {
		t.Fatalf("DropTable(users): unexpected error %v", err)
	}
	// One name reused for an index on another table...
	moved := catalog.Index{Name: "idx_users_id", Table: "cities", Column: "name", Method: catalog.IndexBTree}
	mustIndex(t, c, catalog.Index{Name: "IDX_USERS_ID", Table: "Cities", Column: "Name", Method: catalog.IndexBTree})
	wantIndexes(t, c, "cities", []catalog.Index{ixCitiesID, moved})
	wantIndexDef(t, c, "idx_users_id", moved)
	// ...and the other for a table.
	mustCreate(t, c, "Idx_Users_Age", []catalog.Column{{Name: "x", Type: value.KindInt}})
	wantTableNames(t, c, []string{"cities", "idx_users_age"})
	wantIndexes(t, c, "idx_users_age", nil)
	wantNoIndex(t, c, "idx_users_age")
}

func TestRecreatedTableHasNoIndexes(t *testing.T) {
	c := indexedFixture(t)
	if err := c.DropTable("users"); err != nil {
		t.Fatalf("DropTable(users): unexpected error %v", err)
	}
	mustCreate(t, c, "USERS", usersCols())
	wantIndexes(t, c, "users", nil)
	wantNoIndex(t, c, "idx_users_id")
	wantNoIndex(t, c, "idx_users_age")
	wantIndexes(t, c, "cities", []catalog.Index{ixCitiesID})
	// The recreated table gets new indexes in their own order.
	mustIndex(t, c, ixUsersAge)
	mustIndex(t, c, ixUsersID)
	wantIndexes(t, c, "users", []catalog.Index{ixUsersAge, ixUsersID})
}

func TestDropOtherTableKeepsIndexes(t *testing.T) {
	c := indexedFixture(t)
	if err := c.DropTable("cities"); err != nil {
		t.Fatalf("DropTable(cities): unexpected error %v", err)
	}
	wantIndexes(t, c, "users", []catalog.Index{ixUsersID, ixUsersAge})
	wantIndexDef(t, c, "idx_users_id", ixUsersID)
	wantIndexDef(t, c, "idx_users_age", ixUsersAge)
	wantNoIndex(t, c, "idx_cities_id")
}

func TestDropTableNamedLikeColumnOfIndexedTable(t *testing.T) {
	// Indexes are dropped by their table, not by a name that equals their
	// column or their own name.
	c := indexedFixture(t)
	mustCreate(t, c, "id", []catalog.Column{{Name: "x", Type: value.KindInt}})
	if err := c.DropTable("id"); err != nil {
		t.Fatalf("DropTable(id): unexpected error %v", err)
	}
	wantIndexedFixture(t, c)
}

// --- AC7: an index's name is not a table ---

func TestIndexNameIsNotATable(t *testing.T) {
	want := `bind error: table "idx_users_id" does not exist`
	for _, name := range []string{"idx_users_id", "IDX_Users_Id"} {
		c := indexedFixture(t)
		wantErr(t, "DropTable("+name+")", c.DropTable(name), kindBind, want)
		_, err := c.Table(name)
		wantErr(t, "Table("+name+")", err, kindBind, want)
		err = c.AddColumn(name, catalog.Column{Name: "x", Type: value.KindInt})
		wantErr(t, "AddColumn("+name+")", err, kindBind, want)
		_, err = c.Indexes(name)
		wantErr(t, "Indexes("+name+")", err, kindBind, want)
		wantIndexedFixture(t, c)
	}
}

// --- AC8: AddColumn leaves indexes alone ---

func TestAddColumnLeavesIndexesAlone(t *testing.T) {
	c := indexedFixture(t)
	mustAdd(t, c, "Users", catalog.Column{Name: "Email", Type: value.KindText})
	wantIndexedFixture(t, c)
	email := catalog.Index{Name: "idx_users_email", Table: "users", Column: "email", Method: catalog.IndexHash}
	mustIndex(t, c, catalog.Index{Name: "idx_users_email", Table: "users", Column: "EMAIL", Method: catalog.IndexHash})
	wantIndexes(t, c, "users", []catalog.Index{ixUsersID, ixUsersAge, email})
	wantIndexDef(t, c, "idx_users_email", email)
}

func TestAddColumnNamedLikeIndexIsFine(t *testing.T) {
	// Columns are not in the table/index namespace.
	c := indexedFixture(t)
	mustAdd(t, c, "cities", catalog.Column{Name: "idx_users_id", Type: value.KindInt})
	ix := catalog.Index{Name: "idx_x", Table: "cities", Column: "idx_users_id", Method: catalog.IndexBTree}
	mustIndex(t, c, ix)
	wantIndexes(t, c, "cities", []catalog.Index{ixCitiesID, ix})
	wantIndexDef(t, c, "idx_users_id", ixUsersID)
}

func TestFailedAddColumnLeavesIndexesAlone(t *testing.T) {
	c := indexedFixture(t)
	err := c.AddColumn("users", catalog.Column{Name: "AGE", Type: value.KindInt})
	wantErr(t, "AddColumn duplicate", err, kindExec, `exec error: column "age" of table "users" already exists`)
	wantIndexedFixture(t, c)
}

// --- AC9: lookups and copies ---

func TestIndexesMissingTable(t *testing.T) {
	c := indexedFixture(t)
	for _, name := range []string{"nope", "NOPE"} {
		_, err := c.Indexes(name)
		wantErr(t, "Indexes("+name+")", err, kindBind, `bind error: table "nope" does not exist`)
	}
	_, err := catalog.New().Indexes("nope")
	wantErr(t, "Indexes(nope) on empty catalog", err, kindBind, `bind error: table "nope" does not exist`)
}

func TestIndexesOfTableWithoutIndexes(t *testing.T) {
	c := fixture(t)
	got, err := c.Indexes("users")
	if err != nil {
		t.Fatalf("Indexes(users): unexpected error %v", err)
	}
	if len(got) != 0 {
		t.Errorf("Indexes(users) = %+v, want len 0", got)
	}
	mustIndex(t, c, ixCitiesID)
	got, err = c.Indexes("USERS")
	if err != nil || len(got) != 0 {
		t.Errorf("Indexes(USERS) = %+v, %v, want len 0 and nil", got, err)
	}
}

func TestIndexMissing(t *testing.T) {
	wantNoIndex(t, catalog.New(), "nope")
	c := indexedFixture(t)
	wantNoIndex(t, c, "nope")
	wantNoIndex(t, c, "NOPE")
	// A table's name is not an index's.
	wantNoIndex(t, c, "users")
	// Nor is a prefix of an index name.
	wantNoIndex(t, c, "idx_users")
}

func TestChangingReturnedIndexesDoesNotChangeCatalog(t *testing.T) {
	c := indexedFixture(t)
	got, err := c.Indexes("users")
	if err != nil {
		t.Fatalf("Indexes(users): %v", err)
	}
	got[0].Name = "hacked"
	got[0].Method = catalog.IndexBTree
	got[1] = catalog.Index{Name: "other", Table: "cities", Column: "x", Method: catalog.IndexHash}
	got = append(got, catalog.Index{Name: "extra", Table: "users", Column: "id"})
	_ = got
	wantIndexedFixture(t, c)
	wantNoIndex(t, c, "hacked")
	wantNoIndex(t, c, "extra")

	// A slice held from before a later CreateIndex: appending to it must not
	// reach the catalog, and the catalog's next index lands after the others.
	held, _ := c.Indexes("cities")
	held = append(held, catalog.Index{Name: "ghost", Table: "cities", Column: "id"})
	_ = held
	nx := catalog.Index{Name: "idx_cities_name", Table: "cities", Column: "name", Method: catalog.IndexHash}
	mustIndex(t, c, nx)
	wantIndexes(t, c, "cities", []catalog.Index{ixCitiesID, nx})
	again, _ := c.Indexes("cities")
	again[1].Column = "id"
	wantIndexes(t, c, "cities", []catalog.Index{ixCitiesID, nx})
	wantNoIndex(t, c, "ghost")
}

func TestChangingReturnedIndexDoesNotChangeCatalog(t *testing.T) {
	c := indexedFixture(t)
	got, err := c.Index("idx_users_id")
	if err != nil {
		t.Fatalf("Index: %v", err)
	}
	got.Name = "hacked"
	got.Table = "cities"
	got.Column = "name"
	got.Method = catalog.IndexBTree
	wantIndexedFixture(t, c)
}

func TestChangingCreateIndexArgumentAfterwardsDoesNotChangeCatalog(t *testing.T) {
	c := fixture(t)
	ix := catalog.Index{Name: "idx_users_id", Table: "users", Column: "id", Method: catalog.IndexHash}
	mustIndex(t, c, ix)
	ix.Name = "changed"
	ix.Column = "age"
	wantIndexDef(t, c, "idx_users_id", ixUsersID)
	wantIndexes(t, c, "users", []catalog.Index{ixUsersID})
}

// --- AC10: IndexMethod ---

func TestIndexMethodValues(t *testing.T) {
	if catalog.IndexHash != 0 {
		t.Errorf("IndexHash = %d, want 0", int(catalog.IndexHash))
	}
	if catalog.IndexBTree != 1 {
		t.Errorf("IndexBTree = %d, want 1", int(catalog.IndexBTree))
	}
	cases := []struct {
		m    catalog.IndexMethod
		want string
	}{
		{catalog.IndexHash, "HASH"},
		{catalog.IndexBTree, "BTREE"},
		{catalog.IndexMethod(7), "IndexMethod(7)"},
		{catalog.IndexMethod(2), "IndexMethod(2)"},
	}
	for _, cs := range cases {
		if got := cs.m.String(); got != cs.want {
			t.Errorf("IndexMethod(%d).String() = %q, want %q", int(cs.m), got, cs.want)
		}
	}
	// The zero value of Index is a hash index.
	if (catalog.Index{}).Method != catalog.IndexHash {
		t.Errorf("zero Index has Method %v, want HASH", (catalog.Index{}).Method)
	}
}

// --- AC11: seeded random calls against a model ---

type modelCatalog struct {
	tables  map[string][]string // table -> lowercase column names
	indexes []catalog.Index     // creation order, all tables
}

func (m *modelCatalog) indexByName(name string) (catalog.Index, bool) {
	for _, ix := range m.indexes {
		if ix.Name == name {
			return ix, true
		}
	}
	return catalog.Index{}, false
}

type modelErr struct {
	kind errKind
	msg  string
}

func bindE(format string, a ...any) *modelErr {
	return &modelErr{kindBind, "bind error: " + fmt.Sprintf(format, a...)}
}

func execE(format string, a ...any) *modelErr {
	return &modelErr{kindExec, "exec error: " + fmt.Sprintf(format, a...)}
}

func (m *modelCatalog) createTable(name string, cols []catalog.Column) *modelErr {
	key := strings.ToLower(name)
	if _, ok := m.tables[key]; ok {
		return execE("table %q already exists", key)
	}
	if _, ok := m.indexByName(key); ok {
		return execE("index %q already exists", key)
	}
	var names []string
	for _, col := range cols {
		cn := strings.ToLower(col.Name)
		if slices.Contains(names, cn) {
			return execE("column %q specified more than once in table %q", cn, key)
		}
		names = append(names, cn)
	}
	m.tables[key] = names
	return nil
}

func (m *modelCatalog) dropTable(name string) *modelErr {
	key := strings.ToLower(name)
	if _, ok := m.tables[key]; !ok {
		return bindE("table %q does not exist", key)
	}
	delete(m.tables, key)
	kept := m.indexes[:0:0]
	for _, ix := range m.indexes {
		if ix.Table != key {
			kept = append(kept, ix)
		}
	}
	m.indexes = kept
	return nil
}

func (m *modelCatalog) addColumn(table string, col catalog.Column) *modelErr {
	key := strings.ToLower(table)
	cols, ok := m.tables[key]
	if !ok {
		return bindE("table %q does not exist", key)
	}
	cn := strings.ToLower(col.Name)
	if slices.Contains(cols, cn) {
		return execE("column %q of table %q already exists", cn, key)
	}
	m.tables[key] = append(slices.Clone(cols), cn)
	return nil
}

func (m *modelCatalog) createIndex(ix catalog.Index) *modelErr {
	if ix.Method != catalog.IndexHash && ix.Method != catalog.IndexBTree {
		return execE("unknown index method %d", int(ix.Method))
	}
	tbl := strings.ToLower(ix.Table)
	cols, ok := m.tables[tbl]
	if !ok {
		return bindE("table %q does not exist", tbl)
	}
	col := strings.ToLower(ix.Column)
	if !slices.Contains(cols, col) {
		return bindE("column %q does not exist", col)
	}
	name := strings.ToLower(ix.Name)
	if _, ok := m.indexByName(name); ok {
		return execE("index %q already exists", name)
	}
	if _, ok := m.tables[name]; ok {
		return execE("table %q already exists", name)
	}
	m.indexes = append(m.indexes, catalog.Index{Name: name, Table: tbl, Column: col, Method: ix.Method})
	return nil
}

func randCase(r *rand.Rand, s string) string {
	b := []byte(s)
	for i := range b {
		if r.Intn(2) == 0 {
			b[i] = byte(strings.ToUpper(string(b[i]))[0])
		}
	}
	return string(b)
}

func checkCall(t *testing.T, step int, what string, got error, want *modelErr) bool {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Errorf("call %d %s: got error %v, want nil", step, what, got)
			return false
		}
		return true
	}
	if got == nil {
		t.Errorf("call %d %s: got nil, want %q", step, what, want.msg)
		return false
	}
	wantErr(t, fmt.Sprintf("call %d %s", step, what), got, want.kind, want.msg)
	return !t.Failed()
}

func checkState(t *testing.T, step int, r *rand.Rand, c *catalog.Catalog, m *modelCatalog, pool []string) bool {
	t.Helper()
	ok := true
	wantNames := make([]string, 0, len(m.tables))
	for k := range m.tables {
		wantNames = append(wantNames, k)
	}
	slices.Sort(wantNames)
	if got := c.TableNames(); !equalStrings(got, wantNames) {
		t.Errorf("call %d: TableNames() = %v, want %v", step, got, wantNames)
		ok = false
	}
	for _, p := range pool {
		q := randCase(r, p)
		// Indexes
		got, err := c.Indexes(q)
		if _, exists := m.tables[p]; !exists {
			if err == nil {
				t.Errorf("call %d: Indexes(%q) = %+v, nil; want table error", step, q, got)
				ok = false
			} else if err.Error() != fmt.Sprintf("bind error: table %q does not exist", p) {
				t.Errorf("call %d: Indexes(%q) error %q", step, q, err.Error())
				ok = false
			} else {
				var be *dberr.BindError
				if !errors.As(err, &be) {
					t.Errorf("call %d: Indexes(%q) error %T, want BindError", step, q, err)
					ok = false
				}
			}
		} else {
			var want []catalog.Index
			for _, ix := range m.indexes {
				if ix.Table == p {
					want = append(want, ix)
				}
			}
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("call %d: Indexes(%q) = %+v, %v; want %+v", step, q, got, err, want)
				ok = false
			}
		}
		// Index
		ix, err := c.Index(q)
		if want, exists := m.indexByName(p); exists {
			if err != nil || ix != want {
				t.Errorf("call %d: Index(%q) = %+v, %v; want %+v", step, q, ix, err, want)
				ok = false
			}
		} else {
			var be *dberr.BindError
			if err == nil || !errors.As(err, &be) || err.Error() != fmt.Sprintf("bind error: index %q does not exist", p) {
				t.Errorf("call %d: Index(%q) = %+v, %v; want index bind error", step, q, ix, err)
				ok = false
			}
		}
	}
	return ok
}

func TestRandomCallsMatchModel(t *testing.T) {
	pool := []string{"a", "b", "c", "ab", "ix", "t"}
	for _, seed := range []int64{1, 49, 2026} {
		r := rand.New(rand.NewSource(seed))
		c := catalog.New()
		m := &modelCatalog{tables: map[string][]string{}}
		pick := func() string { return randCase(r, pool[r.Intn(len(pool))]) }
		kinds := []value.Kind{value.KindInt, value.KindText, value.KindBool}
		// seen counts outcomes, so a weak mix fails loudly instead of
		// silently testing little.
		seen := map[string]int{}
		for step := 0; step < 3000; step++ {
			var what, op string
			var got error
			var want *modelErr
			switch n := r.Intn(20); {
			case n < 4:
				op = "CreateTable"
				name := pick()
				cols := make([]catalog.Column, 1+r.Intn(3))
				for i := range cols {
					cols[i] = catalog.Column{Name: pick(), Type: kinds[r.Intn(3)]}
				}
				what = fmt.Sprintf("CreateTable(%q, %v)", name, cols)
				got = c.CreateTable(name, cols)
				want = m.createTable(name, cols)
			case n < 7:
				op = "DropTable"
				name := pick()
				if _, ok := m.tables[strings.ToLower(name)]; ok {
					for _, ix := range m.indexes {
						if ix.Table == strings.ToLower(name) {
							seen["drop with indexes"]++
							break
						}
					}
				}
				what = fmt.Sprintf("DropTable(%q)", name)
				got = c.DropTable(name)
				want = m.dropTable(name)
			case n < 9:
				op = "AddColumn"
				table := pick()
				col := catalog.Column{Name: pick(), Type: kinds[r.Intn(3)]}
				what = fmt.Sprintf("AddColumn(%q, %v)", table, col)
				got = c.AddColumn(table, col)
				want = m.addColumn(table, col)
			default:
				op = "CreateIndex"
				method := catalog.IndexMethod(r.Intn(2))
				if r.Intn(15) == 0 {
					method = []catalog.IndexMethod{2, 7, -1}[r.Intn(3)]
				}
				ix := catalog.Index{Name: pick(), Table: pick(), Column: pick(), Method: method}
				what = fmt.Sprintf("CreateIndex(%+v)", ix)
				got = c.CreateIndex(ix)
				want = m.createIndex(ix)
			}
			if want == nil {
				seen[op+" ok"]++
			} else {
				msg := want.msg
				if i := strings.Index(msg, `"`); i >= 0 {
					msg = msg[:i]
				}
				seen[op+" "+msg]++
			}
			if !checkCall(t, step, fmt.Sprintf("seed %d %s", seed, what), got, want) {
				return
			}
			if !checkState(t, step, r, c, m, pool) {
				t.Logf("seed %d: diverged after call %d %s", seed, step, what)
				return
			}
		}
		for _, k := range []string{
			"CreateTable ok", "CreateTable exec error: table ", "CreateTable exec error: index ",
			"CreateTable exec error: column ",
			"DropTable ok", "DropTable bind error: table ", "drop with indexes",
			"AddColumn ok", "AddColumn bind error: table ", "AddColumn exec error: column ",
			"CreateIndex ok", "CreateIndex exec error: unknown index method -1",
			"CreateIndex bind error: table ", "CreateIndex bind error: column ",
			"CreateIndex exec error: index ", "CreateIndex exec error: table ",
		} {
			if seen[k] == 0 {
				t.Errorf("seed %d: outcome %q never happened; the random mix is too weak (%v)", seed, k, seen)
			}
		}
		if testing.Verbose() {
			t.Logf("seed %d outcomes: %v", seed, seen)
		}
	}
}
