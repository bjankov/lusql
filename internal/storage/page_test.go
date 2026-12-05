package storage_test

import (
	"bytes"
	"fmt"
	"testing"

	"lusql/internal/storage"
)

// Step 8: slotted page with stable slot ids (D-19, D-20, D-16, D-17, D-46).

// --- helpers ----------------------------------------------------------------

// pgCell returns n deterministic bytes; different seeds give different cells.
func pgCell(n, seed int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte((seed*37 + i*11 + 5) % 256)
	}
	return b
}

func pgNew(t *testing.T) (storage.SlottedPage, []byte) {
	t.Helper()
	buf := make([]byte, storage.PageSize)
	p, err := storage.InitSlottedPage(buf)
	if err != nil {
		t.Fatalf("InitSlottedPage: %v", err)
	}
	return p, buf
}

func pgInsert(t *testing.T, p storage.SlottedPage, cell []byte) storage.SlotID {
	t.Helper()
	s, err := p.Insert(cell)
	if err != nil {
		t.Fatalf("Insert(%d bytes): %v", len(cell), err)
	}
	return s
}

func pgDelete(t *testing.T, p storage.SlottedPage, s storage.SlotID) {
	t.Helper()
	if err := p.Delete(s); err != nil {
		t.Fatalf("Delete(%d): %v", s, err)
	}
}

func pgWantCell(t *testing.T, ctx string, p storage.SlottedPage, s storage.SlotID, want []byte) {
	t.Helper()
	got, err := p.Get(s)
	if err != nil {
		t.Errorf("%s: Get(%d): %v", ctx, s, err)
		return
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s: Get(%d) = %d bytes %x..., want %d bytes %x...",
			ctx, s, len(got), pgHead(got), len(want), pgHead(want))
	}
}

func pgHead(b []byte) []byte {
	if len(b) > 8 {
		return b[:8]
	}
	return b
}

// pgLargest returns the largest n in 1..PageSize with CanInsert(n), or 0.
func pgLargest(p storage.SlottedPage) int {
	best := 0
	for n := 1; n <= storage.PageSize; n++ {
		if p.CanInsert(n) {
			best = n
		}
	}
	return best
}

// pgSlot is one slot's observable state: deleted, or live with bytes.
type pgSlot struct {
	live bool
	b    []byte
}

func pgSnapshot(t *testing.T, p storage.SlottedPage) []pgSlot {
	t.Helper()
	out := make([]pgSlot, p.SlotCount())
	for i := range out {
		b, err := p.Get(storage.SlotID(i))
		if err == nil {
			out[i] = pgSlot{live: true, b: append([]byte(nil), b...)}
		} else {
			wantExecError(t, fmt.Sprintf("snapshot Get(%d)", i), err)
		}
	}
	return out
}

func pgWantSnapshot(t *testing.T, ctx string, p storage.SlottedPage, want []pgSlot) {
	t.Helper()
	if got := p.SlotCount(); got != len(want) {
		t.Errorf("%s: SlotCount() = %d, want %d", ctx, got, len(want))
	}
	for i, w := range want {
		b, err := p.Get(storage.SlotID(i))
		switch {
		case w.live && err != nil:
			t.Errorf("%s: Get(%d): %v, want live cell", ctx, i, err)
		case w.live && !bytes.Equal(b, w.b):
			t.Errorf("%s: Get(%d) = %d bytes %x..., want %d bytes %x...",
				ctx, i, len(b), pgHead(b), len(w.b), pgHead(w.b))
		case !w.live:
			wantExecError(t, fmt.Sprintf("%s: Get(deleted %d)", ctx, i), err)
		}
	}
}

// pgFill100 inserts 100-byte cells (seed = slot) while CanInsert(limit) holds
// and returns how many were inserted.
func pgFill100(t *testing.T, p storage.SlottedPage, limit int) int {
	t.Helper()
	n := 0
	for p.CanInsert(limit) {
		s := pgInsert(t, p, pgCell(100, n))
		if int(s) != n {
			t.Fatalf("fill: Insert returned slot %d, want %d", s, n)
		}
		n++
		if n > storage.PageSize {
			t.Fatalf("fill: CanInsert(%d) never became false", limit)
		}
	}
	return n
}

// --- constants --------------------------------------------------------------

func TestPageSizeIs4KiB(t *testing.T) {
	if storage.PageSize != 4096 {
		t.Errorf("PageSize = %d, want 4096", storage.PageSize)
	}
}

func TestMaxCellSizeReservesHeaderSpace(t *testing.T) {
	// Untyped int constant: assignable to int and usable as a length.
	var m int = storage.MaxCellSize
	if !(storage.PageSize-128 <= m && m < storage.PageSize) {
		t.Errorf("MaxCellSize = %d, want PageSize-128 (%d) <= MaxCellSize < PageSize (%d)",
			m, storage.PageSize-128, storage.PageSize)
	}
}

// --- Init / Load ------------------------------------------------------------

func TestInitAndLoadRejectWrongLength(t *testing.T) {
	for _, n := range []int{0, 1, 4095, 4097, 8192} {
		_, err := storage.InitSlottedPage(make([]byte, n))
		wantExecError(t, fmt.Sprintf("InitSlottedPage(len %d)", n), err)
		_, err = storage.LoadSlottedPage(make([]byte, n))
		wantExecError(t, fmt.Sprintf("LoadSlottedPage(len %d)", n), err)
	}
	_, err := storage.InitSlottedPage(nil)
	wantExecError(t, "InitSlottedPage(nil)", err)
	_, err = storage.LoadSlottedPage(nil)
	wantExecError(t, "LoadSlottedPage(nil)", err)
}

func TestLoadRejectsAllZeroPage(t *testing.T) {
	_, err := storage.LoadSlottedPage(make([]byte, storage.PageSize))
	wantExecError(t, "LoadSlottedPage(all zero)", err)
}

func TestInitThenLoadIsEmpty(t *testing.T) {
	p, buf := pgNew(t)
	if got := p.SlotCount(); got != 0 {
		t.Errorf("init: SlotCount() = %d, want 0", got)
	}
	q, err := storage.LoadSlottedPage(buf)
	if err != nil {
		t.Fatalf("LoadSlottedPage(initialised): %v", err)
	}
	if got := q.SlotCount(); got != 0 {
		t.Errorf("load: SlotCount() = %d, want 0", got)
	}
	if got := q.CanInsert(storage.MaxCellSize); !got {
		t.Errorf("load: CanInsert(MaxCellSize) = false, want true")
	}
}

func TestInitOverUsedBufferGivesEmptyPage(t *testing.T) {
	p, buf := pgNew(t)
	pgInsert(t, p, pgCell(500, 1))
	pgInsert(t, p, pgCell(500, 2))
	q, err := storage.InitSlottedPage(buf)
	if err != nil {
		t.Fatalf("re-init: %v", err)
	}
	if got := q.SlotCount(); got != 0 {
		t.Errorf("re-init: SlotCount() = %d, want 0", got)
	}
	_, err = q.Get(0)
	wantExecError(t, "re-init: Get(0)", err)
	if s := pgInsert(t, q, pgCell(storage.MaxCellSize, 3)); s != 0 {
		t.Errorf("re-init: Insert returned slot %d, want 0", s)
	}
}

// --- Insert / Get -----------------------------------------------------------

func TestInsertReturnsSequentialSlotsAndGetReturnsBytes(t *testing.T) {
	p, _ := pgNew(t)
	sizes := []int{1, 7, 100, 3, 250, 1, 64, 12, 999, 2}
	var cells [][]byte
	for i, n := range sizes {
		c := pgCell(n, i)
		cells = append(cells, c)
		if s := pgInsert(t, p, c); int(s) != i {
			t.Errorf("Insert #%d returned slot %d, want %d", i, s, i)
		}
		if got := p.SlotCount(); got != i+1 {
			t.Errorf("after Insert #%d: SlotCount() = %d, want %d", i, got, i+1)
		}
	}
	for i, c := range cells {
		pgWantCell(t, "after inserts", p, storage.SlotID(i), c)
	}
}

func TestInsertStoresZeroBytes(t *testing.T) {
	p, _ := pgNew(t)
	z1 := []byte{0}
	z50 := make([]byte, 50)
	s0 := pgInsert(t, p, z1)
	s1 := pgInsert(t, p, z50)
	pgWantCell(t, "1 zero byte", p, s0, z1)
	pgWantCell(t, "50 zero bytes", p, s1, z50)
}

func TestInsertCopiesCell(t *testing.T) {
	p, _ := pgNew(t)
	c := pgCell(40, 1)
	want := append([]byte(nil), c...)
	s := pgInsert(t, p, c)
	for i := range c {
		c[i] ^= 0xFF
	}
	pgWantCell(t, "after changing input slice", p, s, want)
}

func TestGetReturnsCopy(t *testing.T) {
	p, _ := pgNew(t)
	want := pgCell(40, 2)
	s := pgInsert(t, p, want)
	g, err := p.Get(s)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	for i := range g {
		g[i] ^= 0xFF
	}
	pgWantCell(t, "after changing Get result", p, s, want)
}

func TestUpdateCopiesCell(t *testing.T) {
	p, _ := pgNew(t)
	s := pgInsert(t, p, pgCell(40, 1))
	c := pgCell(40, 9)
	want := append([]byte(nil), c...)
	if err := p.Update(s, c); err != nil {
		t.Fatalf("Update: %v", err)
	}
	for i := range c {
		c[i] ^= 0xFF
	}
	pgWantCell(t, "after changing Update input", p, s, want)
}

// --- capacity boundaries ----------------------------------------------------

func TestEmptyPageCapacityBoundary(t *testing.T) {
	p, _ := pgNew(t)
	if !p.CanInsert(storage.MaxCellSize) {
		t.Errorf("empty: CanInsert(MaxCellSize) = false, want true")
	}
	if p.CanInsert(storage.MaxCellSize + 1) {
		t.Errorf("empty: CanInsert(MaxCellSize+1) = true, want false")
	}
	_, err := p.Insert(pgCell(storage.MaxCellSize+1, 1))
	wantExecError(t, "empty: Insert(MaxCellSize+1)", err)
	if got := p.SlotCount(); got != 0 {
		t.Errorf("after failed Insert: SlotCount() = %d, want 0", got)
	}
	// The failed insert must not have used up space.
	if !p.CanInsert(storage.MaxCellSize) {
		t.Errorf("after failed Insert: CanInsert(MaxCellSize) = false, want true")
	}
}

func TestMaxCellFillsPage(t *testing.T) {
	p, _ := pgNew(t)
	big := pgCell(storage.MaxCellSize, 3)
	if s := pgInsert(t, p, big); s != 0 {
		t.Errorf("Insert(MaxCellSize) returned slot %d, want 0", s)
	}
	if p.CanInsert(1) {
		t.Errorf("full: CanInsert(1) = true, want false")
	}
	_, err := p.Insert([]byte{7})
	wantExecError(t, "full: Insert(1 byte)", err)
	if got := p.SlotCount(); got != 1 {
		t.Errorf("full: SlotCount() = %d, want 1", got)
	}
	pgWantCell(t, "full", p, 0, big)
}

func TestCanInsertNonPositiveIsFalse(t *testing.T) {
	p, _ := pgNew(t)
	for _, n := range []int{0, -1, -4096} {
		if p.CanInsert(n) {
			t.Errorf("CanInsert(%d) = true, want false", n)
		}
	}
}

func TestEmptyCellRejected(t *testing.T) {
	p, _ := pgNew(t)
	_, err := p.Insert([]byte{})
	wantExecError(t, "Insert(empty)", err)
	_, err = p.Insert(nil)
	wantExecError(t, "Insert(nil)", err)
	if got := p.SlotCount(); got != 0 {
		t.Errorf("after empty Insert: SlotCount() = %d, want 0", got)
	}

	old := pgCell(30, 4)
	s := pgInsert(t, p, old)
	wantExecError(t, "Update(empty)", p.Update(s, []byte{}))
	wantExecError(t, "Update(nil)", p.Update(s, nil))
	pgWantCell(t, "after empty Update", p, s, old)
}

// pgScenarios are partly filled pages; each builder is deterministic.
var pgScenarios = []struct {
	name  string
	build func(t *testing.T) storage.SlottedPage
}{
	{"plain", func(t *testing.T) storage.SlottedPage {
		p, _ := pgNew(t)
		for i, n := range []int{300, 700, 1200, 50} {
			pgInsert(t, p, pgCell(n, i))
		}
		return p
	}},
	{"free slot", func(t *testing.T) storage.SlottedPage {
		p, _ := pgNew(t)
		for i := 0; i < 5; i++ {
			pgInsert(t, p, pgCell(400, i))
		}
		pgDelete(t, p, 2)
		return p
	}},
	{"fragmented", func(t *testing.T) storage.SlottedPage {
		p, _ := pgNew(t)
		n := pgFill100(t, p, 100)
		for i := 1; i < n; i += 3 {
			pgDelete(t, p, storage.SlotID(i))
		}
		return p
	}},
	{"tight", func(t *testing.T) storage.SlottedPage {
		p, _ := pgNew(t)
		pgFill100(t, p, 100)
		return p
	}},
}

func TestInsertSucceedsExactlyWhenCanInsert(t *testing.T) {
	for _, sc := range pgScenarios {
		t.Run(sc.name, func(t *testing.T) {
			largest := pgLargest(sc.build(t))
			if largest >= storage.MaxCellSize {
				t.Fatalf("partly filled page accepts %d bytes (MaxCellSize %d)", largest, storage.MaxCellSize)
			}
			for n := 1; n <= largest+1; n++ {
				p := sc.build(t)
				can := p.CanInsert(n)
				before := pgSnapshot(t, p)
				c := pgCell(n, 1000+n)
				s, err := p.Insert(c)
				if can != (err == nil) {
					t.Fatalf("n=%d: CanInsert = %t but Insert err = %v", n, can, err)
				}
				if err != nil {
					wantExecError(t, fmt.Sprintf("n=%d: failed Insert", n), err)
					pgWantSnapshot(t, fmt.Sprintf("n=%d: after failed Insert", n), p, before)
					continue
				}
				pgWantCell(t, fmt.Sprintf("n=%d: new cell", n), p, s, c)
				for i, w := range before {
					if w.live {
						pgWantCell(t, fmt.Sprintf("n=%d: old cell", n), p, storage.SlotID(i), w.b)
					}
				}
			}
		})
	}
}

// --- delete and slot reuse --------------------------------------------------

func TestDeletedSlot(t *testing.T) {
	p, _ := pgNew(t)
	var cells [][]byte
	for i := 0; i < 4; i++ {
		c := pgCell(60+i, i)
		cells = append(cells, c)
		pgInsert(t, p, c)
	}
	pgDelete(t, p, 1)

	_, err := p.Get(1)
	wantExecError(t, "Get(deleted)", err)
	wantExecError(t, "Update(deleted)", p.Update(1, pgCell(10, 9)))
	wantExecError(t, "second Delete", p.Delete(1))
	if got := p.SlotCount(); got != 4 {
		t.Errorf("SlotCount() = %d, want 4", got)
	}
	// The failed Update must not bring the slot back.
	_, err = p.Get(1)
	wantExecError(t, "Get(deleted) after failed Update", err)
	for _, i := range []int{0, 2, 3} {
		pgWantCell(t, "other slot", p, storage.SlotID(i), cells[i])
	}
}

func TestDeleteLastSlotKeepsSlotCount(t *testing.T) {
	p, _ := pgNew(t)
	pgInsert(t, p, pgCell(10, 0))
	pgInsert(t, p, pgCell(10, 1))
	pgDelete(t, p, 1)
	if got := p.SlotCount(); got != 2 {
		t.Errorf("SlotCount() = %d, want 2", got)
	}
	pgWantCell(t, "slot 0", p, 0, pgCell(10, 0))
}

func TestInsertReusesDeletedSlot(t *testing.T) {
	p, _ := pgNew(t)
	for i := 0; i < 3; i++ {
		pgInsert(t, p, pgCell(20, i))
	}
	pgDelete(t, p, 1)
	c := pgCell(33, 7)
	if s := pgInsert(t, p, c); s != 1 {
		t.Errorf("Insert after deleting slot 1 returned %d, want 1", s)
	}
	if got := p.SlotCount(); got != 3 {
		t.Errorf("SlotCount() = %d, want 3", got)
	}
	pgWantCell(t, "reused slot", p, 1, c)
	pgWantCell(t, "slot 0", p, 0, pgCell(20, 0))
	pgWantCell(t, "slot 2", p, 2, pgCell(20, 2))
}

func TestInsertReusesLowestFreeSlotFirst(t *testing.T) {
	for _, order := range [][]storage.SlotID{{1, 3}, {3, 1}} {
		t.Run(fmt.Sprintf("delete %v", order), func(t *testing.T) {
			p, _ := pgNew(t)
			for i := 0; i < 5; i++ {
				pgInsert(t, p, pgCell(20, i))
			}
			for _, s := range order {
				pgDelete(t, p, s)
			}
			for _, want := range []storage.SlotID{1, 3, 5} {
				if s := pgInsert(t, p, pgCell(25, int(want)+50)); s != want {
					t.Errorf("Insert returned slot %d, want %d", s, want)
				}
			}
			if got := p.SlotCount(); got != 6 {
				t.Errorf("SlotCount() = %d, want 6", got)
			}
			for i := 0; i < 6; i++ {
				want := pgCell(20, i)
				if i == 1 || i == 3 || i == 5 {
					want = pgCell(25, i+50)
				}
				pgWantCell(t, "final", p, storage.SlotID(i), want)
			}
		})
	}
}

func TestCompactionKeepsSlotIDs(t *testing.T) {
	p, _ := pgNew(t)
	n := pgFill100(t, p, 100)
	if n < 4 {
		t.Fatalf("only %d 100-byte cells fit", n)
	}
	for i := 1; i < n; i += 2 {
		pgDelete(t, p, storage.SlotID(i))
	}
	big := pgCell(150, 999)
	if !p.CanInsert(150) {
		t.Errorf("CanInsert(150) = false after freeing every other cell")
	}
	s, err := p.Insert(big)
	if err != nil {
		t.Fatalf("Insert(150) after freeing every other cell: %v", err)
	}
	if s != 1 {
		t.Errorf("Insert(150) returned slot %d, want 1 (lowest free)", s)
	}
	if got := p.SlotCount(); got != n {
		t.Errorf("SlotCount() = %d, want %d", got, n)
	}
	pgWantCell(t, "new cell", p, 1, big)
	for i := 0; i < n; i += 2 {
		pgWantCell(t, "live cell after compaction", p, storage.SlotID(i), pgCell(100, i))
	}
	for i := 3; i < n; i += 2 {
		_, err := p.Get(storage.SlotID(i))
		wantExecError(t, fmt.Sprintf("deleted slot %d after compaction", i), err)
	}
}

// --- update -----------------------------------------------------------------

func pgThree(t *testing.T) storage.SlottedPage {
	t.Helper()
	p, _ := pgNew(t)
	for i := 0; i < 3; i++ {
		pgInsert(t, p, pgCell(50, i))
	}
	return p
}

func TestUpdateSameSmallerLarger(t *testing.T) {
	for _, n := range []int{50, 20, 1, 600, 2000} {
		t.Run(fmt.Sprintf("to %d bytes", n), func(t *testing.T) {
			p := pgThree(t)
			c := pgCell(n, 77)
			if err := p.Update(1, c); err != nil {
				t.Fatalf("Update(1, %d bytes): %v", n, err)
			}
			if got := p.SlotCount(); got != 3 {
				t.Errorf("SlotCount() = %d, want 3", got)
			}
			pgWantCell(t, "updated", p, 1, c)
			pgWantCell(t, "slot 0", p, 0, pgCell(50, 0))
			pgWantCell(t, "slot 2", p, 2, pgCell(50, 2))
		})
	}
}

func TestUpdateTwiceKeepsLatest(t *testing.T) {
	p := pgThree(t)
	if err := p.Update(0, pgCell(300, 5)); err != nil {
		t.Fatalf("Update grow: %v", err)
	}
	if err := p.Update(0, pgCell(10, 6)); err != nil {
		t.Fatalf("Update shrink: %v", err)
	}
	pgWantCell(t, "slot 0", p, 0, pgCell(10, 6))
	pgWantCell(t, "slot 1", p, 1, pgCell(50, 1))
	pgWantCell(t, "slot 2", p, 2, pgCell(50, 2))
}

func TestUpdateGrowNeedingCompaction(t *testing.T) {
	p, _ := pgNew(t)
	n := pgFill100(t, p, 100)
	for i := 1; i < n; i += 2 {
		pgDelete(t, p, storage.SlotID(i))
	}
	c := pgCell(150, 555)
	if err := p.Update(0, c); err != nil {
		t.Fatalf("Update(0, 150 bytes) with fragmented free space: %v", err)
	}
	pgWantCell(t, "updated", p, 0, c)
	for i := 2; i < n; i += 2 {
		pgWantCell(t, "other live cell", p, storage.SlotID(i), pgCell(100, i))
	}
	if got := p.SlotCount(); got != n {
		t.Errorf("SlotCount() = %d, want %d", got, n)
	}
}

func TestUpdateTooLargeFailsAndKeepsOldBytes(t *testing.T) {
	p, _ := pgNew(t)
	a := pgCell(2000, 1)
	b := pgCell(2000, 2)
	pgInsert(t, p, a)
	pgInsert(t, p, b)
	// 2100 + 2000 bytes of cells cannot fit in a 4096-byte page.
	wantExecError(t, "Update(0, 2100 bytes)", p.Update(0, pgCell(2100, 3)))
	pgWantCell(t, "after failed Update, slot 0", p, 0, a)
	pgWantCell(t, "after failed Update, slot 1", p, 1, b)
	wantExecError(t, "Update(1, MaxCellSize+1)", p.Update(1, pgCell(storage.MaxCellSize+1, 4)))
	pgWantCell(t, "after failed Update, slot 0", p, 0, a)
	pgWantCell(t, "after failed Update, slot 1", p, 1, b)
	if got := p.SlotCount(); got != 2 {
		t.Errorf("SlotCount() = %d, want 2", got)
	}
}

func TestUpdateTooLargeOnFragmentedPageKeepsEverything(t *testing.T) {
	p, _ := pgNew(t)
	n := pgFill100(t, p, 100)
	for i := 1; i < n; i += 4 {
		pgDelete(t, p, storage.SlotID(i))
	}
	before := pgSnapshot(t, p)
	wantExecError(t, "Update(0, MaxCellSize)", p.Update(0, pgCell(storage.MaxCellSize, 8)))
	pgWantSnapshot(t, "after failed Update", p, before)
}

func TestUpdateShrinkFreesSpace(t *testing.T) {
	p, _ := pgNew(t)
	pgFill100(t, p, 150)
	l1 := pgLargest(p)
	if l1 < 1 || l1+40 > storage.MaxCellSize {
		t.Fatalf("setup: largest accepted = %d", l1)
	}
	if err := p.Update(0, pgCell(60, 0)); err != nil { // shrink by 40
		t.Fatalf("Update shrink by 40: %v", err)
	}
	if !p.CanInsert(l1 + 40) {
		t.Errorf("after shrinking by 40: CanInsert(%d) = false, want true (accepted %d before)", l1+40, l1)
	}
	l2 := pgLargest(p)
	if err := p.Update(3, pgCell(1, 3)); err != nil { // shrink by 99
		t.Fatalf("Update shrink by 99: %v", err)
	}
	if !p.CanInsert(l2 + 99) {
		t.Errorf("after shrinking by 99: CanInsert(%d) = false, want true (accepted %d before)", l2+99, l2)
	}
	pgWantCell(t, "slot 0", p, 0, pgCell(60, 0))
	pgWantCell(t, "slot 3", p, 3, pgCell(1, 3))
	pgWantCell(t, "slot 1", p, 1, pgCell(100, 1))
}

// --- out of range -----------------------------------------------------------

func TestSlotOutOfRange(t *testing.T) {
	p, _ := pgNew(t)
	for _, s := range []storage.SlotID{0, 1, 65535} {
		_, err := p.Get(s)
		wantExecError(t, fmt.Sprintf("empty: Get(%d)", s), err)
		wantExecError(t, fmt.Sprintf("empty: Update(%d)", s), p.Update(s, []byte{1}))
		wantExecError(t, fmt.Sprintf("empty: Delete(%d)", s), p.Delete(s))
	}
	if got := p.SlotCount(); got != 0 {
		t.Errorf("empty: SlotCount() = %d, want 0", got)
	}

	p = pgThree(t)
	for _, s := range []storage.SlotID{3, 4, 65535} {
		_, err := p.Get(s)
		wantExecError(t, fmt.Sprintf("Get(%d)", s), err)
		wantExecError(t, fmt.Sprintf("Update(%d)", s), p.Update(s, []byte{1}))
		wantExecError(t, fmt.Sprintf("Delete(%d)", s), p.Delete(s))
	}
	if got := p.SlotCount(); got != 3 {
		t.Errorf("SlotCount() = %d, want 3", got)
	}
	// The highest valid slot works.
	pgWantCell(t, "slot 2", p, 2, pgCell(50, 2))
	if s := pgInsert(t, p, pgCell(5, 9)); s != 3 {
		t.Errorf("next Insert returned %d, want 3", s)
	}
}

// --- all state lives in the bytes -------------------------------------------

func TestCopiedBufferLoadsSameState(t *testing.T) {
	p, buf := pgNew(t)
	for i := 0; i < 6; i++ {
		pgInsert(t, p, pgCell(80+10*i, i))
	}
	pgDelete(t, p, 1)
	pgDelete(t, p, 4)
	if err := p.Update(2, pgCell(400, 22)); err != nil {
		t.Fatalf("Update grow: %v", err)
	}
	if err := p.Update(0, pgCell(5, 20)); err != nil {
		t.Fatalf("Update shrink: %v", err)
	}
	if s := pgInsert(t, p, pgCell(33, 11)); s != 1 {
		t.Fatalf("reuse Insert returned %d, want 1", s)
	}

	want := pgSnapshot(t, p)
	cp := append([]byte(nil), buf...)
	q, err := storage.LoadSlottedPage(cp)
	if err != nil {
		t.Fatalf("LoadSlottedPage(copy): %v", err)
	}
	pgWantSnapshot(t, "loaded copy", q, want)
	if want[4].live {
		t.Fatalf("setup: slot 4 should be deleted")
	}
	wantExecError(t, "copy: Delete(deleted 4)", q.Delete(4))

	// Both pages must pick the same next slots: 4 (reused), then 6.
	for _, w := range []storage.SlotID{4, 6} {
		sp := pgInsert(t, p, pgCell(12, int(w)))
		sq := pgInsert(t, q, pgCell(12, int(w)))
		if sp != w || sq != w {
			t.Errorf("next Insert: original %d, copy %d, want %d", sp, sq, w)
		}
	}
	pgWantCell(t, "copy slot 2", q, 2, pgCell(400, 22))
	pgWantCell(t, "copy slot 0", q, 0, pgCell(5, 20))
}

func TestLoadedPageAgreesOnCapacity(t *testing.T) {
	p, buf := pgNew(t)
	n := pgFill100(t, p, 100)
	for i := 0; i < n; i += 3 {
		pgDelete(t, p, storage.SlotID(i))
	}
	q, err := storage.LoadSlottedPage(append([]byte(nil), buf...))
	if err != nil {
		t.Fatalf("LoadSlottedPage(copy): %v", err)
	}
	if lp, lq := pgLargest(p), pgLargest(q); lp != lq {
		t.Errorf("largest accepted: original %d, copy %d", lp, lq)
	}
}
