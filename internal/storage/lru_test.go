package storage_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 57: a bounded LRU pool with eviction and counters (D-25, D-26, D-27,
// D-32, D-23, D-46; Phase 7 conventions: buffer pool and force).
//
// Accounting (pinned by the planner): a Fetch or an internal read (Heap.Get)
// of a resident page is a hit and makes it most recently used; of a
// non-resident page it is a miss. Allocate is neither and makes the new page
// most recently used. Release doesn't change recency, and still marks the
// page dirty (D-26; ReleaseClean is Step 59). Evicting a dirty page writes
// it (Writes + 1); a clean page is dropped. Pages of CreateFile files take
// no frame and are never evicted.

// --- helpers ----------------------------------------------------------------

func lrOpen(t *testing.T, dir string, frames int) *storage.Pool {
	t.Helper()
	p, err := storage.OpenPool(dir, frames)
	if err != nil {
		t.Fatalf("OpenPool(%q, %d): %v", dir, frames, err)
	}
	return p
}

func lrWantStats(t *testing.T, p *storage.Pool, what string, want storage.PoolStats) {
	t.Helper()
	if got := p.Stats(); got != want {
		t.Fatalf("%s: Stats() = %+v, want %+v", what, got, want)
	}
}

// lrWantResident checks Resident for each listed page of f.
func lrWantResident(t *testing.T, p *storage.Pool, f storage.FileID, what string, want bool, ids ...int) {
	t.Helper()
	for _, id := range ids {
		if got := p.Resident(f, storage.PageID(id)); got != want {
			t.Fatalf("%s: Resident(page %d) = %v, want %v", what, id, got, want)
		}
	}
}

// lrRange is lo, lo+1, ..., hi-1.
func lrRange(lo, hi int) []int {
	var out []int
	for i := lo; i < hi; i++ {
		out = append(out, i)
	}
	return out
}

// lrDown is n-1, n-2, ..., 0.
func lrDown(n int) []int {
	out := lrRange(0, n)
	slices.Reverse(out)
	return out
}

// lrTouch fetches and releases page id of f while other handles may be
// held, and returns a copy of its bytes.
func lrTouch(t *testing.T, p *storage.Pool, f storage.FileID, id int) []byte {
	t.Helper()
	h, err := p.Fetch(f, storage.PageID(id))
	if err != nil {
		t.Fatalf("Fetch(page %d): %v", id, err)
	}
	b := slices.Clone(h.Data())
	h.Release()
	return b
}

// lrResidentCount counts the resident pages among pages 0..n-1 of f.
func lrResidentCount(p *storage.Pool, f storage.FileID, n int) int {
	c := 0
	for i := 0; i < n; i++ {
		if p.Resident(f, storage.PageID(i)) {
			c++
		}
	}
	return c
}

// lrResidentSet snapshots Resident for pages 0..n-1 of f.
func lrResidentSet(p *storage.Pool, f storage.FileID, n int) []bool {
	out := make([]bool, n)
	for i := range out {
		out[i] = p.Resident(f, storage.PageID(i))
	}
	return out
}

// lrPage is page k's distinct content for any k < 2^32: dkPage(k) with k
// itself in bytes 12..16.
func lrPage(k int) []byte {
	b := dkPage(k)
	binary.LittleEndian.PutUint32(b[12:16], uint32(k))
	return b
}

// lrDirty returns IsDirty of page id of f.
func lrDirty(t *testing.T, p *storage.Pool, f storage.FileID, id int) bool {
	t.Helper()
	d, err := p.IsDirty(f, storage.PageID(id))
	dkPinned0(t, p, "IsDirty")
	if err != nil {
		t.Fatalf("IsDirty(page %d): %v", id, err)
	}
	return d
}

// lrFetchHold fetches page id of f and keeps it pinned.
func lrFetchHold(t *testing.T, p *storage.Pool, f storage.FileID, id int) *storage.Handle {
	t.Helper()
	h, err := p.Fetch(f, storage.PageID(id))
	if err != nil {
		t.Fatalf("Fetch(page %d): %v", id, err)
	}
	return h
}

// lrWantPinnedErr checks that err is the all-frames-pinned *dberr.ExecError.
func lrWantPinnedErr(t *testing.T, what string, err error, frames int) {
	t.Helper()
	dkWantExec(t, what, err)
	dkWantText(t, what, err, fmt.Sprintf("all %d frames are pinned", frames))
}

// lrRawPage reads page id of file path straight from disk.
func lrRawPage(t *testing.T, path string, id int) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < (id+1)*storage.PageSize {
		t.Fatalf("%s is %d bytes, want at least %d", path, len(raw), (id+1)*storage.PageSize)
	}
	return raw[id*storage.PageSize : (id+1)*storage.PageSize]
}

// lrOpenHeap opens the heap in named durable file name of p.
func lrOpenHeap(t *testing.T, p *storage.Pool, name string) *storage.Heap {
	t.Helper()
	f := dkOpenNamed(t, p, name)
	h, err := storage.OpenHeap(p, f)
	dkPinned0(t, p, "OpenHeap")
	if err != nil {
		t.Fatalf("OpenHeap(%s): %v", name, err)
	}
	return h
}

// lrGet gets rid from h and checks it against want.
func lrGet(t *testing.T, p *storage.Pool, h *storage.Heap, what string, rid storage.RID, want []value.Value) {
	t.Helper()
	got, err := h.Get(dkCols, rid)
	dkPinned0(t, p, "Get")
	if err != nil {
		t.Fatalf("%s: Get(%v): %v", what, rid, err)
	}
	dkSameRow(t, fmt.Sprintf("%s: Get(%v)", what, rid), got, want)
}

// lrModel is the expected content of a heap: its live rows by RID.
type lrModel map[storage.RID][]value.Value

// lrSameScan checks that Scan returns exactly the model's rows, in ascending
// RID order, and that Get of each returns it too.
func lrSameScan(t *testing.T, p *storage.Pool, h *storage.Heap, what string, m lrModel) {
	t.Helper()
	rids, rows := dkScan(t, p, h)
	want := slices.SortedFunc(func(yield func(storage.RID) bool) {
		for r := range m {
			if !yield(r) {
				return
			}
		}
	}, func(a, b storage.RID) int {
		if a.Page != b.Page {
			return int(a.Page) - int(b.Page)
		}
		return int(a.Slot) - int(b.Slot)
	})
	if !slices.Equal(rids, want) {
		t.Fatalf("%s: Scan returned %d RIDs, want %d (first difference near %v)", what, len(rids), len(want), lrFirstDiff(rids, want))
	}
	for i, rid := range rids {
		dkSameRow(t, fmt.Sprintf("%s: Scan row at %v", what, rid), rows[i], m[rid])
		lrGet(t, p, h, what, rid, m[rid])
	}
}

func lrFirstDiff(a, b []storage.RID) string {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return fmt.Sprintf("index %d: got %v, want %v", i, a[i], b[i])
		}
	}
	return fmt.Sprintf("index %d", min(len(a), len(b)))
}

// --- LRU order and counters (acceptance 1) ------------------------------------

func TestLRUNewPoolStatsZero(t *testing.T) {
	p := lrOpen(t, t.TempDir(), 8)
	lrWantStats(t, p, "new pool", storage.PoolStats{})
	dkClose(t, p)
}

func TestLRUFetchOrderAndCounters(t *testing.T) {
	dir := t.TempDir()
	pages := dkDurableFile(t, dir, "t", 20)
	p := lrOpen(t, dir, 8)
	f := dkOpenNamed(t, p, "t")
	lrWantResident(t, p, f, "after OpenNamed", false, lrRange(0, 20)...)
	lrWantStats(t, p, "after OpenNamed", storage.PoolStats{})
	for k := 0; k < 8; k++ {
		dkSame(t, fmt.Sprintf("page %d", k), dkRead(t, p, f, storage.PageID(k)), dkStamped(pages[k]))
	}
	lrWantStats(t, p, "after fetching pages 0-7", storage.PoolStats{Misses: 8})
	lrWantResident(t, p, f, "after fetching pages 0-7", true, lrRange(0, 8)...)
	lrWantResident(t, p, f, "after fetching pages 0-7", false, lrRange(8, 20)...)

	dkSame(t, "page 0 again", dkRead(t, p, f, 0), dkStamped(pages[0]))
	lrWantStats(t, p, "after fetching page 0 again", storage.PoolStats{Hits: 1, Misses: 8})

	// Page 1 is now least recently used. It was released, so it is dirty
	// (D-26) and its eviction writes it.
	dkSame(t, "page 8", dkRead(t, p, f, 8), dkStamped(pages[8]))
	lrWantStats(t, p, "after fetching page 8", storage.PoolStats{Hits: 1, Misses: 9, Evictions: 1, Writes: 1})
	lrWantResident(t, p, f, "after fetching page 8", false, 1)
	lrWantResident(t, p, f, "after fetching page 8", true, 0, 2, 3, 4, 5, 6, 7, 8)
	lrWantResident(t, p, f, "after fetching page 8", false, lrRange(9, 20)...)

	dkSame(t, "page 9", dkRead(t, p, f, 9), dkStamped(pages[9]))
	lrWantStats(t, p, "after fetching page 9", storage.PoolStats{Hits: 1, Misses: 10, Evictions: 2, Writes: 2})
	lrWantResident(t, p, f, "after fetching page 9", false, 1, 2)
	lrWantResident(t, p, f, "after fetching page 9", true, 0, 3, 4, 5, 6, 7, 8, 9)

	// An evicted page reads back as it was: a miss that evicts page 3.
	dkSame(t, "page 1 after eviction", dkRead(t, p, f, 1), dkStamped(pages[1]))
	lrWantStats(t, p, "after fetching page 1 again", storage.PoolStats{Hits: 1, Misses: 11, Evictions: 3, Writes: 3})
	lrWantResident(t, p, f, "after fetching page 1 again", false, 2, 3)
	lrWantResident(t, p, f, "after fetching page 1 again", true, 0, 1, 4, 5, 6, 7, 8, 9)
	dkClose(t, p)
}

func TestLRUReleaseKeepsRecency(t *testing.T) {
	dir := t.TempDir()
	dkDurableFile(t, dir, "t", 20)
	p := lrOpen(t, dir, 8)
	f := dkOpenNamed(t, p, "t")
	h0 := lrFetchHold(t, p, f, 0)
	for k := 1; k < 8; k++ {
		lrTouch(t, p, f, k)
	}
	// Releasing page 0 last doesn't make it most recently used.
	h0.Release()
	dkPinned0(t, p, "Release")
	dkRead(t, p, f, 8)
	lrWantResident(t, p, f, "after fetching page 8", false, 0)
	lrWantResident(t, p, f, "after fetching page 8", true, lrRange(1, 9)...)
	lrWantStats(t, p, "after fetching page 8", storage.PoolStats{Misses: 9, Evictions: 1, Writes: 1})
	dkClose(t, p)
}

func TestLRUSkipsPinnedPages(t *testing.T) {
	dir := t.TempDir()
	pages := dkDurableFile(t, dir, "t", 20)
	p := lrOpen(t, dir, 8)
	f := dkOpenNamed(t, p, "t")
	h0 := lrFetchHold(t, p, f, 0)
	for k := 1; k < 8; k++ {
		lrTouch(t, p, f, k)
	}
	// Page 0 is least recently used but pinned: page 1 goes.
	lrTouch(t, p, f, 8)
	lrWantResident(t, p, f, "after fetching page 8", true, 0, 2, 8)
	lrWantResident(t, p, f, "after fetching page 8", false, 1)
	lrTouch(t, p, f, 9)
	lrWantResident(t, p, f, "after fetching page 9", true, 0, 3, 9)
	lrWantResident(t, p, f, "after fetching page 9", false, 2)
	if !bytes.Equal(h0.Data(), dkStamped(pages[0])) {
		t.Fatalf("pinned page 0 changed while pinned")
	}
	h0.Release()
	dkPinned0(t, p, "Release")
	// Now unpinned, page 0 is the least recently used page.
	dkRead(t, p, f, 10)
	lrWantResident(t, p, f, "after fetching page 10", false, 0, 1, 2)
	lrWantResident(t, p, f, "after fetching page 10", true, lrRange(3, 11)...)
	lrWantStats(t, p, "after fetching page 10", storage.PoolStats{Misses: 11, Evictions: 3, Writes: 3})
	dkClose(t, p)
}

// --- Allocate (acceptance 2) --------------------------------------------------

func TestLRUAllocateEvictsFirstPage(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	f := dkCreate(t, p, "a", storage.Durable)
	for k := 0; k < 8; k++ {
		dkAllocWrite(t, p, f, lrPage(k))
	}
	lrWantStats(t, p, "after 8 Allocates", storage.PoolStats{})
	lrWantResident(t, p, f, "after 8 Allocates", true, lrRange(0, 8)...)
	if got := dkSize(t, filepath.Join(dir, "a")); got != 0 {
		t.Fatalf("file is %d bytes before any eviction, want 0", got)
	}

	h, err := p.Allocate(f)
	if err != nil {
		t.Fatalf("9th Allocate: %v", err)
	}
	if h.ID() != 8 {
		t.Fatalf("9th Allocate: page %d, want 8", h.ID())
	}
	lrWantStats(t, p, "after the 9th Allocate", storage.PoolStats{Evictions: 1, Writes: 1})
	lrWantResident(t, p, f, "after the 9th Allocate", false, 0)
	lrWantResident(t, p, f, "after the 9th Allocate", true, lrRange(1, 9)...)
	copy(h.Data(), lrPage(8))
	h.Release()
	dkPinned0(t, p, "Release")

	// The evicted page is on disk, stamped with version 1 and its CRC.
	dkSame(t, "page 0 on disk after eviction", lrRawPage(t, filepath.Join(dir, "a"), 0), dkStamped(lrPage(0)))
	if lrDirty(t, p, f, 0) {
		t.Fatalf("IsDirty of evicted page 0 = true, want false")
	}

	dkSame(t, "page 0 fetched back", dkRead(t, p, f, 0), dkStamped(lrPage(0)))
	lrWantStats(t, p, "after fetching page 0", storage.PoolStats{Misses: 1, Evictions: 2, Writes: 2})
	lrWantResident(t, p, f, "after fetching page 0", false, 1)
	lrWantResident(t, p, f, "after fetching page 0", true, 0, 2, 3, 4, 5, 6, 7, 8)
	dkClose(t, p)
}

func TestLRUAllocatedPageIsMostRecent(t *testing.T) {
	p := lrOpen(t, t.TempDir(), 8)
	f := dkCreate(t, p, "a", storage.Durable)
	for k := 0; k < 8; k++ {
		dkAllocWrite(t, p, f, lrPage(k))
	}
	dkRead(t, p, f, 0)
	lrWantStats(t, p, "after fetching page 0", storage.PoolStats{Hits: 1})
	dkAllocWrite(t, p, f, lrPage(8)) // evicts page 1
	dkAllocWrite(t, p, f, lrPage(9)) // evicts page 2, not page 8
	lrWantResident(t, p, f, "after 10 Allocates", false, 1, 2)
	lrWantResident(t, p, f, "after 10 Allocates", true, 0, 3, 4, 5, 6, 7, 8, 9)
	lrWantStats(t, p, "after 10 Allocates", storage.PoolStats{Hits: 1, Evictions: 2, Writes: 2})
	dkClose(t, p)
}

// --- 1000 pages through 8 frames (acceptance 3) ------------------------------

func TestLRUThousandPagesDurable(t *testing.T) {
	const n = 1000
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	f := dkCreate(t, p, "big", storage.Durable)
	// The content is stamped already, so it reads back the same whether or
	// not the pool has stamped it.
	want := make([][]byte, n)
	for k := 0; k < n; k++ {
		want[k] = dkStamped(lrPage(k))
		if id := dkAllocWrite(t, p, f, want[k]); int(id) != k {
			t.Fatalf("Allocate %d: page %d", k, id)
		}
		if c := lrResidentCount(p, f, k+1); c > 8 {
			t.Fatalf("after Allocate %d: %d pages resident, want at most 8", k, c)
		}
	}
	for pass, order := range [][]int{lrRange(0, n), lrDown(n)} {
		for i, k := range order {
			dkSame(t, fmt.Sprintf("pass %d: page %d", pass, k), dkRead(t, p, f, storage.PageID(k)), want[k])
			if i%5 == 0 {
				if c := lrResidentCount(p, f, n); c > 8 {
					t.Fatalf("pass %d after page %d: %d pages resident, want at most 8", pass, k, c)
				}
			}
		}
	}
	if s := p.Stats(); s.Evictions == 0 || s.Writes == 0 {
		t.Fatalf("Stats() = %+v: want evictions and writes", s)
	}
	dkFlush(t, p, f)
	dkClose(t, p)

	p = lrOpen(t, dir, 8)
	f = dkOpenNamed(t, p, "big")
	if got := dkNumPages(t, p, f); got != n {
		t.Fatalf("reopened: NumPages = %d, want %d", got, n)
	}
	for k := 0; k < n; k++ {
		dkSame(t, fmt.Sprintf("reopened: page %d", k), dkRead(t, p, f, storage.PageID(k)), want[k])
	}
	if c := lrResidentCount(p, f, n); c > 8 {
		t.Fatalf("reopened: %d pages resident, want at most 8", c)
	}
	dkClose(t, p)
}

func TestLRUThousandPagesScratch(t *testing.T) {
	const n = 1000
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	f := dkCreate(t, p, "big.idx", storage.Scratch)
	// Scratch pages have no header: every byte reads back as written.
	for k := 0; k < n; k++ {
		if id := dkAllocWrite(t, p, f, lrPage(k)); int(id) != k {
			t.Fatalf("Allocate %d: page %d", k, id)
		}
		if c := lrResidentCount(p, f, k+1); c > 8 {
			t.Fatalf("after Allocate %d: %d pages resident, want at most 8", k, c)
		}
	}
	for pass, order := range [][]int{lrRange(0, n), lrDown(n)} {
		for i, k := range order {
			dkSame(t, fmt.Sprintf("pass %d: page %d", pass, k), dkRead(t, p, f, storage.PageID(k)), lrPage(k))
			if i%5 == 0 {
				if c := lrResidentCount(p, f, n); c > 8 {
					t.Fatalf("pass %d after page %d: %d pages resident, want at most 8", pass, k, c)
				}
			}
		}
	}
	if s := p.Stats(); s.Evictions == 0 || s.Writes == 0 {
		t.Fatalf("Stats() = %+v: want evictions and writes", s)
	}
	dkClose(t, p)
}

func TestLRUScratchEvictionWritesFile(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	f := dkCreate(t, p, "s.idx", storage.Scratch)
	for k := 0; k < 9; k++ {
		dkAllocWrite(t, p, f, lrPage(k))
	}
	lrWantStats(t, p, "after 9 Allocates", storage.PoolStats{Evictions: 1, Writes: 1})
	lrWantResident(t, p, f, "after 9 Allocates", false, 0)
	if got := dkSize(t, filepath.Join(dir, "s.idx")); got < storage.PageSize {
		t.Fatalf("scratch file is %d bytes after a dirty page was evicted, want at least %d", got, storage.PageSize)
	}
	dkSame(t, "scratch page 0 after eviction", dkRead(t, p, f, 0), lrPage(0))
	lrWantStats(t, p, "after fetching page 0", storage.PoolStats{Misses: 1, Evictions: 2, Writes: 2})
	dkClose(t, p)
}

// --- clean pages (acceptance 4) and internal reads -----------------------------

// lrBuildHeap fills a new durable heap name in dir with rows (two of them 1
// MiB), flushes and closes it, and returns the rows by RID.
func lrBuildHeap(t *testing.T, dir, name string, rows int, big ...int) lrModel {
	t.Helper()
	p := lrOpen(t, dir, 64)
	f := dkCreate(t, p, name, storage.Durable)
	h, err := storage.OpenHeap(p, f)
	if err != nil {
		t.Fatal(err)
	}
	m := lrModel{}
	for i := 0; i < rows; i++ {
		row := dkRow(i, 60+i%90)
		if slices.Contains(big, i) {
			row = dkRow(i, 1<<20)
		}
		rid, err := h.Insert(dkCols, row)
		if err != nil {
			t.Fatalf("Insert %d: %v", i, err)
		}
		m[rid] = row
	}
	dkFlush(t, p, f)
	dkClose(t, p)
	return m
}

func TestLRUGetOfCleanPagesWritesNothing(t *testing.T) {
	dir := t.TempDir()
	m := lrBuildHeap(t, dir, "t.heap", 3000, 700, 2100)
	p := lrOpen(t, dir, 8)
	h := lrOpenHeap(t, p, "t.heap")
	f := h.File()
	n := dkNumPages(t, p, f)
	if n < 500 {
		t.Fatalf("test bug: heap has only %d pages", n)
	}
	dkFlush(t, p, f)
	before := p.Stats()
	rids := slices.Collect(func(yield func(storage.RID) bool) {
		for r := range m {
			if !yield(r) {
				return
			}
		}
	})
	slices.SortFunc(rids, func(a, b storage.RID) int {
		if a.Page != b.Page {
			return int(a.Page) - int(b.Page)
		}
		return int(a.Slot) - int(b.Slot)
	})
	for _, rid := range rids {
		lrGet(t, p, h, "ascending", rid, m[rid])
	}
	for _, i := range lrDown(len(rids)) {
		lrGet(t, p, h, "descending", rids[i], m[rids[i]])
	}
	after := p.Stats()
	if after.Writes != before.Writes {
		t.Fatalf("Writes went from %d to %d while only Get read a flushed heap", before.Writes, after.Writes)
	}
	if after.Evictions <= before.Evictions || after.Misses <= before.Misses {
		t.Fatalf("Stats went from %+v to %+v: want evictions and misses", before, after)
	}
	if c := lrResidentCount(p, f, n); c > 8 {
		t.Fatalf("%d pages resident, want at most 8", c)
	}
	for i := 0; i < n; i++ {
		if lrDirty(t, p, f, i) {
			t.Fatalf("page %d dirty after reads through Get only", i)
		}
	}
	dkClose(t, p)
}

// lrRIDOnPage returns a row of m whose home is page pg.
func lrRIDOnPage(t *testing.T, m lrModel, pg int) storage.RID {
	t.Helper()
	for r := range m {
		if int(r.Page) == pg {
			return r
		}
	}
	t.Fatalf("test bug: no row on page %d", pg)
	return storage.RID{}
}

func TestLRUGetCountsAndRecency(t *testing.T) {
	dir := t.TempDir()
	m := lrBuildHeap(t, dir, "t.heap", 800)
	p := lrOpen(t, dir, 8)
	h := lrOpenHeap(t, p, "t.heap")
	f := h.File()
	if n := dkNumPages(t, p, f); n < 20 {
		t.Fatalf("test bug: heap has only %d pages", n)
	}
	// Reading a row of each of pages 0-7 leaves exactly those pages in the
	// 8 frames, least recently used first.
	for pg := 0; pg < 8; pg++ {
		rid := lrRIDOnPage(t, m, pg)
		lrGet(t, p, h, "warm up", rid, m[rid])
	}
	lrWantResident(t, p, f, "after reading pages 0-7", true, lrRange(0, 8)...)

	before := p.Stats()
	rid := lrRIDOnPage(t, m, 0)
	lrGet(t, p, h, "page 0 again", rid, m[rid])
	s := p.Stats()
	if s.Hits <= before.Hits || s.Misses != before.Misses || s.Evictions != before.Evictions {
		t.Fatalf("Get of a resident page: Stats went from %+v to %+v, want a hit only", before, s)
	}
	rid = lrRIDOnPage(t, m, 8)
	lrGet(t, p, h, "page 8", rid, m[rid])
	s2 := p.Stats()
	if s2.Misses != s.Misses+1 || s2.Evictions != s.Evictions+1 {
		t.Fatalf("Get of a non-resident page: Stats went from %+v to %+v, want one miss and one eviction", s, s2)
	}
	lrWantResident(t, p, f, "after reading page 8", false, 1)
	lrWantResident(t, p, f, "after reading page 8", true, 0, 2, 3, 4, 5, 6, 7, 8)
	rid = lrRIDOnPage(t, m, 9)
	lrGet(t, p, h, "page 9", rid, m[rid])
	lrWantResident(t, p, f, "after reading page 9", false, 1, 2)
	lrWantResident(t, p, f, "after reading page 9", true, 0, 3, 4, 5, 6, 7, 8, 9)
	dkClose(t, p)
}

// --- all frames pinned (acceptance 5) -----------------------------------------

func TestLRUAllFramesPinned(t *testing.T) {
	dir := t.TempDir()
	pages := dkDurableFile(t, dir, "t", 20)
	p := lrOpen(t, dir, 8)
	f := dkOpenNamed(t, p, "t")
	g := dkCreate(t, p, "g", storage.Durable)
	hp, err := storage.OpenHeap(p, dkCreate(t, p, "h.heap", storage.Durable))
	if err != nil {
		t.Fatal(err)
	}
	row := dkRow(1, 50)
	rid, err := hp.Insert(dkCols, row)
	if err != nil {
		t.Fatal(err)
	}
	dkFlush(t, p, hp.File())

	var held []*storage.Handle
	for k := 0; k < 7; k++ {
		held = append(held, lrFetchHold(t, p, f, k))
	}
	// Seven pinned frames leave one: a miss still works.
	held = append(held, lrFetchHold(t, p, f, 7))
	if n := p.Pinned(); n != 8 {
		t.Fatalf("Pinned() = %d, want 8", n)
	}
	lrWantResident(t, p, hp.File(), "heap page after 8 pins", false, 0)

	stats := p.Stats()
	resF := lrResidentSet(p, f, 20)
	resH := lrResidentSet(p, hp.File(), 1)
	check := func(what string) {
		t.Helper()
		if n := p.Pinned(); n != 8 {
			t.Fatalf("%s: Pinned() = %d, want 8", what, n)
		}
		if got := p.Stats(); got != stats {
			t.Fatalf("%s: Stats() = %+v, want unchanged %+v", what, got, stats)
		}
		if got := lrResidentSet(p, f, 20); !slices.Equal(got, resF) {
			t.Fatalf("%s: Resident changed: %v, was %v", what, got, resF)
		}
		if got := lrResidentSet(p, hp.File(), 1); !slices.Equal(got, resH) {
			t.Fatalf("%s: heap Resident changed", what)
		}
		if n := dkNumPagesHeld(t, p, f); n != 20 {
			t.Fatalf("%s: NumPages = %d, want 20", what, n)
		}
		if n := dkNumPagesHeld(t, p, g); n != 0 {
			t.Fatalf("%s: NumPages(g) = %d, want 0", what, n)
		}
	}

	h, err := p.Fetch(f, 8)
	if err == nil {
		h.Release()
	}
	lrWantPinnedErr(t, "Fetch of a non-resident page", err, 8)
	check("failed Fetch")

	h, err = p.Allocate(f)
	if err == nil {
		h.Release()
	}
	lrWantPinnedErr(t, "Allocate", err, 8)
	check("failed Allocate")

	h, err = p.Allocate(g)
	if err == nil {
		h.Release()
	}
	lrWantPinnedErr(t, "Allocate in another file", err, 8)
	check("failed Allocate in another file")

	_, err = hp.Get(dkCols, rid)
	lrWantPinnedErr(t, "Heap.Get of a non-resident page", err, 8)
	check("failed Heap.Get")

	// A resident page can still be fetched: a hit.
	h3 := lrFetchHold(t, p, f, 3)
	if !bytes.Equal(h3.Data(), dkStamped(pages[3])) {
		t.Fatalf("page 3 fetched while all frames pinned differs")
	}
	stats.Hits++
	h3.Release()
	check("Fetch of a resident page")

	// Releasing page 5 frees its frame: the failed Fetch now evicts it.
	held[5].Release()
	dkSame(t, "page 8", lrTouch(t, p, f, 8), dkStamped(pages[8]))
	lrWantResident(t, p, f, "after releasing page 5", false, 5)
	lrWantResident(t, p, f, "after releasing page 5", true, 0, 1, 2, 3, 4, 6, 7, 8)
	if got := p.Stats(); got.Evictions != stats.Evictions+1 || got.Misses != stats.Misses+1 {
		t.Fatalf("after the retried Fetch: Stats() = %+v, want one more miss and eviction than %+v", got, stats)
	}
	for i, hd := range held {
		if i != 5 {
			hd.Release()
		}
	}
	dkPinned0(t, p, "releasing every handle")
	lrGet(t, p, hp, "heap row after unpinning", rid, row)
	dkClose(t, p)
}

// dkNumPagesHeld is NumPages without the Pinned == 0 check, for use while
// handles are held.
func dkNumPagesHeld(t *testing.T, p *storage.Pool, f storage.FileID) int {
	t.Helper()
	n, err := p.NumPages(f)
	if err != nil {
		t.Fatalf("NumPages(%d): %v", f, err)
	}
	return n
}

func TestLRUAllFramesPinnedByAllocate(t *testing.T) {
	p := lrOpen(t, t.TempDir(), 16)
	f := dkCreate(t, p, "a", storage.Durable)
	var held []*storage.Handle
	for k := 0; k < 16; k++ {
		h, err := p.Allocate(f)
		if err != nil {
			t.Fatalf("Allocate %d of 16: %v", k, err)
		}
		held = append(held, h)
	}
	h, err := p.Allocate(f)
	if err == nil {
		h.Release()
	}
	lrWantPinnedErr(t, "17th Allocate", err, 16)
	if n := dkNumPagesHeld(t, p, f); n != 16 {
		t.Fatalf("NumPages after the failed Allocate = %d, want 16", n)
	}
	lrWantStats(t, p, "after the failed Allocate", storage.PoolStats{})
	// A CreateFile file needs no frame.
	m := p.CreateFile()
	hm, err := p.Allocate(m)
	if err != nil {
		t.Fatalf("Allocate in a CreateFile file while all frames are pinned: %v", err)
	}
	hm.Release()
	for _, hd := range held {
		hd.Release()
	}
	dkPinned0(t, p, "releasing every handle")
	dkAllocWrite(t, p, f, lrPage(16))
	lrWantStats(t, p, "after the retried Allocate", storage.PoolStats{Evictions: 1, Writes: 1})
	dkClose(t, p)
}

// --- corruption after eviction (acceptance 6) ---------------------------------

func TestLRUCorruptionDetectedAfterEviction(t *testing.T) {
	dir := t.TempDir()
	pages := dkDurableFile(t, dir, "c.heap", 20)
	p := lrOpen(t, dir, 8)
	f := dkOpenNamed(t, p, "c.heap")
	for _, k := range []int{0, 1, 2, 3, 4, 5, 6, 7, 8} {
		dkRead(t, p, f, storage.PageID(k))
	}
	lrWantResident(t, p, f, "after 9 Fetches", false, 0)
	// Page 0 is on disk again; change one byte of it behind the pool's back.
	fh, err := os.OpenFile(filepath.Join(dir, "c.heap"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	b := []byte{0}
	if _, err := fh.ReadAt(b, 100); err != nil {
		t.Fatal(err)
	}
	b[0] ^= 0xFF
	if _, err := fh.WriteAt(b, 100); err != nil {
		t.Fatal(err)
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
	err = dkFetchFails(t, p, f, 0, "Fetch of a page changed on disk")
	dkWantText(t, "Fetch of a page changed on disk", err, "c.heap", "0", "checksum mismatch")
	dkSame(t, "page 9", dkRead(t, p, f, 9), dkStamped(pages[9]))
	dkSame(t, "page 4", dkRead(t, p, f, 4), dkStamped(pages[4]))
	dkClose(t, p)
}

func TestLRUCorruptionOfEvictedWrittenPage(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	f := dkCreate(t, p, "w.heap", storage.Durable)
	for k := 0; k < 10; k++ {
		dkAllocWrite(t, p, f, lrPage(k))
	}
	// Pages 0 and 1 were evicted, written by the pool; corrupt page 1's CRC.
	path := filepath.Join(dir, "w.heap")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[storage.PageSize+7] ^= 0x01
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	err = dkFetchFails(t, p, f, 1, "Fetch of an evicted page with a bad CRC")
	dkWantText(t, "Fetch of an evicted page with a bad CRC", err, "w.heap", "1", "checksum mismatch")
	dkSame(t, "page 0", dkRead(t, p, f, 0), dkStamped(lrPage(0)))
	dkClose(t, p)
}

// --- random heap against a model (acceptance 7) -------------------------------

func TestLRURandomHeapAgainstModel(t *testing.T) {
	const (
		ops    = 3000
		mib    = 1 << 20
		frames = 8
	)
	rng := rand.New(rand.NewSource(57))
	dir := t.TempDir()
	p := lrOpen(t, dir, frames)
	f := dkCreate(t, p, "r.heap", storage.Durable)
	h, err := storage.OpenHeap(p, f)
	if err != nil {
		t.Fatal(err)
	}
	m := lrModel{}
	var live []storage.RID // live RIDs, in no particular order
	bigLive := 0
	isBig := func(row []value.Value) bool { return len(row[1].S) == mib }
	pickRow := func(id int, allowBig bool) []value.Value {
		switch r := rng.Intn(100); {
		case allowBig && r < 2:
			return dkRow(id, mib)
		case r < 10:
			return []value.Value{value.Int(int64(id)), value.Null()}
		case r < 25:
			return dkRow(id, 300+rng.Intn(400))
		default:
			return dkRow(id, 1+rng.Intn(120))
		}
	}
	var sawToBig, sawFromBig, sawBigInsert, sawBigDelete bool
	for i := 0; i < ops; i++ {
		op := rng.Intn(100)
		// Fixed points make sure every kind of 1 MiB change happens.
		switch i {
		case 50, 1200:
			op = -1 // insert a 1 MiB row
		case 51, 1201:
			op = -2 // update a 1 MiB row to a short one
		case 400, 2000:
			op = -3 // update a short row to 1 MiB
		}
		var touched storage.RID
		var what string
		switch {
		case op == -1 || len(live) == 0 || (op >= 0 && op < 45):
			row := pickRow(i, bigLive < 3)
			if op == -1 {
				row = dkRow(i, mib)
			}
			rid, err := h.Insert(dkCols, row)
			dkPinned0(t, p, "Insert")
			if err != nil {
				t.Fatalf("op %d: Insert: %v", i, err)
			}
			if _, dup := m[rid]; dup {
				t.Fatalf("op %d: Insert returned live RID %v", i, rid)
			}
			if isBig(row) {
				bigLive++
				sawBigInsert = true
			}
			m[rid] = row
			live = append(live, rid)
			touched, what = rid, "insert"
		case op == -2 || op == -3 || op < 80:
			j := rng.Intn(len(live))
			if op == -2 || op == -3 {
				for k, r := range live {
					if isBig(m[r]) == (op == -2) {
						j = k
						break
					}
				}
			}
			rid := live[j]
			old := m[rid]
			row := pickRow(i, bigLive < 3)
			switch {
			case op == -2:
				row = dkRow(i, 40)
			case op == -3:
				row = dkRow(i, mib)
			case isBig(old) && rng.Intn(2) == 0:
				row = dkRow(i, 1+rng.Intn(200))
			}
			if err := h.Update(dkCols, rid, row); err != nil {
				dkPinned0(t, p, "failed Update")
				t.Fatalf("op %d: Update(%v): %v", i, rid, err)
			}
			dkPinned0(t, p, "Update")
			if isBig(old) && !isBig(row) {
				sawFromBig = true
			}
			if !isBig(old) && isBig(row) {
				sawToBig = true
			}
			if isBig(old) {
				bigLive--
			}
			if isBig(row) {
				bigLive++
			}
			m[rid] = row
			touched, what = rid, "update"
		default:
			j := rng.Intn(len(live))
			rid := live[j]
			if err := h.Delete(rid); err != nil {
				dkPinned0(t, p, "failed Delete")
				t.Fatalf("op %d: Delete(%v): %v", i, rid, err)
			}
			dkPinned0(t, p, "Delete")
			if isBig(m[rid]) {
				bigLive--
				sawBigDelete = true
			}
			delete(m, rid)
			live[j] = live[len(live)-1]
			live = live[:len(live)-1]
			what = "delete"
		}
		label := fmt.Sprintf("op %d (%s)", i, what)
		if what != "delete" {
			lrGet(t, p, h, label, touched, m[touched])
		}
		if len(live) > 0 {
			r := live[rng.Intn(len(live))]
			lrGet(t, p, h, label+": random row", r, m[r])
		}
		n := dkNumPages(t, p, f)
		if c := lrResidentCount(p, f, n); c > frames {
			t.Fatalf("%s: %d pages resident, want at most %d", label, c, frames)
		}
		if i%250 == 249 {
			lrSameScan(t, p, h, label, m)
		}
	}
	if !sawToBig || !sawFromBig || !sawBigInsert {
		t.Fatalf("test bug: 1 MiB changes not exercised (to %v, from %v, insert %v, delete %v)", sawToBig, sawFromBig, sawBigInsert, sawBigDelete)
	}
	lrSameScan(t, p, h, "after every op", m)
	if s := p.Stats(); s.Evictions == 0 {
		t.Fatalf("Stats() = %+v: want evictions", s)
	}
	dkFlush(t, p, f)
	dkClose(t, p)

	p = lrOpen(t, dir, frames)
	h = lrOpenHeap(t, p, "r.heap")
	lrSameScan(t, p, h, "after reopen", m)
	dkClose(t, p)
}

// --- FlushFile (acceptance 8) ------------------------------------------------

func TestLRUFlushWritesDirtyResidentPages(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	b := dkCreate(t, p, "b", storage.Durable)
	dkAllocWrite(t, p, b, lrPage(100))
	dkFlush(t, p, b)
	lrWantStats(t, p, "after flushing b", storage.PoolStats{Writes: 1})

	a := dkCreate(t, p, "a", storage.Durable)
	for k := 0; k < 20; k++ {
		dkAllocWrite(t, p, a, lrPage(k))
	}
	// b's clean page went first (no write), then a's pages 0-11 (dirty).
	lrWantStats(t, p, "after 20 Allocates", storage.PoolStats{Evictions: 13, Writes: 13})
	lrWantResident(t, p, a, "after 20 Allocates", false, lrRange(0, 12)...)
	lrWantResident(t, p, a, "after 20 Allocates", true, lrRange(12, 20)...)
	lrWantResident(t, p, b, "after 20 Allocates", false, 0)
	for k := 0; k < 12; k++ {
		if lrDirty(t, p, a, k) {
			t.Fatalf("IsDirty of evicted page %d = true, want false", k)
		}
	}
	for k := 12; k < 20; k++ {
		if !lrDirty(t, p, a, k) {
			t.Fatalf("IsDirty of resident unflushed page %d = false, want true", k)
		}
	}

	dkFlush(t, p, a)
	lrWantStats(t, p, "after flushing a", storage.PoolStats{Evictions: 13, Writes: 21})
	for k := 0; k < 20; k++ {
		if lrDirty(t, p, a, k) {
			t.Fatalf("after FlushFile: page %d dirty", k)
		}
	}

	// Three misses evict a's clean pages 12-14 (no writes) and leave a's
	// pages 0 and 1 and b's page 0 dirty.
	dkRead(t, p, a, 0)
	dkRead(t, p, a, 1)
	dkRead(t, p, b, 0)
	lrWantStats(t, p, "after three misses", storage.PoolStats{Misses: 3, Evictions: 16, Writes: 21})
	lrWantResident(t, p, a, "after three misses", false, 12, 13, 14)

	dkFlush(t, p, a)
	lrWantStats(t, p, "after flushing a again", storage.PoolStats{Misses: 3, Evictions: 16, Writes: 23})
	for k := 0; k < 20; k++ {
		if lrDirty(t, p, a, k) {
			t.Fatalf("after second FlushFile: page %d dirty", k)
		}
	}
	if !lrDirty(t, p, b, 0) {
		t.Fatalf("FlushFile(a) cleaned b's page")
	}
	dkFlush(t, p, a)
	lrWantStats(t, p, "after flushing a with nothing dirty", storage.PoolStats{Misses: 3, Evictions: 16, Writes: 23})
	dkFlush(t, p, b)
	lrWantStats(t, p, "after flushing b again", storage.PoolStats{Misses: 3, Evictions: 16, Writes: 24})
	dkClose(t, p)

	p = lrOpen(t, dir, 8)
	a = dkOpenNamed(t, p, "a")
	b = dkOpenNamed(t, p, "b")
	for k := 0; k < 20; k++ {
		dkSame(t, fmt.Sprintf("reopened a page %d", k), dkRead(t, p, a, storage.PageID(k)), dkStamped(lrPage(k)))
	}
	dkSame(t, "reopened b page 0", dkRead(t, p, b, 0), dkStamped(lrPage(100)))
	dkClose(t, p)
}

// --- CreateFile heaps (acceptance 9) -------------------------------------------

func TestLRUCreateFileHeapStaysResident(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	mh, err := storage.NewHeap(p)
	if err != nil {
		t.Fatal(err)
	}
	d := dkCreate(t, p, "d.heap", storage.Durable)
	dh, err := storage.OpenHeap(p, d)
	if err != nil {
		t.Fatal(err)
	}
	mm, dm := lrModel{}, lrModel{}
	mf := mh.File()
	for i := 0; ; i++ {
		n := dkNumPages(t, p, mf)
		if n >= 100 {
			break
		}
		row := dkRow(i, 100+i%200)
		rid, err := mh.Insert(dkCols, row)
		if err != nil {
			t.Fatalf("memory heap Insert %d: %v", i, err)
		}
		mm[rid] = row
		for j := 0; j < 2; j++ {
			drow := dkRow(100000+2*i+j, 100+(i+j)%250)
			drid, err := dh.Insert(dkCols, drow)
			if err != nil {
				t.Fatalf("durable heap Insert %d: %v", i, err)
			}
			dm[drid] = drow
		}
		lrWantResident(t, p, mf, fmt.Sprintf("after insert %d", i), true, lrRange(0, dkNumPages(t, p, mf))...)
	}
	mn, dn := dkNumPages(t, p, mf), dkNumPages(t, p, d)
	if dn < 30 {
		t.Fatalf("test bug: durable heap has only %d pages", dn)
	}
	if c := lrResidentCount(p, d, dn); c != 8 {
		t.Fatalf("durable heap has %d resident pages, want 8: the memory heap takes no frame", c)
	}
	if s := p.Stats(); s.Evictions == 0 {
		t.Fatalf("Stats() = %+v: want evictions", s)
	}
	lrSameScan(t, p, mh, "memory heap", mm)
	lrSameScan(t, p, dh, "durable heap", dm)
	lrWantResident(t, p, mf, "after scans", true, lrRange(0, mn)...)

	// With every frame pinned by durable pages, the memory heap still works.
	var held []*storage.Handle
	for k := 0; k < 8; k++ {
		held = append(held, lrFetchHold(t, p, d, k))
	}
	row := dkRow(999999, 3000)
	rid, err := mh.Insert(dkCols, row)
	if err != nil {
		t.Fatalf("memory heap Insert with every frame pinned: %v", err)
	}
	mm[rid] = row
	for r, want := range mm {
		got, err := mh.Get(dkCols, r)
		if err != nil {
			t.Fatalf("memory heap Get(%v) with every frame pinned: %v", r, err)
		}
		dkSameRow(t, fmt.Sprintf("memory heap Get(%v) with every frame pinned", r), got, want)
	}
	for _, hd := range held {
		hd.Release()
	}
	dkPinned0(t, p, "releasing every handle")
	lrSameScan(t, p, mh, "memory heap at the end", mm)
	lrWantResident(t, p, mf, "at the end", true, lrRange(0, dkNumPages(t, p, mf))...)
	dkClose(t, p)
}

func TestLRUMemPoolResident(t *testing.T) {
	p := storage.NewMemPool()
	f := p.CreateFile()
	for k := 0; k < 20; k++ {
		dkAllocWrite(t, p, f, lrPage(k))
	}
	g, err := p.CreateNamed("g", storage.Durable)
	if err != nil {
		t.Fatal(err)
	}
	for k := 0; k < 20; k++ {
		dkAllocWrite(t, p, g, lrPage(k))
	}
	lrWantResident(t, p, f, "memory pool CreateFile", true, lrRange(0, 20)...)
	lrWantResident(t, p, g, "memory pool CreateNamed", true, lrRange(0, 20)...)
}

func TestLRUDiskPoolCreateFilePagesResident(t *testing.T) {
	p := lrOpen(t, t.TempDir(), 8)
	f := p.CreateFile()
	for k := 0; k < 30; k++ {
		dkAllocWrite(t, p, f, lrPage(k))
	}
	lrWantResident(t, p, f, "CreateFile on a disk pool", true, lrRange(0, 30)...)
	lrWantStats(t, p, "CreateFile pages only", storage.PoolStats{})
	for k := 0; k < 30; k++ {
		dkSame(t, fmt.Sprintf("page %d", k), dkRead(t, p, f, storage.PageID(k)), lrPage(k))
	}
	dkClose(t, p)
}

func TestLRUDropFileFreesFrames(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	a := dkCreate(t, p, "a", storage.Durable)
	for k := 0; k < 8; k++ {
		dkAllocWrite(t, p, a, lrPage(k))
	}
	if err := p.DropFile(a); err != nil {
		t.Fatalf("DropFile: %v", err)
	}
	dkPinned0(t, p, "DropFile")
	b := dkCreate(t, p, "b", storage.Durable)
	for k := 0; k < 12; k++ {
		dkAllocWrite(t, p, b, lrPage(50+k))
	}
	for k := 0; k < 12; k++ {
		dkSame(t, fmt.Sprintf("b page %d", k), dkRead(t, p, b, storage.PageID(k)), dkStamped(lrPage(50+k)))
	}
	if dkExists(filepath.Join(dir, "a")) {
		t.Fatalf("dropped file a is back on disk")
	}
	dkClose(t, p)
}

// --- Pinned and concurrency (acceptance 10) ------------------------------------

func TestLRUConcurrentGetAndScan(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 64)
	f := dkCreate(t, p, "c.heap", storage.Durable)
	h, err := storage.OpenHeap(p, f)
	if err != nil {
		t.Fatal(err)
	}
	m := lrModel{}
	for i := 0; dkNumPages(t, p, f) < 500; i++ {
		row := dkRow(i, 300+i%200)
		if i%13 == 0 {
			row[1] = value.Null()
		}
		rid, err := h.Insert(dkCols, row)
		if err != nil {
			t.Fatal(err)
		}
		m[rid] = row
	}
	dkFlush(t, p, f)
	dkClose(t, p)

	p = lrOpen(t, dir, 16)
	h = lrOpenHeap(t, p, "c.heap")
	f = h.File()
	if n := dkNumPages(t, p, f); n != 500 {
		t.Fatalf("test bug: %d pages", n)
	}
	rids, _ := dkScan(t, p, h)
	if len(rids) != len(m) {
		t.Fatalf("Scan: %d rows, want %d", len(rids), len(m))
	}
	var wg sync.WaitGroup
	errs := make(chan string, 64)
	report := func(s string) {
		select {
		case errs <- s:
		default:
		}
	}
	same := func(got, want []value.Value) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range got {
			if got[i].Kind != want[i].Kind || got[i].I != want[i].I || got[i].S != want[i].S {
				return false
			}
		}
		return true
	}
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			if g%2 == 0 {
				for i := range rids {
					rid := rids[(i*(g+1)*7+g*311)%len(rids)]
					row, err := h.Get(dkCols, rid)
					if err != nil {
						report(fmt.Sprintf("goroutine %d: Get(%v): %v", g, rid, err))
						return
					}
					if !same(row, m[rid]) {
						report(fmt.Sprintf("goroutine %d: Get(%v) differs", g, rid))
						return
					}
				}
				return
			}
			c := h.Scan(dkCols)
			defer c.Close()
			i := 0
			for {
				rid, row, ok, err := c.Next()
				if err != nil {
					report(fmt.Sprintf("goroutine %d: Scan: %v", g, err))
					return
				}
				if !ok {
					break
				}
				if i >= len(rids) || rid != rids[i] || !same(row, m[rid]) {
					report(fmt.Sprintf("goroutine %d: Scan row %d at %v differs", g, i, rid))
					return
				}
				i++
			}
			if i != len(rids) {
				report(fmt.Sprintf("goroutine %d: Scan returned %d rows, want %d", g, i, len(rids)))
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	dkPinned0(t, p, "concurrent Get and Scan")
	if c := lrResidentCount(p, f, 500); c > 16 {
		t.Fatalf("%d pages resident, want at most 16", c)
	}
	if s := p.Stats(); s.Evictions == 0 {
		t.Fatalf("Stats() = %+v: want evictions", s)
	}
	dkClose(t, p)
}
