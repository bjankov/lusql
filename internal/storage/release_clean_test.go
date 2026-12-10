package storage_test

import (
	"bytes"
	"fmt"
	"math/rand"
	"slices"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 59: a clean release for reads, used by heaps and indexes (D-26, D-27,
// D-25).
//
// ReleaseClean unpins like Release and leaves the page's dirty flag as it
// was; a handle released either way ignores the other release. Read-only
// heap calls (Scan, Get, Locate, OpenHeap) leave every page clean; writes
// still dirty the pages they change; Pinned is 0 after every call.

// --- helpers ----------------------------------------------------------------

var rcCols = []value.Kind{value.KindInt, value.KindText}

const rcMiB = 1 << 20

// rcPool is one kind of pool with one file to test on.
type rcPool struct {
	name string
	open func(t *testing.T) (*storage.Pool, storage.FileID)
}

// rcPools covers a memory pool, a durable file of a disk pool, and an
// in-memory file of a disk pool.
func rcPools(frames int) []rcPool {
	return []rcPool{
		{"memory pool", func(t *testing.T) (*storage.Pool, storage.FileID) {
			p := storage.NewMemPool()
			return p, p.CreateFile()
		}},
		{"disk pool, durable file", func(t *testing.T) (*storage.Pool, storage.FileID) {
			p := rcDisk(t, t.TempDir(), frames)
			f, err := p.CreateNamed("t.heap", storage.Durable)
			if err != nil {
				t.Fatalf("CreateNamed: %v", err)
			}
			return p, f
		}},
		{"disk pool, CreateFile file", func(t *testing.T) (*storage.Pool, storage.FileID) {
			p := rcDisk(t, t.TempDir(), frames)
			return p, p.CreateFile()
		}},
	}
}

func rcDisk(t *testing.T, dir string, frames int) *storage.Pool {
	t.Helper()
	p, err := storage.OpenPool(dir, frames)
	if err != nil {
		t.Fatalf("OpenPool(%d frames): %v", frames, err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func rcPinned(t *testing.T, p *storage.Pool, want int, what string) {
	t.Helper()
	if n := p.Pinned(); n != want {
		t.Fatalf("%s: Pinned() = %d, want %d", what, n, want)
	}
}

func rcDirty(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID) bool {
	t.Helper()
	d, err := p.IsDirty(f, id)
	if err != nil {
		t.Fatalf("IsDirty(%d, %d): %v", f, id, err)
	}
	return d
}

func rcWantDirty(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID, want bool, what string) {
	t.Helper()
	if got := rcDirty(t, p, f, id); got != want {
		t.Fatalf("%s: IsDirty(page %d) = %v, want %v", what, id, got, want)
	}
}

func rcNumPages(t *testing.T, p *storage.Pool, f storage.FileID) int {
	t.Helper()
	n, err := p.NumPages(f)
	if err != nil {
		t.Fatalf("NumPages(%d): %v", f, err)
	}
	return n
}

// rcAllClean fails unless no page of f is dirty.
func rcAllClean(t *testing.T, p *storage.Pool, f storage.FileID, what string) {
	t.Helper()
	n := rcNumPages(t, p, f)
	for id := 0; id < n; id++ {
		if rcDirty(t, p, f, storage.PageID(id)) {
			t.Fatalf("%s: page %d of %d is dirty, want every page clean", what, id, n)
		}
	}
}

func rcFlush(t *testing.T, p *storage.Pool, f storage.FileID) {
	t.Helper()
	if err := p.FlushFile(f); err != nil {
		t.Fatalf("FlushFile(%d): %v", f, err)
	}
	rcPinned(t, p, 0, "FlushFile")
}

// rcPageData is page k's test content.
func rcPageData(k int) []byte {
	b := make([]byte, storage.PageSize)
	for i := range b {
		b[i] = byte(i*11 + k*37 + 5 + i/253)
	}
	return b
}

// rcHolds reports whether page bytes got hold rcPageData(k), apart from
// bytes 4..10, where the pool stamps a durable page's version and CRC.
func rcHolds(got []byte, k int) bool {
	want := rcPageData(k)
	return bytes.Equal(got[:4], want[:4]) && bytes.Equal(got[10:], want[10:])
}

// rcAlloc appends n pages holding rcPageData(0..n-1), released with Release.
func rcAlloc(t *testing.T, p *storage.Pool, f storage.FileID, n int) {
	t.Helper()
	for k := 0; k < n; k++ {
		h, err := p.Allocate(f)
		if err != nil {
			t.Fatalf("Allocate: %v", err)
		}
		copy(h.Data(), rcPageData(k))
		h.Release()
	}
	rcPinned(t, p, 0, "allocating pages")
}

func rcFetch(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID) *storage.Handle {
	t.Helper()
	h, err := p.Fetch(f, id)
	if err != nil {
		t.Fatalf("Fetch(%d, %d): %v", f, id, err)
	}
	return h
}

// rcRead copies page id's bytes, released with ReleaseClean.
func rcRead(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID) []byte {
	t.Helper()
	h := rcFetch(t, p, f, id)
	out := slices.Clone(h.Data())
	h.ReleaseClean()
	return out
}

// rcSnap holds every page's bytes of a file.
type rcSnap [][]byte

func rcSnapshot(t *testing.T, p *storage.Pool, f storage.FileID) rcSnap {
	t.Helper()
	n := rcNumPages(t, p, f)
	s := make(rcSnap, n)
	for id := range s {
		s[id] = rcRead(t, p, f, storage.PageID(id))
	}
	rcPinned(t, p, 0, "snapshot")
	return s
}

// rcChangedDirty fails unless every page whose bytes differ from before, and
// every page added since, is dirty. It returns how many pages changed or
// were added. IsDirty is read before the page is fetched.
func rcChangedDirty(t *testing.T, p *storage.Pool, f storage.FileID, before rcSnap, what string) int {
	t.Helper()
	n := rcNumPages(t, p, f)
	changed := 0
	for id := 0; id < n; id++ {
		pid := storage.PageID(id)
		dirty := rcDirty(t, p, f, pid)
		if id >= len(before) {
			changed++
			if !dirty {
				t.Fatalf("%s: new page %d is clean, want dirty (D-26)", what, id)
			}
			continue
		}
		if !bytes.Equal(rcRead(t, p, f, pid), before[id]) {
			changed++
			if !dirty {
				t.Fatalf("%s: page %d changed but is clean, want dirty (D-26)", what, id)
			}
		}
	}
	return changed
}

func rcText(seed, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + (i*17+seed*5+i/89)%26)
	}
	return string(b)
}

func rcRow(id, n int) []value.Value {
	return []value.Value{value.Int(int64(id)), value.Text(rcText(id, n))}
}

func rcSameRow(t *testing.T, what string, got, want []value.Value) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d columns, want %d", what, len(got), len(want))
	}
	for i := range got {
		if got[i].Kind != want[i].Kind || got[i].I != want[i].I || got[i].S != want[i].S {
			t.Fatalf("%s: column %d = {%v %d len %d}, want {%v %d len %d}", what, i,
				got[i].Kind, got[i].I, len(got[i].S), want[i].Kind, want[i].I, len(want[i].S))
		}
	}
}

// rcHeap is a heap with a model of its live rows.
type rcHeap struct {
	p     *storage.Pool
	h     *storage.Heap
	rows  map[storage.RID][]value.Value
	fwd   []storage.RID // homes of forwarded rows
	gone  []storage.RID // deleted RIDs
	spill int           // rows holding a 1 MiB value
}

func (r *rcHeap) ins(t *testing.T, row []value.Value) storage.RID {
	t.Helper()
	rid, err := r.h.Insert(rcCols, row)
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	rcPinned(t, r.p, 0, "Insert")
	r.rows[rid] = row
	return rid
}

func (r *rcHeap) upd(t *testing.T, rid storage.RID, row []value.Value) {
	t.Helper()
	if err := r.h.Update(rcCols, rid, row); err != nil {
		t.Fatalf("Update(%v): %v", rid, err)
	}
	rcPinned(t, r.p, 0, "Update")
	r.rows[rid] = row
}

func (r *rcHeap) del(t *testing.T, rid storage.RID) {
	t.Helper()
	if err := r.h.Delete(rid); err != nil {
		t.Fatalf("Delete(%v): %v", rid, err)
	}
	rcPinned(t, r.p, 0, "Delete")
	delete(r.rows, rid)
	r.gone = append(r.gone, rid)
}

func (r *rcHeap) locate(t *testing.T, rid storage.RID) storage.RID {
	t.Helper()
	loc, err := r.h.Locate(rid)
	rcPinned(t, r.p, 0, "Locate")
	if err != nil {
		t.Fatalf("Locate(%v): %v", rid, err)
	}
	return loc
}

// rcBuild fills h with short rows over several pages, forwards two rows of
// page 0 (one to an inline 250-byte row, one to a 1 MiB spilled row),
// inserts two more 1 MiB rows and deletes a few rows.
func rcBuild(t *testing.T, p *storage.Pool, h *storage.Heap) *rcHeap {
	t.Helper()
	r := &rcHeap{p: p, h: h, rows: map[storage.RID][]value.Value{}}
	var page0 []storage.RID
	for i := 0; i < 300; i++ {
		rid := r.ins(t, rcRow(i, 30+i%11))
		if rid.Page == 0 {
			page0 = append(page0, rid)
		}
	}
	if len(page0) < 10 || rcNumPages(t, p, h.File()) < 3 {
		t.Fatalf("test bug: %d rows on page 0, %d pages", len(page0), rcNumPages(t, p, h.File()))
	}
	r.upd(t, page0[3], rcRow(1003, 250))
	r.upd(t, page0[5], rcRow(1005, rcMiB))
	r.spill++
	for _, home := range []storage.RID{page0[3], page0[5]} {
		if loc := r.locate(t, home); loc == home {
			t.Fatalf("test bug: Update of %v did not forward the row", home)
		}
		r.fwd = append(r.fwd, home)
	}
	r.ins(t, rcRow(2000, rcMiB))
	r.ins(t, rcRow(2001, rcMiB-3000))
	r.spill += 2
	r.del(t, page0[7])
	r.del(t, page0[0])
	for rid := range r.rows {
		if rid.Page == 9 {
			r.del(t, rid)
			break
		}
	}
	return r
}

// readAll reads every row through Scan, Get and Locate and checks it
// against the model, leaving Pinned at 0 after every call.
func (r *rcHeap) readAll(t *testing.T, what string) {
	t.Helper()
	var want []storage.RID
	for rid := range r.rows {
		want = append(want, rid)
	}
	slices.SortFunc(want, func(a, b storage.RID) int {
		if a.Page != b.Page {
			return int(a.Page) - int(b.Page)
		}
		return int(a.Slot) - int(b.Slot)
	})
	c := r.h.Scan(rcCols)
	var got []storage.RID
	for {
		rid, row, ok, err := c.Next()
		rcPinned(t, r.p, 0, what+": Scan Next")
		if err != nil {
			t.Fatalf("%s: Scan: %v", what, err)
		}
		if !ok {
			break
		}
		if len(got) >= len(want) {
			t.Fatalf("%s: Scan returned more than %d rows", what, len(want))
		}
		if rid != want[len(got)] {
			t.Fatalf("%s: Scan row %d at %v, want %v", what, len(got), rid, want[len(got)])
		}
		rcSameRow(t, fmt.Sprintf("%s: Scan row at %v", what, rid), row, r.rows[rid])
		got = append(got, rid)
	}
	c.Close()
	if len(got) != len(want) {
		t.Fatalf("%s: Scan returned %d rows, want %d", what, len(got), len(want))
	}
	for _, rid := range want {
		row, err := r.h.Get(rcCols, rid)
		rcPinned(t, r.p, 0, what+": Get")
		if err != nil {
			t.Fatalf("%s: Get(%v): %v", what, rid, err)
		}
		rcSameRow(t, fmt.Sprintf("%s: Get(%v)", what, rid), row, r.rows[rid])
		r.locate(t, rid)
	}
	for _, home := range r.fwd {
		if loc := r.locate(t, home); loc == home {
			t.Fatalf("%s: Locate(%v) of a forwarded row = itself", what, home)
		}
	}
}

func rcOpenHeap(t *testing.T, p *storage.Pool, f storage.FileID) *storage.Heap {
	t.Helper()
	h, err := storage.OpenHeap(p, f)
	rcPinned(t, p, 0, "OpenHeap")
	if err != nil {
		t.Fatalf("OpenHeap(%d): %v", f, err)
	}
	return h
}

// --- acceptance 1: ReleaseClean on the pool ----------------------------------

func TestReleaseCleanLeavesFlushedPageClean(t *testing.T) {
	for _, pk := range rcPools(64) {
		t.Run(pk.name, func(t *testing.T) {
			p, f := pk.open(t)
			rcAlloc(t, p, f, 3)
			rcFlush(t, p, f)
			w0 := p.Stats().Writes

			h := rcFetch(t, p, f, 1)
			rcPinned(t, p, 1, "Fetch")
			if !rcHolds(h.Data(), 1) {
				t.Fatalf("Fetch: page 1 holds other bytes")
			}
			h.ReleaseClean()
			rcPinned(t, p, 0, "ReleaseClean")
			rcWantDirty(t, p, f, 1, false, "after ReleaseClean")

			// A Release after ReleaseClean changes nothing.
			h.Release()
			rcPinned(t, p, 0, "Release after ReleaseClean")
			rcWantDirty(t, p, f, 1, false, "Release after ReleaseClean")
			// Neither does a second ReleaseClean.
			h.ReleaseClean()
			rcPinned(t, p, 0, "second ReleaseClean")
			rcWantDirty(t, p, f, 1, false, "second ReleaseClean")

			rcAllClean(t, p, f, "after clean releases")
			rcFlush(t, p, f)
			if w := p.Stats().Writes; w != w0 {
				t.Fatalf("FlushFile after clean releases: Writes %d -> %d, want unchanged", w0, w)
			}
		})
	}
}

func TestReleaseCleanAfterReleaseKeepsDirty(t *testing.T) {
	for _, pk := range rcPools(64) {
		t.Run(pk.name, func(t *testing.T) {
			p, f := pk.open(t)
			rcAlloc(t, p, f, 3)
			rcFlush(t, p, f)

			h := rcFetch(t, p, f, 2)
			h.Release()
			rcPinned(t, p, 0, "Release")
			rcWantDirty(t, p, f, 2, true, "after Release")
			h.ReleaseClean()
			rcPinned(t, p, 0, "ReleaseClean after Release")
			rcWantDirty(t, p, f, 2, true, "ReleaseClean after Release")
			rcWantDirty(t, p, f, 0, false, "untouched page 0")
			rcWantDirty(t, p, f, 1, false, "untouched page 1")
		})
	}
}

func TestReleaseCleanKeepsEarlierDirt(t *testing.T) {
	for _, pk := range rcPools(64) {
		t.Run(pk.name, func(t *testing.T) {
			p, f := pk.open(t)
			// Never flushed: Allocate's pages are dirty.
			rcAlloc(t, p, f, 2)
			h := rcFetch(t, p, f, 0)
			h.ReleaseClean()
			rcPinned(t, p, 0, "ReleaseClean")
			rcWantDirty(t, p, f, 0, true, "allocated page after ReleaseClean")

			// Dirtied by a Release after a flush.
			rcFlush(t, p, f)
			w := rcFetch(t, p, f, 1)
			w.Data()[100] ^= 0xFF
			w.Release()
			r := rcFetch(t, p, f, 1)
			if r.Data()[100] != rcPageData(1)[100]^0xFF {
				t.Fatalf("written byte lost")
			}
			r.ReleaseClean()
			rcPinned(t, p, 0, "ReleaseClean of a dirty page")
			rcWantDirty(t, p, f, 1, true, "dirty page after ReleaseClean")
			rcWantDirty(t, p, f, 0, false, "flushed page 0")
		})
	}
}

func TestReleaseCleanCountsEachHandleOnce(t *testing.T) {
	for _, pk := range rcPools(64) {
		t.Run(pk.name, func(t *testing.T) {
			p, f := pk.open(t)
			rcAlloc(t, p, f, 2)
			rcFlush(t, p, f)
			a := rcFetch(t, p, f, 1)
			b := rcFetch(t, p, f, 1)
			c := rcFetch(t, p, f, 0)
			rcPinned(t, p, 3, "three Fetches")
			a.ReleaseClean()
			rcPinned(t, p, 2, "first ReleaseClean")
			a.ReleaseClean()
			a.Release()
			rcPinned(t, p, 2, "ReleaseClean and Release of a released handle")
			b.ReleaseClean()
			rcPinned(t, p, 1, "second handle's ReleaseClean")
			c.Release()
			rcPinned(t, p, 0, "Release of the third handle")
			c.ReleaseClean()
			rcPinned(t, p, 0, "ReleaseClean after Release")
			rcWantDirty(t, p, f, 1, false, "page released clean twice")
			rcWantDirty(t, p, f, 0, true, "page released with Release")
		})
	}
}

// A page released clean is unpinned, so it can be evicted, and evicting it
// writes nothing.
func TestReleaseCleanEvictsWithoutWriting(t *testing.T) {
	p := rcDisk(t, t.TempDir(), 8)
	f, err := p.CreateNamed("t.heap", storage.Durable)
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	const n = 20
	rcAlloc(t, p, f, n)
	rcFlush(t, p, f)
	before := p.Stats()
	for round := 0; round < 3; round++ {
		for k := 0; k < n; k++ {
			id := storage.PageID((k*7 + round) % n)
			h := rcFetch(t, p, f, id)
			if !rcHolds(h.Data(), int(id)) {
				t.Fatalf("round %d: page %d holds other bytes", round, id)
			}
			h.ReleaseClean()
		}
	}
	rcPinned(t, p, 0, "fetch rounds")
	after := p.Stats()
	if after.Evictions <= before.Evictions {
		t.Fatalf("test bug: no evictions (%d -> %d)", before.Evictions, after.Evictions)
	}
	if after.Writes != before.Writes {
		t.Fatalf("clean reads on 8 frames: Writes %d -> %d, want unchanged", before.Writes, after.Writes)
	}
	rcAllClean(t, p, f, "after clean reads")
	rcFlush(t, p, f)
	if w := p.Stats().Writes; w != before.Writes {
		t.Fatalf("FlushFile after clean reads: Writes %d -> %d, want unchanged", before.Writes, w)
	}
	// Every pin was dropped, so the file can go.
	if err := p.DropFile(f); err != nil {
		t.Fatalf("DropFile after clean releases: %v", err)
	}
}

func TestReleaseCleanDropFileAfterUnpin(t *testing.T) {
	for _, pk := range rcPools(64) {
		t.Run(pk.name, func(t *testing.T) {
			p, f := pk.open(t)
			rcAlloc(t, p, f, 1)
			h := rcFetch(t, p, f, 0)
			if err := p.DropFile(f); err == nil {
				t.Fatalf("DropFile with a pinned page: nil error")
			}
			h.ReleaseClean()
			if err := p.DropFile(f); err != nil {
				t.Fatalf("DropFile after ReleaseClean: %v", err)
			}
		})
	}
}

func TestReleaseCleanConcurrent(t *testing.T) {
	p := rcDisk(t, t.TempDir(), 8)
	f, err := p.CreateNamed("t.heap", storage.Durable)
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	const n = 24
	rcAlloc(t, p, f, n)
	rcFlush(t, p, f)
	w0 := p.Stats().Writes
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(g)))
			for i := 0; i < 300; i++ {
				id := storage.PageID(rng.Intn(n))
				h, err := p.Fetch(f, id)
				if err != nil {
					errs <- err
					return
				}
				ok := rcHolds(h.Data(), int(id))
				h.ReleaseClean()
				if !ok {
					errs <- fmt.Errorf("page %d holds other bytes", id)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent clean reads: %v", err)
	}
	rcPinned(t, p, 0, "concurrent clean reads")
	rcAllClean(t, p, f, "after concurrent clean reads")
	if w := p.Stats().Writes; w != w0 {
		t.Fatalf("concurrent clean reads: Writes %d -> %d, want unchanged", w0, w)
	}
}

// --- acceptance 2: heap reads leave a flushed heap clean ---------------------

func TestReleaseCleanHeapReadsLeaveFlushedHeapClean(t *testing.T) {
	cases := []struct {
		name string
		make func(t *testing.T) (*storage.Pool, *storage.Heap)
	}{
		{"memory pool", func(t *testing.T) (*storage.Pool, *storage.Heap) {
			p := storage.NewMemPool()
			h, err := storage.NewHeap(p)
			if err != nil {
				t.Fatalf("NewHeap: %v", err)
			}
			return p, h
		}},
		{"disk pool of 8 frames", func(t *testing.T) (*storage.Pool, *storage.Heap) {
			p := rcDisk(t, t.TempDir(), 8)
			f, err := p.CreateNamed("t.heap", storage.Durable)
			if err != nil {
				t.Fatalf("CreateNamed: %v", err)
			}
			return p, rcOpenHeap(t, p, f)
		}},
		{"disk pool of 64 frames", func(t *testing.T) (*storage.Pool, *storage.Heap) {
			p := rcDisk(t, t.TempDir(), 64)
			f, err := p.CreateNamed("t.heap", storage.Durable)
			if err != nil {
				t.Fatalf("CreateNamed: %v", err)
			}
			return p, rcOpenHeap(t, p, f)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, h := c.make(t)
			r := rcBuild(t, p, h)
			f := h.File()
			rcFlush(t, p, f)
			rcAllClean(t, p, f, "after FlushFile")
			w0 := p.Stats().Writes

			r.readAll(t, "first read")
			rcAllClean(t, p, f, "after Scan, Get and Locate")
			r.readAll(t, "second read")
			rcAllClean(t, p, f, "after a second read")
			rcFlush(t, p, f)
			if w := p.Stats().Writes; w != w0 {
				t.Fatalf("reads then FlushFile: Writes %d -> %d, want unchanged", w0, w)
			}
		})
	}
}

// A scan closed part way, and reads that fail, leave pages clean and nothing
// pinned.
func TestReleaseCleanHeapPartialAndFailedReads(t *testing.T) {
	p := storage.NewMemPool()
	h, err := storage.NewHeap(p)
	if err != nil {
		t.Fatalf("NewHeap: %v", err)
	}
	r := rcBuild(t, p, h)
	f := h.File()
	rcFlush(t, p, f)

	c := h.Scan(rcCols)
	for i := 0; i < 5; i++ {
		if _, _, ok, err := c.Next(); err != nil || !ok {
			t.Fatalf("Scan Next %d: ok %v, err %v", i, ok, err)
		}
	}
	c.Close()
	rcPinned(t, p, 0, "Scan closed part way")
	if _, _, ok, err := c.Next(); ok || err != nil {
		t.Fatalf("Next after Close: ok %v, err %v", ok, err)
	}

	n := rcNumPages(t, p, f)
	bad := []storage.RID{
		{Page: storage.PageID(n), Slot: 0},
		{Page: storage.PageID(n + 10), Slot: 3},
		r.gone[0],
		{Page: 0, Slot: 60000},
	}
	for _, rid := range bad {
		if _, err := h.Get(rcCols, rid); err == nil {
			t.Fatalf("Get(%v): nil error", rid)
		} else {
			heapWantErr[*dberr.ExecError](t, fmt.Sprintf("Get(%v)", rid), err)
		}
		rcPinned(t, p, 0, fmt.Sprintf("failed Get(%v)", rid))
		if _, err := h.Locate(rid); err == nil {
			t.Fatalf("Locate(%v): nil error", rid)
		} else {
			heapWantErr[*dberr.ExecError](t, fmt.Sprintf("Locate(%v)", rid), err)
		}
		rcPinned(t, p, 0, fmt.Sprintf("failed Locate(%v)", rid))
	}
	rcAllClean(t, p, f, "after a partial scan and failed reads")
}

// --- acceptance 3: OpenHeap of a reopened durable heap -----------------------

func TestReleaseCleanOpenHeapReopenedWritesNothing(t *testing.T) {
	for _, frames := range []int{8, 64} {
		t.Run(fmt.Sprintf("%d frames", frames), func(t *testing.T) {
			dir := t.TempDir()
			p, err := storage.OpenPool(dir, frames)
			if err != nil {
				t.Fatalf("OpenPool: %v", err)
			}
			f, err := p.CreateNamed("t.heap", storage.Durable)
			if err != nil {
				t.Fatalf("CreateNamed: %v", err)
			}
			r := rcBuild(t, p, rcOpenHeap(t, p, f))
			rcFlush(t, p, f)
			if err := p.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}

			p = rcDisk(t, dir, frames)
			f, err = p.OpenNamed("t.heap")
			if err != nil {
				t.Fatalf("OpenNamed: %v", err)
			}
			h := rcOpenHeap(t, p, f)
			rcAllClean(t, p, f, "after OpenHeap")
			if s := p.Stats(); s.Writes != 0 {
				t.Fatalf("OpenHeap: Writes = %d, want 0", s.Writes)
			}
			if s := p.Stats(); frames == 8 && s.Evictions == 0 {
				t.Fatalf("test bug: OpenHeap on 8 frames evicted nothing")
			}
			rcFlush(t, p, f)
			if w := p.Stats().Writes; w != 0 {
				t.Fatalf("OpenHeap then FlushFile: Writes = %d, want 0", w)
			}

			r.p, r.h = p, h
			r.readAll(t, "reads after reopening")
			rcAllClean(t, p, f, "reads after reopening")
			rcFlush(t, p, f)
			if w := p.Stats().Writes; w != 0 {
				t.Fatalf("OpenHeap, reads, FlushFile: Writes = %d, want 0", w)
			}
		})
	}
}

// OpenHeap failing on a page it doesn't know leaves nothing pinned and the
// pages it read clean.
func TestReleaseCleanOpenHeapFailureLeavesPagesClean(t *testing.T) {
	p := storage.NewMemPool()
	h, err := storage.NewHeap(p)
	if err != nil {
		t.Fatalf("NewHeap: %v", err)
	}
	rcBuild(t, p, h)
	f := h.File()
	hd, err := p.Allocate(f)
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	for i := range hd.Data() {
		hd.Data()[i] = 0xFF
	}
	hd.Release()
	rcFlush(t, p, f)
	if _, err := storage.OpenHeap(p, f); err == nil {
		t.Fatalf("OpenHeap of a file with a 0xFF page: nil error")
	} else {
		heapWantErr[*dberr.ExecError](t, "OpenHeap of a file with a 0xFF page", err)
	}
	rcPinned(t, p, 0, "failed OpenHeap")
	rcAllClean(t, p, f, "failed OpenHeap")
}

// --- acceptance 6: heap writes still dirty what they change -----------------

func TestReleaseCleanHeapWritesDirtyChangedPages(t *testing.T) {
	p := storage.NewMemPool()
	h, err := storage.NewHeap(p)
	if err != nil {
		t.Fatalf("NewHeap: %v", err)
	}
	r := rcBuild(t, p, h)
	f := h.File()
	var small, spilled, fwdSmall storage.RID
	for rid, row := range r.rows {
		switch {
		case len(row[1].S) == rcMiB && !slices.Contains(r.fwd, rid):
			spilled = rid
		case rid.Page == 1 && len(row[1].S) < 60:
			small = rid
		}
	}
	fwdSmall = r.fwd[0]
	ops := []struct {
		name string
		do   func(t *testing.T)
	}{
		{"Insert of a short row", func(t *testing.T) { r.ins(t, rcRow(3000, 40)) }},
		{"Insert of a 1 MiB row", func(t *testing.T) { r.ins(t, rcRow(3001, rcMiB)) }},
		{"Update in place", func(t *testing.T) { r.upd(t, small, rcRow(3002, 20)) }},
		{"Update forwarding a row", func(t *testing.T) { r.upd(t, small, rcRow(3003, 3000)) }},
		{"Update of a forwarded row", func(t *testing.T) { r.upd(t, fwdSmall, rcRow(3004, 200)) }},
		{"Update dropping a spilled value", func(t *testing.T) { r.upd(t, spilled, rcRow(3005, 10)) }},
		{"Delete of a forwarded spilled row", func(t *testing.T) { r.del(t, r.fwd[1]) }},
		{"Delete of a short row", func(t *testing.T) { r.del(t, small) }},
	}
	for _, op := range ops {
		rcFlush(t, p, f)
		before := rcSnapshot(t, p, f)
		op.do(t)
		rcPinned(t, p, 0, op.name)
		if n := rcChangedDirty(t, p, f, before, op.name); n == 0 {
			t.Fatalf("test bug: %s changed no page", op.name)
		}
	}
	r.fwd = r.fwd[:1]
	r.readAll(t, "after the writes")
}
