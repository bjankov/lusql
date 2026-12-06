package storage

import "fmt"

// OpenHeap opens the heap stored in file f of p. Its free-page list is
// derived state (D-40): it is rebuilt from the page markers alone (D-22), in
// ascending page order, so no column kinds are needed. Slotted pages keep
// their own free-slot lists in their directories (D-17). An unknown file, or
// a page that is neither a slotted, an overflow nor a free page, yields a
// *dberr.ExecError; nothing is changed either way.
func OpenHeap(p *Pool, f FileID) (*Heap, error) {
	n, err := p.NumPages(f)
	if err != nil {
		return nil, fmt.Errorf("open heap: %w", err)
	}
	h := &Heap{pool: p, file: f}
	for i := 0; i < n; i++ {
		if err := h.classify(PageID(i)); err != nil {
			return nil, fmt.Errorf("open heap: page %d: %w", i, err)
		}
	}
	return h, nil
}

// classify adds page id to the free-page list if it is a free page, and
// checks that any other page is an overflow or a slotted page.
func (h *Heap) classify(id PageID) error {
	hd, err := h.pool.Fetch(h.file, id)
	if err != nil {
		return err
	}
	defer hd.Release()
	buf := hd.Data()
	switch {
	case isFreePage(buf):
		h.free = append(h.free, id)
	case isOverflowPage(buf):
	default:
		_, err = LoadSlottedPage(buf)
	}
	return err
}
