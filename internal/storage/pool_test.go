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

func plIsExec(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: want *dberr.ExecError, got nil", what)
	}
	var ee *dberr.ExecError
	if !errors.As(err, &ee) {
		t.Fatalf("%s: want *dberr.ExecError, got %T: %v", what, err, err)
	}
}

func plAlloc(t *testing.T, p *storage.Pool, f storage.FileID) *storage.Handle {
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

func plFetch(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID) *storage.Handle {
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

func plNumPages(t *testing.T, p *storage.Pool, f storage.FileID) int {
	t.Helper()
	n, err := p.NumPages(f)
	if err != nil {
		t.Fatalf("NumPages(%d): %v", f, err)
	}
	return n
}

func plDirty(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID) bool {
	t.Helper()
	d, err := p.IsDirty(f, id)
	if err != nil {
		t.Fatalf("IsDirty(%d, %d): %v", f, id, err)
	}
	return d
}

func plPinned(t *testing.T, p *storage.Pool, want int, when string) {
	t.Helper()
	if got := p.Pinned(); got != want {
		t.Fatalf("%s: Pinned() = %d, want %d", when, got, want)
	}
}

// plFill writes a pattern derived from seed into every byte of buf (never 0).
func plFill(buf []byte, seed byte) {
	for i := range buf {
		buf[i] = byte(i)*7 + seed | 1
	}
}

func plCheck(t *testing.T, what string, buf []byte, seed byte) {
	t.Helper()
	if len(buf) != storage.PageSize {
		t.Fatalf("%s: len(Data()) = %d, want %d", what, len(buf), storage.PageSize)
	}
	for i := range buf {
		if want := byte(i)*7 + seed | 1; buf[i] != want {
			t.Fatalf("%s: byte %d = %#x, want %#x", what, i, buf[i], want)
		}
	}
}

func plCheckZero(t *testing.T, what string, buf []byte) {
	t.Helper()
	if len(buf) != storage.PageSize {
		t.Fatalf("%s: len(Data()) = %d, want %d", what, len(buf), storage.PageSize)
	}
	for i, b := range buf {
		if b != 0 {
			t.Fatalf("%s: byte %d = %#x, want 0", what, i, b)
		}
	}
}

// plUnknown returns a FileID that CreateFile has not returned on p so far.
func plUnknown(created []storage.FileID) storage.FileID {
	var max storage.FileID
	for _, f := range created {
		if f > max {
			max = f
		}
	}
	return max + 1000
}

// --- AC1: CreateFile ------------------------------------------------------------

func TestPoolCreateFileDistinctAndEmpty(t *testing.T) {
	p := storage.NewMemPool()
	seen := map[storage.FileID]bool{}
	for i := 0; i < 100; i++ {
		f := p.CreateFile()
		if seen[f] {
			t.Fatalf("CreateFile call %d returned duplicate id %d", i, f)
		}
		seen[f] = true
		if n := plNumPages(t, p, f); n != 0 {
			t.Fatalf("NumPages(new file %d) = %d, want 0", f, n)
		}
	}
	plPinned(t, p, 0, "fresh pool")
}

func TestPoolNewPoolsAreIndependent(t *testing.T) {
	a := storage.NewMemPool()
	b := storage.NewMemPool()
	fa := a.CreateFile()
	h := plAlloc(t, a, fa)
	defer h.Release()
	plPinned(t, b, 0, "other pool after Allocate on first")
}

// --- AC2: Allocate ---------------------------------------------------------------

func TestPoolAllocateSequentialIDsPerFile(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	b := p.CreateFile()
	// Interleave allocations across files: ids are per file.
	order := []storage.FileID{a, a, b, a, b, b, b, a}
	next := map[storage.FileID]int{}
	for i, f := range order {
		before := plNumPages(t, p, f)
		other := a
		if f == a {
			other = b
		}
		otherBefore := plNumPages(t, p, other)
		h := plAlloc(t, p, f)
		if got, want := h.ID(), storage.PageID(next[f]); got != want {
			t.Fatalf("step %d: Allocate(file %d).ID() = %d, want %d", i, f, got, want)
		}
		plCheckZero(t, "new page", h.Data())
		h.Release()
		next[f]++
		if got := plNumPages(t, p, f); got != before+1 {
			t.Fatalf("step %d: NumPages after Allocate = %d, want %d", i, got, before+1)
		}
		if got := plNumPages(t, p, other); got != otherBefore {
			t.Fatalf("step %d: NumPages(other file) changed %d -> %d", i, otherBefore, got)
		}
	}
	if got := plNumPages(t, p, a); got != 4 {
		t.Fatalf("NumPages(a) = %d, want 4", got)
	}
	if got := plNumPages(t, p, b); got != 4 {
		t.Fatalf("NumPages(b) = %d, want 4", got)
	}
}

func TestPoolAllocateZeroedAfterNeighbourWritten(t *testing.T) {
	// A new page is zeroed even when the previous page was fully written.
	p := storage.NewMemPool()
	f := p.CreateFile()
	h0 := plAlloc(t, p, f)
	plFill(h0.Data(), 0xA0)
	h0.Release()
	h1 := plAlloc(t, p, f)
	plCheckZero(t, "page 1 after page 0 written", h1.Data())
	h1.Release()
	g := p.CreateFile()
	hg := plAlloc(t, p, g)
	plCheckZero(t, "page 0 of second file", hg.Data())
	hg.Release()
}

// --- AC3: writes persist through release / fetch ------------------------------

func TestPoolWritesVisibleAfterRelease(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	b := p.CreateFile()

	ha0 := plAlloc(t, p, a)
	ha1 := plAlloc(t, p, a)
	hb0 := plAlloc(t, p, b)
	plFill(ha0.Data(), 0x10)
	plFill(ha1.Data(), 0x20)
	ha0.Release()
	ha1.Release()
	hb0.Release()

	h := plFetch(t, p, a, 0)
	if h.ID() != 0 {
		t.Fatalf("Fetch(a,0).ID() = %d, want 0", h.ID())
	}
	plCheck(t, "a/0 after release", h.Data(), 0x10)
	h.Release()

	h = plFetch(t, p, a, 1)
	if h.ID() != 1 {
		t.Fatalf("Fetch(a,1).ID() = %d, want 1", h.ID())
	}
	plCheck(t, "a/1 after release", h.Data(), 0x20)
	h.Release()

	h = plFetch(t, p, b, 0)
	plCheckZero(t, "b/0 unaffected by writes to a/0", h.Data())
	h.Release()
}

func TestPoolWritesThroughFetchedHandlePersist(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	b := p.CreateFile()
	plAlloc(t, p, a).Release()
	hb := plAlloc(t, p, b)
	plFill(hb.Data(), 0x55)
	hb.Release()

	h := plFetch(t, p, a, 0)
	plFill(h.Data(), 0x33)
	h.Release()

	h = plFetch(t, p, a, 0)
	plCheck(t, "a/0 rewritten via Fetch", h.Data(), 0x33)
	// Overwrite again, partially, and check the change is seen.
	h.Data()[0] = 0
	h.Data()[storage.PageSize-1] = 0
	h.Release()

	h = plFetch(t, p, a, 0)
	d := h.Data()
	if d[0] != 0 || d[storage.PageSize-1] != 0 || d[1] != byte(1)*7+0x33|1 {
		t.Fatalf("a/0 second rewrite not seen: d[0]=%#x d[1]=%#x d[last]=%#x", d[0], d[1], d[storage.PageSize-1])
	}
	h.Release()

	h = plFetch(t, p, b, 0)
	plCheck(t, "b/0 unaffected by writes to a/0", h.Data(), 0x55)
	h.Release()
}

// --- AC4: errors leave Pinned unchanged -----------------------------------------

func TestPoolFetchOutOfRange(t *testing.T) {
	p := storage.NewMemPool()
	f := p.CreateFile()

	// Empty file: page 0 does not exist.
	_, err := p.Fetch(f, 0)
	plIsExec(t, "Fetch(empty file, 0)", err)
	plPinned(t, p, 0, "after failed Fetch on empty file")

	for i := 0; i < 3; i++ {
		plAlloc(t, p, f).Release()
	}
	held := plFetch(t, p, f, 0) // keep one pin so "unchanged" isn't just 0
	defer held.Release()

	// id == NumPages - 1 works.
	h := plFetch(t, p, f, 2)
	h.Release()
	plPinned(t, p, 1, "after Fetch/Release of last page")

	for _, id := range []storage.PageID{3, 4, 1000, math.MaxUint32} {
		_, err := p.Fetch(f, id)
		plIsExec(t, "Fetch(f, out of range)", err)
		plPinned(t, p, 1, "after failed Fetch")
	}
	if n := plNumPages(t, p, f); n != 3 {
		t.Fatalf("NumPages changed after failed Fetch: %d, want 3", n)
	}
}

func TestPoolUnknownFileErrors(t *testing.T) {
	p := storage.NewMemPool()
	f := p.CreateFile()
	plAlloc(t, p, f).Release()
	held := plFetch(t, p, f, 0)
	defer held.Release()

	for _, bad := range []storage.FileID{plUnknown([]storage.FileID{f}), math.MaxUint32} {
		_, err := p.Fetch(bad, 0)
		plIsExec(t, "Fetch(unknown file)", err)
		plPinned(t, p, 1, "after Fetch(unknown)")

		_, err = p.Allocate(bad)
		plIsExec(t, "Allocate(unknown file)", err)
		plPinned(t, p, 1, "after Allocate(unknown)")

		_, err = p.NumPages(bad)
		plIsExec(t, "NumPages(unknown file)", err)

		_, err = p.IsDirty(bad, 0)
		plIsExec(t, "IsDirty(unknown file)", err)

		plIsExec(t, "FlushFile(unknown file)", p.FlushFile(bad))
		plPinned(t, p, 1, "after all unknown-file calls")
	}
	// The real file is untouched.
	if n := plNumPages(t, p, f); n != 1 {
		t.Fatalf("NumPages(f) = %d, want 1", n)
	}
}

func TestPoolDroppedFileErrors(t *testing.T) {
	p := storage.NewMemPool()
	keep := p.CreateFile()
	gone := p.CreateFile()
	plAlloc(t, p, keep).Release()
	plAlloc(t, p, gone).Release()
	plAlloc(t, p, gone).Release()
	if err := p.DropFile(gone); err != nil {
		t.Fatalf("DropFile: %v", err)
	}
	held := plFetch(t, p, keep, 0)
	defer held.Release()

	for _, id := range []storage.PageID{0, 1} {
		_, err := p.Fetch(gone, id)
		plIsExec(t, "Fetch(dropped file)", err)
		plPinned(t, p, 1, "after Fetch(dropped)")
	}
	_, err := p.Allocate(gone)
	plIsExec(t, "Allocate(dropped file)", err)
	plPinned(t, p, 1, "after Allocate(dropped)")
	_, err = p.NumPages(gone)
	plIsExec(t, "NumPages(dropped file)", err)
	_, err = p.IsDirty(gone, 0)
	plIsExec(t, "IsDirty(dropped file)", err)
	plIsExec(t, "FlushFile(dropped file)", p.FlushFile(gone))
	plPinned(t, p, 1, "after all dropped-file calls")
}

// --- AC5: pin counting ------------------------------------------------------------

func TestPoolPinCounting(t *testing.T) {
	p := storage.NewMemPool()
	f := p.CreateFile()
	plPinned(t, p, 0, "start")

	h0 := plAlloc(t, p, f)
	plPinned(t, p, 1, "after Allocate")
	h1 := plAlloc(t, p, f)
	plPinned(t, p, 2, "after second Allocate")

	a := plFetch(t, p, f, 0)
	plPinned(t, p, 3, "after Fetch of pinned page 0")
	b := plFetch(t, p, f, 0)
	plPinned(t, p, 4, "after second Fetch of page 0 (counts 2)")

	h0.Release()
	plPinned(t, p, 3, "after releasing allocate handle 0")
	h1.Release()
	plPinned(t, p, 2, "after releasing allocate handle 1")
	a.Release()
	plPinned(t, p, 1, "after releasing first fetch")
	b.Release()
	plPinned(t, p, 0, "after releasing second fetch")
}

func TestPoolDoubleReleaseIsNoOp(t *testing.T) {
	p := storage.NewMemPool()
	f := p.CreateFile()
	plAlloc(t, p, f).Release()

	a := plFetch(t, p, f, 0)
	b := plFetch(t, p, f, 0)
	plPinned(t, p, 2, "two fetches")

	a.Release()
	plPinned(t, p, 1, "after first release of a")
	a.Release()
	plPinned(t, p, 1, "after second release of a (b still holds its pin)")
	a.Release()
	plPinned(t, p, 1, "after third release of a")

	// b's pin is still real: the page is still pinned, so DropFile refuses.
	plIsExec(t, "DropFile while b pinned (a released twice)", p.DropFile(f))

	b.Release()
	plPinned(t, p, 0, "after releasing b")
	b.Release()
	plPinned(t, p, 0, "after second release of b")

	// Double release of an Allocate handle too.
	h := plAlloc(t, p, f)
	h.Release()
	h.Release()
	plPinned(t, p, 0, "after double release of allocate handle")
}

// --- AC6: dirty flags ---------------------------------------------------------------

func TestPoolDirtyLifecycle(t *testing.T) {
	p := storage.NewMemPool()
	f := p.CreateFile()
	for i := 0; i < 3; i++ {
		h := plAlloc(t, p, f)
		h.Release()
		if !plDirty(t, p, f, storage.PageID(i)) {
			t.Fatalf("page %d not dirty after Allocate", i)
		}
	}
	if err := p.FlushFile(f); err != nil {
		t.Fatalf("FlushFile: %v", err)
	}
	for i := 0; i < 3; i++ {
		if plDirty(t, p, f, storage.PageID(i)) {
			t.Fatalf("page %d dirty after FlushFile", i)
		}
	}

	h := plFetch(t, p, f, 1)
	h.Release()
	if !plDirty(t, p, f, 1) {
		t.Fatalf("page 1 not dirty after Fetch+Release")
	}
	if plDirty(t, p, f, 0) || plDirty(t, p, f, 2) {
		t.Fatalf("Fetch+Release of page 1 dirtied another page")
	}

	// A flush clears it again; and a flush with nothing dirty succeeds.
	if err := p.FlushFile(f); err != nil {
		t.Fatalf("second FlushFile: %v", err)
	}
	if plDirty(t, p, f, 1) {
		t.Fatalf("page 1 dirty after second FlushFile")
	}
	if err := p.FlushFile(f); err != nil {
		t.Fatalf("FlushFile with nothing dirty: %v", err)
	}
	plPinned(t, p, 0, "end")
}

func TestPoolDirtyBeforeReleaseOfAllocate(t *testing.T) {
	// "WHEN a page is allocated, IsDirty SHALL be true" — already while pinned.
	p := storage.NewMemPool()
	f := p.CreateFile()
	h := plAlloc(t, p, f)
	if !plDirty(t, p, f, h.ID()) {
		t.Fatalf("freshly allocated page not dirty")
	}
	h.Release()
}

func TestPoolFlushEmptyFile(t *testing.T) {
	p := storage.NewMemPool()
	f := p.CreateFile()
	if err := p.FlushFile(f); err != nil {
		t.Fatalf("FlushFile(empty file): %v", err)
	}
}

func TestPoolFlushIsPerFile(t *testing.T) {
	p := storage.NewMemPool()
	a := p.CreateFile()
	b := p.CreateFile()
	plAlloc(t, p, a).Release()
	plAlloc(t, p, b).Release()
	if err := p.FlushFile(a); err != nil {
		t.Fatalf("FlushFile(a): %v", err)
	}
	if plDirty(t, p, a, 0) {
		t.Fatalf("a/0 dirty after FlushFile(a)")
	}
	if !plDirty(t, p, b, 0) {
		t.Fatalf("FlushFile(a) cleared the dirty flag of b/0")
	}
}

func TestPoolFlushKeepsData(t *testing.T) {
	p := storage.NewMemPool()
	f := p.CreateFile()
	h := plAlloc(t, p, f)
	plFill(h.Data(), 0x42)
	h.Release()
	if err := p.FlushFile(f); err != nil {
		t.Fatalf("FlushFile: %v", err)
	}
	h = plFetch(t, p, f, 0)
	plCheck(t, "after FlushFile", h.Data(), 0x42)
	h.Release()
}

// --- AC7: DropFile --------------------------------------------------------------------

func TestPoolDropFileRefusedWhilePinned(t *testing.T) {
	p := storage.NewMemPool()
	f := p.CreateFile()
	h0 := plAlloc(t, p, f)
	plFill(h0.Data(), 0x61)
	h0.Release()
	plAlloc(t, p, f).Release()

	pin := plFetch(t, p, f, 1)
	plIsExec(t, "DropFile with pinned page", p.DropFile(f))
	plPinned(t, p, 1, "after refused DropFile")

	// Still usable.
	if n := plNumPages(t, p, f); n != 2 {
		t.Fatalf("NumPages after refused DropFile = %d, want 2", n)
	}
	h := plFetch(t, p, f, 0)
	plCheck(t, "data after refused DropFile", h.Data(), 0x61)
	h.Release()
	h2 := plAlloc(t, p, f)
	if h2.ID() != 2 {
		t.Fatalf("Allocate after refused DropFile: id %d, want 2", h2.ID())
	}
	h2.Release()

	pin.Release()
	if err := p.DropFile(f); err != nil {
		t.Fatalf("DropFile after release: %v", err)
	}
}

func TestPoolDropFileRefusedWhileAllocateHandlePinned(t *testing.T) {
	p := storage.NewMemPool()
	f := p.CreateFile()
	h := plAlloc(t, p, f)
	plIsExec(t, "DropFile with allocate handle pinned", p.DropFile(f))
	if n := plNumPages(t, p, f); n != 1 {
		t.Fatalf("NumPages after refused DropFile = %d, want 1", n)
	}
	h.Release()
	if err := p.DropFile(f); err != nil {
		t.Fatalf("DropFile after release: %v", err)
	}
}

func TestPoolDropFileSucceedsWhenUnpinned(t *testing.T) {
	p := storage.NewMemPool()
	keep := p.CreateFile()
	gone := p.CreateFile()
	hk := plAlloc(t, p, keep)
	plFill(hk.Data(), 0x71)
	hk.Release()
	plAlloc(t, p, gone).Release()
	plAlloc(t, p, gone).Release()

	if err := p.DropFile(gone); err != nil {
		t.Fatalf("DropFile: %v", err)
	}
	plPinned(t, p, 0, "after DropFile")
	_, err := p.Fetch(gone, 0)
	plIsExec(t, "Fetch after DropFile", err)

	// Other file is unaffected.
	if n := plNumPages(t, p, keep); n != 1 {
		t.Fatalf("NumPages(keep) = %d, want 1", n)
	}
	h := plFetch(t, p, keep, 0)
	plCheck(t, "keep/0 after dropping other file", h.Data(), 0x71)
	h.Release()
}

func TestPoolDropEmptyFile(t *testing.T) {
	p := storage.NewMemPool()
	f := p.CreateFile()
	if err := p.DropFile(f); err != nil {
		t.Fatalf("DropFile(empty file): %v", err)
	}
	_, err := p.NumPages(f)
	plIsExec(t, "NumPages after DropFile", err)
}

func TestPoolCreateAfterDropDoesNotReuseID(t *testing.T) {
	p := storage.NewMemPool()
	var created []storage.FileID
	for i := 0; i < 5; i++ {
		created = append(created, p.CreateFile())
	}
	// Drop the newest (the obvious candidate for reuse) and the oldest.
	dropped := map[storage.FileID]bool{created[4]: true, created[0]: true}
	for f := range dropped {
		if err := p.DropFile(f); err != nil {
			t.Fatalf("DropFile(%d): %v", f, err)
		}
	}
	live := map[storage.FileID]bool{created[1]: true, created[2]: true, created[3]: true}
	for i := 0; i < 50; i++ {
		f := p.CreateFile()
		if dropped[f] {
			t.Fatalf("CreateFile after drop returned dropped id %d", f)
		}
		if live[f] {
			t.Fatalf("CreateFile after drop returned live id %d", f)
		}
		live[f] = true
		if n := plNumPages(t, p, f); n != 0 {
			t.Fatalf("NumPages(new file %d) = %d, want 0", f, n)
		}
	}
}

// --- AC8: concurrency -------------------------------------------------------------------

func TestPoolConcurrentFetchRelease(t *testing.T) {
	p := storage.NewMemPool()
	f := p.CreateFile()
	const pages = 5
	for i := 0; i < pages; i++ {
		h := plAlloc(t, p, f)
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
				h, err := p.Fetch(f, id)
				if err != nil {
					errs <- "Fetch: " + err.Error()
					return
				}
				if h.ID() != id || h.Data()[0] != byte(id+1) {
					h.Release()
					errs <- "wrong page contents"
					return
				}
				_ = p.Pinned()
				h.Release()
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	plPinned(t, p, 0, "after concurrent Fetch/Release")
	if n := plNumPages(t, p, f); n != pages {
		t.Fatalf("NumPages = %d, want %d", n, pages)
	}
}
