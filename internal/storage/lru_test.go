package storage_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 57: a bounded LRU pool with eviction and counters (D-25, D-26, D-27,
// D-32, D-23, D-46; Phase 7 conventions: buffer pool, force).
//
// A Fetch and Release still dirties the page (D-26; ReleaseClean is Step 59),
// so evicting a page that was fetched and released counts a write. Durable
// test pages that are read back after a possible eviction are written
// already stamped (dkStamped), so the stamp the pool adds changes nothing and
// the bytes compare exactly whether or not the page went through disk.
// Stats are compared as a whole struct.

// --- helpers ----------------------------------------------------------------

func lrOpen(t *testing.T, dir string, frames int) *storage.Pool {
	t.Helper()
	p, err := storage.OpenPool(dir, frames)
	if err != nil {
		t.Fatalf("OpenPool(%q, %d): %v", dir, frames, err)
	}
	return p
}

func lrWantStats(t *testing.T, what string, p *storage.Pool, want storage.PoolStats) {
	t.Helper()
	if got := p.Stats(); got != want {
		t.Fatalf("%s: Stats() = %+v, want %+v", what, got, want)
	}
}

// lrPage is page k's test content; no two pages are equal (k is stored at
// bytes 12..16), and bytes 4..10 are not a valid version and CRC.
func lrPage(k int) []byte {
	b := make([]byte, storage.PageSize)
	for i := range b {
		b[i] = byte(i*11 + k*37 + 3 + i/241 + k/256)
	}
	binary.LittleEndian.PutUint32(b[12:], uint32(k))
	binary.LittleEndian.PutUint32(b[storage.PageSize-4:], uint32(k)^0xA5A5A5A5)
	return b
}

// lrResidentSet returns the ids of f's resident pages among its first n.
func lrResidentSet(p *storage.Pool, f storage.FileID, n int) []int {
	var out []int
	for k := 0; k < n; k++ {
		if p.Resident(f, storage.PageID(k)) {
			out = append(out, k)
		}
	}
	return out
}

// lrResidentAll counts the resident pages of f.
func lrResidentAll(t *testing.T, p *storage.Pool, f storage.FileID) int {
	t.Helper()
	return len(lrResidentSet(p, f, dkNumPages(t, p, f)))
}

func lrWantResident(t *testing.T, what string, p *storage.Pool, f storage.FileID, n int, want ...int) {
	t.Helper()
	if got := lrResidentSet(p, f, n); !slices.Equal(got, want) {
		t.Fatalf("%s: resident pages %v, want %v", what, got, want)
	}
}

func lrAtMost(t *testing.T, what string, p *storage.Pool, f storage.FileID, n, frames int) {
	t.Helper()
	if got := len(lrResidentSet(p, f, n)); got > frames {
		t.Fatalf("%s: %d pages resident, want at most %d", what, got, frames)
	}
}

func lrIsDirty(t *testing.T, p *storage.Pool, f storage.FileID, id int) bool {
	t.Helper()
	d, err := p.IsDirty(f, storage.PageID(id))
	dkPinned0(t, p, "IsDirty")
	if err != nil {
		t.Fatalf("IsDirty(%d, %d): %v", f, id, err)
	}
	return d
}

// lrFetch fetches page id of f and keeps it pinned.
func lrFetch(t *testing.T, p *storage.Pool, f storage.FileID, id int) *storage.Handle {
	t.Helper()
	h, err := p.Fetch(f, storage.PageID(id))
	if err != nil {
		t.Fatalf("Fetch(%d, %d): %v", f, id, err)
	}
	return h
}

// lrReadHeld returns a copy of page id of f while the caller holds other
// pins, checking that Pinned is back to held afterwards.
func lrReadHeld(t *testing.T, p *storage.Pool, f storage.FileID, id, held int) []byte {
	t.Helper()
	h := lrFetch(t, p, f, id)
	got := slices.Clone(h.Data())
	h.Release()
	if n := p.Pinned(); n != held {
		t.Fatalf("after Fetch+Release of page %d: Pinned() = %d, want %d", id, n, held)
	}
	return got
}

func lrWantPinnedErr(t *testing.T, what string, err error, frames int) {
	t.Helper()
	dkWantExec(t, what, err)
	dkWantText(t, what, err, fmt.Sprintf("all %d frames are pinned", frames))
}

// lrInsert inserts dkRow(id, n) into h.
func lrInsert(t *testing.T, p *storage.Pool, h *storage.Heap, id, n int) storage.RID {
	t.Helper()
	rid, err := h.Insert(dkCols, dkRow(id, n))
	dkPinned0(t, p, "Insert")
	if err != nil {
		t.Fatalf("Insert(row %d, %d bytes): %v", id, n, err)
	}
	return rid
}

func lrGet(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID, want []value.Value) {
	t.Helper()
	got, err := h.Get(dkCols, rid)
	dkPinned0(t, p, "Get")
	if err != nil {
		t.Fatalf("Get(%v): %v", rid, err)
	}
	dkSameRow(t, fmt.Sprintf("Get(%v)", rid), got, want)
}

// lrDurableHeap opens a heap in a new durable file of p.
func lrDurableHeap(t *testing.T, p *storage.Pool, name string) *storage.Heap {
	t.Helper()
	f := dkCreate(t, p, name, storage.Durable)
	h, err := storage.OpenHeap(p, f)
	dkPinned0(t, p, "OpenHeap")
	if err != nil {
		t.Fatalf("OpenHeap: %v", err)
	}
	return h
}

// lrFirstOnPage returns, for each page 0..n-1, the first RID inserted there.
func lrFirstOnPage(t *testing.T, rids []storage.RID, n int) []storage.RID {
	t.Helper()
	out := make([]storage.RID, n)
	seen := make([]bool, n)
	for _, r := range rids {
		if int(r.Page) < n && !seen[r.Page] {
			out[r.Page], seen[r.Page] = r, true
		}
	}
	for k, ok := range seen {
		if !ok {
			t.Fatalf("no row on page %d", k)
		}
	}
	return out
}

// --- counters and LRU order -----------------------------------------------------

func TestLRUNewPoolStatsZero(t *testing.T) {
	p := lrOpen(t, t.TempDir(), 8)
	lrWantStats(t, "new pool", p, storage.PoolStats{})
	dkCreate(t, p, "a", storage.Durable)
	dkCreate(t, p, "b.idx", storage.Scratch)
	lrWantStats(t, "after CreateNamed", p, storage.PoolStats{})
	dkClose(t, p)
}

func TestLRUFetchOrderAndCounters(t *testing.T) {
	dir := t.TempDir()
	pages := dkDurableFile(t, dir, "t.heap", 20)
	p := lrOpen(t, dir, 8)
	f := dkOpenNamed(t, p, "t.heap")
	lrWantStats(t, "after OpenNamed", p, storage.PoolStats{})
	lrWantResident(t, "after OpenNamed", p, f, 20)
	for k := 0; k < 8; k++ {
		dkSame(t, fmt.Sprintf("page %d", k), dkRead(t, p, f, storage.PageID(k)), dkStamped(pages[k]))
	}
	lrWantStats(t, "pages 0-7", p, storage.PoolStats{Misses: 8})
	lrWantResident(t, "pages 0-7", p, f, 20, 0, 1, 2, 3, 4, 5, 6, 7)

	dkSame(t, "page 0 again", dkRead(t, p, f, 0), dkStamped(pages[0]))
	lrWantStats(t, "page 0 again", p, storage.PoolStats{Hits: 1, Misses: 8})

	dkSame(t, "page 8", dkRead(t, p, f, 8), dkStamped(pages[8]))
	// Page 1, fetched and released, is dirty (D-26): evicting it writes it.
	lrWantStats(t, "page 8", p, storage.PoolStats{Hits: 1, Misses: 9, Evictions: 1, Writes: 1})
	lrWantResident(t, "page 8", p, f, 20, 0, 2, 3, 4, 5, 6, 7, 8)
	if lrIsDirty(t, p, f, 1) {
		t.Fatalf("IsDirty of evicted page 1 = true, want false")
	}

	dkSame(t, "page 9", dkRead(t, p, f, 9), dkStamped(pages[9]))
	lrWantStats(t, "page 9", p, storage.PoolStats{Hits: 1, Misses: 10, Evictions: 2, Writes: 2})
	lrWantResident(t, "page 9", p, f, 20, 0, 3, 4, 5, 6, 7, 8, 9)

	// The evicted page 1 comes back from disk as written, evicting page 3.
	dkSame(t, "page 1 after eviction", dkRead(t, p, f, 1), dkStamped(pages[1]))
	lrWantStats(t, "page 1 again", p, storage.PoolStats{Hits: 1, Misses: 11, Evictions: 3, Writes: 3})
	lrWantResident(t, "page 1 again", p, f, 20, 0, 1, 4, 5, 6, 7, 8, 9)
	dkClose(t, p)
}

func TestLRUReleaseKeepsRecency(t *testing.T) {
	dir := t.TempDir()
	dkDurableFile(t, dir, "t.heap", 20)
	p := lrOpen(t, dir, 8)
	f := dkOpenNamed(t, p, "t.heap")
	h0 := lrFetch(t, p, f, 0)
	for k := 1; k < 8; k++ {
		lrReadHeld(t, p, f, k, 1)
	}
	h0.Release() // released last, but fetched first: still least recently used
	dkPinned0(t, p, "Release")
	dkRead(t, p, f, 8)
	lrWantResident(t, "page 8", p, f, 20, 1, 2, 3, 4, 5, 6, 7, 8)
	lrWantStats(t, "page 8", p, storage.PoolStats{Misses: 9, Evictions: 1, Writes: 1})
	dkClose(t, p)
}

func TestLRUSkipsPinnedPages(t *testing.T) {
	dir := t.TempDir()
	pages := dkDurableFile(t, dir, "t.heap", 20)
	p := lrOpen(t, dir, 8)
	f := dkOpenNamed(t, p, "t.heap")
	h0 := lrFetch(t, p, f, 0)
	for k := 1; k < 8; k++ {
		lrReadHeld(t, p, f, k, 1)
	}
	lrReadHeld(t, p, f, 8, 1) // page 0 is least recently used but pinned
	lrWantResident(t, "page 8", p, f, 20, 0, 2, 3, 4, 5, 6, 7, 8)
	lrReadHeld(t, p, f, 9, 1)
	lrWantResident(t, "page 9", p, f, 20, 0, 3, 4, 5, 6, 7, 8, 9)
	lrWantStats(t, "page 9", p, storage.PoolStats{Misses: 10, Evictions: 2, Writes: 2})
	dkSame(t, "pinned page 0", h0.Data(), dkStamped(pages[0]))
	h0.Release()
	dkPinned0(t, p, "Release")
	dkClose(t, p)
}

func TestLRUAllocateEvictsFirstPage(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	f := dkCreate(t, p, "a.heap", storage.Durable)
	for k := 0; k < 8; k++ {
		dkAllocWrite(t, p, f, dkPage(k))
	}
	lrWantStats(t, "8 allocations", p, storage.PoolStats{})
	lrWantResident(t, "8 allocations", p, f, 8, 0, 1, 2, 3, 4, 5, 6, 7)

	h, err := p.Allocate(f)
	if err != nil {
		t.Fatalf("9th Allocate: %v", err)
	}
	if h.ID() != 8 {
		t.Fatalf("9th Allocate: id %d, want 8", h.ID())
	}
	if !bytes.Equal(h.Data(), make([]byte, storage.PageSize)) {
		t.Fatalf("9th Allocate: page in a reused frame is not zeroed")
	}
	copy(h.Data(), dkPage(8))
	h.Release()
	dkPinned0(t, p, "Allocate+Release")
	lrWantStats(t, "9th Allocate", p, storage.PoolStats{Evictions: 1, Writes: 1})
	lrWantResident(t, "9th Allocate", p, f, 9, 1, 2, 3, 4, 5, 6, 7, 8)
	if lrIsDirty(t, p, f, 0) {
		t.Fatalf("IsDirty of evicted page 0 = true, want false")
	}

	// The evicted page is on disk, stamped with version and CRC.
	raw, err := os.ReadFile(filepath.Join(dir, "a.heap"))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < storage.PageSize {
		t.Fatalf("file is %d bytes after evicting page 0", len(raw))
	}
	dkSame(t, "page 0 on disk", raw[:storage.PageSize], dkStamped(dkPage(0)))

	dkSame(t, "page 0 fetched", dkRead(t, p, f, 0), dkStamped(dkPage(0)))
	lrWantStats(t, "Fetch of page 0", p, storage.PoolStats{Misses: 1, Evictions: 2, Writes: 2})
	lrWantResident(t, "Fetch of page 0", p, f, 9, 0, 2, 3, 4, 5, 6, 7, 8)
	dkClose(t, p)
}

func TestLRUAllocatedPageIsMostRecent(t *testing.T) {
	dir := t.TempDir()
	dkDurableFile(t, dir, "t.heap", 20)
	p := lrOpen(t, dir, 8)
	f := dkOpenNamed(t, p, "t.heap")
	g := dkCreate(t, p, "g.heap", storage.Durable)
	for k := 0; k < 7; k++ {
		dkRead(t, p, f, storage.PageID(k))
	}
	dkAllocWrite(t, p, g, dkStamped(dkPage(50)))
	lrWantStats(t, "Allocate with a free frame", p, storage.PoolStats{Misses: 7})
	for k := 7; k < 14; k++ {
		dkRead(t, p, f, storage.PageID(k))
		if !p.Resident(g, 0) {
			t.Fatalf("after page %d: allocated page evicted before pages 0-6", k)
		}
	}
	lrWantResident(t, "pages 7-13", p, f, 20, 7, 8, 9, 10, 11, 12, 13)
	dkRead(t, p, f, 14)
	if p.Resident(g, 0) {
		t.Fatalf("allocated page still resident after 8 newer fetches")
	}
	lrWantStats(t, "page 14", p, storage.PoolStats{Misses: 15, Evictions: 8, Writes: 8})
	dkSame(t, "allocated page", dkRead(t, p, g, 0), dkStamped(dkPage(50)))
	dkClose(t, p)
}

// --- 1000 pages -----------------------------------------------------------------

func TestLRUThousandPagesDurable(t *testing.T) {
	const n = 1000
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	f := dkCreate(t, p, "big.heap", storage.Durable)
	zero := make([]byte, storage.PageSize)
	want := make([][]byte, n)
	for k := 0; k < n; k++ {
		h, err := p.Allocate(f)
		if err != nil {
			t.Fatalf("Allocate %d: %v", k, err)
		}
		if int(h.ID()) != k {
			t.Fatalf("Allocate %d: id %d", k, h.ID())
		}
		if !bytes.Equal(h.Data(), zero) {
			t.Fatalf("Allocate %d: page not zeroed", k)
		}
		want[k] = dkStamped(lrPage(k))
		copy(h.Data(), want[k])
		h.Release()
		dkPinned0(t, p, "Allocate+Release")
		lrAtMost(t, fmt.Sprintf("allocate %d", k), p, f, k+1, 8)
	}
	check := func(what string, order func(i int) int) {
		for i := 0; i < n; i++ {
			k := order(i)
			dkSame(t, fmt.Sprintf("%s: page %d", what, k), dkRead(t, p, f, storage.PageID(k)), want[k])
			lrAtMost(t, what, p, f, n, 8)
		}
	}
	check("forward", func(i int) int { return i })
	check("reverse", func(i int) int { return n - 1 - i })
	check("stride", func(i int) int { return i * 389 % n })
	if s := p.Stats(); s.Evictions == 0 || s.Writes == 0 {
		t.Fatalf("Stats %+v: want evictions and writes", s)
	}
	dkFlush(t, p, f)
	dkClose(t, p)
	if got := dkSize(t, filepath.Join(dir, "big.heap")); got != n*storage.PageSize {
		t.Fatalf("file is %d bytes, want %d", got, n*storage.PageSize)
	}

	p = lrOpen(t, dir, 8)
	f = dkOpenNamed(t, p, "big.heap")
	if got := dkNumPages(t, p, f); got != n {
		t.Fatalf("NumPages after reopen = %d, want %d", got, n)
	}
	for i := 0; i < n; i++ {
		k := i * 617 % n
		dkSame(t, fmt.Sprintf("after reopen: page %d", k), dkRead(t, p, f, storage.PageID(k)), want[k])
		lrAtMost(t, "after reopen", p, f, n, 8)
	}
	dkClose(t, p)
}

func TestLRUThousandPagesScratch(t *testing.T) {
	const n = 1000
	p := lrOpen(t, t.TempDir(), 8)
	s := dkCreate(t, p, "t.i.idx", storage.Scratch)
	zero := make([]byte, storage.PageSize)
	for k := 0; k < n; k++ {
		h, err := p.Allocate(s)
		if err != nil {
			t.Fatalf("Allocate %d: %v", k, err)
		}
		if !bytes.Equal(h.Data(), zero) {
			t.Fatalf("Allocate %d: page not zeroed", k)
		}
		copy(h.Data(), lrPage(k))
		h.Release()
		dkPinned0(t, p, "Allocate+Release")
		lrAtMost(t, fmt.Sprintf("allocate %d", k), p, s, k+1, 8)
	}
	// Scratch pages carry no header: they read back raw.
	for i := 0; i < n; i++ {
		dkSame(t, fmt.Sprintf("page %d", i), dkRead(t, p, s, storage.PageID(i)), lrPage(i))
		lrAtMost(t, "forward", p, s, n, 8)
	}
	for i := n - 1; i >= 0; i-- {
		dkWrite(t, p, s, storage.PageID(i), lrPage(i+n))
		lrAtMost(t, "rewrite", p, s, n, 8)
	}
	for i := 0; i < n; i++ {
		k := i * 389 % n
		dkSame(t, fmt.Sprintf("rewritten page %d", k), dkRead(t, p, s, storage.PageID(k)), lrPage(k+n))
		lrAtMost(t, "stride", p, s, n, 8)
	}
	if s := p.Stats(); s.Evictions == 0 || s.Writes == 0 {
		t.Fatalf("Stats %+v: want evictions and writes", s)
	}
	dkClose(t, p)
}

// --- scratch flush --------------------------------------------------------------

func TestLRUScratchFlushThenEviction(t *testing.T) {
	p := lrOpen(t, t.TempDir(), 8)
	s := dkCreate(t, p, "t.i.idx", storage.Scratch)
	for k := 0; k < 8; k++ {
		dkAllocWrite(t, p, s, lrPage(k))
	}
	lrWantStats(t, "8 scratch pages", p, storage.PoolStats{})
	dkFlush(t, p, s)
	lrWantStats(t, "FlushFile on scratch", p, storage.PoolStats{})
	for k := 0; k < 8; k++ {
		if !lrIsDirty(t, p, s, k) {
			t.Fatalf("IsDirty(scratch page %d) after FlushFile = false, want true", k)
		}
	}
	d := dkCreate(t, p, "t.heap", storage.Durable)
	for k := 0; k < 8; k++ {
		dkAllocWrite(t, p, d, dkStamped(dkPage(k)))
		lrWantStats(t, fmt.Sprintf("durable page %d", k), p, storage.PoolStats{Evictions: uint64(k + 1), Writes: uint64(k + 1)})
	}
	lrWantResident(t, "after eviction", p, s, 8)
	for k := 0; k < 8; k++ {
		dkSame(t, fmt.Sprintf("scratch page %d", k), dkRead(t, p, s, storage.PageID(k)), lrPage(k))
	}
	lrWantStats(t, "scratch reads", p, storage.PoolStats{Misses: 8, Evictions: 16, Writes: 16})

	// Fetched and released again, then flushed again: still dirty, and
	// eviction still writes them.
	dkFlush(t, p, s)
	for k := 0; k < 8; k++ {
		if !lrIsDirty(t, p, s, k) {
			t.Fatalf("IsDirty(scratch page %d) after second FlushFile = false", k)
		}
	}
	for k := 0; k < 8; k++ {
		dkSame(t, fmt.Sprintf("durable page %d", k), dkRead(t, p, d, storage.PageID(k)), dkStamped(dkPage(k)))
	}
	lrWantStats(t, "second eviction", p, storage.PoolStats{Misses: 16, Evictions: 24, Writes: 24})
	for k := 0; k < 8; k++ {
		dkSame(t, fmt.Sprintf("scratch page %d again", k), dkRead(t, p, s, storage.PageID(k)), lrPage(k))
	}
	dkClose(t, p)
}

// --- clean reads through Get ------------------------------------------------------

func TestLRUGetOfCleanPagesWritesNothing(t *testing.T) {
	const mib = 1 << 20
	p := lrOpen(t, t.TempDir(), 8)
	h := lrDurableHeap(t, p, "t.heap")
	var rids []storage.RID
	var rows [][]value.Value
	for i := 0; i < 1500; i++ {
		n := 20 + i%230
		if i == 300 || i == 1100 {
			n = mib
		}
		rids = append(rids, lrInsert(t, p, h, i, n))
		rows = append(rows, dkRow(i, n))
	}
	if n := dkNumPages(t, p, h.File()); n < 200 {
		t.Fatalf("heap has %d pages, want far more than 8", n)
	}
	dkFlush(t, p, h.File())
	before := p.Stats()
	rng := rand.New(rand.NewSource(57))
	order := rng.Perm(len(rids))
	for i := range rids {
		lrGet(t, p, h, rids[i], rows[i])
	}
	for i := len(rids) - 1; i >= 0; i-- {
		lrGet(t, p, h, rids[i], rows[i])
	}
	for _, i := range order {
		lrGet(t, p, h, rids[i], rows[i])
	}
	after := p.Stats()
	if after.Writes != before.Writes {
		t.Fatalf("Writes went from %d to %d during Get only", before.Writes, after.Writes)
	}
	if after.Evictions <= before.Evictions || after.Misses <= before.Misses {
		t.Fatalf("Stats %+v -> %+v: want misses and evictions", before, after)
	}
	lrAtMost(t, "after Get", p, h.File(), dkNumPages(t, p, h.File()), 8)
	dkClose(t, p)
}

func TestLRUGetCountsAndRecency(t *testing.T) {
	p := lrOpen(t, t.TempDir(), 8)
	h := lrDurableHeap(t, p, "t.heap")
	var rids []storage.RID
	var rows [][]value.Value
	for i := 0; i < 200; i++ {
		rids = append(rids, lrInsert(t, p, h, i, 250))
		rows = append(rows, dkRow(i, 250))
	}
	first := lrFirstOnPage(t, rids, 10)
	rowOf := func(rid storage.RID) []value.Value { return rows[slices.Index(rids, rid)] }
	dkFlush(t, p, h.File())
	f := h.File()
	n := dkNumPages(t, p, f)
	for k := 0; k < 8; k++ {
		lrGet(t, p, h, first[k], rowOf(first[k]))
	}
	lrWantResident(t, "Get of pages 0-7", p, f, n, 0, 1, 2, 3, 4, 5, 6, 7)

	s0 := p.Stats()
	lrGet(t, p, h, first[0], rowOf(first[0]))
	s1 := p.Stats()
	if s1.Hits <= s0.Hits || s1.Misses != s0.Misses || s1.Evictions != s0.Evictions {
		t.Fatalf("Get of a resident page: Stats %+v -> %+v, want a hit only", s0, s1)
	}
	lrGet(t, p, h, first[8], rowOf(first[8]))
	s2 := p.Stats()
	if s2.Misses <= s1.Misses || s2.Evictions <= s1.Evictions || s2.Writes != s1.Writes {
		t.Fatalf("Get of a non-resident page: Stats %+v -> %+v, want a miss and a clean eviction", s1, s2)
	}
	lrWantResident(t, "Get of page 8", p, f, n, 0, 2, 3, 4, 5, 6, 7, 8)
	lrGet(t, p, h, first[9], rowOf(first[9]))
	lrWantResident(t, "Get of page 9", p, f, n, 0, 3, 4, 5, 6, 7, 8, 9)
	dkClose(t, p)
}

// --- every frame pinned -------------------------------------------------------------

func TestLRUAllFramesPinned(t *testing.T) {
	dir := t.TempDir()
	pages := dkDurableFile(t, dir, "t.heap", 20)
	p := lrOpen(t, dir, 8)
	f := dkOpenNamed(t, p, "t.heap")
	g := dkCreate(t, p, "g.heap", storage.Durable)
	hs := make([]*storage.Handle, 8)
	for k := range hs {
		hs[k] = lrFetch(t, p, f, k)
	}
	stats := p.Stats()
	resident := lrResidentSet(p, f, 20)
	unchanged := func(what string) {
		t.Helper()
		lrWantStats(t, what, p, stats)
		if got := lrResidentSet(p, f, 20); !slices.Equal(got, resident) {
			t.Fatalf("%s: resident pages %v, want %v", what, got, resident)
		}
		if got := lrResidentSet(p, g, 1); len(got) != 0 {
			t.Fatalf("%s: g has resident pages %v", what, got)
		}
		if n := p.Pinned(); n != 8 {
			t.Fatalf("%s: Pinned() = %d, want 8", what, n)
		}
		if n := dkNumPagesPinned(t, p, f); n != 20 {
			t.Fatalf("%s: NumPages(f) = %d, want 20", what, n)
		}
		if n := dkNumPagesPinned(t, p, g); n != 0 {
			t.Fatalf("%s: NumPages(g) = %d, want 0", what, n)
		}
	}
	h, err := p.Fetch(f, 8)
	if err == nil {
		h.Release()
	}
	lrWantPinnedErr(t, "Fetch of a non-resident page", err, 8)
	unchanged("failed Fetch")
	h, err = p.Allocate(f)
	if err == nil {
		h.Release()
	}
	lrWantPinnedErr(t, "Allocate in the pinned file", err, 8)
	unchanged("failed Allocate (same file)")
	h, err = p.Allocate(g)
	if err == nil {
		h.Release()
	}
	lrWantPinnedErr(t, "Allocate in another file", err, 8)
	unchanged("failed Allocate (other file)")

	// A CreateFile page takes no frame.
	m := p.CreateFile()
	dkSame(t, "CreateFile page", func() []byte {
		mh, err := p.Allocate(m)
		if err != nil {
			t.Fatalf("Allocate of a CreateFile page with every frame pinned: %v", err)
		}
		copy(mh.Data(), dkPage(9))
		mh.Release()
		mh, err = p.Fetch(m, 0)
		if err != nil {
			t.Fatalf("Fetch of a CreateFile page with every frame pinned: %v", err)
		}
		defer mh.Release()
		return slices.Clone(mh.Data())
	}(), dkPage(9))
	// Counters for CreateFile pages are not pinned: take a new baseline.
	stats = p.Stats()

	// A resident page can still be fetched, and counts a hit.
	h3 := lrFetch(t, p, f, 3)
	dkSame(t, "resident page 3", h3.Data(), dkStamped(pages[3]))
	h3.Release()
	stats.Hits++
	unchanged("Fetch of a resident page")

	hs[5].Release()
	dkSame(t, "page 8 after a release", lrReadHeld(t, p, f, 8, 7), dkStamped(pages[8]))
	lrWantStats(t, "Fetch after a release", p, storage.PoolStats{Hits: stats.Hits, Misses: stats.Misses + 1, Evictions: stats.Evictions + 1, Writes: stats.Writes + 1})
	lrWantResident(t, "Fetch after a release", p, f, 20, 0, 1, 2, 3, 4, 6, 7, 8)
	for k, h := range hs {
		if k != 5 {
			dkSame(t, fmt.Sprintf("pinned page %d", k), h.Data(), dkStamped(pages[k]))
			h.Release()
		}
	}
	dkPinned0(t, p, "releasing every handle")
	dkClose(t, p)
}

func TestLRUAllFramesPinnedByAllocate(t *testing.T) {
	const frames = 9
	p := lrOpen(t, t.TempDir(), frames)
	f := dkCreate(t, p, "t.heap", storage.Durable)
	hs := make([]*storage.Handle, frames)
	for k := range hs {
		h, err := p.Allocate(f)
		if err != nil {
			t.Fatalf("Allocate %d: %v", k, err)
		}
		copy(h.Data(), dkStamped(dkPage(k)))
		hs[k] = h
	}
	h, err := p.Allocate(f)
	if err == nil {
		h.Release()
	}
	lrWantPinnedErr(t, "10th Allocate", err, frames)
	lrWantStats(t, "failed Allocate", p, storage.PoolStats{})
	if n := dkNumPagesPinned(t, p, f); n != frames {
		t.Fatalf("NumPages after failed Allocate = %d, want %d", n, frames)
	}
	hs[4].Release()
	h, err = p.Allocate(f)
	if err != nil {
		t.Fatalf("Allocate after a release: %v", err)
	}
	if h.ID() != frames {
		t.Fatalf("Allocate after a release: id %d, want %d", h.ID(), frames)
	}
	copy(h.Data(), dkStamped(dkPage(frames)))
	h.Release()
	lrWantStats(t, "Allocate after a release", p, storage.PoolStats{Evictions: 1, Writes: 5})
	if p.Resident(f, 4) {
		t.Fatalf("page 4 still resident")
	}
	for k, h := range hs {
		if k != 4 {
			h.Release()
		}
	}
	dkPinned0(t, p, "releasing every handle")
	for k := 0; k <= frames; k++ {
		dkSame(t, fmt.Sprintf("page %d", k), dkRead(t, p, f, storage.PageID(k)), dkStamped(dkPage(k)))
	}
	dkClose(t, p)
}

// dkNumPagesPinned is NumPages while the caller holds pins.
func dkNumPagesPinned(t *testing.T, p *storage.Pool, f storage.FileID) int {
	t.Helper()
	n, err := p.NumPages(f)
	if err != nil {
		t.Fatalf("NumPages(%d): %v", f, err)
	}
	return n
}

// --- corruption after eviction ------------------------------------------------------

// lrFlipByte changes one byte of page id of file path on disk.
func lrFlipByte(t *testing.T, path string, id, off int) {
	t.Helper()
	fh, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	b := make([]byte, 1)
	at := int64(id)*storage.PageSize + int64(off)
	if _, err := fh.ReadAt(b, at); err != nil {
		t.Fatal(err)
	}
	b[0] ^= 0x5A
	if _, err := fh.WriteAt(b, at); err != nil {
		t.Fatal(err)
	}
}

func TestLRUCorruptionAfterEviction(t *testing.T) {
	dir := t.TempDir()
	dkDurableFile(t, dir, "c.heap", 20)
	p := lrOpen(t, dir, 8)
	f := dkOpenNamed(t, p, "c.heap")
	dkRead(t, p, f, 3) // read and verified once
	for k := 10; k < 18; k++ {
		dkRead(t, p, f, storage.PageID(k))
	}
	if p.Resident(f, 3) {
		t.Fatalf("page 3 still resident after 8 newer fetches")
	}
	lrFlipByte(t, filepath.Join(dir, "c.heap"), 3, 2000)
	err := dkFetchFails(t, p, f, 3, "Fetch of a page changed on disk")
	dkWantText(t, "Fetch of a page changed on disk", err, "c.heap", "3", "checksum mismatch")
	// Other pages still read.
	dkRead(t, p, f, 4)
	dkClose(t, p)
}

func TestLRUCorruptionAfterCleanEviction(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	h := lrDurableHeap(t, p, "g.heap")
	var rids []storage.RID
	for i := 0; i < 200; i++ {
		rids = append(rids, lrInsert(t, p, h, i, 250))
	}
	first := lrFirstOnPage(t, rids, 12)
	dkFlush(t, p, h.File())
	lrGet(t, p, h, first[2], dkRow(slices.Index(rids, first[2]), 250))
	for k := 3; k < 11; k++ {
		lrGet(t, p, h, first[k], dkRow(slices.Index(rids, first[k]), 250))
	}
	if p.Resident(h.File(), 2) {
		t.Fatalf("page 2 still resident after 8 newer reads")
	}
	lrFlipByte(t, filepath.Join(dir, "g.heap"), 2, 3000)
	_, err := h.Get(dkCols, first[2])
	dkPinned0(t, p, "failed Get")
	dkWantExec(t, "Get of a page changed on disk", err)
	dkWantText(t, "Get of a page changed on disk", err, "g.heap", "checksum mismatch")
	err = dkFetchFails(t, p, h.File(), 2, "Fetch of a page changed on disk")
	dkWantText(t, "Fetch of a page changed on disk", err, "g.heap", "checksum mismatch")
	dkClose(t, p)
}

// --- random heap against a model ------------------------------------------------------

func lrRIDLess(a, b storage.RID) int {
	if a.Page != b.Page {
		return int(a.Page) - int(b.Page)
	}
	return int(a.Slot) - int(b.Slot)
}

// lrScanModel checks that Scan returns exactly the model's rows in RID order
// and that Get returns each.
func lrScanModel(t *testing.T, what string, p *storage.Pool, h *storage.Heap, model map[storage.RID][]value.Value) {
	t.Helper()
	want := slices.SortedFunc(func(yield func(storage.RID) bool) {
		for r := range model {
			if !yield(r) {
				return
			}
		}
	}, lrRIDLess)
	rids, rows := dkScan(t, p, h)
	if !slices.Equal(rids, want) {
		t.Fatalf("%s: Scan returned %d rows %v..., want %d", what, len(rids), rids[:min(len(rids), 5)], len(want))
	}
	for i, r := range rids {
		dkSameRow(t, fmt.Sprintf("%s: Scan row %v", what, r), rows[i], model[r])
		lrGet(t, p, h, r, model[r])
	}
}

func TestLRURandomHeapAgainstModel(t *testing.T) {
	const ops = 3000
	const mib = 1 << 20
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	h := lrDurableHeap(t, p, "r.heap")
	f := h.File()
	rng := rand.New(rand.NewSource(5757))
	model := map[storage.RID][]value.Value{}
	var live []storage.RID
	large := map[storage.RID]bool{}
	var toLarge, fromLarge, insLarge, delLarge int
	size := func() int {
		r := rng.Intn(100)
		switch {
		case r < 3 && len(large) < 3:
			return mib
		case r < 20:
			return 257 + rng.Intn(4000) // spills into a short chain
		default:
			return rng.Intn(257)
		}
	}
	id := 0
	for i := 0; i < ops; i++ {
		id++
		touched, ok := storage.RID{}, false
		r := rng.Intn(10)
		switch {
		case r < 5 || len(live) == 0:
			n := size()
			rid := lrInsert(t, p, h, id, n)
			if _, dup := model[rid]; dup {
				t.Fatalf("op %d: Insert returned live RID %v", i, rid)
			}
			model[rid] = dkRow(id, n)
			live = append(live, rid)
			if n == mib {
				large[rid] = true
				insLarge++
			}
			touched, ok = rid, true
		case r < 8:
			j := rng.Intn(len(live))
			if len(large) > 0 && rng.Intn(4) == 0 {
				for k, l := range live {
					if large[l] {
						j = k
						break
					}
				}
			}
			rid := live[j]
			n := size()
			err := h.Update(dkCols, rid, dkRow(id, n))
			dkPinned0(t, p, "Update")
			if err != nil {
				t.Fatalf("op %d: Update(%v, %d bytes): %v", i, rid, n, err)
			}
			if large[rid] && n != mib {
				fromLarge++
			}
			if !large[rid] && n == mib {
				toLarge++
			}
			if n == mib {
				large[rid] = true
			} else {
				delete(large, rid)
			}
			model[rid] = dkRow(id, n)
			touched, ok = rid, true
		default:
			j := rng.Intn(len(live))
			rid := live[j]
			err := h.Delete(rid)
			dkPinned0(t, p, "Delete")
			if err != nil {
				t.Fatalf("op %d: Delete(%v): %v", i, rid, err)
			}
			if large[rid] {
				delLarge++
			}
			delete(model, rid)
			delete(large, rid)
			live = slices.Delete(live, j, j+1)
		}
		if ok {
			lrGet(t, p, h, touched, model[touched])
		}
		if len(live) > 0 {
			r := live[rng.Intn(len(live))]
			lrGet(t, p, h, r, model[r])
		}
		lrAtMost(t, fmt.Sprintf("op %d", i), p, f, dkNumPages(t, p, f), 8)
		if i%250 == 249 {
			lrScanModel(t, fmt.Sprintf("after op %d", i), p, h, model)
			lrAtMost(t, fmt.Sprintf("scan after op %d", i), p, f, dkNumPages(t, p, f), 8)
		}
	}
	if toLarge == 0 || fromLarge == 0 || insLarge == 0 {
		t.Fatalf("sequence lacks 1 MiB updates: to %d, from %d, inserts %d", toLarge, fromLarge, insLarge)
	}
	t.Logf("1 MiB values: %d inserts, %d updates to, %d updates from, %d deletes; %d rows, %d pages", insLarge, toLarge, fromLarge, delLarge, len(model), dkNumPages(t, p, f))
	if s := p.Stats(); s.Evictions == 0 {
		t.Fatalf("Stats %+v: want evictions", s)
	}
	dkFlush(t, p, f)
	dkClose(t, p)

	p = lrOpen(t, dir, 8)
	f = dkOpenNamed(t, p, "r.heap")
	h, err := storage.OpenHeap(p, f)
	dkPinned0(t, p, "OpenHeap")
	if err != nil {
		t.Fatalf("OpenHeap after reopen: %v", err)
	}
	lrScanModel(t, "after reopen", p, h, model)
	lrAtMost(t, "after reopen", p, f, dkNumPages(t, p, f), 8)
	dkClose(t, p)
}

// --- FlushFile after evictions ---------------------------------------------------------

func TestLRUFlushWritesDirtyResidentPages(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	d := dkCreate(t, p, "d.heap", storage.Durable)
	for k := 0; k < 20; k++ {
		dkAllocWrite(t, p, d, dkStamped(dkPage(k)))
	}
	lrWantStats(t, "20 allocations", p, storage.PoolStats{Evictions: 12, Writes: 12})
	g := dkCreate(t, p, "g.heap", storage.Durable)
	dkAllocWrite(t, p, g, dkStamped(dkPage(40)))
	dkAllocWrite(t, p, g, dkStamped(dkPage(41)))
	lrWantStats(t, "g's pages", p, storage.PoolStats{Evictions: 14, Writes: 14})
	lrWantResident(t, "before FlushFile", p, d, 20, 14, 15, 16, 17, 18, 19)

	dkFlush(t, p, d) // 6 dirty resident pages of d
	lrWantStats(t, "FlushFile(d)", p, storage.PoolStats{Evictions: 14, Writes: 20})
	for k := 0; k < 20; k++ {
		if lrIsDirty(t, p, d, k) {
			t.Fatalf("IsDirty(d, %d) after FlushFile = true", k)
		}
	}
	for k := 0; k < 2; k++ {
		if !lrIsDirty(t, p, g, k) {
			t.Fatalf("IsDirty(g, %d) after FlushFile(d) = false, want true", k)
		}
	}
	lrWantResident(t, "after FlushFile", p, d, 20, 14, 15, 16, 17, 18, 19)

	dkWrite(t, p, d, 15, dkStamped(dkPage(100))) // a hit: page 15 dirty again
	dkWrite(t, p, d, 3, dkStamped(dkPage(103)))  // a miss: evicts clean page 14
	lrWantStats(t, "two writes", p, storage.PoolStats{Hits: 1, Misses: 1, Evictions: 15, Writes: 20})
	dkFlush(t, p, d)
	lrWantStats(t, "second FlushFile(d)", p, storage.PoolStats{Hits: 1, Misses: 1, Evictions: 15, Writes: 22})
	dkFlush(t, p, d)
	lrWantStats(t, "third FlushFile(d)", p, storage.PoolStats{Hits: 1, Misses: 1, Evictions: 15, Writes: 22})
	for k := 0; k < 20; k++ {
		if lrIsDirty(t, p, d, k) {
			t.Fatalf("IsDirty(d, %d) after second FlushFile = true", k)
		}
	}
	dkFlush(t, p, g)
	lrWantStats(t, "FlushFile(g)", p, storage.PoolStats{Hits: 1, Misses: 1, Evictions: 15, Writes: 24})
	dkClose(t, p)

	p = lrOpen(t, dir, 8)
	d = dkOpenNamed(t, p, "d.heap")
	g = dkOpenNamed(t, p, "g.heap")
	for k := 0; k < 20; k++ {
		want := dkStamped(dkPage(k))
		switch k {
		case 3:
			want = dkStamped(dkPage(103))
		case 15:
			want = dkStamped(dkPage(100))
		}
		dkSame(t, fmt.Sprintf("d page %d after reopen", k), dkRead(t, p, d, storage.PageID(k)), want)
	}
	for k := 0; k < 2; k++ {
		dkSame(t, fmt.Sprintf("g page %d after reopen", k), dkRead(t, p, g, storage.PageID(k)), dkStamped(dkPage(40+k)))
	}
	dkClose(t, p)
}

// --- CreateFile files on a disk pool -----------------------------------------------------

func TestLRUCreateFileHeapStaysResident(t *testing.T) {
	p := lrOpen(t, t.TempDir(), 8)
	mem, err := storage.NewHeap(p)
	if err != nil {
		t.Fatalf("NewHeap: %v", err)
	}
	dur := lrDurableHeap(t, p, "d.heap")
	type row struct {
		rid storage.RID
		row []value.Value
	}
	var memRows, durRows []row
	for i := 0; dkNumPages(t, p, mem.File()) < 100 || dkNumPages(t, p, dur.File()) < 30; i++ {
		n := 100 + i%150
		memRows = append(memRows, row{lrInsert(t, p, mem, i, n), dkRow(i, n)})
		if i%3 == 0 {
			durRows = append(durRows, row{lrInsert(t, p, dur, -i, n), dkRow(-i, n)})
		}
	}
	mp := dkNumPages(t, p, mem.File())
	check := func(what string) {
		t.Helper()
		if got := lrResidentSet(p, mem.File(), mp); len(got) != mp {
			t.Fatalf("%s: %d of %d CreateFile pages resident", what, len(got), mp)
		}
		if got := lrResidentAll(t, p, dur.File()); got != 8 {
			t.Fatalf("%s: %d durable pages resident, want 8 (CreateFile pages take no frame)", what, got)
		}
	}
	check("after inserts")
	if s := p.Stats(); s.Evictions == 0 {
		t.Fatalf("Stats %+v: want evictions", s)
	}
	for _, r := range memRows {
		lrGet(t, p, mem, r.rid, r.row)
	}
	for _, r := range durRows {
		lrGet(t, p, dur, r.rid, r.row)
	}
	_, scanned := dkScan(t, p, mem)
	if len(scanned) != len(memRows) {
		t.Fatalf("Scan of CreateFile heap: %d rows, want %d", len(scanned), len(memRows))
	}
	check("after reads")

	// With every frame pinned by durable pages, the CreateFile heap still works.
	hs := make([]*storage.Handle, 8)
	for k := range hs {
		hs[k] = lrFetch(t, p, dur.File(), k)
	}
	rid, err := mem.Insert(dkCols, dkRow(99999, 200))
	if err != nil {
		t.Fatalf("Insert into CreateFile heap with every frame pinned: %v", err)
	}
	got, err := mem.Get(dkCols, rid)
	if err != nil {
		t.Fatalf("Get from CreateFile heap with every frame pinned: %v", err)
	}
	dkSameRow(t, "CreateFile row with every frame pinned", got, dkRow(99999, 200))
	got, err = mem.Get(dkCols, memRows[0].rid)
	if err != nil {
		t.Fatalf("Get from CreateFile heap with every frame pinned: %v", err)
	}
	dkSameRow(t, "first CreateFile row with every frame pinned", got, memRows[0].row)
	for _, h := range hs {
		h.Release()
	}
	dkPinned0(t, p, "releasing every handle")
	dkClose(t, p)
}

func TestLRUMemPoolResident(t *testing.T) {
	p := storage.NewMemPool()
	f := p.CreateFile()
	for k := 0; k < 40; k++ {
		dkAllocWrite(t, p, f, dkPage(k))
	}
	n, err := p.CreateNamed("n.heap", storage.Durable)
	if err != nil {
		t.Fatal(err)
	}
	s, err := p.CreateNamed("n.idx", storage.Scratch)
	if err != nil {
		t.Fatal(err)
	}
	for k := 0; k < 20; k++ {
		dkAllocWrite(t, p, n, dkPage(k))
		dkAllocWrite(t, p, s, dkPage(k))
	}
	for k := 0; k < 40; k++ {
		dkRead(t, p, f, storage.PageID(k))
	}
	if got := len(lrResidentSet(p, f, 40)); got != 40 {
		t.Fatalf("memory pool: %d of 40 CreateFile pages resident", got)
	}
	if got := len(lrResidentSet(p, n, 20)); got != 20 {
		t.Fatalf("memory pool: %d of 20 durable pages resident", got)
	}
	if got := len(lrResidentSet(p, s, 20)); got != 20 {
		t.Fatalf("memory pool: %d of 20 scratch pages resident", got)
	}
	for k := 0; k < 20; k++ {
		dkSame(t, fmt.Sprintf("memory pool page %d", k), dkRead(t, p, n, storage.PageID(k)), dkPage(k))
	}
}

func TestLRUDiskPoolCreateFilePagesResident(t *testing.T) {
	p := lrOpen(t, t.TempDir(), 8)
	m := p.CreateFile()
	d := dkCreate(t, p, "d.heap", storage.Durable)
	for k := 0; k < 30; k++ {
		dkAllocWrite(t, p, m, dkPage(k))
		dkAllocWrite(t, p, d, dkStamped(dkPage(k)))
	}
	if got := len(lrResidentSet(p, m, 30)); got != 30 {
		t.Fatalf("%d of 30 CreateFile pages resident", got)
	}
	if got := len(lrResidentSet(p, d, 30)); got != 8 {
		t.Fatalf("%d durable pages resident, want 8", got)
	}
	for k := 0; k < 30; k++ {
		dkSame(t, fmt.Sprintf("CreateFile page %d", k), dkRead(t, p, m, storage.PageID(k)), dkPage(k))
		dkSame(t, fmt.Sprintf("durable page %d", k), dkRead(t, p, d, storage.PageID(k)), dkStamped(dkPage(k)))
	}
	dkClose(t, p)
}

// --- DropFile with a bounded pool ------------------------------------------------------

func TestLRUDropFileFreesFrames(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	a := dkCreate(t, p, "a.heap", storage.Durable)
	for k := 0; k < 8; k++ {
		dkAllocWrite(t, p, a, dkStamped(dkPage(k)))
	}
	if err := p.DropFile(a); err != nil {
		t.Fatalf("DropFile: %v", err)
	}
	dkPinned0(t, p, "DropFile")
	b := dkCreate(t, p, "b.heap", storage.Durable)
	for k := 0; k < 12; k++ {
		dkAllocWrite(t, p, b, dkStamped(dkPage(50+k)))
	}
	for k := 0; k < 12; k++ {
		dkSame(t, fmt.Sprintf("b page %d", k), dkRead(t, p, b, storage.PageID(k)), dkStamped(dkPage(50+k)))
	}
	if got := dkNames(t, dir); !slices.Equal(got, []string{"b.heap"}) {
		t.Fatalf("directory holds %v, want [b.heap]", got)
	}
	dkClose(t, p)
}

// --- concurrency ------------------------------------------------------------------------

func TestLRUConcurrentGetAndScan(t *testing.T) {
	const frames = 16
	p := lrOpen(t, t.TempDir(), frames)
	h := lrDurableHeap(t, p, "c.heap")
	var rids []storage.RID
	var rows [][]value.Value
	for i := 0; dkNumPages(t, p, h.File()) < 500; i++ {
		n := 150 + i%100
		rids = append(rids, lrInsert(t, p, h, i, n))
		rows = append(rows, dkRow(i, n))
	}
	dkFlush(t, p, h.File())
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
					k := (i*7 + g*131) % len(rids)
					got, err := h.Get(dkCols, rids[k])
					if err != nil {
						report(fmt.Sprintf("goroutine %d: Get(%v): %v", g, rids[k], err))
						return
					}
					if !same(got, rows[k]) {
						report(fmt.Sprintf("goroutine %d: Get(%v) differs", g, rids[k]))
						return
					}
				}
				return
			}
			for pass := 0; pass < 2; pass++ {
				c := h.Scan(dkCols)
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
					if i >= len(rids) || rid != rids[i] || !same(row, rows[i]) {
						report(fmt.Sprintf("goroutine %d: Scan row %d (%v) differs", g, i, rid))
						return
					}
					i++
				}
				c.Close()
				if i != len(rids) {
					report(fmt.Sprintf("goroutine %d: Scan returned %d rows, want %d", g, i, len(rids)))
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	dkPinned0(t, p, "concurrent Get and Scan")
	lrAtMost(t, "concurrent Get and Scan", p, h.File(), dkNumPages(t, p, h.File()), frames)
	if s := p.Stats(); s.Evictions == 0 || s.Misses == 0 {
		t.Fatalf("Stats %+v: want misses and evictions", s)
	}
	dkClose(t, p)
}

// --- errors leave nothing pinned ---------------------------------------------------------

func TestLRUErrorsLeaveNothingPinned(t *testing.T) {
	dir := t.TempDir()
	dkDurableFile(t, dir, "e.heap", 12)
	lrFlipByte(t, filepath.Join(dir, "e.heap"), 11, 100)
	p := lrOpen(t, dir, 8)
	f := dkOpenNamed(t, p, "e.heap")
	for k := 0; k < 11; k++ {
		dkRead(t, p, f, storage.PageID(k))
	}
	err := dkFetchFails(t, p, f, 11, "corrupt page")
	if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("corrupt page: %v", err)
	}
	dkFetchFails(t, p, f, 12, "page out of range")
	// The pool still works after the errors.
	for k := 0; k < 11; k++ {
		dkRead(t, p, f, storage.PageID(k))
	}
	lrAtMost(t, "after errors", p, f, 12, 8)
	dkClose(t, p)
}
