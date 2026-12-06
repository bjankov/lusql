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
// file (D-15), with the tails of long TEXT values in overflow pages of the
// same file (D-22). Rows are encoded with EncodeRow (D-21); the heap itself does
// not know the schema, so every call takes the column kinds. Pages freed from
// overflow chains are kept, ascending, in free, and every page allocation
// takes the lowest of them before growing the file.
type Heap struct {
	pool    *Pool
	file    FileID
	free    []PageID
	batch   *Batch // the open batch, if any (see Begin)
	pending int    // Applies a committed batch still waits for (see Commit)
}

// NewHeap creates an empty heap in a new file of p.
func NewHeap(p *Pool) (*Heap, error) {
	return &Heap{pool: p, file: p.CreateFile()}, nil
}

// File returns the pool file holding the heap's pages.
func (h *Heap) File() FileID {
	return h.file
}

// Insert encodes row, spilling every TEXT value longer than InlineTextSize
// into overflow pages (D-22), and stores the inline part on the lowest
// slotted page that has a deleted slot (D-17) and room for it (see target);
// failing that on the last slotted page, so rows otherwise go in write order
// (D-15); failing that on a new page, allocated before the overflow pages.
// The inline part is stored first, so its RID can own the chains, then
// rewritten in place to point at them (its length doesn't change). Nothing
// changes if the row is invalid or its inline part exceeds MaxRowSize, or
// while a batch is open.
func (h *Heap) Insert(cols []value.Kind, row []value.Value) (RID, error) {
	if err := h.writable("insert"); err != nil {
		return RID{}, err
	}
	s, cell, err := spill(cols, row)
	if err != nil {
		return RID{}, fmt.Errorf("heap insert: %w", err)
	}
	rid, err := h.insertCell(cell)
	if err != nil {
		return RID{}, err
	}
	cell, err = s.store(h, rid)
	if err != nil {
		return RID{}, err
	}
	err = h.withPage(rid.Page, func(pg SlottedPage) error {
		return pg.Update(rid.Slot, cell)
	})
	return rid, err
}

// writable refuses a direct write or a Begin while the heap has a batch: one
// open, or committed with Applies pending (see Begin).
func (h *Heap) writable(op string) error {
	if h.batch != nil || h.pending > 0 {
		return &dberr.ExecError{Msg: fmt.Sprintf("heap %s: a batch is open or waiting for Applies", op)}
	}
	return nil
}

// allocate returns a page for the heap, pinned: the lowest free page, or
// else a new page appended to the file.
func (h *Heap) allocate() (*Handle, error) {
	if len(h.free) == 0 {
		return h.pool.Allocate(h.file)
	}
	hd, err := h.pool.Fetch(h.file, h.free[0])
	if err != nil {
		return nil, err
	}
	h.free = h.free[1:]
	return hd, nil
}

// insertCell stores cell on the page target picks.
func (h *Heap) insertCell(cell []byte) (RID, error) {
	id, err := h.target(len(cell))
	if err != nil {
		return RID{}, err
	}
	return h.insertAt(id, cell)
}

// insertAt stores cell on slotted page id.
func (h *Heap) insertAt(id PageID, cell []byte) (RID, error) {
	var rid RID
	err := h.withPage(id, func(pg SlottedPage) error {
		s, err := pg.Insert(cell)
		rid = RID{Page: id, Slot: s}
		return err
	})
	return rid, err
}

// target returns the page an n-byte cell goes on: the page pick chooses,
// else a new, empty slotted page from allocate.
func (h *Heap) target(n int) (PageID, error) {
	count, err := h.pool.NumPages(h.file)
	if err != nil {
		return 0, err
	}
	id, found, err := pick(n, count, h.directory)
	if err != nil || found {
		return id, err
	}
	hd, err := h.allocate()
	if err != nil {
		return 0, err
	}
	defer hd.Release()
	_, err = InitSlottedPage(hd.Data())
	return hd.ID(), err
}

// pick chooses the page among 0..count-1 that an n-byte cell goes on: the
// lowest slotted page that has a deleted slot and room for it, else the last
// slotted page if it has room. A page has room if the cell fits while keeping
// the page's stub reserve. view returns a page's directory, or false for an
// overflow or free page, which is skipped. pick returns false if the cell
// needs a new page. Insert and Batch.PlanInsert share it, so a planned insert
// goes where the direct one would.
func pick(n, count int, view func(PageID) (SlottedPage, bool, error)) (PageID, bool, error) {
	var last SlottedPage
	lastID := -1
	for i := 0; i < count; i++ {
		pg, ok, err := view(PageID(i))
		if err != nil {
			return 0, false, err
		}
		if !ok {
			continue
		}
		last, lastID = pg, i
		if _, freed := pg.freeSlot(); freed && pg.fits(n) {
			return PageID(i), true, nil
		}
	}
	if lastID >= 0 && last.fits(n) {
		return PageID(lastID), true, nil
	}
	return 0, false, nil
}

// directory is pick's view of page id in the pool.
func (h *Heap) directory(id PageID) (SlottedPage, bool, error) {
	var d SlottedPage
	ok := false
	err := h.withSlotted(id, func(pg SlottedPage) error {
		d, ok = directory(pg), true
		return nil
	})
	return d, ok, err
}

// directory returns a page holding a copy of p's header and slot directory
// and no cell bytes: enough for fits, freeSlot and Insert's choice of slot.
func directory(p SlottedPage) SlottedPage {
	buf := make([]byte, PageSize)
	copy(buf, p.buf[:p.directoryEnd()])
	return SlottedPage{buf: buf}
}

// withPage runs fn on page id, pinned for the duration of the call. A page
// that is not a slotted page yields a *dberr.ExecError.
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

// withSlotted is withPage, except that fn is not run on an overflow or free
// page.
func (h *Heap) withSlotted(id PageID, fn func(SlottedPage) error) error {
	hd, err := h.pool.Fetch(h.file, id)
	if err != nil {
		return err
	}
	defer hd.Release()
	if isOverflowPage(hd.Data()) || isFreePage(hd.Data()) {
		return nil
	}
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
	return h.decode(cols, cell)
}

// Scan returns a cursor over every row in ascending RID order; a forwarded
// row comes once, at its home RID, and overflow and free pages are skipped. The cursor holds no pins between calls.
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
		end := true
		err = c.heap.withSlotted(rid.Page, func(pg SlottedPage) error {
			for ; int(rid.Slot) < pg.SlotCount(); rid.Slot++ {
				if off, _ := pg.entry(rid.Slot); off != 0 {
					var err error
					cell, err = pg.Get(rid.Slot)
					if err != nil || !isMoved(cell) {
						end = false
						return err
					}
				}
			}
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
		row, err := c.heap.decode(c.cols, data)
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
