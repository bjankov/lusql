package storage_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 61: pageLSN on heap pages, and replay that skips every page already
// at or past a change's LSN (D-28, D-16, D-17, D-22, D-40, D-46).
//
// ApplyAt(c, lsn) does what Apply(c) does, writing lsn into bytes 10..18
// (u64 LE) of every page it writes, and neither checks nor writes a page
// whose pageLSN is already >= lsn. What Apply (without an LSN) leaves in
// bytes 10..18 is unspecified, so every heap that a test replays onto is
// built either with ApplyAt and LSNs below the replayed ones, or with direct
// calls followed by plZeroLSNs, which sets every pageLSN to 0 by hand (a
// state PageLSN defines: it reads bytes 10..18). Helpers come from
// heap_test.go, batch_test.go, batch_change_test.go, apply_test.go,
// heap_update_test.go, heap_open_test.go and disk_test.go.

// --- helpers ----------------------------------------------------------------

// plCols is the schema of every heap here: an id and two TEXT values, either
// of which may spill (D-22).
var plCols = []value.Kind{value.KindInt, value.KindText, value.KindText}

const plMiB = 1 << 20

// plRow is a plCols row with TEXT values of lengths a and b (-1 for NULL).
func plRow(id, a, b int) []value.Value {
	row := []value.Value{value.Int(int64(id)), value.Null(), value.Null()}
	if a >= 0 {
		row[1] = value.Text(dkText(id, a))
	}
	if b >= 0 {
		row[2] = value.Text(dkText(id+7919, b))
	}
	return row
}

// plPool opens a disk pool of frames frames on dir.
func plPool(t *testing.T, dir string, frames int) *storage.Pool {
	t.Helper()
	p, err := storage.OpenPool(dir, frames)
	if err != nil {
		t.Fatalf("OpenPool(%q, %d): %v", dir, frames, err)
	}
	return p
}

// plHeap returns an empty heap: on a memory pool, or in a new durable file
// of an 8-frame disk pool.
func plHeap(t *testing.T, disk bool) (*storage.Pool, *storage.Heap) {
	t.Helper()
	if !disk {
		return heapNew(t)
	}
	p := plPool(t, t.TempDir(), 8)
	t.Cleanup(func() { p.Close() })
	f := dkCreate(t, p, "t.heap", storage.Durable)
	return p, opOpen(t, p, f)
}

// plPage returns a copy of page id of f, released clean.
func plPage(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID) []byte {
	t.Helper()
	hd, err := p.Fetch(f, id)
	if err != nil {
		heapPinned0(t, p, "failed Fetch")
		t.Fatalf("Fetch(%d, %d): %v", f, id, err)
	}
	b := slices.Clone(hd.Data())
	hd.ReleaseClean()
	heapPinned0(t, p, "Fetch+ReleaseClean")
	return b
}

// plSnapshot returns a copy of every page of h's file.
func plSnapshot(t *testing.T, p *storage.Pool, h *storage.Heap) [][]byte {
	t.Helper()
	out := make([][]byte, heapPages(t, p, h))
	for i := range out {
		out[i] = plPage(t, p, h.File(), storage.PageID(i))
	}
	return out
}

// plUnchanged checks that h's file still holds exactly snap.
func plUnchanged(t *testing.T, p *storage.Pool, h *storage.Heap, snap [][]byte, what string) {
	t.Helper()
	if n := heapPages(t, p, h); n != len(snap) {
		t.Fatalf("%s: NumPages = %d, want %d", what, n, len(snap))
	}
	for i := range snap {
		if got := plPage(t, p, h.File(), storage.PageID(i)); !bytes.Equal(got, snap[i]) {
			t.Fatalf("%s: page %d's bytes changed", what, i)
		}
	}
}

// plNoneDirty checks that no page of h's file is dirty.
func plNoneDirty(t *testing.T, p *storage.Pool, h *storage.Heap, what string) {
	t.Helper()
	n := heapPages(t, p, h)
	for i := 0; i < n; i++ {
		d, err := p.IsDirty(h.File(), storage.PageID(i))
		if err != nil {
			t.Fatalf("%s: IsDirty(%d): %v", what, i, err)
		}
		if d {
			t.Fatalf("%s: page %d is dirty", what, i)
		}
	}
}

// plZeroLSNs sets bytes 10..18 of every page of h's file to zero by hand.
func plZeroLSNs(t *testing.T, p *storage.Pool, h *storage.Heap) {
	t.Helper()
	plSetLSNs(t, p, h, 0)
}

// plSetLSNs writes lsn into bytes 10..18 of every page of h's file by hand.
func plSetLSNs(t *testing.T, p *storage.Pool, h *storage.Heap, lsn uint64) {
	t.Helper()
	n := heapPages(t, p, h)
	for i := 0; i < n; i++ {
		plSetLSN(t, p, h, storage.PageID(i), lsn)
	}
}

// plSetLSN writes lsn into bytes 10..18 of page id by hand.
func plSetLSN(t *testing.T, p *storage.Pool, h *storage.Heap, id storage.PageID, lsn uint64) {
	t.Helper()
	hd, err := p.Fetch(h.File(), id)
	if err != nil {
		t.Fatalf("test bug: Fetch(%d): %v", id, err)
	}
	binary.LittleEndian.PutUint64(hd.Data()[10:18], lsn)
	hd.Release()
	heapPinned0(t, p, "Fetch+Release")
}

// plLSN is PageLSN(id), which must succeed and leave nothing pinned.
func plLSN(t *testing.T, p *storage.Pool, h *storage.Heap, id storage.PageID) uint64 {
	t.Helper()
	n, err := h.PageLSN(id)
	heapPinned0(t, p, fmt.Sprintf("PageLSN(%d)", id))
	if err != nil {
		t.Fatalf("PageLSN(%d): %v", id, err)
	}
	return n
}

// plLSNFails checks that PageLSN(id) returns a *dberr.ExecError and leaves
// nothing pinned.
func plLSNFails(t *testing.T, p *storage.Pool, h *storage.Heap, id storage.PageID) {
	t.Helper()
	_, err := h.PageLSN(id)
	heapPinned0(t, p, fmt.Sprintf("failed PageLSN(%d)", id))
	heapWantErr[*dberr.ExecError](t, fmt.Sprintf("PageLSN(%d)", id), err)
}

// plApplyAt is ApplyAt(c, lsn), which must succeed and leave nothing pinned.
func plApplyAt(t *testing.T, p *storage.Pool, h *storage.Heap, c storage.Change, lsn uint64, what string) {
	t.Helper()
	err := h.ApplyAt(c, lsn)
	heapPinned0(t, p, what+": ApplyAt")
	if err != nil {
		t.Fatalf("%s: ApplyAt(kind %v, RID %v, Data %v, Pages %v, lsn %d): %v", what, c.Kind(), c.RID(), c.Data(), c.Pages(), lsn, err)
	}
}

// plApplyAtFails checks that ApplyAt(c, lsn) returns a *dberr.ExecError,
// leaves nothing pinned and changes no page's bytes nor NumPages.
func plApplyAtFails(t *testing.T, p *storage.Pool, h *storage.Heap, c storage.Change, lsn uint64, what string) {
	t.Helper()
	snap := plSnapshot(t, p, h)
	err := h.ApplyAt(c, lsn)
	heapPinned0(t, p, what+": failed ApplyAt")
	heapWantErr[*dberr.ExecError](t, what+": ApplyAt", err)
	plUnchanged(t, p, h, snap, what+": after the failed ApplyAt")
}

// plEntries is every RID and row of h, in Scan order.
func plEntries(t *testing.T, p *storage.Pool, h *storage.Heap) []heapEntry {
	t.Helper()
	return heapScanAll(t, p, h, plCols)
}

func plShowEntry(e heapEntry) string {
	return fmt.Sprintf("%v %s", e.rid, heapShow(e.row))
}

// plSameEntries checks that two scans return the same rows at the same RIDs
// in the same order.
func plSameEntries(t *testing.T, what string, got, want []heapEntry) {
	t.Helper()
	for i := 0; i < len(got) && i < len(want); i++ {
		if got[i].rid != want[i].rid || !slices.Equal(got[i].row, want[i].row) {
			t.Fatalf("%s: Scan entry %d = %s, want %s", what, i, plShowEntry(got[i]), plShowEntry(want[i]))
		}
	}
	if len(got) != len(want) {
		t.Fatalf("%s: Scan returned %d rows, want %d", what, len(got), len(want))
	}
}

// plSameReads checks that a and b agree on Scan, on Get of every scanned RID,
// and that Get of every RID in gone fails on both.
func plSameReads(t *testing.T, pa *storage.Pool, a *storage.Heap, pb *storage.Pool, b *storage.Heap, gone []storage.RID, what string) {
	t.Helper()
	ea, eb := plEntries(t, pa, a), plEntries(t, pb, b)
	plSameEntries(t, what, ea, eb)
	for _, e := range eb {
		if got := heapGet(t, pa, a, plCols, e.rid); !slices.Equal(got, e.row) {
			t.Fatalf("%s: Get(%v) = %s, want %s", what, e.rid, heapShow(got), heapShow(e.row))
		}
	}
	for _, rid := range gone {
		updGetFails(t, pa, a, plCols, rid)
		updGetFails(t, pb, b, plCols, rid)
	}
}

// plNextInserts inserts five rows, short, inline-long and spilled, and
// returns their RIDs and NumPages afterwards.
func plNextInserts(t *testing.T, p *storage.Pool, h *storage.Heap, id int) ([]storage.RID, int) {
	t.Helper()
	rows := [][]value.Value{
		plRow(id, 10, -1),
		plRow(id+1, 256, 256),
		plRow(id+2, 5000, -1),
		plRow(id+3, 30, 9000),
		plRow(id+4, 100, 100),
	}
	var rids []storage.RID
	for _, row := range rows {
		rids = append(rids, heapInsert(t, p, h, plCols, row))
	}
	return rids, heapPages(t, p, h)
}

// plSameNext checks that a and b give the same RIDs to the same next inserts
// and end with the same NumPages and Scan.
func plSameNext(t *testing.T, pa *storage.Pool, a *storage.Heap, pb *storage.Pool, b *storage.Heap, what string) {
	t.Helper()
	ra, na := plNextInserts(t, pa, a, 90000)
	rb, nb := plNextInserts(t, pb, b, 90000)
	if !slices.Equal(ra, rb) {
		t.Fatalf("%s: next inserts got RIDs %v, want %v", what, ra, rb)
	}
	if na != nb {
		t.Fatalf("%s: NumPages after the next inserts = %d, want %d", what, na, nb)
	}
	plSameReads(t, pa, a, pb, b, nil, what+", after the next inserts")
}

// plBuild fills two slotted pages with 30 rows of about 200 bytes and adds a
// row whose two TEXT values spill (two overflow pages each), all with direct
// calls; it then sets every pageLSN to 0 and returns the spilled row's RID.
func plBuild(t *testing.T, p *storage.Pool, h *storage.Heap) storage.RID {
	t.Helper()
	for i := 0; i < 30; i++ {
		heapInsert(t, p, h, plCols, plRow(i, 180, -1))
	}
	s := heapInsert(t, p, h, plCols, plRow(100, 5000, 6000))
	plZeroLSNs(t, p, h)
	return s
}

// plOutside418 reports whether a and b differ outside bytes 4..18.
func plOutside418(a, b []byte) bool {
	return !bytes.Equal(a[:4], b[:4]) || !bytes.Equal(a[18:], b[18:])
}

// --- ApplyAt stamps the pages it writes --------------------------------------

func TestApplyAtStampsWrittenPages(t *testing.T) {
	for _, disk := range []bool{false, true} {
		t.Run(fmt.Sprintf("disk=%v", disk), func(t *testing.T) {
			pa, a := plHeap(t, disk)
			pb, b := heapNew(t)
			s := plBuild(t, pa, a)
			if sb := plBuild(t, pb, b); sb != s {
				t.Fatalf("test bug: twin builds differ (%v, %v)", s, sb)
			}
			fwd := storage.RID{Page: 0, Slot: 2}
			big := storage.RID{Page: 0, Slot: 5}
			ops := []cpOp{
				cpIns(plCols, plRow(200, 30, -1)),
				cpUpd(plCols, fwd, plRow(2, 256, 256)),
				cpUpd(plCols, big, plRow(5, plMiB, -1)),
				cpDel(s),
			}
			chs := apPlanAll(t, pa, a, ops...)
			for i, c := range chs {
				lsn := uint64(5 + i)
				what := fmt.Sprintf("change %d (%s) at LSN %d", i, apShowOp(ops[i]), lsn)
				before := plSnapshot(t, pa, a)
				was := make([]uint64, len(before))
				for id := range before {
					was[id] = plLSN(t, pa, a, storage.PageID(id))
				}
				plApplyAt(t, pa, a, c, lsn, what)
				after := plSnapshot(t, pa, a)
				changed := 0
				for id := range after {
					got := plLSN(t, pa, a, storage.PageID(id))
					if id >= len(before) || plOutside418(before[id], after[id]) {
						changed++
						if got != lsn {
							t.Fatalf("%s: page %d changed but PageLSN = %d, want %d", what, id, got, lsn)
						}
					} else if got != was[id] {
						t.Fatalf("%s: page %d unchanged but PageLSN = %d, want %d as before", what, id, got, was[id])
					}
				}
				if changed == 0 {
					t.Fatalf("test bug: %s changed no page", what)
				}
				if i == 2 && changed < plMiB/storage.OverflowDataSize {
					t.Fatalf("test bug: %s changed only %d pages", what, changed)
				}
				apApply(t, pb, b, c, what)
				var gone []storage.RID
				if i == 3 {
					gone = []storage.RID{s}
				}
				plSameReads(t, pa, a, pb, b, gone, what)
			}
			if loc := updLocate(t, pa, a, fwd); loc == fwd {
				t.Fatalf("test bug: the update of %v did not forward the row", fwd)
			}
		})
	}
}

// TestApplyAtSkipBoundary pins the LSN comparison page by page: a page whose
// pageLSN equals lsn is skipped, one at lsn-1 is written and stamped.
func TestApplyAtSkipBoundary(t *testing.T) {
	// A forwarding update writes two pages: the home page (a stub) and the
	// page that takes the row.
	build := func(t *testing.T) (*storage.Pool, *storage.Heap, storage.Change) {
		p, h := heapNew(t)
		plBuild(t, p, h)
		chs := apPlanAll(t, p, h, cpUpd(plCols, storage.RID{Page: 0, Slot: 2}, plRow(2, 256, 256)))
		c := chs[0]
		if c.Data().Page == 0 || int(c.Data().Page) >= heapPages(t, p, h) {
			t.Fatalf("test bug: the update does not move the row to another existing page (%v)", c.Data())
		}
		return p, h, c
	}
	// The twin: what Apply makes of the same change.
	pw, w, c := build(t)
	apApply(t, pw, w, c, "twin")
	other := c.Data().Page
	wantHome := plPage(t, pw, w.File(), 0)
	wantOther := plPage(t, pw, w.File(), other)

	cases := []struct {
		name               string
		home, data         uint64 // pageLSNs set by hand before ApplyAt(c, 50)
		writeHome, writeTo bool
	}{
		{"both at lsn", 50, 50, false, false},
		{"both above lsn", 51, 1 << 63, false, false},
		{"home at lsn, data below", 50, 49, false, true},
		{"home below, data at lsn", 49, 50, true, false},
		{"both below lsn", 49, 0, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, h, c := build(t)
			// h holds the committed batch; r is a copy of its pages with
			// no batch (replay mode).
			r := plReplayHeap(t, p, h)
			plSetLSN(t, p, r, 0, tc.home)
			plSetLSN(t, p, r, other, tc.data)
			before := plSnapshot(t, p, r)
			plApplyAt(t, p, r, c, 50, tc.name)
			after := plSnapshot(t, p, r)
			check := func(id storage.PageID, written bool, was uint64, want []byte) {
				t.Helper()
				got := plLSN(t, p, r, id)
				if !written {
					if !bytes.Equal(after[id], before[id]) {
						t.Fatalf("page %d (pageLSN %d >= 50) was written", id, was)
					}
					return
				}
				if got != 50 {
					t.Fatalf("page %d: PageLSN = %d, want 50", id, got)
				}
				if !bytes.Equal(after[id][:10], want[:10]) || !bytes.Equal(after[id][18:], want[18:]) {
					t.Fatalf("page %d: bytes outside 10..18 differ from what Apply writes", id)
				}
			}
			check(0, tc.writeHome, tc.home, wantHome)
			check(other, tc.writeTo, tc.data, wantOther)
			if len(after) != len(before) {
				t.Fatalf("NumPages %d, want %d", len(after), len(before))
			}
			for id := range after {
				if id != 0 && id != int(other) && !bytes.Equal(after[id], before[id]) {
					t.Fatalf("page %d, which the change doesn't touch, changed", id)
				}
			}
		})
	}
}

// plReplayHeap returns a heap over h's file with no batch (replay mode): a
// memory pool's CreateFile file can't be reopened, so the pages are copied
// into a new CreateNamed file of p and opened with OpenHeap.
func plReplayHeap(t *testing.T, p *storage.Pool, h *storage.Heap) *storage.Heap {
	t.Helper()
	n := heapPages(t, p, h)
	f, err := p.CreateNamed(fmt.Sprintf("replay%d", h.File()), storage.Durable)
	if err != nil {
		t.Fatalf("test bug: CreateNamed: %v", err)
	}
	for i := 0; i < n; i++ {
		data := plPage(t, p, h.File(), storage.PageID(i))
		dkAllocWrite(t, p, f, data)
	}
	return opOpen(t, p, f)
}

// --- running a change again changes nothing ----------------------------------

func TestApplyAtAgainChangesNothing(t *testing.T) {
	for _, disk := range []bool{false, true} {
		t.Run(fmt.Sprintf("disk=%v", disk), func(t *testing.T) {
			pa, a := plHeap(t, disk)
			pb, b := heapNew(t)
			s := plBuild(t, pa, a)
			plBuild(t, pb, b)
			ops := []cpOp{
				cpDel(s),                              // frees four overflow pages
				cpIns(plCols, plRow(300, 3000, 3000)), // takes freed pages
				cpUpd(plCols, storage.RID{Page: 0, Slot: 2}, plRow(2, 256, 256)),
				cpUpd(plCols, storage.RID{Page: 0, Slot: 7}, plRow(7, plMiB, -1)),
			}
			chs := apPlanAll(t, pa, a, ops...)
			// r (a copy of a's pages) and b both replay; b never runs a
			// change twice.
			r := plReplayHeap(t, pa, a)
			for i, c := range chs {
				lsn := uint64(5 + i)
				what := fmt.Sprintf("change %d (%s) at LSN %d", i, apShowOp(ops[i]), lsn)
				plApplyAt(t, pa, r, c, lsn, what)
				plApplyAt(t, pb, b, c, lsn, what+" on the twin")
				dkFlush(t, pa, r.File())
				snap := plSnapshot(t, pa, r)
				for _, again := range []uint64{lsn, lsn - 1, 1} {
					w := fmt.Sprintf("%s, again at LSN %d", what, again)
					plApplyAt(t, pa, r, c, again, w)
					plUnchanged(t, pa, r, snap, w)
					plNoneDirty(t, pa, r, w)
					plSameReads(t, pa, r, pb, b, nil, w)
				}
			}
			snap := plSnapshot(t, pa, r)
			for i, c := range chs {
				plApplyAt(t, pa, r, c, uint64(5+i), fmt.Sprintf("the statement again: change %d", i))
			}
			plUnchanged(t, pa, r, snap, "after the statement again")
			plNoneDirty(t, pa, r, "after the statement again")
			plSameReads(t, pa, r, pb, b, nil, "after the statement again")
			plSameNext(t, pa, r, pb, b, "after every change ran again")
		})
	}
}

// --- errors and the batch rules ----------------------------------------------

func TestApplyAtLSNZero(t *testing.T) {
	// a holds the committed batch; b replays the same changes; c never sees a
	// failed call.
	pa, a := heapNew(t)
	pb, b := heapNew(t)
	pc, c := heapNew(t)
	var s storage.RID
	for _, x := range []struct {
		p *storage.Pool
		h *storage.Heap
	}{{pa, a}, {pb, b}, {pc, c}} {
		s = plBuild(t, x.p, x.h)
		// Free four overflow pages, so the planned insert takes free pages.
		heapDelete(t, x.p, x.h, s)
		plZeroLSNs(t, x.p, x.h)
	}
	ins := cpIns(plCols, plRow(400, 5000, 5000)) // takes the free pages
	del := cpDel(storage.RID{Page: 0, Slot: 3})
	chs := apPlanAll(t, pa, a, ins, del)
	for i, ch := range chs {
		what := fmt.Sprintf("change %d", i)
		plApplyAtFails(t, pa, a, ch, 0, what+" at LSN 0 with a committed batch")
		bpBeginFails(t, pa, a, what+": Begin after ApplyAt at LSN 0")
		plApplyAtFails(t, pb, b, ch, 0, what+" at LSN 0 in replay mode")
	}
	// The failed calls left b's free-page list as it was: its next inserts
	// match c's.
	plSameNext(t, pb, b, pc, c, "after ApplyAt at LSN 0")
	for i, ch := range chs {
		plApplyAt(t, pa, a, ch, uint64(5+i), fmt.Sprintf("change %d at LSN %d", i, 5+i))
	}
	bp := bpBegin(t, pa, a)
	bpAbort(t, pa, bp)
	if len(chs[0].Pages()) == 0 {
		t.Fatalf("test bug: the insert takes no page")
	}
	for _, id := range chs[0].Pages() {
		if got := plLSN(t, pa, a, id); got != 5 {
			t.Fatalf("PageLSN of page %d, taken by the insert = %d, want 5", id, got)
		}
	}
}

func TestApplyAtWhileBatchOpen(t *testing.T) {
	p, h := heapNew(t)
	plBuild(t, p, h)
	b := bpBegin(t, p, h)
	ch := bpPlan(t, p, b, plCols, plRow(500, 20, 5000))
	plApplyAtFails(t, p, h, ch, 5, "while the batch is open")
	// A Change from another heap is refused too.
	pt, tw := heapNew(t)
	plBuild(t, pt, tw)
	other := apPlanAll(t, pt, tw, cpDel(storage.RID{Page: 0, Slot: 1}))[0]
	plApplyAtFails(t, p, h, other, 5, "another heap's Change while the batch is open")
	if _, err := b.PlanInsert(plCols, plRow(501, 10, 10)); err != nil {
		t.Fatalf("the batch is no longer open after the refused ApplyAt: %v", err)
	}
	heapPinned0(t, p, "PlanInsert")
	bpAbort(t, p, b)
}

func TestApplyAtCountsTowardCommittedBatch(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		t.Run(fmt.Sprintf("mixed=%v", mixed), func(t *testing.T) {
			p, h := heapNew(t)
			plBuild(t, p, h)
			chs := apPlanAll(t, p, h,
				cpIns(plCols, plRow(600, 30, 30)),
				cpUpd(plCols, storage.RID{Page: 0, Slot: 4}, plRow(4, 256, 256)),
				cpDel(storage.RID{Page: 1, Slot: 0}),
			)
			for i, ch := range chs {
				what := fmt.Sprintf("change %d", i)
				if mixed && i == 1 {
					apApply(t, p, h, ch, what)
				} else {
					plApplyAt(t, p, h, ch, uint64(5+i), what)
				}
				if i < len(chs)-1 {
					bpBeginFails(t, p, h, what+": Begin with Applies pending")
					if _, err := h.Insert(plCols, plRow(700, 1, 1)); err == nil {
						t.Fatalf("%s: Insert with Applies pending succeeded", what)
					}
					heapPinned0(t, p, "refused Insert")
				}
			}
			b := bpBegin(t, p, h)
			bpAbort(t, p, b)
			heapInsert(t, p, h, plCols, plRow(701, 1, 1))
		})
	}
}

// TestApplyAtFailsLikeApply: a change whose predecessor wasn't applied is
// refused as Apply refuses it, and nothing changes.
func TestApplyAtFailsLikeApply(t *testing.T) {
	pa, a := heapNew(t)
	pb, b := heapNew(t)
	pc, c := heapNew(t)
	plBuild(t, pa, a)
	plBuild(t, pb, b)
	plBuild(t, pc, c)
	// The first insert takes a new slotted page; the second goes onto it.
	big := func(id int) cpOp { return cpIns(plCols, plRow(id, 256, 256)) }
	var ops []cpOp
	for i := 0; i < 12; i++ {
		ops = append(ops, big(800+i))
	}
	chs := apPlanAll(t, pa, a, ops...)
	n := heapPages(t, pb, b)
	last := -1
	for i, ch := range chs {
		if int(ch.RID().Page) >= n && i+1 < len(chs) && chs[i+1].RID().Page == ch.RID().Page {
			last = i + 1
			break
		}
	}
	if last < 0 {
		t.Fatalf("test bug: no insert follows one onto a new page")
	}
	plApplyAtFails(t, pb, b, chs[last], 9, "an insert onto a page that isn't there yet")
	plSameNext(t, pb, b, pc, c, "after the refused ApplyAt")
}

// --- PageLSN -----------------------------------------------------------------

func TestPageLSNOutOfRange(t *testing.T) {
	p, h := heapNew(t)
	plLSNFails(t, p, h, 0)
	plBuild(t, p, h)
	n := heapPages(t, p, h)
	plLSN(t, p, h, storage.PageID(n-1))
	for _, id := range []storage.PageID{storage.PageID(n), storage.PageID(n + 1), ^storage.PageID(0)} {
		plLSNFails(t, p, h, id)
	}
}

// TestPageLSNReadsBytes10To18 builds pages by hand: PageLSN is bytes 10..18
// read as a little-endian u64, and a new page reads 0.
func TestPageLSNReadsBytes10To18(t *testing.T) {
	p := storage.NewMemPool()
	f, err := p.CreateNamed("h", storage.Durable)
	if err != nil {
		t.Fatalf("CreateNamed: %v", err)
	}
	vals := []uint64{0, 0x0102030405060708, 1 << 63, 1}
	for _, v := range vals {
		hd, err := p.Allocate(f)
		if err != nil {
			t.Fatalf("Allocate: %v", err)
		}
		if _, err := storage.InitSlottedPage(hd.Data()); err != nil {
			t.Fatalf("InitSlottedPage: %v", err)
		}
		if v != 0 {
			binary.LittleEndian.PutUint64(hd.Data()[10:18], v)
			hd.Data()[9] = 0xFF // a neighbour byte that must not leak in
		}
		hd.Release()
	}
	h := opOpen(t, p, f)
	for id, v := range vals {
		if got := plLSN(t, p, h, storage.PageID(id)); got != v {
			t.Fatalf("PageLSN(%d) = %#x, want %#x", id, got, v)
		}
	}
}

// TestPageLSNEveryPageKind: slotted, overflow and free pages all carry the
// LSN of the change that wrote them, on a memory pool.
func TestPageLSNEveryPageKind(t *testing.T) {
	p, h := heapNew(t)
	plBuild(t, p, h)
	n0 := heapPages(t, p, h)
	ins := apPlanAll(t, p, h, cpIns(plCols, plRow(900, 5000, -1)))[0]
	plApplyAt(t, p, h, ins, 3, "insert")
	n1 := heapPages(t, p, h)
	if n1 <= n0 {
		t.Fatalf("test bug: the insert took no new page")
	}
	for id := n0; id < n1; id++ {
		if got := plLSN(t, p, h, storage.PageID(id)); got != 3 {
			t.Fatalf("new page %d: PageLSN = %d, want 3", id, got)
		}
	}
	if got := plLSN(t, p, h, ins.RID().Page); got != 3 {
		t.Fatalf("home page %d: PageLSN = %d, want 3", ins.RID().Page, got)
	}
	del := apPlanAll(t, p, h, cpDel(ins.RID()))[0]
	plApplyAt(t, p, h, del, 4, "delete")
	for id := n0; id < n1; id++ {
		if storage.PageID(id) == ins.RID().Page {
			continue
		}
		// Freed overflow pages are written with the free marker.
		if got := plLSN(t, p, h, storage.PageID(id)); got != 4 {
			t.Fatalf("freed page %d: PageLSN = %d, want 4", id, got)
		}
	}
	if got := plLSN(t, p, h, ins.RID().Page); got != 4 {
		t.Fatalf("home page after the delete: PageLSN = %d, want 4", got)
	}
	// Bytes set by hand on a free page are read back as they are.
	for id := n0; id < n1; id++ {
		if storage.PageID(id) == ins.RID().Page {
			continue
		}
		plSetLSN(t, p, h, storage.PageID(id), 0xA1B2C3D4E5F60718)
		if got := plLSN(t, p, h, storage.PageID(id)); got != 0xA1B2C3D4E5F60718 {
			t.Fatalf("free page %d: PageLSN = %#x after setting it by hand", id, got)
		}
	}
}

func TestPageLSNSurvivesFlushAndReopen(t *testing.T) {
	dir := t.TempDir()
	p := plPool(t, dir, 8)
	f := dkCreate(t, p, "t.heap", storage.Durable)
	h := opOpen(t, p, f)
	var lsn uint64
	for _, ops := range [][]cpOp{
		{cpIns(plCols, plRow(1, 20, 20)), cpIns(plCols, plRow(2, plMiB, -1)), cpIns(plCols, plRow(3, 5000, 300))},
		{cpUpd(plCols, storage.RID{Page: 0, Slot: 0}, plRow(1, 256, 9000)), cpDel(storage.RID{Page: 0, Slot: 2})},
	} {
		for _, c := range apPlanAll(t, p, h, ops...) {
			lsn += 7
			plApplyAt(t, p, h, c, lsn, fmt.Sprintf("LSN %d", lsn))
		}
	}
	n := heapPages(t, p, h)
	want := make([]uint64, n)
	for i := range want {
		want[i] = plLSN(t, p, h, storage.PageID(i))
		if want[i] == 0 || want[i] > lsn || want[i]%7 != 0 {
			t.Fatalf("page %d: PageLSN = %d, want one of the LSNs used", i, want[i])
		}
	}
	dkFlush(t, p, f)
	for i := range want {
		if got := plLSN(t, p, h, storage.PageID(i)); got != want[i] {
			t.Fatalf("after FlushFile: PageLSN(%d) = %d, want %d", i, got, want[i])
		}
	}
	dkClose(t, p)
	p = plPool(t, dir, 8)
	defer p.Close()
	f = dkOpenNamed(t, p, "t.heap")
	h = opOpen(t, p, f)
	for i := range want {
		if got := plLSN(t, p, h, storage.PageID(i)); got != want[i] {
			t.Fatalf("after a reopen: PageLSN(%d) = %d, want %d", i, got, want[i])
		}
	}
}

func TestPageLSNLeavesDirtyFlag(t *testing.T) {
	for _, disk := range []bool{false, true} {
		t.Run(fmt.Sprintf("disk=%v", disk), func(t *testing.T) {
			p, h := plHeap(t, disk)
			for i := 0; i < 40; i++ {
				heapInsert(t, p, h, plCols, plRow(i, 200, 300))
			}
			heapInsert(t, p, h, plCols, plRow(99, 5000, 5000))
			n := heapPages(t, p, h)
			if err := p.FlushFile(h.File()); err != nil {
				t.Fatalf("FlushFile: %v", err)
			}
			for i := 0; i < n; i++ {
				plLSN(t, p, h, storage.PageID(i))
				plNoneDirty(t, p, h, fmt.Sprintf("PageLSN(%d) after FlushFile", i))
			}
			// A dirty page stays dirty.
			dirty := storage.PageID(1)
			plSetLSN(t, p, h, dirty, 3)
			if got := plLSN(t, p, h, dirty); got != 3 {
				t.Fatalf("PageLSN(%d) = %d, want 3", dirty, got)
			}
			if d, err := p.IsDirty(h.File(), dirty); err != nil || !d {
				t.Fatalf("IsDirty(%d) after PageLSN = %v, %v; want true", dirty, d, err)
			}
		})
	}
}

// --- replay over every mix of before and after pages -------------------------

// plModel is what a heap should hold: each live row by RID.
type plModel struct {
	rows map[storage.RID][]value.Value
	next int // the next row id
}

func plNewModel() *plModel {
	return &plModel{rows: map[storage.RID][]value.Value{}, next: 1}
}

func plRIDLess(a, b storage.RID) int {
	if a.Page != b.Page {
		return int(a.Page) - int(b.Page)
	}
	return int(a.Slot) - int(b.Slot)
}

// gen returns n ops for one statement: inserts, and updates and deletes of
// rows that exist before it, never naming a RID twice. Rows for which prefer
// holds are picked first. length gives each TEXT value's length.
func (m *plModel) gen(rng *rand.Rand, n int, length func() int, prefer func(storage.RID) bool) []cpOp {
	live := slices.SortedFunc(maps.Keys(m.rows), plRIDLess)
	rng.Shuffle(len(live), func(i, j int) { live[i], live[j] = live[j], live[i] })
	if prefer != nil {
		slices.SortStableFunc(live, func(a, b storage.RID) int {
			pa, pb := prefer(a), prefer(b)
			switch {
			case pa == pb:
				return 0
			case pa:
				return -1
			default:
				return 1
			}
		})
	}
	var ops []cpOp
	for len(ops) < n {
		r := rng.Intn(100)
		switch {
		case r < 45 || len(live) == 0:
			ops = append(ops, cpIns(plCols, plRow(m.next, length(), length())))
			m.next++
		case r < 80:
			ops = append(ops, cpUpd(plCols, live[0], plRow(m.next, length(), length())))
			live = live[1:]
			m.next++
		default:
			ops = append(ops, cpDel(live[0]))
			live = live[1:]
		}
	}
	return ops
}

// apply records ops, planned as chs.
func (m *plModel) apply(ops []cpOp, chs []storage.Change) {
	for i, op := range ops {
		switch op.kind {
		case storage.ChangeInsert:
			m.rows[chs[i].RID()] = op.row
		case storage.ChangeUpdate:
			m.rows[op.rid] = op.row
		default:
			delete(m.rows, op.rid)
		}
	}
}

// plWantModel checks that h's Scan returns exactly m's rows.
func plWantModel(t *testing.T, p *storage.Pool, h *storage.Heap, m *plModel, what string) {
	t.Helper()
	es := plEntries(t, p, h)
	seen := map[storage.RID]bool{}
	for _, e := range es {
		want, ok := m.rows[e.rid]
		if !ok {
			t.Fatalf("%s: Scan returned %s, which the model doesn't hold", what, plShowEntry(e))
		}
		if seen[e.rid] {
			t.Fatalf("%s: Scan returned %v twice", what, e.rid)
		}
		seen[e.rid] = true
		if !slices.Equal(e.row, want) {
			t.Fatalf("%s: Scan row at %v = %s, want %s", what, e.rid, heapShow(e.row), heapShow(want))
		}
	}
	if len(es) != len(m.rows) {
		t.Fatalf("%s: Scan returned %d rows, want %d", what, len(es), len(m.rows))
	}
}

// plCodec passes each Change through Encode and DecodeChange, as replay
// from the log would.
func plCodec(t *testing.T, chs []storage.Change) []storage.Change {
	t.Helper()
	out := make([]storage.Change, len(chs))
	for i, c := range chs {
		d, err := storage.DecodeChange(c.Encode())
		if err != nil {
			t.Fatalf("test bug: DecodeChange: %v", err)
		}
		out[i] = d
	}
	return out
}

// plOpenBytes writes data as dir/t.heap and opens it as a heap through a
// new 8-frame pool, which the caller closes.
func plOpenBytes(t *testing.T, dir string, data []byte) (*storage.Pool, *storage.Heap) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "t.heap"), data, 0o644); err != nil {
		t.Fatalf("test bug: WriteFile: %v", err)
	}
	p := plPool(t, dir, 8)
	f := dkOpenNamed(t, p, "t.heap")
	return p, opOpen(t, p, f)
}

func plFilePage(data []byte, i int) []byte {
	return data[i*storage.PageSize : (i+1)*storage.PageSize]
}

// plTouched returns the pages that differ between the before- and
// after-file, and how many pages the after-file adds.
func plTouched(before, after []byte) (diff []int, extra int) {
	nb, na := len(before)/storage.PageSize, len(after)/storage.PageSize
	for i := 0; i < nb; i++ {
		if !bytes.Equal(plFilePage(before, i), plFilePage(after, i)) {
			diff = append(diff, i)
		}
	}
	return diff, na - nb
}

// plCheckMixes builds every file that takes each page from before or after
// (plus any prefix of the after-file's extra pages), replays chs with lsns
// on it, and checks that the result is the after-file's Scan, NumPages and
// next-insert RIDs. It returns the number of mixes.
func plCheckMixes(t *testing.T, before, after []byte, chs []storage.Change, lsns []uint64, what string) int {
	t.Helper()
	dir := t.TempDir()
	p, h := plOpenBytes(t, dir, after)
	wantScan := plEntries(t, p, h)
	wantPages := heapPages(t, p, h)
	wantNext, wantNextPages := plNextInserts(t, p, h, 900000)
	dkClose(t, p)

	diff, extra := plTouched(before, after)
	nb := len(before) / storage.PageSize
	mixes := 0
	for mask := 0; mask < 1<<len(diff); mask++ {
		for pre := 0; pre <= extra; pre++ {
			data := slices.Clone(before)
			var from []int
			for j, i := range diff {
				if mask>>j&1 == 1 {
					copy(plFilePage(data, i), plFilePage(after, i))
					from = append(from, i)
				}
			}
			data = append(data, after[nb*storage.PageSize:(nb+pre)*storage.PageSize]...)
			w := fmt.Sprintf("%s: pages %v from the after-file of %v, plus %d of its %d extra pages", what, from, diff, pre, extra)
			p, h := plOpenBytes(t, dir, data)
			for i, c := range chs {
				plApplyAt(t, p, h, c, lsns[i], fmt.Sprintf("%s: change %d", w, i))
			}
			plSameEntries(t, w, plEntries(t, p, h), wantScan)
			if n := heapPages(t, p, h); n != wantPages {
				t.Fatalf("%s: NumPages = %d, want %d", w, n, wantPages)
			}
			next, nextPages := plNextInserts(t, p, h, 900000)
			if !slices.Equal(next, wantNext) {
				t.Fatalf("%s: next inserts got RIDs %v, want %v", w, next, wantNext)
			}
			if nextPages != wantNextPages {
				t.Fatalf("%s: NumPages after the next inserts = %d, want %d", w, nextPages, wantNextPages)
			}
			dkClose(t, p)
			mixes++
		}
	}
	return mixes
}

func plReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	return b
}

func TestApplyAtReplaysAnyMixOfPages(t *testing.T) {
	const perCount = 3   // statements checked for each number of changes
	const perTouched = 2 // statements checked for each number of pages touched
	dir := t.TempDir()
	p := plPool(t, dir, 64)
	defer p.Close()
	f := dkCreate(t, p, "t.heap", storage.Durable)
	h := opOpen(t, p, f)
	path := filepath.Join(dir, "t.heap")
	rng := rand.New(rand.NewSource(61))
	m := plNewModel()
	length := func() int {
		r := rng.Intn(100)
		switch {
		case r < 8:
			return -1
		case r < 55:
			return rng.Intn(60)
		case r < 85:
			return 100 + rng.Intn(157)
		default:
			return 257 + rng.Intn(4800) // one or two overflow pages
		}
	}
	var lsn uint64
	checked := map[int]int{}   // statements checked, by number of changes
	byTouched := map[int]int{} // statements checked, by pages touched
	sawExtra := false
	enough := func() bool {
		for n := 1; n <= 6; n++ {
			if checked[n] < perCount {
				return false
			}
		}
		for k := 1; k <= 8; k++ {
			if byTouched[k] < perTouched {
				return false
			}
		}
		return sawExtra
	}
	for s := 0; s < 3000 && !enough(); s++ {
		before := plReadFile(t, path)
		n := 1 + rng.Intn(6)
		if s < 3 {
			n = 6 // a few rows to start from
		}
		ops := m.gen(rng, n, length, nil)
		chs := apPlanAll(t, p, h, ops...)
		lsns := make([]uint64, len(chs))
		for i, c := range chs {
			lsn++
			lsns[i] = lsn
			plApplyAt(t, p, h, c, lsn, fmt.Sprintf("statement %d change %d", s, i))
		}
		m.apply(ops, chs)
		dkFlush(t, p, f)
		after := plReadFile(t, path)
		diff, extra := plTouched(before, after)
		touched := len(diff) + extra
		if touched < 1 || touched > 8 || (checked[n] >= perCount && byTouched[touched] >= perTouched) {
			continue
		}
		checked[n]++
		byTouched[touched]++
		sawExtra = sawExtra || (extra > 0 && len(diff) > 0)
		plCheckMixes(t, before, after, plCodec(t, chs), lsns, fmt.Sprintf("statement %d (%d changes)", s, n))
	}
	if !enough() {
		t.Fatalf("test bug: statements checked by changes %v, by pages touched %v, one growing the file %v", checked, byTouched, sawExtra)
	}
	plWantModel(t, p, h, m, "the built heap")
}

// --- a killed statement, replayed after a reopen -----------------------------

func TestApplyAtReplayAfterKill(t *testing.T) {
	dir := t.TempDir()
	p := plPool(t, dir, 8)
	f := dkCreate(t, p, "t.heap", storage.Durable)
	h := opOpen(t, p, f)
	defer func() { p.Close() }()
	rng := rand.New(rand.NewSource(6161))
	m := plNewModel()
	isBig := func(row []value.Value) bool {
		return len(row[1].S) >= plMiB || len(row[2].S) >= plMiB
	}
	var lsn uint64
	toBig, fromBig, partial := 0, 0, 0
	for s := 0; s < 200; s++ {
		bigLive := 0
		for _, row := range m.rows {
			if isBig(row) {
				bigLive++
			}
		}
		allowBig := 2 - bigLive
		length := func() int {
			r := rng.Intn(1000)
			switch {
			case r < 15 && allowBig > 0:
				allowBig--
				return plMiB
			case r < 80:
				return -1
			case r < 600:
				return rng.Intn(80)
			case r < 880:
				return 80 + rng.Intn(177)
			default:
				return 257 + rng.Intn(9000)
			}
		}
		prefer := func(rid storage.RID) bool { return isBig(m.rows[rid]) }
		ops := m.gen(rng, 1+rng.Intn(20), length, prefer)
		for _, op := range ops {
			if op.kind == storage.ChangeUpdate {
				if isBig(op.row) {
					toBig++
				}
				if isBig(m.rows[op.rid]) && !isBig(op.row) {
					fromBig++
				}
			}
		}
		chs := apPlanAll(t, p, h, ops...)
		lsns := make([]uint64, len(chs))
		for i := range chs {
			lsn++
			lsns[i] = lsn
		}
		k := rng.Intn(len(chs) + 1)
		if k > 0 && k < len(chs) {
			partial++
		}
		for i := 0; i < k; i++ {
			plApplyAt(t, p, h, chs[i], lsns[i], fmt.Sprintf("statement %d change %d before the kill", s, i))
		}
		dkClose(t, p) // no FlushFile: only evicted pages reached the file

		p = plPool(t, dir, 8)
		f = dkOpenNamed(t, p, "t.heap")
		h = opOpen(t, p, f)
		replay := plCodec(t, chs)
		what := fmt.Sprintf("statement %d (%d changes, killed after %d)", s, len(chs), k)
		for i, c := range replay {
			plApplyAt(t, p, h, c, lsns[i], fmt.Sprintf("%s: replay of change %d", what, i))
		}
		m.apply(ops, chs)
		plWantModel(t, p, h, m, what+": after the replay")
		dkFlush(t, p, f)

		n := heapPages(t, p, h)
		w0 := p.Stats().Writes
		for i, c := range replay {
			plApplyAt(t, p, h, c, lsns[i], fmt.Sprintf("%s: second replay of change %d", what, i))
		}
		if got := heapPages(t, p, h); got != n {
			t.Fatalf("%s: the second replay changed NumPages from %d to %d", what, n, got)
		}
		plNoneDirty(t, p, h, what+": after the second replay")
		dkFlush(t, p, f)
		if w := p.Stats().Writes; w != w0 {
			t.Fatalf("%s: the second replay led to %d page writes", what, w-w0)
		}
		if s%25 == 0 {
			plWantModel(t, p, h, m, what+": after the second replay")
		}
	}
	if toBig == 0 || fromBig == 0 || partial == 0 {
		t.Fatalf("test bug: updates to 1 MiB %d, from 1 MiB %d, partly applied statements %d", toBig, fromBig, partial)
	}
}
