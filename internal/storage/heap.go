package storage

import (
	"fmt"

	"lusql/internal/dberr"
	"lusql/internal/value"
)

// MaxRowSize is the largest encoded row Insert accepts. It leaves 16 bytes of
// a page's largest cell free for the forwarding framing Update adds (D-16).
const MaxRowSize = MaxCellSize - 16

// RID addresses a row: its page and its slot in that page (D-16).
type RID struct {
	Page PageID
	Slot SlotID
}

// Heap stores a table's rows in write order in the slotted pages of one pool
// file (D-15). Rows are encoded with EncodeRow (D-21); the heap itself does
// not know the schema, so every call takes the column kinds.
type Heap struct {
	pool *Pool
	file FileID
}

// NewHeap creates an empty heap in a new file of p.
func NewHeap(p *Pool) (*Heap, error) {
	return &Heap{pool: p, file: p.CreateFile()}, nil
}

// File returns the pool file holding the heap's pages.
func (h *Heap) File() FileID {
	return h.file
}

// Insert encodes row and stores it on the lowest page that has a deleted slot
// (D-17) and room for it (see insertCell); failing that on the last page, so
// rows otherwise go in write order (D-15); failing that on a new page. Nothing changes if the
// row is invalid or too large.
func (h *Heap) Insert(cols []value.Kind, row []value.Value) (RID, error) {
	cell, err := EncodeRow(cols, row)
	if err != nil {
		return RID{}, fmt.Errorf("heap insert: %w", err)
	}
	if len(cell) > MaxRowSize {
		return RID{}, &dberr.ExecError{Msg: fmt.Sprintf("heap insert: row is %d bytes, max %d", len(cell), MaxRowSize)}
	}
	return h.insertCell(cell)
}

// insertCell stores cell on the lowest page that has a deleted slot and room
// for it, else on the last page, else on a new page. A page has room if the
// cell fits while keeping the page's stub reserve.
func (h *Heap) insertCell(cell []byte) (RID, error) {
	n, err := h.pool.NumPages(h.file)
	if err != nil {
		return RID{}, err
	}
	for i := 0; i < n; i++ {
		id := PageID(i)
		var rid RID
		ok := false
		err := h.withPage(id, func(pg SlottedPage) error {
			_, freed := pg.freeSlot()
			if !(freed || i == n-1) || !pg.fits(len(cell)) {
				return nil
			}
			s, err := pg.Insert(cell)
			rid, ok = RID{Page: id, Slot: s}, true
			return err
		})
		if err != nil || ok {
			return rid, err
		}
	}
	hd, err := h.pool.Allocate(h.file)
	if err != nil {
		return RID{}, err
	}
	defer hd.Release()
	pg, err := InitSlottedPage(hd.Data())
	if err != nil {
		return RID{}, err
	}
	s, err := pg.Insert(cell)
	return RID{Page: hd.ID(), Slot: s}, err
}

// withPage runs fn on page id, pinned for the duration of the call.
func (h *Heap) withPage(id PageID, fn func(SlottedPage) error) error {
	hd, err := h.pool.Fetch(h.file, id)
	if err != nil {
		return err
	}
	defer hd.Release()
	pg, err := LoadSlottedPage(hd.Data())
	if err != nil {
		return err
	}
	return fn(pg)
}

// Get decodes the row at rid with cols, following a forwarding stub, and pads
// missing trailing columns with NULL (D-18). A page or slot that doesn't
// exist, or a slot holding a forwarded row's data, yields a *dberr.ExecError.
func (h *Heap) Get(cols []value.Kind, rid RID) ([]value.Value, error) {
	_, cell, err := h.resolve(rid)
	if err != nil {
		return nil, fmt.Errorf("heap get: %w", err)
	}
	return DecodeRow(cols, cell)
}

// Scan returns a cursor over every row in ascending RID order; a forwarded
// row comes once, at its home RID. The cursor holds no pins between calls.
func (h *Heap) Scan(cols []value.Kind) *HeapCursor {
	return &HeapCursor{heap: h, cols: cols}
}

// HeapCursor walks a heap's rows; see Heap.Scan.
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
		var cell []byte
		end := false
		err = c.heap.withPage(rid.Page, func(pg SlottedPage) error {
			for ; int(rid.Slot) < pg.SlotCount(); rid.Slot++ {
				if off, _ := pg.entry(rid.Slot); off != 0 {
					var err error
					cell, err = pg.Get(rid.Slot)
					if err != nil || !isMoved(cell) {
						return err
					}
				}
			}
			end = true
			return nil
		})
		if err != nil {
			return RID{}, nil, false, err
		}
		if end {
			c.next = RID{Page: rid.Page + 1}
			continue
		}
		c.next = RID{Page: rid.Page, Slot: rid.Slot + 1}
		_, data, err := c.heap.follow(rid, cell)
		if err != nil {
			return RID{}, nil, false, err
		}
		row, err := DecodeRow(c.cols, data)
		if err != nil {
			return RID{}, nil, false, err
		}
		return rid, row, true, nil
	}
	return RID{}, nil, false, nil
}

// Close ends the scan; later Next calls return ok == false.
func (c *HeapCursor) Close() {
	c.done = true
}
