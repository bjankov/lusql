package storage_test

import (
	"bytes"
	"fmt"
	"math/rand"
	"path/filepath"
	"testing"

	"lusql/internal/storage"
)

// Step 61: no holes in durable files (Phase 7 conventions, decided
// 2026-12-10). When the pool writes page n of a durable file whose on-disk
// copy holds m < n pages, it first writes pages m..n-1 from their frames,
// each counting in Writes; this needs no frame, and a pinned gap page is
// written as its bytes stand and stays pinned. Scratch and CreateFile files
// are unaffected. The order of the gap writes is unspecified. Helpers come
// from disk_test.go, lru_test.go and pagelsn_test.go.

// nhAlloc allocates the next page of f, fills it with dkPage(k) and returns
// the handle, still pinned.
func nhAlloc(t *testing.T, p *storage.Pool, f storage.FileID, k int) *storage.Handle {
	t.Helper()
	h, err := p.Allocate(f)
	if err != nil {
		t.Fatalf("Allocate page %d: %v", k, err)
	}
	if int(h.ID()) != k {
		t.Fatalf("Allocate: id %d, want %d", h.ID(), k)
	}
	copy(h.Data(), dkPage(k))
	return h
}

// nhTouch fetches each page and releases it (dirty), making it most
// recently used in turn.
func nhTouch(t *testing.T, p *storage.Pool, f storage.FileID, ids ...int) {
	t.Helper()
	for _, id := range ids {
		h, err := p.Fetch(f, storage.PageID(id))
		if err != nil {
			t.Fatalf("Fetch(%d): %v", id, err)
		}
		h.Release()
	}
	dkPinned0(t, p, "Fetch+Release")
}

// nhWantFile checks, through a new pool, that the durable file name in dir
// holds exactly n pages and that each page k passes its checksum and reads
// back as dkStamped(dkPage(k)).
func nhWantFile(t *testing.T, dir, name string, n int) {
	t.Helper()
	if got := dkSize(t, filepath.Join(dir, name)); got != int64(n)*storage.PageSize {
		t.Fatalf("%s is %d bytes, want %d (%d pages)", name, got, n*storage.PageSize, n)
	}
	p := lrOpen(t, dir, 8)
	defer p.Close()
	f := dkOpenNamed(t, p, name)
	if got := dkNumPages(t, p, f); got != n {
		t.Fatalf("NumPages = %d, want %d", got, n)
	}
	for k := 0; k < n; k++ {
		dkSame(t, fmt.Sprintf("page %d after a reopen", k), dkRead(t, p, f, storage.PageID(k)), dkStamped(dkPage(k)))
	}
}

func nhWrites(p *storage.Pool) uint64 { return p.Stats().Writes }

// TestNoHolesEvictionWritesGap is the acceptance scenario: page 7 is evicted
// from a file with no pages on disk, so pages 0-6 are written first.
func TestNoHolesEvictionWritesGap(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	f := dkCreate(t, p, "t.heap", storage.Durable)
	for k := 0; k < 8; k++ {
		nhAlloc(t, p, f, k).Release()
	}
	nhTouch(t, p, f, 0, 1, 2, 3, 4, 5, 6)
	before := p.Stats()
	h := nhAlloc(t, p, f, 8)
	h.Release()
	after := p.Stats()
	if got := after.Writes - before.Writes; got != 8 {
		t.Fatalf("Writes grew by %d, want 8 (pages 0-6, then page 7)", got)
	}
	if got := after.Evictions - before.Evictions; got != 1 {
		t.Fatalf("Evictions grew by %d, want 1", got)
	}
	if p.Resident(f, 7) {
		t.Fatalf("page 7 is still resident")
	}
	dkPinned0(t, p, "the 9th Allocate")
	dkClose(t, p) // no FlushFile
	nhWantFile(t, dir, "t.heap", 8)
}

// TestNoHolesPinnedGapPages: every gap page is pinned, and the eviction still
// succeeds without a free frame; the pins stay held.
func TestNoHolesPinnedGapPages(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	f := dkCreate(t, p, "t.heap", storage.Durable)
	var held []*storage.Handle
	for k := 0; k < 7; k++ {
		held = append(held, nhAlloc(t, p, f, k))
	}
	nhAlloc(t, p, f, 7).Release()
	w0 := nhWrites(p)
	h, err := p.Allocate(f)
	if err != nil {
		t.Fatalf("Allocate with pages 0-6 pinned and page 7 evictable: %v", err)
	}
	if got := nhWrites(p) - w0; got != 8 {
		t.Fatalf("Writes grew by %d, want 8", got)
	}
	if n := p.Pinned(); n != 8 {
		t.Fatalf("Pinned = %d, want 8 (7 held, 1 new)", n)
	}
	// The held pages are still usable through their handles.
	for k, hd := range held {
		if !bytes.Equal(hd.Data()[10:], dkPage(k)[10:]) {
			t.Fatalf("held page %d changed beyond its header", k)
		}
	}
	h.Release()
	for _, hd := range held {
		hd.ReleaseClean()
	}
	dkPinned0(t, p, "releasing every handle")
	dkClose(t, p)
	nhWantFile(t, dir, "t.heap", 8)
}

// TestNoHolesFromOnDiskLength: the gap starts at the length of the file on
// disk, here 3 pages written by a FlushFile before a reopen.
func TestNoHolesFromOnDiskLength(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	f := dkCreate(t, p, "t.heap", storage.Durable)
	for k := 0; k < 3; k++ {
		nhAlloc(t, p, f, k).Release()
	}
	dkFlush(t, p, f)
	dkClose(t, p)

	p = lrOpen(t, dir, 8)
	f = dkOpenNamed(t, p, "t.heap")
	for k := 3; k < 11; k++ {
		nhAlloc(t, p, f, k).Release()
	}
	nhTouch(t, p, f, 3, 4, 5, 6, 7, 8, 9)
	w0 := nhWrites(p)
	nhAlloc(t, p, f, 11).Release() // evicts page 10
	if got := nhWrites(p) - w0; got != 8 {
		t.Fatalf("Writes grew by %d, want 8 (pages 3-9, then page 10)", got)
	}
	dkPinned0(t, p, "Allocate")
	dkClose(t, p)
	nhWantFile(t, dir, "t.heap", 11)
}

// TestNoHolesGapCountsOnce: once the gap is written, the file on disk is
// longer, and evicting the page after it writes only that page.
func TestNoHolesGapCountsOnce(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	f := dkCreate(t, p, "t.heap", storage.Durable)
	for k := 0; k < 8; k++ {
		nhAlloc(t, p, f, k).Release()
	}
	nhTouch(t, p, f, 0, 1, 2, 3, 4, 5, 6)
	nhAlloc(t, p, f, 8).Release() // evicts page 7 after writing 0-6
	nhTouch(t, p, f, 0, 1, 2, 3, 4, 5, 6)
	w0 := nhWrites(p)
	nhAlloc(t, p, f, 9).Release() // evicts page 8: the file holds 0-7
	if got := nhWrites(p) - w0; got != 1 {
		t.Fatalf("Writes grew by %d, want 1 (page 8 only)", got)
	}
	dkClose(t, p)
	nhWantFile(t, dir, "t.heap", 9)
}

// TestNoHolesScratchUnaffected: a scratch file writes only the evicted page.
func TestNoHolesScratchUnaffected(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	defer p.Close()
	f := dkCreate(t, p, "t.idx", storage.Scratch)
	for k := 0; k < 8; k++ {
		nhAlloc(t, p, f, k).Release()
	}
	nhTouch(t, p, f, 0, 1, 2, 3, 4, 5, 6)
	w0 := nhWrites(p)
	nhAlloc(t, p, f, 8).Release()
	if got := nhWrites(p) - w0; got != 1 {
		t.Fatalf("scratch: Writes grew by %d, want 1", got)
	}
	for k := 0; k <= 8; k++ {
		dkSame(t, fmt.Sprintf("scratch page %d", k), dkRead(t, p, f, storage.PageID(k)), dkPage(k))
	}
}

// TestNoHolesRandom: seeded random Allocates, Fetches and Releases, ending
// with Close and no FlushFile; the file reopens and every page fetches, and
// each holds bytes that page held at some time.
func TestNoHolesRandom(t *testing.T) {
	for seed := int64(1); seed <= 40; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			nhRandomRun(t, seed)
		})
	}
}

func nhRandomRun(t *testing.T, seed int64) {
	dir := t.TempDir()
	rng := rand.New(rand.NewSource(seed))
	p := lrOpen(t, dir, 8)
	f := dkCreate(t, p, "t.heap", storage.Durable)
	var versions [][][]byte // each page's contents over time
	var held []*storage.Handle
	write := func(h *storage.Handle) {
		buf := h.Data()
		rng.Read(buf)
		versions[h.ID()] = append(versions[h.ID()], bytes.Clone(buf))
	}
	ops := 100 + rng.Intn(300)
	for i := 0; i < ops; i++ {
		r := rng.Intn(100)
		switch {
		case len(held) > 0 && (r < 35 || len(held) >= 6):
			j := rng.Intn(len(held))
			if rng.Intn(2) == 0 {
				held[j].Release()
			} else {
				held[j].ReleaseClean()
			}
			held = append(held[:j], held[j+1:]...)
		case r < 65 || len(versions) == 0:
			h, err := p.Allocate(f)
			if err != nil {
				t.Fatalf("op %d: Allocate with %d pins held: %v", i, len(held), err)
			}
			versions = append(versions, [][]byte{make([]byte, storage.PageSize)})
			if rng.Intn(4) != 0 {
				write(h)
			}
			held = append(held, h)
		default:
			id := rng.Intn(len(versions))
			h, err := p.Fetch(f, storage.PageID(id))
			if err != nil {
				t.Fatalf("op %d: Fetch(%d) with %d pins held: %v", i, id, len(held), err)
			}
			if rng.Intn(2) == 0 {
				write(h)
			}
			held = append(held, h)
		}
	}
	for _, h := range held {
		h.Release()
	}
	dkPinned0(t, p, "releasing every handle")
	dkClose(t, p) // no FlushFile

	q := lrOpen(t, dir, 8)
	defer q.Close()
	g := dkOpenNamed(t, q, "t.heap")
	n := dkNumPages(t, q, g)
	if n > len(versions) {
		t.Fatalf("NumPages = %d after allocating %d pages", n, len(versions))
	}
	for id := 0; id < n; id++ {
		got := dkRead(t, q, g, storage.PageID(id))
		found := false
		for _, v := range versions[id] {
			if bytes.Equal(got[:4], v[:4]) && bytes.Equal(got[10:], v[10:]) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("page %d holds bytes it never held", id)
		}
	}
}
