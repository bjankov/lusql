package storage

import (
	"fmt"
	"slices"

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
// takes the lowest of them before growing the file. The free-space map (D-17)
// is holes and last: derived state (D-40), built when the heap is created or
// opened, kept up to date by Apply and never persisted, so that pick reads
// only the pages that can take a cell.
type Heap struct {
	pool    *Pool
	file    FileID
	free    []PageID
	holes   []PageID // the slotted pages that have a deleted slot, ascending
	last    int      // the last slotted page, or -1 if there is none
	batch   *Batch   // the open batch, if any (see Begin)
	pending int      // Applies a committed batch still expects (see Commit)
}

// NewHeap creates an empty heap in a new file of p.
func NewHeap(p *Pool) (*Heap, error) {
	return &Heap{pool: p, file: p.CreateFile(), last: -1}, nil
}

// note records slotted page id, whose directory is pg, in the free-space
// map: it is the last slotted page if no later one is, and it is in holes
// exactly when it has a deleted slot.
func (h *Heap) note(id PageID, pg SlottedPage) {
	h.last = max(h.last, int(id))
	i, in := slices.BinarySearch(h.holes, id)
	_, freed := pg.freeSlot()
	if freed && !in {
		h.holes = slices.Insert(h.holes, i, id)
	} else if !freed && in {
		h.holes = slices.Delete(h.holes, i, i+1)
	}
}

// File returns the pool file holding the heap's pages.
func (h *Heap) File() FileID {
	return h.file
}

// Insert encodes row, spilling every TEXT value longer than InlineTextSize
// into overflow pages (D-22), and stores the inline part on the lowest
// slotted page that has a deleted slot (D-17) and room for it (see pick);
// failing that on the last slotted page, so rows otherwise go in write order
// (D-15); failing that on a new page, allocated before the overflow pages.
// Nothing changes if the row is invalid or its inline part exceeds
// MaxRowSize, or while the heap has a batch. It is a one-change batch:
// Begin, PlanInsert, Commit and Apply.
func (h *Heap) Insert(cols []value.Kind, row []value.Value) (RID, error) {
	c, err := h.direct("insert", func(b *Batch) (Change, error) {
		return b.PlanInsert(cols, row)
	})
	if err != nil {
		return RID{}, err
	}
	return c.rid, nil
}

// direct makes one change as a batch of its own (D-09): Begin, plan,
// Commit, Apply. A failed plan aborts the batch, so nothing changes.
func (h *Heap) direct(op string, plan func(*Batch) (Change, error)) (Change, error) {
	b, err := h.Begin()
	if err != nil {
		return Change{}, fmt.Errorf("heap %s: %w", op, err)
	}
	c, err := plan(b)
	if err != nil {
		b.Abort()
		return Change{}, fmt.Errorf("heap %s: %w", op, err)
	}
	_ = b.Commit() // b is open, so Commit can't fail
	if err := h.Apply(c); err != nil {
		return Change{}, fmt.Errorf("heap %s: %w", op, err)
	}
	return c, nil
}

// writable refuses a write while the heap has a batch: one that is open, or
// one that is committed with Applies pending (see Commit).
func (h *Heap) writable(op string) error {
	if h.batch != nil || h.pending > 0 {
		return &dberr.ExecError{Msg: fmt.Sprintf("heap %s: the heap has a batch", op)}
	}
	return nil
}

// noteChange records in the free-space map the slotted pages Change c wrote,
// whose new contents are in bufs: its row's pages and the data slot it
// clears. Every other page c writes is an overflow or a free page, which was
// never slotted. A page ApplyAt skipped (nil) already holds what is noted.
func (h *Heap) noteChange(c Change, bufs map[PageID][]byte) {
	ids := []PageID{c.rid.Page, c.data.Page}
	if c.clears {
		ids = append(ids, c.clear.Page)
	}
	for _, id := range ids {
		if buf := bufs[id]; buf != nil {
			h.note(id, SlottedPage{buf: buf})
		}
	}
}

// pick chooses the page an n-byte cell goes on: the lowest slotted page that
// has a deleted slot and room for it, else the last slotted page if it has
// room. A page has room if the cell fits while keeping the page's stub
// reserve. It reads only the candidates of the free-space map (D-17): holes,
// ascending slotted pages that include every one with a deleted slot, and
// last, the last slotted page or -1. view returns a page's directory. pick
// returns false if the cell needs a new page. Insert and Batch.PlanInsert
// share it, so a planned insert goes where the direct one would.
func pick(n int, holes []PageID, last int, view func(PageID) (SlottedPage, bool, error)) (PageID, bool, error) {
	for _, id := range holes {
		pg, _, err := view(id)
		if err != nil {
			return 0, false, err
		}
		if _, freed := pg.freeSlot(); freed && pg.fits(n) {
			return id, true, nil
		}
	}
	if last < 0 {
		return 0, false, nil
	}
	pg, _, err := view(PageID(last))
	if err != nil {
		return 0, false, err
	}
	return PageID(last), pg.fits(n), nil
}

// directory returns a page holding a copy of p's header and slot directory
// and no cell bytes: enough for fits, freeSlot and Insert's choice of slot.
func directory(p SlottedPage) SlottedPage {
	buf := make([]byte, PageSize)
	copy(buf, p.buf[:p.directoryEnd()])
	return SlottedPage{buf: buf}
}

// withSlotted runs fn on slotted page id, pinned for the duration of the
// call and released clean, so fn must not change the page; fn is not run on
// an overflow or free page. Any other page yields a *dberr.ExecError.
func (h *Heap) withSlotted(id PageID, fn func(SlottedPage) error) error {
	hd, err := h.pool.Fetch(h.file, id)
	if err != nil {
		return err
	}
	defer hd.ReleaseClean()
	if isOverflowPage(hd.Data()) || isFreePage(hd.Data()) {
		return nil
	}
	pg, err := LoadSlottedPage(hd.Data())
	if err != nil {
		return err
	}
	return fn(pg)
}

// PageLSN returns the pageLSN of page id (D-28): the LSN ApplyAt last wrote
// to it, or 0 for a page it never wrote. It reads any heap page, slotted,
// overflow or free, and releases it clean. A page beyond the end of the file
// yields a *dberr.ExecError.
func (h *Heap) PageLSN(id PageID) (uint64, error) {
	hd, err := h.pool.Fetch(h.file, id)
	if err != nil {
		return 0, fmt.Errorf("heap page lsn: %w", err)
	}
	defer hd.ReleaseClean()
	return pageLSN(hd.Data()), nil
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
