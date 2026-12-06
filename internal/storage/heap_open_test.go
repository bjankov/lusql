package storage_test

import (
	"errors"
	"fmt"
	"math/rand"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 15: OpenHeap opens an existing heap file and rebuilds its free-page
// list from page markers alone (D-40, D-22, D-17, D-46). Helpers shared with
// heap_test.go, overflow_test.go, heap_free_test.go, heap_update_test.go and
// heap_delete_test.go.
//
// The original heap is never used after its file is reopened (using both on
// one file is undefined): its results are captured first, or a twin heap on a
// second pool, built by the same operations, stands in for it.

// --- helpers ----------------------------------------------------------------

// opOpen reopens file f of p and checks it succeeds with no pin, names f and
// leaves NumPages unchanged.
func opOpen(t *testing.T, p *storage.Pool, f storage.FileID) *storage.Heap {
	t.Helper()
	before, err := p.NumPages(f)
	if err != nil {
		t.Fatalf("test bug: NumPages(%d): %v", f, err)
	}
	h, err := storage.OpenHeap(p, f)
	heapPinned0(t, p, fmt.Sprintf("OpenHeap(%d)", f))
	if err != nil {
		t.Fatalf("OpenHeap(%d): %v", f, err)
	}
	if h == nil {
		t.Fatalf("OpenHeap(%d): nil heap", f)
	}
	if h.File() != f {
		t.Fatalf("OpenHeap(%d).File() = %d", f, h.File())
	}
	if n := heapPages(t, p, h); n != before {
		t.Fatalf("OpenHeap(%d) changed NumPages from %d to %d", f, before, n)
	}
	return h
}

// opOpenFails checks OpenHeap(p, f) returns a *dberr.ExecError with no pin and,
// if f exists, NumPages unchanged.
func opOpenFails(t *testing.T, p *storage.Pool, f storage.FileID, what string) {
	t.Helper()
	before, beforeErr := p.NumPages(f)
	_, err := storage.OpenHeap(p, f)
	heapWantErr[*dberr.ExecError](t, fmt.Sprintf("%s: OpenHeap(%d)", what, f), err)
	heapPinned0(t, p, what+": failed OpenHeap")
	if beforeErr == nil {
		n, err := p.NumPages(f)
		if err != nil {
			t.Fatalf("%s: NumPages after failed OpenHeap: %v", what, err)
		}
		if n != before {
			t.Fatalf("%s: failed OpenHeap changed NumPages from %d to %d", what, before, n)
		}
	}
}

// opKind names the D-46 kind of err ("" for nil).
func opKind(err error) string {
	if err == nil {
		return ""
	}
	var ee *dberr.ExecError
	var te *dberr.TypeError
	switch {
	case errors.As(err, &ee):
		return "ExecError"
	case errors.As(err, &te):
		return "TypeError"
	default:
		return fmt.Sprintf("other %T", err)
	}
}

// opRead is the result of Get and Locate at one RID.
type opRead struct {
	rid    storage.RID
	row    []value.Value
	getErr string
	loc    storage.RID
	locErr string
}

// opSnapshot is everything a reader can see of a heap.
type opSnapshot struct {
	pages int
	reads []opRead
	scan  []heapEntry
}

// opProbe reads h: Get and Locate at every slot of every page plus a few past
// each page's last slot, and at a page past the end; then a full scan.
func opProbe(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind) opSnapshot {
	t.Helper()
	s := opSnapshot{pages: heapPages(t, p, h)}
	for id := 0; id <= s.pages; id++ {
		slots := 3
		if id < s.pages {
			if pg, err := storage.LoadSlottedPage(updPageBytes(t, p, h, storage.PageID(id))); err == nil {
				slots = pg.SlotCount() + 2
			}
		}
		for slot := 0; slot < slots; slot++ {
			rid := storage.RID{Page: storage.PageID(id), Slot: storage.SlotID(slot)}
			r := opRead{rid: rid}
			row, err := h.Get(cols, rid)
			heapPinned0(t, p, fmt.Sprintf("Get(%v)", rid))
			r.row, r.getErr = row, opKind(err)
			if err != nil {
				r.row = nil
			}
			loc, err := h.Locate(rid)
			heapPinned0(t, p, fmt.Sprintf("Locate(%v)", rid))
			r.loc, r.locErr = loc, opKind(err)
			if err != nil {
				r.loc = storage.RID{}
			}
			s.reads = append(s.reads, r)
		}
	}
	s.scan = heapScanAll(t, p, h, cols)
	return s
}

func opWantSame(t *testing.T, what string, got, want opSnapshot) {
	t.Helper()
	if got.pages != want.pages {
		t.Fatalf("%s: NumPages = %d, want %d", what, got.pages, want.pages)
	}
	if len(got.reads) != len(want.reads) {
		t.Fatalf("%s: probed %d RIDs, want %d", what, len(got.reads), len(want.reads))
	}
	for i, w := range want.reads {
		g := got.reads[i]
		if g.getErr != w.getErr {
			t.Fatalf("%s: Get(%v) error kind %q, want %q", what, w.rid, g.getErr, w.getErr)
		}
		heapWantRow(t, fmt.Sprintf("%s: Get(%v)", what, w.rid), g.row, w.row)
		if g.locErr != w.locErr {
			t.Fatalf("%s: Locate(%v) error kind %q, want %q", what, w.rid, g.locErr, w.locErr)
		}
		if g.loc != w.loc {
			t.Fatalf("%s: Locate(%v) = %v, want %v", what, w.rid, g.loc, w.loc)
		}
	}
	heapWantEntries(t, what+": scan", got.scan, want.scan)
}

// opTwin runs the same operations on heap a (never reopened) and heap b (on
// its own pool, reopened with OpenHeap when asked), comparing RIDs, error
// kinds and NumPages after each one. m is the expected content of both.
type opTwin struct {
	pa, pb *storage.Pool
	a, b   *storage.Heap
	m      *ovModel
	live   []storage.RID
	dead   []storage.RID
}

func opNewTwin(t *testing.T, cols []value.Kind) *opTwin {
	t.Helper()
	pa, a := heapNew(t)
	pb, b := heapNew(t)
	return &opTwin{pa: pa, pb: pb, a: a, b: b, m: ovNewModel(cols, nil)}
}

func (w *opTwin) samePages(t *testing.T, what string) {
	t.Helper()
	if na, nb := heapPages(t, w.pa, w.a), heapPages(t, w.pb, w.b); na != nb {
		t.Fatalf("%s: NumPages = %d on the reopened heap, %d on the twin", what, nb, na)
	}
}

func (w *opTwin) reopen(t *testing.T) {
	t.Helper()
	w.b = opOpen(t, w.pb, w.b.File())
	w.samePages(t, "after OpenHeap")
}

func (w *opTwin) insert(t *testing.T, row []value.Value) (storage.RID, error) {
	t.Helper()
	what := fmt.Sprintf("Insert(%s)", heapShow(row))
	ra, ea := w.a.Insert(w.m.cols, row)
	heapPinned0(t, w.pa, what)
	rb, eb := w.b.Insert(w.m.cols, row)
	heapPinned0(t, w.pb, what)
	if opKind(ea) != opKind(eb) {
		t.Fatalf("%s: error %v on the reopened heap, %v on the twin", what, eb, ea)
	}
	if ea == nil {
		if ra != rb {
			t.Fatalf("%s: RID %v on the reopened heap, %v on the twin", what, rb, ra)
		}
		w.m.add(ra, row)
		w.live = append(w.live, ra)
	}
	w.samePages(t, what)
	return ra, ea
}

func (w *opTwin) update(t *testing.T, rid storage.RID, row []value.Value) error {
	t.Helper()
	what := fmt.Sprintf("Update(%v, %s)", rid, heapShow(row))
	ea := w.a.Update(w.m.cols, rid, row)
	heapPinned0(t, w.pa, what)
	eb := w.b.Update(w.m.cols, rid, row)
	heapPinned0(t, w.pb, what)
	if opKind(ea) != opKind(eb) {
		t.Fatalf("%s: error %v on the reopened heap, %v on the twin", what, eb, ea)
	}
	if ea == nil {
		w.m.add(rid, row)
		la, lb := updLocate(t, w.pa, w.a, rid), updLocate(t, w.pb, w.b, rid)
		if la != lb {
			t.Fatalf("%s: Locate = %v on the reopened heap, %v on the twin", what, lb, la)
		}
	}
	w.samePages(t, what)
	return ea
}

func (w *opTwin) del(t *testing.T, rid storage.RID) error {
	t.Helper()
	what := fmt.Sprintf("Delete(%v)", rid)
	ea := w.a.Delete(rid)
	heapPinned0(t, w.pa, what)
	eb := w.b.Delete(rid)
	heapPinned0(t, w.pb, what)
	if opKind(ea) != opKind(eb) {
		t.Fatalf("%s: error %v on the reopened heap, %v on the twin", what, eb, ea)
	}
	if ea == nil {
		delete(w.m.rows, rid)
		for i, r := range w.live {
			if r == rid {
				w.live = append(w.live[:i], w.live[i+1:]...)
				break
			}
		}
		w.dead = append(w.dead, rid)
	}
	w.samePages(t, what)
	return ea
}

// check compares both heaps with the model and with each other.
func (w *opTwin) check(t *testing.T, when string) {
	t.Helper()
	w.m.check(t, w.pa, w.a, when+" (twin)")
	w.m.check(t, w.pb, w.b, when+" (reopened)")
	opWantSame(t, when+": reopened vs twin", opProbe(t, w.pb, w.b, w.m.cols), opProbe(t, w.pa, w.a, w.m.cols))
}

// opWideIT2 is the widest [INTEGER, TEXT, TEXT] row with nothing spilled
// (two 256-byte values), so a few fill a slotted page.
func opWideIT2(seed int) []value.Value {
	return []value.Value{value.Int(int64(seed)), value.Text(ovBytes(seed, 256)), value.Text(ovBytes(seed+1, 256))}
}

// --- acceptance 1: unknown or dropped file ---------------------------------------

func TestOpenHeapUnknownFile(t *testing.T) {
	t.Run("empty pool", func(t *testing.T) {
		p := storage.NewMemPool()
		opOpenFails(t, p, 0, "no files")
		opOpenFails(t, p, 1, "no files")
	})
	t.Run("ids past the last file", func(t *testing.T) {
		p := storage.NewMemPool()
		a := p.CreateFile()
		b := p.CreateFile()
		opOpenFails(t, p, b+1, "next id")
		opOpenFails(t, p, b+100, "far id")
		opOpenFails(t, p, storage.FileID(^uint32(0)), "max id")
		opOpen(t, p, a)
		opOpen(t, p, b)
	})
	t.Run("dropped empty file", func(t *testing.T) {
		p := storage.NewMemPool()
		f := p.CreateFile()
		if err := p.DropFile(f); err != nil {
			t.Fatalf("DropFile: %v", err)
		}
		opOpenFails(t, p, f, "dropped")
	})
	t.Run("dropped heap file with rows and overflow pages", func(t *testing.T) {
		p, h := heapNew(t)
		other := heapOn(t, p)
		heapInsert(t, p, h, heapIT, ovRow(1, "a"))
		heapInsert(t, p, h, heapIT, ovRow(2, ovBytes(2, fpMax(2))))
		heapInsert(t, p, other, heapIT, ovRow(3, "keep"))
		if err := p.DropFile(h.File()); err != nil {
			t.Fatalf("DropFile: %v", err)
		}
		opOpenFails(t, p, h.File(), "dropped heap")
		// The other file is untouched and still opens.
		r := opOpen(t, p, other.File())
		heapWantEntries(t, "other heap", heapScanAll(t, p, r, heapIT), []heapEntry{{storage.RID{}, ovRow(3, "keep")}})
	})
}

// --- acceptance 2: a file with 0 pages ----------------------------------------------

func TestOpenHeapZeroPages(t *testing.T) {
	for _, how := range []string{"CreateFile", "NewHeap never used"} {
		t.Run(how, func(t *testing.T) {
			p := storage.NewMemPool()
			var f storage.FileID
			if how == "CreateFile" {
				p.CreateFile() // so f is not file 0
				f = p.CreateFile()
			} else {
				f = heapOn(t, p).File()
			}
			h := opOpen(t, p, f)
			if n := heapPages(t, p, h); n != 0 {
				t.Fatalf("NumPages = %d, want 0", n)
			}
			if es := heapScanAll(t, p, h, heapIT); len(es) != 0 {
				t.Fatalf("scan of an empty heap returned %d rows", len(es))
			}
			updGetFails(t, p, h, heapIT, storage.RID{})
			updLocateFails(t, p, h, storage.RID{})
			if n := heapPages(t, p, h); n != 0 {
				t.Fatalf("NumPages after reads = %d, want 0", n)
			}
			r0 := heapInsert(t, p, h, heapIT, ovRow(1, "first"))
			if r0 != (storage.RID{Page: 0, Slot: 0}) {
				t.Fatalf("first Insert = %v, want {0 0}", r0)
			}
			r1 := heapInsert(t, p, h, heapIT, ovRow(2, "second"))
			if r1 != (storage.RID{Page: 0, Slot: 1}) {
				t.Fatalf("second Insert = %v, want {0 1}", r1)
			}
			if n := heapPages(t, p, h); n != 1 {
				t.Fatalf("NumPages after two small Inserts = %d, want 1", n)
			}
			heapWantEntries(t, "scan", heapScanAll(t, p, h, heapIT), []heapEntry{{r0, ovRow(1, "first")}, {r1, ovRow(2, "second")}})
		})
	}
	t.Run("first Insert spills", func(t *testing.T) {
		p := storage.NewMemPool()
		h := opOpen(t, p, p.CreateFile())
		m := ovNewModel(heapIT, nil)
		r := fpIns(t, p, h, m, ovRow(1, ovBytes(1, fpMax(2))))
		if r != (storage.RID{}) {
			t.Fatalf("first Insert = %v, want {0 0}", r)
		}
		fpWantPages(t, p, h, 3, "first Insert with 2 overflow pages")
		m.check(t, p, h, "after Insert")
	})
}

// --- acceptance 3: reads on the reopened heap match the original ------------------------

// opBuild runs a fixed history on h: packed page 0, forwarding updates
// (spilled and not), deletes of spilled, forwarded and plain rows, chains
// freed by Update, a deleted slot reused, and rows on a page that was a free
// page. It returns the model.
func opBuild(t *testing.T, p *storage.Pool, h *storage.Heap) *ovModel {
	t.Helper()
	es := updPack(t, p, h, ovIT2, func(i int) []value.Value {
		return []value.Value{value.Int(int64(i)), value.Text(ovBytes(i, 90)), value.Null()}
	})
	m := ovNewModel(ovIT2, es)
	// Forward one row unspilled and one spilled off the packed page 0.
	fpUpd(t, p, h, m, es[2].rid, []value.Value{value.Int(902), value.Text(ovBytes(902, 250)), value.Text(ovBytes(903, 250))})
	fpUpd(t, p, h, m, es[5].rid, []value.Value{value.Int(905), value.Text(ovBytes(905, fpMax(2))), value.Text(ovBytes(906, 200))})
	for _, i := range []int{2, 5} {
		if loc := updLocate(t, p, h, es[i].rid); loc.Page == es[i].rid.Page {
			t.Fatalf("test bug: row %v not forwarded (Locate %v)", es[i].rid, loc)
		}
	}
	a := fpIns(t, p, h, m, []value.Value{value.Int(1000), value.Text(ovHeaderCopies(t, 1000, fpMax(3))), value.Null()})
	b := fpIns(t, p, h, m, []value.Value{value.Int(1001), value.Text(ovBytes(1001, fpMin(2))), value.Text(ovAllBytes(1002, fpMax(1)))})
	c := fpIns(t, p, h, m, []value.Value{value.Int(1003), value.Text(ovBytes(1003, fpMax(2))), value.Null()})
	fpIns(t, p, h, m, []value.Value{value.Int(1004), value.Text(ovBytes(1004, 300)), value.Null()})
	// Free chains out of order: by Delete (b, then the forwarded es[5]) and
	// by Update to short (c).
	fpDel(t, p, h, m, b)
	fpDel(t, p, h, m, es[5].rid)
	fpUpd(t, p, h, m, c, []value.Value{value.Int(1003), value.Text("short now"), value.Null()})
	fpDel(t, p, h, m, es[7].rid)
	fpDel(t, p, h, m, es[8].rid)
	// A deleted slot on page 0 reused.
	fpIns(t, p, h, m, []value.Value{value.Int(1005), value.Text("reuse"), value.Null()})
	// Rows until one needs a new slotted page, which takes the lowest free
	// page.
	free := fpNotSlotted(t, p, h, "before the new slotted page")
	slotted := heapPages(t, p, h) - len(free)
	for i := 0; ; i++ {
		w := fpIns(t, p, h, m, opWideIT2(1006+2*i))
		if heapPages(t, p, h)-len(fpNotSlotted(t, p, h, "filling")) > slotted {
			if len(free) == 0 || w.Page != free[0] {
				t.Fatalf("test bug: new slotted page at %v, free pages %v", w, free)
			}
			break
		}
		if i > 100 {
			t.Fatalf("test bug: no new slotted page")
		}
	}
	_ = a
	m.check(t, p, h, "after building")
	if got := len(fpNotSlotted(t, p, h, "after building")); got < 6 {
		t.Fatalf("test bug: only %d non-slotted pages", got)
	}
	return m
}

func TestOpenHeapReadsMatchOriginal(t *testing.T) {
	p, h := heapNew(t)
	m := opBuild(t, p, h)
	want := opProbe(t, p, h, ovIT2)
	r := opOpen(t, p, h.File())
	opWantSame(t, "reopened", opProbe(t, p, r, ovIT2), want)
	m.check(t, p, r, "reopened")
	// Opening the file again gives the same reads once more.
	r2 := opOpen(t, p, h.File())
	opWantSame(t, "reopened twice", opProbe(t, p, r2, ovIT2), want)
}

func TestOpenHeapReadsAfterEveryRowDeleted(t *testing.T) {
	p, h := heapNew(t)
	m := opBuild(t, p, h)
	for _, e := range m.entries() {
		fpDel(t, p, h, m, e.rid)
	}
	want := opProbe(t, p, h, ovIT2)
	if len(want.scan) != 0 {
		t.Fatalf("test bug: %d rows left", len(want.scan))
	}
	r := opOpen(t, p, h.File())
	opWantSame(t, "reopened", opProbe(t, p, r, ovIT2), want)
}

func TestOpenHeapReadsWithMixedHeapsOnOnePool(t *testing.T) {
	// Another heap's pages in the same pool must not leak into the reopened one.
	p := storage.NewMemPool()
	a, b := heapOn(t, p), heapOn(t, p)
	ma, mb := ovNewModel(heapIT, nil), ovNewModel(heapIT, nil)
	for i := 0; i < 6; i++ {
		fpIns(t, p, a, ma, ovRow(i, ovBytes(i, fpMax(1+i%3))))
		fpIns(t, p, b, mb, ovRow(100+i, ovBytes(100+i, 100)))
	}
	fpDel(t, p, a, ma, storage.RID{Page: 0, Slot: 1})
	wantA := opProbe(t, p, a, heapIT)
	wantB := opProbe(t, p, b, heapIT)
	ra := opOpen(t, p, a.File())
	opWantSame(t, "reopened a", opProbe(t, p, ra, heapIT), wantA)
	opWantSame(t, "b after reopening a", opProbe(t, p, b, heapIT), wantB)
}

// --- acceptance 4: the free-page list is rebuilt exactly -------------------------------

// The twin and the reopened heap must then agree on every further RID, error
// and NumPages.

func TestOpenHeapTwinAfterBuild(t *testing.T) {
	w := opNewTwin(t, ovIT2)
	w.m = opBuild(t, w.pa, w.a)
	opBuild(t, w.pb, w.b)
	w.reopen(t)
	w.check(t, "after reopen")
	// New slotted pages first take the free pages, lowest first, then grow
	// the file.
	for i := 0; i < 40; i++ {
		w.insert(t, opWideIT2(2000+2*i))
	}
	w.check(t, "after wide Inserts")
	// Chains, which need free pages and then new ones.
	w.insert(t, []value.Value{value.Int(3000), value.Text(ovBytes(3000, fpMax(3))), value.Null()})
	w.insert(t, []value.Value{value.Int(3001), value.Text(ovBytes(3001, fpMin(1))), value.Text(ovBytes(3002, fpMax(2)))})
	w.check(t, "after spilled Inserts")
}

func TestOpenHeapTwinFreeListOrder(t *testing.T) {
	// Two 3-page chains on page 0, freed in either order; after reopening, a
	// new slotted page must take the lowest free page and the rest go to
	// chains before the file grows.
	for _, order := range []string{"first freed first", "second freed first"} {
		for _, then := range []string{"wide first", "chain first"} {
			t.Run(order+", "+then, func(t *testing.T) {
				w := opNewTwin(t, fpT16)
				x, _ := w.insert(t, fpLong(1, fpMax(3)))
				y, _ := w.insert(t, fpLong(2, fpMax(3)))
				w.insert(t, fpShort16(3))
				if order == "first freed first" {
					w.del(t, x)
					w.del(t, y)
				} else {
					w.del(t, y)
					w.del(t, x)
				}
				free := fpNotSlotted(t, w.pb, w.b, "before reopen")
				if len(free) != 6 {
					t.Fatalf("test bug: %d free pages, want 6", len(free))
				}
				n := heapPages(t, w.pb, w.b)
				w.reopen(t)
				wide := fpWide(t, 4, storage.MaxRowSize)
				if then == "chain first" {
					w.insert(t, fpLong(5, fpMax(2)))
					fpWantPages(t, w.pb, w.b, n, "chain of 2 after reopen")
				}
				rid, _ := w.insert(t, wide)
				if then == "wide first" && rid.Page != free[0] {
					t.Fatalf("wide row after reopen at %v, want page %d (lowest free page of %v)", rid, free[0], free)
				}
				fpWantPages(t, w.pb, w.b, n, "wide row after reopen")
				left := 5
				if then == "chain first" {
					left = 3
				}
				w.insert(t, fpLong(6, fpMax(left)))
				fpWantPages(t, w.pb, w.b, n, "chain using every free page left")
				w.insert(t, fpLong(7, fpMin(1)))
				fpWantPages(t, w.pb, w.b, n+1, "chain needing one page more")
				w.check(t, "end")
			})
		}
	}
}

func TestOpenHeapTwinNoFreePages(t *testing.T) {
	// Overflow pages that are still in use are not free pages.
	w := opNewTwin(t, heapIT)
	w.insert(t, ovRow(1, ovBytes(1, fpMax(3))))
	w.insert(t, ovRow(2, "short"))
	n := heapPages(t, w.pb, w.b)
	w.reopen(t)
	w.insert(t, ovRow(3, ovBytes(3, fpMax(2))))
	fpWantPages(t, w.pb, w.b, n+2, "chain of 2 with no free pages")
	w.check(t, "end")
}

func TestOpenHeapTwinFreedAfterReopen(t *testing.T) {
	// Rows spilled before the reopen are freed after it; their pages are then
	// reused like any free page.
	w := opNewTwin(t, ovIT2)
	x, _ := w.insert(t, []value.Value{value.Int(1), value.Text(ovBytes(1, fpMax(3))), value.Null()})
	y, _ := w.insert(t, []value.Value{value.Int(2), value.Text(ovBytes(2, fpMax(1))), value.Text(ovBytes(3, fpMax(1)))})
	w.insert(t, []value.Value{value.Int(4), value.Text("c"), value.Null()})
	w.del(t, x)
	w.reopen(t)
	w.update(t, y, []value.Value{value.Int(2), value.Null(), value.Text(ovBytes(3, fpMax(1)))})
	w.del(t, x) // already deleted: an error on both
	n := heapPages(t, w.pb, w.b)
	w.insert(t, []value.Value{value.Int(5), value.Text(ovBytes(5, fpMax(4))), value.Null()})
	fpWantPages(t, w.pb, w.b, n, "chain of 4 into 4 free pages")
	w.insert(t, opWideIT2(6))
	w.insert(t, opWideIT2(8))
	w.check(t, "end")
}

func TestOpenHeapTwinFailedCallsAfterReopen(t *testing.T) {
	w := opNewTwin(t, ovIT2)
	w.m = opBuild(t, w.pa, w.a)
	opBuild(t, w.pb, w.b)
	w.reopen(t)
	free := fpNotSlotted(t, w.pb, w.b, "after reopen")
	n := heapPages(t, w.pb, w.b)
	long := []value.Value{value.Int(1), value.Text(ovBytes(1, fpMax(2))), value.Text(ovBytes(2, fpMax(1)))}
	for _, bc := range ovBadRows() {
		if _, err := w.insert(t, bc.row); err == nil {
			t.Fatalf("Insert(%s) succeeded", bc.name)
		}
		if err := w.update(t, storage.RID{Page: 0, Slot: 0}, bc.row); err == nil {
			t.Fatalf("Update(%s) succeeded", bc.name)
		}
	}
	for _, rid := range []storage.RID{
		{Page: storage.PageID(n), Slot: 0},
		{Page: free[0], Slot: 0},
		{Page: 0, Slot: storage.SlotID(updSlotCount(t, w.pb, w.b, 0))},
	} {
		if err := w.update(t, rid, long); err == nil {
			t.Fatalf("Update(%v) succeeded", rid)
		}
		if err := w.del(t, rid); err == nil {
			t.Fatalf("Delete(%v) succeeded", rid)
		}
	}
	fpWantPages(t, w.pb, w.b, n, "after failed calls")
	// Which of the non-slotted pages are free is the twin's to say.
	w.insert(t, []value.Value{value.Int(9), value.Text(ovBytes(9, fpMax(len(free)))), value.Null()})
	w.insert(t, []value.Value{value.Int(10), value.Text(ovBytes(10, fpMin(1))), value.Null()})
	w.check(t, "end")
}

// opRandomRun drives the twin with a random sequence, reopening b every
// reopenEvery operations.
func opRandomRun(t *testing.T, seed int64, ops, reopenEvery int) {
	rng := rand.New(rand.NewSource(seed))
	w := opNewTwin(t, ovIT2)
	reopens := 0
	for op := 0; op < ops; op++ {
		if op%reopenEvery == reopenEvery-1 {
			w.reopen(t)
			reopens++
		}
		r := rng.Intn(100)
		switch {
		case r < 35 || len(w.live) == 0:
			w.insert(t, ovRandRow(rng, op))
		case r < 42:
			w.insert(t, opWideIT2(op))
		case r < 68:
			rid := w.live[rng.Intn(len(w.live))]
			if err := w.update(t, rid, ovRandRow(rng, op)); err != nil {
				t.Fatalf("op %d: Update(%v) of a live row: %v", op, rid, err)
			}
		case r < 90:
			rid := w.live[rng.Intn(len(w.live))]
			if err := w.del(t, rid); err != nil {
				t.Fatalf("op %d: Delete(%v) of a live row: %v", op, rid, err)
			}
		case r < 94 && len(w.dead) > 0:
			rid := w.dead[rng.Intn(len(w.dead))]
			if _, ok := w.m.rows[rid]; !ok {
				w.del(t, rid)
				w.update(t, rid, []value.Value{value.Int(1), value.Text(ovBytes(op, fpMax(2))), value.Null()})
			}
		case r < 97:
			rid := w.live[rng.Intn(len(w.live))]
			w.update(t, rid, []value.Value{value.Text("x"), value.Text(ovBytes(op, fpMax(2))), value.Null()})
		default:
			w.insert(t, []value.Value{value.Int(1), value.Text(ovBytes(op, fpMax(2))), value.Int(2)})
		}
		if op%250 == 249 {
			w.check(t, fmt.Sprintf("seed %d op %d", seed, op))
		}
	}
	if reopens == 0 {
		t.Fatalf("test bug: never reopened")
	}
	w.check(t, fmt.Sprintf("seed %d end", seed))
	// Free everything, reopen, and refill: the free pages are all found.
	for _, rid := range append([]storage.RID(nil), w.live...) {
		w.del(t, rid)
	}
	w.reopen(t)
	n := heapPages(t, w.pb, w.b)
	f := len(fpNotSlotted(t, w.pb, w.b, "after deleting every row"))
	if f < 3 {
		t.Fatalf("test bug: only %d non-slotted pages", f)
	}
	w.insert(t, []value.Value{value.Int(1), value.Text(ovBytes(1, fpMax(f-1))), value.Null()})
	w.insert(t, []value.Value{value.Int(2), value.Null(), value.Text(ovBytes(2, fpMin(1)))})
	fpWantPages(t, w.pb, w.b, n, "chains using every free page")
	w.insert(t, []value.Value{value.Int(3), value.Text(ovBytes(3, fpMin(1))), value.Null()})
	fpWantPages(t, w.pb, w.b, n+1, "chain needing one page more")
	w.check(t, "after refilling")
}

func TestOpenHeapTwinRandom(t *testing.T) {
	cases := []struct {
		seed        int64
		ops, reopen int
	}{
		{15, 1200, 400},
		{2028, 1500, 97},
		{7, 600, 1},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("seed %d reopen every %d", c.seed, c.reopen), func(t *testing.T) {
			opRandomRun(t, c.seed, c.ops, c.reopen)
		})
	}
}

// --- acceptance 5: a page of no known kind ---------------------------------------------

// opFill overwrites every byte of page id of f with b.
func opFill(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID, b byte) {
	t.Helper()
	hd, err := p.Fetch(f, id)
	if err != nil {
		t.Fatalf("Fetch(%d, %d): %v", f, id, err)
	}
	buf := hd.Data()
	for i := range buf {
		buf[i] = b
	}
	hd.Release()
}

// opAllocRaw appends a page to f and, unless fill is 0, fills it with fill.
func opAllocRaw(t *testing.T, p *storage.Pool, f storage.FileID, fill byte) storage.PageID {
	t.Helper()
	hd, err := p.Allocate(f)
	if err != nil {
		t.Fatalf("Allocate(%d): %v", f, err)
	}
	id := hd.ID()
	if fill != 0 {
		buf := hd.Data()
		for i := range buf {
			buf[i] = fill
		}
	}
	hd.Release()
	return id
}

func TestOpenHeapRejectsUnknownPage(t *testing.T) {
	for _, fill := range []byte{0x00, 0x01, 0xFF} {
		t.Run(fmt.Sprintf("only page, fill %#x", fill), func(t *testing.T) {
			p := storage.NewMemPool()
			f := p.CreateFile()
			opAllocRaw(t, p, f, fill)
			opOpenFails(t, p, f, "one raw page")
		})
		t.Run(fmt.Sprintf("raw page after rows, fill %#x", fill), func(t *testing.T) {
			p, h := heapNew(t)
			heapInsert(t, p, h, heapIT, ovRow(1, "a"))
			heapInsert(t, p, h, heapIT, ovRow(2, ovBytes(2, fpMax(2))))
			opAllocRaw(t, p, h.File(), fill)
			opOpenFails(t, p, h.File(), "raw last page")
		})
	}
	// A heap page of each kind (slotted, overflow, free), overwritten in
	// place: the bad page is first, in the middle, or last.
	build := func(t *testing.T) (*storage.Pool, *storage.Heap, map[string]storage.PageID) {
		t.Helper()
		p, h := heapNew(t)
		m := ovNewModel(heapIT, nil)
		fpIns(t, p, h, m, ovRow(1, "a"))
		x := fpIns(t, p, h, m, ovRow(2, ovBytes(2, fpMax(2))))
		fpIns(t, p, h, m, ovRow(3, ovBytes(3, fpMax(2))))
		fpDel(t, p, h, m, x)
		chains := fpNotSlotted(t, p, h, "build")
		if len(chains) != 4 {
			t.Fatalf("test bug: %d non-slotted pages, want 4", len(chains))
		}
		// x's chain was written first, so its pages are the lower two.
		return p, h, map[string]storage.PageID{"slotted": 0, "free": chains[0], "overflow": chains[3]}
	}
	for _, kind := range []string{"slotted", "free", "overflow"} {
		for _, fill := range []byte{0x00, 0x01, 0xFF} {
			t.Run(fmt.Sprintf("%s page overwritten with %#x", kind, fill), func(t *testing.T) {
				p, h, pages := build(t)
				if r := opOpen(t, p, h.File()); r == nil {
					t.Fatalf("test bug: intact file does not open")
				}
				opFill(t, p, h.File(), pages[kind], fill)
				opOpenFails(t, p, h.File(), kind+" page overwritten")
			})
		}
	}
}

// --- acceptance 6: no pins left ----------------------------------------------------------

// opOpen and opOpenFails check Pinned after every OpenHeap above; this also
// checks a file with many pages of every kind, and that no pin is left even
// when the bad page is the last one fetched or the first one.
func TestOpenHeapLeavesNoPins(t *testing.T) {
	p, h := heapNew(t)
	opBuild(t, p, h)
	opOpen(t, p, h.File())
	opAllocRaw(t, p, h.File(), 0)
	opOpenFails(t, p, h.File(), "raw last page")
	opFill(t, p, h.File(), 0, 0xFF)
	opOpenFails(t, p, h.File(), "page 0 and last page raw")
	if err := p.DropFile(h.File()); err != nil {
		t.Fatalf("DropFile after failed OpenHeap: %v (a pin left behind?)", err)
	}
	opOpenFails(t, p, h.File(), "dropped")
}
