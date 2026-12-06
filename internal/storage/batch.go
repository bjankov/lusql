package storage

import (
	"fmt"
	"slices"

	"lusql/internal/dberr"
	"lusql/internal/value"
)

// ChangeKind says what a planned Change does to its row.
type ChangeKind int

// The kinds of Change. Step 16 plans inserts; ChangeUpdate and ChangeDelete
// are declared here so the closed set is defined once.
const (
	ChangeInsert ChangeKind = iota
	ChangeUpdate
	ChangeDelete
)

// Change is one planned change to a heap (D-09): where the row will be once
// the change is made, and the pages it takes.
type Change struct {
	kind  ChangeKind
	rid   RID
	data  RID
	pages []PageID
}

// Kind returns what the change does.
func (c Change) Kind() ChangeKind {
	return c.kind
}

// RID returns the row's home RID: the new row's RID for an insert.
func (c Change) RID() RID {
	return c.rid
}

// Data returns where the row's data will be once the change is made: RID()
// unless the change forwards the row.
func (c Change) Data() RID {
	return c.data
}

// Pages returns, in allocation order, the pages the change takes from the
// free-page list or from beyond the end of the file: a new slotted page
// first, then the overflow pages. The slice is a fresh copy.
func (c Change) Pages() []PageID {
	return slices.Clone(c.pages)
}

// Batch holds the planning state of one statement on one heap and owns its
// reservations (D-09). Planning writes nothing: the batch keeps, per slotted
// page it has looked at, a copy of the page's header and slot directory
// (ids and sizes only, never row bytes, D-32), the free pages not yet taken,
// and how many pages it has placed beyond the end of the file.
type Batch struct {
	heap    *Heap
	count   int              // the file's NumPages at Begin
	virtual int              // pages taken beyond the end of the file
	free    []PageID         // free pages not taken yet, ascending
	seen    map[PageID]shown // pages looked at, with reservations applied
}

// shown is a page as the batch sees it: its directory, if it is (or the
// batch made it) a slotted page.
type shown struct {
	pg      SlottedPage
	slotted bool
}

// Begin opens a batch on h. A heap has at most one open batch; while it is
// open, Insert, Update and Delete are refused. Nothing is read or written.
func (h *Heap) Begin() (*Batch, error) {
	if h.batch != nil {
		return nil, &dberr.ExecError{Msg: "heap begin: a batch is already open"}
	}
	count, err := h.pool.NumPages(h.file)
	if err != nil {
		return nil, fmt.Errorf("heap begin: %w", err)
	}
	b := &Batch{heap: h, count: count, free: slices.Clone(h.free), seen: map[PageID]shown{}}
	h.batch = b
	return b, nil
}

// PlanInsert plans the insert of row, placing it exactly where Insert would
// if every earlier change of the batch had been made, and reserves its slot
// and pages. No page changes. Errors are Insert's; a failed plan reserves
// nothing and leaves the batch open. An aborted batch yields a
// *dberr.ExecError.
func (b *Batch) PlanInsert(cols []value.Kind, row []value.Value) (Change, error) {
	if b.heap.batch != b {
		return Change{}, &dberr.ExecError{Msg: "plan insert: batch is not open"}
	}
	s, cell, err := spill(cols, row)
	if err != nil {
		return Change{}, fmt.Errorf("plan insert: %w", err)
	}
	id, found, err := pick(len(cell), b.count+b.virtual, b.view)
	if err != nil {
		return Change{}, fmt.Errorf("plan insert: %w", err)
	}
	pg := b.seen[id].pg
	if !found {
		pg, _ = InitSlottedPage(make([]byte, PageSize))
	}
	slot, err := pg.Insert(make([]byte, len(cell)))
	if err != nil {
		return Change{}, fmt.Errorf("plan insert: %w", err)
	}
	var pages []PageID
	if !found {
		id = b.allocate()
		b.seen[id] = shown{pg: pg, slotted: true}
		pages = append(pages, id)
	}
	for range s.chainPages() {
		pages = append(pages, b.allocate())
	}
	rid := RID{Page: id, Slot: slot}
	return Change{kind: ChangeInsert, rid: rid, data: rid, pages: pages}, nil
}

// Abort ends the batch and drops every reservation. It is idempotent, and
// aborting a batch that has already ended leaves a newer batch open.
func (b *Batch) Abort() {
	if b.heap.batch == b {
		b.heap.batch = nil
	}
}

// allocate takes a page the way Heap.allocate would: the lowest free page
// not yet taken, else the next page beyond the end of the file.
func (b *Batch) allocate() PageID {
	if len(b.free) > 0 {
		id := b.free[0]
		b.free = b.free[1:]
		return id
	}
	id := PageID(b.count + b.virtual)
	b.virtual++
	return id
}

// view is pick's view of page id with the batch's reservations applied. A
// page beyond the end of the file that the batch didn't make slotted is an
// overflow page.
func (b *Batch) view(id PageID) (SlottedPage, bool, error) {
	if v, ok := b.seen[id]; ok {
		return v.pg, v.slotted, nil
	}
	if int(id) >= b.count {
		return SlottedPage{}, false, nil
	}
	var v shown
	err := b.heap.pool.read(b.heap.file, id, func(buf []byte) error {
		if isOverflowPage(buf) || isFreePage(buf) {
			return nil
		}
		pg, err := LoadSlottedPage(buf)
		if err != nil {
			return err
		}
		v = shown{pg: directory(pg), slotted: true}
		return nil
	})
	if err != nil {
		return SlottedPage{}, false, err
	}
	b.seen[id] = v
	return v.pg, v.slotted, nil
}

// read runs fn on the bytes of page id of file f without pinning the page
// or marking it dirty, so that planning leaves the pool as it was. fn must
// not keep or change buf, nor call into p.
func (p *Pool) read(f FileID, id PageID, fn func(buf []byte) error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, pg, err := p.page("read", f, id)
	if err != nil {
		return err
	}
	return fn(pg.data)
}
