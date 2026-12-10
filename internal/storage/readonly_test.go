package storage_test

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"lusql/internal/engine"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 71: a read-only pool (D-48, D-23, D-31, D-46; Phase 8 conventions).
//
// OpenPoolReadOnly(dir, scratchDir, frames) opens durable files O_RDONLY,
// creates scratch files in scratchDir, and refuses every write of a durable
// file with a *dberr.ExecError holding `read-only`. Every test snapshots dir
// (each file's bytes, mode and modification time, and the directory's own
// mode, modification time and file list) before touching it, and checks it
// is unchanged afterwards.
//
// Reads of durable pages always use ReleaseClean: Release marks a page dirty
// (D-26), and a dirty durable page can't be evicted from a read-only pool.

// --- helpers ----------------------------------------------------------------

// roEntry is one file's state in a snapshot.
type roEntry struct {
	data  []byte
	mode  fs.FileMode
	mtime time.Time
	isDir bool
}

// roSnap records dir itself (key ".") and every entry in it.
func roSnap(t *testing.T, dir string) map[string]roEntry {
	t.Helper()
	out := map[string]roEntry{}
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("snapshot: stat %s: %v", dir, err)
	}
	out["."] = roEntry{mode: st.Mode(), mtime: st.ModTime(), isDir: true}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("snapshot: read dir %s: %v", dir, err)
	}
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		st, err := os.Stat(p)
		if err != nil {
			t.Fatalf("snapshot: stat %s: %v", p, err)
		}
		en := roEntry{mode: st.Mode(), mtime: st.ModTime(), isDir: st.IsDir()}
		if !st.IsDir() {
			en.data, err = os.ReadFile(p)
			if err != nil {
				t.Fatalf("snapshot: read %s: %v", p, err)
			}
		}
		out[e.Name()] = en
	}
	return out
}

// roSame fails unless dir is exactly as snapshot before shows it.
func roSame(t *testing.T, what, dir string, before map[string]roEntry) {
	t.Helper()
	after := roSnap(t, dir)
	for name := range after {
		if _, ok := before[name]; !ok {
			t.Fatalf("%s: %s gained %q", what, dir, name)
		}
	}
	for name, b := range before {
		a, ok := after[name]
		if !ok {
			t.Fatalf("%s: %s lost %q", what, dir, name)
		}
		if a.mode != b.mode {
			t.Fatalf("%s: %q mode changed from %v to %v", what, name, b.mode, a.mode)
		}
		if !a.mtime.Equal(b.mtime) {
			t.Fatalf("%s: %q modification time changed from %v to %v", what, name, b.mtime, a.mtime)
		}
		if !bytes.Equal(a.data, b.data) {
			t.Fatalf("%s: %q bytes changed (%d bytes before, %d after)", what, name, len(b.data), len(a.data))
		}
	}
}

// roNames lists dir's entries.
func roNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// roOpen opens a read-only pool, which must succeed; it is closed when the
// test ends (Close after Close returns nil).
func roOpen(t *testing.T, dir, scratch string, frames int) *storage.Pool {
	t.Helper()
	p, err := storage.OpenPoolReadOnly(dir, scratch, frames)
	if err != nil {
		t.Fatalf("OpenPoolReadOnly(%q, %q, %d): %v", dir, scratch, frames, err)
	}
	if p == nil {
		t.Fatalf("OpenPoolReadOnly(%q, %q, %d): nil pool", dir, scratch, frames)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// roWantReadOnly fails unless err is a *dberr.ExecError holding `read-only`.
func roWantReadOnly(t *testing.T, what string, err error) {
	t.Helper()
	dkWantExec(t, what, err)
	dkWantText(t, what, err, "read-only")
}

// roRead returns a copy of page id of f, released clean.
func roRead(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID) []byte {
	t.Helper()
	h, err := p.Fetch(f, id)
	if err != nil {
		dkPinned0(t, p, "failed Fetch")
		t.Fatalf("Fetch(%d, %d): %v", f, id, err)
	}
	got := slices.Clone(h.Data())
	h.ReleaseClean()
	dkPinned0(t, p, "Fetch+ReleaseClean")
	if len(got) != storage.PageSize {
		t.Fatalf("Fetch(%d, %d): %d bytes", f, id, len(got))
	}
	return got
}

// roDirty fetches page id of f, changes its first and last bytes, and
// releases it dirty.
func roDirty(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID) {
	t.Helper()
	h, err := p.Fetch(f, id)
	if err != nil {
		t.Fatalf("Fetch(%d, %d): %v", f, id, err)
	}
	d := h.Data()
	d[storage.PageSize-1] ^= 0xFF
	d[storage.PageSize/2] ^= 0x5A
	h.Release()
	dkPinned0(t, p, "Fetch+Release")
}

// roPageFile writes dir/name as a durable file of n pages through a
// read-write pool, plus a file "t.a.idx" holding a few bytes, and returns
// each page as it lies on disk.
func roPageFile(t *testing.T, dir, name string, n int) [][]byte {
	t.Helper()
	p := dkOpen(t, dir)
	f := dkCreate(t, p, name, storage.Durable)
	for k := range n {
		dkAllocWrite(t, p, f, dkPage(k))
	}
	dkFlush(t, p, f)
	dkClose(t, p)
	if err := os.WriteFile(filepath.Join(dir, "t.a.idx"), []byte("index bytes: keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != n*storage.PageSize {
		t.Fatalf("test bug: %s is %d bytes, want %d", name, len(raw), n*storage.PageSize)
	}
	out := make([][]byte, n)
	for k := range n {
		out[k] = raw[k*storage.PageSize : (k+1)*storage.PageSize]
	}
	return out
}

// --- acceptance 1: an engine's directory read back, unchanged ------------------

const roRows = 3000

var roT1Cols = []value.Kind{value.KindInt, value.KindInt, value.KindText, value.KindBool}
var roT2Cols = []value.Kind{value.KindInt, value.KindText}

// roLong is a TEXT value long enough to spill into overflow pages.
func roLong(seed, n int) string {
	s := fmt.Sprintf("L%05d-", seed)
	return strings.Repeat(s, n/len(s)+1)[:n]
}

// roUpdated is the name every t1 row with id < 100 gets from the UPDATE.
var roUpdated = roLong(99999, 700)

// roT1Row is t1's row id as inserted.
func roT1Row(id int) []value.Value {
	name := value.Text(fmt.Sprintf("n%d", id))
	switch {
	case id%10 == 0:
		name = value.Null()
	case id%7 == 0:
		name = value.Text(roLong(id, 300+id%50))
	}
	flag := value.Bool(id%2 == 0)
	if id%11 == 0 {
		flag = value.Null()
	}
	return []value.Value{value.Int(int64(id)), value.Int(int64((id * 7) % roRows)), name, flag}
}

func roT2Row(id int) []value.Value {
	return []value.Value{value.Int(int64(-id)), value.Text(fmt.Sprintf("b-%d", id))}
}

func roLit(v value.Value) string {
	switch v.Kind {
	case value.KindNull:
		return "NULL"
	case value.KindInt:
		return fmt.Sprint(v.I)
	case value.KindText:
		return "'" + v.S + "'"
	case value.KindBool:
		if v.B {
			return "TRUE"
		}
		return "FALSE"
	default:
		panic(fmt.Sprintf("test bug: kind %v", v.Kind))
	}
}

func roExec(t *testing.T, e *engine.Engine, sql string) {
	t.Helper()
	for i, r := range e.Execute(sql) {
		if r.Err != nil {
			t.Fatalf("statement %d of %.80q: %v", i, sql, r.Err)
		}
	}
}

func roInsert(t *testing.T, e *engine.Engine, table string, from, to int, row func(int) []value.Value) {
	t.Helper()
	for start := from; start < to; start += 200 {
		var b strings.Builder
		fmt.Fprintf(&b, "INSERT INTO %s VALUES ", table)
		for id := start; id < min(start+200, to); id++ {
			if id > start {
				b.WriteString(", ")
			}
			var lits []string
			for _, v := range row(id) {
				lits = append(lits, roLit(v))
			}
			b.WriteString("(" + strings.Join(lits, ", ") + ")")
		}
		b.WriteString(";")
		roExec(t, e, b.String())
	}
}

// roEngineDir builds a data directory with engine.Open and returns what
// each table holds, keyed by the row's first column.
func roEngineDir(t *testing.T, dir string) (t1, t2 map[int64][]value.Value) {
	t.Helper()
	e, err := engine.Open(dir, engine.Options{})
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	roExec(t, e, "CREATE TABLE t1 (id INTEGER, k INTEGER, name TEXT, flag BOOLEAN);")
	roExec(t, e, "CREATE TABLE t2 (a INTEGER, b TEXT);")
	roExec(t, e, "CREATE INDEX t1_id ON t1(id) USING HASH;")
	roExec(t, e, "CREATE INDEX t1_k ON t1(k) USING BTREE;")
	roExec(t, e, "CREATE INDEX t2_b ON t2(b) USING BTREE;")
	roInsert(t, e, "t1", 0, roRows, roT1Row)
	roInsert(t, e, "t2", 0, 500, roT2Row)
	roExec(t, e, "UPDATE t1 SET name = '"+roUpdated+"' WHERE id < 100;")
	roExec(t, e, "DELETE FROM t1 WHERE id >= 2900 AND id < 2950;")
	roExec(t, e, "DELETE FROM t2 WHERE a > -10;")
	if err := e.Close(); err != nil {
		t.Fatalf("engine Close: %v", err)
	}
	t1, t2 = map[int64][]value.Value{}, map[int64][]value.Value{}
	for id := range roRows {
		if id >= 2900 && id < 2950 {
			continue
		}
		r := roT1Row(id)
		if id < 100 {
			r[2] = value.Text(roUpdated)
		}
		t1[int64(id)] = r
	}
	for id := 10; id < 500; id++ {
		t2[int64(-id)] = roT2Row(id)
	}
	return t1, t2
}

func roSameRow(got, want []value.Value) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Kind != w.Kind {
			return false
		}
		switch w.Kind {
		case value.KindInt:
			if g.I != w.I {
				return false
			}
		case value.KindText:
			if g.S != w.S {
				return false
			}
		case value.KindBool:
			if g.B != w.B {
				return false
			}
		}
	}
	return true
}

// roScanAll opens the heap in file f and checks it holds exactly want, each
// row once, keyed by its first column.
func roScanAll(t *testing.T, p *storage.Pool, f storage.FileID, cols []value.Kind, want map[int64][]value.Value, what string) {
	t.Helper()
	h, err := storage.OpenHeap(p, f)
	dkPinned0(t, p, "OpenHeap")
	if err != nil {
		t.Fatalf("%s: OpenHeap: %v", what, err)
	}
	seen := map[int64]bool{}
	c := h.Scan(cols)
	defer c.Close()
	for {
		_, row, ok, err := c.Next()
		if err != nil {
			t.Fatalf("%s: scan after %d rows: %v", what, len(seen), err)
		}
		if !ok {
			break
		}
		if len(row) == 0 || row[0].Kind != value.KindInt {
			t.Fatalf("%s: scanned row %v has no INT key", what, row)
		}
		key := row[0].I
		w, ok := want[key]
		if !ok {
			t.Fatalf("%s: scanned a row with key %d that the table doesn't hold: %v", what, key, row)
		}
		if seen[key] {
			t.Fatalf("%s: row with key %d scanned twice", what, key)
		}
		seen[key] = true
		if !roSameRow(row, w) {
			t.Fatalf("%s: row with key %d is %v, want %v", what, key, row, w)
		}
	}
	dkPinned0(t, p, "scan")
	if len(seen) != len(want) {
		t.Fatalf("%s: scanned %d rows, want %d", what, len(seen), len(want))
	}
}

func TestReadOnlyPoolReadsEngineDirUnchanged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	t1, t2 := roEngineDir(t, dir)
	before := roSnap(t, dir)
	for _, name := range []string{"t1.heap", "t2.heap", "t1.t1_id.idx", "t1.t1_k.idx", "t2.t2_b.idx", "wal", "catalog"} {
		if _, ok := before[name]; !ok {
			t.Fatalf("test bug: engine dir lacks %q (has %v)", name, roNames(t, dir))
		}
	}
	scratch := t.TempDir()
	// 16 frames, far fewer than the heaps' pages, so scanning evicts.
	p := roOpen(t, dir, scratch, 16)
	f1 := dkOpenNamed(t, p, "t1.heap")
	f2 := dkOpenNamed(t, p, "t2.heap")
	roScanAll(t, p, f1, roT1Cols, t1, "t1")
	roScanAll(t, p, f2, roT2Cols, t2, "t2")
	// A second scan reads every page again, from frames and from disk.
	roScanAll(t, p, f1, roT1Cols, t1, "t1 again")
	if st := p.Stats(); st.Writes != 0 {
		t.Fatalf("Stats().Writes = %d after scans on a read-only pool, want 0", st.Writes)
	}
	roSame(t, "after scans", dir, before)
	dkClose(t, p)
	roSame(t, "after Pool.Close", dir, before)
}

// D-48: OpenNamed opens O_RDONLY, so a directory and files without write
// permission open and read; nothing is created in dir.
func TestReadOnlyPoolNoWritePermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	dir := t.TempDir()
	pages := roPageFile(t, dir, "t.heap", 12)
	for _, n := range []string{"t.heap", "t.a.idx"} {
		if err := os.Chmod(filepath.Join(dir, n), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	before := roSnap(t, dir)
	p := roOpen(t, dir, t.TempDir(), 8)
	f := dkOpenNamed(t, p, "t.heap")
	if n := dkNumPages(t, p, f); n != len(pages) {
		t.Fatalf("NumPages = %d, want %d", n, len(pages))
	}
	for k := range pages {
		if got := roRead(t, p, f, storage.PageID(k)); !bytes.Equal(got, pages[k]) {
			t.Fatalf("page %d differs from the file's bytes", k)
		}
	}
	s := dkCreate(t, p, "s.idx", storage.Scratch)
	dkAllocWrite(t, p, s, dkPage(77))
	if got := dkRead(t, p, s, 0); !bytes.Equal(got, dkPage(77)) {
		t.Fatal("scratch page 0 differs from what was written")
	}
	roSame(t, "read-only permissions", dir, before)
	dkClose(t, p)
	roSame(t, "read-only permissions after Close", dir, before)
}

// --- acceptance 2: eviction on a read-only pool writes nothing ---------------

func TestReadOnlyPoolScanEvictsWithoutWriting(t *testing.T) {
	dir := t.TempDir()
	want := map[int64][]value.Value{}
	{
		p := dkOpen(t, dir)
		f := dkCreate(t, p, "h.heap", storage.Durable)
		h, err := storage.OpenHeap(p, f)
		if err != nil {
			t.Fatalf("OpenHeap on a new durable file: %v", err)
		}
		for id := 0; dkNumPages(t, p, f) < 100; id++ {
			row := []value.Value{value.Int(int64(id)), value.Text(roLong(id, 200))}
			if _, err := h.Insert(roT2Cols, row); err != nil {
				t.Fatalf("Insert %d: %v", id, err)
			}
			want[int64(id)] = row
		}
		dkFlush(t, p, f)
		dkClose(t, p)
	}
	before := roSnap(t, dir)
	p := roOpen(t, dir, t.TempDir(), 8)
	f := dkOpenNamed(t, p, "h.heap")
	if n := dkNumPages(t, p, f); n != 100 {
		t.Fatalf("NumPages = %d, want 100", n)
	}
	roScanAll(t, p, f, roT2Cols, want, "100-page heap")
	st := p.Stats()
	if st.Evictions == 0 {
		t.Fatalf("Stats() = %+v after reading 100 pages through 8 frames: no evictions", st)
	}
	if st.Writes != 0 {
		t.Fatalf("Stats().Writes = %d after a scan on a read-only pool, want 0", st.Writes)
	}
	if n := p.ResidentPages(); n > 8 {
		t.Fatalf("ResidentPages = %d, more than the 8 frames", n)
	}
	roSame(t, "after scan", dir, before)
	dkClose(t, p)
	roSame(t, "after Close", dir, before)
}

// --- acceptance 3: scratch files live in scratchDir ---------------------------

func TestReadOnlyPoolScratchInScratchDir(t *testing.T) {
	dir := t.TempDir()
	pages := roPageFile(t, dir, "t.heap", 20)
	before := roSnap(t, dir)
	scratch := t.TempDir()
	p := roOpen(t, dir, scratch, 8)
	d := dkOpenNamed(t, p, "t.heap")
	// The same name as an index file in dir: only scratchDir's copy is made.
	s := dkCreate(t, p, "t.a.idx", storage.Scratch)
	if names := roNames(t, scratch); !slices.Equal(names, []string{"t.a.idx"}) {
		t.Fatalf("scratchDir holds %v after CreateNamed(Scratch), want [t.a.idx]", names)
	}
	roSame(t, "after CreateNamed(Scratch)", dir, before)

	const n = 30
	for k := range n {
		if id := dkAllocWrite(t, p, s, dkPage(100+k)); id != storage.PageID(k) {
			t.Fatalf("scratch Allocate #%d got page %d", k, id)
		}
		// Durable pages read in between share the frames.
		if got := roRead(t, p, d, storage.PageID(k%20)); !bytes.Equal(got, pages[k%20]) {
			t.Fatalf("durable page %d differs from the file's bytes", k%20)
		}
	}
	if st := p.Stats(); st.Evictions == 0 {
		t.Fatalf("Stats() = %+v after %d scratch pages through 8 frames: no evictions", st, n)
	}
	info, err := os.Stat(filepath.Join(scratch, "t.a.idx"))
	if err != nil {
		t.Fatalf("stat scratch file: %v", err)
	}
	if info.Size() < storage.PageSize {
		t.Fatalf("scratch file is %d bytes after evictions, want at least one page", info.Size())
	}
	for k := range n {
		if got := dkRead(t, p, s, storage.PageID(k)); !bytes.Equal(got, dkPage(100+k)) {
			t.Fatalf("scratch page %d did not read back exactly", k)
		}
	}
	// Overwrite every page and read it all back again, through evictions.
	for k := range n {
		dkWrite(t, p, s, storage.PageID(k), dkPage(500+k))
	}
	for k := n - 1; k >= 0; k-- {
		if got := dkRead(t, p, s, storage.PageID(k)); !bytes.Equal(got, dkPage(500+k)) {
			t.Fatalf("rewritten scratch page %d did not read back exactly", k)
		}
	}
	if err := p.FlushFile(s); err != nil {
		t.Fatalf("FlushFile of a scratch file on a read-only pool: %v", err)
	}
	roSame(t, "after scratch writes", dir, before)
	if err := p.DropFile(s); err != nil {
		t.Fatalf("DropFile of a scratch file on a read-only pool: %v", err)
	}
	if names := roNames(t, scratch); len(names) != 0 {
		t.Fatalf("scratchDir holds %v after DropFile, want nothing", names)
	}
	roSame(t, "after scratch DropFile", dir, before)
	dkClose(t, p)
	roSame(t, "after Close", dir, before)
}

// --- acceptance 4: durable writes are refused ---------------------------------

func TestReadOnlyPoolRefusesDurableWrites(t *testing.T) {
	dir := t.TempDir()
	pages := roPageFile(t, dir, "t.heap", 5)
	before := roSnap(t, dir)

	t.Run("CreateNamed durable, new name", func(t *testing.T) {
		p := roOpen(t, dir, t.TempDir(), 8)
		_, err := p.CreateNamed("new.heap", storage.Durable)
		dkPinned0(t, p, "CreateNamed")
		roWantReadOnly(t, "CreateNamed(new.heap, Durable)", err)
		roSame(t, "after refused CreateNamed", dir, before)
		dkClose(t, p)
		roSame(t, "after Close", dir, before)
	})
	t.Run("CreateNamed durable, existing name", func(t *testing.T) {
		p := roOpen(t, dir, t.TempDir(), 8)
		_, err := p.CreateNamed("t.heap", storage.Durable)
		roWantReadOnly(t, "CreateNamed(t.heap, Durable)", err)
		roSame(t, "after refused CreateNamed", dir, before)
	})
	t.Run("Allocate", func(t *testing.T) {
		p := roOpen(t, dir, t.TempDir(), 8)
		f := dkOpenNamed(t, p, "t.heap")
		h, err := p.Allocate(f)
		if err == nil && h != nil {
			h.Release()
		}
		dkPinned0(t, p, "Allocate")
		roWantReadOnly(t, "Allocate on a durable file", err)
		if n := dkNumPages(t, p, f); n != len(pages) {
			t.Fatalf("NumPages = %d after a refused Allocate, want %d", n, len(pages))
		}
		for k := range pages {
			if got := roRead(t, p, f, storage.PageID(k)); !bytes.Equal(got, pages[k]) {
				t.Fatalf("page %d differs after a refused Allocate", k)
			}
		}
		roSame(t, "after refused Allocate", dir, before)
		dkClose(t, p)
		roSame(t, "after Close", dir, before)
	})
	t.Run("FlushFile of a changed page", func(t *testing.T) {
		p := roOpen(t, dir, t.TempDir(), 8)
		f := dkOpenNamed(t, p, "t.heap")
		roDirty(t, p, f, 2)
		err := p.FlushFile(f)
		dkPinned0(t, p, "FlushFile")
		roWantReadOnly(t, "FlushFile after a change to a durable page", err)
		roSame(t, "after refused FlushFile", dir, before)
		dkClose(t, p)
		roSame(t, "after Close", dir, before)
	})
	t.Run("DropFile", func(t *testing.T) {
		p := roOpen(t, dir, t.TempDir(), 8)
		f := dkOpenNamed(t, p, "t.heap")
		roRead(t, p, f, 0)
		roWantReadOnly(t, "DropFile of a durable file", p.DropFile(f))
		roSame(t, "after refused DropFile", dir, before)
		// The file is still in the pool, as it was.
		if n := dkNumPages(t, p, f); n != len(pages) {
			t.Fatalf("NumPages = %d after a refused DropFile, want %d", n, len(pages))
		}
		for k := range pages {
			if got := roRead(t, p, f, storage.PageID(k)); !bytes.Equal(got, pages[k]) {
				t.Fatalf("page %d differs after a refused DropFile", k)
			}
		}
		dkClose(t, p)
		roSame(t, "after Close", dir, before)
	})
	t.Run("OpenNamed of a missing file", func(t *testing.T) {
		p := roOpen(t, dir, t.TempDir(), 8)
		_, err := p.OpenNamed("missing.heap")
		dkWantExec(t, "OpenNamed(missing.heap)", err)
		roSame(t, "after OpenNamed of a missing file", dir, before)
	})
}

// --- acceptance 5: evicting a dirty durable page is refused ---------------------

func TestReadOnlyPoolDirtyEvictionRefused(t *testing.T) {
	dir := t.TempDir()
	roPageFile(t, dir, "t.heap", 20)
	before := roSnap(t, dir)

	// Every frame holds a changed durable page, so whatever the victim, it
	// is dirty and durable.
	fill := func(t *testing.T, p *storage.Pool, f storage.FileID) {
		t.Helper()
		for k := range 8 {
			roDirty(t, p, f, storage.PageID(k))
		}
		if n := p.ResidentPages(); n != 8 {
			t.Fatalf("test bug: ResidentPages = %d, want 8", n)
		}
	}

	t.Run("Fetch", func(t *testing.T) {
		p := roOpen(t, dir, t.TempDir(), 8)
		f := dkOpenNamed(t, p, "t.heap")
		fill(t, p, f)
		h, err := p.Fetch(f, 8)
		if err == nil && h != nil {
			h.ReleaseClean()
		}
		dkPinned0(t, p, "Fetch")
		roWantReadOnly(t, "Fetch that evicts a dirty durable page", err)
		roSame(t, "after refused eviction", dir, before)
		dkClose(t, p)
		roSame(t, "after Close", dir, before)
	})
	t.Run("Allocate", func(t *testing.T) {
		p := roOpen(t, dir, t.TempDir(), 8)
		f := dkOpenNamed(t, p, "t.heap")
		s := dkCreate(t, p, "s.idx", storage.Scratch)
		fill(t, p, f)
		h, err := p.Allocate(s)
		if err == nil && h != nil {
			h.Release()
		}
		dkPinned0(t, p, "Allocate")
		roWantReadOnly(t, "Allocate that evicts a dirty durable page", err)
		if n := dkNumPages(t, p, s); n != 0 {
			t.Fatalf("scratch NumPages = %d after a refused Allocate, want 0", n)
		}
		roSame(t, "after refused eviction", dir, before)
		dkClose(t, p)
		roSame(t, "after Close", dir, before)
	})
	t.Run("clean pages evict", func(t *testing.T) {
		// Control: the same reads, released clean, evict freely.
		p := roOpen(t, dir, t.TempDir(), 8)
		f := dkOpenNamed(t, p, "t.heap")
		for k := range 20 {
			roRead(t, p, f, storage.PageID(k))
		}
		if st := p.Stats(); st.Evictions == 0 || st.Writes != 0 {
			t.Fatalf("Stats() = %+v after 20 clean reads through 8 frames, want evictions and no writes", st)
		}
		roSame(t, "after clean evictions", dir, before)
	})
}

// --- acceptance 6: OpenPoolReadOnly's argument errors -------------------------

func TestReadOnlyPoolOpenErrors(t *testing.T) {
	try := func(t *testing.T, what, dir, scratch string, frames int) {
		t.Helper()
		p, err := storage.OpenPoolReadOnly(dir, scratch, frames)
		if err == nil && p != nil {
			_ = p.Close()
		}
		dkWantExec(t, what, err)
	}

	t.Run("missing dir", func(t *testing.T) {
		base, scratch := t.TempDir(), t.TempDir()
		bBefore, sBefore := roSnap(t, base), roSnap(t, scratch)
		try(t, "missing dir", filepath.Join(base, "data"), scratch, 8)
		roSame(t, "missing dir: parent", base, bBefore)
		roSame(t, "missing dir: scratchDir", scratch, sBefore)
	})
	t.Run("regular file as dir", func(t *testing.T) {
		base, scratch := t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(base, "data"), []byte("not a directory"), 0o644); err != nil {
			t.Fatal(err)
		}
		bBefore, sBefore := roSnap(t, base), roSnap(t, scratch)
		try(t, "regular file as dir", filepath.Join(base, "data"), scratch, 8)
		roSame(t, "regular file as dir: parent", base, bBefore)
		roSame(t, "regular file as dir: scratchDir", scratch, sBefore)
	})
	t.Run("missing scratchDir", func(t *testing.T) {
		dir, base := t.TempDir(), t.TempDir()
		roPageFile(t, dir, "t.heap", 1)
		dBefore, bBefore := roSnap(t, dir), roSnap(t, base)
		try(t, "missing scratchDir", dir, filepath.Join(base, "scratch"), 8)
		roSame(t, "missing scratchDir: dir", dir, dBefore)
		roSame(t, "missing scratchDir: its parent", base, bBefore)
	})
	t.Run("7 frames", func(t *testing.T) {
		dir, scratch := t.TempDir(), t.TempDir()
		roPageFile(t, dir, "t.heap", 1)
		dBefore, sBefore := roSnap(t, dir), roSnap(t, scratch)
		try(t, "7 frames", dir, scratch, 7)
		roSame(t, "7 frames: dir", dir, dBefore)
		roSame(t, "7 frames: scratchDir", scratch, sBefore)
		// 8 frames is the smallest pool accepted.
		p := roOpen(t, dir, scratch, 8)
		dkClose(t, p)
		roSame(t, "8 frames: dir", dir, dBefore)
	})
}
