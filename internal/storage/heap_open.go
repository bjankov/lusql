package storage

import (
	"fmt"

	"lusql/internal/dberr"
)

// OpenHeap opens the heap stored in file f of p. Its free-page list is
// derived state (D-40): it is rebuilt from the page markers alone, every page
// marked free going on the list (D-22), so no column kinds are needed. A file
// that doesn't exist, or that holds a page which is neither a slotted, an
// overflow nor a free page, yields a *dberr.ExecError. No page's bytes
// change or is marked dirty, and every page is released before OpenHeap
// returns.
func OpenHeap(p *Pool, f FileID) (*Heap, error) {
	count, err := p.NumPages(f)
	if err != nil {
		return nil, fmt.Errorf("open heap: %w", err)
	}
	h := &Heap{pool: p, file: f}
	for i := 0; i < count; i++ {
		id := PageID(i)
		hd, err := p.Fetch(f, id)
		if err != nil {
			return nil, fmt.Errorf("open heap: %w", err)
		}
		buf := hd.Data()
		free := isFreePage(buf)
		known := free || isOverflowPage(buf)
		if !known {
			_, err := LoadSlottedPage(buf)
			known = err == nil
		}
		hd.ReleaseClean()
		if !known {
			return nil, &dberr.ExecError{Msg: fmt.Sprintf("open heap: page %d of file %d is neither a slotted, an overflow nor a free page", id, f)}
		}
		if free {
			h.free = append(h.free, id)
		}
	}
	return h, nil
}
