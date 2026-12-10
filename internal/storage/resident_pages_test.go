package storage_test

import (
	"testing"

	"lusql/internal/storage"
)

// Step 64: Pool.ResidentPages, the number of pages of named files that are
// in a frame right now (Phase 7 conventions: buffer pool). It must agree with
// Resident page by page and never exceed the pool's frames.

// rpCount counts the resident pages among the first n[i] pages of files[i].
func rpCount(p *storage.Pool, files []storage.FileID, n []int) int {
	c := 0
	for i, f := range files {
		for id := 0; id < n[i]; id++ {
			if p.Resident(f, storage.PageID(id)) {
				c++
			}
		}
	}
	return c
}

func rpWant(t *testing.T, what string, p *storage.Pool, want int) {
	t.Helper()
	if got := p.ResidentPages(); got != want {
		t.Fatalf("%s: ResidentPages() = %d, want %d", what, got, want)
	}
}

func rpAlloc(t *testing.T, p *storage.Pool, f storage.FileID, k int) {
	t.Helper()
	for i := 0; i < k; i++ {
		h, err := p.Allocate(f)
		if err != nil {
			t.Fatalf("Allocate: %v", err)
		}
		h.Release()
	}
}

func TestResidentPagesCountsFramesUpToTheLimit(t *testing.T) {
	p := lrOpen(t, t.TempDir(), 8)
	defer p.Close()
	rpWant(t, "new pool", p, 0)

	a, err := p.CreateNamed("a.heap", storage.Durable)
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.CreateNamed("a.i.idx", storage.Scratch)
	if err != nil {
		t.Fatal(err)
	}
	rpWant(t, "two empty files", p, 0)

	files := []storage.FileID{a, b}
	n := []int{0, 0}
	step := func(what string, file, k, want int) {
		t.Helper()
		rpAlloc(t, p, files[file], k)
		n[file] += k
		rpWant(t, what, p, want)
		if c := rpCount(p, files, n); c != want {
			t.Fatalf("%s: Resident is true for %d pages, ResidentPages wants %d", what, c, want)
		}
	}
	step("3 durable pages", 0, 3, 3)
	step("plus 2 scratch pages", 1, 2, 5)
	step("plus 2 durable pages (7 of 8 frames)", 0, 2, 7)
	if ev := p.Stats().Evictions; ev != 0 {
		t.Fatalf("Evictions = %d before the pool is full", ev)
	}
	step("plus 1 page: exactly 8 frames", 0, 1, 8)
	if ev := p.Stats().Evictions; ev != 0 {
		t.Fatalf("Evictions = %d with exactly 8 pages", ev)
	}
	step("plus 1 page past the limit", 1, 1, 8)
	if ev := p.Stats().Evictions; ev != 1 {
		t.Fatalf("Evictions = %d after one page past the limit, want 1", ev)
	}
	step("plus 12 more pages", 0, 12, 8)
}

func TestResidentPagesCountsPinnedPages(t *testing.T) {
	p := lrOpen(t, t.TempDir(), 8)
	defer p.Close()
	f, err := p.CreateNamed("t.heap", storage.Durable)
	if err != nil {
		t.Fatal(err)
	}
	var hs []*storage.Handle
	for i := 0; i < 4; i++ {
		h, err := p.Allocate(f)
		if err != nil {
			t.Fatal(err)
		}
		hs = append(hs, h)
	}
	rpWant(t, "4 pinned pages", p, 4)
	for _, h := range hs {
		h.ReleaseClean()
	}
	rpWant(t, "4 released pages", p, 4)
}

func TestResidentPagesAfterDropFile(t *testing.T) {
	p := lrOpen(t, t.TempDir(), 8)
	defer p.Close()
	a, err := p.CreateNamed("a.heap", storage.Durable)
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.CreateNamed("b.heap", storage.Durable)
	if err != nil {
		t.Fatal(err)
	}
	rpAlloc(t, p, a, 2)
	rpAlloc(t, p, b, 3)
	rpWant(t, "5 pages in two files", p, 5)
	if err := p.DropFile(b); err != nil {
		t.Fatal(err)
	}
	rpWant(t, "after dropping the 3-page file", p, 2)
	rpAlloc(t, p, a, 6)
	rpWant(t, "8 pages of the remaining file", p, 8)
}

func TestResidentPagesReopenedFileIsReadLazily(t *testing.T) {
	dir := t.TempDir()
	p := lrOpen(t, dir, 8)
	f, err := p.CreateNamed("t.heap", storage.Durable)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		h, err := p.Allocate(f)
		if err != nil {
			t.Fatal(err)
		}
		copy(h.Data()[16:], lrPage(i)[16:])
		h.Release()
	}
	if err := p.FlushFile(f); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}

	p = lrOpen(t, dir, 8)
	defer p.Close()
	f, err = p.OpenNamed("t.heap")
	if err != nil {
		t.Fatal(err)
	}
	rpWant(t, "reopened file, nothing read", p, 0)
	h, err := p.Fetch(f, 1)
	if err != nil {
		t.Fatal(err)
	}
	h.ReleaseClean()
	rpWant(t, "one page fetched", p, 1)
	h, err = p.Fetch(f, 1)
	if err != nil {
		t.Fatal(err)
	}
	h.ReleaseClean()
	rpWant(t, "the same page fetched again", p, 1)
	h, err = p.Fetch(f, 2)
	if err != nil {
		t.Fatal(err)
	}
	h.ReleaseClean()
	rpWant(t, "a second page fetched", p, 2)
}
