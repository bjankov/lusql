package engine

import (
	"fmt"

	"lusql/internal/dberr"
	"lusql/internal/storage"
)

// commit ends a statement whose changes are all planned and logged (D-09
// steps 3 and 4): it commits the log and the batch, then applies each
// committed record, read back from the log, to heap, and truncates the log.
// Rows are applied only from the log's records, never from values held in
// memory. Each applied change updates the heap's row count: an insert adds
// 1, a delete subtracts 1, an update leaves it. The caller holds the write
// lock.
func (e *Engine) commit(heap *storage.Heap, batch *storage.Batch) error {
	if err := e.log.Commit(); err != nil {
		return e.abort(batch, err)
	}
	if err := batch.Commit(); err != nil {
		return storageErr(err)
	}
	cur, err := e.log.Committed()
	if err != nil {
		return err
	}
	for {
		rec, ok, err := cur.Next()
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		if rec.File != heap.File() {
			return &dberr.ExecError{Msg: fmt.Sprintf("log record for file %d, statement heap is file %d", rec.File, heap.File())}
		}
		change, err := storage.DecodeChange(rec.Data)
		if err != nil {
			return storageErr(err)
		}
		if err := heap.Apply(change); err != nil {
			return storageErr(err)
		}
		if err := e.countChange(heap.File(), change.Kind()); err != nil {
			return err
		}
	}
	return e.log.Truncate()
}

// countChange updates file's row count for one applied change of kind k.
func (e *Engine) countChange(file storage.FileID, k storage.ChangeKind) error {
	switch k {
	case storage.ChangeInsert:
		e.counts[file]++
	case storage.ChangeDelete:
		e.counts[file]--
	case storage.ChangeUpdate:
	default:
		return &dberr.ExecError{Msg: fmt.Sprintf("count: unhandled change kind %v", k)}
	}
	return nil
}
