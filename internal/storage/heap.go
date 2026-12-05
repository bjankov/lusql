package storage

import (
	"fmt"

	"lusql/internal/dberr"
	"lusql/internal/value"
)

// RID addresses a row by page and slot (D-16). It stays valid for the life of
// the row.
type RID struct {
	Page PageID
	Slot SlotID
}

// Heap stores a table's rows in write order (D-15), one row per cell of the
// slotted pages of its own pool file. Rows are appended to the last page; a
// new page is allocated only when the row doesn't fit there, so no page is
// left empty and RIDs increase strictly while nothing is deleted. Rows are
// never rewritten, so old rows keep their stored column count and pad with
// NULL on read after ALTER TABLE ADD COLUMN (D-18). Readers may run
// concurrently; writers need exclusive access (D-41).
type Heap struct {
	pool *Pool
	file FileID
}

// NewHeap creates an empty heap in a new file of p.
func NewHeap(p *Pool) (*Heap, error) {
	return &Heap{pool: p, file: p.CreateFile()}, nil
}

// File returns the heap's file id in its pool.
func (h *Heap) File() FileID {
	return h.file
}

// fetch pins page id and views it as a slotted page. On error nothing stays
// pinned.
func (h *Heap) fetch(id PageID) (*Handle, SlottedPage, error) {
	hd, err := h.pool.Fetch(h.file, id)
	if err != nil {
		return nil, SlottedPage{}, err
	}
	sp, err := LoadSlottedPage(hd.Data())
	if err != nil {
		hd.Release()
		return nil, SlottedPage{}, err
	}
	return hd, sp, nil
}

// Insert encodes row with cols (D-21) and stores it, returning its RID. A
// non-NULL value of the wrong kind yields a *dberr.TypeError; a length
// mismatch or a row too wide for one page yields a *dberr.ExecError. On error
// the heap is unchanged.
func (h *Heap) Insert(cols []value.Kind, row []value.Value) (RID, error) {
	cell, err := EncodeRow(cols, row)
	if err != nil {
		return RID{}, err
	}
	if len(cell) > MaxCellSize {
		return RID{}, &dberr.ExecError{Msg: fmt.Sprintf("heap: insert: %d-byte row exceeds the %d bytes a page holds", len(cell), MaxCellSize)}
	}
	n, err := h.pool.NumPages(h.file)
	if err != nil {
		return RID{}, err
	}
	if n > 0 {
		hd, sp, err := h.fetch(PageID(n - 1))
		if err != nil {
			return RID{}, err
		}
		defer hd.Release()
		if sp.CanInsert(len(cell)) {
			return insertInto(hd, sp, cell)
		}
	}
	hd, err := h.pool.Allocate(h.file)
	if err != nil {
		return RID{}, err
	}
	defer hd.Release()
	sp, err := InitSlottedPage(hd.Data())
	if err != nil {
		return RID{}, err
	}
	return insertInto(hd, sp, cell)
}

// insertInto stores cell in the pinned page sp and returns its RID.
func insertInto(hd *Handle, sp SlottedPage, cell []byte) (RID, error) {
	s, err := sp.Insert(cell)
	if err != nil {
		return RID{}, err
	}
	return RID{Page: hd.ID(), Slot: s}, nil
}

// Get returns the row at rid decoded with cols; columns the row doesn't store
// read as NULL. A page or slot out of range, or a row storing more columns
// than cols, yields a *dberr.ExecError.
func (h *Heap) Get(cols []value.Kind, rid RID) ([]value.Value, error) {
	hd, sp, err := h.fetch(rid.Page)
	if err != nil {
		return nil, err
	}
	defer hd.Release()
	cell, err := sp.Get(rid.Slot)
	if err != nil {
		return nil, err
	}
	return DecodeRow(cols, cell)
}

// Scan returns a cursor over the heap's rows in ascending RID order. The
// cursor holds no pin between calls.
func (h *Heap) Scan(cols []value.Kind) *HeapCursor {
	return &HeapCursor{heap: h, cols: cols}
}

// HeapCursor iterates a heap's rows. The heap must not change while it is
// open.
type HeapCursor struct {
	heap *Heap
	cols []value.Kind
	next RID
	done bool
}

// Next returns the next row and its RID, or ok == false once every row has
// been returned.
func (c *HeapCursor) Next() (RID, []value.Value, bool, error) {
	for !c.done {
		n, err := c.heap.pool.NumPages(c.heap.file)
		if err != nil {
			return RID{}, nil, false, err
		}
		if int(c.next.Page) >= n {
			c.done = true
			break
		}
		rid := c.next
		cell, more, err := c.cell(rid)
		if err != nil {
			return RID{}, nil, false, err
		}
		if !more {
			c.next = RID{Page: rid.Page + 1}
			continue
		}
		c.next.Slot++
		row, err := DecodeRow(c.cols, cell)
		if err != nil {
			return RID{}, nil, false, err
		}
		return rid, row, true, nil
	}
	return RID{}, nil, false, nil
}

// cell reads the cell at rid, reporting false if rid's slot is past the end
// of its page. The page is unpinned before it returns.
func (c *HeapCursor) cell(rid RID) ([]byte, bool, error) {
	hd, sp, err := c.heap.fetch(rid.Page)
	if err != nil {
		return nil, false, err
	}
	defer hd.Release()
	if int(rid.Slot) >= sp.SlotCount() {
		return nil, false, nil
	}
	cell, err := sp.Get(rid.Slot)
	if err != nil {
		return nil, false, err
	}
	return cell, true, nil
}

// Close ends the scan. The cursor holds no pins, so there is nothing to
// release.
func (c *HeapCursor) Close() {
	c.done = true
}
