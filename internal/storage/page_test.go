package storage_test

import (
	"bytes"
	"fmt"
	"math"
	"testing"

	"lusql/internal/storage"
)

// Step 8: slotted page with stable slot ids (D-19, D-20, D-16, D-17, D-46).

// --- helpers ----------------------------------------------------------------

// pgFill returns a PageSize-long buffer (cap == len) filled with b, so stale
// or uninitialised bytes are non-zero.
func pgFill(b byte) []byte {
	buf := make([]byte, storage.PageSize)
	for i := range buf {
		buf[i] = b
	}
	return buf
}

// pgCell returns a cell of n bytes whose content depends on seed, so cells of
// equal length still differ. Every byte is non-zero.
func pgCell(n, seed int) []byte {
	c := make([]byte, n)
	for i := range c {
		c[i] = byte((seed*131+i*7)%251) + 1
	}
	return c
}

// pgNoPanic runs f and turns a panic into a test failure.
func pgNoPanic(t *testing.T, what string, f func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s panicked: %v", what, r)
		}
	}()
	f()
}

// pgModel is the expected state of a page: live cells by slot, and the slot
// count. Slots below count that are not in cells are deleted.
type pgModel struct {
	cells map[storage.SlotID][]byte
	count int
}

func newModel() *pgModel { return &pgModel{cells: map[storage.SlotID][]byte{}} }

func (m *pgModel) lowestFree() storage.SlotID {
	for i := 0; i < m.count; i++ {
		if _, ok := m.cells[storage.SlotID(i)]; !ok {
			return storage.SlotID(i)
		}
	}
	return storage.SlotID(m.count)
}

// newPage initialises a page over a buffer pre-filled with 0xA5.
func newPage(t *testing.T) (storage.SlottedPage, []byte, *pgModel) {
	t.Helper()
	buf := pgFill(0xA5)
	var p storage.SlottedPage
	var err error
	pgNoPanic(t, "InitSlottedPage", func() { p, err = storage.InitSlottedPage(buf) })
	if err != nil {
		t.Fatalf("InitSlottedPage(4096 bytes): %v", err)
	}
	return p, buf, newModel()
}

// mustInsert inserts cell, requires success and the lowest-free slot id, and
// records it in the model.
func mustInsert(t *testing.T, p storage.SlottedPage, m *pgModel, cell []byte) storage.SlotID {
	t.Helper()
	want := m.lowestFree()
	var s storage.SlotID
	var err error
	pgNoPanic(t, "Insert", func() { s, err = p.Insert(cell) })
	if err != nil {
		t.Fatalf("Insert(%d bytes): %v", len(cell), err)
	}
	if s != want {
		t.Fatalf("Insert(%d bytes) = slot %d, want %d", len(cell), s, want)
	}
	if int(s) == m.count {
		m.count++
	}
	m.cells[s] = append([]byte(nil), cell...)
	return s
}

func mustDelete(t *testing.T, p storage.SlottedPage, m *pgModel, s storage.SlotID) {
	t.Helper()
	var err error
	pgNoPanic(t, "Delete", func() { err = p.Delete(s) })
	if err != nil {
		t.Fatalf("Delete(%d): %v", s, err)
	}
	delete(m.cells, s)
}

func mustUpdate(t *testing.T, p storage.SlottedPage, m *pgModel, s storage.SlotID, cell []byte) {
	t.Helper()
	var err error
	pgNoPanic(t, "Update", func() { err = p.Update(s, cell) })
	if err != nil {
		t.Fatalf("Update(%d, %d bytes): %v", s, len(cell), err)
	}
	m.cells[s] = append([]byte(nil), cell...)
}

func canInsert(t *testing.T, p storage.SlottedPage, n int) bool {
	t.Helper()
	var ok bool
	pgNoPanic(t, fmt.Sprintf("CanInsert(%d)", n), func() { ok = p.CanInsert(n) })
	return ok
}

// largestAccepted returns the largest n in 1..MaxCellSize+1 with CanInsert(n)
// true, or 0 if there is none.
func largestAccepted(t *testing.T, p storage.SlottedPage) int {
	t.Helper()
	for n := storage.MaxCellSize + 1; n >= 1; n-- {
		if canInsert(t, p, n) {
			return n
		}
	}
	return 0
}

// checkPage verifies SlotCount, every live cell's bytes, and that every
// deleted slot reports an ExecError from Get.
func checkPage(t *testing.T, ctx string, p storage.SlottedPage, m *pgModel) {
	t.Helper()
	var n int
	pgNoPanic(t, ctx+": SlotCount", func() { n = p.SlotCount() })
	if n != m.count {
		t.Fatalf("%s: SlotCount() = %d, want %d", ctx, n, m.count)
	}
	for i := 0; i < m.count; i++ {
		s := storage.SlotID(i)
		var got []byte
		var err error
		pgNoPanic(t, ctx+": Get", func() { got, err = p.Get(s) })
		want, live := m.cells[s]
		if !live {
			wantExecError(t, fmt.Sprintf("%s: Get(deleted slot %d)", ctx, s), err)
			continue
		}
		if err != nil {
			t.Fatalf("%s: Get(%d): %v", ctx, s, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s: Get(%d) = %d bytes %x..., want %d bytes %x...", ctx, s,
				len(got), head(got), len(want), head(want))
		}
	}
}

func head(b []byte) []byte {
	if len(b) > 8 {
		return b[:8]
	}
	return b
}

// copyAndLoad copies buf into a fresh buffer and loads it.
func copyAndLoad(t *testing.T, buf []byte) (storage.SlottedPage, []byte) {
	t.Helper()
	cp := make([]byte, len(buf))
	copy(cp, buf)
	var p storage.SlottedPage
	var err error
	pgNoPanic(t, "LoadSlottedPage", func() { p, err = storage.LoadSlottedPage(cp) })
	if err != nil {
		t.Fatalf("LoadSlottedPage(copy): %v", err)
	}
	return p, cp
}

// fillWith inserts size-byte cells (seeded by slot) while CanInsert(while) is
// true.
func fillWith(t *testing.T, p storage.SlottedPage, m *pgModel, size, while int) {
	t.Helper()
	for i := 0; canInsert(t, p, while); i++ {
		if i > storage.PageSize {
			t.Fatalf("CanInsert(%d) still true after %d inserts", while, i)
		}
		mustInsert(t, p, m, pgCell(size, m.count+1000))
	}
}

// --- buffers: Init and Load -------------------------------------------------

func TestInitAndLoadRejectWrongBufferLength(t *testing.T) {
	big := pgFill(0x01)
	big = append(big, 0x01) // 4097 bytes
	cases := []struct {
		name string
		buf  []byte
	}{
		{"nil", nil},
		{"empty", []byte{}},
		{"4095 cap==len", make([]byte, 4095)},
		{"4095 spare cap", make([]byte, 4095, 4096)},
		{"4097", big},
		{"4097 cap==len", big[:4097:4097]},
	}
	for _, c := range cases {
		var err error
		pgNoPanic(t, "InitSlottedPage("+c.name+")", func() { _, err = storage.InitSlottedPage(c.buf) })
		wantExecError(t, "InitSlottedPage("+c.name+")", err)
		pgNoPanic(t, "LoadSlottedPage("+c.name+")", func() { _, err = storage.LoadSlottedPage(c.buf) })
		wantExecError(t, "LoadSlottedPage("+c.name+")", err)
	}
}

func TestLoadAllZeroPageFails(t *testing.T) {
	var err error
	pgNoPanic(t, "LoadSlottedPage(zeros)", func() { _, err = storage.LoadSlottedPage(make([]byte, storage.PageSize)) })
	wantExecError(t, "LoadSlottedPage(all-zero 4096)", err)
}

func TestLoadAfterInitIsEmpty(t *testing.T) {
	for _, fill := range []byte{0x00, 0x01, 0xFF} {
		buf := pgFill(fill)
		p, err := storage.InitSlottedPage(buf)
		if err != nil {
			t.Fatalf("fill %#x: InitSlottedPage: %v", fill, err)
		}
		if n := p.SlotCount(); n != 0 {
			t.Errorf("fill %#x: SlotCount after Init = %d, want 0", fill, n)
		}
		if !p.CanInsert(storage.MaxCellSize) {
			t.Errorf("fill %#x: CanInsert(MaxCellSize) after Init = false", fill)
		}
		q, err := storage.LoadSlottedPage(buf)
		if err != nil {
			t.Fatalf("fill %#x: LoadSlottedPage after Init: %v", fill, err)
		}
		if n := q.SlotCount(); n != 0 {
			t.Errorf("fill %#x: SlotCount after Load = %d, want 0", fill, n)
		}
		if !q.CanInsert(storage.MaxCellSize) {
			t.Errorf("fill %#x: CanInsert(MaxCellSize) after Load = false", fill)
		}
		var gerr error
		pgNoPanic(t, "Get(0) on empty page", func() { _, gerr = q.Get(0) })
		wantExecError(t, fmt.Sprintf("fill %#x: Get(0) on empty loaded page", fill), gerr)
	}
}

func TestInitResetsAPageThatHeldCells(t *testing.T) {
	p, buf, m := newPage(t)
	for i := 0; i < 5; i++ {
		mustInsert(t, p, m, pgCell(300, i))
	}
	mustDelete(t, p, m, 2)
	q, err := storage.InitSlottedPage(buf)
	if err != nil {
		t.Fatalf("re-Init: %v", err)
	}
	m = newModel()
	checkPage(t, "after re-Init", q, m)
	if !q.CanInsert(storage.MaxCellSize) {
		t.Fatalf("CanInsert(MaxCellSize) after re-Init = false")
	}
	mustInsert(t, q, m, pgCell(storage.MaxCellSize, 9))
	checkPage(t, "after re-Init and max insert", q, m)
}

// --- insert and get ---------------------------------------------------------

func TestInsertReturnsSequentialSlotsAndGetReturnsCells(t *testing.T) {
	p, _, m := newPage(t)
	sizes := []int{1, 2, 17, 255, 256, 1000, 3}
	for i, n := range sizes {
		s := mustInsert(t, p, m, pgCell(n, i))
		if int(s) != i {
			t.Fatalf("insert #%d: slot %d, want %d", i, s, i)
		}
		checkPage(t, fmt.Sprintf("after insert #%d", i), p, m)
	}
}

func TestInsertCopiesCell(t *testing.T) {
	p, _, m := newPage(t)
	c := pgCell(50, 1)
	mustInsert(t, p, m, c)
	for i := range c {
		c[i] = 0xEE
	}
	checkPage(t, "after changing inserted slice", p, m)
}

func TestGetReturnsCopy(t *testing.T) {
	p, _, m := newPage(t)
	mustInsert(t, p, m, pgCell(40, 1))
	mustInsert(t, p, m, pgCell(40, 2))
	mustInsert(t, p, m, pgCell(40, 3))
	for s := 0; s < 3; s++ {
		g, err := p.Get(storage.SlotID(s))
		if err != nil {
			t.Fatalf("Get(%d): %v", s, err)
		}
		for i := range g {
			g[i] = 0xEE
		}
		checkPage(t, fmt.Sprintf("after overwriting Get(%d) result", s), p, m)
		g, _ = p.Get(storage.SlotID(s))
		_ = append(g, bytes.Repeat([]byte{0xEE}, 64)...)
		checkPage(t, fmt.Sprintf("after appending to Get(%d) result", s), p, m)
	}
}

func TestPageWritesStayInsideBuffer(t *testing.T) {
	big := make([]byte, 2*storage.PageSize)
	for i := range big {
		big[i] = 0x5A
	}
	buf := big[:storage.PageSize]
	p, err := storage.InitSlottedPage(buf)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	m := newModel()
	fillWith(t, p, m, 100, 100)
	mustDelete(t, p, m, 1)
	mustUpdate(t, p, m, 2, pgCell(20, 77))
	mustInsert(t, p, m, pgCell(150, 78))
	checkPage(t, "after ops", p, m)
	for i := storage.PageSize; i < len(big); i++ {
		if big[i] != 0x5A {
			t.Fatalf("byte %d past the page buffer changed to %#x", i, big[i])
		}
	}
}

// --- MaxCellSize and the empty page -----------------------------------------

func TestMaxCellSizeRange(t *testing.T) {
	if storage.PageSize != 4096 {
		t.Fatalf("PageSize = %d, want 4096", storage.PageSize)
	}
	if !(storage.PageSize-128 <= storage.MaxCellSize) {
		t.Errorf("MaxCellSize = %d, want >= %d", storage.MaxCellSize, storage.PageSize-128)
	}
	if !(storage.MaxCellSize < storage.PageSize) {
		t.Errorf("MaxCellSize = %d, want < %d", storage.MaxCellSize, storage.PageSize)
	}
}

func TestEmptyPageMaxCellBoundary(t *testing.T) {
	p, _, m := newPage(t)
	if !canInsert(t, p, storage.MaxCellSize) {
		t.Errorf("empty page: CanInsert(MaxCellSize) = false, want true")
	}
	if !canInsert(t, p, storage.MaxCellSize-1) {
		t.Errorf("empty page: CanInsert(MaxCellSize-1) = false, want true")
	}
	if canInsert(t, p, storage.MaxCellSize+1) {
		t.Errorf("empty page: CanInsert(MaxCellSize+1) = true, want false")
	}
	var err error
	pgNoPanic(t, "Insert(MaxCellSize+1)", func() { _, err = p.Insert(pgCell(storage.MaxCellSize+1, 1)) })
	wantExecError(t, "empty page: Insert(MaxCellSize+1)", err)
	checkPage(t, "after rejected oversize insert", p, m)

	mustInsert(t, p, m, pgCell(storage.MaxCellSize, 2))
	checkPage(t, "after MaxCellSize insert", p, m)
	if canInsert(t, p, 1) {
		t.Errorf("full page: CanInsert(1) = true, want false")
	}
	pgNoPanic(t, "Insert(1)", func() { _, err = p.Insert([]byte{7}) })
	wantExecError(t, "full page: Insert(1 byte)", err)
	checkPage(t, "after rejected 1-byte insert", p, m)
}

func TestEmptyPageAcceptsMaxCellMinusOne(t *testing.T) {
	p, _, m := newPage(t)
	mustInsert(t, p, m, pgCell(storage.MaxCellSize-1, 3))
	checkPage(t, "after MaxCellSize-1 insert", p, m)
}

func TestCanInsertRejectsHugeSizes(t *testing.T) {
	p, _, _ := newPage(t)
	for _, n := range []int{storage.PageSize, storage.PageSize + 1, 1 << 20, math.MaxInt32, math.MaxInt} {
		if canInsert(t, p, n) {
			t.Errorf("empty page: CanInsert(%d) = true, want false", n)
		}
	}
}

// --- Insert agrees with CanInsert --------------------------------------------

// checkInsertMatchesCanInsert rebuilds the page with build for every n from 1
// to MaxCellSize+1 (a superset of 1..largest accepted+1) and checks that
// Insert of n bytes succeeds exactly when CanInsert(n) was true just before,
// and that a failed Insert changes nothing.
func checkInsertMatchesCanInsert(t *testing.T, name string, build func(t *testing.T) (storage.SlottedPage, *pgModel)) {
	t.Helper()
	accepted := 0
	for n := 1; n <= storage.MaxCellSize+1; n++ {
		p, m := build(t)
		ctx := fmt.Sprintf("%s: n=%d", name, n)
		ok := canInsert(t, p, n)
		cell := pgCell(n, n+5000)
		if ok {
			accepted++
			mustInsert(t, p, m, cell)
			checkPage(t, ctx+" after accepted insert", p, m)
			continue
		}
		var err error
		pgNoPanic(t, ctx+" Insert", func() { _, err = p.Insert(cell) })
		wantExecError(t, ctx+": Insert after CanInsert false", err)
		checkPage(t, ctx+" after rejected insert", p, m)
	}
	if accepted == 0 {
		t.Fatalf("%s: no size accepted; test setup is not partly filled", name)
	}
}

func TestInsertMatchesCanInsertPartlyFilled(t *testing.T) {
	base := func(t *testing.T) (storage.SlottedPage, *pgModel) {
		p, _, m := newPage(t)
		for i, n := range []int{10, 500, 37, 1000} {
			mustInsert(t, p, m, pgCell(n, i))
		}
		return p, m
	}
	checkInsertMatchesCanInsert(t, "new slots", base)

	checkInsertMatchesCanInsert(t, "middle slot deleted", func(t *testing.T) (storage.SlottedPage, *pgModel) {
		p, m := base(t)
		mustDelete(t, p, m, 1)
		return p, m
	})

	checkInsertMatchesCanInsert(t, "last slot deleted", func(t *testing.T) (storage.SlottedPage, *pgModel) {
		p, m := base(t)
		mustDelete(t, p, m, 3)
		return p, m
	})

	checkInsertMatchesCanInsert(t, "after shrink and grow", func(t *testing.T) (storage.SlottedPage, *pgModel) {
		p, m := base(t)
		mustUpdate(t, p, m, 1, pgCell(100, 50))
		mustUpdate(t, p, m, 0, pgCell(300, 51))
		return p, m
	})

	checkInsertMatchesCanInsert(t, "nearly full, fragmented", func(t *testing.T) (storage.SlottedPage, *pgModel) {
		p, _, m := newPage(t)
		fillWith(t, p, m, 100, 100)
		mustDelete(t, p, m, 3)
		mustDelete(t, p, m, 5)
		mustDelete(t, p, m, 6)
		return p, m
	})
}

// --- empty cells and bad sizes ------------------------------------------------

func TestEmptyCellRejected(t *testing.T) {
	p, _, m := newPage(t)
	mustInsert(t, p, m, pgCell(30, 1))
	for _, c := range [][]byte{nil, {}} {
		var err error
		pgNoPanic(t, "Insert(empty)", func() { _, err = p.Insert(c) })
		wantExecError(t, fmt.Sprintf("Insert(%#v)", c), err)
		checkPage(t, "after rejected empty insert", p, m)
		pgNoPanic(t, "Update(0, empty)", func() { err = p.Update(0, c) })
		wantExecError(t, fmt.Sprintf("Update(0, %#v)", c), err)
		checkPage(t, "after rejected empty update", p, m)
	}
	for _, n := range []int{0, -1, math.MinInt} {
		if canInsert(t, p, n) {
			t.Errorf("CanInsert(%d) = true, want false", n)
		}
	}
	e, _, _ := newPage(t)
	for _, n := range []int{0, -1} {
		if canInsert(t, e, n) {
			t.Errorf("empty page: CanInsert(%d) = true, want false", n)
		}
	}
}

// --- delete ------------------------------------------------------------------

func TestDeleteMakesSlotUnusable(t *testing.T) {
	p, _, m := newPage(t)
	for i := 0; i < 3; i++ {
		mustInsert(t, p, m, pgCell(60, i))
	}
	mustDelete(t, p, m, 1)
	checkPage(t, "after delete", p, m)

	var err error
	pgNoPanic(t, "Get(1)", func() { _, err = p.Get(1) })
	wantExecError(t, "Get(deleted)", err)
	pgNoPanic(t, "Update(1)", func() { err = p.Update(1, pgCell(10, 9)) })
	wantExecError(t, "Update(deleted)", err)
	checkPage(t, "after Update on deleted slot (must not revive it)", p, m)
	pgNoPanic(t, "Delete(1)", func() { err = p.Delete(1) })
	wantExecError(t, "second Delete", err)
	checkPage(t, "after second delete", p, m)
}

func TestDeleteLastSlotKeepsSlotCount(t *testing.T) {
	p, _, m := newPage(t)
	for i := 0; i < 3; i++ {
		mustInsert(t, p, m, pgCell(60, i))
	}
	mustDelete(t, p, m, 2)
	checkPage(t, "after deleting last slot", p, m)
	mustInsert(t, p, m, pgCell(70, 8)) // reuses slot 2
	checkPage(t, "after reusing last slot", p, m)
}

func TestDeleteEverySlotThenReuse(t *testing.T) {
	p, _, m := newPage(t)
	for i := 0; i < 4; i++ {
		mustInsert(t, p, m, pgCell(500, i))
	}
	for s := 3; s >= 0; s-- {
		mustDelete(t, p, m, storage.SlotID(s))
	}
	checkPage(t, "all deleted", p, m)
	for i := 0; i < 5; i++ {
		mustInsert(t, p, m, pgCell(400, 10+i)) // slots 0,1,2,3 then 4
	}
	checkPage(t, "after reuse", p, m)
}

// --- slot reuse order ---------------------------------------------------------

func TestInsertReusesDeletedSlot(t *testing.T) {
	p, _, m := newPage(t)
	for i := 0; i < 3; i++ {
		mustInsert(t, p, m, pgCell(25, i))
	}
	mustDelete(t, p, m, 1)
	s, err := p.Insert(pgCell(33, 9))
	if err != nil || s != 1 {
		t.Fatalf("Insert after deleting slot 1 = (%d, %v), want (1, nil)", s, err)
	}
	m.cells[1] = pgCell(33, 9)
	if n := p.SlotCount(); n != 3 {
		t.Fatalf("SlotCount = %d, want 3", n)
	}
	checkPage(t, "after reuse", p, m)
}

func TestReuseLowestFreeSlotFirst(t *testing.T) {
	for _, order := range [][]storage.SlotID{{1, 3}, {3, 1}} {
		p, _, m := newPage(t)
		for i := 0; i < 5; i++ {
			mustInsert(t, p, m, pgCell(25, i))
		}
		for _, s := range order {
			mustDelete(t, p, m, s)
		}
		ctx := fmt.Sprintf("deleted %v", order)
		for _, want := range []storage.SlotID{1, 3, 5} {
			s, err := p.Insert(pgCell(20, int(want)+40))
			if err != nil || s != want {
				t.Fatalf("%s: Insert = (%d, %v), want (%d, nil)", ctx, s, err, want)
			}
			if int(s) == m.count {
				m.count++
			}
			m.cells[s] = pgCell(20, int(want)+40)
		}
		if n := p.SlotCount(); n != 6 {
			t.Fatalf("%s: SlotCount = %d, want 6", ctx, n)
		}
		checkPage(t, ctx, p, m)
	}
}

// --- compaction ---------------------------------------------------------------

func TestCompactionKeepsSlotIDs(t *testing.T) {
	p, buf, m := newPage(t)
	fillWith(t, p, m, 100, 100)
	if m.count < 10 {
		t.Fatalf("only %d 100-byte cells fit", m.count)
	}
	for s := 1; s < m.count; s += 2 {
		mustDelete(t, p, m, storage.SlotID(s))
	}
	checkPage(t, "after deleting every other cell", p, m)
	if !canInsert(t, p, 150) {
		t.Fatalf("CanInsert(150) = false after freeing half the page")
	}
	s := mustInsert(t, p, m, pgCell(150, 4242))
	if s != 1 {
		t.Fatalf("150-byte insert went to slot %d, want 1", s)
	}
	checkPage(t, "after 150-byte insert", p, m)

	// Keep filling: each insert takes the lowest free slot and keeps every
	// live cell in place.
	for i := 0; canInsert(t, p, 150); i++ {
		mustInsert(t, p, m, pgCell(150, 5000+i))
		checkPage(t, fmt.Sprintf("after 150-byte insert #%d", i+2), p, m)
	}
	var err error
	pgNoPanic(t, "Insert(150) on full page", func() { _, err = p.Insert(pgCell(150, 1)) })
	wantExecError(t, "Insert(150) after CanInsert(150) false", err)
	checkPage(t, "final", p, m)
	q, _ := copyAndLoad(t, buf)
	checkPage(t, "loaded copy", q, m)
}

// --- update -------------------------------------------------------------------

func TestUpdateSameSmallerLarger(t *testing.T) {
	p, _, m := newPage(t)
	for i := 0; i < 4; i++ {
		mustInsert(t, p, m, pgCell(200, i))
	}
	mustUpdate(t, p, m, 1, pgCell(200, 11))
	checkPage(t, "same size", p, m)
	mustUpdate(t, p, m, 1, pgCell(50, 12))
	checkPage(t, "smaller", p, m)
	mustUpdate(t, p, m, 1, pgCell(900, 13))
	checkPage(t, "larger", p, m)
	mustUpdate(t, p, m, 3, pgCell(1, 14))
	checkPage(t, "last slot to 1 byte", p, m)
	mustUpdate(t, p, m, 0, pgCell(1500, 15))
	checkPage(t, "first slot larger", p, m)
}

func TestUpdateLargerNeedsCompaction(t *testing.T) {
	p, _, m := newPage(t)
	fillWith(t, p, m, 100, 100)
	for s := 1; s < m.count; s += 2 {
		mustDelete(t, p, m, storage.SlotID(s))
	}
	// No single hole holds 250 bytes, but the free space does.
	mustUpdate(t, p, m, 2, pgCell(250, 99))
	checkPage(t, "after growing slot 2 into fragmented space", p, m)
	mustUpdate(t, p, m, 0, pgCell(600, 98))
	checkPage(t, "after growing slot 0", p, m)
}

func TestUpdateTooLargeFailsAndKeepsOldBytes(t *testing.T) {
	p, _, m := newPage(t)
	fillWith(t, p, m, 100, 100)
	for s := 1; s < m.count; s += 2 {
		mustDelete(t, p, m, storage.SlotID(s))
	}
	var err error
	pgNoPanic(t, "Update too large", func() { err = p.Update(2, pgCell(storage.MaxCellSize, 1)) })
	wantExecError(t, "Update(2, MaxCellSize) on half-full page", err)
	checkPage(t, "after rejected update", p, m)
	pgNoPanic(t, "Update too large", func() { err = p.Update(2, pgCell(storage.MaxCellSize+1, 1)) })
	wantExecError(t, "Update(2, MaxCellSize+1)", err)
	checkPage(t, "after rejected update", p, m)
}

func TestUpdateOnlyCellUpToMaxCellSize(t *testing.T) {
	// With one cell on the page, L + free bytes == MaxCellSize.
	for _, l := range []int{1, 100, storage.MaxCellSize} {
		p, _, m := newPage(t)
		mustInsert(t, p, m, pgCell(l, 1))
		mustUpdate(t, p, m, 0, pgCell(storage.MaxCellSize, 2))
		checkPage(t, fmt.Sprintf("L=%d grown to MaxCellSize", l), p, m)

		p, _, m = newPage(t)
		mustInsert(t, p, m, pgCell(l, 1))
		var err error
		pgNoPanic(t, "Update(MaxCellSize+1)", func() { err = p.Update(0, pgCell(storage.MaxCellSize+1, 3)) })
		wantExecError(t, fmt.Sprintf("L=%d: Update to MaxCellSize+1", l), err)
		checkPage(t, fmt.Sprintf("L=%d after rejected update", l), p, m)
	}
}

func TestUpdateShrinkFreesExactlyK(t *testing.T) {
	for _, k := range []int{1, 2, 7, 90, 399} {
		p, _, m := newPage(t)
		for i, n := range []int{400, 800, 400, 1200} {
			mustInsert(t, p, m, pgCell(n, i))
		}
		before := largestAccepted(t, p)
		if before == 0 || before+k+1 > storage.MaxCellSize {
			t.Fatalf("setup: largest accepted %d unusable for k=%d", before, k)
		}
		mustUpdate(t, p, m, 2, pgCell(400-k, 60+k))
		if !canInsert(t, p, before+k) {
			t.Errorf("k=%d: CanInsert(%d) = false after shrink, want true (accepted %d before)", k, before+k, before)
		}
		if canInsert(t, p, before+k+1) {
			t.Errorf("k=%d: CanInsert(%d) = true after shrink, want false", k, before+k+1)
		}
		checkPage(t, fmt.Sprintf("k=%d after shrink", k), p, m)
		mustInsert(t, p, m, pgCell(before+k, 70))
		checkPage(t, fmt.Sprintf("k=%d after insert of %d", k, before+k), p, m)
	}
}

// packWithFree builds a page packed until CanInsert(1) is false whose free
// space is exactly j bytes: 100-byte cells while CanInsert(200), then one cell
// of (largest accepted - j) bytes. It reports false if that cell would be
// empty or the page still accepts 1 byte (j exceeds a slot entry's size).
func packWithFree(t *testing.T, j int) (storage.SlottedPage, *pgModel, bool) {
	t.Helper()
	p, _, m := newPage(t)
	fillWith(t, p, m, 100, 200)
	last := largestAccepted(t, p) - j
	if last < 1 {
		return p, m, false
	}
	mustInsert(t, p, m, pgCell(last, 777))
	if canInsert(t, p, 1) {
		return p, m, false
	}
	return p, m, true
}

func TestUpdateGrowCountsOldCellSpace(t *testing.T) {
	tested := 0
	for j := 0; j <= storage.PageSize; j++ {
		_, m0, ok := packWithFree(t, j)
		if !ok {
			break
		}
		lastSlot := storage.SlotID(m0.count - 1)
		for _, s := range []storage.SlotID{0, 1, lastSlot} {
			ctx := fmt.Sprintf("free=%d slot=%d", j, s)

			p, m, _ := packWithFree(t, j)
			l := len(m.cells[s])
			mustUpdate(t, p, m, s, pgCell(l+j, 900+j))
			checkPage(t, ctx+": grown to L+free", p, m)

			p, m, _ = packWithFree(t, j)
			var err error
			pgNoPanic(t, ctx+" Update", func() { err = p.Update(s, pgCell(l+j+1, 901+j)) })
			wantExecError(t, ctx+": grow to L+free+1", err)
			checkPage(t, ctx+": after rejected grow", p, m)
		}
		tested++
	}
	if tested < 2 {
		t.Fatalf("only %d free-space amounts reachable with CanInsert(1) false; want at least free=0 and free=1", tested)
	}
}

func TestInsertAfterShrinkOnPackedPage(t *testing.T) {
	for _, s := range []storage.SlotID{0, 3} {
		p, _, m := newPage(t)
		fillWith(t, p, m, 100, 100)
		fillWith(t, p, m, 1, 1)
		if canInsert(t, p, 1) {
			t.Fatalf("setup: CanInsert(1) still true")
		}
		mustUpdate(t, p, m, s, pgCell(10, 300)) // shrink 100 -> 10 by 90
		n := largestAccepted(t, p)
		if n < 1 {
			t.Fatalf("slot %d: nothing accepted after a 90-byte shrink", s)
		}
		mustInsert(t, p, m, pgCell(n, 301))
		checkPage(t, fmt.Sprintf("slot %d: after insert of %d", s, n), p, m)
		if canInsert(t, p, 1) {
			t.Errorf("slot %d: CanInsert(1) true after filling the freed space", s)
		}
	}
}

// --- out-of-range slots -------------------------------------------------------

func TestOutOfRangeSlots(t *testing.T) {
	check := func(ctx string, p storage.SlottedPage, m *pgModel) {
		t.Helper()
		for _, s := range []int{m.count, m.count + 1, 65535} {
			sid := storage.SlotID(s)
			var err error
			pgNoPanic(t, "Get", func() { _, err = p.Get(sid) })
			wantExecError(t, fmt.Sprintf("%s: Get(%d)", ctx, s), err)
			pgNoPanic(t, "Update", func() { err = p.Update(sid, []byte{1}) })
			wantExecError(t, fmt.Sprintf("%s: Update(%d)", ctx, s), err)
			pgNoPanic(t, "Delete", func() { err = p.Delete(sid) })
			wantExecError(t, fmt.Sprintf("%s: Delete(%d)", ctx, s), err)
			checkPage(t, fmt.Sprintf("%s after slot %d", ctx, s), p, m)
		}
	}
	p, _, m := newPage(t)
	check("empty page", p, m)
	for i := 0; i < 3; i++ {
		mustInsert(t, p, m, pgCell(10, i))
	}
	check("3 slots", p, m)
	mustDelete(t, p, m, 2)
	check("3 slots, last deleted", p, m)
	// The last in-range slot still works.
	mustUpdate(t, p, m, 1, pgCell(12, 9))
	mustDelete(t, p, m, 1)
	checkPage(t, "after in-range ops", p, m)
}

// --- all state lives in the bytes ---------------------------------------------

func TestLoadedCopyShowsSameState(t *testing.T) {
	p, buf, m := newPage(t)
	for i := 0; i < 6; i++ {
		mustInsert(t, p, m, pgCell(80+i, i))
	}
	mustDelete(t, p, m, 1)
	mustInsert(t, p, m, pgCell(33, 20)) // reuses slot 1
	mustUpdate(t, p, m, 2, pgCell(300, 21))
	mustUpdate(t, p, m, 0, pgCell(5, 22))
	mustDelete(t, p, m, 4)
	mustDelete(t, p, m, 3)

	q, _ := copyAndLoad(t, buf)
	checkPage(t, "loaded copy", q, m)
	if a, b := largestAccepted(t, p), largestAccepted(t, q); a != b {
		t.Errorf("largest accepted: original %d, copy %d", a, b)
	}
	// Both show the same next reused slot (lowest free: 3), independently.
	mo := *m
	mo.cells = map[storage.SlotID][]byte{}
	for k, v := range m.cells {
		mo.cells[k] = v
	}
	if s := mustInsert(t, q, m, pgCell(44, 30)); s != 3 {
		t.Fatalf("copy: next insert slot %d, want 3", s)
	}
	if s := mustInsert(t, q, m, pgCell(45, 31)); s != 4 {
		t.Fatalf("copy: second insert slot %d, want 4", s)
	}
	if s := mustInsert(t, p, &mo, pgCell(46, 32)); s != 3 {
		t.Fatalf("original: next insert slot %d, want 3", s)
	}
	checkPage(t, "copy after inserts", q, m)
	checkPage(t, "original after insert", p, &mo)
}

func TestLoadedCopyOfManyTinyCells(t *testing.T) {
	p, buf, m := newPage(t)
	fillWith(t, p, m, 1, 1)
	if m.count < 200 {
		t.Fatalf("only %d 1-byte cells fit", m.count)
	}
	checkPage(t, "packed with 1-byte cells", p, m)
	for s := 0; s < m.count; s += 3 {
		mustDelete(t, p, m, storage.SlotID(s))
	}
	q, _ := copyAndLoad(t, buf)
	checkPage(t, "loaded copy", q, m)
	mustInsert(t, q, m, []byte{9}) // slot 0
	checkPage(t, "copy after reuse", q, m)
}

func TestTwoHandlesOnOneBufferShareState(t *testing.T) {
	p, buf, m := newPage(t)
	q, err := storage.LoadSlottedPage(buf)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	mustInsert(t, p, m, pgCell(10, 1))
	mustInsert(t, q, m, pgCell(20, 2))
	mustDelete(t, p, m, 0)
	checkPage(t, "via p", p, m)
	checkPage(t, "via q", q, m)
	mustInsert(t, q, m, pgCell(30, 3)) // reuses 0
	checkPage(t, "via p after q reused slot", p, m)
}

// --- zero bytes next to the directory -----------------------------------------

// TestZeroBytesBesideDirectoryAreNotDeletedSlots covers the sequential-slot and
// Insert/CanInsert lines when the bytes just past the slot directory are zero:
// a page initialised over a zeroed buffer, and cells whose bytes are all zero
// packed until the cell area meets the directory. Only slots below SlotCount()
// exist, so neither may be taken for a deleted slot to reuse.
func TestZeroBytesBesideDirectoryAreNotDeletedSlots(t *testing.T) {
	t.Run("zeroed buffer", func(t *testing.T) {
		buf := make([]byte, storage.PageSize)
		p, err := storage.InitSlottedPage(buf)
		if err != nil {
			t.Fatalf("InitSlottedPage(zeros): %v", err)
		}
		m := newModel()
		for i := 0; i < 6; i++ {
			s := mustInsert(t, p, m, pgCell(40+i, i))
			if int(s) != i {
				t.Fatalf("insert #%d: slot %d, want %d", i, s, i)
			}
			checkPage(t, fmt.Sprintf("zeroed buffer, after insert #%d", i), p, m)
		}
		q, _ := copyAndLoad(t, buf)
		checkPage(t, "zeroed buffer, loaded copy", q, m)
	})
	t.Run("all-zero cells packed", func(t *testing.T) {
		p, _, m := newPage(t)
		zero := func(n int) []byte { return make([]byte, n) }
		for i := 0; canInsert(t, p, 64); i++ {
			if i > storage.PageSize {
				t.Fatalf("CanInsert(64) still true after %d inserts", i)
			}
			mustInsert(t, p, m, zero(64))
		}
		// Fill the rest exactly: insert the largest accepted size until none.
		for i := 0; ; i++ {
			n := largestAccepted(t, p)
			if n == 0 {
				break
			}
			if i > storage.PageSize {
				t.Fatalf("still accepting cells after %d inserts", i)
			}
			mustInsert(t, p, m, zero(n))
			checkPage(t, fmt.Sprintf("after zero cell of %d bytes", n), p, m)
		}
		checkPage(t, "packed with zero cells", p, m)
		if canInsert(t, p, 1) {
			t.Fatalf("CanInsert(1) true on a page that accepts no size")
		}
		var err error
		pgNoPanic(t, "Insert(1) on packed page", func() { _, err = p.Insert([]byte{0}) })
		wantExecError(t, "Insert(1 byte) on packed page", err)
		checkPage(t, "after failed insert", p, m)
	})
}
