package storage

import "fmt"

// Delete tombstones the row at rid (D-17). Every other row keeps its RID, and
// a later Insert may reuse the slot; removing the row's index entries before
// that is the caller's job. A page or slot that doesn't exist, or a row that
// is already deleted, yields a *dberr.ExecError and changes nothing.
func (h *Heap) Delete(rid RID) error {
	err := h.withPage(rid.Page, func(pg SlottedPage) error {
		return pg.Delete(rid.Slot)
	})
	if err != nil {
		return fmt.Errorf("heap delete: %w", err)
	}
	return nil
}
