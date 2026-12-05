package storage_test

import (
	"bytes"
	"errors"
	"math/rand"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/storage"
)

// Step 8: slotted page with stable slot ids (D-19, D-20, D-16, D-17, D-46).

// ---- helpers ----

// cell returns n deterministic pseudo-random bytes derived from seed, so that
// cells with different seeds differ in (almost) every byte and any overlap or
// misplaced copy shows up as a byte mismatch.
func cell(seed, n int) []byte {
	b := make([]byte, n)
	x := uint32(seed)*2654435761 + 12345
	for i := range b {
		x = x*1103515245 + 12345
		b[i] = byte(x >> 16)
	}
	return b
}

func isExec(err error) bool {
	var e *dberr.ExecError
	return errors.As(err, &e)
}

func newPage(t *testing.T) (storage.SlottedPage, []byte) {
	t.Helper()
	buf := make([]byte, storage.PageSize)
	p, err := storage.InitSlottedPage(buf)
	if err != nil {
		t.Fatalf("InitSlottedPage: %v", err)
	}
	return p, buf
}

func mustInsert(t *testing.T, p storage.SlottedPage, c []byte) storage.SlotID {
	t.Helper()
	s, err := p.Insert(c)
	if err != nil {
		t.Fatalf("Insert(%d bytes): %v", len(c), err)
	}
	return s
}

func mustDelete(t *testing.T, p storage.SlottedPage, s storage.SlotID) {
	t.Helper()
	if err := p.Delete(s); err != nil {
		t.Fatalf("Delete(%d): %v", s, err)
	}
}

func checkGet(t *testing.T, p storage.SlottedPage, s storage.SlotID, want []byte) {
	t.Helper()
	got, err := p.Get(s)
	if err != nil {
		t.Fatalf("Get(%d): %v", s, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("Get(%d): got %d bytes, want %d bytes; contents differ", s, len(got), len(want))
	}
}

func checkDeleted(t *testing.T, p storage.SlottedPage, s storage.SlotID) {
	t.Helper()
	if _, err := p.Get(s); !isExec(err) {
		t.Fatalf("Get(deleted %d): want *dberr.ExecError, got %v", s, err)
	}
}

// model is the expected content of a page: one entry per slot, nil = deleted.
type model [][]byte

// checkModel asserts the page matches m exactly.
func checkModel(t *testing.T, p storage.SlottedPage, m model) {
	t.Helper()
	if got := p.SlotCount(); got != len(m) {
		t.Fatalf("SlotCount() = %d, want %d", got, len(m))
	}
	for i, want := range m {
		s := storage.SlotID(i)
		got, err := p.Get(s)
		if want == nil {
			if !isExec(err) {
				t.Fatalf("Get(%d) on deleted slot: want *dberr.ExecError, got %v (%d bytes)", i, err, len(got))
			}
			continue
		}
		if err != nil {
			t.Fatalf("Get(%d): %v", i, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("Get(%d): got %d bytes, want %d bytes; contents differ", i, len(got), len(want))
		}
	}
}

// expectedNext is the slot the next successful Insert must return:
// the lowest deleted slot, else SlotCount.
func (m model) expectedNext() storage.SlotID {
	for i, c := range m {
		if c == nil {
			return storage.SlotID(i)
		}
	}
	return storage.SlotID(len(m))
}

// largestAccepted is the largest n in 1..MaxCellSize with CanInsert(n), or 0.
func largestAccepted(p storage.SlottedPage) int {
	for n := storage.MaxCellSize; n >= 1; n-- {
		if p.CanInsert(n) {
			return n
		}
	}
	return 0
}

// ---- constants ----

func TestPageSizeConstant(t *testing.T) {
	if storage.PageSize != 4096 {
		t.Fatalf("PageSize = %d, want 4096", storage.PageSize)
	}
}

func TestMaxCellSizeBounds(t *testing.T) {
	if !(storage.PageSize-128 <= storage.MaxCellSize && storage.MaxCellSize < storage.PageSize) {
		t.Fatalf("MaxCellSize = %d, want PageSize-128 <= MaxCellSize < PageSize", storage.MaxCellSize)
	}
}

// ---- Init / Load ----

func TestInitAndLoadRejectWrongLength(t *testing.T) {
	for _, n := range []int{0, 1, 4095, 4097, 8192} {
		buf := make([]byte, n)
		if _, err := storage.InitSlottedPage(buf); !isExec(err) {
			t.Errorf("InitSlottedPage(len %d): want *dberr.ExecError, got %v", n, err)
		}
		buf = make([]byte, n)
		if _, err := storage.LoadSlottedPage(buf); !isExec(err) {
			t.Errorf("LoadSlottedPage(len %d): want *dberr.ExecError, got %v", n, err)
		}
	}
	if _, err := storage.InitSlottedPage(nil); !isExec(err) {
		t.Errorf("InitSlottedPage(nil): want *dberr.ExecError, got %v", err)
	}
	if _, err := storage.LoadSlottedPage(nil); !isExec(err) {
		t.Errorf("LoadSlottedPage(nil): want *dberr.ExecError, got %v", err)
	}
}

func TestLoadRejectsAllZeroPage(t *testing.T) {
	buf := make([]byte, storage.PageSize)
	if _, err := storage.LoadSlottedPage(buf); !isExec(err) {
		t.Fatalf("LoadSlottedPage(all zero): want *dberr.ExecError, got %v", err)
	}
}

func TestInitThenLoadIsEmpty(t *testing.T) {
	p, buf := newPage(t)
	if got := p.SlotCount(); got != 0 {
		t.Fatalf("SlotCount() after Init = %d, want 0", got)
	}
	q, err := storage.LoadSlottedPage(buf)
	if err != nil {
		t.Fatalf("LoadSlottedPage(initialised): %v", err)
	}
	if got := q.SlotCount(); got != 0 {
		t.Fatalf("SlotCount() after Load = %d, want 0", got)
	}
	if !q.CanInsert(storage.MaxCellSize) {
		t.Fatalf("loaded empty page: CanInsert(MaxCellSize) = false")
	}
}

// Initialising a buffer that held other bytes yields an empty page.
func TestInitOverDirtyBufferIsEmpty(t *testing.T) {
	buf := bytes.Repeat([]byte{0xFF}, storage.PageSize)
	p, err := storage.InitSlottedPage(buf)
	if err != nil {
		t.Fatalf("InitSlottedPage(0xFF buffer): %v", err)
	}
	if got := p.SlotCount(); got != 0 {
		t.Fatalf("SlotCount() = %d, want 0", got)
	}
	q, err := storage.LoadSlottedPage(buf)
	if err != nil {
		t.Fatalf("LoadSlottedPage: %v", err)
	}
	if got := q.SlotCount(); got != 0 {
		t.Fatalf("loaded SlotCount() = %d, want 0", got)
	}
	if !q.CanInsert(storage.MaxCellSize) {
		t.Fatalf("CanInsert(MaxCellSize) = false on re-initialised page")
	}
}

// ---- Insert / Get ----

func TestInsertReturnsSequentialSlots(t *testing.T) {
	p, _ := newPage(t)
	var m model
	sizes := []int{1, 7, 100, 2, 333, 64, 1, 250, 9, 40}
	for i, n := range sizes {
		c := cell(i, n)
		s := mustInsert(t, p, c)
		if s != storage.SlotID(i) {
			t.Fatalf("insert #%d returned slot %d, want %d", i, s, i)
		}
		m = append(m, c)
		checkModel(t, p, m)
	}
}

func TestInsertCopiesCallerSlice(t *testing.T) {
	p, _ := newPage(t)
	c := cell(1, 50)
	orig := append([]byte(nil), c...)
	s := mustInsert(t, p, c)
	for i := range c {
		c[i] ^= 0xFF
	}
	checkGet(t, p, s, orig)
}

func TestGetReturnsCopy(t *testing.T) {
	p, _ := newPage(t)
	c0 := cell(1, 50)
	c1 := cell(2, 30)
	s0 := mustInsert(t, p, c0)
	s1 := mustInsert(t, p, c1)
	g, err := p.Get(s0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	for i := range g {
		g[i] ^= 0xFF
	}
	g = append(g, 1, 2, 3) // growing must not spill into the page either
	_ = g
	checkGet(t, p, s0, c0)
	checkGet(t, p, s1, c1)
}

// ---- MaxCellSize / CanInsert boundaries ----

func TestEmptyPageMaxCellBoundary(t *testing.T) {
	p, _ := newPage(t)
	if !p.CanInsert(storage.MaxCellSize) {
		t.Fatalf("empty page: CanInsert(MaxCellSize) = false")
	}
	if p.CanInsert(storage.MaxCellSize + 1) {
		t.Fatalf("empty page: CanInsert(MaxCellSize+1) = true")
	}
	if _, err := p.Insert(cell(1, storage.MaxCellSize+1)); !isExec(err) {
		t.Fatalf("Insert(MaxCellSize+1): want *dberr.ExecError, got %v", err)
	}
	if got := p.SlotCount(); got != 0 {
		t.Fatalf("SlotCount after failed Insert = %d, want 0", got)
	}
	// The failed insert left the page fully usable.
	c := cell(2, storage.MaxCellSize)
	s := mustInsert(t, p, c)
	if s != 0 {
		t.Fatalf("Insert(MaxCellSize) returned slot %d, want 0", s)
	}
	checkGet(t, p, s, c)
}

func TestFullPageAfterMaxCell(t *testing.T) {
	p, _ := newPage(t)
	c := cell(3, storage.MaxCellSize)
	mustInsert(t, p, c)
	if p.CanInsert(1) {
		t.Fatalf("after MaxCellSize cell: CanInsert(1) = true")
	}
	if _, err := p.Insert([]byte{42}); !isExec(err) {
		t.Fatalf("Insert(1 byte) on full page: want *dberr.ExecError, got %v", err)
	}
	checkModel(t, p, model{c})
}

func TestEmptyCellRejected(t *testing.T) {
	p, _ := newPage(t)
	if p.CanInsert(0) {
		t.Errorf("CanInsert(0) = true")
	}
	if p.CanInsert(-1) {
		t.Errorf("CanInsert(-1) = true")
	}
	if _, err := p.Insert([]byte{}); !isExec(err) {
		t.Errorf("Insert(empty): want *dberr.ExecError, got %v", err)
	}
	if _, err := p.Insert(nil); !isExec(err) {
		t.Errorf("Insert(nil): want *dberr.ExecError, got %v", err)
	}
	if got := p.SlotCount(); got != 0 {
		t.Fatalf("SlotCount after rejected empty inserts = %d, want 0", got)
	}
	c := cell(4, 20)
	s := mustInsert(t, p, c)
	if err := p.Update(s, []byte{}); !isExec(err) {
		t.Errorf("Update(empty): want *dberr.ExecError, got %v", err)
	}
	if err := p.Update(s, nil); !isExec(err) {
		t.Errorf("Update(nil): want *dberr.ExecError, got %v", err)
	}
	checkModel(t, p, model{c})
	// Still false on a non-empty page.
	if p.CanInsert(0) || p.CanInsert(-1) {
		t.Errorf("CanInsert(0 or -1) = true on non-empty page")
	}
}

// For several partly-filled states, Insert of n bytes succeeds exactly when
// CanInsert(n) was true just before, for n = 1 .. largest+1. Each n starts
// from a freshly rebuilt page so they are independent.
func TestInsertAgreesWithCanInsert(t *testing.T) {
	ins := func(n int) op { return op{insert: n} }
	del := func(s int) op { return op{del: s} }
	states := map[string][]op{
		"few cells":       {ins(300), ins(17), ins(1000), ins(5), ins(250)},
		"with hole":       {ins(300), ins(17), ins(1000), ins(5), ins(250), del(2)},
		"many small":      manySmall(),
		"nearly full":     {ins(1500), ins(1500), ins(500), ins(200)},
		"holes and reuse": {ins(400), ins(400), ins(400), ins(400), del(0), del(2), ins(100)},
	}
	for name, ops := range states {
		t.Run(name, func(t *testing.T) {
			build := func() (storage.SlottedPage, model) {
				p, _ := newPage(t)
				var m model
				for i, o := range ops {
					if o.insert > 0 {
						c := cell(1000+i, o.insert)
						s := mustInsert(t, p, c)
						if int(s) == len(m) {
							m = append(m, c)
						} else {
							m[s] = c
						}
					} else {
						mustDelete(t, p, storage.SlotID(o.del))
						m[o.del] = nil
					}
				}
				return p, m
			}
			p0, _ := build()
			largest := largestAccepted(p0)
			if largest < 1 || largest >= storage.MaxCellSize {
				t.Fatalf("test setup: largest accepted = %d, want partly filled page", largest)
			}
			for n := 1; n <= largest+1; n++ {
				p, m := build()
				can := p.CanInsert(n)
				c := cell(n, n)
				s, err := p.Insert(c)
				if can != (err == nil) {
					t.Fatalf("n=%d: CanInsert=%v but Insert err=%v", n, can, err)
				}
				if err != nil {
					if !isExec(err) {
						t.Fatalf("n=%d: Insert error is not *dberr.ExecError: %v", n, err)
					}
					checkModel(t, p, m)
					continue
				}
				if want := m.expectedNext(); s != want {
					t.Fatalf("n=%d: Insert returned slot %d, want %d", n, s, want)
				}
				if int(s) == len(m) {
					m = append(m, c)
				} else {
					m[s] = c
				}
				checkModel(t, p, m)
			}
		})
	}
}

// op is one setup step: insert>0 inserts a cell of that size, otherwise
// the slot del is deleted.
type op struct {
	insert int
	del    int
}

func manySmall() []op {
	var ops []op
	for i := 0; i < 120; i++ {
		ops = append(ops, op{insert: 1 + i%23})
	}
	return ops
}

// ---- Delete ----

func TestDeleteTombstonesSlot(t *testing.T) {
	p, _ := newPage(t)
	var m model
	for i := 0; i < 5; i++ {
		c := cell(i, 30+i*11)
		mustInsert(t, p, c)
		m = append(m, c)
	}
	mustDelete(t, p, 2)
	m[2] = nil
	checkModel(t, p, m)
	if err := p.Update(2, cell(9, 10)); !isExec(err) {
		t.Fatalf("Update(deleted): want *dberr.ExecError, got %v", err)
	}
	if err := p.Delete(2); !isExec(err) {
		t.Fatalf("second Delete: want *dberr.ExecError, got %v", err)
	}
	checkModel(t, p, m)

	// Deleting the last slot does not shrink SlotCount either.
	mustDelete(t, p, 4)
	m[4] = nil
	checkModel(t, p, m)
	if err := p.Delete(4); !isExec(err) {
		t.Fatalf("second Delete(4): want *dberr.ExecError, got %v", err)
	}
	// And the first.
	mustDelete(t, p, 0)
	m[0] = nil
	checkModel(t, p, m)
}

func TestDeleteAllSlotsKeepsCount(t *testing.T) {
	p, _ := newPage(t)
	for i := 0; i < 3; i++ {
		mustInsert(t, p, cell(i, 10))
	}
	for i := 0; i < 3; i++ {
		mustDelete(t, p, storage.SlotID(i))
	}
	checkModel(t, p, model{nil, nil, nil})
	if s := mustInsert(t, p, cell(7, 10)); s != 0 {
		t.Fatalf("Insert after deleting all returned %d, want 0", s)
	}
}

// ---- slot reuse ----

func TestReuseDeletedSlot(t *testing.T) {
	p, _ := newPage(t)
	var m model
	for i := 0; i < 3; i++ {
		c := cell(i, 40)
		mustInsert(t, p, c)
		m = append(m, c)
	}
	mustDelete(t, p, 1)
	c := cell(10, 77)
	s := mustInsert(t, p, c)
	if s != 1 {
		t.Fatalf("Insert after deleting slot 1 returned %d, want 1", s)
	}
	m[1] = c
	checkModel(t, p, m)
}

func TestReuseLowestFreeFirst(t *testing.T) {
	p, _ := newPage(t)
	for i := 0; i < 5; i++ {
		mustInsert(t, p, cell(i, 25))
	}
	// Delete in the opposite order to the expected reuse order.
	mustDelete(t, p, 3)
	mustDelete(t, p, 1)
	want := []storage.SlotID{1, 3, 5}
	for i, w := range want {
		s := mustInsert(t, p, cell(20+i, 25))
		if s != w {
			t.Fatalf("insert #%d after deleting 1 and 3: got slot %d, want %d", i, s, w)
		}
	}
	if got := p.SlotCount(); got != 6 {
		t.Fatalf("SlotCount = %d, want 6", got)
	}
}

func TestReuseLowestFreeFirstDeleteAscending(t *testing.T) {
	p, _ := newPage(t)
	for i := 0; i < 5; i++ {
		mustInsert(t, p, cell(i, 25))
	}
	mustDelete(t, p, 1)
	mustDelete(t, p, 3)
	want := []storage.SlotID{1, 3, 5}
	for i, w := range want {
		s := mustInsert(t, p, cell(20+i, 25))
		if s != w {
			t.Fatalf("insert #%d after deleting 1 and 3: got slot %d, want %d", i, s, w)
		}
	}
}

// ---- compaction ----

func TestCompactionKeepsSlotIDs(t *testing.T) {
	for _, parity := range []int{0, 1} {
		name := map[int]string{0: "delete even slots", 1: "delete odd slots"}[parity]
		t.Run(name, func(t *testing.T) {
			p, _ := newPage(t)
			var m model
			for p.CanInsert(100) {
				c := cell(len(m), 100)
				s := mustInsert(t, p, c)
				if int(s) != len(m) {
					t.Fatalf("fill: got slot %d, want %d", s, len(m))
				}
				m = append(m, c)
			}
			if len(m) < 10 {
				t.Fatalf("only %d 100-byte cells fit", len(m))
			}
			for i := parity; i < len(m); i += 2 {
				mustDelete(t, p, storage.SlotID(i))
				m[i] = nil
			}
			checkModel(t, p, m)
			if !p.CanInsert(150) {
				t.Fatalf("CanInsert(150) = false after freeing half the page")
			}
			// Keep inserting 150-byte cells: each needs compaction, each takes
			// the lowest free slot, and no live cell moves id or changes bytes.
			inserted := 0
			for p.CanInsert(150) {
				c := cell(5000+inserted, 150)
				want := m.expectedNext()
				s, err := p.Insert(c)
				if err != nil {
					t.Fatalf("Insert(150) #%d: %v", inserted, err)
				}
				if s != want {
					t.Fatalf("Insert(150) #%d: got slot %d, want %d", inserted, s, want)
				}
				if int(s) == len(m) {
					m = append(m, c)
				} else {
					m[s] = c
				}
				checkModel(t, p, m)
				inserted++
			}
			if inserted < 2 {
				t.Fatalf("only %d 150-byte cells fit after freeing half the page", inserted)
			}
		})
	}
}

// ---- Update ----

func threeCells(t *testing.T) (storage.SlottedPage, model) {
	t.Helper()
	p, _ := newPage(t)
	m := model{cell(1, 100), cell(2, 100), cell(3, 100)}
	for _, c := range m {
		mustInsert(t, p, c)
	}
	return p, m
}

func TestUpdateSameSize(t *testing.T) {
	p, m := threeCells(t)
	c := cell(50, 100)
	if err := p.Update(1, c); err != nil {
		t.Fatalf("Update same size: %v", err)
	}
	m[1] = c
	checkModel(t, p, m)
}

func TestUpdateSmaller(t *testing.T) {
	p, m := threeCells(t)
	for i, n := range []int{99, 40, 1} {
		c := cell(60+i, n)
		if err := p.Update(1, c); err != nil {
			t.Fatalf("Update to %d bytes: %v", n, err)
		}
		m[1] = c
		checkModel(t, p, m)
	}
}

func TestUpdateLargerFits(t *testing.T) {
	p, m := threeCells(t)
	for i, n := range []int{101, 500, 1200} {
		c := cell(70+i, n)
		if err := p.Update(1, c); err != nil {
			t.Fatalf("Update to %d bytes: %v", n, err)
		}
		m[1] = c
		checkModel(t, p, m)
	}
	// The last slot and the first slot can grow too.
	c := cell(80, 300)
	if err := p.Update(2, c); err != nil {
		t.Fatalf("Update slot 2: %v", err)
	}
	m[2] = c
	c = cell(81, 300)
	if err := p.Update(0, c); err != nil {
		t.Fatalf("Update slot 0: %v", err)
	}
	m[0] = c
	checkModel(t, p, m)
}

// A lone cell can grow to MaxCellSize: the page then holds exactly what an
// empty page accepts.
func TestUpdateLoneCellToMax(t *testing.T) {
	p, _ := newPage(t)
	mustInsert(t, p, cell(1, 10))
	c := cell(2, storage.MaxCellSize)
	if err := p.Update(0, c); err != nil {
		t.Fatalf("Update lone cell to MaxCellSize: %v", err)
	}
	checkModel(t, p, model{c})
	if err := p.Update(0, cell(3, storage.MaxCellSize+1)); !isExec(err) {
		t.Fatalf("Update to MaxCellSize+1: want *dberr.ExecError, got %v", err)
	}
	checkModel(t, p, model{c})
}

// Growing a cell when the free space is fragmented into holes requires
// compaction; the slot ids of every cell stay the same.
func TestUpdateLargerNeedsCompaction(t *testing.T) {
	p, _ := newPage(t)
	var m model
	for p.CanInsert(100) {
		c := cell(len(m), 100)
		mustInsert(t, p, c)
		m = append(m, c)
	}
	for i := 0; i < len(m); i += 2 {
		mustDelete(t, p, storage.SlotID(i))
		m[i] = nil
	}
	c := cell(900, 600)
	if !p.CanInsert(600) {
		t.Fatalf("setup: CanInsert(600) = false after freeing half the page")
	}
	if err := p.Update(1, c); err != nil {
		t.Fatalf("Update slot 1 to 600 bytes: %v", err)
	}
	m[1] = c
	checkModel(t, p, m)
}

func TestUpdateTooLargeKeepsOldBytes(t *testing.T) {
	p, m := threeCells(t)
	// Other live cells occupy space, so a MaxCellSize cell cannot fit.
	if err := p.Update(1, cell(90, storage.MaxCellSize)); !isExec(err) {
		t.Fatalf("Update to MaxCellSize with other cells live: want *dberr.ExecError, got %v", err)
	}
	checkModel(t, p, m)
	if err := p.Update(1, cell(91, storage.MaxCellSize+1)); !isExec(err) {
		t.Fatalf("Update to MaxCellSize+1: want *dberr.ExecError, got %v", err)
	}
	checkModel(t, p, m)
	// The page is still usable.
	c := cell(92, 50)
	if err := p.Update(1, c); err != nil {
		t.Fatalf("Update after failed update: %v", err)
	}
	m[1] = c
	checkModel(t, p, m)
}

// After filling a page, growing one cell past the total free space fails and
// leaves every cell intact.
func TestUpdateTooLargeOnFullPage(t *testing.T) {
	p, _ := newPage(t)
	var m model
	for p.CanInsert(100) {
		c := cell(len(m), 100)
		mustInsert(t, p, c)
		m = append(m, c)
	}
	free := largestAccepted(p) // < 100
	// Old cell (100) + all free space is less than 100 + free + 100.
	n := 100 + free + 100
	if err := p.Update(3, cell(77, n)); !isExec(err) {
		t.Fatalf("Update to %d bytes on full page: want *dberr.ExecError, got %v", n, err)
	}
	checkModel(t, p, m)
}

func TestUpdateShrinkFreesSpace(t *testing.T) {
	for _, tc := range []struct {
		slot storage.SlotID
		k    int
	}{
		{1, 1}, {1, 37}, {1, 999}, {2, 1}, {2, 500}, {0, 64},
	} {
		p, _ := newPage(t)
		m := model{cell(1, 1000), cell(2, 1000), cell(3, 800)}
		for _, c := range m {
			mustInsert(t, p, c)
		}
		before := largestAccepted(p)
		if before < 1 || before+tc.k > storage.MaxCellSize {
			t.Fatalf("setup: largest accepted = %d", before)
		}
		old := m[tc.slot]
		c := cell(99, len(old)-tc.k)
		if err := p.Update(tc.slot, c); err != nil {
			t.Fatalf("slot %d shrink by %d: %v", tc.slot, tc.k, err)
		}
		m[tc.slot] = c
		if !p.CanInsert(before + tc.k) {
			t.Errorf("slot %d shrink by %d: CanInsert(%d) = false (accepted %d before)", tc.slot, tc.k, before+tc.k, before)
		}
		checkModel(t, p, m)
		s := mustInsert(t, p, cell(100, before+tc.k))
		if s != 3 {
			t.Fatalf("insert after shrink returned slot %d, want 3", s)
		}
		m = append(m, cell(100, before+tc.k))
		checkModel(t, p, m)
	}
}

// ---- out-of-range slots ----

func TestOutOfRangeSlot(t *testing.T) {
	p, _ := newPage(t)
	if _, err := p.Get(0); !isExec(err) {
		t.Errorf("empty page Get(0): want *dberr.ExecError, got %v", err)
	}
	if err := p.Update(0, cell(1, 5)); !isExec(err) {
		t.Errorf("empty page Update(0): want *dberr.ExecError, got %v", err)
	}
	if err := p.Delete(0); !isExec(err) {
		t.Errorf("empty page Delete(0): want *dberr.ExecError, got %v", err)
	}
	if got := p.SlotCount(); got != 0 {
		t.Fatalf("SlotCount = %d after out-of-range ops, want 0", got)
	}

	m := model{cell(1, 10), cell(2, 10), cell(3, 10)}
	for _, c := range m {
		mustInsert(t, p, c)
	}
	for _, s := range []storage.SlotID{3, 4, 200, 65535} {
		if _, err := p.Get(s); !isExec(err) {
			t.Errorf("Get(%d) with 3 slots: want *dberr.ExecError, got %v", s, err)
		}
		if err := p.Update(s, cell(9, 5)); !isExec(err) {
			t.Errorf("Update(%d) with 3 slots: want *dberr.ExecError, got %v", s, err)
		}
		if err := p.Delete(s); !isExec(err) {
			t.Errorf("Delete(%d) with 3 slots: want *dberr.ExecError, got %v", s, err)
		}
	}
	checkModel(t, p, m)
	// The last valid slot works.
	c := cell(4, 12)
	if err := p.Update(2, c); err != nil {
		t.Fatalf("Update(2): %v", err)
	}
	m[2] = c
	checkModel(t, p, m)
	mustDelete(t, p, 2)
	m[2] = nil
	checkModel(t, p, m)
}

// Slot SlotCount() is out of range even when the bytes just past the slot
// directory are not zero: InitSlottedPage may be given a buffer that held
// other data, and the spec says a slot >= SlotCount() is an error, whatever
// those bytes contain.
func TestOutOfRangeSlotOverDirtyBuffer(t *testing.T) {
	for _, fill := range []byte{0x01, 0x07, 0xFF} {
		buf := bytes.Repeat([]byte{fill}, storage.PageSize)
		p, err := storage.InitSlottedPage(buf)
		if err != nil {
			t.Fatalf("InitSlottedPage(0x%02x buffer): %v", fill, err)
		}
		m := model{}
		for n := 0; n <= 3; n++ {
			s := storage.SlotID(n)
			if _, err := p.Get(s); !isExec(err) {
				t.Errorf("fill 0x%02x, %d slots: Get(%d): want *dberr.ExecError, got %v", fill, n, s, err)
			}
			if err := p.Update(s, cell(9, 5)); !isExec(err) {
				t.Errorf("fill 0x%02x, %d slots: Update(%d): want *dberr.ExecError, got %v", fill, n, s, err)
			}
			if err := p.Delete(s); !isExec(err) {
				t.Errorf("fill 0x%02x, %d slots: Delete(%d): want *dberr.ExecError, got %v", fill, n, s, err)
			}
			if got := p.SlotCount(); got != n {
				t.Fatalf("fill 0x%02x: SlotCount = %d after out-of-range ops, want %d", fill, got, n)
			}
			checkModel(t, p, m)
			c := cell(n+1, 10+n)
			if got := mustInsert(t, p, c); got != s {
				t.Fatalf("fill 0x%02x: Insert returned slot %d, want %d", fill, got, s)
			}
			m = append(m, c)
		}
		checkModel(t, p, m)
	}
}

// ---- all state lives in the bytes ----

func TestStateSurvivesCopyAndLoad(t *testing.T) {
	p, buf := newPage(t)
	var m model
	sizes := []int{120, 33, 400, 7, 260, 90}
	for i, n := range sizes {
		c := cell(i, n)
		mustInsert(t, p, c)
		m = append(m, c)
	}
	mustDelete(t, p, 1)
	m[1] = nil
	mustDelete(t, p, 3)
	m[3] = nil
	c := cell(40, 700) // grow
	if err := p.Update(2, c); err != nil {
		t.Fatalf("Update grow: %v", err)
	}
	m[2] = c
	c = cell(41, 10) // shrink
	if err := p.Update(4, c); err != nil {
		t.Fatalf("Update shrink: %v", err)
	}
	m[4] = c
	mustDelete(t, p, 5)
	m[5] = nil
	c = cell(42, 55) // slot reuse
	if s := mustInsert(t, p, c); s != 1 {
		t.Fatalf("reuse returned %d, want 1", s)
	}
	m[1] = c
	checkModel(t, p, m)

	cp := append([]byte(nil), buf...)
	q, err := storage.LoadSlottedPage(cp)
	if err != nil {
		t.Fatalf("LoadSlottedPage(copy): %v", err)
	}
	checkModel(t, q, m)
	if a, b := largestAccepted(p), largestAccepted(q); a != b {
		t.Fatalf("largest accepted: original %d, copy %d", a, b)
	}

	// Both pages now evolve independently and identically: reuse 3, then 5, then 6.
	for _, pg := range []storage.SlottedPage{p, q} {
		mm := append(model(nil), m...)
		for i, want := range []storage.SlotID{3, 5, 6} {
			c := cell(60+i, 20)
			s := mustInsert(t, pg, c)
			if s != want {
				t.Fatalf("insert #%d: got slot %d, want %d", i, s, want)
			}
			if int(s) == len(mm) {
				mm = append(mm, c)
			} else {
				mm[s] = c
			}
		}
		checkModel(t, pg, mm)
	}
}

// Loading the very buffer a page was built in sees every change so far.
func TestLoadSameBufferSeesChanges(t *testing.T) {
	p, buf := newPage(t)
	m := model{cell(1, 30), cell(2, 40), cell(3, 50)}
	for _, c := range m {
		mustInsert(t, p, c)
	}
	mustDelete(t, p, 0)
	m[0] = nil
	q, err := storage.LoadSlottedPage(buf)
	if err != nil {
		t.Fatalf("LoadSlottedPage: %v", err)
	}
	checkModel(t, q, m)
	if s := mustInsert(t, q, cell(9, 5)); s != 0 {
		t.Fatalf("reuse on reloaded page returned %d, want 0", s)
	}
}

// ---- randomized model check ----

// A long random sequence of operations, checked after every step against a
// model of slots and bytes, periodically switching to a reloaded copy of the
// buffer. Exercises compaction, slot reuse and update paths together.
func TestRandomOperationsMatchModel(t *testing.T) {
	for seed := int64(1); seed <= 4; seed++ {
		rng := rand.New(rand.NewSource(seed))
		p, buf := newPage(t)
		var m model
		live := func() []int {
			var ls []int
			for i, c := range m {
				if c != nil {
					ls = append(ls, i)
				}
			}
			return ls
		}
		randSize := func() int {
			switch rng.Intn(4) {
			case 0:
				return 1 + rng.Intn(8)
			case 1:
				return 1 + rng.Intn(100)
			case 2:
				return 1 + rng.Intn(400)
			default:
				return 1 + rng.Intn(1500)
			}
		}
		for step := 0; step < 1500; step++ {
			ls := live()
			switch r := rng.Intn(10); {
			case r < 5 || len(ls) == 0: // insert
				n := randSize()
				c := cell(int(seed)*100000+step, n)
				can := p.CanInsert(n)
				want := m.expectedNext()
				s, err := p.Insert(c)
				if can != (err == nil) {
					t.Fatalf("seed %d step %d: CanInsert(%d)=%v, Insert err=%v", seed, step, n, can, err)
				}
				if err != nil {
					if !isExec(err) {
						t.Fatalf("seed %d step %d: Insert error not ExecError: %v", seed, step, err)
					}
					break
				}
				if s != want {
					t.Fatalf("seed %d step %d: Insert returned %d, want %d", seed, step, s, want)
				}
				if int(s) == len(m) {
					m = append(m, c)
				} else {
					m[s] = c
				}
			case r < 7: // delete
				i := ls[rng.Intn(len(ls))]
				mustDelete(t, p, storage.SlotID(i))
				m[i] = nil
			default: // update
				i := ls[rng.Intn(len(ls))]
				n := randSize()
				c := cell(int(seed)*100000+step, n)
				can := p.CanInsert(n)
				err := p.Update(storage.SlotID(i), c)
				mustSucceed := n <= len(m[i]) || can
				if mustSucceed && err != nil {
					t.Fatalf("seed %d step %d: Update slot %d from %d to %d bytes (CanInsert=%v): %v", seed, step, i, len(m[i]), n, can, err)
				}
				if err != nil {
					if !isExec(err) {
						t.Fatalf("seed %d step %d: Update error not ExecError: %v", seed, step, err)
					}
					break
				}
				m[i] = c
			}
			checkModel(t, p, m)
			if step%97 == 0 {
				cp := append([]byte(nil), buf...)
				q, err := storage.LoadSlottedPage(cp)
				if err != nil {
					t.Fatalf("seed %d step %d: LoadSlottedPage: %v", seed, step, err)
				}
				checkModel(t, q, m)
				p, buf = q, cp
			}
		}
	}
}
