package storage

import (
	"encoding/binary"
	"fmt"
	"slices"

	"lusql/internal/dberr"
)

// Apply makes c at exactly its planned slots and pages (D-09). Each page it
// writes gets content computed from c alone: the overflow pages of c's new
// chains, a new slotted page if c takes one, the cells c puts or tombstones,
// and the free-page marker of each page c frees. So Apply is the same code
// path for a statement and for WAL replay (D-28), and a heap that never
// planned c can replay it. Apply checks every page it needs before writing
// any, and on error nothing changes. It keeps the free-page list in step:
// the pages c takes leave it and the pages c frees join it (D-40).
//
// While a batch is open, Apply yields a *dberr.ExecError. While a committed
// batch has Applies pending, a successful Apply counts toward them. With no
// batch (replay mode), applying the Change just applied again changes
// nothing. A Change that needs a page beyond the end of the file other than
// the ones it allocates, a slot beyond a page's slot count, or room a page
// lacks yields a *dberr.ExecError.
func (h *Heap) Apply(c Change) error {
	if h.batch != nil {
		return &dberr.ExecError{Msg: "heap apply: a batch is open"}
	}
	count, err := h.pool.NumPages(h.file)
	if err != nil {
		return fmt.Errorf("heap apply: %w", err)
	}
	w := &writes{heap: h, count: count, bufs: map[PageID][]byte{}}
	if err := w.grow(c.pages); err != nil {
		return fmt.Errorf("heap apply: %w", err)
	}
	if err := w.run(c); err != nil {
		return fmt.Errorf("heap apply: %w", err)
	}
	if err := w.flush(); err != nil {
		return fmt.Errorf("heap apply: %w", err)
	}
	h.free = slices.DeleteFunc(h.free, func(id PageID) bool { return slices.Contains(c.pages, id) })
	for _, id := range c.frees {
		if i, found := slices.BinarySearch(h.free, id); !found {
			h.free = slices.Insert(h.free, i, id)
		}
	}
	h.pending = max(h.pending-1, 0)
	return nil
}

// writes holds the new contents of the pages one Apply writes, built on
// copies so that nothing reaches the pool until every page has been checked.
type writes struct {
	heap  *Heap
	count int               // the file's NumPages before the Apply
	bufs  map[PageID][]byte // the pages' new contents
}

// grow adds a zeroed page for each id in pages at or beyond the end of the
// file. Those ids must be count, count+1, ... in some order, else an earlier
// Change that allocates the pages before them hasn't been applied.
func (w *writes) grow(pages []PageID) error {
	var fresh []PageID
	for _, id := range pages {
		if int(id) >= w.count {
			fresh = append(fresh, id)
		}
	}
	slices.Sort(fresh)
	for i, id := range fresh {
		if int(id) != w.count+i {
			return &dberr.ExecError{Msg: fmt.Sprintf("page %d is beyond the end of the file (%d pages)", id, w.count)}
		}
		w.bufs[id] = make([]byte, PageSize)
	}
	return nil
}

// page returns the new contents of page id, starting from a copy of the
// page in the pool. A page beyond the end of the file that grow didn't add
// yields the pool's *dberr.ExecError.
func (w *writes) page(id PageID) ([]byte, error) {
	if buf, ok := w.bufs[id]; ok {
		return buf, nil
	}
	buf := make([]byte, PageSize)
	err := w.heap.pool.read(w.heap.file, id, func(src []byte) error {
		copy(buf, src)
		return nil
	})
	if err != nil {
		return nil, err
	}
	w.bufs[id] = buf
	return buf, nil
}

// slotted returns the new contents of slotted page id.
func (w *writes) slotted(id PageID) (SlottedPage, error) {
	buf, err := w.page(id)
	if err != nil {
		return SlottedPage{}, err
	}
	return LoadSlottedPage(buf)
}

// run builds the new contents of every page c writes, in the order the
// direct calls write them, so each cell meets the room the direct call saw.
func (w *writes) run(c Change) error {
	for _, ch := range c.chains {
		if err := w.chain(ch, c.rid); err != nil {
			return err
		}
	}
	switch c.kind {
	case ChangeInsert, ChangeUpdate:
		if slices.Contains(c.pages, c.data.Page) {
			// The new slotted page c takes for the row's data.
			buf, err := w.page(c.data.Page)
			if err == nil {
				_, err = InitSlottedPage(buf)
			}
			if err != nil {
				return err
			}
		}
		if c.data == c.rid {
			if err := w.put(c.rid, c.row); err != nil {
				return err
			}
			break
		}
		if err := w.put(c.data, fwdCell(tagMoved, c.rid, c.row)); err != nil {
			return err
		}
		if err := w.put(c.rid, fwdCell(tagStub, c.data, nil)); err != nil {
			return err
		}
	case ChangeDelete:
		if err := w.tombstone(c.rid); err != nil {
			return err
		}
	default:
		return fmt.Errorf("apply: unhandled change kind %v", c.kind)
	}
	if c.clears {
		if err := w.tombstone(c.clear); err != nil {
			return err
		}
	}
	for _, id := range c.frees {
		buf, err := w.page(id)
		if err != nil {
			return err
		}
		binary.LittleEndian.PutUint32(buf[offMagic:], freeMagic)
	}
	return nil
}

// chain writes ch's overflow pages, each linked to the next and stamped with
// owner (see the overflow page layout).
func (w *writes) chain(ch chain, owner RID) error {
	for i, id := range ch.pages {
		buf, err := w.page(id)
		if err != nil {
			return err
		}
		clear(buf)
		binary.LittleEndian.PutUint32(buf[offMagic:], overflowMagic)
		binary.LittleEndian.PutUint16(buf[offVersion:], pageVersion)
		if i+1 < len(ch.pages) {
			binary.LittleEndian.PutUint32(buf[offNext:], uint32(ch.pages[i+1]))
		}
		binary.LittleEndian.PutUint32(buf[offOwner:], uint32(owner.Page))
		binary.LittleEndian.PutUint16(buf[offOwner+4:], uint16(owner.Slot))
		off := i * OverflowDataSize
		copy(buf[pageHeaderSize:], ch.tail[off:min(off+OverflowDataSize, len(ch.tail))])
	}
	return nil
}

// put sets slot rid.Slot of its page to cell: a live slot's cell is replaced,
// a deleted slot or the next new slot is filled. A slot beyond the next new
// one, or a page without room for cell, yields a *dberr.ExecError.
func (w *writes) put(rid RID, cell []byte) error {
	pg, err := w.slotted(rid.Page)
	if err != nil {
		return err
	}
	n := pg.SlotCount()
	if int(rid.Slot) > n {
		return &dberr.ExecError{Msg: fmt.Sprintf("slot %v is beyond the next new slot %d", rid, n)}
	}
	if int(rid.Slot) < n {
		if off, _ := pg.entry(rid.Slot); off != 0 {
			return pg.Update(rid.Slot, cell)
		}
	}
	grow := 0
	if int(rid.Slot) == n {
		grow = slotEntrySize
	}
	if grow+len(cell) > pg.freeBytes() {
		return &dberr.ExecError{Msg: fmt.Sprintf("no room for a %d-byte cell in slot %v", len(cell), rid)}
	}
	pg.place(rid.Slot, cell, grow)
	return nil
}

// tombstone marks slot rid.Slot of its page deleted; a slot already deleted
// stays deleted. A slot beyond the slot count yields a *dberr.ExecError.
func (w *writes) tombstone(rid RID) error {
	pg, err := w.slotted(rid.Page)
	if err != nil {
		return err
	}
	if int(rid.Slot) >= pg.SlotCount() {
		return &dberr.ExecError{Msg: fmt.Sprintf("slot %v out of range (%d slots)", rid, pg.SlotCount())}
	}
	pg.setEntry(rid.Slot, 0, 0)
	return nil
}

// flush copies every page's new contents into the pool, in ascending page
// order so that the pages beyond the end of the file are allocated in turn.
// Each page is released, so it is marked dirty (D-26).
func (w *writes) flush() error {
	ids := make([]PageID, 0, len(w.bufs))
	for id := range w.bufs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		var hd *Handle
		var err error
		if int(id) >= w.count {
			hd, err = w.heap.pool.Allocate(w.heap.file)
		} else {
			hd, err = w.heap.pool.Fetch(w.heap.file, id)
		}
		if err != nil {
			return err
		}
		copy(hd.Data(), w.bufs[id])
		hd.Release()
	}
	return nil
}
