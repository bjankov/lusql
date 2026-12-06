package storage

import "fmt"

// Delete tombstones the row at rid (D-17); a forwarded row's data slot is
// freed with it, and its overflow pages become free pages (D-22). Every other row keeps its RID, and a later Insert may reuse
// the slots; removing the row's index entries before that is the caller's
// job. A page or slot that doesn't exist, a row that is already deleted, or a
// slot holding a forwarded row's data yields a *dberr.ExecError and changes
// nothing, as does a Delete while a batch is open.
func (h *Heap) Delete(rid RID) error {
	if err := h.writable("delete"); err != nil {
		return err
	}
	loc, _, err := h.resolve(rid)
	if err != nil {
		return fmt.Errorf("heap delete: %w", err)
	}
	if loc != rid {
		if err := h.tombstone(loc); err != nil {
			return err
		}
	}
	if err := h.tombstone(rid); err != nil {
		return err
	}
	ids, err := h.owned(rid)
	if err == nil {
		err = h.release(ids)
	}
	if err != nil {
		return fmt.Errorf("heap delete: %w", err)
	}
	return nil
}

// tombstone deletes the cell at rid.
func (h *Heap) tombstone(rid RID) error {
	err := h.withPage(rid.Page, func(pg SlottedPage) error {
		return pg.Delete(rid.Slot)
	})
	if err != nil {
		return fmt.Errorf("heap delete: %w", err)
	}
	return nil
}
