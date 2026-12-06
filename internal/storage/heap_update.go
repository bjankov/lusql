package storage

import (
	"encoding/binary"
	"fmt"
	"slices"

	"lusql/internal/dberr"
	"lusql/internal/value"
)

// Forwarding cells (D-16). A row that outgrows its home page leaves a stub in
// its home slot and moves to a data slot elsewhere; both cells start with a
// stored column count of 0, which no EncodeRow output has, so DecodeRow
// rejects them:
//
//	0..2  column count 0
//	2     tag: tagStub or tagMoved
//	3..7  page id uint32  (stub: the data slot; moved row: the home slot)
//	7..9  slot id uint16
//	9..   moved row only: the EncodeRow bytes of the row
//
// The 9-byte header fits in the MaxCellSize - MaxRowSize bytes Insert leaves
// free, so every row Insert accepts can be forwarded. Chains never exceed one
// stub: a moved row that moves again has its stub repointed.
const (
	fwdSize  = 9
	tagStub  = 1
	tagMoved = 2
)

// fwdCell builds a forwarding cell with tag, the RID it points at and, for a
// moved row, the row's bytes.
func fwdCell(tag byte, rid RID, row []byte) []byte {
	c := make([]byte, fwdSize, fwdSize+len(row))
	c[2] = tag
	binary.LittleEndian.PutUint32(c[3:], uint32(rid.Page))
	binary.LittleEndian.PutUint16(c[7:], uint16(rid.Slot))
	return append(c, row...)
}

func isForward(cell []byte) bool {
	return binary.LittleEndian.Uint16(cell) == 0
}

func isMoved(cell []byte) bool {
	return isForward(cell) && cell[2] == tagMoved
}

// stubDeficit is how many bytes a cell of n bytes would grow by if it were
// replaced with a stub.
func stubDeficit(n int) int {
	return max(fwdSize-n, 0)
}

// reserve is the free space the page keeps so that each of its live cells
// smaller than a stub can still be turned into one.
func (p SlottedPage) reserve() int {
	r := 0
	for s := 0; s < p.SlotCount(); s++ {
		if off, n := p.entry(SlotID(s)); off != 0 {
			r += stubDeficit(n)
		}
	}
	return r
}

// fits reports whether an n-byte cell can be inserted while keeping the
// page's reserve.
func (p SlottedPage) fits(n int) bool {
	need := n + stubDeficit(n) + p.reserve()
	if _, ok := p.freeSlot(); !ok {
		need += slotEntrySize
	}
	return need <= p.freeBytes()
}

// canReplace reports whether slot s's cell can be replaced with an n-byte
// cell while keeping the page's reserve.
func (p SlottedPage) canReplace(s SlotID, n int) bool {
	_, old := p.entry(s)
	return p.freeBytes()+old-n >= p.reserve()-stubDeficit(old)+stubDeficit(n)
}

// cell returns a copy of the raw cell at rid. It reads without pinning, so
// it doesn't mark the page dirty and can serve a Batch's planning.
func (h *Heap) cell(rid RID) ([]byte, error) {
	var c []byte
	err := h.pool.read(h.file, rid.Page, func(buf []byte) error {
		pg, err := LoadSlottedPage(buf)
		if err != nil {
			return err
		}
		c, err = pg.Get(rid.Slot)
		return err
	})
	return c, err
}

// resolve reads the row whose home is rid: it returns where the row's data
// lives (rid itself unless forwarded) and the row's EncodeRow bytes.
func (h *Heap) resolve(rid RID) (RID, []byte, error) {
	c, err := h.cell(rid)
	if err != nil {
		return RID{}, nil, err
	}
	return h.follow(rid, c)
}

// follow is resolve for a cell already read from rid.
func (h *Heap) follow(rid RID, c []byte) (RID, []byte, error) {
	if !isForward(c) {
		return rid, c, nil
	}
	if isMoved(c) {
		return RID{}, nil, &dberr.ExecError{Msg: fmt.Sprintf("slot %v holds a forwarded row's data, not a row", rid)}
	}
	loc := RID{Page: PageID(binary.LittleEndian.Uint32(c[3:])), Slot: SlotID(binary.LittleEndian.Uint16(c[7:]))}
	data, err := h.cell(loc)
	if err != nil {
		return RID{}, nil, err
	}
	return loc, data[fwdSize:], nil
}

// Locate returns the RID of the slot holding the data of the row whose home
// is rid: rid itself, or the data slot if the row is forwarded. A deleted or
// missing slot, or a slot holding a forwarded row's data, yields a
// *dberr.ExecError.
func (h *Heap) Locate(rid RID) (RID, error) {
	loc, _, err := h.resolve(rid)
	if err != nil {
		return RID{}, fmt.Errorf("heap locate: %w", err)
	}
	return loc, nil
}

// Update replaces the row at rid, keeping rid valid (D-16). The row stays in
// its home slot when it fits there; otherwise the home slot becomes a stub
// pointing at a data slot placed by Insert's rule. A forwarded row moves back
// home when it fits there, else stays on its data page if it fits, else moves
// to a new data slot. Long TEXT values spill as in Insert, and MaxRowSize
// applies to the inline part. Every check happens before anything is written,
// overflow pages included, so on error nothing changes. A spilled value equal
// to the old row's value in the same column keeps its chain; the old row's
// other overflow pages are freed once the new row is in place. While a batch
// is open, Update is refused.
func (h *Heap) Update(cols []value.Kind, rid RID, row []value.Value) error {
	if err := h.writable("update"); err != nil {
		return err
	}
	s, _, err := spill(cols, row)
	if err != nil {
		return fmt.Errorf("heap update: %w", err)
	}
	loc, data, err := h.resolve(rid)
	if err != nil {
		return fmt.Errorf("heap update: %w", err)
	}
	kept, err := s.reuse(h, data)
	if err != nil {
		return fmt.Errorf("heap update: %w", err)
	}
	old, err := h.owned(rid)
	if err != nil {
		return fmt.Errorf("heap update: %w", err)
	}
	old = slices.DeleteFunc(old, func(id PageID) bool { return slices.Contains(kept, id) })
	cell, err := s.store(h, rid)
	if err != nil {
		return fmt.Errorf("heap update: %w", err)
	}
	if err := h.update(rid, loc, cell); err != nil {
		return fmt.Errorf("heap update: %w", err)
	}
	if err := h.release(old); err != nil {
		return fmt.Errorf("heap update: %w", err)
	}
	return nil
}

// update stores cell as the row whose home is rid and whose data is at loc.
func (h *Heap) update(rid, loc RID, cell []byte) error {
	home := false
	err := h.withPage(rid.Page, func(pg SlottedPage) error {
		if !pg.canReplace(rid.Slot, len(cell)) {
			return nil
		}
		home = true
		return pg.Update(rid.Slot, cell)
	})
	if err != nil {
		return err
	}
	if home {
		if loc != rid {
			return h.tombstone(loc)
		}
		return nil
	}
	moved := fwdCell(tagMoved, rid, cell)
	if loc != rid {
		stay := false
		err := h.withPage(loc.Page, func(pg SlottedPage) error {
			if !pg.canReplace(loc.Slot, len(moved)) {
				return nil
			}
			stay = true
			return pg.Update(loc.Slot, moved)
		})
		if err != nil || stay {
			return err
		}
	}
	dst, err := h.insertCell(moved)
	if err != nil {
		return err
	}
	err = h.withPage(rid.Page, func(pg SlottedPage) error {
		return pg.Update(rid.Slot, fwdCell(tagStub, dst, nil))
	})
	if err != nil || loc == rid {
		return err
	}
	return h.tombstone(loc)
}
