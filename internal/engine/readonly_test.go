package engine_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 72: engine.OpenReadOnly, a database opened without changing a byte of
// it (D-47, D-48, D-40, D-46, D-41; Phase 8 conventions).
//
// A directory is snapshotted as dir's own mode and modification time, its
// full entry list, and each entry's mode, modification time and bytes, so
// creating (even then deleting) a file in dir, or opening one in a way that
// touches it, fails the comparison.
//
// The scratch directory's location is unspecified. Tests that check it is
// removed point TMPDIR at a new empty directory of their own (os.MkdirTemp
// with dir "" uses it) and require it to be empty again after Close or a
// failed OpenReadOnly. A scratch directory made elsewhere isn't checked.
// Those tests call t.TempDir before setting TMPDIR, so the test's own temp
// root stays outside it, and they get the shared crash fixture first.

// --- helpers ----------------------------------------------------------------

const (
	roReadOnlyMsg      = "exec error: read-only database"
	roRecoveryPrefix   = "exec error: needs recovery: "
	roRecoverySuffix   = "; open it once with lusql"
	roLockedText       = "database is locked"
	roCatalogFileName  = "catalog"
	roCatalogTmpName   = "catalog.tmp"
	roWalFileName      = "wal"
	roNoWriteDirMode   = 0o555
	roNoWriteFileMode  = 0o444
	roRestoreDirMode   = 0o755
	roRestoreFileMode  = 0o644
	roConcurrentFrames = 16
)

// roOpen opens dir read-only, requiring success; the engine is closed when
// the test ends if the test hasn't closed it.
func roOpen(t *testing.T, dir string, frames int) *engine.Engine {
	t.Helper()
	e, err := engine.OpenReadOnly(dir, engine.Options{PoolFrames: frames})
	if err != nil {
		t.Fatalf("OpenReadOnly(%q, %d): %v", dir, frames, err)
	}
	if e == nil {
		t.Fatalf("OpenReadOnly(%q, %d) returned a nil engine and no error", dir, frames)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

// roEntry is one directory entry's (or the directory's own) metadata and,
// for a regular file, its bytes.
type roEntry struct {
	mode  fs.FileMode
	mtime time.Time
	data  []byte
}

// roDir is a snapshot of a directory.
type roDir struct {
	self    roEntry
	entries map[string]roEntry
}

func roStat(t *testing.T, path string) roEntry {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("Lstat(%q): %v", path, err)
	}
	en := roEntry{mode: fi.Mode(), mtime: fi.ModTime()}
	if fi.Mode().IsRegular() {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		en.data = data
	}
	return en
}

// roSnap snapshots dir.
func roSnap(t *testing.T, dir string) roDir {
	t.Helper()
	s := roDir{self: roStat(t, dir), entries: map[string]roEntry{}}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", dir, err)
	}
	for _, de := range ents {
		s.entries[de.Name()] = roStat(t, filepath.Join(dir, de.Name()))
	}
	return s
}

func roNames(m map[string]roEntry) []string {
	var ns []string
	for n := range m {
		ns = append(ns, n)
	}
	slices.Sort(ns)
	return ns
}

// roSameDir checks that dir's snapshot got equals want.
func roSameDir(t *testing.T, what string, got, want roDir) {
	t.Helper()
	if got.self.mode != want.self.mode || !got.self.mtime.Equal(want.self.mtime) {
		t.Fatalf("%s: directory mode/mtime %v %v, want %v %v",
			what, got.self.mode, got.self.mtime, want.self.mode, want.self.mtime)
	}
	if !slices.Equal(roNames(got.entries), roNames(want.entries)) {
		t.Fatalf("%s: directory holds %q, want %q", what, roNames(got.entries), roNames(want.entries))
	}
	for name, w := range want.entries {
		g := got.entries[name]
		if g.mode != w.mode {
			t.Fatalf("%s: %s mode %v, want %v", what, name, g.mode, w.mode)
		}
		if !g.mtime.Equal(w.mtime) {
			t.Fatalf("%s: %s modification time %v, want %v", what, name, g.mtime, w.mtime)
		}
		if !bytes.Equal(g.data, w.data) {
			t.Fatalf("%s: %s bytes changed (%d bytes, was %d)", what, name, len(g.data), len(w.data))
		}
	}
}

// roScratchRoot points TMPDIR at a new empty directory and returns it.
func roScratchRoot(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	t.Setenv("TMPDIR", d)
	return d
}

// roNoScratch checks that root (a TMPDIR from roScratchRoot) is empty again.
func roNoScratch(t *testing.T, what, root string) {
	t.Helper()
	ents, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", root, err)
	}
	if len(ents) != 0 {
		var ns []string
		for _, de := range ents {
			ns = append(ns, de.Name())
		}
		t.Fatalf("%s: TMPDIR still holds %q, want the scratch directory removed", what, ns)
	}
}

// roWantRecovery checks a refused OpenReadOnly: a *dberr.ExecError with the
// needs-recovery text, and no engine.
func roWantRecovery(t *testing.T, what string, e *engine.Engine, err error) {
	t.Helper()
	if err == nil {
		if e != nil {
			_ = e.Close()
		}
		t.Fatalf("%s: OpenReadOnly succeeded, want `needs recovery`", what)
	}
	var ee *dberr.ExecError
	if !errors.As(err, &ee) {
		t.Fatalf("%s: err = %v (%T), want a *dberr.ExecError", what, err, err)
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, roRecoveryPrefix) || !strings.HasSuffix(msg, roRecoverySuffix) {
		t.Fatalf("%s: err = %q, want %q<reason>%q", what, msg, roRecoveryPrefix, roRecoverySuffix)
	}
	if len(msg) <= len(roRecoveryPrefix)+len(roRecoverySuffix) {
		t.Fatalf("%s: err = %q has no reason", what, msg)
	}
}

// roRefused opens dir read-only, requires the needs-recovery error, and
// checks that dir is unchanged.
func roRefused(t *testing.T, what, dir string) {
	t.Helper()
	before := roSnap(t, dir)
	for _, frames := range []int{0, 8} {
		e, err := engine.OpenReadOnly(dir, engine.Options{PoolFrames: frames})
		roWantRecovery(t, fmt.Sprintf("%s (frames %d)", what, frames), e, err)
		roSameDir(t, what+": after the refused OpenReadOnly", roSnap(t, dir), before)
	}
}

// roWantLocked checks a refused OpenReadOnly of a held directory.
func roWantLocked(t *testing.T, what string, e *engine.Engine, err error) {
	t.Helper()
	if err == nil {
		_ = e.Close()
		t.Fatalf("%s: OpenReadOnly succeeded, want `database is locked`", what)
	}
	var ee *dberr.ExecError
	if !errors.As(err, &ee) {
		t.Fatalf("%s: err = %v (%T), want a *dberr.ExecError", what, err, err)
	}
	if !strings.Contains(err.Error(), roLockedText) {
		t.Fatalf("%s: err = %q, want it to hold %q", what, err.Error(), roLockedText)
	}
}

// roWantReadOnly checks a refused writing statement's Result.
func roWantReadOnly(t *testing.T, what string, r engine.Result, tag engine.Tag) {
	t.Helper()
	var ee *dberr.ExecError
	if r.Err == nil || !errors.As(r.Err, &ee) || r.Err.Error() != roReadOnlyMsg {
		t.Fatalf("%s: err = %s, want *dberr.ExecError %q", what, dkErrStr(r.Err), roReadOnlyMsg)
	}
	if k := errKinds(r.Err); !slices.Equal(k, []string{"exec"}) {
		t.Fatalf("%s: err kinds %v, want only exec (the read-only check comes before binding)", what, k)
	}
	if r.Tag != tag {
		t.Fatalf("%s: Tag = %v, want %v", what, r.Tag, tag)
	}
	if r.Count != 0 || len(r.Rows) != 0 || len(r.Columns) != 0 || len(r.Plan) != 0 {
		t.Fatalf("%s: refused statement's Result holds output: %s", what, dkResult(r))
	}
}

// roWrites are writing statements over roSetup's tables: valid ones, and
// ones naming a missing table or column, a duplicate, or a value of the
// wrong type. Each must be refused as read-only.
var roWrites = []struct {
	sql string
	tag engine.Tag
}{
	{"INSERT INTO t VALUES (3, 'three');", engine.TagInsert},
	{"INSERT INTO t (a) VALUES (4);", engine.TagInsert},
	{"INSERT INTO t VALUES (5, NULL), (6, 'six');", engine.TagInsert},
	{"INSERT INTO nope VALUES (1);", engine.TagInsert},
	{"INSERT INTO t (zz) VALUES (1);", engine.TagInsert},
	{"INSERT INTO t VALUES ('x', 'y');", engine.TagInsert},
	{"INSERT INTO t VALUES (1);", engine.TagInsert},
	{"UPDATE t SET b = 'x' WHERE a = 1;", engine.TagUpdate},
	{"UPDATE t SET b = 'x';", engine.TagUpdate},
	{"UPDATE t SET b = 'x' WHERE a = 99;", engine.TagUpdate},
	{"UPDATE nope SET a = 1;", engine.TagUpdate},
	{"UPDATE t SET zz = 1;", engine.TagUpdate},
	{"UPDATE t SET a = 'text';", engine.TagUpdate},
	{"DELETE FROM t WHERE a = 1;", engine.TagDelete},
	{"DELETE FROM t;", engine.TagDelete},
	{"DELETE FROM t WHERE a = 99;", engine.TagDelete},
	{"DELETE FROM nope;", engine.TagDelete},
	{"DELETE FROM t WHERE zz = 1;", engine.TagDelete},
	{"CREATE TABLE z (a INTEGER);", engine.TagCreateTable},
	{"CREATE TABLE t (a INTEGER);", engine.TagCreateTable},
	{"DROP TABLE u;", engine.TagDropTable},
	{"DROP TABLE nope;", engine.TagDropTable},
	{"DROP TABLE IF EXISTS nope;", engine.TagDropTable},
	{"DROP TABLE IF EXISTS u;", engine.TagDropTable},
	{"ALTER TABLE t ADD COLUMN c TEXT;", engine.TagAlterTable},
	{"ALTER TABLE nope ADD COLUMN c TEXT;", engine.TagAlterTable},
	{"ALTER TABLE t ADD COLUMN a INTEGER;", engine.TagAlterTable},
	{"CREATE INDEX t_b ON t(b) USING HASH;", engine.TagCreateIndex},
	{"CREATE INDEX t_b2 ON t(b) USING BTREE;", engine.TagCreateIndex},
	{"CREATE INDEX t_a ON t(a) USING BTREE;", engine.TagCreateIndex},
	{"CREATE INDEX n_a ON nope(a) USING HASH;", engine.TagCreateIndex},
	{"CREATE INDEX t_z ON t(zz) USING HASH;", engine.TagCreateIndex},
}

// roSetup is a small database: t with a hash index on a, and an empty u.
func roSetup() []string {
	return []string{
		"CREATE TABLE t (a INTEGER, b TEXT);",
		"INSERT INTO t VALUES (1, 'one'), (2, 'two');",
		"CREATE INDEX t_a ON t(a) USING HASH;",
		"CREATE TABLE u (x INTEGER);",
	}
}

func roProbe() dkProbe {
	return dkProbe{
		queries: []string{
			"SELECT * FROM t ORDER BY a;",
			"SELECT b FROM t WHERE a = 2;",
			"SELECT * FROM u;",
			"SELECT * FROM z;",
			".plan SELECT b FROM t WHERE a = 2;",
		},
		tables: []string{"t", "u", "z"},
		lookups: []dkLookup{
			{"t_a", value.Int(1)},
			{"t_a", value.Int(3)},
			{"t_b", value.Text("one")},
		},
	}
}

// roSetupDir makes a closed directory holding roSetup.
func roSetupDir(t *testing.T) string {
	t.Helper()
	return lkSetup(t, roSetup()...)
}

// --- acceptance 1: the same answers, and not one byte changed -----------------

// TestReadOnlySameStateAndUnchangedDir: the persistence script (three
// tables, hash and B+ tree indexes, NULLs, a 1 MiB TEXT, updated and deleted
// rows) gives on OpenReadOnly every SELECT, `.plan`, Table, RowCount and
// IndexLookup the writing engine gave, at several pool sizes and twice per
// engine; dir is identical while open and after Close, and the scratch
// directory is gone after Close.
func TestReadOnlySameStateAndUnchangedDir(t *testing.T) {
	root := t.TempDir()
	scratch := roScratchRoot(t)
	dir := filepath.Join(root, "data")
	w := dkOpen(t, dir, 0)
	dkRunScript(t, w, nil)
	want := dkSnapshot(w, dkScriptProbe())
	dkClose(t, w)
	before := roSnap(t, dir)

	for _, frames := range []int{0, 8, 9} {
		e := roOpen(t, dir, frames)
		roSameDir(t, fmt.Sprintf("frames %d: while open", frames), roSnap(t, dir), before)
		dkSameState(t, fmt.Sprintf("frames %d: first pass", frames), dkSnapshot(e, dkScriptProbe()), want)
		dkSameState(t, fmt.Sprintf("frames %d: second pass", frames), dkSnapshot(e, dkScriptProbe()), want)
		if err := e.Stopped(); err != nil {
			t.Fatalf("frames %d: Stopped = %v on a read-only engine", frames, err)
		}
		dkClose(t, e)
		roSameDir(t, fmt.Sprintf("frames %d: after Close", frames), roSnap(t, dir), before)
		roNoScratch(t, fmt.Sprintf("frames %d: after Close", frames), scratch)
	}

	// The writing engine still finds what it wrote.
	w = dkOpen(t, dir, 0)
	defer w.Close()
	dkSameState(t, "Open after the read-only engines", dkSnapshot(w, dkScriptProbe()), want)
}

// TestReadOnlyNoWritePermission (D-48: files opened O_RDONLY, nothing
// created): a directory whose files are 0444 and which is itself 0555 opens
// and answers; anything opened for writing would fail.
func TestReadOnlyNoWritePermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	dir := dkCopyDir(t, bfFixture(t))
	for name := range dkFiles(t, dir) {
		if err := os.Chmod(filepath.Join(dir, name), roNoWriteFileMode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, roNoWriteDirMode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(dir, roRestoreDirMode)
		for name := range dkFiles(t, dir) {
			_ = os.Chmod(filepath.Join(dir, name), roRestoreFileMode)
		}
	})
	before := roSnap(t, dir)
	e := roOpen(t, dir, 8)
	dkSameState(t, "read-only on a 0555 directory", dkSnapshot(e, bfProbe()), bfModelState())
	roWantReadOnly(t, "INSERT", dkExec(t, e, "INSERT INTO other VALUES (40, 'z');"), engine.TagInsert)
	dkClose(t, e)
	roSameDir(t, "after Close", roSnap(t, dir), before)
}

// TestReadOnlyMissingWalIsFine (notes: a missing `wal` is fine): it opens,
// answers, and creates no `wal`.
func TestReadOnlyMissingWalIsFine(t *testing.T) {
	dir := dkCopyDir(t, bfFixture(t))
	if err := os.Remove(filepath.Join(dir, roWalFileName)); err != nil {
		t.Fatal(err)
	}
	before := roSnap(t, dir)
	e := roOpen(t, dir, 0)
	dkSameState(t, "without a wal", dkSnapshot(e, bfProbe()), bfModelState())
	dkClose(t, e)
	roSameDir(t, "after Close", roSnap(t, dir), before)
	dkHasNot(t, dir, roWalFileName)
}

// TestReadOnlyIgnoresHook (notes: Options.Hook is ignored): a hook that
// fails every call is never called, and the engine works.
func TestReadOnlyIgnoresHook(t *testing.T) {
	dir := roSetupDir(t)
	var mu sync.Mutex
	var calls []string
	hook := func(point string) error {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, point)
		return errors.New("read-only test: the hook must not be called")
	}
	e, err := engine.OpenReadOnly(dir, engine.Options{PoolFrames: 8, Hook: hook})
	if err != nil {
		t.Fatalf("OpenReadOnly with a hook: %v", err)
	}
	defer e.Close()
	lkWantRows(t, "with a hook", e, "SELECT a FROM t ORDER BY a;", 1, 2)
	roWantReadOnly(t, "INSERT with a hook", dkExec(t, e, "INSERT INTO t VALUES (3, 'x');"), engine.TagInsert)
	roWantReadOnly(t, "CREATE TABLE with a hook", dkExec(t, e, "CREATE TABLE z (a INTEGER);"), engine.TagCreateTable)
	lkWantRows(t, "after refused writes", e, "SELECT a FROM t ORDER BY a;", 1, 2)
	if err := e.Stopped(); err != nil {
		t.Fatalf("Stopped = %v", err)
	}
	dkClose(t, e)
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 0 {
		t.Fatalf("hook called with %q, want never", calls)
	}
}

// --- acceptance 2: a shared lock ------------------------------------------------

// TestReadOnlySharedLock: several read-only engines share dir; Open is
// refused while any of them has it; OpenReadOnly is refused while Open has
// it, changing nothing, and the holder keeps working.
func TestReadOnlySharedLock(t *testing.T) {
	dir := lkSetup(t, lkSetupStmts...)
	r1 := roOpen(t, dir, 8)
	r2 := roOpen(t, dir, 0)
	lkWantRows(t, "first reader", r1, "SELECT a FROM t ORDER BY a;", 1, 2)
	lkWantRows(t, "second reader", r2, "SELECT a FROM t ORDER BY a;", 1, 2)
	lkRefused(t, "Open while two readers hold", dir)

	r3 := roOpen(t, dir, 8)
	lkWantRows(t, "third reader", r3, "SELECT a FROM t WHERE a = 2;", 2)
	dkClose(t, r3)
	lkRefused(t, "Open while two readers hold, after a third closed", dir)

	dkClose(t, r1)
	lkRefused(t, "Open while the second reader holds", dir)
	lkWantRows(t, "second reader after the first closed", r2, "SELECT a FROM t ORDER BY a;", 1, 2)
	dkClose(t, r2)

	w := dkOpen(t, dir, 8)
	for _, frames := range []int{0, 8} {
		before := roSnap(t, dir)
		e, err := engine.OpenReadOnly(dir, engine.Options{PoolFrames: frames})
		roWantLocked(t, fmt.Sprintf("OpenReadOnly (frames %d) while Open holds", frames), e, err)
		roSameDir(t, "after the refused OpenReadOnly", roSnap(t, dir), before)
	}
	dkOK(t, w, "INSERT INTO t VALUES (3, 'three');")
	lkWantRows(t, "holder after the refused OpenReadOnly", w, "SELECT a FROM t ORDER BY a;", 1, 2, 3)
	dkClose(t, w)

	r := roOpen(t, dir, 8)
	lkWantRows(t, "reader after the writer closed", r, "SELECT a FROM t ORDER BY a;", 1, 2, 3)
	dkClose(t, r)
}

// --- acceptance 3: directories that need recovery ------------------------------

// TestReadOnlyRefusesMissingDir: a missing dir is refused and not created;
// after Open and Close it opens as an empty database.
func TestReadOnlyRefusesMissingDir(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "data")
	parentBefore := roSnap(t, parent)
	for _, frames := range []int{0, 8} {
		e, err := engine.OpenReadOnly(dir, engine.Options{PoolFrames: frames})
		roWantRecovery(t, "missing dir", e, err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("after the refused OpenReadOnly, Lstat(dir) = %v, want not exist", err)
	}
	roSameDir(t, "parent after the refused OpenReadOnly", roSnap(t, parent), parentBefore)

	dkClose(t, dkOpen(t, dir, 0))
	before := roSnap(t, dir)
	e := roOpen(t, dir, 0)
	r := dkExec(t, e, "SELECT * FROM t;")
	dkWantBindErr(t, "SELECT on the empty database", r.Err)
	_, err := e.Table("t")
	dkWantBindErr(t, "Table on the empty database", err)
	dkClose(t, e)
	roSameDir(t, "after Close", roSnap(t, dir), before)
}

// TestReadOnlyRefusesNoCatalog: an empty dir, a dir holding only an
// unrelated file, and a database dir whose catalog is gone are refused and
// unchanged; the first two open after Open and Close.
func TestReadOnlyRefusesNoCatalog(t *testing.T) {
	empty := t.TempDir()
	roRefused(t, "empty dir", empty)

	notes := t.TempDir()
	lkWriteFile(t, notes, "notes.txt", []byte("hello"))
	roRefused(t, "dir with notes.txt only", notes)

	lost := dkCopyDir(t, bfFixture(t))
	if err := os.Remove(filepath.Join(lost, roCatalogFileName)); err != nil {
		t.Fatal(err)
	}
	roRefused(t, "database dir without its catalog", lost)

	for _, dir := range []string{empty, notes} {
		dkClose(t, dkOpen(t, dir, 0))
		e := roOpen(t, dir, 0)
		dkWantBindErr(t, "SELECT after Open and Close", dkExec(t, e, "SELECT * FROM parts;").Err)
		dkClose(t, e)
	}
	dkHas(t, notes, "notes.txt")
}

// TestReadOnlyRefusesCatalogTmp: a `catalog.tmp` (a copy of the catalog,
// garbage, or empty) is refused, unchanged; after Open and Close the
// directory opens with the fixture's state.
func TestReadOnlyRefusesCatalogTmp(t *testing.T) {
	base := bfFixture(t)
	cases := map[string]func(dir string) []byte{
		"copy":    func(dir string) []byte { return bfRead(t, dir, roCatalogFileName) },
		"garbage": func(string) []byte { return bytes.Repeat([]byte{0xFF}, 100) },
		"empty":   func(string) []byte { return []byte{} },
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			dir := dkCopyDir(t, base)
			bfWrite(t, dir, roCatalogTmpName, data(dir))
			roRefused(t, "catalog.tmp "+name, dir)
			dkClose(t, dkOpen(t, dir, 0))
			dkHasNot(t, dir, roCatalogTmpName)
			e := roOpen(t, dir, 0)
			dkSameState(t, "after Open and Close", dkSnapshot(e, bfProbe()), bfModelState())
		})
	}
}

// TestReadOnlyRefusesOrphanFiles: a `.heap` or `.idx` file the catalog
// doesn't reference is refused, unchanged; after Open and Close (which
// deletes it) the directory opens with the fixture's state. Files with other
// names are not orphans.
func TestReadOnlyRefusesOrphanFiles(t *testing.T) {
	base := bfFixture(t)
	garbage := bytes.Repeat([]byte{0xFF}, storage.PageSize)
	cases := []struct {
		name string
		data func() []byte
	}{
		{"gone.heap", func() []byte { return garbage }},
		{"gone2.heap", func() []byte { return bfRead(t, base, "other.heap") }},
		{"empty.heap", func() []byte { return []byte{} }},
		{"parts.nope.idx", func() []byte { return garbage }},
		{"other.parts_id.idx", func() []byte { return []byte{} }},
		{"gone.gone_a.idx", func() []byte { return garbage }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := dkCopyDir(t, base)
			bfWrite(t, dir, c.name, c.data())
			roRefused(t, "orphan "+c.name, dir)
			dkClose(t, dkOpen(t, dir, 0))
			dkHasNot(t, dir, c.name)
			e := roOpen(t, dir, 0)
			dkSameState(t, "after Open and Close", dkSnapshot(e, bfProbe()), bfModelState())
		})
	}

	// Not orphans: other names stay, and the directory opens.
	dir := dkCopyDir(t, base)
	bfWrite(t, dir, "notes.txt", []byte("notes"))
	bfWrite(t, dir, "parts.heap.bak", garbage)
	bfWrite(t, dir, "parts.parts_id.idx.old", garbage)
	before := roSnap(t, dir)
	e := roOpen(t, dir, 8)
	dkSameState(t, "with non-orphan files", dkSnapshot(e, bfProbe()), bfModelState())
	dkClose(t, e)
	roSameDir(t, "non-orphan files after Close", roSnap(t, dir), before)
}

// TestReadOnlyRefusesCommittedWal: a stop at dml-committed, the first and
// last dml-applied, or dml-flushed leaves a committed statement in `wal`;
// OpenReadOnly refuses it, unchanged, and after Open and Close gives the
// statement's after state. A stop at dml-truncated leaves no committed
// statement, so the directory opens at once with the after state.
func TestReadOnlyRefusesCommittedWal(t *testing.T) {
	fx := crFixtureGet(t)
	points := crPoints(50)
	for _, st := range crStatements() {
		for _, failAt := range []int{2, 3, len(points) - 2, len(points) - 1} {
			name := fmt.Sprintf("%s/%d-%s", st.name, failAt, points[failAt-1])
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				dir, _ := crStopRun(t, fx, st, failAt)
				roRefused(t, "committed wal", dir)
				dkClose(t, dkOpen(t, dir, 8))
				e := roOpen(t, dir, 8)
				dkSameState(t, "after Open and Close", dkSnapshot(e, crProbe()), fx.after[st.name])
			})
		}
		name := fmt.Sprintf("%s/%d-%s", st.name, len(points), points[len(points)-1])
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, _ := crStopRun(t, fx, st, len(points))
			before := roSnap(t, dir)
			e := roOpen(t, dir, 8)
			dkSameState(t, "after a stop at "+ptTruncated, dkSnapshot(e, crProbe()), fx.after[st.name])
			dkClose(t, e)
			roSameDir(t, "after Close", roSnap(t, dir), before)
		})
	}
}

// --- acceptance 4: an uncommitted or torn statement in `wal` -------------------

// TestReadOnlyUncommittedWal: a stop at dml-appended leaves records without
// a COMMIT; OpenReadOnly gives the state before the statement and leaves
// `wal` (and everything else) byte-identical.
func TestReadOnlyUncommittedWal(t *testing.T) {
	fx := crFixtureGet(t)
	for _, st := range crStatements() {
		t.Run(st.name, func(t *testing.T) {
			t.Parallel()
			dir, _ := crStopRun(t, fx, st, 1)
			before := roSnap(t, dir)
			if len(before.entries[roWalFileName].data) == 0 {
				t.Fatal("a stop at dml-appended left an empty wal")
			}
			for _, frames := range []int{0, 8} {
				e := roOpen(t, dir, frames)
				dkSameState(t, "uncommitted wal", dkSnapshot(e, crProbe()), fx.before)
				dkClose(t, e)
				roSameDir(t, "after Close", roSnap(t, dir), before)
			}
		})
	}
}

// TestReadOnlyTornWal: a committed statement whose log is torn (its last
// byte cut or flipped, or cut at half) holds no committed statement, so
// OpenReadOnly gives the state before it and leaves `wal` identical.
func TestReadOnlyTornWal(t *testing.T) {
	fx := crFixtureGet(t)
	tears := map[string]func([]byte) []byte{
		"last byte cut":     func(b []byte) []byte { return b[:len(b)-1] },
		"last byte flipped": func(b []byte) []byte { c := bytes.Clone(b); c[len(c)-1] ^= 0xFF; return c },
		"cut at half":       func(b []byte) []byte { return b[:len(b)/2] },
	}
	for _, st := range crStatements() {
		for tear, fn := range tears {
			t.Run(st.name+"/"+tear, func(t *testing.T) {
				t.Parallel()
				dir, _ := crStopRun(t, fx, st, 2)
				bfWrite(t, dir, roWalFileName, fn(bfRead(t, dir, roWalFileName)))
				before := roSnap(t, dir)
				e := roOpen(t, dir, 8)
				dkSameState(t, "torn wal", dkSnapshot(e, crProbe()), fx.before)
				dkClose(t, e)
				roSameDir(t, "after Close", roSnap(t, dir), before)
			})
		}
	}
}

// --- acceptance 5: writing statements are refused --------------------------------

// TestReadOnlyRefusesWrites: every writing statement, valid or naming a
// missing table or column, a duplicate, or a wrong type, returns exactly
// `exec error: read-only database` with its Tag, and changes nothing.
func TestReadOnlyRefusesWrites(t *testing.T) {
	dir := roSetupDir(t)
	want := dkSnapshot(crModel(roSetup()), roProbe())
	before := roSnap(t, dir)
	e := roOpen(t, dir, 8)
	dkSameState(t, "before the writes", dkSnapshot(e, roProbe()), want)
	for _, w := range roWrites {
		roWantReadOnly(t, w.sql, dkExec(t, e, w.sql), w.tag)
		// Twice: the first refusal changed nothing that makes a second differ.
		roWantReadOnly(t, w.sql+" (again)", dkExec(t, e, w.sql), w.tag)
	}
	dkSameState(t, "after the writes", dkSnapshot(e, roProbe()), want)
	if err := e.Stopped(); err != nil {
		t.Fatalf("Stopped = %v after refused writes", err)
	}
	roSameDir(t, "while open", roSnap(t, dir), before)
	dkClose(t, e)
	roSameDir(t, "after Close", roSnap(t, dir), before)

	w := dkOpen(t, dir, 8)
	defer w.Close()
	dkSameState(t, "Open after the refused writes", dkSnapshot(w, roProbe()), want)
}

// TestReadOnlyMixedScript: one script mixing refused writes with SELECTs
// and `.plan`s; each read gives what an engine.New model with the same data
// gives (the writes changed nothing), and each write is refused.
func TestReadOnlyMixedScript(t *testing.T) {
	dir := roSetupDir(t)
	model := crModel(roSetup())
	stmts := []struct {
		sql string
		tag engine.Tag // the Tag of a refused write; TagNone for a read
	}{
		{"SELECT * FROM t ORDER BY a;", engine.TagNone},
		{"INSERT INTO t VALUES (3, 'three');", engine.TagInsert},
		{"SELECT * FROM t ORDER BY a DESC;", engine.TagNone},
		{"UPDATE t SET b = 'x' WHERE a = 1;", engine.TagUpdate},
		{"SELECT b FROM t WHERE a = 1;", engine.TagNone},
		{".plan SELECT b FROM t WHERE a = 2;", engine.TagNone},
		{"DELETE FROM t WHERE a = 2;", engine.TagDelete},
		{"SELECT b FROM t WHERE a = 2;", engine.TagNone},
		{"CREATE TABLE z (a INTEGER);", engine.TagCreateTable},
		{"SELECT * FROM z;", engine.TagNone},
		{"DROP TABLE u;", engine.TagDropTable},
		{"SELECT * FROM u;", engine.TagNone},
		{"ALTER TABLE t ADD COLUMN c TEXT;", engine.TagAlterTable},
		{"SELECT * FROM t WHERE a = 1;", engine.TagNone},
		{"CREATE INDEX t_b ON t(b) USING BTREE;", engine.TagCreateIndex},
		{".plan SELECT a FROM t WHERE b = 'one';", engine.TagNone},
		{"SELECT a FROM t WHERE b = 'one';", engine.TagNone},
		{"SELECT nope FROM t;", engine.TagNone},
	}
	var script strings.Builder
	for _, s := range stmts {
		script.WriteString(s.sql + "\n")
	}
	e := roOpen(t, dir, 8)
	rs := e.Execute(script.String())
	if len(rs) != len(stmts) {
		t.Fatalf("script gave %d results, want %d", len(rs), len(stmts))
	}
	for i, s := range stmts {
		if s.tag != engine.TagNone {
			roWantReadOnly(t, s.sql, rs[i], s.tag)
			continue
		}
		want := dkResult(dkExec(t, model, s.sql))
		if got := dkResult(rs[i]); got != want {
			t.Fatalf("%q in the script:\n got  %s\n want %s", s.sql, got, want)
		}
	}
}

// TestReadOnlyExitEndsScript: `.exit;` gives the last Result, as on
// engine.Open; nothing after it runs.
func TestReadOnlyExitEndsScript(t *testing.T) {
	dir := roSetupDir(t)
	script := "SELECT a FROM t WHERE a = 1; .exit; INSERT INTO t VALUES (5, 'x'); SELECT a FROM t WHERE a = 2;"

	e := roOpen(t, dir, 8)
	got := e.Execute(script)
	dkClose(t, e)
	w := dkOpen(t, dir, 8)
	want := w.Execute(script)
	dkClose(t, w)

	if len(got) != 2 || len(want) != 2 {
		t.Fatalf("script gave %d results read-only and %d on Open, want 2", len(got), len(want))
	}
	for i := range want {
		if g, w := dkResult(got[i]), dkResult(want[i]); g != w {
			t.Fatalf("result %d:\n got  %s\n want %s", i, g, w)
		}
	}
	if got[1].Tag != engine.TagExit || got[1].Err != nil {
		t.Fatalf(".exit gave %s, want Tag exit and no error", dkResult(got[1]))
	}
	if s := fmt.Sprint(got[0].Rows); s != fmt.Sprint([][]value.Value{{value.Int(1)}}) {
		t.Fatalf("SELECT before .exit gave rows %s, want [[1]]", s)
	}
}

// --- acceptance 6: a small pool reads, evicts, and writes no heap page ----------

// roBigRows is the number of rows of the 100-page table; each row's text is
// roBigText bytes, so the heap has well over 100 pages.
const (
	roBigRows = 1000
	roBigText = 400
)

func roBigValue(i int) string {
	return fmt.Sprintf("%04d", i) + strings.Repeat(string(rune('a'+i%26)), roBigText-4)
}

// roBigDir makes a closed directory with table big (id, s) of roBigRows
// rows, plus extra statements.
func roBigDir(t *testing.T, extra ...string) string {
	t.Helper()
	stmts := []string{"CREATE TABLE big (id INTEGER, s TEXT);"}
	for start := 1; start <= roBigRows; start += 100 {
		var ins strings.Builder
		ins.WriteString("INSERT INTO big VALUES ")
		for i := start; i < start+100; i++ {
			if i > start {
				ins.WriteString(", ")
			}
			fmt.Fprintf(&ins, "(%d, '%s')", i, roBigValue(i))
		}
		ins.WriteString(";")
		stmts = append(stmts, ins.String())
	}
	dir := lkSetup(t, append(stmts, extra...)...)
	if n := len(bfRead(t, dir, "big.heap")) / storage.PageSize; n < 100 {
		t.Fatalf("big.heap has %d pages, want at least 100", n)
	}
	return dir
}

// roScanBig scans big in full (ordered by id) and with a point predicate on
// s, checking every row, and checks RowCount.
func roScanBig(t *testing.T, what string, e *engine.Engine) {
	t.Helper()
	r := dkOK(t, e, "SELECT * FROM big ORDER BY id;")
	if len(r.Rows) != roBigRows {
		t.Fatalf("%s: full scan gave %d rows, want %d", what, len(r.Rows), roBigRows)
	}
	for i, row := range r.Rows {
		want := fmt.Sprint([]value.Value{value.Int(int64(i + 1)), value.Text(roBigValue(i + 1))})
		if got := fmt.Sprint(row); got != want {
			t.Fatalf("%s: row %d = %.80s, want %.80s", what, i, got, want)
		}
	}
	r = dkOK(t, e, "SELECT id, s FROM big WHERE s = '"+roBigValue(777)+"';")
	want := fmt.Sprint([][]value.Value{{value.Int(777), value.Text(roBigValue(777))}})
	if got := fmt.Sprint(r.Rows); got != want {
		t.Fatalf("%s: point SELECT gave %.80s, want %.80s", what, got, want)
	}
	n, err := e.RowCount("big")
	if err != nil || n != roBigRows {
		t.Fatalf("%s: RowCount = %d, %v; want %d", what, n, err, roBigRows)
	}
}

// TestReadOnlySmallPoolNoHeapWrites: on 8 frames a 100+ page table with no
// index is scanned twice exactly, with evictions and no write at all (there
// is no scratch file, so every write would be a heap write).
func TestReadOnlySmallPoolNoHeapWrites(t *testing.T) {
	dir := roBigDir(t)
	before := roSnap(t, dir)
	e := roOpen(t, dir, 8)
	roScanBig(t, "first scan", e)
	roScanBig(t, "second scan", e)
	st := e.PoolStats()
	if st.Evictions == 0 {
		t.Fatalf("PoolStats %+v: Evictions = 0 after scanning 100+ pages on 8 frames", st)
	}
	if st.Writes != 0 {
		t.Fatalf("PoolStats %+v: Writes = %d with no scratch file, want 0", st, st.Writes)
	}
	roSameDir(t, "while open", roSnap(t, dir), before)
	dkClose(t, e)
	roSameDir(t, "after Close", roSnap(t, dir), before)
}

// TestReadOnlySmallPoolWithIndex: with a B+ tree and a hash index rebuilt in
// scratch on 8 frames, scans, seeks and lookups are exact, pages are
// evicted, and no heap page is written (dir identical while open).
func TestReadOnlySmallPoolWithIndex(t *testing.T) {
	dir := roBigDir(t,
		"CREATE INDEX big_id ON big(id) USING BTREE;",
		"CREATE INDEX big_s ON big(s) USING HASH;")
	before := roSnap(t, dir)
	e := roOpen(t, dir, 8)
	for pass := range 2 {
		what := fmt.Sprintf("pass %d", pass+1)
		roScanBig(t, what, e)
		lkWantRows(t, what, e, "SELECT id FROM big WHERE id BETWEEN 495 AND 500 ORDER BY id;", 495, 496, 497, 498, 499, 500)
		lkWantRows(t, what, e, "SELECT id FROM big WHERE id = 1000;", 1000)
		rows, err := e.IndexLookup("big_id", value.Int(321))
		wantRow := fmt.Sprint([][]value.Value{{value.Int(321), value.Text(roBigValue(321))}})
		if err != nil || fmt.Sprint(rows) != wantRow {
			t.Fatalf("%s: IndexLookup(big_id, 321) = %.80v, %v", what, rows, err)
		}
		rows, err = e.IndexLookup("big_s", value.Text(roBigValue(5)))
		wantRow = fmt.Sprint([][]value.Value{{value.Int(5), value.Text(roBigValue(5))}})
		if err != nil || fmt.Sprint(rows) != wantRow {
			t.Fatalf("%s: IndexLookup(big_s, ...) = %.80v, %v", what, rows, err)
		}
		rows, err = e.IndexLookup("big_id", value.Int(1001))
		if err != nil || len(rows) != 0 {
			t.Fatalf("%s: IndexLookup(big_id, 1001) = %v, %v; want no rows", what, rows, err)
		}
	}
	if st := e.PoolStats(); st.Evictions == 0 {
		t.Fatalf("PoolStats %+v: Evictions = 0 on 8 frames", st)
	}
	roSameDir(t, "while open", roSnap(t, dir), before)
	dkClose(t, e)
	roSameDir(t, "after Close", roSnap(t, dir), before)
}

// --- acceptance 7: Close ---------------------------------------------------------

// TestReadOnlyClose: Close returns nil and removes the scratch directory;
// afterwards every statement (writes included), Table, RowCount and
// IndexLookup return `exec error: engine closed`, Close again returns nil,
// dir is unchanged and the lock is released.
func TestReadOnlyClose(t *testing.T) {
	root := t.TempDir()
	scratch := roScratchRoot(t)
	dir := filepath.Join(root, "data")
	w := dkOpen(t, dir, 8)
	dkClosedSetup(t, w)
	dkOK(t, w, "CREATE INDEX t_a2 ON t(a) USING BTREE;")
	dkClose(t, w)
	before := roSnap(t, dir)

	e := roOpen(t, dir, 8)
	lkWantRows(t, "before Close", e, "SELECT a FROM t WHERE a = 2;", 2)
	if err := e.Close(); err != nil {
		t.Fatalf("Close = %v, want nil", err)
	}
	roNoScratch(t, "after Close", scratch)
	if err := e.Close(); err != nil {
		t.Fatalf("second Close = %v, want nil", err)
	}
	dkCheckClosed(t, e)
	roSameDir(t, "after statements on the closed engine", roSnap(t, dir), before)
	roNoScratch(t, "after statements on the closed engine", scratch)

	// The lock is released: Open succeeds, and so does another reader later.
	w = dkOpen(t, dir, 8)
	lkWantRows(t, "Open after the read-only Close", w, "SELECT a FROM t ORDER BY a;", 1, 2)
	dkClose(t, w)
}

// --- acceptance 8: the errors Open gives -----------------------------------------

// TestReadOnlyBadFilesSameErrorAsOpen: a corrupt heap page, a heap page of
// an unsupported version, an unsupported catalog version or a damaged
// catalog fail OpenReadOnly with the error Open returns (same D-46 kinds and
// text), leave dir identical and leave no scratch directory.
func TestReadOnlyBadFilesSameErrorAsOpen(t *testing.T) {
	base := bfFixture(t)
	nPages := len(bfRead(t, base, "parts.heap")) / storage.PageSize
	cases := []struct {
		name   string
		damage func(dir string)
	}{
		{"flipped byte in page 0", func(dir string) { bfFlip(t, dir, "parts.heap", 3000) }},
		{"flipped byte in an overflow page", func(dir string) { bfFlip(t, dir, "parts.heap", storage.PageSize+2000) }},
		{"flipped byte in the last page", func(dir string) { bfFlip(t, dir, "parts.heap", (nPages-1)*storage.PageSize+100) }},
		{"flipped byte in the second table", func(dir string) { bfFlip(t, dir, "other.heap", 100) }},
		{"page version 2", func(dir string) {
			b := bfRead(t, dir, "parts.heap")
			bfStampVersion(b, 0, 2)
			bfWrite(t, dir, "parts.heap", b)
		}},
		{"catalog version 2", func(dir string) {
			bfWrite(t, dir, roCatalogFileName, bfCatalogVersion(bfRead(t, dir, roCatalogFileName), 2))
		}},
		{"flipped catalog body byte", func(dir string) {
			b := bfRead(t, dir, roCatalogFileName)
			bfFlip(t, dir, roCatalogFileName, len(b)/2)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := dkCopyDir(t, base)
			c.damage(dir)
			scratch := roScratchRoot(t)
			before := roSnap(t, dir)
			for _, frames := range []int{0, 8} {
				e, err := engine.OpenReadOnly(dir, engine.Options{PoolFrames: frames})
				if err == nil {
					_ = e.Close()
					t.Fatalf("frames %d: OpenReadOnly succeeded, want Open's error", frames)
				}
				roSameDir(t, "after the failed OpenReadOnly", roSnap(t, dir), before)
				roNoScratch(t, "after the failed OpenReadOnly", scratch)

				w, werr := engine.Open(dir, engine.Options{PoolFrames: frames})
				if werr == nil {
					_ = w.Close()
					t.Fatalf("frames %d: Open succeeded on the broken directory", frames)
				}
				if !slices.Equal(errKinds(err), errKinds(werr)) || err.Error() != werr.Error() {
					t.Fatalf("frames %d: OpenReadOnly err = %s, want Open's %s", frames, dkErrStr(err), dkErrStr(werr))
				}
				if strings.HasPrefix(err.Error(), roRecoveryPrefix) {
					t.Fatalf("frames %d: err = %q is a needs-recovery error", frames, err.Error())
				}
			}
		})
	}
}

// --- acceptance 9: concurrent SELECTs ---------------------------------------------

// TestReadOnlyConcurrentSelects: 8 goroutines run point, hash, range and
// full SELECTs, `.plan`, RowCount and IndexLookup on one read-only engine
// with a small pool; every result is exact (an engine.New model's), and
// the race detector (the acceptance command runs -race) reports nothing.
func TestReadOnlyConcurrentSelects(t *testing.T) {
	var ins strings.Builder
	ins.WriteString("INSERT INTO c VALUES ")
	for i := 1; i <= 400; i++ {
		if i > 1 {
			ins.WriteString(", ")
		}
		s := "'c" + strings.Repeat("x", 100+i%50) + "'"
		if i%10 == 0 {
			s = "NULL"
		}
		k := fmt.Sprint(i % 13)
		if i%17 == 0 {
			k = "NULL"
		}
		fmt.Fprintf(&ins, "(%d, %s, %s)", i, k, s)
	}
	ins.WriteString(";")
	setup := []string{
		"CREATE TABLE c (id INTEGER, k INTEGER, s TEXT);",
		ins.String(),
		"CREATE INDEX c_id ON c(id) USING BTREE;",
		"CREATE INDEX c_k ON c(k) USING HASH;",
		"CREATE TABLE d (k INTEGER, name TEXT);",
		"INSERT INTO d VALUES (1, 'one'), (2, 'two'), (3, NULL), (12, 'twelve');",
	}
	dir := lkSetup(t, setup...)
	model := crModel(setup)
	queries := []string{
		"SELECT * FROM c WHERE id = 123;",
		"SELECT id FROM c WHERE k = 5 ORDER BY id;",
		"SELECT id, k FROM c WHERE id BETWEEN 200 AND 230 ORDER BY id;",
		"SELECT * FROM c ORDER BY id DESC;",
		"SELECT id FROM c WHERE s IS NULL ORDER BY id;",
		"SELECT id FROM c WHERE k IS NULL ORDER BY id;",
		"SELECT c.id, d.name FROM c JOIN d ON d.k = c.k WHERE c.id < 40 ORDER BY c.id;",
		"SELECT * FROM d ORDER BY k;",
	}
	want := map[string]string{}
	for _, q := range queries {
		want[q] = dkResult(dkExec(t, model, q))
	}
	lookups := []dkLookup{{"c_id", value.Int(7)}, {"c_k", value.Int(5)}, {"c_id", value.Int(999)}}
	wantLookups := make([]map[string]int, len(lookups))
	for i, l := range lookups {
		rows, err := model.IndexLookup(l.index, l.key)
		if err != nil {
			t.Fatalf("model IndexLookup(%s): %v", l.index, err)
		}
		wantLookups[i] = dkMultiset(rows)
	}

	e := roOpen(t, dir, roConcurrentFrames)
	plans := []string{".plan SELECT * FROM c WHERE id = 123;", ".plan SELECT id FROM c WHERE k = 5 ORDER BY id;"}
	for _, p := range plans {
		want[p] = dkResult(dkExec(t, model, p))
	}
	queries = append(queries, plans...)

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for it := range 15 {
				q := queries[(g+it)%len(queries)]
				rs := e.Execute(q)
				if len(rs) != 1 {
					t.Errorf("goroutine %d: %q gave %d results", g, q, len(rs))
					return
				}
				if got := dkResult(rs[0]); got != want[q] {
					t.Errorf("goroutine %d: %q:\n got  %.300s\n want %.300s", g, q, got, want[q])
					return
				}
				n, err := e.RowCount("c")
				if err != nil || n != 400 {
					t.Errorf("goroutine %d: RowCount(c) = %d, %v", g, n, err)
					return
				}
				l := lookups[(g+it)%len(lookups)]
				rows, err := e.IndexLookup(l.index, l.key)
				if err != nil {
					t.Errorf("goroutine %d: IndexLookup(%s, %v): %v", g, l.index, l.key, err)
					return
				}
				if got := dkMultiset(rows); fmt.Sprint(got) != fmt.Sprint(wantLookups[(g+it)%len(lookups)]) {
					t.Errorf("goroutine %d: IndexLookup(%s, %v) = %v", g, l.index, l.key, got)
					return
				}
			}
		}()
	}
	wg.Wait()
}
