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
//
// Sizes used below: heapTextRow(i, L) encodes to 15+L bytes, so a 100-byte
// text gives a 115-byte row; with its 4-byte slot entry a page (4064 bytes
// after the header) holds 34 of them and has 18 bytes left.

// --- helpers ----------------------------------------------------------------

func updUpdate(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, rid storage.RID, row []value.Value) {
	t.Helper()
	if err := h.Update(cols, rid, row); err != nil {
		t.Fatalf("Update(%v, %s): %v", rid, heapShow(row), err)
	}
	heapPinned0(t, p, fmt.Sprintf("Update(%v)", rid))
}

func updUpdateFails[E error](t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, rid storage.RID, row []value.Value) {
	t.Helper()
	err := h.Update(cols, rid, row)
	heapWantErr[E](t, fmt.Sprintf("Update(%v, %s)", rid, heapShow(row)), err)
	heapPinned0(t, p, fmt.Sprintf("failed Update(%v)", rid))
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

func updGetFails(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, rid storage.RID) {
	t.Helper()
	_, err := h.Get(cols, rid)
	heapWantErr[*dberr.ExecError](t, fmt.Sprintf("Get(%v)", rid), err)
	heapPinned0(t, p, fmt.Sprintf("failed Get(%v)", rid))
}

func updDeleteFails(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID) {
	t.Helper()
	err := h.Delete(rid)
	heapWantErr[*dberr.ExecError](t, fmt.Sprintf("Delete(%v)", rid), err)
	heapPinned0(t, p, fmt.Sprintf("failed Delete(%v)", rid))
}

// updPageBytes returns a copy of a heap page.
func updPageBytes(t *testing.T, p *storage.Pool, h *storage.Heap, id storage.PageID) []byte {
	t.Helper()
	hd, err := p.Fetch(h.File(), id)
	if err != nil {
		t.Fatalf("Fetch(page %d): %v", id, err)
	}
	buf := append([]byte(nil), hd.Data()...)
	hd.Release()
	heapPinned0(t, p, "Fetch+Release")
	return buf
}

func updLoad(t *testing.T, buf []byte) storage.SlottedPage {
	t.Helper()
	pg, err := storage.LoadSlottedPage(buf)
	if err != nil {
		t.Fatalf("LoadSlottedPage: %v", err)
	}
	return pg
}

// updRawCell reads the cell in rid's slot with Fetch, LoadSlottedPage and
// SlottedPage.Get.
func updRawCell(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID) ([]byte, error) {
	t.Helper()
	return updLoad(t, updPageBytes(t, p, h, rid.Page)).Get(rid.Slot)
}

func updMustRawCell(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID) []byte {
	t.Helper()
	cell, err := updRawCell(t, p, h, rid)
	if err != nil {
		t.Fatalf("raw cell %v: %v", rid, err)
	}
	return cell
}

// updSlotDeleted checks that SlottedPage.Get of rid's slot returns a
// *dberr.ExecError.
func updSlotDeleted(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID, what string) {
	t.Helper()
	_, err := updRawCell(t, p, h, rid)
	heapWantErr[*dberr.ExecError](t, fmt.Sprintf("%s: SlottedPage.Get of slot %v", what, rid), err)
}

func updSlotCount(t *testing.T, p *storage.Pool, h *storage.Heap, id storage.PageID) int {
	t.Helper()
	return updLoad(t, updPageBytes(t, p, h, id)).SlotCount()
}

// updLiveSlots counts the live slots across all pages of h.
func updLiveSlots(t *testing.T, p *storage.Pool, h *storage.Heap) int {
	t.Helper()
	n := 0
	for id := 0; id < heapPages(t, p, h); id++ {
		pg := updLoad(t, updPageBytes(t, p, h, storage.PageID(id)))
		for s := 0; s < pg.SlotCount(); s++ {
			if _, err := pg.Get(storage.SlotID(s)); err == nil {
				n++
			}
		}
	}
	return n
}

// updMaxInPlace returns the largest cell size that SlottedPage.Update accepts
// for rid's slot, tried on copies of rid's page bytes.
func updMaxInPlace(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID) int {
	t.Helper()
	orig := updPageBytes(t, p, h, rid.Page)
	best := 0
	for n := 1; n <= storage.MaxCellSize+1; n++ {
		cp := append([]byte(nil), orig...)
		if updLoad(t, cp).Update(rid.Slot, bytes.Repeat([]byte{0xA5}, n)) != nil {
			break
		}
		best = n
	}
	if best == 0 {
		t.Fatalf("test bug: SlottedPage.Update accepts nothing for %v", rid)
	}
	return best
}

// updWantCellIsRow checks that the raw cell at rid equals EncodeRow(cols, row).
func updWantCellIsRow(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID, cols []value.Kind, row []value.Value) {
	t.Helper()
	want, err := storage.EncodeRow(cols, row)
	if err != nil {
		t.Fatalf("EncodeRow: %v", err)
	}
	got := updMustRawCell(t, p, h, rid)
	if !bytes.Equal(got, want) {
		t.Fatalf("cell at %v: %d bytes % x..., want EncodeRow's %d bytes % x...", rid, len(got), updHead(got), len(want), updHead(want))
	}
}

func updHead(b []byte) []byte {
	if len(b) > 12 {
		return b[:12]
	}
	return b
}

// updRow is an [INTEGER, TEXT] row of exactly size encoded bytes (size >= 15).
func updRow(t *testing.T, id int, size int) []value.Value {
	t.Helper()
	n := size - 15
	if n < 0 || n > 256 {
		t.Fatalf("test bug: no [INTEGER, TEXT] row of %d bytes with TEXT <= 256", size)
	}
	s := strings.Repeat(string(rune('A'+id%26)), n)
	return []value.Value{value.Int(int64(id)), value.Text(s)}
}

// updSmallRow is a 16-byte [INTEGER, TEXT] row.
func updSmallRow(i int) []value.Value {
	return []value.Value{value.Int(int64(i)), value.Text(string(rune('a' + i%26)))}
}

// updPack inserts rowFor(0), rowFor(1), ... into an empty heap until an
// insert lands on a page other than page 0, and returns every inserted row.
// Page 0 is then packed: the next Insert landed elsewhere.
func updPack(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, rowFor func(i int) []value.Value) []heapEntry {
	t.Helper()
	var out []heapEntry
	for i := 0; i < 100_000; i++ {
		row := rowFor(i)
		rid := heapInsert(t, p, h, cols, row)
		out = append(out, heapEntry{rid, row})
		if rid.Page != 0 {
			return out
		}
	}
	t.Fatalf("test bug: page 0 never filled")
	return nil
}

// updModel is the expected content of a heap: home RID -> row (with all of
// cols' values).
type updModel struct {
	cols []value.Kind
	rows map[storage.RID][]value.Value
}

func updNewModel(cols []value.Kind, es []heapEntry) *updModel {
	m := &updModel{cols: cols, rows: map[storage.RID][]value.Value{}}
	for _, e := range es {
		m.rows[e.rid] = e.row
	}
	return m
}

func (m *updModel) entries() []heapEntry {
	out := make([]heapEntry, 0, len(m.rows))
	for rid, row := range m.rows {
		out = append(out, heapEntry{rid, row})
	}
	heapSortEntries(out)
	return out
}

// check compares h with the model: Get of every row, the full scan (ascending
// home RID), Locate of every row (targets distinct, never another row's home,
// and a data slot is not readable with Get), and the live-slot count (live
// rows plus forwarded rows). It returns the number of forwarded rows.
func (m *updModel) check(t *testing.T, p *storage.Pool, h *storage.Heap, when string) int {
	t.Helper()
	want := m.entries()
	for _, e := range want {
		heapWantRow(t, fmt.Sprintf("%s: Get(%v)", when, e.rid), heapGet(t, p, h, m.cols, e.rid), e.row)
	}
	heapWantEntries(t, when+": scan", heapScanAll(t, p, h, m.cols), want)
	forwarded := 0
	seen := map[storage.RID]storage.RID{}
	for _, e := range want {
		loc := updLocate(t, p, h, e.rid)
		if other, ok := seen[loc]; ok {
			t.Fatalf("%s: Locate(%v) = Locate(%v) = %v", when, e.rid, other, loc)
		}
		seen[loc] = e.rid
		if loc == e.rid {
			continue
		}
		forwarded++
		if _, ok := m.rows[loc]; ok {
			t.Fatalf("%s: Locate(%v) = %v, the home RID of another live row", when, e.rid, loc)
		}
		updGetFails(t, p, h, m.cols, loc)
	}
	if got, wantN := updLiveSlots(t, p, h), len(want)+forwarded; got != wantN {
		t.Fatalf("%s: %d live slots, want %d (%d rows + %d forwarded)", when, got, wantN, len(want), forwarded)
	}
	return forwarded
}

// --- acceptance: in-place update ---------------------------------------------

func TestHeapUpdateInPlaceSameSmallerLarger(t *testing.T) {
	cases := []struct {
		name string
		size int
	}{
		{"same size", 115},
		{"smaller", 22},
		{"smallest TEXT", 15},
		{"16 bytes", 16},
		{"larger", 215},
		{"largest TEXT", 271},
	}
	for _, c := range cases {
		for _, idx := range []int{0, 4, 9} {
			t.Run(fmt.Sprintf("%s idx %d", c.name, idx), func(t *testing.T) {
				p, h := heapNew(t)
				es := heapFill(t, p, h, 10, 100)
				m := updNewModel(heapIT, es)
				pages := heapPages(t, p, h)
				rid := es[idx].rid
				row := updRow(t, 500+idx, c.size)
				updUpdate(t, p, h, heapIT, rid, row)
				m.rows[rid] = row
				heapWantRow(t, "Get after Update", heapGet(t, p, h, heapIT, rid), row)
				if got := updLocate(t, p, h, rid); got != rid {
					t.Fatalf("Locate(%v) = %v, want %v (in place)", rid, got, rid)
				}
				if n := heapPages(t, p, h); n != pages {
					t.Fatalf("NumPages %d -> %d after in-place Update", pages, n)
				}
				if c.size >= 16 {
					updWantCellIsRow(t, p, h, rid, heapIT, row)
				}
				if f := m.check(t, p, h, "after Update"); f != 0 {
					t.Fatalf("%d rows forwarded, want 0", f)
				}
			})
		}
	}
}

func TestHeapUpdateInPlaceOnPackedPage(t *testing.T) {
	p, h := heapNew(t)
	es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
	m := updNewModel(heapIT, es)
	// Shrink three rows: 3 * 93 bytes become free, in holes.
	for i := 0; i < 3; i++ {
		row := updRow(t, 900+i, 22)
		updUpdate(t, p, h, heapIT, es[i].rid, row)
		m.rows[es[i].rid] = row
		if got := updLocate(t, p, h, es[i].rid); got != es[i].rid {
			t.Fatalf("shrunk row %v: Locate = %v", es[i].rid, got)
		}
	}
	pages := heapPages(t, p, h)
	// Grow another row into that space: it only fits if the page compacts.
	rid := es[20].rid
	if max := updMaxInPlace(t, p, h, rid); max < 271 {
		t.Fatalf("test bug: only %d bytes fit in place", max)
	}
	row := updRow(t, 777, 271)
	updUpdate(t, p, h, heapIT, rid, row)
	m.rows[rid] = row
	if got := updLocate(t, p, h, rid); got != rid {
		t.Fatalf("Locate(%v) = %v, want in place", rid, got)
	}
	if n := heapPages(t, p, h); n != pages {
		t.Fatalf("NumPages %d -> %d", pages, n)
	}
	updWantCellIsRow(t, p, h, rid, heapIT, row)
	m.check(t, p, h, "after growing into freed space")
}

func TestHeapUpdateEqualRowChangesNothing(t *testing.T) {
	t.Run("unforwarded", func(t *testing.T) {
		p, h := heapNew(t)
		es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
		m := updNewModel(heapIT, es)
		pages := heapPages(t, p, h)
		for _, idx := range []int{0, len(es) / 2, len(es) - 2, len(es) - 1} {
			rid := es[idx].rid
			eq := append([]value.Value(nil), es[idx].row...)
			updUpdate(t, p, h, heapIT, rid, eq)
			if got := updLocate(t, p, h, rid); got != rid {
				t.Fatalf("Locate(%v) = %v after equal Update", rid, got)
			}
			heapWantRow(t, "Get", heapGet(t, p, h, heapIT, rid), es[idx].row)
			if n := heapPages(t, p, h); n != pages {
				t.Fatalf("NumPages %d -> %d after equal Update", pages, n)
			}
			updWantCellIsRow(t, p, h, rid, heapIT, es[idx].row)
		}
		m.check(t, p, h, "after equal updates")
	})
	t.Run("forwarded", func(t *testing.T) {
		p, h := heapNew(t)
		es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
		m := updNewModel(heapIT, es)
		rid := es[7].rid
		big := updRow(t, 7, 271)
		updUpdate(t, p, h, heapIT, rid, big)
		m.rows[rid] = big
		loc := updLocate(t, p, h, rid)
		if loc == rid {
			t.Fatalf("test bug: row not forwarded")
		}
		pages := heapPages(t, p, h)
		updUpdate(t, p, h, heapIT, rid, append([]value.Value(nil), big...))
		if got := updLocate(t, p, h, rid); got != loc {
			t.Fatalf("Locate(%v) = %v after equal Update, want %v", rid, got, loc)
		}
		heapWantRow(t, "Get", heapGet(t, p, h, heapIT, rid), big)
		if n := heapPages(t, p, h); n != pages {
			t.Fatalf("NumPages %d -> %d after equal Update", pages, n)
		}
		m.check(t, p, h, "after equal update of forwarded row")
	})
}

// --- acceptance: Locate ---------------------------------------------------------

func TestHeapLocateUnforwardedReturnsOwnRID(t *testing.T) {
	p, h := heapNew(t)
	es := heapFill(t, p, h, 90, 100)
	if heapPages(t, p, h) < 3 {
		t.Fatalf("test bug: fewer than 3 pages")
	}
	for _, e := range es {
		if got := updLocate(t, p, h, e.rid); got != e.rid {
			t.Fatalf("Locate(%v) = %v, want own RID", e.rid, got)
		}
	}
}

func TestHeapLocateOnEmptyHeapFails(t *testing.T) {
	p, h := heapNew(t)
	updLocateFails(t, p, h, storage.RID{Page: 0, Slot: 0})
	updLocateFails(t, p, h, storage.RID{Page: 1, Slot: 0})
}

func TestHeapLocateErrors(t *testing.T) {
	p, h := heapNew(t)
	es := heapFill(t, p, h, 80, 100)
	n := heapPages(t, p, h)
	if n < 2 {
		t.Fatalf("test bug: %d pages, want at least 2", n)
	}
	// Deleted RID.
	heapDelete(t, p, h, es[40].rid)
	updLocateFails(t, p, h, es[40].rid)
	// Page out of range.
	for _, pg := range []uint64{uint64(n), uint64(n) + 1, math.MaxUint32} {
		updLocateFails(t, p, h, storage.RID{Page: storage.PageID(pg), Slot: 0})
	}
	// Slot out of range on every page; the last slot is still valid.
	for pg := 0; pg < n; pg++ {
		id := storage.PageID(pg)
		cnt := updSlotCount(t, p, h, id)
		last := storage.RID{Page: id, Slot: storage.SlotID(cnt - 1)}
		if got := updLocate(t, p, h, last); got != last {
			t.Fatalf("Locate(%v) = %v", last, got)
		}
		for _, s := range []int{cnt, cnt + 1, math.MaxUint16} {
			updLocateFails(t, p, h, storage.RID{Page: id, Slot: storage.SlotID(s)})
		}
	}
	// The slot holding a forwarded row's data.
	rid := es[5].rid
	updUpdate(t, p, h, heapIT, rid, updRow(t, 5, 271))
	loc := updLocate(t, p, h, rid)
	if loc == rid {
		t.Fatalf("test bug: row %v not forwarded", rid)
	}
	updLocateFails(t, p, h, loc)
}

// --- acceptance: unforwarded cells are EncodeRow's bytes -------------------------

func TestHeapUnforwardedCellIsEncodeRow(t *testing.T) {
	for _, size := range []int{16, 17, 22, 115, 271} {
		t.Run(fmt.Sprintf("%d bytes", size), func(t *testing.T) {
			p, h := heapNew(t)
			var es []heapEntry
			for i := 0; i < 5; i++ {
				row := updRow(t, i, size)
				es = append(es, heapEntry{heapInsert(t, p, h, heapIT, row), row})
			}
			for _, e := range es {
				updWantCellIsRow(t, p, h, e.rid, heapIT, e.row)
			}
			// After an in-place Update to another size of at least 16 bytes.
			for i, e := range es {
				row := updRow(t, 100+i, 16+(size+i*13)%200)
				updUpdate(t, p, h, heapIT, e.rid, row)
				if got := updLocate(t, p, h, e.rid); got != e.rid {
					t.Fatalf("Locate(%v) = %v", e.rid, got)
				}
				updWantCellIsRow(t, p, h, e.rid, heapIT, row)
			}
		})
	}
	for _, size := range []int{storage.MaxRowSize - 1, storage.MaxRowSize} {
		t.Run(fmt.Sprintf("%d bytes INTEGER/BOOLEAN", size), func(t *testing.T) {
			cols, row := heapIntBoolRow(t, size)
			p, h := heapNew(t)
			rid := heapInsert(t, p, h, cols, row)
			updWantCellIsRow(t, p, h, rid, cols, row)
			row2 := append([]value.Value(nil), row...)
			if cols[0] == value.KindInt {
				row2[0] = value.Int(42)
			} else {
				row2[0] = value.Bool(!row[0].B)
			}
			updUpdate(t, p, h, cols, rid, row2)
			if got := updLocate(t, p, h, rid); got != rid {
				t.Fatalf("Locate(%v) = %v", rid, got)
			}
			updWantCellIsRow(t, p, h, rid, cols, row2)
		})
	}
}

// --- acceptance: the home boundary ----------------------------------------------

func TestHeapUpdateHomeBoundary(t *testing.T) {
	fills := []struct {
		name   string
		rowFor func(i int) []value.Value
	}{
		{"115-byte rows", func(i int) []value.Value { return heapTextRow(i, 100) }},
		{"16-byte rows", updSmallRow},
	}
	for _, f := range fills {
		for _, pos := range []string{"first", "middle", "last"} {
			for _, delta := range []int{-1, 0, 1} {
				t.Run(fmt.Sprintf("%s %s max%+d", f.name, pos, delta), func(t *testing.T) {
					p, h := heapNew(t)
					es := updPack(t, p, h, heapIT, f.rowFor)
					onHome := es[:len(es)-1]
					idx := map[string]int{"first": 0, "middle": len(onHome) / 2, "last": len(onHome) - 1}[pos]
					rid := onHome[idx].rid
					m := updNewModel(heapIT, es)
					max := updMaxInPlace(t, p, h, rid)
					pages := heapPages(t, p, h)
					row := updRow(t, 4000+idx, max+delta)
					updUpdate(t, p, h, heapIT, rid, row)
					m.rows[rid] = row
					loc := updLocate(t, p, h, rid)
					if delta <= 0 {
						if loc != rid {
							t.Fatalf("Update to %d bytes (largest in place %d): Locate = %v, want %v (stays home)", max+delta, max, loc, rid)
						}
						if n := heapPages(t, p, h); n != pages {
							t.Fatalf("NumPages %d -> %d", pages, n)
						}
						updWantCellIsRow(t, p, h, rid, heapIT, row)
					} else if loc.Page == rid.Page {
						t.Fatalf("Update to %d bytes (largest in place %d): Locate = %v, want another page", max+delta, max, loc)
					}
					heapWantRow(t, "Get", heapGet(t, p, h, heapIT, rid), row)
					m.check(t, p, h, "after boundary update")
				})
			}
		}
	}
}

// --- acceptance: MaxRowSize rows can always be forwarded --------------------------

func TestHeapUpdateToMaxRowSizeOnPackedPage(t *testing.T) {
	cols, big := heapIntBoolRow(t, storage.MaxRowSize)
	if cols[0] != value.KindInt || cols[len(cols)-1] != value.KindBool {
		t.Fatalf("test bug: unexpected cols layout")
	}
	small := func(i int) []value.Value {
		row := make([]value.Value, len(cols))
		for j := range row {
			row[j] = value.Null()
		}
		row[0] = value.Int(int64(i))
		return row
	}
	p, h := heapNew(t)
	es := updPack(t, p, h, cols, small)
	m := updNewModel(cols, es)

	rid := es[2].rid
	updUpdate(t, p, h, cols, rid, big)
	m.rows[rid] = big
	if loc := updLocate(t, p, h, rid); loc.Page == rid.Page {
		t.Fatalf("Locate(%v) = %v, want another page", rid, loc)
	}
	heapWantRow(t, "Get MaxRowSize row", heapGet(t, p, h, cols, rid), big)
	m.check(t, p, h, "after MaxRowSize update")

	// The forwarded row updated again at MaxRowSize.
	big2 := append([]value.Value(nil), big...)
	big2[0] = value.Int(-5)
	updUpdate(t, p, h, cols, rid, big2)
	m.rows[rid] = big2
	heapWantRow(t, "Get after second MaxRowSize update", heapGet(t, p, h, cols, rid), big2)

	// Another row on the packed page updated to MaxRowSize-1.
	less := append([]value.Value(nil), big...)
	less[len(less)-1] = value.Null()
	if enc, _ := storage.EncodeRow(cols, less); len(enc) != storage.MaxRowSize-1 {
		t.Fatalf("test bug: row is %d bytes", len(enc))
	}
	rid2 := es[0].rid
	updUpdate(t, p, h, cols, rid2, less)
	m.rows[rid2] = less
	if loc := updLocate(t, p, h, rid2); loc.Page == rid2.Page {
		t.Fatalf("Locate(%v) = %v, want another page", rid2, loc)
	}
	heapWantRow(t, "Get MaxRowSize-1 row", heapGet(t, p, h, cols, rid2), less)
	m.check(t, p, h, "after MaxRowSize-1 update")
}

// --- acceptance: rows smaller than a stub ------------------------------------------

var updTextCol = []value.Kind{value.KindText}

func updText(id, n int) []value.Value {
	s := fmt.Sprintf("%04d", id%10000)
	s += strings.Repeat(string(rune('a'+id%26)), n)
	return []value.Value{value.Text(s[:n])}
}

func TestHeapUpdateNullTextRowGrowsOnPackedPage(t *testing.T) {
	fillers := []struct {
		name   string
		rowFor func(i int) []value.Value
	}{
		{"NULL", func(int) []value.Value { return []value.Value{value.Null()} }},
	}
	for n := 0; n <= 12; n++ {
		n := n
		fillers = append(fillers, struct {
			name   string
			rowFor func(i int) []value.Value
		}{fmt.Sprintf("text %d", n), func(i int) []value.Value { return updText(i, n) }})
	}
	fillers = append(fillers, struct {
		name   string
		rowFor func(i int) []value.Value
	}{"text 100", func(i int) []value.Value { return updText(i, 100) }})

	for _, f := range fillers {
		for _, target := range []int{0, 5} {
			t.Run(fmt.Sprintf("%s target %d", f.name, target), func(t *testing.T) {
				p, h := heapNew(t)
				es := updPack(t, p, h, updTextCol, func(i int) []value.Value {
					if i == target {
						return []value.Value{value.Null()}
					}
					return f.rowFor(i)
				})
				if len(es) <= target+1 {
					t.Fatalf("test bug: page too small")
				}
				m := updNewModel(updTextCol, es)
				rid := es[target].rid
				row := []value.Value{value.Text(strings.Repeat("Z", 200))}
				updUpdate(t, p, h, updTextCol, rid, row)
				m.rows[rid] = row
				heapWantRow(t, "Get after growth", heapGet(t, p, h, updTextCol, rid), row)
				m.check(t, p, h, "after growing the NULL row")
				// And back to NULL.
				updUpdate(t, p, h, updTextCol, rid, []value.Value{value.Null()})
				m.rows[rid] = []value.Value{value.Null()}
				m.check(t, p, h, "after shrinking back to NULL")
			})
		}
	}
}

func TestHeapUpdateManySubStubRowsOnPackedPage(t *testing.T) {
	for _, bigLen := range []int{20, 60} {
		t.Run(fmt.Sprintf("filler text %d", bigLen), func(t *testing.T) {
			p, h := heapNew(t)
			es := updPack(t, p, h, updTextCol, func(i int) []value.Value {
				if i%2 == 0 {
					return []value.Value{value.Null()}
				}
				return updText(i, bigLen)
			})
			m := updNewModel(updTextCol, es)
			var smalls []storage.RID
			for i, e := range es {
				if i%2 == 0 && e.rid.Page == 0 {
					smalls = append(smalls, e.rid)
				}
			}
			if len(smalls) < 20 {
				t.Fatalf("test bug: only %d small rows", len(smalls))
			}
			for k, rid := range smalls {
				row := updText(k, 200)
				updUpdate(t, p, h, updTextCol, rid, row)
				m.rows[rid] = row
				if loc := updLocate(t, p, h, rid); loc == rid {
					t.Fatalf("small row %d (%v): not forwarded", k, rid)
				}
				heapWantRow(t, fmt.Sprintf("Get(%v)", rid), heapGet(t, p, h, updTextCol, rid), row)
				for _, e := range es {
					heapWantRow(t, fmt.Sprintf("after %d updates: Get(%v)", k+1, e.rid), heapGet(t, p, h, updTextCol, e.rid), m.rows[e.rid])
				}
			}
			if f := m.check(t, p, h, "after all small rows grew"); f != len(smalls) {
				t.Fatalf("%d rows forwarded, want %d", f, len(smalls))
			}
		})
	}
}

// --- acceptance: placement of forwarded data ----------------------------------------

func TestHeapForwardPlacementFollowsInsertRule(t *testing.T) {
	n3 := heapRowsToFill(t, 3, 100) // rows that exactly fill pages 0..2
	cases := []struct {
		name     string
		deletes  []int // row indexes to delete first
		target   int   // row index to update
		wantPage storage.PageID
	}{
		{"earlier page with freed slots", []int{n3/3 + 5, n3/3 + 9, n3/3 + 20}, 2*n3/3 + 10, 1},
		{"lowest of two pages with room", []int{3, 4, 5, n3/3 + 10, n3/3 + 11, n3/3 + 12}, 2*n3/3 + 10, 0},
		{"later page with room", []int{2*n3/3 + 1, 2*n3/3 + 2, 2*n3/3 + 3}, 10, 2},
		{"freed slot too small", []int{n3/3 + 5}, 2*n3/3 + 10, 3},
		{"no deletes", nil, 2*n3/3 + 10, 3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			build := func() (*storage.Pool, *storage.Heap, []heapEntry) {
				p, h := heapNew(t)
				es := heapFill(t, p, h, n3+2, 100)
				for _, d := range c.deletes {
					heapDelete(t, p, h, es[d].rid)
				}
				return p, h, es
			}
			p, h, es := build()
			twinP, twin, _ := build()
			gone := map[storage.RID]bool{}
			for _, d := range c.deletes {
				gone[es[d].rid] = true
			}
			m := updNewModel(heapIT, heapWithout(es, gone))
			pages := heapPages(t, p, h)
			row := updRow(t, 12345, 271)
			want := heapInsert(t, twinP, twin, heapIT, row)
			if want.Page != c.wantPage {
				t.Fatalf("test bug: twin Insert went to %v, want page %d", want, c.wantPage)
			}
			rid := es[c.target].rid
			updUpdate(t, p, h, heapIT, rid, row)
			m.rows[rid] = row
			if got := updLocate(t, p, h, rid); got != want {
				t.Fatalf("Locate(%v) = %v, want %v (where Insert puts the row)", rid, got, want)
			}
			if n := heapPages(t, p, h); n != pages {
				t.Fatalf("NumPages %d -> %d", pages, n)
			}
			heapWantRow(t, "Get", heapGet(t, p, h, heapIT, rid), row)
			m.check(t, p, h, "after forwarding")
		})
	}
}

func TestHeapForwardToNewPageWhenNoRoom(t *testing.T) {
	n3 := heapRowsToFill(t, 3, 100)
	p, h := heapNew(t)
	es := heapFill(t, p, h, n3, 100)
	m := updNewModel(heapIT, es)
	if n := heapPages(t, p, h); n != 3 {
		t.Fatalf("test bug: %d pages", n)
	}
	rid := es[n3/2].rid
	row := updRow(t, 1, 271)
	updUpdate(t, p, h, heapIT, rid, row)
	m.rows[rid] = row
	if n := heapPages(t, p, h); n != 4 {
		t.Fatalf("NumPages = %d, want 4 (grows by exactly 1)", n)
	}
	if loc := updLocate(t, p, h, rid); loc.Page != 3 {
		t.Fatalf("Locate(%v) = %v, want page 3 (the new page)", rid, loc)
	}
	heapWantRow(t, "Get", heapGet(t, p, h, heapIT, rid), row)
	m.check(t, p, h, "after forwarding to a new page")
}

// --- acceptance: Scan with forwarded rows --------------------------------------------

func TestHeapScanForwardedRowsAtHomeRID(t *testing.T) {
	n3 := heapRowsToFill(t, 3, 100)
	p, h := heapNew(t)
	es := heapFill(t, p, h, n3+2, 100)
	gone := map[storage.RID]bool{}
	for _, d := range []int{3, 4, 5} {
		heapDelete(t, p, h, es[d].rid)
		gone[es[d].rid] = true
	}
	m := updNewModel(heapIT, heapWithout(es, gone))
	targets := []int{2*n3/3 + 4, n3/3 + 7, 20, n3/3 + 30}
	for k, idx := range targets {
		row := updRow(t, 600+k, 271)
		updUpdate(t, p, h, heapIT, es[idx].rid, row)
		m.rows[es[idx].rid] = row
	}
	dataRIDs := map[storage.RID]bool{}
	earlier, later := false, false
	for _, idx := range targets {
		loc := updLocate(t, p, h, es[idx].rid)
		if loc == es[idx].rid {
			t.Fatalf("test bug: %v not forwarded", es[idx].rid)
		}
		dataRIDs[loc] = true
		if loc.Page < es[idx].rid.Page {
			earlier = true
		} else {
			later = true
		}
	}
	if !earlier || !later {
		t.Fatalf("test bug: want rows forwarded to earlier and later pages")
	}
	got := heapScanAll(t, p, h, heapIT)
	for _, e := range got {
		if dataRIDs[e.rid] {
			t.Fatalf("scan returned data slot %v", e.rid)
		}
	}
	heapWantEntries(t, "scan", got, m.entries())
	m.check(t, p, h, "after forwarding")
}

// --- acceptance: data-slot RIDs are rejected -----------------------------------------

func TestHeapDataSlotRIDRejected(t *testing.T) {
	p, h := heapNew(t)
	es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
	m := updNewModel(heapIT, es)
	rid := es[9].rid
	row := updRow(t, 9, 271)
	updUpdate(t, p, h, heapIT, rid, row)
	m.rows[rid] = row
	loc := updLocate(t, p, h, rid)
	if loc == rid {
		t.Fatalf("test bug: not forwarded")
	}
	pages := heapPages(t, p, h)
	updGetFails(t, p, h, heapIT, loc)
	updUpdateFails[*dberr.ExecError](t, p, h, heapIT, loc, updRow(t, 1, 16))
	updUpdateFails[*dberr.ExecError](t, p, h, heapIT, loc, updRow(t, 1, 271))
	updDeleteFails(t, p, h, loc)
	updLocateFails(t, p, h, loc)
	heapWantRow(t, "Get(home)", heapGet(t, p, h, heapIT, rid), row)
	if got := updLocate(t, p, h, rid); got != loc {
		t.Fatalf("Locate(home) = %v, want %v", got, loc)
	}
	if n := heapPages(t, p, h); n != pages {
		t.Fatalf("NumPages %d -> %d", pages, n)
	}
	m.check(t, p, h, "after rejected data-slot calls")
}

// --- acceptance: forwarded rows move, return home, or stay ---------------------------

func TestHeapForwardedRowMovesToNewDataSlot(t *testing.T) {
	p, h := heapNew(t)
	es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
	rid := es[5].rid
	if max := updMaxInPlace(t, p, h, rid); max >= 135 {
		t.Fatalf("test bug: %d bytes fit at home", max)
	}
	first := updRow(t, 5, 135)
	updUpdate(t, p, h, heapIT, rid, first)
	data1 := updLocate(t, p, h, rid)
	if data1.Page != 1 {
		t.Fatalf("test bug: data at %v, want page 1", data1)
	}
	// Pack the data page.
	var more []heapEntry
	for i := 1000; ; i++ {
		row := heapTextRow(i, 100)
		r := heapInsert(t, p, h, heapIT, row)
		more = append(more, heapEntry{r, row})
		if r.Page != 1 {
			break
		}
	}
	m := updNewModel(heapIT, append(es, more...))
	m.rows[rid] = first
	m.check(t, p, h, "before growth")

	newest := updRow(t, 55, 271)
	updUpdate(t, p, h, heapIT, rid, newest)
	m.rows[rid] = newest
	data2 := updLocate(t, p, h, rid)
	if data2 == rid || data2 == data1 || data2.Page == rid.Page {
		t.Fatalf("Locate(home) = %v; want a new data slot (old %v, home %v)", data2, data1, rid)
	}
	updSlotDeleted(t, p, h, data1, "previous data slot")
	updLocateFails(t, p, h, data1)
	heapWantRow(t, "Get(home)", heapGet(t, p, h, heapIT, rid), newest)
	m.check(t, p, h, "after moving to a new data slot")
}

// updForwarded packs page 0 with 115-byte rows, then forwards es[idx] by
// updating it to 215 bytes (its data lands on page 1, which has room).
func updForwarded(t *testing.T, idx int) (*storage.Pool, *storage.Heap, []heapEntry, *updModel, storage.RID) {
	t.Helper()
	p, h := heapNew(t)
	es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
	m := updNewModel(heapIT, es)
	rid := es[idx].rid
	row := updRow(t, idx, 215)
	updUpdate(t, p, h, heapIT, rid, row)
	m.rows[rid] = row
	data := updLocate(t, p, h, rid)
	if data == rid || data.Page != 1 {
		t.Fatalf("test bug: Locate = %v after forwarding", data)
	}
	return p, h, es, m, data
}

func TestHeapForwardedRowReturnsHome(t *testing.T) {
	for _, delta := range []int{-1, 0} {
		t.Run(fmt.Sprintf("home max%+d", delta), func(t *testing.T) {
			p, h, es, m, data := updForwarded(t, 10)
			rid := es[10].rid
			max := updMaxInPlace(t, p, h, rid) // the stub's space counts
			if max >= 215 || max+delta < 15 {
				t.Fatalf("test bug: home max %d", max)
			}
			row := updRow(t, 70, max+delta)
			updUpdate(t, p, h, heapIT, rid, row)
			m.rows[rid] = row
			if got := updLocate(t, p, h, rid); got != rid {
				t.Fatalf("Update to %d bytes (home max %d): Locate = %v, want %v (home)", max+delta, max, got, rid)
			}
			updSlotDeleted(t, p, h, data, "old data slot")
			heapWantRow(t, "Get", heapGet(t, p, h, heapIT, rid), row)
			updWantCellIsRow(t, p, h, rid, heapIT, row)
			m.check(t, p, h, "after returning home")

			// The home RID keeps working: grow away again, then shrink back.
			grown := updRow(t, 71, 215)
			updUpdate(t, p, h, heapIT, rid, grown)
			m.rows[rid] = grown
			if got := updLocate(t, p, h, rid); got == rid {
				t.Fatalf("Locate = %v after growing again, want forwarded", got)
			}
			heapWantRow(t, "Get after growing again", heapGet(t, p, h, heapIT, rid), grown)
			again := updLocate(t, p, h, rid)
			shrunk := updRow(t, 72, 65)
			updUpdate(t, p, h, heapIT, rid, shrunk)
			m.rows[rid] = shrunk
			if got := updLocate(t, p, h, rid); got != rid {
				t.Fatalf("Locate = %v after shrinking again, want %v", got, rid)
			}
			updSlotDeleted(t, p, h, again, "second data slot")
			heapWantRow(t, "Get after shrinking again", heapGet(t, p, h, heapIT, rid), shrunk)
			m.check(t, p, h, "after second return")
		})
	}
	t.Run("home max+1 stays on data page", func(t *testing.T) {
		p, h, es, m, data := updForwarded(t, 10)
		rid := es[10].rid
		max := updMaxInPlace(t, p, h, rid)
		row := updRow(t, 70, max+1)
		updUpdate(t, p, h, heapIT, rid, row)
		m.rows[rid] = row
		if got := updLocate(t, p, h, rid); got != data {
			t.Fatalf("Update to %d bytes (home max %d): Locate = %v, want %v (stays on data page)", max+1, max, got, data)
		}
		heapWantRow(t, "Get", heapGet(t, p, h, heapIT, rid), row)
		m.check(t, p, h, "after update to home max+1")
	})
	t.Run("home freed by deletes", func(t *testing.T) {
		p, h, es, m, data := updForwarded(t, 10)
		rid := es[10].rid
		for _, d := range []int{0, 1, 2} {
			heapDelete(t, p, h, es[d].rid)
			delete(m.rows, es[d].rid)
		}
		row := updRow(t, 70, 271)
		updUpdate(t, p, h, heapIT, rid, row)
		m.rows[rid] = row
		if got := updLocate(t, p, h, rid); got != rid {
			t.Fatalf("Locate = %v, want %v (fits at home after deletes)", got, rid)
		}
		updSlotDeleted(t, p, h, data, "old data slot")
		heapWantRow(t, "Get", heapGet(t, p, h, heapIT, rid), row)
		m.check(t, p, h, "after returning to a freed home")
	})
}

func TestHeapForwardedRowStaysOnDataPage(t *testing.T) {
	p, h, es, m, data := updForwarded(t, 20)
	rid := es[20].rid
	for _, size := range []int{271, 165, 200, 215} {
		row := updRow(t, size, size)
		updUpdate(t, p, h, heapIT, rid, row)
		m.rows[rid] = row
		if got := updLocate(t, p, h, rid); got != data {
			t.Fatalf("Update to %d bytes: Locate = %v, want %v (unchanged)", size, got, data)
		}
		heapWantRow(t, fmt.Sprintf("Get after %d bytes", size), heapGet(t, p, h, heapIT, rid), row)
	}
	m.check(t, p, h, "after updates on the data page")
}

// --- acceptance: deleting a forwarded row -----------------------------------------------

func TestHeapDeleteForwardedRow(t *testing.T) {
	t.Run("data on an existing page", func(t *testing.T) {
		p, h, es, m, data := updForwarded(t, 3)
		rid := es[3].rid
		heapDelete(t, p, h, rid)
		delete(m.rows, rid)
		updGetFails(t, p, h, heapIT, rid)
		updSlotDeleted(t, p, h, rid, "home slot")
		updSlotDeleted(t, p, h, data, "data slot")
		updLocateFails(t, p, h, rid)
		updDeleteFails(t, p, h, rid)
		heapWantEntries(t, "scan", heapScanAll(t, p, h, heapIT), m.entries())
		m.check(t, p, h, "after deleting forwarded row")
	})
	t.Run("data on a new page", func(t *testing.T) {
		n3 := heapRowsToFill(t, 3, 100)
		p, h := heapNew(t)
		es := heapFill(t, p, h, n3, 100)
		m := updNewModel(heapIT, es)
		rid := es[40].rid
		updUpdate(t, p, h, heapIT, rid, updRow(t, 40, 271))
		data := updLocate(t, p, h, rid)
		if data.Page != 3 {
			t.Fatalf("test bug: data at %v", data)
		}
		heapDelete(t, p, h, rid)
		delete(m.rows, rid)
		updGetFails(t, p, h, heapIT, rid)
		updSlotDeleted(t, p, h, rid, "home slot")
		updSlotDeleted(t, p, h, data, "data slot")
		heapWantEntries(t, "scan", heapScanAll(t, p, h, heapIT), m.entries())
		m.check(t, p, h, "after deleting forwarded row")
	})
}

// --- acceptance: stub and moved cells never decode as rows ------------------------------

func TestHeapForwardCellsDoNotDecode(t *testing.T) {
	p, h, es, _, data := updForwarded(t, 6)
	rid := es[6].rid
	stub := updMustRawCell(t, p, h, rid)
	moved := updMustRawCell(t, p, h, data)
	for _, c := range []struct {
		name string
		cell []byte
	}{{"stub", stub}, {"moved row", moved}} {
		if len(c.cell) < 9 {
			t.Fatalf("%s cell is %d bytes, want at least 9 (count, tag, RID)", c.name, len(c.cell))
		}
		if c.cell[0] != 0 || c.cell[1] != 0 {
			t.Fatalf("%s cell starts % x, want column count 0", c.name, c.cell[:2])
		}
		for _, cols := range [][]value.Kind{heapIT, {value.KindInt, value.KindText, value.KindBool}} {
			_, err := storage.DecodeRow(cols, append([]byte(nil), c.cell...))
			heapWantErr[*dberr.ExecError](t, fmt.Sprintf("DecodeRow(%s cell)", c.name), err)
		}
	}
	if stub[2] == moved[2] {
		t.Fatalf("stub and moved-row cells have the same tag byte %#x", stub[2])
	}
}

// --- acceptance: failed updates change nothing -------------------------------------------

// updFailFixture builds 4 pages of 115-byte rows with a freed slot on page 1,
// two forwarded rows (data on page 3) and a forwarded row that was deleted.
// It returns the heap, its model, a forwarded target, an unforwarded target
// and two deleted RIDs (one plain, one formerly forwarded).
type updFailFixture struct {
	p          *storage.Pool
	h          *storage.Heap
	m          *updModel
	fwd, plain storage.RID
	deleted    []storage.RID
}

func updBuildFail(t *testing.T) updFailFixture {
	t.Helper()
	n3 := heapRowsToFill(t, 3, 100)
	f := updFailFixture{}
	f.p, f.h = heapNew(t)
	es := heapFill(t, f.p, f.h, n3+2, 100)
	f.m = updNewModel(heapIT, es)
	del := es[n3/3+7].rid
	heapDelete(t, f.p, f.h, del)
	delete(f.m.rows, del)
	for _, idx := range []int{5, n3/3 + 12} {
		row := updRow(t, idx, 271)
		updUpdate(t, f.p, f.h, heapIT, es[idx].rid, row)
		f.m.rows[es[idx].rid] = row
	}
	gone := es[2*n3/3+3].rid
	updUpdate(t, f.p, f.h, heapIT, gone, updRow(t, 3, 271))
	heapDelete(t, f.p, f.h, gone)
	delete(f.m.rows, gone)
	f.fwd = es[5].rid
	f.plain = es[n3/3+20].rid
	f.deleted = []storage.RID{del, gone}
	if updLocate(t, f.p, f.h, f.fwd) == f.fwd {
		t.Fatalf("test bug: target not forwarded")
	}
	return f
}

func TestHeapFailedUpdateChangesNothing(t *testing.T) {
	tooBigCols, tooBig := heapIntBoolRow(t, storage.MaxRowSize+1)
	maxCols, maxRow := heapIntBoolRow(t, storage.MaxRowSize)
	type call struct {
		name   string
		rid    func(f updFailFixture) storage.RID
		cols   []value.Kind
		row    []value.Value
		isType bool
	}
	var calls []call
	for _, tg := range []struct {
		name string
		rid  func(f updFailFixture) storage.RID
	}{
		{"forwarded", func(f updFailFixture) storage.RID { return f.fwd }},
		{"unforwarded", func(f updFailFixture) storage.RID { return f.plain }},
	} {
		calls = append(calls,
			call{tg.name + " wrong kind", tg.rid, heapIT, []value.Value{value.Text("x"), value.Text("y")}, true},
			call{tg.name + " wrong kind second column", tg.rid, heapIT, []value.Value{value.Int(1), value.Int(2)}, true},
			call{tg.name + " too few values", tg.rid, heapIT, []value.Value{value.Int(1)}, false},
			call{tg.name + " too many values", tg.rid, heapIT, []value.Value{value.Int(1), value.Text("a"), value.Int(2)}, false},
			call{tg.name + " MaxRowSize+1", tg.rid, tooBigCols, tooBig, false},
		)
	}
	ridCalls := []struct {
		name string
		rid  func(f updFailFixture) storage.RID
	}{
		{"deleted RID", func(f updFailFixture) storage.RID { return f.deleted[0] }},
		{"deleted forwarded RID", func(f updFailFixture) storage.RID { return f.deleted[1] }},
		{"page NumPages", func(f updFailFixture) storage.RID { return storage.RID{Page: 4} }},
		{"page NumPages+1", func(f updFailFixture) storage.RID { return storage.RID{Page: 5} }},
		{"page MaxUint32", func(f updFailFixture) storage.RID { return storage.RID{Page: math.MaxUint32} }},
		{"slot MaxUint16", func(f updFailFixture) storage.RID { return storage.RID{Page: 0, Slot: math.MaxUint16} }},
	}
	for pg := 0; pg < 4; pg++ {
		pg := pg
		ridCalls = append(ridCalls, struct {
			name string
			rid  func(f updFailFixture) storage.RID
		}{fmt.Sprintf("slot count on page %d", pg), func(f updFailFixture) storage.RID {
			return storage.RID{Page: storage.PageID(pg), Slot: storage.SlotID(updSlotCount(t, f.p, f.h, storage.PageID(pg)))}
		}})
	}
	for _, rc := range ridCalls {
		calls = append(calls,
			call{rc.name + " small row", rc.rid, heapIT, updRow(t, 1, 16), false},
			call{rc.name + " large row", rc.rid, heapIT, updRow(t, 1, 271), false},
		)
	}

	for _, c := range calls {
		t.Run(c.name, func(t *testing.T) {
			f := updBuildFail(t)
			twin := updBuildFail(t)
			if heapPages(t, f.p, f.h) != 4 {
				t.Fatalf("test bug: fixture has %d pages", heapPages(t, f.p, f.h))
			}
			locs := map[storage.RID]storage.RID{}
			for rid := range f.m.rows {
				locs[rid] = updLocate(t, f.p, f.h, rid)
			}
			slots := updLiveSlots(t, f.p, f.h)
			rid := c.rid(f)
			if c.isType {
				updUpdateFails[*dberr.TypeError](t, f.p, f.h, c.cols, rid, c.row)
			} else {
				updUpdateFails[*dberr.ExecError](t, f.p, f.h, c.cols, rid, c.row)
			}
			if n := heapPages(t, f.p, f.h); n != 4 {
				t.Fatalf("NumPages 4 -> %d after failed Update", n)
			}
			for r, want := range locs {
				if got := updLocate(t, f.p, f.h, r); got != want {
					t.Fatalf("Locate(%v) = %v after failed Update, want %v", r, got, want)
				}
			}
			if got := updLiveSlots(t, f.p, f.h); got != slots {
				t.Fatalf("live slots %d -> %d after failed Update", slots, got)
			}
			f.m.check(t, f.p, f.h, "after failed Update")
			// The next inserts get the RIDs they would have got anyway.
			for i, ins := range []struct {
				cols []value.Kind
				row  []value.Value
			}{
				{heapIT, heapTextRow(9001, 100)},
				{heapIT, updRow(t, 9002, 271)},
				{maxCols, maxRow},
			} {
				got := heapInsert(t, f.p, f.h, ins.cols, ins.row)
				want := heapInsert(t, twin.p, twin.h, ins.cols, ins.row)
				if got != want {
					t.Fatalf("insert #%d after failed Update got %v, want %v", i, got, want)
				}
			}
		})
	}
}

// --- acceptance: ALTER TABLE ADD COLUMN then update -----------------------------------------

func TestHeapUpdateAfterAlterAddColumn(t *testing.T) {
	f := heapAlter(t)
	m := updNewModel(f.newKinds, f.oldSnapshot)
	updates := []struct {
		idx int
		row []value.Value
	}{
		{0, []value.Value{value.Int(1), value.Text("uno"), value.Bool(true)}},
		{1, []value.Value{value.Null(), value.Null(), value.Bool(false)}},
		{10, []value.Value{value.Int(10), value.Text(strings.Repeat("w", 256)), value.Bool(false)}},
		{50, []value.Value{value.Int(50), value.Text("short"), value.Bool(true)}},
		{82, []value.Value{value.Int(82), value.Text(strings.Repeat("v", 200)), value.Null()}},
	}
	forwarded := false
	for _, u := range updates {
		rid := f.old[u.idx].rid
		updUpdate(t, f.p, f.h, f.newKinds, rid, u.row)
		m.rows[rid] = u.row
		heapWantRow(t, fmt.Sprintf("Get(%v) with new kinds", rid), heapGet(t, f.p, f.h, f.newKinds, rid), u.row)
		_, err := f.h.Get(f.oldKinds, rid)
		heapWantErr[*dberr.ExecError](t, fmt.Sprintf("Get(%v) with old kinds", rid), err)
		heapPinned0(t, f.p, "failed Get")
		if updLocate(t, f.p, f.h, rid) != rid {
			forwarded = true
		}
	}
	if !forwarded {
		t.Fatalf("test bug: no update was forwarded")
	}
	// Rows not updated still read with either kinds.
	for _, idx := range []int{2, 30, 81} {
		e := f.old[idx]
		heapWantRow(t, "old row with old kinds", heapGet(t, f.p, f.h, f.oldKinds, e.rid), e.row)
	}
	m.check(t, f.p, f.h, "after updates with new kinds")
}

// --- acceptance: dirty pages ------------------------------------------------------------------

func updWantDirty(t *testing.T, p *storage.Pool, h *storage.Heap, id storage.PageID, what string) {
	t.Helper()
	d, err := p.IsDirty(h.File(), id)
	if err != nil {
		t.Fatalf("IsDirty(%d): %v", id, err)
	}
	if !d {
		t.Fatalf("%s: page %d not dirty after Update following FlushFile", what, id)
	}
}

func updFlush(t *testing.T, p *storage.Pool, h *storage.Heap) {
	t.Helper()
	if err := p.FlushFile(h.File()); err != nil {
		t.Fatalf("FlushFile: %v", err)
	}
	for id := 0; id < heapPages(t, p, h); id++ {
		if d, _ := p.IsDirty(h.File(), storage.PageID(id)); d {
			t.Fatalf("test bug: page %d dirty after FlushFile", id)
		}
	}
}

func TestHeapUpdateAfterFlushDirtiesPages(t *testing.T) {
	n3 := heapRowsToFill(t, 3, 100)
	t.Run("in place", func(t *testing.T) {
		for _, idx := range []int{1, n3/3 + 4, 2*n3/3 + 4} {
			p, h := heapNew(t)
			es := heapFill(t, p, h, n3, 100)
			updFlush(t, p, h)
			if err := h.Update(heapIT, es[idx].rid, heapTextRow(idx+500, 100)); err != nil {
				t.Fatalf("Update: %v", err)
			}
			updWantDirty(t, p, h, es[idx].rid.Page, "in-place Update")
			if loc := updLocate(t, p, h, es[idx].rid); loc != es[idx].rid {
				t.Fatalf("test bug: forwarded to %v", loc)
			}
		}
	})
	t.Run("forwarded to a later page", func(t *testing.T) {
		p, h := heapNew(t)
		es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
		updFlush(t, p, h)
		rid := es[3].rid
		if err := h.Update(heapIT, rid, updRow(t, 3, 271)); err != nil {
			t.Fatalf("Update: %v", err)
		}
		updWantDirty(t, p, h, 0, "home page")
		updWantDirty(t, p, h, 1, "data page")
		if loc := updLocate(t, p, h, rid); loc.Page != 1 {
			t.Fatalf("Locate = %v, want data on page 1", loc)
		}
	})
	t.Run("forwarded to an earlier page", func(t *testing.T) {
		p, h := heapNew(t)
		es := heapFill(t, p, h, n3+1, 100)
		for _, d := range []int{3, 4, 5} {
			heapDelete(t, p, h, es[d].rid)
		}
		updFlush(t, p, h)
		rid := es[2*n3/3+5].rid
		if err := h.Update(heapIT, rid, updRow(t, 3, 271)); err != nil {
			t.Fatalf("Update: %v", err)
		}
		updWantDirty(t, p, h, rid.Page, "home page")
		updWantDirty(t, p, h, 0, "data page")
		if loc := updLocate(t, p, h, rid); loc.Page != 0 {
			t.Fatalf("Locate = %v, want data on page 0", loc)
		}
	})
}

// --- acceptance: seeded random model check --------------------------------------------------

// updWide is the random test's schema: TEXT, 7 BOOLEAN, 500 INTEGER. Rows are
// stored with a prefix of it and read back padded with NULL (D-18), so their
// encoded size can be anything from 3 bytes to past MaxRowSize while every
// TEXT value stays at most 256 bytes.
var updWide = func() []value.Kind {
	cols := []value.Kind{value.KindText}
	for i := 0; i < 7; i++ {
		cols = append(cols, value.KindBool)
	}
	for i := 0; i < 500; i++ {
		cols = append(cols, value.KindInt)
	}
	return cols
}()

func updRandText(rng *rand.Rand, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + rng.Intn(26))
	}
	return string(b)
}

// updWideRow returns a row of exactly size encoded bytes: the prefix of
// updWide it is stored with, the stored values, and the values Get returns.
func updWideRow(t *testing.T, rng *rand.Rand, size int) ([]value.Kind, []value.Value, []value.Value) {
	t.Helper()
	aStart := 0
	if size > 300 {
		aStart = (size-300)/8 - 2
		if aStart < 0 {
			aStart = 0
		}
	}
	for a := aStart; a <= 500; a++ {
		ks := []int{8 + a}
		if a == 0 {
			ks = []int{1, 2, 3, 4, 5, 6, 7, 8}
		}
		for _, k := range ks {
			r := size - (2 + (k+7)/8 + 8*a)
			if r < 0 {
				continue
			}
			maxB := k - 1
			if maxB > 7 {
				maxB = 7
			}
			start := rng.Intn(maxB + 1)
			for j := 0; j <= maxB; j++ {
				nb := (start + j) % (maxB + 1)
				tp := r - nb
				if tp != 0 && (tp < 4 || tp > 260) {
					continue
				}
				row := make([]value.Value, k)
				if tp == 0 {
					row[0] = value.Null()
				} else {
					row[0] = value.Text(updRandText(rng, tp-4))
				}
				for c := 1; c < k && c <= 7; c++ {
					if c <= nb {
						row[c] = value.Bool(rng.Intn(2) == 0)
					} else {
						row[c] = value.Null()
					}
				}
				for c := 8; c < k; c++ {
					row[c] = value.Int(rng.Int63() - math.MaxInt64/2)
				}
				enc, err := storage.EncodeRow(updWide[:k], row)
				if err != nil {
					t.Fatalf("EncodeRow: %v", err)
				}
				if len(enc) != size {
					t.Fatalf("test bug: built row is %d bytes, want %d", len(enc), size)
				}
				full := append(append([]value.Value(nil), row...), make([]value.Value, len(updWide)-k)...)
				for c := k; c < len(full); c++ {
					full[c] = value.Null()
				}
				return updWide[:k], row, full
			}
		}
	}
	t.Fatalf("test bug: no row of %d bytes", size)
	return nil, nil, nil
}

func updRandSize(rng *rand.Rand) int {
	edges := []int{3, 4, 5, 8, 9, 10, 15, 16, 17, storage.MaxRowSize - 1, storage.MaxRowSize}
	switch r := rng.Intn(100); {
	case r < 8:
		return edges[rng.Intn(len(edges))]
	case r < 35:
		return 3 + rng.Intn(30)
	case r < 85:
		return 3 + rng.Intn(300)
	case r < 96:
		return 300 + rng.Intn(1200)
	default:
		return 1500 + rng.Intn(storage.MaxRowSize-1500+1)
	}
}

func updRandomRun(t *testing.T, seed int64, ops int) {
	t.Helper()
	rng := rand.New(rand.NewSource(seed))
	p, h := heapNew(t)
	m := updNewModel(updWide, nil)
	dead := map[storage.RID]bool{}
	inserts, updates, deletes, fails, maxFwd := 0, 0, 0, 0, 0
	pick := func() storage.RID { return heapPickRID(rng, heapLiveKeys(m.rows)) }
	for op := 0; op < ops; op++ {
		r := rng.Intn(100)
		switch {
		case r < 20 && len(m.rows) > 0:
			fails++
			np := heapPages(t, p, h)
			target := pick()
			before := m.rows[target]
			what := fmt.Sprintf("op %d", op)
			switch rng.Intn(9) {
			case 0:
				cols, row, _ := updWideRow(t, rng, storage.MaxRowSize+1)
				updUpdateFails[*dberr.ExecError](t, p, h, cols, target, row)
			case 1:
				row := make([]value.Value, len(updWide))
				for i := range row {
					row[i] = value.Null()
				}
				row[1+rng.Intn(20)] = value.Text("wrong")
				updUpdateFails[*dberr.TypeError](t, p, h, updWide, target, row)
			case 2:
				_, row, _ := updWideRow(t, rng, 3+rng.Intn(200))
				updUpdateFails[*dberr.ExecError](t, p, h, updWide, target, row[:len(row)-1])
			case 3:
				rid := storage.RID{Page: storage.PageID(np + rng.Intn(3)), Slot: storage.SlotID(rng.Intn(4))}
				cols, row, _ := updWideRow(t, rng, 3+rng.Intn(300))
				updUpdateFails[*dberr.ExecError](t, p, h, cols, rid, row)
				updLocateFails(t, p, h, rid)
				updDeleteFails(t, p, h, rid)
			case 4:
				pg := storage.PageID(rng.Intn(np))
				rid := storage.RID{Page: pg, Slot: storage.SlotID(updSlotCount(t, p, h, pg) + rng.Intn(3))}
				cols, row, _ := updWideRow(t, rng, 3+rng.Intn(300))
				updUpdateFails[*dberr.ExecError](t, p, h, cols, rid, row)
				updLocateFails(t, p, h, rid)
				updDeleteFails(t, p, h, rid)
			case 5, 6:
				if len(dead) == 0 {
					break
				}
				rid := heapPickRID(rng, dead)
				cols, row, _ := updWideRow(t, rng, updRandSize(rng))
				updUpdateFails[*dberr.ExecError](t, p, h, cols, rid, row)
				updLocateFails(t, p, h, rid)
				updDeleteFails(t, p, h, rid)
				updGetFails(t, p, h, updWide, rid)
			default:
				// A data slot: find a forwarded row.
				var data storage.RID
				found := false
				for try := 0; try < 20 && !found; try++ {
					home := pick()
					if loc := updLocate(t, p, h, home); loc != home {
						data, found = loc, true
					}
				}
				if !found {
					break
				}
				cols, row, _ := updWideRow(t, rng, updRandSize(rng))
				updUpdateFails[*dberr.ExecError](t, p, h, cols, data, row)
				updLocateFails(t, p, h, data)
				updDeleteFails(t, p, h, data)
				updGetFails(t, p, h, updWide, data)
			}
			if n := heapPages(t, p, h); n != np {
				t.Fatalf("%s: failed call changed NumPages %d -> %d", what, np, n)
			}
			heapWantRow(t, what+": Get after failed call", heapGet(t, p, h, updWide, target), before)
		case r < 55 && len(m.rows) > 0:
			rid := pick()
			cols, row, full := updWideRow(t, rng, updRandSize(rng))
			updUpdate(t, p, h, cols, rid, row)
			m.rows[rid] = full
			updates++
		case r < 70 && len(m.rows) > 0:
			rid := pick()
			heapDelete(t, p, h, rid)
			delete(m.rows, rid)
			dead[rid] = true
			deletes++
		default:
			cols, row, full := updWideRow(t, rng, updRandSize(rng))
			rid := heapInsert(t, p, h, cols, row)
			if _, ok := m.rows[rid]; ok {
				t.Fatalf("op %d: Insert returned live RID %v", op, rid)
			}
			delete(dead, rid)
			m.rows[rid] = full
			inserts++
		}
		if op%250 == 249 {
			if f := m.check(t, p, h, fmt.Sprintf("after op %d", op)); f > maxFwd {
				maxFwd = f
			}
		}
	}
	m.check(t, p, h, "final")
	if inserts < 500 || updates < 500 || deletes < 200 || fails < 200 || maxFwd < 5 {
		t.Fatalf("test bug: weak mix: %d inserts, %d updates, %d deletes, %d failing calls, at most %d forwarded",
			inserts, updates, deletes, fails, maxFwd)
	}
}

func TestHeapRandomInsertUpdateDelete(t *testing.T) {
	for _, seed := range []int64{1, 12, 20261206} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			updRandomRun(t, seed, 3000)
		})
	}
}

// --- acceptance: concurrent readers -------------------------------------------------------------

func TestHeapConcurrentReadersWithForwardedRows(t *testing.T) {
	p, h := heapNew(t)
	es := heapFill(t, p, h, 120, 100)
	m := updNewModel(heapIT, es)
	for _, idx := range []int{2, 10, 40, 41, 75, 100} {
		row := updRow(t, idx, 271)
		updUpdate(t, p, h, heapIT, es[idx].rid, row)
		m.rows[es[idx].rid] = row
	}
	if f := m.check(t, p, h, "setup"); f == 0 {
		t.Fatalf("test bug: no forwarded rows")
	}
	want := m.entries()
	locs := map[storage.RID]storage.RID{}
	for _, e := range want {
		locs[e.rid] = updLocate(t, p, h, e.rid)
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for round := 0; round < 20; round++ {
				for i := g % 3; i < len(want); i += 3 {
					got, err := h.Get(heapIT, want[i].rid)
					if err != nil || !heapRowsEqual(got, want[i].row) {
						t.Errorf("goroutine %d: Get(%v) = %s, %v", g, want[i].rid, heapShow(got), err)
						return
					}
					loc, err := h.Locate(want[i].rid)
					if err != nil || loc != locs[want[i].rid] {
						t.Errorf("goroutine %d: Locate(%v) = %v, %v; want %v", g, want[i].rid, loc, err, locs[want[i].rid])
						return
					}
				}
				c := h.Scan(heapIT)
				n := 0
				for {
					rid, row, ok, err := c.Next()
					if err != nil {
						t.Errorf("goroutine %d: Next: %v", g, err)
						break
					}
					if !ok {
						break
					}
					if n >= len(want) || rid != want[n].rid || !heapRowsEqual(row, want[n].row) {
						t.Errorf("goroutine %d: scan row %d = %v %s, unexpected", g, n, rid, heapShow(row))
						break
					}
					n++
				}
				c.Close()
				if n != len(want) && !t.Failed() {
					t.Errorf("goroutine %d: scan returned %d rows, want %d", g, n, len(want))
				}
			}
		}(g)
	}
	wg.Wait()
	heapPinned0(t, p, "concurrent readers")
}

// --- mutation round 1 ----------------------------------------------------------

// TestHeapUpdateSameSizeOnFullPageStaysHome: a row grown to exactly the
// largest size SlottedPage.Update accepts stays home and leaves page 0 with no
// free space at all; every row on it (all at least 16 bytes) then takes a
// same-size and an equal update in place: Locate(rid) == rid, NumPages
// unchanged, cell == EncodeRow, every row keeps its RID and values.
func TestHeapUpdateSameSizeOnFullPageStaysHome(t *testing.T) {
	for _, pos := range []string{"first", "middle", "last"} {
		for _, id := range []int64{0, 512} {
			t.Run(fmt.Sprintf("%s grown id %d", pos, id), func(t *testing.T) {
				p, h := heapNew(t)
				es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
				m := updNewModel(heapIT, es)
				onHome := es[:len(es)-1]
				g := map[string]int{"first": 0, "middle": len(onHome) / 2, "last": len(onHome) - 1}[pos]
				grown := onHome[g].rid
				max := updMaxInPlace(t, p, h, grown)
				pages := heapPages(t, p, h)
				big := []value.Value{value.Int(id), value.Text(strings.Repeat("g", max-15))}
				updUpdate(t, p, h, heapIT, grown, big)
				m.rows[grown] = big
				if loc := updLocate(t, p, h, grown); loc != grown {
					t.Fatalf("Update to %d bytes (largest in place): Locate = %v, want %v", max, loc, grown)
				}
				for _, e := range onHome {
					if e.rid == grown {
						continue
					}
					if got, want := updMaxInPlace(t, p, h, e.rid), len(heapEncode(t, m.rows[e.rid])); got != want {
						t.Fatalf("test bug: page 0 not full: slot %v takes %d bytes, holds %d", e.rid, got, want)
					}
					break
				}
				for k, e := range onHome {
					rid := e.rid
					var row []value.Value
					if rid == grown {
						row = append([]value.Value(nil), big...) // equal row
					} else {
						row = heapTextRow(2000+k, 100) // same size, new values
					}
					updUpdate(t, p, h, heapIT, rid, row)
					m.rows[rid] = row
					if loc := updLocate(t, p, h, rid); loc != rid {
						t.Fatalf("same-size Update of %v on a full page: Locate = %v, want %v", rid, loc, rid)
					}
					if n := heapPages(t, p, h); n != pages {
						t.Fatalf("NumPages %d -> %d after same-size Update of %v", pages, n, rid)
					}
					updWantCellIsRow(t, p, h, rid, heapIT, row)
					heapWantRow(t, "Get", heapGet(t, p, h, heapIT, rid), row)
				}
				if f := m.check(t, p, h, "after same-size updates on a full page"); f != 0 {
					t.Fatalf("%d rows forwarded, want 0", f)
				}
			})
		}
	}
}

func heapEncode(t *testing.T, row []value.Value) []byte {
	t.Helper()
	b, err := storage.EncodeRow(heapIT, row)
	if err != nil {
		t.Fatalf("EncodeRow: %v", err)
	}
	return b
}

// TestHeapUpdateSubStubRowEqualOnPackedPage: on a page packed with rows
// smaller than a stub, an equal or same-size update of such a row changes
// nothing about where it lives: Locate(rid) == rid, NumPages unchanged, every
// row keeps its RID and values.
func TestHeapUpdateSubStubRowEqualOnPackedPage(t *testing.T) {
	fillers := []struct {
		name   string
		rowFor func(i int) []value.Value
	}{
		{"NULL", func(int) []value.Value { return []value.Value{value.Null()} }},
		{"text 0", func(i int) []value.Value { return updText(i, 0) }},
		{"text 1", func(i int) []value.Value { return updText(i, 1) }},
	}
	for _, f := range fillers {
		t.Run(f.name, func(t *testing.T) {
			p, h := heapNew(t)
			es := updPack(t, p, h, updTextCol, func(i int) []value.Value {
				if i%3 == 0 {
					return []value.Value{value.Null()}
				}
				return f.rowFor(i)
			})
			m := updNewModel(updTextCol, es)
			pages := heapPages(t, p, h)
			onHome := es[:len(es)-1]
			if len(onHome) < 30 {
				t.Fatalf("test bug: only %d rows on page 0", len(onHome))
			}
			for k, e := range onHome {
				if k%3 != 0 && k%7 != 1 {
					continue
				}
				row := append([]value.Value(nil), e.row...) // equal row
				if k%3 != 0 && f.name == "text 1" {
					row = updText(k+500, 1) // same size, new value
				}
				updUpdate(t, p, h, updTextCol, e.rid, row)
				m.rows[e.rid] = row
				if loc := updLocate(t, p, h, e.rid); loc != e.rid {
					t.Fatalf("equal/same-size Update of %v (%s): Locate = %v, want %v", e.rid, heapShow(row), loc, e.rid)
				}
				if n := heapPages(t, p, h); n != pages {
					t.Fatalf("NumPages %d -> %d after Update of %v", pages, n, e.rid)
				}
				heapWantRow(t, "Get", heapGet(t, p, h, updTextCol, e.rid), row)
			}
			if fw := m.check(t, p, h, "after equal updates of small rows"); fw != 0 {
				t.Fatalf("%d rows forwarded, want 0", fw)
			}
		})
	}
}

// TestHeapInsertExactlyFillingPage: 32 rows of 123 bytes (plus 4-byte slot
// entries) fill the 4064 bytes after a page's header exactly. The 32nd still
// lands on page 0 (it has room), and with three such full pages, deleting a
// row on page 0 lets the next same-size Insert take its slot (Step 11's rule:
// lowest page with a deleted slot and room), NumPages unchanged.
func TestHeapInsertExactlyFillingPage(t *testing.T) {
	const perPage, textLen = 32, 108
	p, h := heapNew(t)
	m := updNewModel(heapIT, nil)
	for i := 0; i < 3*perPage; i++ {
		row := heapTextRow(i, textLen)
		if n := len(heapEncode(t, row)); n != 123 {
			t.Fatalf("test bug: row is %d bytes", n)
		}
		want := storage.RID{Page: storage.PageID(i / perPage), Slot: storage.SlotID(i % perPage)}
		if i%perPage == perPage-1 {
			pg := updLoad(t, updPageBytes(t, p, h, want.Page))
			if !pg.CanInsert(123) || pg.CanInsert(124) {
				t.Fatalf("test bug: page %d is not exactly 127 bytes short of full", want.Page)
			}
		}
		rid := heapInsert(t, p, h, heapIT, row)
		if rid != want {
			t.Fatalf("Insert #%d (exactly filling page %d at the 32nd): RID %v, want %v", i, want.Page, rid, want)
		}
		m.rows[rid] = row
	}
	if n := heapPages(t, p, h); n != 3 {
		t.Fatalf("NumPages %d, want 3", n)
	}
	for _, slot := range []storage.SlotID{5, 0, perPage - 1} {
		rid := storage.RID{Page: 0, Slot: slot}
		heapDelete(t, p, h, rid)
		delete(m.rows, rid)
		row := heapTextRow(500+int(slot), textLen)
		got := heapInsert(t, p, h, heapIT, row)
		if got != rid {
			t.Fatalf("same-size Insert after deleting %v on a full page: RID %v, want %v", rid, got, rid)
		}
		m.rows[got] = row
		if n := heapPages(t, p, h); n != 3 {
			t.Fatalf("NumPages %d, want 3", n)
		}
	}
	m.check(t, p, h, "after exact-fill inserts")
}
