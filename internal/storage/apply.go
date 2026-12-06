package storage

import (
	"fmt"
	"slices"

	"lusql/internal/dberr"
)

// Apply makes the committed Change c at exactly its planned slots and pages
// (D-09), using only what c carries, so a heap that never planned c (an
// identically built twin, or one reopened with OpenHeap) can replay it. Each
// page it writes gets content computed from c alone, and slots are set rather
// than inserted, so applying the Change just applied again changes nothing.
// Every page is checked before any is written, and on error nothing changes:
// a Change that needs a page beyond the next new one, or a slot beyond the
// next new slot of its page, yields a *dberr.ExecError, as does an Apply
// while a batch is open. Pages c takes leave the free-page list and pages it
// frees join it (D-40). An Apply while a committed batch waits for Applies
// counts toward them once it succeeds.
func (h *Heap) Apply(c Change) error {
	if h.batch != nil {
		return &dberr.ExecError{Msg: "heap apply: a batch is open"}
	}
	n, err := h.pool.NumPages(h.file)
	if err != nil {
		return fmt.Errorf("heap apply: %w", err)
	}
	next := n
	for _, id := range c.pages {
		if int(id) >= n {
			if int(id) != next {
				return &dberr.ExecError{Msg: fmt.Sprintf("heap apply: page %d is beyond the next new page %d", id, next)}
			}
			next++
		}
	}
	ps := &pageSet{h: h, n: n, bufs: map[PageID][]byte{}}
	if err := ps.plan(c); err != nil {
		return fmt.Errorf("heap apply: %w", err)
	}
	if err := ps.write(); err != nil {
		return fmt.Errorf("heap apply: %w", err)
	}
	h.free = slices.DeleteFunc(h.free, func(id PageID) bool { return slices.Contains(c.pages, id) })
	for _, id := range c.frees {
		h.free = addFree(h.free, id)
	}
	if h.pending > 0 {
		h.pending--
	}
	return nil
}

// pageSet holds the new bytes of every page an Apply writes, built on copies
// so that nothing is written until every page has been checked.
type pageSet struct {
	h    *Heap
	n    int // the file's NumPages before the Apply
	ids  []PageID
	bufs map[PageID][]byte
}

// plan computes the new bytes of every page c writes.
func (s *pageSet) plan(c Change) error {
	for _, ch := range c.chains {
		for k, id := range ch.ids {
			s.set(id, ch.page(k, c.rid))
		}
	}
	for _, id := range c.frees {
		s.set(id, freePage())
	}
	for _, id := range c.pages {
		if _, ok := s.bufs[id]; !ok {
			// Not a chain page: the new slotted page the row goes on.
			buf := make([]byte, PageSize)
			_, _ = InitSlottedPage(buf)
			s.set(id, buf)
		}
	}
	for _, rid := range c.clear {
		pg, err := s.slotted(rid.Page)
		if err != nil {
			return err
		}
		pg.unset(rid.Slot)
	}
	switch c.kind {
	case ChangeInsert, ChangeUpdate:
		if c.data == c.rid {
			return s.put(c.rid, c.cell)
		}
		if err := s.put(c.rid, fwdCell(tagStub, c.data, nil)); err != nil {
			return err
		}
		return s.put(c.data, fwdCell(tagMoved, c.rid, c.cell))
	case ChangeDelete:
		return nil
	default:
		return fmt.Errorf("unhandled change kind %v", c.kind)
	}
}

// set records buf as page id's new bytes.
func (s *pageSet) set(id PageID, buf []byte) {
	s.ids = append(s.ids, id)
	s.bufs[id] = buf
}

// slotted returns the working copy of slotted page id, reading it from the
// pool the first time. A page that is missing or not slotted yields a
// *dberr.ExecError.
func (s *pageSet) slotted(id PageID) (SlottedPage, error) {
	buf, ok := s.bufs[id]
	if !ok {
		err := s.h.pool.read(s.h.file, id, func(b []byte) error {
			buf = slices.Clone(b)
			return nil
		})
		if err != nil {
			return SlottedPage{}, err
		}
		s.set(id, buf)
	}
	return LoadSlottedPage(buf)
}

// put sets the cell of slot rid on its page's working copy.
func (s *pageSet) put(rid RID, cell []byte) error {
	pg, err := s.slotted(rid.Page)
	if err != nil {
		return err
	}
	return pg.put(rid.Slot, cell)
}

// write copies every working page into the pool, allocating the new pages
// in id order, and leaves each dirty.
func (s *pageSet) write() error {
	slices.Sort(s.ids)
	for _, id := range s.ids {
		var hd *Handle
		var err error
		if int(id) < s.n {
			hd, err = s.h.pool.Fetch(s.h.file, id)
		} else {
			hd, err = s.h.pool.Allocate(s.h.file)
		}
		if err != nil {
			return err
		}
		copy(hd.Data(), s.bufs[id])
		hd.Release()
	}
	return nil
}

// put stores cell in slot s whatever the slot holds now: a live cell, a
// deleted slot, or the next new slot. A slot beyond that, or a cell that
// doesn't fit, yields a *dberr.ExecError.
func (p SlottedPage) put(s SlotID, cell []byte) error {
	if _, _, err := p.live("put", s); err == nil {
		return p.Update(s, cell)
	}
	grow := 0
	switch count := p.SlotCount(); {
	case int(s) > count:
		return &dberr.ExecError{Msg: fmt.Sprintf("page: put: slot %d is beyond the next new slot %d", s, count)}
	case int(s) == count:
		grow = slotEntrySize
	}
	if grow+len(cell) > p.freeBytes() {
		return &dberr.ExecError{Msg: fmt.Sprintf("page: put: no room for a %d-byte cell in slot %d", len(cell), s)}
	}
	p.place(s, cell, grow)
	return nil
}

// unset deletes slot s if it holds a cell; a deleted or missing slot is left
// as it is.
func (p SlottedPage) unset(s SlotID) {
	if _, _, err := p.live("unset", s); err == nil {
		p.setEntry(s, 0, 0)
	}
}
