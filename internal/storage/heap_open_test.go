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
// list from the page markers alone (D-40, D-22, D-17, D-46).
//
// Which page an overflow chain or a new slotted page takes is fixed by
// Steps 11-14, so these tests never predict page numbers: they compare a
// reopened heap with a twin built by the same operations and never reopened,
// or with what the same heap returned before it was reopened.

// --- helpers ----------------------------------------------------------------

// opErrKind classifies err by its D-46 kind.
func opErrKind(err error) string {
	var ee *dberr.ExecError
	var te *dberr.TypeError
	switch {
	case err == nil:
		return "nil"
	case errors.As(err, &ee):
		return "ExecError"
	case errors.As(err, &te):
		return "TypeError"
	default:
		return fmt.Sprintf("other %T", err)
	}
}

// opOpen calls OpenHeap, which must succeed, leave nothing pinned, keep the
// file's page count and return a heap on f.
func opOpen(t *testing.T, p *storage.Pool, f storage.FileID) *storage.Heap {
	t.Helper()
	before, err := p.NumPages(f)
	if err != nil {
		t.Fatalf("test bug: NumPages(%d): %v", f, err)
	}
	h, err := storage.OpenHeap(p, f)
	heapPinned0(t, p, "OpenHeap")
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

// opOpenFails calls OpenHeap, which must return a *dberr.ExecError and leave
// nothing pinned.
func opOpenFails(t *testing.T, p *storage.Pool, f storage.FileID, what string) {
	t.Helper()
	_, err := storage.OpenHeap(p, f)
	heapPinned0(t, p, "failed OpenHeap: "+what)
	heapWantErr[*dberr.ExecError](t, "OpenHeap: "+what, err)
}

// opWrite overwrites page id of f with fill bytes.
func opWrite(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID, fill byte) {
	t.Helper()
	hd, err := p.Fetch(f, id)
	if err != nil {
		t.Fatalf("test bug: Fetch(page %d): %v", id, err)
	}
	buf := hd.Data()
	for i := range buf {
		buf[i] = fill
	}
	hd.Release()
	heapPinned0(t, p, "Fetch+Release")
}

// opNumPages is NumPages of f.
func opNumPages(t *testing.T, p *storage.Pool, f storage.FileID) int {
	t.Helper()
	n, err := p.NumPages(f)
	if err != nil {
		t.Fatalf("NumPages(%d): %v", f, err)
	}
	return n
}

// opRow is an ovIT2 row with an INT id and TEXT values of lengths a and b
// (-1 for NULL); values longer than 256 bytes spill.
func opRow(id, a, b int) []value.Value {
	row := []value.Value{value.Int(int64(id)), value.Null(), value.Null()}
	if a >= 0 {
		row[1] = value.Text(ovBytes(id*7+1, a))
	}
	if b >= 0 {
		row[2] = value.Text(ovBytes(id*7+2, b))
	}
	return row
}

// opBadRow fails ovIT2's type check.
func opBadRow() []value.Value {
	return []value.Value{value.Text("x"), value.Text(ovBytes(9, fpMax(2))), value.Null()}
}

// opTwins runs the same operations on heap a (never reopened) and heap b (on
// its own pool, reopened with OpenHeap when reopen is called), checking after
// every operation that both return the same RID or row and the same error
// kind, that their files have the same NumPages, and that nothing is pinned.
// m is the expected content of both.
type opTwins struct {
	t      *testing.T
	pa, pb *storage.Pool
	a, b   *storage.Heap
	m      *ovModel
	opened int
}

func opNewTwins(t *testing.T) *opTwins {
	pa, a := heapNew(t)
	pb, b := heapNew(t)
	return &opTwins{t: t, pa: pa, pb: pb, a: a, b: b, m: ovNewModel(ovIT2, nil)}
}

func (w *opTwins) samePages(what string) {
	w.t.Helper()
	heapPinned0(w.t, w.pa, what)
	heapPinned0(w.t, w.pb, what)
	na, nb := heapPages(w.t, w.pa, w.a), heapPages(w.t, w.pb, w.b)
	if na != nb {
		w.t.Fatalf("%s: reopened heap's NumPages = %d, twin's = %d (opened %d times)", what, nb, na, w.opened)
	}
}

func (w *opTwins) sameErr(what string, ea, eb error) {
	w.t.Helper()
	if ka, kb := opErrKind(ea), opErrKind(eb); ka != kb {
		w.t.Fatalf("%s: reopened heap's error %s (%v), twin's %s (%v)", what, kb, eb, ka, ea)
	}
}

func (w *opTwins) reopen() {
	w.t.Helper()
	w.b = opOpen(w.t, w.pb, w.b.File())
	w.opened++
	w.samePages("after OpenHeap")
}

// ins inserts row into both and returns the RID (zero RID if it failed).
func (w *opTwins) ins(row []value.Value) storage.RID {
	w.t.Helper()
	what := fmt.Sprintf("Insert(%s)", heapShow(row))
	ra, ea := w.a.Insert(ovIT2, row)
	rb, eb := w.b.Insert(ovIT2, row)
	w.sameErr(what, ea, eb)
	if ea == nil {
		if ra != rb {
			w.t.Fatalf("%s: reopened heap returned %v, twin %v (opened %d times)", what, rb, ra, w.opened)
		}
		if _, ok := w.m.rows[ra]; ok {
			w.t.Fatalf("%s returned the RID %v of a live row", what, ra)
		}
		w.m.add(ra, row)
	}
	w.samePages(what)
	return ra
}

func (w *opTwins) del(rid storage.RID) {
	w.t.Helper()
	what := fmt.Sprintf("Delete(%v)", rid)
	ea, eb := w.a.Delete(rid), w.b.Delete(rid)
	w.sameErr(what, ea, eb)
	if ea == nil {
		delete(w.m.rows, rid)
	}
	w.samePages(what)
}

func (w *opTwins) upd(rid storage.RID, row []value.Value) {
	w.t.Helper()
	what := fmt.Sprintf("Update(%v, %s)", rid, heapShow(row))
	ea, eb := w.a.Update(ovIT2, rid, row), w.b.Update(ovIT2, rid, row)
	w.sameErr(what, ea, eb)
	if ea == nil {
		w.m.add(rid, row)
	}
	w.samePages(what)
}

// get compares Get and Locate of rid on both heaps.
func (w *opTwins) get(rid storage.RID) {
	w.t.Helper()
	ga, ea := w.a.Get(ovIT2, rid)
	gb, eb := w.b.Get(ovIT2, rid)
	w.sameErr(fmt.Sprintf("Get(%v)", rid), ea, eb)
	if ea == nil {
		heapWantRow(w.t, fmt.Sprintf("Get(%v) on the reopened heap vs twin", rid), gb, ga)
	}
	la, ea := w.a.Locate(rid)
	lb, eb := w.b.Locate(rid)
	w.sameErr(fmt.Sprintf("Locate(%v)", rid), ea, eb)
	if ea == nil && la != lb {
		w.t.Fatalf("Locate(%v): reopened heap %v, twin %v", rid, lb, la)
	}
	w.samePages(fmt.Sprintf("Get/Locate(%v)", rid))
}

// check compares both heaps with the model and each other's scan.
func (w *opTwins) check(when string) {
	w.t.Helper()
	w.m.check(w.t, w.pa, w.a, when+" (twin)")
	w.m.check(w.t, w.pb, w.b, when+" (reopened)")
	w.samePages(when)
}

// opNonSlotted reports how many pages LoadSlottedPage refuses in h's file:
// overflow and free pages.
func opNonSlotted(t *testing.T, p *storage.Pool, h *storage.Heap) int {
	t.Helper()
	return len(fpNotSlotted(t, p, h, "count"))
}

// --- acceptance 1: unknown or dropped file ----------------------------------------

func TestOpenHeapUnknownFile(t *testing.T) {
	t.Run("fresh pool", func(t *testing.T) {
		p := storage.NewMemPool()
		opOpenFails(t, p, 0, "file 0 of a pool with no files")
		opOpenFails(t, p, 7, "file 7 of a pool with no files")
	})
	t.Run("id never created", func(t *testing.T) {
		p := storage.NewMemPool()
		f := p.CreateFile()
		h := heapOn(t, p)
		heapInsert(t, p, h, ovIT2, opRow(1, 10, fpMax(1)))
		for _, bad := range []storage.FileID{h.File() + 1, h.File() + 100, f + 1000} {
			if bad == f || bad == h.File() {
				continue
			}
			opOpenFails(t, p, bad, fmt.Sprintf("never created file %d", bad))
		}
		// The known files still open.
		opOpen(t, p, f)
		opOpen(t, p, h.File())
	})
	t.Run("dropped empty file", func(t *testing.T) {
		p := storage.NewMemPool()
		f := p.CreateFile()
		if err := p.DropFile(f); err != nil {
			t.Fatalf("DropFile: %v", err)
		}
		opOpenFails(t, p, f, "dropped empty file")
	})
	t.Run("dropped heap file with pages", func(t *testing.T) {
		p, h := heapNew(t)
		keep := heapOn(t, p)
		heapInsert(t, p, keep, ovIT2, opRow(2, 5, 5))
		for i := 0; i < 5; i++ {
			heapInsert(t, p, h, ovIT2, opRow(i, 100, fpMax(2)))
		}
		f := h.File()
		if err := p.DropFile(f); err != nil {
			t.Fatalf("DropFile: %v", err)
		}
		opOpenFails(t, p, f, "dropped heap file")
		opOpenFails(t, p, f, "dropped heap file, again")
		// Another file of the same pool is not affected.
		k := opOpen(t, p, keep.File())
		heapWantRow(t, "Get on the other file", heapGet(t, p, k, ovIT2, storage.RID{}), opRow(2, 5, 5))
	})
}

// --- acceptance 2: file with 0 pages ----------------------------------------------

func TestOpenHeapEmptyFile(t *testing.T) {
	sources := []struct {
		name string
		file func(t *testing.T, p *storage.Pool) storage.FileID
	}{
		{"CreateFile", func(t *testing.T, p *storage.Pool) storage.FileID { return p.CreateFile() }},
		{"NewHeap without inserts", func(t *testing.T, p *storage.Pool) storage.FileID { return heapOn(t, p).File() }},
	}
	rows := []struct {
		name string
		row  []value.Value
	}{
		{"small row", opRow(1, 3, -1)},
		{"row spilling 1 page", opRow(1, fpMin(1), -1)},
		{"row spilling 3 pages", opRow(1, fpMax(1), fpMax(2))},
	}
	for _, src := range sources {
		for _, r := range rows {
			t.Run(src.name+"/"+r.name, func(t *testing.T) {
				p := storage.NewMemPool()
				f := src.file(t, p)
				if n := opNumPages(t, p, f); n != 0 {
					t.Fatalf("test bug: file has %d pages", n)
				}
				h := opOpen(t, p, f)
				if got := heapScanAll(t, p, h, ovIT2); len(got) != 0 {
					t.Fatalf("scan of the opened empty heap returned %d rows", len(got))
				}
				_, err := h.Get(ovIT2, storage.RID{})
				heapPinned0(t, p, "Get")
				heapWantErr[*dberr.ExecError](t, "Get(RID{0,0}) on the opened empty heap", err)
				rid := heapInsert(t, p, h, ovIT2, r.row)
				if rid != (storage.RID{Page: 0, Slot: 0}) {
					t.Fatalf("first Insert into the opened empty heap = %v, want {0 0}", rid)
				}
				heapWantRow(t, "Get of the first row", heapGet(t, p, h, ovIT2, rid), r.row)
				second := opRow(2, 4, -1)
				if rid2 := heapInsert(t, p, h, ovIT2, second); rid2 != (storage.RID{Page: 0, Slot: 1}) {
					t.Fatalf("second small Insert = %v, want {0 1}", rid2)
				}
				m := ovNewModel(ovIT2, []heapEntry{{rid, r.row}, {storage.RID{Page: 0, Slot: 1}, second}})
				m.check(t, p, h, "after two inserts")
			})
		}
	}
	t.Run("failed first insert", func(t *testing.T) {
		p := storage.NewMemPool()
		h := opOpen(t, p, p.CreateFile())
		ovInsertFails[*dberr.TypeError](t, p, h, ovIT2, opBadRow())
		if n := heapPages(t, p, h); n != 0 {
			t.Fatalf("failed Insert left %d pages", n)
		}
		if rid := heapInsert(t, p, h, ovIT2, opRow(1, 3, -1)); rid != (storage.RID{}) {
			t.Fatalf("first successful Insert = %v, want {0 0}", rid)
		}
	})
}

// --- acceptance 3: Get, Locate and Scan after reopening ----------------------------

// opObs is what Get and Locate returned for one RID.
type opObs struct {
	row    []value.Value
	getErr string
	loc    storage.RID
	locErr string
}

func opObserve(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID) opObs {
	t.Helper()
	var o opObs
	row, err := h.Get(ovIT2, rid)
	heapPinned0(t, p, "Get")
	o.row, o.getErr = row, opErrKind(err)
	loc, err := h.Locate(rid)
	heapPinned0(t, p, "Locate")
	o.loc, o.locErr = loc, opErrKind(err)
	return o
}

// opBuildMixed runs a seeded sequence of inserts, deletes, updates and
// failed calls on a fresh heap and returns it, its model and every RID any
// call was made on.
func opBuildMixed(t *testing.T, seed int64, ops int) (*storage.Pool, *storage.Heap, *ovModel, []storage.RID) {
	t.Helper()
	rng := rand.New(rand.NewSource(seed))
	p, h := heapNew(t)
	m := ovNewModel(ovIT2, nil)
	var live, seen []storage.RID
	for op := 0; op < ops; op++ {
		r := rng.Intn(100)
		switch {
		case r < 45 || len(live) == 0:
			row := ovRandRow(rng, op)
			if rng.Intn(3) == 0 {
				row = opRow(op, rng.Intn(40), -1)
			}
			rid := fpIns(t, p, h, m, row)
			live = append(live, rid)
			seen = append(seen, rid)
		case r < 75:
			rid := live[rng.Intn(len(live))]
			row := ovRandRow(rng, op)
			updUpdate(t, p, h, ovIT2, rid, row)
			m.add(rid, row)
		case r < 95:
			i := rng.Intn(len(live))
			fpDel(t, p, h, m, live[i])
			live[i] = live[len(live)-1]
			live = live[:len(live)-1]
		default:
			ovInsertFails[*dberr.TypeError](t, p, h, ovIT2, opBadRow())
		}
	}
	m.check(t, p, h, fmt.Sprintf("seed %d built", seed))
	return p, h, m, seen
}

func TestOpenHeapSameReads(t *testing.T) {
	for _, seed := range []int64{15, 1500, 40} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			p, h, m, seen := opBuildMixed(t, seed, 700)

			// The RIDs to probe: every RID ever issued (live or deleted),
			// every data slot of a forwarded row, and RIDs past the end.
			n := heapPages(t, p, h)
			probe := append([]storage.RID(nil), seen...)
			forwarded, spilled := 0, 0
			for rid, row := range m.rows {
				if loc := updLocate(t, p, h, rid); loc != rid {
					forwarded++
					probe = append(probe, loc)
				}
				for _, v := range row[1:] {
					if v.Kind == value.KindText && len(v.S) > storage.InlineTextSize {
						spilled++
					}
				}
			}
			probe = append(probe,
				storage.RID{Page: storage.PageID(n), Slot: 0},
				storage.RID{Page: storage.PageID(n + 5), Slot: 1},
				storage.RID{Page: 0, Slot: 5000},
			)
			for id := 0; id < n; id++ {
				probe = append(probe, storage.RID{Page: storage.PageID(id), Slot: 0})
			}
			deleted := len(seen) - len(m.rows)
			if forwarded == 0 || spilled == 0 || deleted == 0 || opNonSlotted(t, p, h) == 0 {
				t.Fatalf("test bug: forwarded %d, spilled %d, deleted %d, non-slotted pages %d", forwarded, spilled, deleted, opNonSlotted(t, p, h))
			}

			want := make([]opObs, len(probe))
			for i, rid := range probe {
				want[i] = opObserve(t, p, h, rid)
			}
			scan := heapScanAll(t, p, h, ovIT2)

			r := opOpen(t, p, h.File())
			for i, rid := range probe {
				got := opObserve(t, p, r, rid)
				if got.getErr != want[i].getErr {
					t.Fatalf("Get(%v) after reopening: error %s, before %s", rid, got.getErr, want[i].getErr)
				}
				if got.getErr == "nil" {
					heapWantRow(t, fmt.Sprintf("Get(%v) after reopening", rid), got.row, want[i].row)
				}
				if got.locErr != want[i].locErr {
					t.Fatalf("Locate(%v) after reopening: error %s, before %s", rid, got.locErr, want[i].locErr)
				}
				if got.locErr == "nil" && got.loc != want[i].loc {
					t.Fatalf("Locate(%v) after reopening = %v, before %v", rid, got.loc, want[i].loc)
				}
			}
			heapWantEntries(t, "scan after reopening", heapScanAll(t, p, r, ovIT2), scan)
			m.check(t, p, r, "after reopening")

			// Reopening the reopened file again changes nothing either.
			r2 := opOpen(t, p, r.File())
			heapWantEntries(t, "scan after reopening twice", heapScanAll(t, p, r2, ovIT2), scan)
		})
	}
}

// A forwarded row whose data holds spilled values, next to a deleted row
// whose chain became free pages.
func TestOpenHeapForwardedSpilledRow(t *testing.T) {
	p, h := heapNew(t)
	es := updPack(t, p, h, ovIT2, func(i int) []value.Value { return opRow(i, 200, -1) })
	m := ovNewModel(ovIT2, es)
	home := es[0].rid
	if home.Page != 0 {
		t.Fatalf("test bug: first row on page %d", home.Page)
	}
	gone := fpIns(t, p, h, m, opRow(500, fpMax(2), 10))
	big := opRow(501, fpMax(1), 256)
	fpUpd(t, p, h, m, home, big)
	loc := updLocate(t, p, h, home)
	if loc == home {
		t.Fatalf("test bug: Update didn't forward the row")
	}
	fpDel(t, p, h, m, gone)
	before := heapScanAll(t, p, h, ovIT2)

	r := opOpen(t, p, h.File())
	heapWantRow(t, "Get of the forwarded row", heapGet(t, p, r, ovIT2, home), big)
	if got := updLocate(t, p, r, home); got != loc {
		t.Fatalf("Locate(%v) after reopening = %v, want %v", home, got, loc)
	}
	updGetFails(t, p, r, ovIT2, loc)
	heapGetFails(t, p, r, ovIT2, gone)
	updLocateFails(t, p, r, gone)
	heapWantEntries(t, "scan after reopening", heapScanAll(t, p, r, ovIT2), before)
	m.check(t, p, r, "after reopening")
}

// --- acceptance 4: the free-page list is rebuilt exactly ---------------------------

// opPrefix builds rows 0..5 on both twins: a small row, then rows whose chains
// need 2, 1, 2, 1 and 1+2 pages. It returns their RIDs.
func opPrefix(w *opTwins) []storage.RID {
	return []storage.RID{
		w.ins(opRow(0, 20, -1)),
		w.ins(opRow(1, fpMax(2), 5)),
		w.ins(opRow(2, fpMin(1), -1)),
		w.ins(opRow(3, -1, fpMin(2))),
		w.ins(opRow(4, 30, fpMax(1))),
		w.ins(opRow(5, fpMax(1), fpMax(2))),
	}
}

// Further operations after reopening; each needs free pages, new slotted
// pages, or both.
var opFurther = []struct {
	name string
	run  func(w *opTwins, rids []storage.RID)
}{
	{"single-page chains, then rows filling new slotted pages", func(w *opTwins, _ []storage.RID) {
		for i := 0; i < 8; i++ {
			w.ins(opRow(100+i, fpMin(1), -1))
		}
		for i := 0; i < 24; i++ {
			w.ins(opRow(200+i, 256, 250))
		}
	}},
	{"rows filling new slotted pages, then chains", func(w *opTwins, _ []storage.RID) {
		for i := 0; i < 24; i++ {
			w.ins(opRow(200+i, 256, 250))
		}
		for i := 0; i < 8; i++ {
			w.ins(opRow(100+i, fpMax(1), -1))
		}
	}},
	{"alternating", func(w *opTwins, _ []storage.RID) {
		for i := 0; i < 16; i++ {
			w.ins(opRow(200+i, 256, 256))
			w.ins(opRow(300+i, 10, fpMin(1)))
		}
	}},
	{"one long chain", func(w *opTwins, _ []storage.RID) {
		w.ins(opRow(100, fpMax(6), fpMax(1)))
		w.ins(opRow(101, fpMin(1), -1))
		for i := 0; i < 12; i++ {
			w.ins(opRow(200+i, 256, 256))
		}
	}},
	{"delete and update after reopening, then inserts", func(w *opTwins, rids []storage.RID) {
		w.del(rids[2])
		w.upd(rids[0], opRow(600, 256, fpMax(1)))
		w.upd(rids[3], opRow(601, 3, -1))
		for i := 0; i < 10; i++ {
			w.ins(opRow(100+i, fpMin(1), -1))
			w.ins(opRow(200+i, 256, 240))
		}
	}},
	{"failed calls between inserts", func(w *opTwins, rids []storage.RID) {
		for i := 0; i < 8; i++ {
			w.ins(opBadRow())
			w.ins(opRow(100+i, fpMax(1), -1))
			w.del(rids[1])
			w.upd(rids[1], opRow(700+i, fpMax(2), -1))
			w.get(rids[1])
			w.ins(opRow(200+i, 256, 256))
		}
	}},
}

func TestOpenHeapTwinFreeList(t *testing.T) {
	prefixes := []struct {
		name string
		del  []int // indexes into opPrefix's rows, deleted before reopening
	}{
		{"no free pages", nil},
		{"free pages in the middle", []int{1}},
		{"last pages free", []int{5}},
		{"free pages split by a live chain", []int{1, 4}},
		{"single free page", []int{2}},
		{"every chain freed", []int{1, 2, 3, 4, 5}},
		{"every row deleted", []int{0, 1, 2, 3, 4, 5}},
	}
	for _, pre := range prefixes {
		for _, fu := range opFurther {
			t.Run(pre.name+"/"+fu.name, func(t *testing.T) {
				w := opNewTwins(t)
				rids := opPrefix(w)
				for _, i := range pre.del {
					w.del(rids[i])
				}
				w.check("before reopening")
				w.reopen()
				w.check("after reopening")
				for _, rid := range rids {
					w.get(rid)
				}
				fu.run(w, rids)
				w.check("after the further operations")
				// Reopen again and keep going: the list is rebuilt from what
				// the further operations left.
				w.reopen()
				for i := 0; i < 6; i++ {
					w.ins(opRow(900+i, fpMin(1), 256))
				}
				w.check("at the end")
			})
		}
	}
}

// Free pages exist when the heap is reopened and a new slotted page is needed
// before any chain: the new page must be the twin's (the lowest free page),
// not one appended to the file.
func TestOpenHeapTwinNewSlottedPageTakesFreePage(t *testing.T) {
	for _, delIdx := range [][]int{{1}, {4}, {5}, {1, 5}, {3, 5}} {
		t.Run(fmt.Sprintf("deleted %v", delIdx), func(t *testing.T) {
			w := opNewTwins(t)
			rids := opPrefix(w)
			for _, i := range delIdx {
				w.del(rids[i])
			}
			free := opNonSlotted(t, w.pa, w.a)
			w.reopen()
			pages := heapPages(t, w.pa, w.a)
			// Fill until the twin puts a row on a page other than page 0.
			var rid storage.RID
			for i := 0; ; i++ {
				rid = w.ins(opRow(200+i, 256, 256))
				if rid.Page != 0 {
					break
				}
				if i > 100 {
					t.Fatalf("test bug: page 0 never filled")
				}
			}
			if int(rid.Page) >= pages {
				t.Fatalf("test bug: twin appended page %d although %d pages were not slotted", rid.Page, free)
			}
			w.check("after the new slotted page")
		})
	}
}

// A slotted page whose rows were all deleted is still a slotted page, not a
// free page.
func TestOpenHeapTwinEmptiedSlottedPage(t *testing.T) {
	w := opNewTwins(t)
	var all []storage.RID
	for i := 0; i < 60; i++ {
		all = append(all, w.ins(opRow(i, 256, 200)))
	}
	long := w.ins(opRow(99, fpMax(2), -1))
	var page1 []storage.RID
	for _, rid := range all {
		if rid.Page == all[len(all)-1].Page-1 {
			page1 = append(page1, rid)
		}
	}
	if len(page1) == 0 {
		t.Fatalf("test bug: no rows on the second-to-last slotted page")
	}
	for _, rid := range page1 {
		w.del(rid)
	}
	w.del(long)
	w.reopen()
	for _, rid := range page1 {
		w.get(rid)
	}
	for i := 0; i < len(page1)+3; i++ {
		w.ins(opRow(300+i, fpMin(1), 256))
	}
	w.check("after refilling")
}

func TestOpenHeapTwinRandom(t *testing.T) {
	for _, seed := range []int64{15, 77, 2026} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			w := opNewTwins(t)
			var live, dead []storage.RID
			for op := 0; op < 900; op++ {
				if op%300 == 299 {
					w.check(fmt.Sprintf("op %d before reopening", op))
					w.reopen()
				}
				r := rng.Intn(100)
				switch {
				case r < 42 || len(live) == 0:
					row := ovRandRow(rng, op)
					if rng.Intn(4) == 0 {
						row = opRow(op, 256, rng.Intn(257))
					}
					live = append(live, w.ins(row))
				case r < 67:
					w.upd(live[rng.Intn(len(live))], ovRandRow(rng, op))
				case r < 88:
					i := rng.Intn(len(live))
					w.del(live[i])
					dead = append(dead, live[i])
					live[i] = live[len(live)-1]
					live = live[:len(live)-1]
				case r < 92:
					w.ins(opBadRow())
				case r < 96 && len(dead) > 0:
					rid := dead[rng.Intn(len(dead))]
					w.upd(rid, opRow(op, 10, fpMax(1)))
					w.del(rid)
					w.get(rid)
				default:
					w.get(live[rng.Intn(len(live))])
				}
			}
			w.check("end")
			if w.opened != 3 {
				t.Fatalf("test bug: reopened %d times", w.opened)
			}
		})
	}
}

// --- acceptance 5: a page that is neither slotted, overflow nor free -------------------

// opMixedHeap builds a heap of several slotted pages and single-page chains.
// With freeAll, every row with a chain is deleted, so every page that is not
// slotted is a free page; otherwise every such page is a live overflow page.
func opMixedHeap(t *testing.T, freeAll bool) (*storage.Pool, *storage.Heap) {
	t.Helper()
	p, h := heapNew(t)
	m := ovNewModel(ovIT2, nil)
	var long []storage.RID
	for i := 0; i < 12; i++ {
		fpIns(t, p, h, m, opRow(i, 256, 200))
		long = append(long, fpIns(t, p, h, m, opRow(100+i, 10, fpMax(1))))
	}
	if freeAll {
		for _, rid := range long {
			fpDel(t, p, h, m, rid)
		}
	}
	m.check(t, p, h, "mixed heap built")
	return p, h
}

// opPick returns the ids of h's pages that are slotted (want 's') or not
// (want 'n'), ascending.
func opPick(t *testing.T, p *storage.Pool, h *storage.Heap, want byte) []storage.PageID {
	t.Helper()
	not := map[storage.PageID]bool{}
	for _, id := range fpNotSlotted(t, p, h, "classify") {
		not[id] = true
	}
	var out []storage.PageID
	for id := 0; id < heapPages(t, p, h); id++ {
		if not[storage.PageID(id)] == (want == 'n') {
			out = append(out, storage.PageID(id))
		}
	}
	return out
}

func opWantPagesUnchanged(t *testing.T, p *storage.Pool, f storage.FileID, want int, what string) {
	t.Helper()
	if got := opNumPages(t, p, f); got != want {
		t.Fatalf("%s: NumPages after failed OpenHeap = %d, want %d", what, got, want)
	}
}

func TestOpenHeapUninitialisedPage(t *testing.T) {
	t.Run("only page", func(t *testing.T) {
		p := storage.NewMemPool()
		f := p.CreateFile()
		hd, err := p.Allocate(f)
		if err != nil {
			t.Fatalf("Allocate: %v", err)
		}
		hd.Release()
		opOpenFails(t, p, f, "file of one allocated page")
		opWantPagesUnchanged(t, p, f, 1, "only page")
	})
	for _, freeAll := range []bool{false, true} {
		for _, extra := range []int{1, 2} {
			t.Run(fmt.Sprintf("%d allocated after heap pages, freeAll=%v", extra, freeAll), func(t *testing.T) {
				p, h := opMixedHeap(t, freeAll)
				for i := 0; i < extra; i++ {
					hd, err := p.Allocate(h.File())
					if err != nil {
						t.Fatalf("Allocate: %v", err)
					}
					hd.Release()
				}
				n := heapPages(t, p, h)
				opOpenFails(t, p, h.File(), "allocated page at the end")
				opWantPagesUnchanged(t, p, h.File(), n, "first try")
				opOpenFails(t, p, h.File(), "second try")
				opWantPagesUnchanged(t, p, h.File(), n, "second try")
			})
		}
	}
	t.Run("allocated page followed by heap pages", func(t *testing.T) {
		p, h := heapNew(t)
		heapInsert(t, p, h, ovIT2, opRow(1, 10, -1))
		hd, err := p.Allocate(h.File())
		if err != nil {
			t.Fatalf("Allocate: %v", err)
		}
		hd.Release()
		// The original heap is still used here only to grow the file past
		// the bad page; whether it can is not this step's business, so
		// pages are appended directly and initialised as slotted pages.
		hd, err = p.Allocate(h.File())
		if err != nil {
			t.Fatalf("Allocate: %v", err)
		}
		if _, err := storage.InitSlottedPage(hd.Data()); err != nil {
			t.Fatalf("InitSlottedPage: %v", err)
		}
		hd.Release()
		opOpenFails(t, p, h.File(), "allocated page in the middle")
		opWantPagesUnchanged(t, p, h.File(), 3, "allocated page in the middle")
	})

	// A page overwritten with the bytes of an uninitialised page (zeros), or
	// with 0xFF bytes, is no kind of heap page, wherever it is in the file.
	type where struct {
		name    string
		freeAll bool
		pick    func(t *testing.T, p *storage.Pool, h *storage.Heap) storage.PageID
	}
	places := []where{
		{"page 0", false, func(t *testing.T, p *storage.Pool, h *storage.Heap) storage.PageID { return 0 }},
		{"middle slotted page", false, func(t *testing.T, p *storage.Pool, h *storage.Heap) storage.PageID {
			s := opPick(t, p, h, 's')
			if len(s) < 3 {
				t.Fatalf("test bug: %d slotted pages", len(s))
			}
			return s[len(s)/2]
		}},
		{"last slotted page", false, func(t *testing.T, p *storage.Pool, h *storage.Heap) storage.PageID {
			s := opPick(t, p, h, 's')
			return s[len(s)-1]
		}},
		{"middle live overflow page", false, func(t *testing.T, p *storage.Pool, h *storage.Heap) storage.PageID {
			n := opPick(t, p, h, 'n')
			if len(n) < 3 {
				t.Fatalf("test bug: %d overflow pages", len(n))
			}
			return n[len(n)/2]
		}},
		{"last page, live overflow", false, func(t *testing.T, p *storage.Pool, h *storage.Heap) storage.PageID {
			last := storage.PageID(heapPages(t, p, h) - 1)
			if n := opPick(t, p, h, 'n'); n[len(n)-1] != last {
				t.Fatalf("test bug: last page %d is slotted", last)
			}
			return last
		}},
		{"first free page", true, func(t *testing.T, p *storage.Pool, h *storage.Heap) storage.PageID {
			n := opPick(t, p, h, 'n')
			if len(n) < 3 {
				t.Fatalf("test bug: %d free pages", len(n))
			}
			return n[0]
		}},
		{"middle free page", true, func(t *testing.T, p *storage.Pool, h *storage.Heap) storage.PageID {
			n := opPick(t, p, h, 'n')
			return n[len(n)/2]
		}},
		{"last page, free", true, func(t *testing.T, p *storage.Pool, h *storage.Heap) storage.PageID {
			last := storage.PageID(heapPages(t, p, h) - 1)
			if n := opPick(t, p, h, 'n'); n[len(n)-1] != last {
				t.Fatalf("test bug: last page %d is slotted", last)
			}
			return last
		}},
	}
	for _, pl := range places {
		for _, fill := range []byte{0x00, 0xFF} {
			t.Run(fmt.Sprintf("%s filled with %#02x", pl.name, fill), func(t *testing.T) {
				p, h := opMixedHeap(t, pl.freeAll)
				// The file opens before the page is overwritten.
				opOpen(t, p, h.File())
				id := pl.pick(t, p, h)
				n := heapPages(t, p, h)
				opWrite(t, p, h.File(), id, fill)
				opOpenFails(t, p, h.File(), fmt.Sprintf("page %d of %d overwritten", id, n))
				opWantPagesUnchanged(t, p, h.File(), n, pl.name)
			})
		}
	}
}

// --- acceptance 6: Pinned is 0 -------------------------------------------------------
//
// Every OpenHeap call in this file goes through opOpen or opOpenFails, which
// check Pinned == 0 right after the call, on success and on error. This test
// also holds a pin of its own across OpenHeap, which must neither release it
// nor leave one more.

func TestOpenHeapPinnedUnchanged(t *testing.T) {
	p, h := opMixedHeap(t, true)
	hd, err := p.Fetch(h.File(), 0)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	r, err := storage.OpenHeap(p, h.File())
	if err != nil {
		t.Fatalf("OpenHeap with page 0 pinned by the caller: %v", err)
	}
	if n := p.Pinned(); n != 1 {
		t.Fatalf("Pinned after OpenHeap = %d, want 1 (the caller's own pin)", n)
	}
	_, err = storage.OpenHeap(p, h.File()+50)
	heapWantErr[*dberr.ExecError](t, "OpenHeap of an unknown file", err)
	if n := p.Pinned(); n != 1 {
		t.Fatalf("Pinned after failed OpenHeap = %d, want 1 (the caller's own pin)", n)
	}
	hd.Release()
	heapPinned0(t, p, "Release")
	if got := heapScanAll(t, p, r, ovIT2); len(got) != 12 {
		t.Fatalf("scan after reopening: %d rows, want 12", len(got))
	}
}
