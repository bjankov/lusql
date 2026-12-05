package storage_test

import (
	"errors"
	"math"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/storage"
)

// Step 9: in-memory buffer pool with pin guards (D-14, D-19, D-26, D-41, D-46).

// --- helpers ----------------------------------------------------------------

func poolWantExecErr(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: got nil error, want *dberr.ExecError", what)
	}
	var ee *dberr.ExecError
	if !errors.As(err, &ee) {
		t.Fatalf("%s: got %T (%v), want *dberr.ExecError", what, err, err)
	}
}

func poolNumPages(t *testing.T, p *storage.Pool, f storage.FileID) int {
	t.Helper()
	n, err := p.NumPages(f)
	if err != nil {
		t.Fatalf("NumPages(%d): %v", f, err)
	}
	return n
}

func poolAlloc(t *testing.T, p *storage.Pool, f storage.FileID) *storage.Handle {
	t.Helper()
	h, err := p.Allocate(f)
	if err != nil {
		t.Fatalf("Allocate(%d): %v", f, err)
	}
	if h == nil {
		t.Fatalf("Allocate(%d): nil handle", f)
	}
	return h
}

func poolFetch(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID) *storage.Handle {
	t.Helper()
	h, err := p.Fetch(f, id)
	if err != nil {
		t.Fatalf("Fetch(%d, %d): %v", f, id, err)
	}
	if h == nil {
		t.Fatalf("Fetch(%d, %d): nil handle", f, id)
	}
	return h
}

func poolDirty(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID) bool {
	t.Helper()
	d, err := p.IsDirty(f, id)
	if err != nil {
		t.Fatalf("IsDirty(%d, %d): %v", f, id, err)
	}
	return d
}

func poolFlush(t *testing.T, p *storage.Pool, f storage.FileID) {
	t.Helper()
	if err := p.FlushFile(f); err != nil {
		t.Fatalf("FlushFile(%d): %v", f, err)
	}
}

func poolWantPinned(t *testing.T, p *storage.Pool, want int) {
	t.Helper()
	if got := p.Pinned(); got != want {
		t.Fatalf("Pinned() = %d, want %d", got, want)
	}
}

// poolAllocN allocates n pages in f and releases each handle.
func poolAllocN(t *testing.T, p *storage.Pool, f storage.FileID, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		poolAlloc(t, p, f).Release()
	}
}

// poolFillPattern writes a non-zero pattern depending on seed into buf.
func poolFillPattern(buf []byte, seed byte) {
	for i := range buf {
		buf[i] = byte(i*7) ^ seed | 1
	}
}

func poolHasPattern(buf []byte, seed byte) bool {
	if len(buf) != storage.PageSize {
		return false
	}
	for i := range buf {
		if buf[i] != byte(i*7)^seed|1 {
			return false
		}
	}
	return true
}

func poolAllZero(buf []byte) bool {
	for _, b := range buf {
		if b != 0 {
			return false
		}
	}
	return true
}

// --- AC1: CreateFile ids count up from 0; new files are empty --------------

func TestPoolCreateFileCountsUpFromZero(t *testing.T) {
	p := storage.NewMemPool()
	for i := 0; i < 100; i++ {
		f := p.CreateFile()
		if f != storage.FileID(i) {
			t.Fatalf("CreateFile call %d returned %d, want %d", i, f, i)
		}
		if n := poolNumPages(t, p, f); n != 0 {
			t.Fatalf("NumPages(new file %d) = %d, want 0", f, n)
		}
	}
	poolWantPinned(t, p, 0)
}

func TestPoolNewPoolsAreIndependent(t *testing.T) {
	a := storage.NewMemPool()
	b := storage.NewMemPool()
	if f := a.CreateFile(); f != 0 {
		t.Fatalf("pool a first CreateFile = %d, want 0", f)
	}
	if f := b.CreateFile(); f != 0 {
		t.Fatalf("pool b first CreateFile = %d, want 0", f)
	}
	h := poolAlloc(t, a, 0)
	poolWantPinned(t, a, 1)
	poolWantPinned(t, b, 0)
	if n := poolNumPages(t, b, 0); n != 0 {
		t.Fatalf("pool b NumPages = %d after allocating in pool a, want 0", n)
	}
	h.Release()
	poolWantPinned(t, a, 0)
}

// --- AC2: Allocate gives per-file ids 0,1,2…, zeroed pages -----------------

func TestPoolAllocateSequentialIDsPerFile(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	b := p.CreateFile()
	// Interleave a, a, b, a, b, b, a ...: each file counts on its own.
	order := []storage.FileID{a, a, b, a, b, b, a, b, a, a}
	next := map[storage.FileID]int{a: 0, b: 0}
	for _, f := range order {
		other := a
		if f == a {
			other = b
		}
		otherBefore := poolNumPages(t, p, other)
		h := poolAlloc(t, p, f)
		if h.ID() != storage.PageID(next[f]) {
			t.Fatalf("Allocate(%d) id = %d, want %d", f, h.ID(), next[f])
		}
		d := h.Data()
		if len(d) != storage.PageSize {
			t.Fatalf("Allocate(%d) Data len = %d, want %d", f, len(d), storage.PageSize)
		}
		if !poolAllZero(d) {
			t.Fatalf("Allocate(%d) page %d is not all zeros", f, h.ID())
		}
		h.Release()
		next[f]++
		if n := poolNumPages(t, p, f); n != next[f] {
			t.Fatalf("NumPages(%d) = %d after allocation, want %d", f, n, next[f])
		}
		if n := poolNumPages(t, p, other); n != otherBefore {
			t.Fatalf("NumPages(other %d) changed %d -> %d", other, otherBefore, n)
		}
	}
}

func TestPoolAllocateZeroedAfterNeighbourWritten(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	b := p.CreateFile()
	h := poolAlloc(t, p, a)
	poolFillPattern(h.Data(), 0x5A)
	h.Release()
	hb := poolAlloc(t, p, b)
	poolFillPattern(hb.Data(), 0xC3)
	hb.Release()

	h2 := poolAlloc(t, p, a)
	if h2.ID() != 1 {
		t.Fatalf("second Allocate(a) id = %d, want 1", h2.ID())
	}
	if len(h2.Data()) != storage.PageSize || !poolAllZero(h2.Data()) {
		t.Fatalf("second page of a is not PageSize zero bytes")
	}
	h2.Release()
	h3 := poolAlloc(t, p, b)
	if h3.ID() != 1 || !poolAllZero(h3.Data()) {
		t.Fatalf("second page of b: id %d, zero=%v; want id 1, zero", h3.ID(), poolAllZero(h3.Data()))
	}
	h3.Release()
}

// --- AC3: writes through a handle survive release ---------------------------

func TestPoolWritesVisibleAfterRelease(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	b := p.CreateFile()
	poolAllocN(t, p, b, 1)

	h0 := poolAlloc(t, p, a)
	poolFillPattern(h0.Data(), 0x11)
	h0.Release()
	h1 := poolAlloc(t, p, a)
	poolFillPattern(h1.Data(), 0x22)
	h1.Release()

	f0 := poolFetch(t, p, a, 0)
	if f0.ID() != 0 {
		t.Fatalf("Fetch(a, 0).ID() = %d, want 0", f0.ID())
	}
	if !poolHasPattern(f0.Data(), 0x11) {
		t.Fatalf("Fetch(a, 0) does not see bytes written before release")
	}
	f0.Release()
	f1 := poolFetch(t, p, a, 1)
	if f1.ID() != 1 {
		t.Fatalf("Fetch(a, 1).ID() = %d, want 1", f1.ID())
	}
	if !poolHasPattern(f1.Data(), 0x22) {
		t.Fatalf("Fetch(a, 1) does not see its own bytes")
	}
	f1.Release()

	fb := poolFetch(t, p, b, 0)
	if len(fb.Data()) != storage.PageSize || !poolAllZero(fb.Data()) {
		t.Fatalf("page 0 of another file changed after writing file a")
	}
	fb.Release()
	poolWantPinned(t, p, 0)
}

func TestPoolWritesThroughFetchedHandlePersist(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	b := p.CreateFile()
	poolAllocN(t, p, a, 1)
	hb := poolAlloc(t, p, b)
	poolFillPattern(hb.Data(), 0x77)
	hb.Release()

	for round, seed := range []byte{0x31, 0x42, 0x53} {
		h := poolFetch(t, p, a, 0)
		poolFillPattern(h.Data(), seed)
		h.Release()
		g := poolFetch(t, p, a, 0)
		if !poolHasPattern(g.Data(), seed) {
			t.Fatalf("round %d: Fetch does not see bytes written through an earlier Fetch handle", round)
		}
		g.Release()
	}
	g := poolFetch(t, p, b, 0)
	if !poolHasPattern(g.Data(), 0x77) {
		t.Fatalf("page 0 of file b changed after writing file a")
	}
	g.Release()
}

// --- AC4: errors on bad ids and unknown/dropped files ----------------------

func TestPoolFetchOutOfRange(t *testing.T) {
	p := storage.NewMemPool()
	empty := p.CreateFile()
	a := p.CreateFile()
	poolAllocN(t, p, a, 3)

	// Hold one pin so "unchanged" is checked against a non-zero count.
	held := poolFetch(t, p, a, 0)
	poolWantPinned(t, p, 1)

	h, err := p.Fetch(empty, 0)
	poolWantExecErr(t, "Fetch(empty file, 0)", err)
	if h != nil {
		t.Fatalf("Fetch(empty file, 0) returned a non-nil handle with an error")
	}
	poolWantPinned(t, p, 1)

	for _, id := range []storage.PageID{3, 4, 1000, math.MaxUint32} {
		h, err := p.Fetch(a, id)
		poolWantExecErr(t, "Fetch(a, out of range)", err)
		if h != nil {
			t.Fatalf("Fetch(a, %d) returned a non-nil handle with an error", id)
		}
		poolWantPinned(t, p, 1)
	}

	// id == NumPages-1 is the last valid page.
	last := poolFetch(t, p, a, 2)
	if last.ID() != 2 {
		t.Fatalf("Fetch(a, 2).ID() = %d, want 2", last.ID())
	}
	poolWantPinned(t, p, 2)
	last.Release()
	held.Release()
	poolWantPinned(t, p, 0)
}

func poolCheckFileGone(t *testing.T, p *storage.Pool, f storage.FileID, label string) {
	t.Helper()
	before := p.Pinned()

	h, err := p.Fetch(f, 0)
	poolWantExecErr(t, label+": Fetch", err)
	if h != nil {
		t.Fatalf("%s: Fetch returned a non-nil handle with an error", label)
	}
	poolWantPinned(t, p, before)

	h, err = p.Allocate(f)
	poolWantExecErr(t, label+": Allocate", err)
	if h != nil {
		t.Fatalf("%s: Allocate returned a non-nil handle with an error", label)
	}
	poolWantPinned(t, p, before)

	_, err = p.NumPages(f)
	poolWantExecErr(t, label+": NumPages", err)
	_, err = p.IsDirty(f, 0)
	poolWantExecErr(t, label+": IsDirty", err)
	err = p.FlushFile(f)
	poolWantExecErr(t, label+": FlushFile", err)
	poolWantPinned(t, p, before)
}

func TestPoolUnknownFileErrors(t *testing.T) {
	p := storage.NewMemPool()
	// Fresh pool: no file exists yet, not even 0.
	poolCheckFileGone(t, p, 0, "fresh pool file 0")

	a := p.CreateFile() // 0
	poolAllocN(t, p, a, 2)
	held := poolFetch(t, p, a, 1)
	for _, f := range []storage.FileID{a + 1, a + 2, 1000, math.MaxUint32} {
		poolCheckFileGone(t, p, f, "never-created file")
	}
	held.Release()
	poolWantPinned(t, p, 0)
}

func TestPoolDroppedFileErrors(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	b := p.CreateFile()
	poolAllocN(t, p, a, 2)
	poolAllocN(t, p, b, 1)
	if err := p.DropFile(a); err != nil {
		t.Fatalf("DropFile(a): %v", err)
	}
	held := poolFetch(t, p, b, 0)
	poolCheckFileGone(t, p, a, "dropped file")
	held.Release()
	poolWantPinned(t, p, 0)
}

// --- AC5: pin counting -------------------------------------------------------

func TestPoolPinCounting(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	poolWantPinned(t, p, 0)

	h0 := poolAlloc(t, p, a)
	poolWantPinned(t, p, 1)
	h1 := poolAlloc(t, p, a)
	poolWantPinned(t, p, 2)

	f1 := poolFetch(t, p, a, 0)
	poolWantPinned(t, p, 3)
	f2 := poolFetch(t, p, a, 0) // same page again counts again
	poolWantPinned(t, p, 4)

	f1.Release()
	poolWantPinned(t, p, 3)
	h0.Release()
	poolWantPinned(t, p, 2)
	f2.Release()
	poolWantPinned(t, p, 1)
	h1.Release()
	poolWantPinned(t, p, 0)
}

func TestPoolDoubleReleaseIsNoOp(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	h := poolAlloc(t, p, a)
	h.Release()
	poolWantPinned(t, p, 0)
	h.Release()
	poolWantPinned(t, p, 0)

	f1 := poolFetch(t, p, a, 0)
	f2 := poolFetch(t, p, a, 0)
	poolWantPinned(t, p, 2)
	f1.Release()
	poolWantPinned(t, p, 1)
	f1.Release()
	f1.Release()
	poolWantPinned(t, p, 1)

	// f2 still pins the page, so the double release must not have removed
	// its pin: DropFile is still refused.
	poolWantExecErr(t, "DropFile while f2 pinned after f1 double release", p.DropFile(a))
	f2.Release()
	poolWantPinned(t, p, 0)
	if err := p.DropFile(a); err != nil {
		t.Fatalf("DropFile after all releases: %v", err)
	}
}

// --- AC6: dirty flags --------------------------------------------------------

func TestPoolDirtyLifecycle(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	poolAllocN(t, p, a, 3)
	for id := storage.PageID(0); id < 3; id++ {
		if !poolDirty(t, p, a, id) {
			t.Fatalf("page %d not dirty after Allocate", id)
		}
	}
	poolFlush(t, p, a)
	for id := storage.PageID(0); id < 3; id++ {
		if poolDirty(t, p, a, id) {
			t.Fatalf("page %d still dirty after FlushFile", id)
		}
	}

	h := poolFetch(t, p, a, 1)
	h.Release()
	if !poolDirty(t, p, a, 1) {
		t.Fatalf("page 1 not dirty after Fetch+Release")
	}
	for _, id := range []storage.PageID{0, 2} {
		if poolDirty(t, p, a, id) {
			t.Fatalf("page %d dirty though only page 1 was released", id)
		}
	}

	poolFlush(t, p, a)
	if poolDirty(t, p, a, 1) {
		t.Fatalf("page 1 still dirty after second FlushFile")
	}
	// A new allocation after a flush is dirty; old pages stay clean.
	poolAllocN(t, p, a, 1)
	if !poolDirty(t, p, a, 3) {
		t.Fatalf("page 3 not dirty after Allocate following a flush")
	}
	if poolDirty(t, p, a, 0) {
		t.Fatalf("page 0 became dirty from allocating page 3")
	}
}

func TestPoolDirtyWhileAllocateHandleHeld(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	h := poolAlloc(t, p, a)
	if !poolDirty(t, p, a, 0) {
		t.Fatalf("allocated page not dirty while its handle is held")
	}
	h.Release()
	if !poolDirty(t, p, a, 0) {
		t.Fatalf("allocated page not dirty after release")
	}
}

func TestPoolFlushEmptyFile(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	poolFlush(t, p, a)
	if n := poolNumPages(t, p, a); n != 0 {
		t.Fatalf("NumPages after flushing empty file = %d, want 0", n)
	}
}

// Silent-correctness: flushing one file must not mark another file's dirty
// pages clean (in Phase 7 that would lose writes).
func TestPoolFlushIsPerFile(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	b := p.CreateFile()
	poolAllocN(t, p, a, 2)
	poolAllocN(t, p, b, 2)
	poolFlush(t, p, a)
	for id := storage.PageID(0); id < 2; id++ {
		if poolDirty(t, p, a, id) {
			t.Fatalf("a page %d dirty after FlushFile(a)", id)
		}
		if !poolDirty(t, p, b, id) {
			t.Fatalf("b page %d clean after FlushFile(a); only a was flushed", id)
		}
	}
	poolFlush(t, p, b)
	for id := storage.PageID(0); id < 2; id++ {
		if poolDirty(t, p, b, id) {
			t.Fatalf("b page %d dirty after FlushFile(b)", id)
		}
	}
}

func TestPoolFlushKeepsData(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	h := poolAlloc(t, p, a)
	poolFillPattern(h.Data(), 0x6B)
	h.Release()
	poolFlush(t, p, a)
	g := poolFetch(t, p, a, 0)
	if !poolHasPattern(g.Data(), 0x6B) {
		t.Fatalf("FlushFile changed page data")
	}
	g.Release()
	if n := poolNumPages(t, p, a); n != 1 {
		t.Fatalf("NumPages after flush = %d, want 1", n)
	}
}

// --- AC7: DropFile -----------------------------------------------------------

func TestPoolDropFileRefusedWhilePinned(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	h := poolAlloc(t, p, a)
	poolFillPattern(h.Data(), 0x29)
	h.Release()
	poolAllocN(t, p, a, 1)

	pin := poolFetch(t, p, a, 1)
	poolWantExecErr(t, "DropFile with pinned page", p.DropFile(a))
	poolWantPinned(t, p, 1)

	// The file is still usable.
	if n := poolNumPages(t, p, a); n != 2 {
		t.Fatalf("NumPages after refused drop = %d, want 2", n)
	}
	g := poolFetch(t, p, a, 0)
	if !poolHasPattern(g.Data(), 0x29) {
		t.Fatalf("data lost after refused drop")
	}
	g.Release()
	nh := poolAlloc(t, p, a)
	if nh.ID() != 2 {
		t.Fatalf("Allocate after refused drop id = %d, want 2", nh.ID())
	}
	nh.Release()
	if _, err := p.IsDirty(a, 0); err != nil {
		t.Fatalf("IsDirty after refused drop: %v", err)
	}
	poolFlush(t, p, a)

	pin.Release()
	poolWantPinned(t, p, 0)
	if err := p.DropFile(a); err != nil {
		t.Fatalf("DropFile after release: %v", err)
	}
	poolCheckFileGone(t, p, a, "dropped after release")
}

func TestPoolDropFileRefusedWhileAllocateHandleHeld(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	h := poolAlloc(t, p, a)
	poolWantExecErr(t, "DropFile with unreleased Allocate handle", p.DropFile(a))
	if n := poolNumPages(t, p, a); n != 1 {
		t.Fatalf("NumPages after refused drop = %d, want 1", n)
	}
	h.Release()
	if err := p.DropFile(a); err != nil {
		t.Fatalf("DropFile after release: %v", err)
	}
}

func TestPoolDropFileSucceedsWhenUnpinned(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	b := p.CreateFile()
	poolAllocN(t, p, a, 3)
	hb := poolAlloc(t, p, b)
	poolFillPattern(hb.Data(), 0x4E)
	hb.Release()
	poolAllocN(t, p, b, 1)

	if err := p.DropFile(a); err != nil {
		t.Fatalf("DropFile(a): %v", err)
	}
	for _, id := range []storage.PageID{0, 1, 2} {
		h, err := p.Fetch(a, id)
		poolWantExecErr(t, "Fetch after drop", err)
		if h != nil {
			t.Fatalf("Fetch(dropped, %d) returned a non-nil handle", id)
		}
	}
	poolWantPinned(t, p, 0)

	// The other file is untouched.
	if n := poolNumPages(t, p, b); n != 2 {
		t.Fatalf("NumPages(b) after dropping a = %d, want 2", n)
	}
	g := poolFetch(t, p, b, 0)
	if !poolHasPattern(g.Data(), 0x4E) {
		t.Fatalf("file b data changed after dropping a")
	}
	g.Release()
	if !poolDirty(t, p, b, 1) {
		t.Fatalf("file b dirty flag lost after dropping a")
	}
}

func TestPoolDropEmptyFile(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	if err := p.DropFile(a); err != nil {
		t.Fatalf("DropFile(empty): %v", err)
	}
	_, err := p.NumPages(a)
	poolWantExecErr(t, "NumPages after dropping empty file", err)
}

func TestPoolCreateAfterDropDoesNotReuseID(t *testing.T) {
	p := storage.NewMemPool()
	var ids []storage.FileID
	for i := 0; i < 4; i++ {
		ids = append(ids, p.CreateFile())
	}
	// Drop the newest and the oldest.
	dropped := map[storage.FileID]bool{ids[3]: true, ids[0]: true}
	for f := range dropped {
		if err := p.DropFile(f); err != nil {
			t.Fatalf("DropFile(%d): %v", f, err)
		}
	}
	seen := map[storage.FileID]bool{ids[1]: true, ids[2]: true}
	for i := 0; i < 50; i++ {
		f := p.CreateFile()
		if dropped[f] {
			t.Fatalf("CreateFile returned dropped id %d", f)
		}
		if seen[f] {
			t.Fatalf("CreateFile returned id %d already in use", f)
		}
		seen[f] = true
		if n := poolNumPages(t, p, f); n != 0 {
			t.Fatalf("NumPages(new file %d) = %d, want 0", f, n)
		}
	}
}

// --- AC8: concurrent readers -------------------------------------------------

func TestPoolConcurrentFetchRelease(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	const pages = 5
	for i := 0; i < pages; i++ {
		h := poolAlloc(t, p, a)
		h.Data()[0] = byte(i + 1)
		h.Release()
	}

	const workers, iters = 8, 1000
	var wg sync.WaitGroup
	errs := make(chan string, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				id := storage.PageID((w + i) % pages)
				h, err := p.Fetch(a, id)
				if err != nil {
					errs <- "Fetch: " + err.Error()
					return
				}
				if h.ID() != id || h.Data()[0] != byte(id+1) {
					errs <- "wrong page content under concurrency"
					h.Release()
					return
				}
				if p.Pinned() < 1 {
					errs <- "Pinned < 1 while holding a handle"
					h.Release()
					return
				}
				_, _ = p.NumPages(a)
				h.Release()
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	poolWantPinned(t, p, 0)
}
