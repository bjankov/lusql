package storage

// Delete tombstones the row at rid (D-17); a forwarded row's data slot is
// freed with it, and its overflow pages become free pages (D-22). Every other
// row keeps its RID, and a later Insert may reuse the slots; removing the
// row's index entries before that is the caller's job. A page or slot that
// doesn't exist, a row that is already deleted, or a slot holding a forwarded
// row's data yields a *dberr.ExecError and changes nothing, as does a Delete
// while the heap has a batch. It is a one-change batch: Begin, PlanDelete,
// Commit and Apply.
func (h *Heap) Delete(rid RID) error {
	_, err := h.direct("delete", func(b *Batch) (Change, error) {
		return b.PlanDelete(rid)
	})
	return err
}
