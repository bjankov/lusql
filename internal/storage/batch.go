package storage

import (
	"fmt"
	"slices"

	"lusql/internal/dberr"
	"lusql/internal/value"
)

// ChangeKind says what a planned Change does to its row.
type ChangeKind int

// The kinds of Change.
const (
	ChangeInsert ChangeKind = iota
	ChangeUpdate
	ChangeDelete
)

// Change is one planned change to a heap (D-09): where the row will be once
// the change is made, the pages it takes, and everything Apply writes, so
// that a heap which never planned it can replay it (D-28).
type Change struct {
	kind   ChangeKind
	rid    RID
	data   RID
	pages  []PageID
	row    []byte   // insert, update: the row's inline EncodeRow bytes
	clear  RID      // a data slot the change tombstones, if clears
	clears bool     // the row's old data slot is freed (moved, back home, deleted)
	chains []chain  // the new overflow chains, in allocation order
	frees  []PageID // the overflow pages that become free pages
}

// chain is one spilled value's tail and the overflow pages that hold it.
type chain struct {
	pages []PageID
	tail  string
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
// how many pages it has placed beyond the end of the file, and its own copy
// of the heap's free-space map (D-17): the pages it frees a slot on join
// holes, and a new slotted page it places past last becomes last. It looks
// only at the pages pick's candidates and the planned rows need. Updates and
// deletes name only rows that existed before Begin, each at most once, so
// such a row's cells and chains are still the ones in the pool.
type Batch struct {
	heap    *Heap
	planned int              // successful plans, the Applies Commit expects
	count   int              // the file's NumPages at Begin
	virtual int              // pages taken beyond the end of the file
	free    []PageID         // free pages not taken yet, ascending
	holes   []PageID         // slotted pages that may have a deleted slot, ascending
	last    int              // the last slotted page, or -1
	seen    map[PageID]shown // pages looked at, with reservations applied
	changed map[RID]bool     // rows a planned update or delete targets
}

// shown is a page as the batch sees it: its directory, if it is (or the
// batch made it) a slotted page.
type shown struct {
	pg      SlottedPage
	slotted bool
}

// Begin opens a batch on h. A heap has at most one batch: while it has one
// (open, or committed with Applies pending), Begin, Insert, Update and Delete
// are refused. Nothing is read or written.
func (h *Heap) Begin() (*Batch, error) {
	if err := h.writable("begin"); err != nil {
		return nil, err
	}
	count, err := h.pool.NumPages(h.file)
	if err != nil {
		return nil, fmt.Errorf("heap begin: %w", err)
	}
	b := &Batch{heap: h, count: count, free: slices.Clone(h.free), holes: slices.Clone(h.holes), last: h.last, seen: map[PageID]shown{}, changed: map[RID]bool{}}
	h.batch = b
	return b, nil
}

// PlanInsert plans the insert of row, placing it exactly where Insert would
// if every earlier change of the batch had been made, and reserves its slot
// and pages. No page changes. Errors are Insert's; a failed plan reserves
// nothing and leaves the batch open. An aborted batch yields a
// *dberr.ExecError.
func (b *Batch) PlanInsert(cols []value.Kind, row []value.Value) (Change, error) {
	if err := b.open("insert"); err != nil {
		return Change{}, err
	}
	s, cell, err := spill(cols, row)
	if err != nil {
		return Change{}, fmt.Errorf("plan insert: %w", err)
	}
	id, found, err := pick(len(cell), b.holes, b.last, b.view)
	if err != nil {
		return Change{}, fmt.Errorf("plan insert: %w", err)
	}
	rid, pages := b.take(id, found, len(cell))
	ids := b.chainIDs(s)
	chains, cell := s.chains(ids)
	b.planned++
	return Change{kind: ChangeInsert, rid: rid, data: rid, pages: append(pages, ids...), row: cell, chains: chains}, nil
}

// PlanUpdate plans Update(cols, rid, row), placing the row exactly where
// Update would if every earlier change of the batch had been made, and
// reserves the slots and pages it takes; the overflow pages and the data
// slot it drops become usable by later changes of the batch. No page
// changes. Errors are Update's; rid must name a row that existed before
// Begin and that no earlier update or delete of the batch names, else a
// *dberr.ExecError. A failed plan reserves nothing and leaves the batch
// open.
func (b *Batch) PlanUpdate(cols []value.Kind, rid RID, row []value.Value) (Change, error) {
	if err := b.open("update"); err != nil {
		return Change{}, err
	}
	s, cell, err := spill(cols, row)
	if err != nil {
		return Change{}, fmt.Errorf("plan update: %w", err)
	}
	loc, data, old, err := b.drops(rid)
	if err != nil {
		return Change{}, fmt.Errorf("plan update: %w", err)
	}
	kept, err := s.reuse(b.heap, data)
	if err != nil {
		return Change{}, fmt.Errorf("plan update: %w", err)
	}
	old = slices.DeleteFunc(old, func(id PageID) bool { return slices.Contains(kept, id) })
	// Update's placement (Heap.update), decided before anything is reserved.
	home, dpg := b.seen[rid.Page].pg, b.seen[loc.Page].pg
	n, moved := len(cell), fwdSize+len(cell)
	stay := home.canReplace(rid.Slot, n)
	keep := !stay && loc != rid && dpg.canReplace(loc.Slot, moved)
	var id PageID
	found := true
	if !stay && !keep {
		// The chains Update writes first are never slotted pages, so pick
		// chooses the same page before they are taken.
		id, found, err = pick(moved, b.holes, b.last, b.view)
		if err != nil {
			return Change{}, fmt.Errorf("plan update: %w", err)
		}
	}
	// Nothing below fails: each cell was checked to fit.
	pages := b.chainIDs(s)
	chains, cell := s.chains(pages)
	dst := rid
	switch {
	case stay:
		_ = home.Update(rid.Slot, make([]byte, n))
	case keep:
		_ = dpg.Update(loc.Slot, make([]byte, moved))
		dst = loc
	default:
		var fresh []PageID
		dst, fresh = b.take(id, found, moved)
		pages = append(pages, fresh...)
		_ = home.Update(rid.Slot, make([]byte, fwdSize))
	}
	clears := loc != rid && dst != loc
	if clears {
		_ = dpg.Delete(loc.Slot)
		b.hole(loc.Page)
	}
	b.release(old)
	b.changed[rid] = true
	b.planned++
	return Change{kind: ChangeUpdate, rid: rid, data: dst, pages: pages, row: cell, clear: loc, clears: clears, chains: chains, frees: old}, nil
}

// PlanDelete plans Delete(rid): it frees, for later changes of the batch,
// the row's slots and overflow pages. No page changes. rid must name a row
// that existed before Begin and that no earlier update or delete of the
// batch names, else a *dberr.ExecError; a failed plan reserves nothing and
// leaves the batch open.
func (b *Batch) PlanDelete(rid RID) (Change, error) {
	if err := b.open("delete"); err != nil {
		return Change{}, err
	}
	loc, _, old, err := b.drops(rid)
	if err != nil {
		return Change{}, fmt.Errorf("plan delete: %w", err)
	}
	_ = b.seen[loc.Page].pg.Delete(loc.Slot)
	b.hole(loc.Page)
	if loc != rid {
		_ = b.seen[rid.Page].pg.Delete(rid.Slot)
		b.hole(rid.Page)
	}
	b.release(old)
	b.changed[rid] = true
	b.planned++
	return Change{kind: ChangeDelete, rid: rid, data: rid, clear: loc, clears: loc != rid, frees: old}, nil
}

// open refuses a plan on a batch that has ended.
func (b *Batch) open(op string) error {
	if b.heap.batch != b {
		return &dberr.ExecError{Msg: fmt.Sprintf("plan %s: batch is not open", op)}
	}
	return nil
}

// drops checks that rid names a row an update or delete may plan on, and
// returns where its data is, the row's EncodeRow bytes and its overflow
// pages. The row must be live in
// the batch's view: a slot freed by an earlier change is refused here. Every
// slot the batch has filled is refused too, through the pool: a row that
// existed before Begin whose RID an update or delete took is in changed; a
// slot freed by a planned delete and filled again is in changed through the
// delete; any other filled slot is, in the pool, deleted, beyond the slot
// count, on a page that is not slotted, or a forwarded row's data. The pages
// of the row's slots are left in b.seen.
func (b *Batch) drops(rid RID) (RID, []byte, []PageID, error) {
	if b.changed[rid] {
		return RID{}, nil, nil, &dberr.ExecError{Msg: fmt.Sprintf("row %v is already changed in this batch", rid)}
	}
	pg, ok, err := b.view(rid.Page)
	if err != nil {
		return RID{}, nil, nil, err
	}
	if !ok {
		return RID{}, nil, nil, &dberr.ExecError{Msg: fmt.Sprintf("page %d is not a slotted page", rid.Page)}
	}
	if _, _, err := pg.live("plan", rid.Slot); err != nil {
		return RID{}, nil, nil, err
	}
	loc, data, err := b.heap.resolve(rid)
	if err != nil {
		return RID{}, nil, nil, err
	}
	if _, _, err := b.view(loc.Page); err != nil {
		return RID{}, nil, nil, err
	}
	old, err := b.heap.owned(rid)
	return loc, data, old, err
}

// take reserves an n-byte cell on page id, as pick chose it: on that page if
// found, else on a new slotted page, which it allocates and returns. pick
// checked that the cell fits, so the directory copy's Insert can't fail.
func (b *Batch) take(id PageID, found bool, n int) (RID, []PageID) {
	pg := b.seen[id].pg
	var pages []PageID
	if !found {
		pg, _ = InitSlottedPage(make([]byte, PageSize))
		id = b.allocate()
		b.seen[id] = shown{pg: pg, slotted: true}
		b.last = max(b.last, int(id))
		pages = append(pages, id)
	}
	slot, _ := pg.Insert(make([]byte, n))
	return RID{Page: id, Slot: slot}, pages
}

// hole adds slotted page id, on which the batch freed a slot, to its holes.
func (b *Batch) hole(id PageID) {
	if i, in := slices.BinarySearch(b.holes, id); !in {
		b.holes = slices.Insert(b.holes, i, id)
	}
}

// release makes pages ids usable by later changes, as Heap.release does.
func (b *Batch) release(ids []PageID) {
	for _, id := range ids {
		i, _ := slices.BinarySearch(b.free, id)
		b.free = slices.Insert(b.free, i, id)
	}
}

// chainIDs takes, in order, the overflow pages the chains of s need.
func (b *Batch) chainIDs(s spilledRow) []PageID {
	var ids []PageID
	for range s.chainPages() {
		ids = append(ids, b.allocate())
	}
	return ids
}

// Commit ends planning: it drops the batch's reservations, and the heap then
// expects one Apply per successful plan, in plan order, before it accepts
// Begin, Insert, Update or Delete again. Committing a batch that has already
// ended yields a *dberr.ExecError. Nothing is read or written.
func (b *Batch) Commit() error {
	if b.heap.batch != b {
		return &dberr.ExecError{Msg: "batch commit: batch is not open"}
	}
	b.heap.batch = nil
	b.heap.pending = b.planned
	return nil
}

// Abort ends the batch and drops every reservation. It is idempotent, and
// aborting a batch that has already ended (committed or aborted) does
// nothing: a newer batch stays open, a committed batch's Changes still apply.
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
