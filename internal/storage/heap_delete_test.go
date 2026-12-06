package storage_test

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 11: heap delete with tombstones and slot reuse (D-15, D-16, D-17, D-46).
// Helpers shared with heap_test.go (heapNew, heapInsert, heapScanAll, ...).

// --- helpers ----------------------------------------------------------------

func heapDelete(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID) {
	t.Helper()
	if err := h.Delete(rid); err != nil {
		t.Fatalf("Delete(%v): %v", rid, err)
	}
	heapPinned0(t, p, fmt.Sprintf("Delete(%v)", rid))
}

// heapDeleteFails checks that Delete(rid) returns a *dberr.ExecError, leaves
// no pin, and leaves the scan and NumPages unchanged.
func heapDeleteFails(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, rid storage.RID) {
	t.Helper()
	before := heapScanAll(t, p, h, cols)
	pagesBefore := heapPages(t, p, h)
	err := h.Delete(rid)
	heapWantErr[*dberr.ExecError](t, fmt.Sprintf("Delete(%v)", rid), err)
	heapPinned0(t, p, fmt.Sprintf("failed Delete(%v)", rid))
	if n := heapPages(t, p, h); n != pagesBefore {
		t.Fatalf("failed Delete(%v) changed NumPages from %d to %d", rid, pagesBefore, n)
	}
	heapWantEntries(t, fmt.Sprintf("scan after failed Delete(%v)", rid), heapScanAll(t, p, h, cols), before)
}

func heapGetFails(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, rid storage.RID) {
	t.Helper()
	_, err := h.Get(cols, rid)
	heapWantErr[*dberr.ExecError](t, fmt.Sprintf("Get(%v) of a deleted row", rid), err)
	heapPinned0(t, p, "failed Get")
}

// heapRowsToFill returns how many heapTextRow(_, textLen) rows exactly fill
// nPages pages: inserting one more would allocate page nPages.
func heapRowsToFill(t *testing.T, nPages, textLen int) int {
	t.Helper()
	p, h := heapNew(t)
	for i := 0; i < 100_000; i++ {
		if heapInsert(t, p, h, heapIT, heapTextRow(i, textLen)).Page == storage.PageID(nPages) {
			return i
		}
	}
	t.Fatalf("test bug: %d pages never filled", nPages)
	return 0
}

// heapFill inserts rows 0..n-1 of textLen and returns them in insert order.
func heapFill(t *testing.T, p *storage.Pool, h *storage.Heap, n, textLen int) []heapEntry {
	t.Helper()
	out := make([]heapEntry, n)
	for i := 0; i < n; i++ {
		row := heapTextRow(i, textLen)
		out[i] = heapEntry{heapInsert(t, p, h, heapIT, row), row}
	}
	return out
}

func heapOnPage(es []heapEntry, pg storage.PageID) []heapEntry {
	var out []heapEntry
	for _, e := range es {
		if e.rid.Page == pg {
			out = append(out, e)
		}
	}
	return out
}

// heapWithout returns es minus the entries whose RID is in gone, keeping order.
func heapWithout(es []heapEntry, gone map[storage.RID]bool) []heapEntry {
	var out []heapEntry
	for _, e := range es {
		if !gone[e.rid] {
			out = append(out, e)
		}
	}
	return out
}

func heapSortEntries(es []heapEntry) {
	sort.Slice(es, func(i, j int) bool { return heapLess(es[i].rid, es[j].rid) })
}

// --- acceptance: deleted row is gone from Get and Scan ------------------------

func TestHeapDeleteHidesRowFromGetAndScan(t *testing.T) {
	p, h := heapNew(t)
	all := heapFill(t, p, h, 5, 20)
	heapDelete(t, p, h, all[2].rid)
	heapGetFails(t, p, h, heapIT, all[2].rid)
	heapWantEntries(t, "scan", heapScanAll(t, p, h, heapIT), heapWithout(all, map[storage.RID]bool{all[2].rid: true}))
	for _, i := range []int{0, 1, 3, 4} {
		heapWantRow(t, fmt.Sprintf("Get row %d", i), heapGet(t, p, h, heapIT, all[i].rid), all[i].row)
	}
}

func TestHeapDeleteOnlyRow(t *testing.T) {
	p, h := heapNew(t)
	all := heapFill(t, p, h, 1, 20)
	heapDelete(t, p, h, all[0].rid)
	heapGetFails(t, p, h, heapIT, all[0].rid)
	if got := heapScanAll(t, p, h, heapIT); len(got) != 0 {
		t.Fatalf("scan after deleting the only row returned %d rows", len(got))
	}
}

func TestHeapDeleteFirstAndLastSlotOfPage(t *testing.T) {
	p, h := heapNew(t)
	all := heapFill(t, p, h, 6, 20)
	gone := map[storage.RID]bool{all[0].rid: true, all[5].rid: true}
	heapDelete(t, p, h, all[0].rid)
	heapDelete(t, p, h, all[5].rid)
	heapGetFails(t, p, h, heapIT, all[0].rid)
	heapGetFails(t, p, h, heapIT, all[5].rid)
	heapWantEntries(t, "scan", heapScanAll(t, p, h, heapIT), heapWithout(all, gone))
}

// Scan must step over pages whose rows are all deleted, wherever they are.
func TestHeapScanSkipsFullyDeletedPages(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pages []storage.PageID
	}{
		{"first page", []storage.PageID{0}},
		{"middle page", []storage.PageID{1}},
		{"last page", []storage.PageID{3}},
		{"two adjacent middle pages", []storage.PageID{1, 2}},
		{"first and last", []storage.PageID{0, 3}},
		{"every page", []storage.PageID{0, 1, 2, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, h := heapNew(t)
			n := heapRowsToFill(t, 3, 100) + 5 // three full pages and part of a fourth
			all := heapFill(t, p, h, n, 100)
			if np := heapPages(t, p, h); np != 4 {
				t.Fatalf("test bug: NumPages = %d, want 4", np)
			}
			gone := map[storage.RID]bool{}
			for _, pg := range tc.pages {
				for _, e := range heapOnPage(all, pg) {
					heapDelete(t, p, h, e.rid)
					gone[e.rid] = true
				}
			}
			heapWantEntries(t, "scan", heapScanAll(t, p, h, heapIT), heapWithout(all, gone))
			for rid := range gone {
				heapGetFails(t, p, h, heapIT, rid)
			}
		})
	}
}

// --- acceptance: RID stability under deletes ------------------------------------

func TestHeapDeleteEveryOtherOf300(t *testing.T) {
	for _, parity := range []int{0, 1} {
		t.Run(fmt.Sprintf("delete index%%2==%d", parity), func(t *testing.T) {
			p, h := heapNew(t)
			all := heapFill(t, p, h, 300, 100)
			if all[len(all)-1].rid.Page < 2 {
				t.Fatalf("test needs several pages, last RID %v", all[len(all)-1].rid)
			}
			gone := map[storage.RID]bool{}
			for i, e := range all {
				if i%2 == parity {
					heapDelete(t, p, h, e.rid)
					gone[e.rid] = true
				}
			}
			survivors := heapWithout(all, gone)
			if len(survivors) != 150 {
				t.Fatalf("test bug: %d survivors", len(survivors))
			}
			for _, e := range survivors {
				heapWantRow(t, fmt.Sprintf("Get(%v) survivor", e.rid), heapGet(t, p, h, heapIT, e.rid), e.row)
			}
			for rid := range gone {
				heapGetFails(t, p, h, heapIT, rid)
			}
			heapWantEntries(t, "scan", heapScanAll(t, p, h, heapIT), survivors)
		})
	}
}

// --- acceptance: Delete errors ----------------------------------------------------

func TestHeapDeleteOnEmptyHeapFails(t *testing.T) {
	p, h := heapNew(t)
	for _, rid := range []storage.RID{{}, {Page: 0, Slot: 1}, {Page: 1}, {Page: math.MaxUint32, Slot: math.MaxUint16}} {
		heapDeleteFails(t, p, h, heapIT, rid)
		if n := heapPages(t, p, h); n != 0 {
			t.Fatalf("NumPages = %d after failed Delete on empty heap, want 0", n)
		}
	}
}

func TestHeapDeleteOutOfRangeFails(t *testing.T) {
	p, h := heapNew(t)
	n := heapRowsToFill(t, 2, 100) + 7 // two full pages and part of a third
	all := heapFill(t, p, h, n, 100)
	np := heapPages(t, p, h)
	if np != 3 {
		t.Fatalf("test bug: NumPages = %d, want 3", np)
	}
	slots := map[storage.PageID]int{}
	for _, e := range all {
		slots[e.rid.Page]++
	}
	bad := []storage.RID{
		{Page: storage.PageID(np), Slot: 0},
		{Page: storage.PageID(np + 1), Slot: 0},
		{Page: math.MaxUint32, Slot: 0},
	}
	for pg := 0; pg < np; pg++ {
		c := slots[storage.PageID(pg)]
		bad = append(bad,
			storage.RID{Page: storage.PageID(pg), Slot: storage.SlotID(c)},
			storage.RID{Page: storage.PageID(pg), Slot: storage.SlotID(c + 1)},
			storage.RID{Page: storage.PageID(pg), Slot: math.MaxUint16},
		)
	}
	for _, rid := range bad {
		heapDeleteFails(t, p, h, heapIT, rid)
	}
	// The last valid slot of each page and slot 0 still delete fine.
	gone := map[storage.RID]bool{}
	for pg := 0; pg < np; pg++ {
		c := slots[storage.PageID(pg)]
		for _, s := range []int{0, c - 1} {
			rid := storage.RID{Page: storage.PageID(pg), Slot: storage.SlotID(s)}
			heapDelete(t, p, h, rid)
			gone[rid] = true
		}
	}
	heapWantEntries(t, "scan", heapScanAll(t, p, h, heapIT), heapWithout(all, gone))
}

func TestHeapDeleteTwiceFails(t *testing.T) {
	p, h := heapNew(t)
	all := heapFill(t, p, h, 4, 20)
	for _, i := range []int{0, 2, 3} {
		heapDelete(t, p, h, all[i].rid)
		heapDeleteFails(t, p, h, heapIT, all[i].rid)
		heapDeleteFails(t, p, h, heapIT, all[i].rid)
	}
	heapWantEntries(t, "scan", heapScanAll(t, p, h, heapIT), []heapEntry{all[1]})
}

// A failed second Delete must not free the slot twice: after it, only one
// insert may reuse the slot; the next must not overwrite the first.
func TestHeapDeleteTwiceFreesSlotOnce(t *testing.T) {
	p, h := heapNew(t)
	all := heapFill(t, p, h, 3, 20)
	heapDelete(t, p, h, all[1].rid)
	heapDeleteFails(t, p, h, heapIT, all[1].rid)
	x := heapTextRow(50, 20)
	y := heapTextRow(51, 20)
	rx := heapInsert(t, p, h, heapIT, x)
	if rx != all[1].rid {
		t.Fatalf("Insert after delete got %v, want reused %v", rx, all[1].rid)
	}
	ry := heapInsert(t, p, h, heapIT, y)
	for _, e := range []heapEntry{all[0], all[2], {rx, x}} {
		if ry == e.rid {
			t.Fatalf("second Insert got live RID %v (slot handed out twice)", ry)
		}
	}
	heapWantRow(t, "Get x", heapGet(t, p, h, heapIT, rx), x)
	heapWantRow(t, "Get y", heapGet(t, p, h, heapIT, ry), y)
	want := []heapEntry{all[0], {rx, x}, all[2], {ry, y}}
	heapSortEntries(want)
	heapWantEntries(t, "scan", heapScanAll(t, p, h, heapIT), want)
}

func TestHeapDeleteOnlyTouchesItsOwnHeap(t *testing.T) {
	p := storage.NewMemPool()
	a := heapOn(t, p)
	b := heapOn(t, p)
	ea := heapFill(t, p, a, 3, 20)
	eb := heapFill(t, p, b, 3, 30)
	heapDelete(t, p, a, ea[0].rid)
	heapWantEntries(t, "scan b", heapScanAll(t, p, b, heapIT), eb)
	heapWantEntries(t, "scan a", heapScanAll(t, p, a, heapIT), ea[1:])
	// b has a row at the same RID, a does not any more.
	heapWantRow(t, "Get b", heapGet(t, p, b, heapIT, eb[0].rid), eb[0].row)
	heapDeleteFails(t, p, a, heapIT, ea[0].rid)
}

// --- acceptance: slot reuse on a one-page heap -----------------------------------

func TestHeapInsertReusesDeletedSlotOnOnePage(t *testing.T) {
	for _, tc := range []struct {
		name    string
		textLen int
	}{
		{"same size as B", 20},
		{"smaller than B", 8},
		{"larger than B", 300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, h := heapNew(t)
			all := heapFill(t, p, h, 3, 20) // A, B, C
			if all[2].rid.Page != 0 {
				t.Fatalf("test bug: rows span pages")
			}
			heapDelete(t, p, h, all[1].rid)
			row := heapTextRow(99, tc.textLen)
			rid := heapInsert(t, p, h, heapIT, row)
			if rid != all[1].rid {
				t.Fatalf("Insert after deleting B got %v, want B's old RID %v", rid, all[1].rid)
			}
			// Step 13: a TEXT over 256 bytes spills into one overflow page.
			wantPages := 1
			if tc.textLen > 256 {
				wantPages = 2
			}
			if n := heapPages(t, p, h); n != wantPages {
				t.Fatalf("NumPages = %d, want %d", n, wantPages)
			}
			heapWantEntries(t, "scan", heapScanAll(t, p, h, heapIT), []heapEntry{all[0], {rid, row}, all[2]})
		})
	}
}

// --- acceptance: lowest page with room (decided 2026-12-05) ------------------------

func TestHeapInsertIntoFreedSlotOnFullPages(t *testing.T) {
	k := heapRowsToFill(t, 3, 100)
	for _, tc := range []struct {
		name string
		pick func(onPage0 []heapEntry) heapEntry
	}{
		{"first slot", func(es []heapEntry) heapEntry { return es[0] }},
		{"middle slot", func(es []heapEntry) heapEntry { return es[len(es)/2] }},
		{"last slot", func(es []heapEntry) heapEntry { return es[len(es)-1] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, h := heapNew(t)
			all := heapFill(t, p, h, k, 100)
			if n := heapPages(t, p, h); n != 3 {
				t.Fatalf("test bug: NumPages = %d, want 3", n)
			}
			victim := tc.pick(heapOnPage(all, 0))
			heapDelete(t, p, h, victim.rid)
			row := heapTextRow(9000, 100)
			rid := heapInsert(t, p, h, heapIT, row)
			if rid != victim.rid {
				t.Fatalf("Insert got %v, want the freed slot %v", rid, victim.rid)
			}
			if n := heapPages(t, p, h); n != 3 {
				t.Fatalf("NumPages = %d after reuse, want 3", n)
			}
			heapWantRow(t, "Get reused RID", heapGet(t, p, h, heapIT, rid), row)
			// The heap is full again: the next row needs a new page.
			next := heapInsert(t, p, h, heapIT, heapTextRow(9001, 100))
			if next != (storage.RID{Page: 3, Slot: 0}) {
				t.Fatalf("Insert into full heap got %v, want {3 0}", next)
			}
		})
	}
}

// With free slots on pages 0 and 1 and a last page that still has room, each
// insert goes to the lowest page with room, not to the last page.
func TestHeapInsertPrefersLowestPageWithRoom(t *testing.T) {
	p, h := heapNew(t)
	n := heapRowsToFill(t, 3, 100) + 3 // three full pages, a fourth with room
	all := heapFill(t, p, h, n, 100)
	if np := heapPages(t, p, h); np != 4 {
		t.Fatalf("test bug: NumPages = %d, want 4", np)
	}
	on1 := heapOnPage(all, 1)
	on0 := heapOnPage(all, 0)
	v1 := on1[len(on1)/2]
	v0 := on0[len(on0)/2]
	// Delete the page-1 row first so neither delete order nor recency decides.
	heapDelete(t, p, h, v1.rid)
	heapDelete(t, p, h, v0.rid)
	r0 := heapInsert(t, p, h, heapIT, heapTextRow(9000, 100))
	if r0 != v0.rid {
		t.Fatalf("first Insert got %v, want page 0's freed slot %v", r0, v0.rid)
	}
	r1 := heapInsert(t, p, h, heapIT, heapTextRow(9001, 100))
	if r1 != v1.rid {
		t.Fatalf("second Insert got %v, want page 1's freed slot %v", r1, v1.rid)
	}
	r3 := heapInsert(t, p, h, heapIT, heapTextRow(9002, 100))
	if r3.Page != 3 {
		t.Fatalf("third Insert got %v, want page 3 (the only page with room)", r3)
	}
	if np := heapPages(t, p, h); np != 4 {
		t.Fatalf("NumPages = %d, want 4", np)
	}
}

// A freed slot whose space can't hold the new row is skipped.
func TestHeapInsertSkipsPageWhoseFreedSpaceIsTooSmall(t *testing.T) {
	p, h := heapNew(t)
	a := heapInsert(t, p, h, heapIT, heapTextRow(0, 20))
	c := heapInsert(t, p, h, heapIT, heapTextRow(1, 20))
	cols, big := heapIntBoolRow(t, storage.MaxRowSize)
	rb := heapInsert(t, p, h, cols, big)
	if rb != (storage.RID{Page: 1, Slot: 0}) {
		t.Fatalf("test bug: max-size row at %v, want {1 0}", rb)
	}
	heapDelete(t, p, h, a)
	// Page 0 still holds c (more than 16 bytes), page 1 is full: a
	// MaxRowSize row fits neither.
	r := heapInsert(t, p, h, cols, big)
	if r != (storage.RID{Page: 2, Slot: 0}) {
		t.Fatalf("Insert of max-size row got %v, want {2 0}", r)
	}
	heapWantRow(t, "Get c", heapGet(t, p, h, heapIT, c), heapTextRow(1, 20))
	heapWantRow(t, "Get new big row", heapGet(t, p, h, cols, r), big)
	// A small row still fits page 0's freed slot.
	small := heapTextRow(2, 20)
	rs := heapInsert(t, p, h, heapIT, small)
	if rs != a {
		t.Fatalf("Insert of small row got %v, want page 0's freed slot %v", rs, a)
	}
}

// --- acceptance: emptied full page is refilled without allocating ------------------

func TestHeapRefillEmptiedPageAllocatesNothing(t *testing.T) {
	k1 := heapRowsToFill(t, 1, 100)
	k3 := heapRowsToFill(t, 3, 100)
	for _, tc := range []struct {
		name  string
		rows  int
		empty storage.PageID
	}{
		{"single full page", k1, 0},
		{"first of three full pages", k3, 0},
		{"middle of three full pages", k3, 1},
		{"last of three full pages", k3, 2},
		{"first page, last page has room", k3 + 4, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, h := heapNew(t)
			all := heapFill(t, p, h, tc.rows, 100)
			pagesBefore := heapPages(t, p, h)
			victims := heapOnPage(all, tc.empty)
			freed := map[storage.RID]bool{}
			for _, e := range victims {
				heapDelete(t, p, h, e.rid)
				freed[e.rid] = true
			}
			var added []heapEntry
			for i := range victims {
				row := heapTextRow(50_000+i, 100)
				rid := heapInsert(t, p, h, heapIT, row)
				if !freed[rid] {
					t.Fatalf("refill insert %d got %v, want one of page %d's freed slots", i, rid, tc.empty)
				}
				delete(freed, rid)
				added = append(added, heapEntry{rid, row})
			}
			if n := heapPages(t, p, h); n != pagesBefore {
				t.Fatalf("NumPages = %d after refill, want %d", n, pagesBefore)
			}
			gone := map[storage.RID]bool{}
			for _, e := range victims {
				gone[e.rid] = true
			}
			want := append(heapWithout(all, gone), added...)
			heapSortEntries(want)
			heapWantEntries(t, "scan after refill", heapScanAll(t, p, h, heapIT), want)
		})
	}
}

// One max-size row per page: deleting it leaves an empty page that takes a
// max-size row again.
func TestHeapMaxSizeRowReusesEmptiedPage(t *testing.T) {
	p, h := heapNew(t)
	cols, big := heapIntBoolRow(t, storage.MaxRowSize)
	r0 := heapInsert(t, p, h, cols, big)
	r1 := heapInsert(t, p, h, cols, big)
	if r0 != (storage.RID{}) || r1 != (storage.RID{Page: 1}) {
		t.Fatalf("test bug: max-size rows at %v, %v", r0, r1)
	}
	heapDelete(t, p, h, r0)
	r := heapInsert(t, p, h, cols, big)
	if r != r0 {
		t.Fatalf("Insert got %v, want %v", r, r0)
	}
	if n := heapPages(t, p, h); n != 2 {
		t.Fatalf("NumPages = %d, want 2", n)
	}
}

// --- acceptance: reused slot returns the new row -------------------------------------

func TestHeapReusedRIDReturnsNewRow(t *testing.T) {
	p, h := heapNew(t)
	all := heapFill(t, p, h, 3, 20)
	old := all[1]
	heapDelete(t, p, h, old.rid)
	newRow := []value.Value{value.Null(), value.Text("replacement")}
	rid := heapInsert(t, p, h, heapIT, newRow)
	if rid != old.rid {
		t.Fatalf("Insert got %v, want reused %v", rid, old.rid)
	}
	got := heapGet(t, p, h, heapIT, old.rid)
	heapWantRow(t, "Get old RID", got, newRow)
	if heapRowsEqual(got, old.row) {
		t.Fatalf("Get on reused RID returned the deleted row")
	}
	// The new row can itself be deleted, and the slot reused again.
	heapDelete(t, p, h, rid)
	heapGetFails(t, p, h, heapIT, rid)
	third := heapTextRow(77, 40)
	if r := heapInsert(t, p, h, heapIT, third); r != old.rid {
		t.Fatalf("third Insert got %v, want %v", r, old.rid)
	}
	heapWantRow(t, "Get after second reuse", heapGet(t, p, h, heapIT, old.rid), third)
}

// --- acceptance: Delete dirties the page --------------------------------------------

func TestHeapDeleteAfterFlushDirtiesPage(t *testing.T) {
	for _, pg := range []storage.PageID{0, 1, 2} {
		t.Run(fmt.Sprintf("page %d", pg), func(t *testing.T) {
			p, h := heapNew(t)
			all := heapFill(t, p, h, heapRowsToFill(t, 2, 100)+3, 100)
			victim := heapOnPage(all, pg)[1]
			if err := p.FlushFile(h.File()); err != nil {
				t.Fatalf("FlushFile: %v", err)
			}
			if d, err := p.IsDirty(h.File(), pg); err != nil || d {
				t.Fatalf("IsDirty after flush = %v, %v; want false, nil", d, err)
			}
			heapDelete(t, p, h, victim.rid)
			d, err := p.IsDirty(h.File(), pg)
			if err != nil {
				t.Fatalf("IsDirty: %v", err)
			}
			if !d {
				t.Fatalf("page %d not dirty after Delete following flush", pg)
			}
		})
	}
}

// --- acceptance: seeded random model check -------------------------------------------

type heapModel struct {
	live map[storage.RID][]value.Value
	dead map[storage.RID]bool // deleted and not reused
}

func (m *heapModel) check(t *testing.T, p *storage.Pool, h *storage.Heap, when string) {
	t.Helper()
	want := make([]heapEntry, 0, len(m.live))
	for rid, row := range m.live {
		heapWantRow(t, fmt.Sprintf("%s: Get(%v)", when, rid), heapGet(t, p, h, heapIT, rid), row)
		want = append(want, heapEntry{rid, row})
	}
	for rid := range m.dead {
		_, err := h.Get(heapIT, rid)
		heapWantErr[*dberr.ExecError](t, fmt.Sprintf("%s: Get(%v) deleted", when, rid), err)
		heapPinned0(t, p, "failed Get")
	}
	heapSortEntries(want)
	heapWantEntries(t, when+": scan", heapScanAll(t, p, h, heapIT), want)
}

// pickRID returns a random key of m, deterministically for a given rng state.
func heapPickRID(rng *rand.Rand, m map[storage.RID]bool) storage.RID {
	keys := make([]storage.RID, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return heapLess(keys[i], keys[j]) })
	return keys[rng.Intn(len(keys))]
}

func heapLiveKeys(m map[storage.RID][]value.Value) map[storage.RID]bool {
	out := make(map[storage.RID]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

// heapRandomRun drives ops random inserts and deletes against h and a model.
// rowFor returns the row for insert number i. With uniform true every row
// has the same encoded size, so the placement of each insert is predictable
// from the lowest-page-with-room rule.
func heapRandomRun(t *testing.T, seed int64, ops int, uniform bool, rowFor func(rng *rand.Rand, i int) []value.Value) {
	t.Helper()
	rng := rand.New(rand.NewSource(seed))
	p, h := heapNew(t)
	m := &heapModel{live: map[storage.RID][]value.Value{}, dead: map[storage.RID]bool{}}
	inserts, deletes, badDeletes := 0, 0, 0
	for op := 0; op < ops; op++ {
		r := rng.Intn(100)
		switch {
		case r < 8 && (len(m.dead) > 0 || len(m.live) > 0):
			// Delete that must fail: a deleted RID, or one out of range.
			var rid storage.RID
			np := heapPages(t, p, h)
			if len(m.dead) > 0 && rng.Intn(2) == 0 {
				rid = heapPickRID(rng, m.dead)
			} else {
				rid = storage.RID{Page: storage.PageID(np + rng.Intn(3)), Slot: storage.SlotID(rng.Intn(4))}
			}
			err := h.Delete(rid)
			heapWantErr[*dberr.ExecError](t, fmt.Sprintf("op %d: Delete(%v)", op, rid), err)
			heapPinned0(t, p, "failed Delete")
			if n := heapPages(t, p, h); n != np {
				t.Fatalf("op %d: failed Delete changed NumPages %d -> %d", op, np, n)
			}
			badDeletes++
		case r < 45 && len(m.live) > 0:
			rid := heapPickRID(rng, heapLiveKeys(m.live))
			heapDelete(t, p, h, rid)
			delete(m.live, rid)
			m.dead[rid] = true
			deletes++
		default:
			row := rowFor(rng, inserts)
			np := heapPages(t, p, h)
			lowestDead := storage.PageID(math.MaxUint32)
			for rid := range m.dead {
				if rid.Page < lowestDead {
					lowestDead = rid.Page
				}
			}
			rid := heapInsert(t, p, h, heapIT, row)
			if _, ok := m.live[rid]; ok {
				t.Fatalf("op %d: Insert returned live RID %v", op, rid)
			}
			if uniform {
				if len(m.dead) > 0 {
					if rid.Page != lowestDead || !m.dead[rid] {
						t.Fatalf("op %d: Insert got %v, want a freed slot on page %d (lowest page with room)", op, rid, lowestDead)
					}
					if n := heapPages(t, p, h); n != np {
						t.Fatalf("op %d: Insert allocated a page (%d -> %d) while page %d had a freed slot", op, np, n, lowestDead)
					}
				} else if np > 0 && int(rid.Page) != np-1 && !(int(rid.Page) == np && rid.Slot == 0) {
					t.Fatalf("op %d: Insert with no freed slots got %v, want the last page %d or {%d 0}", op, rid, np-1, np)
				}
			}
			delete(m.dead, rid)
			m.live[rid] = row
			inserts++
		}
		if op%250 == 249 {
			m.check(t, p, h, fmt.Sprintf("after op %d", op))
		}
	}
	m.check(t, p, h, "final")
	if inserts < 500 || deletes < 300 || badDeletes < 50 {
		t.Fatalf("test bug: weak mix: %d inserts, %d deletes, %d failing deletes", inserts, deletes, badDeletes)
	}
	if n := heapPages(t, p, h); n < 3 {
		t.Fatalf("test bug: heap only reached %d pages", n)
	}
}

func TestHeapRandomInsertDeleteUniformRows(t *testing.T) {
	for _, seed := range []int64{1, 2, 20261205} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			heapRandomRun(t, seed, 3000, true, func(_ *rand.Rand, i int) []value.Value {
				return heapTextRow(i, 100)
			})
		})
	}
}

func TestHeapRandomInsertDeleteMixedRows(t *testing.T) {
	for _, seed := range []int64{3, 4, 77} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			heapRandomRun(t, seed, 3000, false, func(rng *rand.Rand, i int) []value.Value {
				switch rng.Intn(10) {
				case 0:
					return []value.Value{value.Null(), value.Null()}
				case 1:
					return []value.Value{value.Int(int64(i)), value.Null()}
				case 2:
					return heapTextRow(i, 1000+rng.Intn(2500))
				default:
					return heapTextRow(i, 7+rng.Intn(300))
				}
			})
		})
	}
}
