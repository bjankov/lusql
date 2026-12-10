package index_test

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/index"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 58: indexes in named scratch files on a bounded pool
// (D-23, D-25, D-26, D-33, D-34, D-36, D-46).
//
// Every index call goes through scCall, which checks that the pool's Pinned
// is the same after the call as before it, success or error. Scans are
// compared in the order they return against a sorted model (D-45: results
// are never sorted). Hash Lookups are defined to return RIDs "in no
// particular order", so they are compared as sets.

// --- helpers ----------------------------------------------------------------

func scDiskPool(t *testing.T, frames int) *storage.Pool {
	t.Helper()
	p, err := storage.OpenPool(t.TempDir(), frames)
	if err != nil {
		t.Fatalf("OpenPool(%d frames): %v", frames, err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func scNamed(t *testing.T, p *storage.Pool, name string, kind storage.FileKind) storage.FileID {
	t.Helper()
	f, err := p.CreateNamed(name, kind)
	if err != nil {
		t.Fatalf("CreateNamed(%q): %v", name, err)
	}
	return f
}

func scPages(t *testing.T, p *storage.Pool, f storage.FileID) int {
	t.Helper()
	n, err := p.NumPages(f)
	if err != nil {
		t.Fatalf("NumPages(%d): %v", f, err)
	}
	return n
}

func scIsExec(err error) bool {
	var e *dberr.ExecError
	return errors.As(err, &e)
}

// scCall runs one index call and checks that Pinned is unchanged by it.
func scCall(t *testing.T, p *storage.Pool, what string, fn func() error) error {
	t.Helper()
	before := p.Pinned()
	err := fn()
	if after := p.Pinned(); after != before {
		t.Fatalf("%s (err = %v): Pinned = %d after the call, %d before", what, err, after, before)
	}
	return err
}

func scHashIn(t *testing.T, p *storage.Pool, f storage.FileID) *index.Hash {
	t.Helper()
	var h *index.Hash
	err := scCall(t, p, "NewHashIn", func() (err error) { h, err = index.NewHashIn(p, f); return })
	if err != nil {
		t.Fatalf("NewHashIn(%d): %v", f, err)
	}
	if h == nil {
		t.Fatalf("NewHashIn(%d): nil index", f)
	}
	return h
}

func scBTreeIn(t *testing.T, p *storage.Pool, f storage.FileID, kind value.Kind) *index.BTree {
	t.Helper()
	var tr *index.BTree
	err := scCall(t, p, "NewBTreeIn", func() (err error) { tr, err = index.NewBTreeIn(p, f, kind); return })
	if err != nil {
		t.Fatalf("NewBTreeIn(%d, %v): %v", f, kind, err)
	}
	if tr == nil {
		t.Fatalf("NewBTreeIn(%d, %v): nil tree", f, kind)
	}
	return tr
}

func scHInsert(t *testing.T, p *storage.Pool, h *index.Hash, k uint64, r storage.RID) {
	t.Helper()
	if err := scCall(t, p, "hash Insert", func() error { return h.Insert(k, r) }); err != nil {
		t.Fatalf("hash Insert(%#x, %v): %v", k, r, err)
	}
}

func scHDelete(t *testing.T, p *storage.Pool, h *index.Hash, k uint64, r storage.RID) {
	t.Helper()
	if err := scCall(t, p, "hash Delete", func() error { return h.Delete(k, r) }); err != nil {
		t.Fatalf("hash Delete(%#x, %v): %v", k, r, err)
	}
}

func scHLookup(t *testing.T, p *storage.Pool, h *index.Hash, k uint64) []storage.RID {
	t.Helper()
	var got []storage.RID
	err := scCall(t, p, "hash Lookup", func() (err error) { got, err = h.Lookup(k); return })
	if err != nil {
		t.Fatalf("hash Lookup(%#x): %v", k, err)
	}
	return got
}

// scSameRIDs reports whether got holds exactly the RIDs of want, each once.
func scSameRIDs(got []storage.RID, want ridSet) string {
	seen := ridSet{}
	for _, r := range got {
		if _, dup := seen[r]; dup {
			return fmt.Sprintf("RID %v returned twice", r)
		}
		seen[r] = struct{}{}
		if _, ok := want[r]; !ok {
			return fmt.Sprintf("unexpected RID %v", r)
		}
	}
	if len(seen) != len(want) {
		return fmt.Sprintf("%d RIDs, want %d", len(seen), len(want))
	}
	return ""
}

func scHExpect(t *testing.T, p *storage.Pool, h *index.Hash, k uint64, want ridSet) {
	t.Helper()
	if d := scSameRIDs(scHLookup(t, p, h, k), want); d != "" {
		t.Fatalf("hash Lookup(%#x): %s", k, d)
	}
}

func scBInsert(t *testing.T, p *storage.Pool, tr *index.BTree, v value.Value, r storage.RID) {
	t.Helper()
	if err := scCall(t, p, "btree Insert", func() error { return tr.Insert(v, r) }); err != nil {
		t.Fatalf("btree Insert(%v): %v", btEntry{v, r}, err)
	}
}

func scBDelete(t *testing.T, p *storage.Pool, tr *index.BTree, v value.Value, r storage.RID) {
	t.Helper()
	if err := scCall(t, p, "btree Delete", func() error { return tr.Delete(v, r) }); err != nil {
		t.Fatalf("btree Delete(%v): %v", btEntry{v, r}, err)
	}
}

// scScan runs Scan and drains the cursor, checking Pinned around Scan, every
// Next and Close.
func scScan(t *testing.T, p *storage.Pool, tr *index.BTree, lo, hi index.Bound) []btEntry {
	t.Helper()
	what := fmt.Sprintf("Scan(%v, %v)", lo, hi)
	var c *index.Cursor
	if err := scCall(t, p, what, func() (err error) { c, err = tr.Scan(lo, hi); return }); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if c == nil {
		t.Fatalf("%s: nil cursor", what)
	}
	var out []btEntry
	for {
		var v value.Value
		var r storage.RID
		var ok bool
		err := scCall(t, p, what+": Next", func() (err error) { v, r, ok, err = c.Next(); return })
		if err != nil {
			c.Close()
			t.Fatalf("%s: Next: %v", what, err)
		}
		if !ok {
			break
		}
		out = append(out, btEntry{v, r})
		if len(out) > 1_000_000 {
			c.Close()
			t.Fatalf("%s: Next never ends", what)
		}
	}
	scCall(t, p, what+": Close", func() error { c.Close(); return nil })
	return out
}

func scBExpect(t *testing.T, p *storage.Pool, tr *index.BTree, sorted []btEntry, lo, hi index.Bound, what string) {
	t.Helper()
	btExpect(t, scScan(t, p, tr, lo, hi), btSlice(sorted, lo, hi), fmt.Sprintf("%s: Scan(%v, %v)", what, lo, hi))
}

// scResident counts the resident pages of file f.
func scResident(t *testing.T, p *storage.Pool, f storage.FileID) int {
	t.Helper()
	n := 0
	for i := 0; i < scPages(t, p, f); i++ {
		if p.Resident(f, storage.PageID(i)) {
			n++
		}
	}
	return n
}

// scHold allocates n pages in file f, fills page i with byte 0xC0+i and
// returns the still pinned handles.
func scHold(t *testing.T, p *storage.Pool, f storage.FileID, n int) []*storage.Handle {
	t.Helper()
	var hs []*storage.Handle
	for i := 0; i < n; i++ {
		hd, err := p.Allocate(f)
		if err != nil {
			t.Fatalf("Allocate page %d of the caller's file: %v", i, err)
		}
		d := hd.Data()
		for j := range d {
			d[j] = byte(0xC0 + i)
		}
		hs = append(hs, hd)
	}
	return hs
}

// scHeldIntact checks that the handles from scHold are still pinned,
// resident and unchanged.
func scHeldIntact(t *testing.T, p *storage.Pool, f storage.FileID, hs []*storage.Handle, what string) {
	t.Helper()
	if got := p.Pinned(); got != len(hs) {
		t.Fatalf("%s: Pinned = %d, want the caller's %d pins", what, got, len(hs))
	}
	for i, hd := range hs {
		if !p.Resident(f, hd.ID()) {
			t.Fatalf("%s: the caller's pinned page %d is no longer resident", what, hd.ID())
		}
		d := hd.Data()
		if len(d) != storage.PageSize {
			t.Fatalf("%s: the caller's pinned page %d has %d bytes", what, hd.ID(), len(d))
		}
		for j, b := range d {
			if b != byte(0xC0+i) {
				t.Fatalf("%s: byte %d of the caller's pinned page %d = %#x, want %#x", what, j, hd.ID(), b, byte(0xC0+i))
			}
		}
	}
}

// scRandBounded returns a random range (each side inclusive, exclusive or,
// rarely, unbounded) around values drawn from vals.
func scRandRange(next func() int, vals []value.Value) (index.Bound, index.Bound) {
	side := func() index.Bound {
		v := vals[next()%len(vals)]
		switch next() % 5 {
		case 0:
			return excl(v)
		case 1:
			return unb
		default:
			return incl(v)
		}
	}
	lo, hi := side(), side()
	if lo.Value.Kind != value.KindNull && hi.Value.Kind != value.KindNull {
		if c, _ := value.Compare(lo.Value, hi.Value); c > 0 {
			lo, hi = hi, lo
		}
	}
	return lo, hi
}

// --- NewHashIn / NewBTreeIn: which files they take ------------------------

type scSource struct {
	name string
	pool func(t *testing.T) *storage.Pool
	file func(t *testing.T, p *storage.Pool, name string) storage.FileID
}

func scSources() []scSource {
	return []scSource{
		{"disk pool, scratch file",
			func(t *testing.T) *storage.Pool { return scDiskPool(t, 8) },
			func(t *testing.T, p *storage.Pool, name string) storage.FileID {
				return scNamed(t, p, name, storage.Scratch)
			}},
		{"memory pool, CreateNamed scratch file",
			func(t *testing.T) *storage.Pool { return storage.NewMemPool() },
			func(t *testing.T, p *storage.Pool, name string) storage.FileID {
				return scNamed(t, p, name, storage.Scratch)
			}},
		{"memory pool, CreateNamed durable file",
			func(t *testing.T) *storage.Pool { return storage.NewMemPool() },
			func(t *testing.T, p *storage.Pool, name string) storage.FileID {
				return scNamed(t, p, name, storage.Durable)
			}},
	}
}

func TestScratchNewHashInUsesFileF(t *testing.T) {
	for _, src := range scSources() {
		t.Run(src.name, func(t *testing.T) {
			p := src.pool(t)
			before := src.file(t, p, "a.idx")
			f := src.file(t, p, "t.i.idx")
			after := src.file(t, p, "z.idx")
			h := scHashIn(t, p, f)
			if h.File() != f {
				t.Fatalf("File() = %d, want %d", h.File(), f)
			}
			if n := scPages(t, p, f); n == 0 {
				t.Fatalf("NumPages(f) = 0 after NewHashIn, want the index's pages in f")
			}
			m := model{}
			for i := 0; i < 2000; i++ {
				k := uint64(i%700) * 0x9E3779B97F4A7C15
				m.add(k, ridOf(i))
				scHInsert(t, p, h, k, ridOf(i))
			}
			for i := 0; i < 700; i++ {
				k := uint64(i) * 0x9E3779B97F4A7C15
				scHExpect(t, p, h, k, m[k])
			}
			scHExpect(t, p, h, 12345, ridSet{})
			if n := scPages(t, p, f); n < 2000/292 {
				t.Fatalf("NumPages(f) = %d after 2000 entries, want them stored in f", n)
			}
			for _, o := range []storage.FileID{before, after} {
				if n := scPages(t, p, o); n != 0 {
					t.Fatalf("NumPages of another file = %d, want 0", n)
				}
			}
		})
	}
}

func TestScratchNewBTreeInUsesFileF(t *testing.T) {
	for _, src := range scSources() {
		for _, kind := range []value.Kind{value.KindInt, value.KindText, value.KindBool} {
			t.Run(fmt.Sprintf("%s/%v", src.name, kind), func(t *testing.T) {
				p := src.pool(t)
				before := src.file(t, p, "a.idx")
				f := src.file(t, p, "t.i.idx")
				after := src.file(t, p, "z.idx")
				tr := scBTreeIn(t, p, f, kind)
				if tr.File() != f {
					t.Fatalf("File() = %d, want %d", tr.File(), f)
				}
				if n := scPages(t, p, f); n == 0 {
					t.Fatalf("NumPages(f) = 0 after NewBTreeIn, want the tree's pages in f")
				}
				if got := scScan(t, p, tr, unb, unb); len(got) != 0 {
					t.Fatalf("Scan of a new tree: %v, want no entries", got)
				}
				key := func(i int) value.Value {
					switch kind {
					case value.KindInt:
						return value.Int(int64(i*7919%1000 - 500))
					case value.KindText:
						return value.Text(fmt.Sprintf("k%04d-%s", i*7919%1000, strings.Repeat("x", 200)))
					default:
						return value.Bool(i%3 == 0)
					}
				}
				var model []btEntry
				for i := 0; i < 1000; i++ {
					e := btEntry{key(i), btRID(i)}
					model = append(model, e)
					scBInsert(t, p, tr, e.v, e.r)
				}
				sorted := btSorted(model)
				scBExpect(t, p, tr, sorted, unb, unb, "after 1000 inserts")
				if kind != value.KindBool {
					scBExpect(t, p, tr, sorted, incl(key(10)), excl(key(20)), "after 1000 inserts")
				}
				if n := scPages(t, p, f); n < 2 {
					t.Fatalf("NumPages(f) = %d after 1000 entries, want them stored in f", n)
				}
				for _, o := range []storage.FileID{before, after} {
					if n := scPages(t, p, o); n != 0 {
						t.Fatalf("NumPages of another file = %d, want 0", n)
					}
				}
			})
		}
	}
}

// Two indexes in two scratch files of one pool stay apart.
func TestScratchTwoIndexesInTwoFiles(t *testing.T) {
	p := scDiskPool(t, 8)
	fh := scNamed(t, p, "t.h.idx", storage.Scratch)
	fb := scNamed(t, p, "t.b.idx", storage.Scratch)
	h := scHashIn(t, p, fh)
	tr := scBTreeIn(t, p, fb, value.KindInt)
	if h.File() != fh || tr.File() != fb {
		t.Fatalf("File() = %d and %d, want %d and %d", h.File(), tr.File(), fh, fb)
	}
	m := model{}
	var bm []btEntry
	for i := 0; i < 5000; i++ {
		k := uint64(i % 1500)
		m.add(k, ridOf(i))
		scHInsert(t, p, h, k, ridOf(i))
		e := btEntry{value.Int(int64(i % 1300)), btRID(i)}
		bm = append(bm, e)
		scBInsert(t, p, tr, e.v, e.r)
	}
	for k := uint64(0); k < 1500; k++ {
		scHExpect(t, p, h, k, m[k])
	}
	sorted := btSorted(bm)
	scBExpect(t, p, tr, sorted, unb, unb, "two indexes")
	scBExpect(t, p, tr, sorted, incl(value.Int(100)), incl(value.Int(105)), "two indexes")
}

// scFileState records a file's page count and every page's bytes.
type scFileState struct {
	n     int
	pages [][]byte
}

func scSnapFile(t *testing.T, p *storage.Pool, f storage.FileID) scFileState {
	t.Helper()
	s := scFileState{n: scPages(t, p, f)}
	for i := 0; i < s.n; i++ {
		hd, err := p.Fetch(f, storage.PageID(i))
		if err != nil {
			t.Fatalf("Fetch(%d, %d): %v", f, i, err)
		}
		s.pages = append(s.pages, append([]byte(nil), hd.Data()...))
		hd.Release()
	}
	return s
}

func scSameFile(t *testing.T, p *storage.Pool, f storage.FileID, before scFileState, what string) {
	t.Helper()
	now := scSnapFile(t, p, f)
	if now.n != before.n {
		t.Fatalf("%s: NumPages(f) = %d, was %d", what, now.n, before.n)
	}
	for i := range now.pages {
		if string(now.pages[i]) != string(before.pages[i]) {
			t.Fatalf("%s: page %d of f changed", what, i)
		}
	}
}

// scNewInFails calls NewHashIn or NewBTreeIn and checks it fails with an
// ExecError, leaving Pinned unchanged.
func scNewInFails(t *testing.T, p *storage.Pool, f storage.FileID, hash bool, what string) {
	t.Helper()
	name := "NewBTreeIn"
	if hash {
		name = "NewHashIn"
	}
	err := scCall(t, p, name, func() error {
		if hash {
			_, err := index.NewHashIn(p, f)
			return err
		}
		_, err := index.NewBTreeIn(p, f, value.KindInt)
		return err
	})
	if !scIsExec(err) {
		t.Fatalf("%s %s: err = %v (%T), want *dberr.ExecError", name, what, err, err)
	}
}

func TestScratchNewInRejectsFileWithPages(t *testing.T) {
	for _, src := range scSources() {
		for _, hash := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/hash=%t", src.name, hash), func(t *testing.T) {
				p := src.pool(t)

				// One page, written by the caller.
				f1 := src.file(t, p, "one.idx")
				hd, err := p.Allocate(f1)
				if err != nil {
					t.Fatal(err)
				}
				for j := range hd.Data() {
					hd.Data()[j] = 0xAB
				}
				hd.Release()
				s1 := scSnapFile(t, p, f1)
				scNewInFails(t, p, f1, hash, "on a file with one page")
				scSameFile(t, p, f1, s1, "after the failed call on a file with one page")

				// Three pages, the last one all 0xFF.
				f3 := src.file(t, p, "three.idx")
				for i := 0; i < 3; i++ {
					hd, err := p.Allocate(f3)
					if err != nil {
						t.Fatal(err)
					}
					for j := range hd.Data() {
						hd.Data()[j] = byte(0xFD + i)
					}
					hd.Release()
				}
				s3 := scSnapFile(t, p, f3)
				scNewInFails(t, p, f3, hash, "on a file with three pages")
				scSameFile(t, p, f3, s3, "after the failed call on a file with three pages")
			})
		}
	}
}

// A file already holding an index is not empty: a second NewHashIn or
// NewBTreeIn on it fails and the first index keeps working.
func TestScratchNewInRejectsFileHoldingAnIndex(t *testing.T) {
	p := scDiskPool(t, 8)
	fh := scNamed(t, p, "t.h.idx", storage.Scratch)
	fb := scNamed(t, p, "t.b.idx", storage.Scratch)
	h := scHashIn(t, p, fh)
	tr := scBTreeIn(t, p, fb, value.KindInt)
	m := model{}
	var bm []btEntry
	for i := 0; i < 3000; i++ {
		k := uint64(i % 1000)
		m.add(k, ridOf(i))
		scHInsert(t, p, h, k, ridOf(i))
		e := btEntry{value.Int(int64(i % 900)), btRID(i)}
		bm = append(bm, e)
		scBInsert(t, p, tr, e.v, e.r)
	}
	sh, sb := scSnapFile(t, p, fh), scSnapFile(t, p, fb)
	for _, f := range []storage.FileID{fh, fb} {
		scNewInFails(t, p, f, true, "on a file holding an index")
		scNewInFails(t, p, f, false, "on a file holding an index")
	}
	scSameFile(t, p, fh, sh, "hash file after failed NewHashIn/NewBTreeIn")
	scSameFile(t, p, fb, sb, "btree file after failed NewHashIn/NewBTreeIn")
	for k := uint64(0); k < 1000; k++ {
		scHExpect(t, p, h, k, m[k])
	}
	scBExpect(t, p, tr, btSorted(bm), unb, unb, "after failed NewHashIn/NewBTreeIn")
}

// A memory file from CreateFile holding pages is rejected too.
func TestScratchNewInRejectsCreateFileWithPages(t *testing.T) {
	p := storage.NewMemPool()
	f := p.CreateFile()
	hd, err := p.Allocate(f)
	if err != nil {
		t.Fatal(err)
	}
	for j := range hd.Data() {
		hd.Data()[j] = 0x01
	}
	hd.Release()
	s := scSnapFile(t, p, f)
	scNewInFails(t, p, f, true, "on a CreateFile file with a page")
	scNewInFails(t, p, f, false, "on a CreateFile file with a page")
	scSameFile(t, p, f, s, "after the failed calls")
}

func TestScratchNewInRejectsMissingFile(t *testing.T) {
	for _, src := range scSources() {
		for _, hash := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/hash=%t", src.name, hash), func(t *testing.T) {
				p := src.pool(t)
				live := src.file(t, p, "live.idx")
				dropped := src.file(t, p, "gone.idx")
				if err := p.DropFile(dropped); err != nil {
					t.Fatalf("DropFile: %v", err)
				}
				never := live + dropped + 1000
				for _, f := range []storage.FileID{dropped, never} {
					if _, err := p.NumPages(f); err == nil {
						t.Fatalf("NumPages(%d) of a missing file: nil error", f)
					}
					scNewInFails(t, p, f, hash, fmt.Sprintf("on missing file %d", f))
					if n, err := p.NumPages(f); err == nil {
						t.Fatalf("NumPages(%d) after the failed call = %d, nil error: the file now exists", f, n)
					}
				}
				if n := scPages(t, p, live); n != 0 {
					t.Fatalf("NumPages of an untouched file = %d, want 0", n)
				}
			})
		}
	}
}

// --- hash index on an 8-frame pool ----------------------------------------

func TestScratchHash50000OnEightFrames(t *testing.T) {
	const n = 50000
	p := scDiskPool(t, 8)
	f := scNamed(t, p, "t.h.idx", storage.Scratch)
	h := scHashIn(t, p, f)
	rng := btRand(58_0001)
	m := model{}
	var keys []uint64
	for i := 0; i < n; i++ {
		var k uint64
		if len(keys) > 0 && rng.IntN(10) == 0 {
			k = keys[rng.IntN(len(keys))] // a second RID for an existing key
		} else {
			k = rng.Uint64()
			if _, ok := m[k]; !ok {
				keys = append(keys, k)
			}
		}
		r := storage.RID{Page: storage.PageID(rng.IntN(1 << 20)), Slot: storage.SlotID(rng.IntN(1 << 12))}
		if m.has(k, r) {
			continue
		}
		m.add(k, r)
		scHInsert(t, p, h, k, r)
	}
	for _, k := range keys {
		scHExpect(t, p, h, k, m[k])
	}
	for i := 0; i < 2000; i++ {
		k := rng.Uint64()
		if _, ok := m[k]; ok {
			continue
		}
		scHExpect(t, p, h, k, ridSet{})
	}
	if got, limit := scPages(t, p, f), n/32+128; got > limit {
		t.Fatalf("NumPages = %d after %d entries, want at most %d", got, n, limit)
	}
	if ev := p.Stats().Evictions; ev == 0 {
		t.Fatalf("Evictions = 0 after %d entries on an 8-frame pool, want > 0", n)
	}
	if got := scResident(t, p, f); got > 8 {
		t.Fatalf("%d pages resident on an 8-frame pool, want at most 8", got)
	}
}

// --- B+ trees on an 8-frame pool ------------------------------------------

// scTreeRun inserts model into tr, checks full, bounded and empty scans,
// deletes every entry in seeded random order (checking scans along the way),
// checks every scan is then empty, and finally inserts fresh entries.
func scTreeRun(t *testing.T, p *storage.Pool, tr *index.BTree, model []btEntry, vals []value.Value, empties [][2]index.Bound, fresh []btEntry, seed uint64) {
	t.Helper()
	rng := btRand(seed)
	next := func() int { return rng.IntN(1 << 30) }
	for _, e := range model {
		scBInsert(t, p, tr, e.v, e.r)
	}
	sorted := btSorted(model)
	scBExpect(t, p, tr, sorted, unb, unb, "full")
	for i := 0; i < 40; i++ {
		lo, hi := scRandRange(next, vals)
		scBExpect(t, p, tr, sorted, lo, hi, "bounded")
	}
	for _, b := range empties {
		if got := scScan(t, p, tr, b[0], b[1]); len(got) != 0 {
			t.Fatalf("empty range Scan(%v, %v): %d entries, first %v", b[0], b[1], len(got), got[0])
		}
	}

	order := append([]btEntry(nil), model...)
	rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	left := map[int]bool{}
	for i := range order {
		left[i] = true
	}
	step := len(order) / 8
	for i, e := range order {
		scBDelete(t, p, tr, e.v, e.r)
		delete(left, i)
		if (i+1)%step == 0 && i+1 < len(order) {
			var rest []btEntry
			for j := range order {
				if left[j] {
					rest = append(rest, order[j])
				}
			}
			rs := btSorted(rest)
			what := fmt.Sprintf("after %d deletes", i+1)
			scBExpect(t, p, tr, rs, unb, unb, what)
			for k := 0; k < 5; k++ {
				lo, hi := scRandRange(next, vals)
				scBExpect(t, p, tr, rs, lo, hi, what)
			}
		}
	}
	if got := scScan(t, p, tr, unb, unb); len(got) != 0 {
		t.Fatalf("full Scan after deleting every entry: %d entries, first %v", len(got), got[0])
	}
	for i := 0; i < 20; i++ {
		lo, hi := scRandRange(next, vals)
		if got := scScan(t, p, tr, lo, hi); len(got) != 0 {
			t.Fatalf("Scan(%v, %v) after deleting every entry: %d entries, first %v", lo, hi, len(got), got[0])
		}
	}
	for _, e := range model[:10] {
		err := scCall(t, p, "Delete on an emptied tree", func() error { return tr.Delete(e.v, e.r) })
		if !scIsExec(err) {
			t.Fatalf("Delete(%v) on an emptied tree: err = %v (%T), want *dberr.ExecError", e, err, err)
		}
	}

	for _, e := range fresh {
		scBInsert(t, p, tr, e.v, e.r)
	}
	fs := btSorted(fresh)
	scBExpect(t, p, tr, fs, unb, unb, "after reinserting")
	for i := 0; i < 10; i++ {
		lo, hi := scRandRange(next, vals)
		scBExpect(t, p, tr, fs, lo, hi, "after reinserting")
	}
}

func TestScratchBTreeInt50000OnEightFrames(t *testing.T) {
	const n = 50000
	p := scDiskPool(t, 8)
	f := scNamed(t, p, "t.b.idx", storage.Scratch)
	tr := scBTreeIn(t, p, f, value.KindInt)
	rng := btRand(58_0002)
	var model []btEntry
	for _, v := range []int64{math.MinInt64, math.MaxInt64, -1, 0, 1} {
		model = append(model, btEntry{value.Int(v), btRID(len(model))})
	}
	for len(model) < n {
		v := int64(rng.IntN(40000)-20000) * 3 // multiples of 3 leave gaps
		model = append(model, btEntry{value.Int(v), btRID(len(model))})
	}
	vals := []value.Value{value.Int(math.MinInt64), value.Int(math.MaxInt64), value.Int(0)}
	for i := 0; i < 60; i++ {
		vals = append(vals, model[rng.IntN(len(model))].v, value.Int(int64(rng.IntN(130000)-65000)))
	}
	empties := [][2]index.Bound{
		{excl(value.Int(1)), excl(value.Int(3))},                     // a gap between 1 and 3
		{excl(value.Int(301)), incl(value.Int(302))},                 // not multiples of 3
		{incl(value.Int(100)), incl(value.Int(-100))},                // lo above hi
		{excl(value.Int(0)), excl(value.Int(0))},                     // empty at a present value
		{excl(value.Int(math.MaxInt64)), unb},                        // above the largest
		{unb, excl(value.Int(math.MinInt64))},                        // below the smallest
		{incl(value.Int(70000)), incl(value.Int(math.MaxInt64 - 1))}, // above every non-special
	}
	var fresh []btEntry
	for i := 0; i < 3000; i++ {
		fresh = append(fresh, btEntry{value.Int(int64(rng.IntN(500))), btRID(n + i)})
	}
	scTreeRun(t, p, tr, model, vals, empties, fresh, 58_0003)
}

func TestScratchBTreeText3000OnEightFrames(t *testing.T) {
	const n = 3000
	p := scDiskPool(t, 8)
	f := scNamed(t, p, "t.s.idx", storage.Scratch)
	tr := scBTreeIn(t, p, f, value.KindText)
	rng := btRand(58_0004)
	text := func(size int) value.Value {
		// A 3-letter alphabet makes long shared prefixes common.
		b := make([]byte, size)
		for i := range b {
			b[i] = "abc"[rng.IntN(3)]
		}
		return value.Text(string(b))
	}
	var model []btEntry
	add := func(v value.Value) { model = append(model, btEntry{v, btRID(len(model))}) }
	add(value.Text(""))
	add(value.Text(""))
	for i := 0; i < 40; i++ {
		add(text(index.MaxKeySize)) // exactly the limit: three fill a node
	}
	for i := 0; i < 20; i++ {
		add(text(index.MaxKeySize - 1))
	}
	for len(model) < n {
		switch rng.IntN(4) {
		case 0:
			add(model[rng.IntN(len(model))].v) // duplicate value, new RID
		case 1:
			add(text(rng.IntN(8)))
		default:
			add(text(rng.IntN(index.MaxKeySize + 1)))
		}
	}
	var vals []value.Value
	for i := 0; i < 60; i++ {
		vals = append(vals, model[rng.IntN(len(model))].v, text(rng.IntN(6)))
	}
	empties := [][2]index.Bound{
		{excl(value.Text("d")), unb},                   // every key is below "d"
		{incl(value.Text("c")), incl(value.Text("a"))}, // lo above hi
		{excl(value.Text("")), excl(value.Text("a"))},  // nothing between "" and "a"
		{unb, excl(value.Text(""))},                    // below the smallest
	}
	var fresh []btEntry
	for i := 0; i < 300; i++ {
		fresh = append(fresh, btEntry{text(rng.IntN(index.MaxKeySize + 1)), btRID(n + i)})
	}
	scTreeRun(t, p, tr, model, vals, empties, fresh, 58_0005)

	// One byte over the limit still fails, leaving Pinned unchanged.
	big := value.Text(strings.Repeat("a", index.MaxKeySize+1))
	err := scCall(t, p, "oversized Insert", func() error { return tr.Insert(big, btRID(0)) })
	if !scIsExec(err) {
		t.Fatalf("Insert of a key of MaxKeySize+1 bytes: err = %v (%T), want *dberr.ExecError", err, err)
	}
}

// --- heap and both indexes on one 16-frame pool ---------------------------

func TestScratchHeapAndIndexesInStep(t *testing.T) {
	const ops = 20000
	p := scDiskPool(t, 16)
	hf := scNamed(t, p, "t.heap", storage.Durable)
	heap, err := storage.OpenHeap(p, hf)
	if err != nil {
		t.Fatalf("OpenHeap: %v", err)
	}
	h := scHashIn(t, p, scNamed(t, p, "t.h.idx", storage.Scratch))
	tr := scBTreeIn(t, p, scNamed(t, p, "t.b.idx", storage.Scratch), value.KindInt)
	cols := []value.Kind{value.KindInt, value.KindText}
	rng := btRand(58_0006)

	live := map[storage.RID]int64{} // the heap's rows: RID -> key
	var rids []storage.RID          // the keys of live, for random picks
	pos := map[storage.RID]int{}
	for op := 1; op <= ops; op++ {
		if len(rids) == 0 || rng.IntN(5) < 3 {
			k := int64(rng.IntN(4000) - 2000)
			row := []value.Value{value.Int(k), value.Text(strings.Repeat("r", 20+rng.IntN(200)))}
			rid, err := heap.Insert(cols, row)
			if err != nil {
				t.Fatalf("op %d: heap Insert: %v", op, err)
			}
			if _, dup := live[rid]; dup {
				t.Fatalf("op %d: heap Insert returned live RID %v", op, rid)
			}
			scHInsert(t, p, h, uint64(k), rid)
			scBInsert(t, p, tr, value.Int(k), rid)
			live[rid] = k
			pos[rid] = len(rids)
			rids = append(rids, rid)
		} else {
			i := rng.IntN(len(rids))
			rid := rids[i]
			k := live[rid]
			if err := heap.Delete(rid); err != nil {
				t.Fatalf("op %d: heap Delete(%v): %v", op, rid, err)
			}
			scHDelete(t, p, h, uint64(k), rid)
			scBDelete(t, p, tr, value.Int(k), rid)
			last := rids[len(rids)-1]
			rids[i] = last
			pos[last] = i
			rids = rids[:len(rids)-1]
			delete(pos, rid)
			delete(live, rid)
		}
		if op%1000 != 0 {
			continue
		}
		if err := p.FlushFile(hf); err != nil {
			t.Fatalf("op %d: FlushFile(heap): %v", op, err)
		}
		what := fmt.Sprintf("after %d ops", op)
		byKey := map[int64]ridSet{}
		var model []btEntry
		for rid, k := range live {
			if byKey[k] == nil {
				byKey[k] = ridSet{}
			}
			byKey[k][rid] = struct{}{}
			model = append(model, btEntry{value.Int(k), rid})
		}
		// The model is the heap: every row it holds has its key.
		for rid, k := range live {
			row, err := heap.Get(cols, rid)
			if err != nil {
				t.Fatalf("%s: heap Get(%v): %v", what, rid, err)
			}
			if row[0].Kind != value.KindInt || row[0].I != k {
				t.Fatalf("%s: heap row %v = %v, want key %d", what, rid, row, k)
			}
		}
		for k := int64(-2005); k <= 2005; k++ {
			want := byKey[k]
			if want == nil {
				want = ridSet{}
			}
			if d := scSameRIDs(scHLookup(t, p, h, uint64(k)), want); d != "" {
				t.Fatalf("%s: hash Lookup(%d): %s", what, k, d)
			}
		}
		sorted := btSorted(model)
		scBExpect(t, p, tr, sorted, unb, unb, what)
		for i := 0; i < 5; i++ {
			a := int64(rng.IntN(4100) - 2050)
			b := a + int64(rng.IntN(300))
			scBExpect(t, p, tr, sorted, incl(value.Int(a)), excl(value.Int(b)), what)
		}
	}
	if p.Pinned() != 0 {
		t.Fatalf("Pinned = %d at the end, want 0", p.Pinned())
	}
}

// --- 5 pins held by the caller --------------------------------------------

func TestScratchFivePinsHeldElsewhere(t *testing.T) {
	p := scDiskPool(t, 8)
	other := scNamed(t, p, "held.idx", storage.Scratch)
	held := scHold(t, p, other, 5)
	defer func() {
		for _, hd := range held {
			hd.Release()
		}
	}()

	// Hash: enough entries for many splits and a directory over one page.
	h := scHashIn(t, p, scNamed(t, p, "t.h.idx", storage.Scratch))
	scHeldIntact(t, p, other, held, "after NewHashIn")
	m := model{}
	for i := 0; i < 6000; i++ {
		k := uint64(i%2500) * 0x9E3779B97F4A7C15
		m.add(k, ridOf(i))
		scHInsert(t, p, h, k, ridOf(i))
	}
	scHeldIntact(t, p, other, held, "after hash inserts")
	for i := 0; i < 2500; i++ {
		k := uint64(i) * 0x9E3779B97F4A7C15
		scHExpect(t, p, h, k, m[k])
	}
	for i := 0; i < 6000; i += 2 {
		k := uint64(i%2500) * 0x9E3779B97F4A7C15
		m.remove(k, ridOf(i))
		scHDelete(t, p, h, k, ridOf(i))
	}
	for i := 0; i < 2500; i++ {
		k := uint64(i) * 0x9E3779B97F4A7C15
		want := m[k]
		if want == nil {
			want = ridSet{}
		}
		scHExpect(t, p, h, k, want)
	}
	scHeldIntact(t, p, other, held, "after hash deletes and lookups")

	// B+ trees: an INTEGER tree of several levels and a TEXT tree of
	// near-maximal keys, whose inner nodes hold few separators, so inserts
	// and deletes split, merge and redistribute at every level.
	ti := scBTreeIn(t, p, scNamed(t, p, "t.i.idx", storage.Scratch), value.KindInt)
	rng := btRand(58_0007)
	var im []btEntry
	for i := 0; i < 8000; i++ {
		im = append(im, btEntry{value.Int(int64(rng.IntN(3000))), btRID(i)})
	}
	ivals := []value.Value{value.Int(0), value.Int(1500), value.Int(2999), value.Int(-5), value.Int(4000)}
	for i := 0; i < 20; i++ {
		ivals = append(ivals, value.Int(int64(rng.IntN(3000))))
	}
	scTreeRun(t, p, ti, im, ivals, [][2]index.Bound{{incl(value.Int(3000)), unb}}, im[:500], 58_0008)
	scHeldIntact(t, p, other, held, "after the INTEGER tree")

	ts := scBTreeIn(t, p, scNamed(t, p, "t.s.idx", storage.Scratch), value.KindText)
	var sm []btEntry
	for i := 0; i < 400; i++ {
		size := index.MaxKeySize - rng.IntN(300)
		s := fmt.Sprintf("%04d", rng.IntN(1000)) + strings.Repeat("q", size-4)
		sm = append(sm, btEntry{value.Text(s), btRID(i)})
	}
	svals := []value.Value{value.Text(""), value.Text("0500"), value.Text("0999z"), value.Text("2")}
	for i := 0; i < 20; i++ {
		svals = append(svals, sm[rng.IntN(len(sm))].v)
	}
	scTreeRun(t, p, ts, sm, svals, [][2]index.Bound{{incl(value.Text("1")), unb}}, sm[:60], 58_0009)
	scHeldIntact(t, p, other, held, "after the TEXT tree")
}

// --- Pinned unchanged on errors -------------------------------------------

func TestScratchPinnedUnchangedOnErrors(t *testing.T) {
	p := scDiskPool(t, 8)
	h := scHashIn(t, p, scNamed(t, p, "t.h.idx", storage.Scratch))
	tr := scBTreeIn(t, p, scNamed(t, p, "t.b.idx", storage.Scratch), value.KindInt)
	for i := 0; i < 3000; i++ {
		scHInsert(t, p, h, uint64(i), ridOf(i))
		scBInsert(t, p, tr, value.Int(int64(i)), btRID(i))
	}
	other := scNamed(t, p, "held.idx", storage.Scratch)
	for _, pins := range []int{0, 5} {
		held := scHold(t, p, other, pins)
		fails := []struct {
			what string
			fn   func() error
		}{
			{"hash Insert of a present entry", func() error { return h.Insert(7, ridOf(7)) }},
			{"hash Delete of an absent entry", func() error { return h.Delete(7, ridOf(8)) }},
			{"hash Delete of an absent key", func() error { return h.Delete(1<<40, ridOf(1)) }},
			{"btree Insert of a present entry", func() error { return tr.Insert(value.Int(7), btRID(7)) }},
			{"btree Insert of NULL", func() error { return tr.Insert(value.Null(), btRID(1)) }},
			{"btree Insert of TEXT", func() error { return tr.Insert(value.Text("x"), btRID(1)) }},
			{"btree Delete of an absent entry", func() error { return tr.Delete(value.Int(7), btRID(8)) }},
			{"btree Scan with a TEXT bound", func() error { _, err := tr.Scan(incl(value.Text("x")), unb); return err }},
		}
		for _, c := range fails {
			err := scCall(t, p, c.what, c.fn)
			if !scIsExec(err) {
				t.Fatalf("%s (%d pins held): err = %v (%T), want *dberr.ExecError", c.what, pins, err, err)
			}
		}
		for _, hd := range held {
			hd.Release()
		}
	}
	scHExpect(t, p, h, 7, rids(ridOf(7)))
	if got := scScan(t, p, tr, incl(value.Int(7)), incl(value.Int(7))); len(got) != 1 || got[0].r != btRID(7) {
		t.Fatalf("Scan [7, 7] after the failed calls: %v, want one entry with RID %v", got, btRID(7))
	}
}

// When every frame is pinned by the caller, an index call that needs a page
// fails with an ExecError and leaves Pinned as it was. What the index holds
// afterwards is unspecified, so it isn't checked.
func TestScratchAllFramesPinnedFailsCleanly(t *testing.T) {
	calls := []struct {
		what string
		fn   func(h *index.Hash, tr *index.BTree, c *index.Cursor) error
	}{
		{"hash Lookup", func(h *index.Hash, _ *index.BTree, _ *index.Cursor) error { _, err := h.Lookup(5); return err }},
		{"hash Insert", func(h *index.Hash, _ *index.BTree, _ *index.Cursor) error { return h.Insert(1<<50, ridOf(1)) }},
		{"hash Delete", func(h *index.Hash, _ *index.BTree, _ *index.Cursor) error { return h.Delete(5, ridOf(5)) }},
		{"btree Scan", func(_ *index.Hash, tr *index.BTree, _ *index.Cursor) error {
			c, err := tr.Scan(incl(value.Int(100)), unb)
			if c != nil {
				c.Close()
			}
			return err
		}},
		{"btree Insert", func(_ *index.Hash, tr *index.BTree, _ *index.Cursor) error { return tr.Insert(value.Int(-1), btRID(1)) }},
		{"btree Delete", func(_ *index.Hash, tr *index.BTree, _ *index.Cursor) error { return tr.Delete(value.Int(5), btRID(5)) }},
		{"Cursor.Next past the loaded leaf", func(_ *index.Hash, _ *index.BTree, c *index.Cursor) error {
			for i := 0; i < 5000; i++ {
				_, _, ok, err := c.Next()
				if err != nil {
					return err
				}
				if !ok {
					return nil
				}
			}
			return nil
		}},
	}
	for _, call := range calls {
		t.Run(call.what, func(t *testing.T) {
			p := scDiskPool(t, 8)
			hf := scNamed(t, p, "t.h.idx", storage.Scratch)
			bf := scNamed(t, p, "t.b.idx", storage.Scratch)
			h := scHashIn(t, p, hf)
			tr := scBTreeIn(t, p, bf, value.KindInt)
			for i := 0; i < 3000; i++ {
				scHInsert(t, p, h, uint64(i), ridOf(i))
				scBInsert(t, p, tr, value.Int(int64(i)), btRID(i))
			}
			c, err := tr.Scan(unb, unb)
			if err != nil {
				t.Fatalf("Scan: %v", err)
			}
			defer c.Close()
			if _, _, ok, err := c.Next(); !ok || err != nil {
				t.Fatalf("first Next: ok = %t, err = %v", ok, err)
			}
			held := scHold(t, p, scNamed(t, p, "held.idx", storage.Scratch), 8)
			defer func() {
				for _, hd := range held {
					hd.Release()
				}
			}()
			if r := scResident(t, p, hf) + scResident(t, p, bf); r != 0 {
				t.Fatalf("%d index pages resident while the caller pins all 8 frames", r)
			}
			err = scCall(t, p, call.what, func() error { return call.fn(h, tr, c) })
			if !scIsExec(err) {
				t.Fatalf("%s with every frame pinned: err = %v (%T), want *dberr.ExecError", call.what, err, err)
			}
			if p.Pinned() != 8 {
				t.Fatalf("Pinned = %d, want the caller's 8", p.Pinned())
			}
		})
	}
}

// --- concurrent readers ---------------------------------------------------

func TestScratchConcurrentReaders(t *testing.T) {
	const n = 20000
	p := scDiskPool(t, 16)
	h := scHashIn(t, p, scNamed(t, p, "t.h.idx", storage.Scratch))
	tr := scBTreeIn(t, p, scNamed(t, p, "t.b.idx", storage.Scratch), value.KindInt)
	rng := btRand(58_0010)
	m := model{}
	var bm []btEntry
	for i := 0; i < n; i++ {
		k := uint64(rng.IntN(7000))
		m.add(k, ridOf(i))
		scHInsert(t, p, h, k, ridOf(i))
		e := btEntry{value.Int(int64(rng.IntN(7000))), btRID(i)}
		bm = append(bm, e)
		scBInsert(t, p, tr, e.v, e.r)
	}
	sorted := btSorted(bm)

	var wg sync.WaitGroup
	errs := make(chan string, 64)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 400; i++ {
				k := uint64((g*7919 + i*104729) % 7100)
				got, err := h.Lookup(k)
				if err != nil {
					errs <- fmt.Sprintf("goroutine %d: Lookup(%d): %v", g, k, err)
					return
				}
				want := m[k]
				if want == nil {
					want = ridSet{}
				}
				if d := scSameRIDs(got, want); d != "" {
					errs <- fmt.Sprintf("goroutine %d: Lookup(%d): %s", g, k, d)
					return
				}
				if i%20 == 0 {
					a := int64((g*31 + i*17) % 7000)
					lo, hi := incl(value.Int(a)), excl(value.Int(a+400))
					if i%100 == 0 {
						lo, hi = unb, unb
					}
					got, err := btCollect(tr, lo, hi)
					if err != nil {
						errs <- fmt.Sprintf("goroutine %d: Scan(%v, %v): %v", g, lo, hi, err)
						return
					}
					if d := btDiff(got, btSlice(sorted, lo, hi)); d != "" {
						errs <- fmt.Sprintf("goroutine %d: Scan(%v, %v): %s", g, lo, hi, d)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	if p.Pinned() != 0 {
		t.Fatalf("Pinned = %d after the readers, want 0", p.Pinned())
	}
}
