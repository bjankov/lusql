package storage_test

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 12: heap update in place, with a forwarding slot when the row outgrows
// its page (D-16, D-17, D-20, D-21, D-46). Helpers shared with heap_test.go
// and heap_delete_test.go (heapNew, heapInsert, heapScanAll, ...).

// --- helpers ----------------------------------------------------------------

func updUpdate(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, rid storage.RID, row []value.Value) {
	t.Helper()
	if err := h.Update(cols, rid, row); err != nil {
		t.Fatalf("Update(%v, %s): %v", rid, heapShow(row), err)
	}
	heapPinned0(t, p, fmt.Sprintf("Update(%v)", rid))
}

func updLocate(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID) storage.RID {
	t.Helper()
	got, err := h.Locate(rid)
	if err != nil {
		t.Fatalf("Locate(%v): %v", rid, err)
	}
	heapPinned0(t, p, fmt.Sprintf("Locate(%v)", rid))
	return got
}

func updLocateFails(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID) {
	t.Helper()
	_, err := h.Locate(rid)
	heapWantErr[*dberr.ExecError](t, fmt.Sprintf("Locate(%v)", rid), err)
	heapPinned0(t, p, fmt.Sprintf("failed Locate(%v)", rid))
}

// updPageCopy returns a copy (cap == len) of page id's bytes, read with
// Fetch, and checks the pin is released.
func updPageCopy(t *testing.T, p *storage.Pool, h *storage.Heap, id storage.PageID) []byte {
	t.Helper()
	hd, err := p.Fetch(h.File(), id)
	if err != nil {
		t.Fatalf("Fetch(page %d): %v", id, err)
	}
	cp := make([]byte, storage.PageSize)
	copy(cp, hd.Data())
	hd.Release()
	heapPinned0(t, p, "Fetch/Release")
	return cp
}

// updRaw returns the raw cell in rid's slot (Fetch, LoadSlottedPage,
// SlottedPage.Get), or SlottedPage.Get's error.
func updRaw(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID) ([]byte, error) {
	t.Helper()
	pg, err := storage.LoadSlottedPage(updPageCopy(t, p, h, rid.Page))
	if err != nil {
		t.Fatalf("LoadSlottedPage(page %d): %v", rid.Page, err)
	}
	return pg.Get(rid.Slot)
}

func updRawLive(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID) []byte {
	t.Helper()
	cell, err := updRaw(t, p, h, rid)
	if err != nil {
		t.Fatalf("raw Get of slot %v: %v", rid, err)
	}
	return cell
}

func updRawDeleted(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID) {
	t.Helper()
	_, err := updRaw(t, p, h, rid)
	heapWantErr[*dberr.ExecError](t, fmt.Sprintf("raw Get of slot %v (should read as deleted)", rid), err)
}

func updWantCellIsEncodeRow(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, rid storage.RID, row []value.Value) {
	t.Helper()
	want, err := storage.EncodeRow(cols, row)
	if err != nil {
		t.Fatalf("EncodeRow: %v", err)
	}
	got := updRawLive(t, p, h, rid)
	if !bytes.Equal(got, want) {
		t.Fatalf("cell in slot %v is %d bytes %x, want EncodeRow's %d bytes %x", rid, len(got), got, len(want), want)
	}
}

// updMaxInPlace returns the largest n for which SlottedPage.Update accepts an
// n-byte cell for rid's slot, on a fresh copy of rid's page each try.
func updMaxInPlace(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID) int {
	t.Helper()
	orig := updPageCopy(t, p, h, rid.Page)
	for n := storage.MaxCellSize; n >= 1; n-- {
		cp := make([]byte, storage.PageSize)
		copy(cp, orig)
		pg, err := storage.LoadSlottedPage(cp)
		if err != nil {
			t.Fatalf("LoadSlottedPage: %v", err)
		}
		cell := bytes.Repeat([]byte{0xA5}, n)
		if pg.Update(rid.Slot, cell[:n:n]) == nil {
			return n
		}
	}
	t.Fatalf("test bug: SlottedPage.Update accepts no size for slot %v", rid)
	return 0
}

// updLiveSlots counts the live slots across every page of h.
func updLiveSlots(t *testing.T, p *storage.Pool, h *storage.Heap) int {
	t.Helper()
	n := 0
	for i := 0; i < heapPages(t, p, h); i++ {
		pg, err := storage.LoadSlottedPage(updPageCopy(t, p, h, storage.PageID(i)))
		if err != nil {
			t.Fatalf("LoadSlottedPage(page %d): %v", i, err)
		}
		for s := 0; s < pg.SlotCount(); s++ {
			if _, err := pg.Get(storage.SlotID(s)); err == nil {
				n++
			}
		}
	}
	return n
}

func updSlotCount(t *testing.T, p *storage.Pool, h *storage.Heap, id storage.PageID) int {
	t.Helper()
	pg, err := storage.LoadSlottedPage(updPageCopy(t, p, h, id))
	if err != nil {
		t.Fatalf("LoadSlottedPage(page %d): %v", id, err)
	}
	return pg.SlotCount()
}

// updITRow returns an [INTEGER, TEXT] row whose encoding is exactly size
// bytes (size >= 15), distinct per seed.
func updITRow(t *testing.T, seed, size int) []value.Value {
	t.Helper()
	n := size - 15
	if n < 0 || n > 256 {
		t.Fatalf("test bug: [INTEGER, TEXT] row of %d bytes needs a %d-byte text", size, n)
	}
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteByte(byte('a' + (seed+i*7)%26))
	}
	row := []value.Value{value.Int(int64(seed)), value.Text(sb.String())}
	enc, err := storage.EncodeRow(heapIT, row)
	if err != nil || len(enc) != size {
		t.Fatalf("test bug: row encodes to %d bytes (%v), want %d", len(enc), err, size)
	}
	return row
}

func updEncLen(t *testing.T, cols []value.Kind, row []value.Value) int {
	t.Helper()
	enc, err := storage.EncodeRow(cols, row)
	if err != nil {
		t.Fatalf("EncodeRow: %v", err)
	}
	return len(enc)
}

// updModel is the expected content of a heap: live rows by home RID.
type updModel struct {
	cols []value.Kind
	live map[storage.RID][]value.Value
}

func newUpdModel(cols []value.Kind) *updModel {
	return &updModel{cols: cols, live: map[storage.RID][]value.Value{}}
}

func (m *updModel) sorted() []heapEntry {
	out := make([]heapEntry, 0, len(m.live))
	for rid, row := range m.live {
		out = append(out, heapEntry{rid, row})
	}
	heapSortEntries(out)
	return out
}

// check compares Get of every live row and the full Scan with the model.
func (m *updModel) check(t *testing.T, p *storage.Pool, h *storage.Heap, when string) {
	t.Helper()
	for rid, row := range m.live {
		heapWantRow(t, fmt.Sprintf("%s: Get(%v)", when, rid), heapGet(t, p, h, m.cols, rid), row)
	}
	heapWantEntries(t, when+": scan", heapScanAll(t, p, h, m.cols), m.sorted())
}

// forwarded returns the number of live rows with Locate(r) != r, and checks
// that Locate targets are distinct and never another live row's home RID.
func (m *updModel) forwarded(t *testing.T, p *storage.Pool, h *storage.Heap, when string) int {
	t.Helper()
	n := 0
	seen := map[storage.RID]storage.RID{}
	for rid := range m.live {
		loc := updLocate(t, p, h, rid)
		if loc != rid {
			n++
			if _, ok := m.live[loc]; ok {
				t.Fatalf("%s: Locate(%v) = %v, which is another live row's home RID", when, rid, loc)
			}
		}
		if other, ok := seen[loc]; ok {
			t.Fatalf("%s: Locate(%v) and Locate(%v) are both %v", when, rid, other, loc)
		}
		seen[loc] = rid
	}
	return n
}

// checkSlots checks that the live slots are exactly the live rows plus one
// extra slot per forwarded row.
func (m *updModel) checkSlots(t *testing.T, p *storage.Pool, h *storage.Heap, when string) {
	t.Helper()
	fwd := m.forwarded(t, p, h, when)
	if got, want := updLiveSlots(t, p, h), len(m.live)+fwd; got != want {
		t.Fatalf("%s: %d live slots, want %d (%d live rows + %d forwarded)", when, got, want, len(m.live), fwd)
	}
}

// updFix is a heap of [INTEGER, TEXT] rows with its model.
type updFix struct {
	p    *storage.Pool
	h    *storage.Heap
	m    *updModel
	rows []heapEntry // in insert order
}

// newUpdFix fills full pages exactly with heapTextRow(_, 100) rows (the next
// Insert would land on page full), then inserts extra more rows.
func newUpdFix(t *testing.T, full, extra int) *updFix {
	t.Helper()
	n := heapRowsToFill(t, full, 100) + extra
	f := &updFix{m: newUpdModel(heapIT)}
	f.p, f.h = heapNew(t)
	f.rows = heapFill(t, f.p, f.h, n, 100)
	for _, e := range f.rows {
		f.m.live[e.rid] = e.row
	}
	if got := heapPages(t, f.p, f.h); got != full+btoi(extra > 0) {
		t.Fatalf("test bug: fixture has %d pages, want %d", got, full+btoi(extra > 0))
	}
	return f
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (f *updFix) update(t *testing.T, rid storage.RID, row []value.Value) {
	t.Helper()
	updUpdate(t, f.p, f.h, heapIT, rid, row)
	f.m.live[rid] = row
}

func (f *updFix) del(t *testing.T, rid storage.RID) {
	t.Helper()
	heapDelete(t, f.p, f.h, rid)
	delete(f.m.live, rid)
}

func (f *updFix) locate(t *testing.T, rid storage.RID) storage.RID {
	t.Helper()
	return updLocate(t, f.p, f.h, rid)
}

func (f *updFix) check(t *testing.T, when string) {
	t.Helper()
	f.m.check(t, f.p, f.h, when)
	f.m.checkSlots(t, f.p, f.h, when)
}

func rid(pg, s int) storage.RID {
	return storage.RID{Page: storage.PageID(pg), Slot: storage.SlotID(s)}
}

// --- acceptance: in-place update (same, smaller, larger) ---------------------

func TestHeapUpdateInPlaceSameSmallerLarger(t *testing.T) {
	sizes := map[string]int{"same": 115, "smaller": 22, "larger": 271, "tiny": 16}
	for name, size := range sizes {
		for _, slot := range []int{0, 4, 9} {
			t.Run(fmt.Sprintf("%s/slot%d", name, slot), func(t *testing.T) {
				p, h := heapNew(t)
				m := newUpdModel(heapIT)
				for _, e := range heapFill(t, p, h, 10, 100) {
					m.live[e.rid] = e.row
				}
				target := rid(0, slot)
				row := updITRow(t, 500+slot, size)
				updUpdate(t, p, h, heapIT, target, row)
				m.live[target] = row
				heapWantRow(t, "Get after update", heapGet(t, p, h, heapIT, target), row)
				if loc := updLocate(t, p, h, target); loc != target {
					t.Fatalf("Locate(%v) = %v, want itself", target, loc)
				}
				if n := heapPages(t, p, h); n != 1 {
					t.Fatalf("NumPages = %d, want 1", n)
				}
				updWantCellIsEncodeRow(t, p, h, heapIT, target, row)
				m.check(t, p, h, "after update")
				m.checkSlots(t, p, h, "after update")
			})
		}
	}
}

func TestHeapUpdateInPlaceOnPackedPage(t *testing.T) {
	t.Run("smaller", func(t *testing.T) {
		f := newUpdFix(t, 1, 0)
		for _, s := range []int{0, 7, len(heapOnPage(f.rows, 0)) - 1} {
			f.update(t, rid(0, s), updITRow(t, 700+s, 40))
			if loc := f.locate(t, rid(0, s)); loc != rid(0, s) {
				t.Fatalf("Locate(%v) = %v, want itself", rid(0, s), loc)
			}
		}
		if n := heapPages(t, f.p, f.h); n != 1 {
			t.Fatalf("NumPages = %d, want 1", n)
		}
		f.check(t, "after shrinking")
	})
	t.Run("larger after neighbours shrank", func(t *testing.T) {
		// Shrinking three rows leaves holes; growing another row by more
		// than the page's contiguous gap still fits on the page.
		f := newUpdFix(t, 1, 0)
		for _, s := range []int{1, 2, 3} {
			f.update(t, rid(0, s), updITRow(t, 800+s, 22))
		}
		target := rid(0, 6)
		if max := updMaxInPlace(t, f.p, f.h, target); max < 271 {
			t.Fatalf("test bug: only %d bytes fit in slot %v", max, target)
		}
		row := updITRow(t, 806, 271)
		f.update(t, target, row)
		if loc := f.locate(t, target); loc != target {
			t.Fatalf("Locate(%v) = %v, want itself (row fits on its page)", target, loc)
		}
		if n := heapPages(t, f.p, f.h); n != 1 {
			t.Fatalf("NumPages = %d, want 1", n)
		}
		updWantCellIsEncodeRow(t, f.p, f.h, heapIT, target, row)
		f.check(t, "after growing")
	})
}

// --- acceptance: equal row changes nothing --------------------------------------

func TestHeapUpdateEqualRowChangesNothing(t *testing.T) {
	t.Run("unforwarded", func(t *testing.T) {
		f := newUpdFix(t, 1, 3)
		for _, e := range []heapEntry{f.rows[0], f.rows[5], f.rows[len(f.rows)-1]} {
			pages := heapPages(t, f.p, f.h)
			same := append([]value.Value(nil), e.row...)
			updUpdate(t, f.p, f.h, heapIT, e.rid, same)
			heapWantRow(t, "Get", heapGet(t, f.p, f.h, heapIT, e.rid), e.row)
			if loc := f.locate(t, e.rid); loc != e.rid {
				t.Fatalf("Locate(%v) = %v, want itself", e.rid, loc)
			}
			if n := heapPages(t, f.p, f.h); n != pages {
				t.Fatalf("NumPages %d -> %d", pages, n)
			}
		}
		f.check(t, "after equal updates")
	})
	t.Run("forwarded", func(t *testing.T) {
		f := newUpdFix(t, 1, 3)
		home := rid(0, 4)
		big := updITRow(t, 904, 271)
		f.update(t, home, big)
		loc := f.locate(t, home)
		if loc == home {
			t.Fatalf("test bug: row not forwarded")
		}
		if max := updMaxInPlace(t, f.p, f.h, home); max >= 271 {
			t.Fatalf("test bug: home slot now holds %d bytes", max)
		}
		pages := heapPages(t, f.p, f.h)
		updUpdate(t, f.p, f.h, heapIT, home, append([]value.Value(nil), big...))
		heapWantRow(t, "Get", heapGet(t, f.p, f.h, heapIT, home), big)
		if got := f.locate(t, home); got != loc {
			t.Fatalf("Locate(%v) = %v, want unchanged %v", home, got, loc)
		}
		if n := heapPages(t, f.p, f.h); n != pages {
			t.Fatalf("NumPages %d -> %d", pages, n)
		}
		f.check(t, "after equal update of forwarded row")
	})
}

// --- acceptance: Locate -------------------------------------------------------------

func TestHeapLocateUnforwardedReturnsOwnRID(t *testing.T) {
	f := newUpdFix(t, 2, 5)
	for _, e := range f.rows {
		if got := f.locate(t, e.rid); got != e.rid {
			t.Fatalf("Locate(%v) = %v, want itself", e.rid, got)
		}
	}
}

func TestHeapLocateOnEmptyHeapFails(t *testing.T) {
	p, h := heapNew(t)
	updLocateFails(t, p, h, rid(0, 0))
	updLocateFails(t, p, h, rid(1, 0))
}

func TestHeapLocateErrors(t *testing.T) {
	f := newUpdFix(t, 2, 5)
	home := rid(0, 3)
	f.update(t, home, updITRow(t, 3, 271))
	data := f.locate(t, home)
	if data == home {
		t.Fatalf("test bug: row not forwarded")
	}
	f.del(t, rid(1, 2))
	n := heapPages(t, f.p, f.h)

	updLocateFails(t, f.p, f.h, rid(1, 2)) // deleted
	updLocateFails(t, f.p, f.h, data)      // a forwarded row's data slot
	updLocateFails(t, f.p, f.h, storage.RID{Page: storage.PageID(n), Slot: 0})
	updLocateFails(t, f.p, f.h, storage.RID{Page: storage.PageID(n + 1), Slot: 0})
	updLocateFails(t, f.p, f.h, storage.RID{Page: math.MaxUint32, Slot: 0})
	for pg := 0; pg < n; pg++ {
		c := updSlotCount(t, f.p, f.h, storage.PageID(pg))
		updLocateFails(t, f.p, f.h, rid(pg, c))
		updLocateFails(t, f.p, f.h, rid(pg, c+1))
		updLocateFails(t, f.p, f.h, storage.RID{Page: storage.PageID(pg), Slot: math.MaxUint16})
		// The last slot of each page is still a valid argument.
		last := rid(pg, c-1)
		if _, ok := f.m.live[last]; ok {
			if got := f.locate(t, last); got != last {
				t.Fatalf("Locate(%v) = %v, want itself", last, got)
			}
		}
	}
	if got := f.locate(t, home); got != data {
		t.Fatalf("Locate(%v) = %v, want %v", home, got, data)
	}
	f.check(t, "after failed Locates")
}

// --- acceptance: unforwarded cell bytes are EncodeRow's -----------------------------

func TestHeapUnforwardedCellIsEncodeRow(t *testing.T) {
	p, h := heapNew(t)
	var es []heapEntry
	for i, size := range []int{16, 17, 22, 115, 271} {
		row := updITRow(t, i, size)
		es = append(es, heapEntry{heapInsert(t, p, h, heapIT, row), row})
	}
	for _, e := range es {
		updWantCellIsEncodeRow(t, p, h, heapIT, e.rid, e.row)
	}
	// After in-place updates to other sizes.
	for i, size := range []int{271, 16, 115, 17, 40} {
		row := updITRow(t, 100+i, size)
		updUpdate(t, p, h, heapIT, es[i].rid, row)
		if loc := updLocate(t, p, h, es[i].rid); loc != es[i].rid {
			t.Fatalf("test bug: %v forwarded on a near-empty page", es[i].rid)
		}
		updWantCellIsEncodeRow(t, p, h, heapIT, es[i].rid, row)
	}
	// MaxRowSize, INTEGER and BOOLEAN columns.
	cols, row := heapIntBoolRow(t, storage.MaxRowSize)
	r := heapInsert(t, p, h, cols, row)
	updWantCellIsEncodeRow(t, p, h, cols, r, row)
	cols2, row2 := heapIntBoolRow(t, storage.MaxRowSize-1)
	updUpdate(t, p, h, cols2, r, row2)
	if loc := updLocate(t, p, h, r); loc != r {
		t.Fatalf("Locate(%v) = %v: a smaller row must stay home", r, loc)
	}
	updWantCellIsEncodeRow(t, p, h, cols2, r, row2)
}

// --- acceptance: boundary between staying home and forwarding ------------------------

func TestHeapUpdateHomeBoundary(t *testing.T) {
	for _, start := range []int{16, 115} {
		for _, pos := range []string{"first", "middle", "last"} {
			for _, delta := range []int{-1, 0, 1} {
				t.Run(fmt.Sprintf("start%d/%s/max%+d", start, pos, delta), func(t *testing.T) {
					f := newUpdFix(t, 1, 0)
					onPage := heapOnPage(f.rows, 0)
					target := map[string]storage.RID{"first": onPage[0].rid, "middle": onPage[len(onPage)/2].rid, "last": onPage[len(onPage)-1].rid}[pos]
					if start != 115 {
						f.update(t, target, updITRow(t, 1, start))
					}
					if got := f.locate(t, target); got != target {
						t.Fatalf("test bug: target forwarded before the boundary update")
					}
					max := updMaxInPlace(t, f.p, f.h, target)
					size := max + delta
					row := updITRow(t, 2, size)
					f.update(t, target, row)
					loc := f.locate(t, target)
					if delta <= 0 {
						if loc != target {
							t.Fatalf("%d-byte row (SlottedPage.Update accepts up to %d): Locate = %v, want %v (stay home)", size, max, loc, target)
						}
						updWantCellIsEncodeRow(t, f.p, f.h, heapIT, target, row)
					} else if loc.Page == target.Page {
						t.Fatalf("%d-byte row (SlottedPage.Update accepts up to %d): Locate = %v, want another page", size, max, loc)
					}
					heapWantRow(t, "Get", heapGet(t, f.p, f.h, heapIT, target), row)
					f.check(t, "after boundary update")
				})
			}
		}
	}
}

// --- acceptance: MaxRowSize rows can always be forwarded -------------------------------

// updWideCols returns 400 INTEGER columns then BOOLEAN columns, so that a row
// with every value non-NULL encodes to exactly MaxRowSize bytes.
func updWideCols(t *testing.T) []value.Kind {
	t.Helper()
	for nBool := 0; nBool < 5000; nBool++ {
		n := 400 + nBool
		if 2+(n+7)/8+8*400+nBool == storage.MaxRowSize {
			cols := make([]value.Kind, n)
			for i := range cols {
				cols[i] = value.KindBool
				if i < 400 {
					cols[i] = value.KindInt
				}
			}
			return cols
		}
	}
	t.Fatalf("test bug: no wide schema")
	return nil
}

func updWideRow(cols []value.Kind, seed, nonNull int) []value.Value {
	row := make([]value.Value, len(cols))
	for i, k := range cols {
		switch {
		case i >= nonNull:
			row[i] = value.Null()
		case k == value.KindInt:
			row[i] = value.Int(int64(seed*100_003 + i))
		default:
			row[i] = value.Bool((seed+i)%2 == 0)
		}
	}
	return row
}

func TestHeapUpdateToMaxRowSizeOnPackedPage(t *testing.T) {
	cols := updWideCols(t)
	full := updWideRow(cols, 77, len(cols))
	if n := updEncLen(t, cols, full); n != storage.MaxRowSize {
		t.Fatalf("test bug: full row is %d bytes", n)
	}
	minus1 := append([]value.Value(nil), full...)
	minus1[len(cols)-1] = value.Null()
	if n := updEncLen(t, cols, minus1); n != storage.MaxRowSize-1 {
		t.Fatalf("test bug: row is %d bytes", n)
	}
	// Small rows: the first i INTEGER columns set.
	small := func(i int) []value.Value { return updWideRow(cols, i, i%5) }
	probeP, probeH := heapNew(t)
	count := 0
	for ; heapInsert(t, probeP, probeH, cols, small(count)).Page == 0; count++ {
	}
	for _, tc := range []struct {
		name string
		row  []value.Value
	}{{"MaxRowSize", full}, {"MaxRowSize-1", minus1}} {
		for _, target := range []int{0, count / 2, count - 1} {
			t.Run(fmt.Sprintf("%s/slot%d", tc.name, target), func(t *testing.T) {
				p, h := heapNew(t)
				m := newUpdModel(cols)
				for i := 0; i < count; i++ {
					m.live[heapInsert(t, p, h, cols, small(i))] = small(i)
				}
				if heapPages(t, p, h) != 1 {
					t.Fatalf("test bug: page 0 not packed into one page")
				}
				r := rid(0, target)
				updUpdate(t, p, h, cols, r, tc.row)
				m.live[r] = tc.row
				if loc := updLocate(t, p, h, r); loc == r || loc.Page == r.Page {
					t.Fatalf("Locate(%v) = %v, want a forwarded row on another page", r, loc)
				}
				heapWantRow(t, "Get", heapGet(t, p, h, cols, r), tc.row)
				m.check(t, p, h, "after forwarding a max-size row")
				m.checkSlots(t, p, h, "after forwarding a max-size row")
				// Updating it again (still MaxRowSize-sized) keeps it readable.
				again := updWideRow(cols, 78, len(cols))
				if tc.name != "MaxRowSize" {
					again[len(cols)-1] = value.Null()
				}
				updUpdate(t, p, h, cols, r, again)
				m.live[r] = again
				m.check(t, p, h, "after a second max-size update")
				m.checkSlots(t, p, h, "after a second max-size update")
			})
		}
	}
}

// --- acceptance: a 3-byte NULL row grows to a 200-byte text --------------------------

func TestHeapUpdateNullTextRowGrowsOnPackedPage(t *testing.T) {
	cols := []value.Kind{value.KindText}
	long := value.Text(strings.Repeat("Z", 200))
	if n := updEncLen(t, cols, []value.Value{value.Null()}); n != 3 {
		t.Fatalf("test bug: NULL row is %d bytes", n)
	}
	// filler is the text length of the other rows; -1 means NULL rows too.
	for _, filler := range []int{-1, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 100} {
		for _, target := range []int{0, 5} {
			t.Run(fmt.Sprintf("filler%d/slot%d", filler, target), func(t *testing.T) {
				gen := func(i int) []value.Value {
					if i == target || filler < 0 {
						return []value.Value{value.Null()}
					}
					return []value.Value{value.Text(fmt.Sprintf("%0*d", filler, i)[:filler])}
				}
				probeP, probeH := heapNew(t)
				count := 0
				for ; heapInsert(t, probeP, probeH, cols, gen(count)).Page == 0; count++ {
				}
				if count <= target {
					t.Fatalf("test bug: only %d rows fit", count)
				}
				p, h := heapNew(t)
				m := newUpdModel(cols)
				for i := 0; i < count; i++ {
					m.live[heapInsert(t, p, h, cols, gen(i))] = gen(i)
				}
				r := rid(0, target)
				if _, ok := m.live[r]; !ok {
					t.Fatalf("test bug: target %v not inserted", r)
				}
				row := []value.Value{long}
				updUpdate(t, p, h, cols, r, row)
				m.live[r] = row
				heapWantRow(t, "Get", heapGet(t, p, h, cols, r), row)
				m.check(t, p, h, "after growing the NULL row")
				m.checkSlots(t, p, h, "after growing the NULL row")
				// And back to NULL: still readable at its RID.
				null := []value.Value{value.Null()}
				updUpdate(t, p, h, cols, r, null)
				m.live[r] = null
				m.check(t, p, h, "after shrinking back to NULL")
				m.checkSlots(t, p, h, "after shrinking back to NULL")
			})
		}
	}
}

// --- acceptance: where the forwarded row's data goes ----------------------------------

func TestHeapForwardPlacementFollowsInsertRule(t *testing.T) {
	type setup struct {
		name     string
		deletes  []storage.RID
		target   storage.RID
		wantPage storage.PageID
	}
	// Pages 0-2 packed with 115-byte rows, page 3 holds 3 rows.
	cases := []setup{
		{"earlier page with room", []storage.RID{rid(0, 4), rid(0, 5), rid(0, 6)}, rid(1, 2), 0},
		{"earlier page, first slots", []storage.RID{rid(0, 0), rid(0, 1), rid(0, 2)}, rid(2, 9), 0},
		{"lowest of two pages with room", []storage.RID{rid(2, 1), rid(2, 2), rid(2, 3), rid(0, 7), rid(0, 8), rid(0, 9)}, rid(1, 0), 0},
		{"later page with room", []storage.RID{rid(2, 1), rid(2, 2), rid(2, 3)}, rid(1, 5), 2},
		{"freed slot too small, last page", []storage.RID{rid(0, 4)}, rid(1, 2), 3},
		{"no deletes, last page", nil, rid(0, 3), 3},
	}
	build := func(t *testing.T, c setup) *updFix {
		f := newUpdFix(t, 3, 3)
		for _, d := range c.deletes {
			f.del(t, d)
		}
		return f
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := build(t, c)
			twin := build(t, c)
			row := updITRow(t, 4242, 271)
			if max := updMaxInPlace(t, f.p, f.h, c.target); max >= 271 {
				t.Fatalf("test bug: target fits at home (%d)", max)
			}
			want := heapInsert(t, twin.p, twin.h, heapIT, row)
			if want.Page != c.wantPage {
				t.Fatalf("test bug: twin Insert went to %v, case expects page %d", want, c.wantPage)
			}
			pages := heapPages(t, f.p, f.h)
			f.update(t, c.target, row)
			if got := f.locate(t, c.target); got != want {
				t.Fatalf("Locate(%v) = %v, want %v (where Insert would put the row)", c.target, got, want)
			}
			if n := heapPages(t, f.p, f.h); n != pages {
				t.Fatalf("NumPages %d -> %d, want unchanged", pages, n)
			}
			f.check(t, "after forwarding")
		})
	}
}

func TestHeapForwardToNewPageWhenNoRoom(t *testing.T) {
	for _, target := range []storage.RID{rid(0, 0), rid(0, 5), rid(1, 3)} {
		t.Run(fmt.Sprint(target), func(t *testing.T) {
			f := newUpdFix(t, 2, 0)
			row := updITRow(t, 31, 271)
			f.update(t, target, row)
			if n := heapPages(t, f.p, f.h); n != 3 {
				t.Fatalf("NumPages = %d, want 3", n)
			}
			if got := f.locate(t, target); got.Page != 2 {
				t.Fatalf("Locate(%v) = %v, want page 2 (the new page)", target, got)
			}
			heapWantRow(t, "Get", heapGet(t, f.p, f.h, heapIT, target), row)
			f.check(t, "after forwarding to a new page")
		})
	}
}

// --- acceptance: Scan returns forwarded rows at their home RIDs --------------------------

func TestHeapScanForwardedRowsAtHomeRID(t *testing.T) {
	f := newUpdFix(t, 3, 3)
	for _, d := range []storage.RID{rid(0, 10), rid(0, 11), rid(0, 12)} {
		f.del(t, d)
	}
	// Data on an earlier page than its home.
	early := rid(2, 1)
	f.update(t, early, updITRow(t, 1, 271))
	if loc := f.locate(t, early); loc.Page != 0 {
		t.Fatalf("test bug: Locate(%v) = %v, want page 0", early, loc)
	}
	// Data on a later page than its home.
	late := rid(0, 1)
	for _, r := range []storage.RID{rid(1, 7), rid(2, 5), late} {
		f.update(t, r, updITRow(t, int(r.Slot)+10*int(r.Page), 271))
	}
	fwd := f.m.forwarded(t, f.p, f.h, "setup")
	if fwd < 3 {
		t.Fatalf("test bug: only %d rows forwarded", fwd)
	}
	got := heapScanAll(t, f.p, f.h, heapIT)
	seen := map[storage.RID]bool{}
	for i, e := range got {
		if seen[e.rid] {
			t.Fatalf("scan returned %v twice", e.rid)
		}
		seen[e.rid] = true
		if i > 0 && !heapLess(got[i-1].rid, e.rid) {
			t.Fatalf("scan order: %v after %v", e.rid, got[i-1].rid)
		}
	}
	heapWantEntries(t, "scan", got, f.m.sorted())
	f.check(t, "final")
}

// --- acceptance: data-slot RIDs are not row RIDs ---------------------------------------

func TestHeapDataSlotRIDRejected(t *testing.T) {
	f := newUpdFix(t, 1, 3)
	home := rid(0, 2)
	row := updITRow(t, 5, 271)
	f.update(t, home, row)
	data := f.locate(t, home)
	if data == home {
		t.Fatalf("test bug: not forwarded")
	}
	_, err := f.h.Get(heapIT, data)
	heapWantErr[*dberr.ExecError](t, "Get(data slot)", err)
	heapPinned0(t, f.p, "failed Get")
	for _, upd := range [][]value.Value{updITRow(t, 6, 20), updITRow(t, 6, 271)} {
		err = f.h.Update(heapIT, data, upd)
		heapWantErr[*dberr.ExecError](t, "Update(data slot)", err)
		heapPinned0(t, f.p, "failed Update")
		heapWantRow(t, "Get(home) after failed Update", heapGet(t, f.p, f.h, heapIT, home), row)
	}
	err = f.h.Delete(data)
	heapWantErr[*dberr.ExecError](t, "Delete(data slot)", err)
	heapPinned0(t, f.p, "failed Delete")
	heapWantRow(t, "Get(home) after failed Delete", heapGet(t, f.p, f.h, heapIT, home), row)
	updLocateFails(t, f.p, f.h, data)
	if got := f.locate(t, home); got != data {
		t.Fatalf("Locate(home) = %v, want %v", got, data)
	}
	f.check(t, "after rejected calls")
}

// --- acceptance: a forwarded row that outgrows its data page moves again --------------

func TestHeapForwardedRowMovesToNewDataSlot(t *testing.T) {
	// Page 0 packed, page 1 is the last page with room.
	n0 := heapRowsToFill(t, 1, 100)
	p, h := heapNew(t)
	f := &updFix{p: p, h: h, m: newUpdModel(heapIT)}
	f.rows = heapFill(t, p, h, n0+1, 100)
	for _, e := range f.rows {
		f.m.live[e.rid] = e.row
	}
	home := rid(0, 3)
	f.update(t, home, updITRow(t, 9, updMaxInPlace(t, p, h, home)+1))
	first := f.locate(t, home)
	if first.Page != 1 {
		t.Fatalf("test bug: data went to %v", first)
	}
	// Pack page 1 until a row lands on page 2.
	for i := 0; ; i++ {
		row := heapTextRow(5000+i, 100)
		r := heapInsert(t, p, h, heapIT, row)
		f.m.live[r] = row
		if r.Page == 2 {
			break
		}
	}
	newRow := updITRow(t, 10, 271)
	if max := updMaxInPlace(t, p, h, home); max >= 271 {
		t.Fatalf("test bug: row fits home (%d)", max)
	}
	if max := updMaxInPlace(t, p, h, first); max >= 271 {
		t.Fatalf("test bug: row fits on its data page (%d)", max)
	}
	f.update(t, home, newRow)
	second := f.locate(t, home)
	if second == home || second == first {
		t.Fatalf("Locate(home) = %v, want a new data slot (old %v)", second, first)
	}
	if second.Page != 2 {
		t.Fatalf("Locate(home) = %v, want page 2 (last page with room)", second)
	}
	updRawDeleted(t, p, h, first)
	updLocateFails(t, p, h, first)
	heapWantRow(t, "Get(home)", heapGet(t, p, h, heapIT, home), newRow)
	f.check(t, "after second move")
}

// --- acceptance: a forwarded row that fits home again returns home -------------------

// updFwdOnePage forwards row (0,4) of a packed page 0 into page 1, which
// holds a few rows and lots of room.
func updFwdOnePage(t *testing.T) (*updFix, storage.RID, storage.RID) {
	t.Helper()
	f := newUpdFix(t, 1, 4)
	home := rid(0, 4)
	f.update(t, home, updITRow(t, 44, 271))
	data := f.locate(t, home)
	if data.Page != 1 {
		t.Fatalf("test bug: data at %v", data)
	}
	return f, home, data
}

func TestHeapForwardedRowReturnsHome(t *testing.T) {
	for _, delta := range []int{-1, 0} {
		t.Run(fmt.Sprintf("max%+d", delta), func(t *testing.T) {
			f, home, data := updFwdOnePage(t)
			max := updMaxInPlace(t, f.p, f.h, home)
			row := updITRow(t, 45, max+delta)
			f.update(t, home, row)
			if got := f.locate(t, home); got != home {
				t.Fatalf("%d-byte row (home slot accepts %d): Locate = %v, want home %v", max+delta, max, got, home)
			}
			updRawDeleted(t, f.p, f.h, data)
			updWantCellIsEncodeRow(t, f.p, f.h, heapIT, home, row)
			heapWantRow(t, "Get", heapGet(t, f.p, f.h, heapIT, home), row)
			f.check(t, "after returning home")
			// The home RID keeps working when it grows and shrinks again.
			big := updITRow(t, 46, 271)
			f.update(t, home, big)
			if got := f.locate(t, home); got == home {
				t.Fatalf("test bug: second growth not forwarded")
			}
			f.check(t, "after forwarding again")
			small := updITRow(t, 47, 20)
			f.update(t, home, small)
			if got := f.locate(t, home); got != home {
				t.Fatalf("Locate = %v, want home after shrinking to 20 bytes", got)
			}
			f.check(t, "after returning home again")
		})
	}
	t.Run("max+1 stays on data page", func(t *testing.T) {
		f, home, data := updFwdOnePage(t)
		max := updMaxInPlace(t, f.p, f.h, home)
		if dmax := updMaxInPlace(t, f.p, f.h, data); dmax < max+1+16 {
			t.Fatalf("test bug: data page too full (%d)", dmax)
		}
		row := updITRow(t, 48, max+1)
		f.update(t, home, row)
		if got := f.locate(t, home); got != data {
			t.Fatalf("%d-byte row (home slot accepts %d): Locate = %v, want unchanged %v", max+1, max, got, data)
		}
		heapWantRow(t, "Get", heapGet(t, f.p, f.h, heapIT, home), row)
		f.check(t, "after update on data page")
	})
	t.Run("home freed by deletes", func(t *testing.T) {
		f, home, data := updFwdOnePage(t)
		f.del(t, rid(0, 5))
		f.del(t, rid(0, 6))
		row := updITRow(t, 49, 200)
		if max := updMaxInPlace(t, f.p, f.h, home); max < 200 {
			t.Fatalf("test bug: home holds only %d", max)
		}
		f.update(t, home, row)
		if got := f.locate(t, home); got != home {
			t.Fatalf("Locate = %v, want home", got)
		}
		updRawDeleted(t, f.p, f.h, data)
		f.check(t, "after returning home")
	})
}

func TestHeapForwardedRowStaysOnDataPage(t *testing.T) {
	f, home, data := updFwdOnePage(t)
	max := updMaxInPlace(t, f.p, f.h, home)
	for i, size := range []int{max + 1, 271, 260, max + 2, 271} {
		if size <= max || size > 271 {
			continue
		}
		row := updITRow(t, 60+i, size)
		f.update(t, home, row)
		if got := f.locate(t, home); got != data {
			t.Fatalf("update %d (%d bytes, home accepts %d): Locate = %v, want unchanged %v", i, size, max, got, data)
		}
		heapWantRow(t, "Get", heapGet(t, f.p, f.h, heapIT, home), row)
		f.check(t, fmt.Sprintf("after update %d", i))
	}
}

// --- acceptance: deleting a forwarded row frees both slots -------------------------------

func TestHeapDeleteForwardedRow(t *testing.T) {
	for _, name := range []string{"later page", "new page"} {
		t.Run(name, func(t *testing.T) {
			var f *updFix
			var home storage.RID
			if name == "later page" {
				f, home, _ = updFwdOnePage(t)
			} else {
				f = newUpdFix(t, 1, 0)
				home = rid(0, 0)
				f.update(t, home, updITRow(t, 1, 271))
			}
			data := f.locate(t, home)
			if data == home {
				t.Fatalf("test bug: not forwarded")
			}
			f.del(t, home)
			heapGetFails(t, f.p, f.h, heapIT, home)
			updRawDeleted(t, f.p, f.h, home)
			updRawDeleted(t, f.p, f.h, data)
			updLocateFails(t, f.p, f.h, home)
			heapDeleteFails(t, f.p, f.h, heapIT, home)
			f.check(t, "after deleting forwarded row")
		})
	}
}

// --- acceptance: stub and moved cells never decode as rows -----------------------------

func TestHeapForwardCellsDoNotDecode(t *testing.T) {
	f, home, data := updFwdOnePage(t)
	stub := updRawLive(t, f.p, f.h, home)
	moved := updRawLive(t, f.p, f.h, data)
	for name, cell := range map[string][]byte{"stub": stub, "moved row": moved} {
		for _, cols := range [][]value.Kind{heapIT, {value.KindInt, value.KindText, value.KindBool}} {
			c := append([]byte(nil), cell...)
			_, err := storage.DecodeRow(cols, c[:len(c):len(c)])
			heapWantErr[*dberr.ExecError](t, fmt.Sprintf("DecodeRow(%s cell)", name), err)
		}
		if len(cell) < 9 || cell[0] != 0 || cell[1] != 0 {
			t.Fatalf("%s cell %x: want a stored column count of 0, then a tag and a 6-byte RID", name, cell)
		}
	}
	if stub[2] == moved[2] {
		t.Fatalf("stub and moved row cells have the same tag byte %#x", stub[2])
	}
}

// --- acceptance: failed Update changes nothing -----------------------------------------

// updFailFix: pages 0 and 1 packed, page 2 holds a few rows; (0,2) and (1,0)
// are forwarded, (0,5) is deleted, and (1,3) was forwarded and then deleted.
func updFailFix(t *testing.T) *updFix {
	t.Helper()
	f := newUpdFix(t, 2, 4)
	f.update(t, rid(0, 2), updITRow(t, 2, 271))
	f.update(t, rid(1, 0), updITRow(t, 3, 260))
	f.update(t, rid(1, 3), updITRow(t, 4, 250))
	f.del(t, rid(1, 3))
	f.del(t, rid(0, 5))
	for _, r := range []storage.RID{rid(0, 2), rid(1, 0)} {
		if f.locate(t, r) == r {
			t.Fatalf("test bug: %v not forwarded", r)
		}
	}
	return f
}

func TestHeapFailedUpdateChangesNothing(t *testing.T) {
	bigCols, bigRow := heapIntBoolRow(t, storage.MaxRowSize+1)
	type call struct {
		name string
		cols []value.Kind
		rid  storage.RID
		row  []value.Value
		isTE bool
	}
	var calls []call
	for _, target := range []struct {
		name string
		rid  storage.RID
	}{{"unforwarded", rid(0, 0)}, {"unforwarded p1", rid(1, 6)}, {"forwarded", rid(0, 2)}, {"forwarded p1", rid(1, 0)}} {
		calls = append(calls,
			call{target.name + "/wrong kind", heapIT, target.rid, []value.Value{value.Text("x"), value.Text("y")}, true},
			call{target.name + "/wrong kind 2", heapIT, target.rid, []value.Value{value.Int(1), value.Int(2)}, true},
			call{target.name + "/too few values", heapIT, target.rid, []value.Value{value.Int(1)}, false},
			call{target.name + "/too many values", heapIT, target.rid, []value.Value{value.Int(1), value.Text("a"), value.Bool(true)}, false},
			call{target.name + "/MaxRowSize+1", bigCols, target.rid, bigRow, false},
		)
	}
	// Slots 1000+n stand for "page n's slot count" (one past its last slot).
	for _, r := range []storage.RID{rid(0, 5), rid(1, 3), rid(3, 0), rid(4, 0), {Page: math.MaxUint32}, rid(0, 1000), rid(1, 1001), rid(2, 1002), {Page: 0, Slot: math.MaxUint16}, {Page: 2, Slot: math.MaxUint16}} {
		calls = append(calls,
			call{fmt.Sprintf("rid %v/small row", r), heapIT, r, updITRow(t, 7, 20), false},
			call{fmt.Sprintf("rid %v/large row", r), heapIT, r, updITRow(t, 7, 271), false},
		)
	}
	for _, c := range calls {
		t.Run(c.name, func(t *testing.T) {
			f := updFailFix(t)
			twin := updFailFix(t)
			if c.rid.Slot >= 1000 && c.rid.Slot < 1003 {
				c.rid.Slot = storage.SlotID(updSlotCount(t, f.p, f.h, c.rid.Page))
			}
			locs := map[storage.RID]storage.RID{}
			for r := range f.m.live {
				locs[r] = f.locate(t, r)
			}
			pages := heapPages(t, f.p, f.h)
			slots := updLiveSlots(t, f.p, f.h)

			err := f.h.Update(c.cols, c.rid, c.row)
			if c.isTE {
				heapWantErr[*dberr.TypeError](t, "Update", err)
			} else {
				heapWantErr[*dberr.ExecError](t, "Update", err)
			}
			heapPinned0(t, f.p, "failed Update")

			f.m.check(t, f.p, f.h, "after failed Update")
			for r, want := range locs {
				if got := f.locate(t, r); got != want {
					t.Fatalf("Locate(%v) = %v, want unchanged %v", r, got, want)
				}
			}
			if n := heapPages(t, f.p, f.h); n != pages {
				t.Fatalf("NumPages %d -> %d", pages, n)
			}
			if n := updLiveSlots(t, f.p, f.h); n != slots {
				t.Fatalf("live slots %d -> %d", slots, n)
			}
			for i, ins := range []struct {
				cols []value.Kind
				row  []value.Value
			}{{heapIT, heapTextRow(9000, 100)}, {heapIT, updITRow(t, 9001, 271)}} {
				got := heapInsert(t, f.p, f.h, ins.cols, ins.row)
				want := heapInsert(t, twin.p, twin.h, ins.cols, ins.row)
				if got != want {
					t.Fatalf("insert %d after failed Update got %v, want %v (as without the failed call)", i, got, want)
				}
			}
			cols, row := heapIntBoolRow(t, storage.MaxRowSize)
			if got, want := heapInsert(t, f.p, f.h, cols, row), heapInsert(t, twin.p, twin.h, cols, row); got != want {
				t.Fatalf("MaxRowSize insert after failed Update got %v, want %v", got, want)
			}
		})
	}
}

// --- acceptance: update after ALTER TABLE ADD COLUMN ---------------------------------------

func TestHeapUpdateAfterAlterAddColumn(t *testing.T) {
	f := heapAlter(t)
	m := newUpdModel(f.newKinds)
	for _, e := range f.oldSnapshot {
		m.live[e.rid] = e.row
	}
	updates := map[storage.RID][]value.Value{
		f.old[0].rid:  {value.Int(1), value.Text("uno"), value.Bool(true)},
		f.old[1].rid:  {value.Null(), value.Null(), value.Bool(false)},
		f.old[10].rid: {value.Int(10), value.Text(strings.Repeat("w", 256)), value.Bool(true)},
		f.old[50].rid: {value.Int(50), value.Text("short"), value.Null()},
	}
	for r, row := range updates {
		updUpdate(t, f.p, f.h, f.newKinds, r, row)
		m.live[r] = row
	}
	for r, row := range updates {
		heapWantRow(t, fmt.Sprintf("Get(%v) with new kinds", r), heapGet(t, f.p, f.h, f.newKinds, r), row)
		_, err := f.h.Get(f.oldKinds, r)
		heapWantErr[*dberr.ExecError](t, fmt.Sprintf("Get(%v) with old kinds", r), err)
		heapPinned0(t, f.p, "failed Get")
	}
	m.check(t, f.p, f.h, "after updates")
	m.checkSlots(t, f.p, f.h, "after updates")
}

// --- acceptance: dirty pages --------------------------------------------------------------

func TestHeapUpdateAfterFlushDirtiesPages(t *testing.T) {
	dirty := func(t *testing.T, f *updFix, pg storage.PageID) bool {
		t.Helper()
		d, err := f.p.IsDirty(f.h.File(), pg)
		if err != nil {
			t.Fatalf("IsDirty(%d): %v", pg, err)
		}
		return d
	}
	t.Run("in place", func(t *testing.T) {
		for _, r := range []storage.RID{rid(0, 0), rid(1, 2), rid(2, 1)} {
			f := newUpdFix(t, 2, 3)
			if err := f.p.FlushFile(f.h.File()); err != nil {
				t.Fatalf("FlushFile: %v", err)
			}
			updUpdate(t, f.p, f.h, heapIT, r, heapTextRow(77, 90))
			if !dirty(t, f, r.Page) {
				t.Fatalf("page %d not dirty after in-place Update", r.Page)
			}
		}
	})
	t.Run("forwarded", func(t *testing.T) {
		f := newUpdFix(t, 1, 3)
		if err := f.p.FlushFile(f.h.File()); err != nil {
			t.Fatalf("FlushFile: %v", err)
		}
		home := rid(0, 4)
		updUpdate(t, f.p, f.h, heapIT, home, updITRow(t, 1, 271))
		if !dirty(t, f, 0) {
			t.Fatalf("home page 0 not dirty after forwarding Update")
		}
		if !dirty(t, f, 1) {
			t.Fatalf("data page 1 not dirty after forwarding Update")
		}
		if got := f.locate(t, home); got.Page != 1 {
			t.Fatalf("Locate = %v, want page 1", got)
		}
	})
	t.Run("forwarded to earlier page", func(t *testing.T) {
		f := newUpdFix(t, 2, 3)
		f.del(t, rid(0, 1))
		f.del(t, rid(0, 2))
		f.del(t, rid(0, 3))
		if err := f.p.FlushFile(f.h.File()); err != nil {
			t.Fatalf("FlushFile: %v", err)
		}
		home := rid(1, 4)
		updUpdate(t, f.p, f.h, heapIT, home, updITRow(t, 1, 271))
		if !dirty(t, f, 1) || !dirty(t, f, 0) {
			t.Fatalf("home page 1 / data page 0 not both dirty")
		}
		if got := f.locate(t, home); got.Page != 0 {
			t.Fatalf("Locate = %v, want page 0", got)
		}
	})
}

// --- acceptance: seeded random model check ---------------------------------------------

// updRandCols: INTEGER, BOOLEAN, then 16 TEXT columns. A row may be stored
// with a prefix of the columns; Get pads the rest with NULL (D-18).
var updRandCols = func() []value.Kind {
	cols := []value.Kind{value.KindInt, value.KindBool}
	for i := 0; i < 16; i++ {
		cols = append(cols, value.KindText)
	}
	return cols
}()

// updRandRow returns a prefix length k and k values whose encoding is
// exactly size bytes, with every TEXT at most 256 bytes.
func updRandRow(t *testing.T, rng *rand.Rand, size int) (int, []value.Value) {
	t.Helper()
	try := func(k int, withInt, withBool bool, pickJ func(lo, hi int) int) []value.Value {
		if (withInt && k < 1) || (withBool && k < 2) {
			return nil
		}
		fixed := 2 + (k+7)/8 + 8*btoi(withInt) + btoi(withBool)
		rest := size - fixed
		nText := k - 2
		if nText < 0 {
			nText = 0
		}
		if rest < 0 {
			return nil
		}
		lo, hi := (rest+259)/260, rest/4
		if hi > nText {
			hi = nText
		}
		if lo > hi {
			return nil
		}
		j := pickJ(lo, hi)
		vals := make([]value.Value, k)
		for i := range vals {
			vals[i] = value.Null()
		}
		if withInt {
			vals[0] = value.Int(rng.Int63() - rng.Int63())
		}
		if withBool {
			vals[1] = value.Bool(rng.Intn(2) == 0)
		}
		left := rest - 4*j
		which := rng.Perm(nText)[:j]
		for n, w := range which {
			r := j - n
			l := left - 256*(r-1)
			if l < 0 {
				l = 0
			}
			h := left
			if h > 256 {
				h = 256
			}
			ln := l + rng.Intn(h-l+1)
			left -= ln
			b := make([]byte, ln)
			for i := range b {
				b[i] = byte('A' + rng.Intn(26))
			}
			vals[2+w] = value.Text(string(b))
		}
		return vals
	}
	var vals []value.Value
	for a := 0; a < 50 && vals == nil; a++ {
		vals = try(1+rng.Intn(len(updRandCols)), rng.Intn(2) == 0, rng.Intn(2) == 0, func(lo, hi int) int { return lo + rng.Intn(hi-lo+1) })
	}
	for k := 1; k <= len(updRandCols) && vals == nil; k++ {
		for _, wi := range []bool{false, true} {
			for _, wb := range []bool{false, true} {
				if vals == nil {
					vals = try(k, wi, wb, func(lo, hi int) int { return lo })
				}
			}
		}
	}
	if vals == nil {
		t.Fatalf("test bug: no row of %d bytes", size)
	}
	if n := updEncLen(t, updRandCols[:len(vals)], vals); n != size {
		t.Fatalf("test bug: random row is %d bytes, want %d", n, size)
	}
	return len(vals), vals
}

func updPad(vals []value.Value) []value.Value {
	out := append([]value.Value(nil), vals...)
	for len(out) < len(updRandCols) {
		out = append(out, value.Null())
	}
	return out
}

func updRandSize(rng *rand.Rand) int {
	switch r := rng.Intn(20); {
	case r < 8:
		return 3 + rng.Intn(60)
	case r < 15:
		return 63 + rng.Intn(540)
	case r < 18:
		return 600 + rng.Intn(storage.MaxRowSize-600+1)
	default:
		edges := []int{3, 4, 15, 16, 17, storage.MaxRowSize - 1, storage.MaxRowSize}
		return edges[rng.Intn(len(edges))]
	}
}

func updRandomRun(t *testing.T, seed int64, ops int) {
	rng := rand.New(rand.NewSource(seed))
	p, h := heapNew(t)
	m := newUpdModel(updRandCols)
	dead := map[storage.RID]bool{}
	bigCols, bigRow := heapIntBoolRow(t, storage.MaxRowSize+1)
	inserts, updates, deletes, fails, maxFwd := 0, 0, 0, 0, 0
	check := func(when string) {
		m.check(t, p, h, when)
		m.checkSlots(t, p, h, when)
		if n := m.forwarded(t, p, h, when); n > maxFwd {
			maxFwd = n
		}
		for r := range dead {
			_, err := h.Get(updRandCols, r)
			heapWantErr[*dberr.ExecError](t, fmt.Sprintf("%s: Get(%v) deleted", when, r), err)
			heapPinned0(t, p, "failed Get")
		}
	}
	for op := 0; op < ops; op++ {
		r := rng.Intn(100)
		switch {
		case r < 30 || len(m.live) == 0:
			if len(m.live) > 300 {
				r = 75 // delete instead
				break
			}
			k, vals := updRandRow(t, rng, updRandSize(rng))
			got := heapInsert(t, p, h, updRandCols[:k], vals)
			if _, ok := m.live[got]; ok {
				t.Fatalf("op %d: Insert returned live RID %v", op, got)
			}
			m.live[got] = updPad(vals)
			delete(dead, got)
			inserts++
			continue
		}
		switch {
		case r < 70:
			target := heapPickRID(rng, heapLiveKeys(m.live))
			k, vals := updRandRow(t, rng, updRandSize(rng))
			updUpdate(t, p, h, updRandCols[:k], target, vals)
			m.live[target] = updPad(vals)
			updates++
		case r < 85:
			target := heapPickRID(rng, heapLiveKeys(m.live))
			heapDelete(t, p, h, target)
			delete(m.live, target)
			dead[target] = true
			deletes++
		default:
			fails++
			target := heapPickRID(rng, heapLiveKeys(m.live))
			var err error
			wantTE := false
			switch rng.Intn(8) {
			case 0:
				err = h.Update(bigCols, target, bigRow)
			case 1:
				vals := updPad(nil)
				vals[0] = value.Text("not an int")
				err = h.Update(updRandCols, target, vals)
				wantTE = true
			case 2:
				err = h.Update(updRandCols, target, updPad(nil)[:5])
			case 3:
				n := heapPages(t, p, h)
				err = h.Update(updRandCols, storage.RID{Page: storage.PageID(n + rng.Intn(3))}, updPad(nil))
			case 4:
				pg := storage.PageID(rng.Intn(heapPages(t, p, h)))
				err = h.Update(updRandCols, storage.RID{Page: pg, Slot: storage.SlotID(updSlotCount(t, p, h, pg))}, updPad(nil))
			case 5, 6:
				// A forwarded row's data slot, if any; else a deleted RID.
				var bad storage.RID
				found := false
				if loc := updLocate(t, p, h, target); loc != target {
					bad, found = loc, true
				} else if len(dead) > 0 {
					bad, found = heapPickRID(rng, dead), true
				}
				if !found {
					err = h.Update(bigCols, target, bigRow)
					break
				}
				if rng.Intn(2) == 0 {
					err = h.Update(updRandCols, bad, updPad(nil))
				} else {
					err = h.Delete(bad)
				}
				if err != nil {
					heapPinned0(t, p, "failed call")
					_, err2 := h.Locate(bad)
					heapWantErr[*dberr.ExecError](t, fmt.Sprintf("op %d: Locate(%v)", op, bad), err2)
				}
			default:
				err = h.Update(updRandCols, target, updPad(nil)[:len(updRandCols)-1])
			}
			if wantTE {
				heapWantErr[*dberr.TypeError](t, fmt.Sprintf("op %d: failing call", op), err)
			} else {
				heapWantErr[*dberr.ExecError](t, fmt.Sprintf("op %d: failing call", op), err)
			}
			heapPinned0(t, p, "failed call")
		}
		if op%250 == 249 {
			check(fmt.Sprintf("seed %d op %d", seed, op))
		}
	}
	check(fmt.Sprintf("seed %d end", seed))
	if inserts < 500 || updates < 500 || deletes < 200 || fails < 200 || maxFwd == 0 {
		t.Fatalf("test bug: weak run: %d inserts, %d updates, %d deletes, %d fails, max %d forwarded", inserts, updates, deletes, fails, maxFwd)
	}
}

func TestHeapRandomInsertUpdateDelete(t *testing.T) {
	for _, seed := range []int64{1, 12, 2026} {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			updRandomRun(t, seed, 3000)
		})
	}
}

// --- acceptance: concurrent readers --------------------------------------------------------

func TestHeapConcurrentReadersWithForwardedRows(t *testing.T) {
	f := updFailFix(t)
	f.update(t, rid(1, 8), updITRow(t, 88, 271))
	locs := map[storage.RID]storage.RID{}
	for r := range f.m.live {
		locs[r] = f.locate(t, r)
	}
	want := f.m.sorted()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for it := 0; it < 20; it++ {
				for _, e := range want {
					got, err := f.h.Get(heapIT, e.rid)
					if err != nil || !heapRowsEqual(got, e.row) {
						t.Errorf("goroutine %d: Get(%v) = %s, %v; want %s", g, e.rid, heapShow(got), err, heapShow(e.row))
						return
					}
					loc, err := f.h.Locate(e.rid)
					if err != nil || loc != locs[e.rid] {
						t.Errorf("goroutine %d: Locate(%v) = %v, %v; want %v", g, e.rid, loc, err, locs[e.rid])
						return
					}
				}
				c := f.h.Scan(heapIT)
				i := 0
				for {
					r, row, ok, err := c.Next()
					if err != nil {
						t.Errorf("goroutine %d: Next: %v", g, err)
						return
					}
					if !ok {
						break
					}
					if i >= len(want) || r != want[i].rid || !heapRowsEqual(row, want[i].row) {
						t.Errorf("goroutine %d: scan row %d = %v %s, want entry %d of %d", g, i, r, heapShow(row), i, len(want))
						return
					}
					i++
				}
				c.Close()
				if i != len(want) {
					t.Errorf("goroutine %d: scan returned %d rows, want %d", g, i, len(want))
					return
				}
			}
		}(g)
	}
	wg.Wait()
	heapPinned0(t, f.p, "concurrent readers")
	f.check(t, "after concurrent readers")
}
