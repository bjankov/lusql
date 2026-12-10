package index_test

import (
	"bytes"
	"fmt"
	"math/rand"
	"slices"
	"testing"

	"lusql/internal/index"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 59: index reads release their pages clean (D-26, D-27, D-25).
//
// Hash.Lookup, BTree.Scan, Cursor.Next and BTree.Shape leave every page of a
// flushed index clean; Insert and Delete still dirty every page they change
// (which other pages they dirty is unspecified); Pinned is 0 after every
// call, success or error. Scans are compared in the order they return
// against the sorted model (D-45); Lookups are compared as sets.

// --- helpers ----------------------------------------------------------------

func rcIdxDirty(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID) bool {
	t.Helper()
	d, err := p.IsDirty(f, id)
	if err != nil {
		t.Fatalf("IsDirty(%d, %d): %v", f, id, err)
	}
	return d
}

// rcIdxAllClean fails unless no page of f is dirty.
func rcIdxAllClean(t *testing.T, p *storage.Pool, f storage.FileID, what string) {
	t.Helper()
	n := scPages(t, p, f)
	for id := 0; id < n; id++ {
		if rcIdxDirty(t, p, f, storage.PageID(id)) {
			t.Fatalf("%s: page %d of %d is dirty, want every page clean", what, id, n)
		}
	}
}

func rcIdxFlush(t *testing.T, p *storage.Pool, f storage.FileID) {
	t.Helper()
	if err := p.FlushFile(f); err != nil {
		t.Fatalf("FlushFile(%d): %v", f, err)
	}
	if n := p.Pinned(); n != 0 {
		t.Fatalf("FlushFile: Pinned = %d", n)
	}
}

// rcIdxSnapshot copies every page of f, each released with ReleaseClean.
func rcIdxSnapshot(t *testing.T, p *storage.Pool, f storage.FileID) [][]byte {
	t.Helper()
	n := scPages(t, p, f)
	out := make([][]byte, n)
	for id := range out {
		out[id] = rcIdxRead(t, p, f, storage.PageID(id))
	}
	return out
}

func rcIdxRead(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID) []byte {
	t.Helper()
	h, err := p.Fetch(f, id)
	if err != nil {
		t.Fatalf("Fetch(%d, %d): %v", f, id, err)
	}
	b := slices.Clone(h.Data())
	h.ReleaseClean()
	return b
}

// rcIdxChangedDirty fails unless every page whose bytes differ from before,
// and every page added since, is dirty; IsDirty is read before the page is
// fetched. It returns the number of such pages.
func rcIdxChangedDirty(t *testing.T, p *storage.Pool, f storage.FileID, before [][]byte, what string) int {
	t.Helper()
	n := scPages(t, p, f)
	changed := 0
	for id := 0; id < n; id++ {
		pid := storage.PageID(id)
		dirty := rcIdxDirty(t, p, f, pid)
		if id < len(before) && bytes.Equal(rcIdxRead(t, p, f, pid), before[id]) {
			continue
		}
		changed++
		if !dirty {
			t.Fatalf("%s: page %d (of %d, %d before) changed but is clean, want dirty (D-26)", what, id, n, len(before))
		}
	}
	return changed
}

// rcHashKey spreads keys over the directory.
func rcHashKey(i int) uint64 {
	return uint64(i)*0x9E3779B97F4A7C15 + 0x1234
}

// rcSameBucketKey gives distinct keys whose low 16 directory bits are all
// zero, so they share one bucket at every depth and grow overflow pages.
func rcSameBucketKey(j int) uint64 {
	return uint64(j+1) << 16
}

// rcHashFixture is a hash index with a model of its entries.
type rcHashFixture struct {
	h    *index.Hash
	want map[uint64]ridSet
}

func rcBuildHash(t *testing.T, p *storage.Pool, h *index.Hash, n, sameBucket int) *rcHashFixture {
	t.Helper()
	fx := &rcHashFixture{h: h, want: map[uint64]ridSet{}}
	add := func(k uint64, r storage.RID) {
		scHInsert(t, p, h, k, r)
		if fx.want[k] == nil {
			fx.want[k] = ridSet{}
		}
		fx.want[k][r] = struct{}{}
	}
	for i := 0; i < n; i++ {
		add(rcHashKey(i), btRID(i))
		if i%10 == 0 { // a second RID under some keys
			add(rcHashKey(i), btRID(i+1_000_000))
		}
	}
	for j := 0; j < sameBucket; j++ {
		add(rcSameBucketKey(j), btRID(j))
	}
	return fx
}

func (fx *rcHashFixture) lookupAll(t *testing.T, p *storage.Pool) {
	t.Helper()
	for k, want := range fx.want {
		scHExpect(t, p, fx.h, k, want)
	}
	scHExpect(t, p, fx.h, 0xDEADBEEFCAFEF00D, ridSet{})
	scHExpect(t, p, fx.h, rcSameBucketKey(1_000_000), ridSet{})
}

// rcBuildTree inserts n entries, three RIDs per value, in a shuffled order.
func rcBuildTree(t *testing.T, p *storage.Pool, tr *index.BTree, n int, key func(i int) value.Value, seed int64) []btEntry {
	t.Helper()
	var model []btEntry
	for i := 0; i < n; i++ {
		model = append(model, btEntry{key(i / 3), btRID(i)})
	}
	rng := rand.New(rand.NewSource(seed))
	rng.Shuffle(len(model), func(i, j int) { model[i], model[j] = model[j], model[i] })
	for _, e := range model {
		scBInsert(t, p, tr, e.v, e.r)
	}
	return btSorted(model)
}

// rcBounds is a set of bounds over a tree whose values are key(0..m-1).
func rcBounds(key func(i int) value.Value, m int) [][2]index.Bound {
	mid, q := key(m/2), key(m/4)
	return [][2]index.Bound{
		{unb, unb},
		{incl(q), unb},
		{excl(q), unb},
		{unb, incl(mid)},
		{unb, excl(mid)},
		{incl(q), incl(mid)},
		{excl(q), excl(mid)},
		{incl(mid), incl(mid)},
		{excl(mid), incl(mid)},
		{incl(mid), incl(q)},             // lo above hi: empty
		{incl(key(m)), unb},              // above every value
		{unb, excl(key(0))},              // below every value
		{incl(key(0)), incl(key(m - 1))}, // every value
	}
}

func rcShape(t *testing.T, p *storage.Pool, tr *index.BTree) [][]int {
	t.Helper()
	var s [][]int
	if err := scCall(t, p, "Shape", func() (err error) { s, err = tr.Shape(); return }); err != nil {
		t.Fatalf("Shape: %v", err)
	}
	return s
}

// --- acceptance 4: reads of a flushed index on a memory pool -----------------

func TestReleaseCleanHashReadsLeaveFlushedIndexClean(t *testing.T) {
	p := storage.NewMemPool()
	h := hashNew(t, p)
	fx := rcBuildHash(t, p, h, 3000, 700)
	f := h.File()
	rcIdxFlush(t, p, f)
	rcIdxAllClean(t, p, f, "after FlushFile")

	fx.lookupAll(t, p)
	rcIdxAllClean(t, p, f, "after Lookups")
	fx.lookupAll(t, p)
	rcIdxAllClean(t, p, f, "after Lookups twice")
}

func TestReleaseCleanBTreeReadsLeaveFlushedIndexClean(t *testing.T) {
	cases := []struct {
		name string
		kind value.Kind
		key  func(i int) value.Value
		n    int
	}{
		{"INTEGER", value.KindInt, func(i int) value.Value { return value.Int(int64(i)*7 - 9000) }, 9000},
		{"TEXT of 50 bytes", value.KindText, func(i int) value.Value { return btFixedText(50, i) }, 3000},
		{"BOOLEAN", value.KindBool, func(i int) value.Value { return value.Bool(i%2 == 1) }, 6},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := storage.NewMemPool()
			tr := btNew(t, p, c.kind)
			sorted := rcBuildTree(t, p, tr, c.n, c.key, 59)
			f := tr.File()
			rcIdxFlush(t, p, f)
			rcIdxAllClean(t, p, f, "after FlushFile")

			m := (c.n + 2) / 3
			if c.kind == value.KindBool {
				m = 2
			}
			if c.kind != value.KindBool {
				for _, b := range rcBounds(c.key, m) {
					scBExpect(t, p, tr, sorted, b[0], b[1], c.name)
					rcIdxAllClean(t, p, f, fmt.Sprintf("after Scan(%v, %v) to the end", b[0], b[1]))
				}
			}
			scBExpect(t, p, tr, sorted, unb, unb, c.name)
			scBExpect(t, p, tr, sorted, incl(c.key(1)), unb, c.name)

			shape := rcShape(t, p, tr)
			if c.kind != value.KindBool && len(shape) < 2 {
				t.Fatalf("test bug: tree has %d levels", len(shape))
			}
			rcIdxAllClean(t, p, f, "after Shape")

			// A cursor closed part way, and a Scan without Next.
			cur, err := tr.Scan(unb, unb)
			if err != nil {
				t.Fatalf("Scan: %v", err)
			}
			for i := 0; i < 3; i++ {
				if _, _, ok, err := cur.Next(); err != nil || !ok {
					t.Fatalf("Next %d: ok %v, err %v", i, ok, err)
				}
			}
			cur.Close()
			if _, err := tr.Scan(incl(c.key(0)), unb); err != nil {
				t.Fatalf("Scan: %v", err)
			}
			if n := p.Pinned(); n != 0 {
				t.Fatalf("after partial scans: Pinned = %d", n)
			}
			rcIdxAllClean(t, p, f, "after partial scans")
		})
	}
}

// --- acceptance 5: repeated reads on an 8-frame pool write at most 8 pages ---

func TestReleaseCleanScratchReadsOnEightFrames(t *testing.T) {
	const n = 20000
	p := scDiskPool(t, 8)
	h := scHashIn(t, p, scNamed(t, p, "h.idx", storage.Scratch))
	tr := scBTreeIn(t, p, scNamed(t, p, "b.idx", storage.Scratch), value.KindInt)
	keyOf := func(i int) uint64 { return rcHashKey(i) }
	model := make([]btEntry, 0, n)
	for i := 0; i < n; i++ {
		scHInsert(t, p, h, keyOf(i), btRID(i))
		e := btEntry{value.Int(int64((i * 7919) % n)), btRID(i)}
		scBInsert(t, p, tr, e.v, e.r)
		model = append(model, e)
	}
	sorted := btSorted(model)

	// Read each through once fully.
	for i := 0; i < n; i++ {
		scHExpect(t, p, h, keyOf(i), ridSet{btRID(i): {}})
	}
	scBExpect(t, p, tr, sorted, unb, unb, "first full scan")

	w0 := p.Stats().Writes
	rng := rand.New(rand.NewSource(59))
	for r := 0; r < 10; r++ {
		for j := 0; j < 100; j++ {
			i := rng.Intn(n)
			scHExpect(t, p, h, keyOf(i), ridSet{btRID(i): {}})
		}
		got := scScan(t, p, tr, unb, unb)
		btExpect(t, got, sorted, fmt.Sprintf("full scan %d", r))
	}
	if w := p.Stats().Writes; w > w0+8 {
		t.Fatalf("1000 Lookups and 10 full Scans after a full read: Writes %d -> %d, want at most %d more", w0, w, 8)
	}
	if s := p.Stats(); s.Evictions == 0 {
		t.Fatalf("test bug: no evictions on 8 frames")
	}
	if n := p.Pinned(); n != 0 {
		t.Fatalf("after reads: Pinned = %d", n)
	}
}

// --- acceptance 6: index writes still dirty what they change -----------------

func TestReleaseCleanHashWritesDirtyChangedPages(t *testing.T) {
	p := storage.NewMemPool()
	h := hashNew(t, p)
	f := h.File()
	var live [][2]any
	step := func(what string, do func()) {
		t.Helper()
		rcIdxFlush(t, p, f)
		before := rcIdxSnapshot(t, p, f)
		do()
		if n := p.Pinned(); n != 0 {
			t.Fatalf("%s: Pinned = %d", what, n)
		}
		if rcIdxChangedDirty(t, p, f, before, what) == 0 {
			t.Fatalf("test bug: %s changed no page", what)
		}
	}
	// Spread keys through several splits and directory doublings.
	for i := 0; i < 1500; i++ {
		k, r := rcHashKey(i), btRID(i)
		step(fmt.Sprintf("Insert %d", i), func() { scHInsert(t, p, h, k, r) })
		live = append(live, [2]any{k, r})
	}
	// One bucket through overflow pages, the directory growing to depth 16.
	for j := 0; j < 700; j++ {
		k, r := rcSameBucketKey(j), btRID(j)
		if j%25 == 0 || j > 580 {
			step(fmt.Sprintf("same-bucket Insert %d", j), func() { scHInsert(t, p, h, k, r) })
		} else {
			scHInsert(t, p, h, k, r)
		}
		live = append(live, [2]any{k, r})
	}
	for i := 0; i < len(live); i += 3 {
		k, r := live[i][0].(uint64), live[i][1].(storage.RID)
		step(fmt.Sprintf("Delete %#x", k), func() { scHDelete(t, p, h, k, r) })
	}
}

func TestReleaseCleanBTreeWritesDirtyChangedPages(t *testing.T) {
	cases := []struct {
		name string
		kind value.Kind
		key  func(i int) value.Value
		n    int
	}{
		{"INTEGER", value.KindInt, func(i int) value.Value { return value.Int(int64(i)) }, 2500},
		{"TEXT of 50 bytes", value.KindText, func(i int) value.Value { return btFixedText(50, i) }, 900},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := storage.NewMemPool()
			tr := btNew(t, p, c.kind)
			f := tr.File()
			step := func(what string, do func()) {
				t.Helper()
				rcIdxFlush(t, p, f)
				before := rcIdxSnapshot(t, p, f)
				do()
				if n := p.Pinned(); n != 0 {
					t.Fatalf("%s: Pinned = %d", what, n)
				}
				if rcIdxChangedDirty(t, p, f, before, what) == 0 {
					t.Fatalf("test bug: %s changed no page", what)
				}
			}
			rng := rand.New(rand.NewSource(7))
			order := rng.Perm(c.n)
			var model []btEntry
			for _, i := range order {
				e := btEntry{c.key(i), btRID(i)}
				step(fmt.Sprintf("Insert %v", e), func() { scBInsert(t, p, tr, e.v, e.r) })
				model = append(model, e)
			}
			if len(rcShape(t, p, tr)) < 2 {
				t.Fatalf("test bug: tree has one level")
			}
			// Delete most entries, through merges, redistributions and a
			// shrinking root.
			rng.Shuffle(len(model), func(i, j int) { model[i], model[j] = model[j], model[i] })
			keep := c.n / 10
			for _, e := range model[keep:] {
				step(fmt.Sprintf("Delete %v", e), func() { scBDelete(t, p, tr, e.v, e.r) })
			}
			scBExpect(t, p, tr, btSorted(model[:keep]), unb, unb, "after deletes")
		})
	}
}

// --- acceptance 7: Pinned is 0 after failing calls, pages stay clean --------

func TestReleaseCleanIndexFailuresLeaveCleanAndUnpinned(t *testing.T) {
	p := storage.NewMemPool()
	h := hashNew(t, p)
	rcBuildHash(t, p, h, 400, 0)
	tr := btNew(t, p, value.KindInt)
	rcBuildTree(t, p, tr, 900, func(i int) value.Value { return value.Int(int64(i)) }, 3)
	tt := btNew(t, p, value.KindText)
	rcBuildTree(t, p, tt, 300, func(i int) value.Value { return btFixedText(50, i) }, 4)
	for _, f := range []storage.FileID{h.File(), tr.File(), tt.File()} {
		rcIdxFlush(t, p, f)
	}

	bad := []struct {
		what string
		call func() error
	}{
		{"Scan with a TEXT lower bound on an INTEGER tree", func() error {
			_, err := tr.Scan(incl(value.Text("x")), unb)
			return err
		}},
		{"Scan with a BOOLEAN upper bound on an INTEGER tree", func() error {
			_, err := tr.Scan(unb, excl(value.Bool(true)))
			return err
		}},
		{"Scan with an INTEGER bound on a TEXT tree", func() error {
			_, err := tt.Scan(incl(btFixedText(50, 3)), incl(value.Int(4)))
			return err
		}},
		{"hash Insert of an entry it holds", func() error { return h.Insert(rcHashKey(5), btRID(5)) }},
		{"hash Delete of an entry it doesn't hold", func() error { return h.Delete(rcHashKey(5), btRID(6)) }},
		{"btree Insert of an entry it holds", func() error { return tr.Insert(value.Int(5), btRID(15)) }},
		{"btree Delete of an entry it doesn't hold", func() error { return tr.Delete(value.Int(5), btRID(5)) }},
	}
	for _, b := range bad {
		err := scCall(t, p, b.what, b.call)
		if !scIsExec(err) {
			t.Fatalf("%s: got %v, want an ExecError", b.what, err)
		}
		if b.what[:4] == "Scan" {
			for _, f := range []storage.FileID{tr.File(), tt.File()} {
				rcIdxAllClean(t, p, f, b.what)
			}
		}
	}

	// Reads of a dropped file fail without a pin.
	if err := p.DropFile(h.File()); err != nil {
		t.Fatalf("DropFile: %v", err)
	}
	if err := p.DropFile(tr.File()); err != nil {
		t.Fatalf("DropFile: %v", err)
	}
	for _, b := range []struct {
		what string
		call func() error
	}{
		{"Lookup on a dropped file", func() error { _, err := h.Lookup(rcHashKey(1)); return err }},
		{"Scan on a dropped file", func() error { _, err := tr.Scan(unb, unb); return err }},
		{"Shape on a dropped file", func() error { _, err := tr.Shape(); return err }},
	} {
		if err := scCall(t, p, b.what, b.call); !scIsExec(err) {
			t.Fatalf("%s: got %v, want an ExecError", b.what, err)
		}
	}
	if n := p.Pinned(); n != 0 {
		t.Fatalf("after failing calls: Pinned = %d", n)
	}
}

// A cursor whose next leaf's file was dropped fails without a pin.
func TestReleaseCleanCursorNextOnDroppedFile(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	rcBuildTree(t, p, tr, 2000, func(i int) value.Value { return value.Int(int64(i)) }, 5)
	c, err := tr.Scan(unb, unb)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if _, _, ok, err := c.Next(); !ok || err != nil {
		t.Fatalf("Next: ok %v, err %v", ok, err)
	}
	if err := p.DropFile(tr.File()); err != nil {
		t.Fatalf("DropFile: %v", err)
	}
	var nextErr error
	for i := 0; i < 5000 && nextErr == nil; i++ {
		var ok bool
		nextErr = scCall(t, p, "Next", func() (err error) { _, _, ok, err = c.Next(); return })
		if !ok && nextErr == nil {
			t.Fatalf("Next ended without reading the dropped next leaf")
		}
	}
	if !scIsExec(nextErr) {
		t.Fatalf("Next past a dropped leaf: got %v, want an ExecError", nextErr)
	}
	c.Close()
}
