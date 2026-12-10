package engine

import (
	"context"
	"fmt"

	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// commit ends a statement whose changes are all planned and logged (D-09
// steps 3 and 4): it commits the log and the batch, then applies each
// committed record, read back from the log, at its LSN to heap and to ixs,
// the table's indexes, forces the heap's file (D-27) and truncates the log.
// Rows are applied only from the log's records, never from values held in
// memory. cols are the table's column kinds. The hook is called at each
// crash point; its error, or any error from COMMIT on, stops the engine
// (D-29). After the appended point and before COMMIT it checks ctx: done
// then, the statement is aborted and changes nothing (D-49, D-09 step 2);
// from COMMIT on it runs to completion. The caller holds the write lock.
func (e *Engine) commit(ctx context.Context, heap *storage.Heap, batch *storage.Batch, cols []value.Kind, ixs []tableIndex) error {
	if err := e.point(pointAppended); err != nil {
		return e.stop(err)
	}
	if err := cancelled(ctx); err != nil {
		return e.abort(batch, err)
	}
	if err := e.log.Commit(); err != nil {
		return e.stop(err)
	}
	if err := e.point(pointCommitted); err != nil {
		return e.stop(err)
	}
	if err := batch.Commit(); err != nil {
		return e.stop(err)
	}
	cur, err := e.log.Committed()
	if err != nil {
		return e.stop(err)
	}
	for {
		rec, ok, err := cur.Next()
		if err != nil {
			return e.stop(err)
		}
		if !ok {
			break
		}
		if rec.File != heap.File() {
			return e.stop(&dberr.ExecError{Msg: fmt.Sprintf("log record for file %d, statement heap is file %d", rec.File, heap.File())})
		}
		change, err := storage.DecodeChange(rec.Data)
		if err != nil {
			return e.stop(storageErr(err))
		}
		if err := e.apply(heap, cols, ixs, change, rec.LSN); err != nil {
			return e.stop(err)
		}
		if err := e.point(pointApplied); err != nil {
			return e.stop(err)
		}
	}
	if err := e.pool.FlushFile(heap.File()); err != nil {
		return e.stop(storageErr(err))
	}
	if err := e.point(pointFlushed); err != nil {
		return e.stop(err)
	}
	if err := e.log.Truncate(); err != nil {
		return e.stop(err)
	}
	if err := e.point(pointTruncated); err != nil {
		return e.stop(err)
	}
	return nil
}

// apply makes one committed change to heap, its row count and ixs. Entries
// hold the row's home RID, which a forwarding update keeps (D-16). The old
// row's entries are removed before the heap changes, so they are gone
// before its slot can be reused (D-17); the new row's entries are added
// from the row as applied. An insert adds 1 to the row count, a delete
// subtracts 1, an update leaves it. lsn is the change's log position.
func (e *Engine) apply(heap *storage.Heap, cols []value.Kind, ixs []tableIndex, change storage.Change, lsn uint64) error {
	rid := change.RID()
	switch change.Kind() {
	case storage.ChangeInsert:
		if err := applyHeap(heap, change, lsn); err != nil {
			return err
		}
		e.counts[heap.File()]++
		return indexRow(heap, cols, ixs, rid)
	case storage.ChangeUpdate:
		if err := unindexRow(heap, cols, ixs, rid); err != nil {
			return err
		}
		if err := applyHeap(heap, change, lsn); err != nil {
			return err
		}
		return indexRow(heap, cols, ixs, rid)
	case storage.ChangeDelete:
		if err := unindexRow(heap, cols, ixs, rid); err != nil {
			return err
		}
		if err := applyHeap(heap, change, lsn); err != nil {
			return err
		}
		e.counts[heap.File()]--
		return nil
	default:
		return &dberr.ExecError{Msg: fmt.Sprintf("apply: unhandled change kind %v", change.Kind())}
	}
}

// applyHeap applies change, logged at lsn, to heap: the one heap apply of
// both a live statement and replay (D-28). A file log's records carry LSNs
// from 1 and are applied with ApplyAt, stamping each page's pageLSN; a
// memory log's records carry LSN 0, which no page records, so they are
// applied with Apply.
func applyHeap(heap *storage.Heap, change storage.Change, lsn uint64) error {
	var err error
	if lsn == 0 {
		err = heap.Apply(change)
	} else {
		err = heap.ApplyAt(change, lsn)
	}
	if err != nil {
		return storageErr(err)
	}
	return nil
}

// unindexRow removes the entries of heap's row at rid from ixs; a NULL has
// none (D-38).
func unindexRow(heap *storage.Heap, cols []value.Kind, ixs []tableIndex, rid storage.RID) error {
	row, err := heap.Get(cols, rid)
	if err != nil {
		return storageErr(err)
	}
	for _, ix := range ixs {
		if v := row[ix.pos]; v.Kind != value.KindNull {
			if err := ix.st.remove(v, rid); err != nil {
				return storageErr(err)
			}
		}
	}
	return nil
}

// indexRow adds the entries of heap's row at rid to ixs; a NULL has none
// (D-38).
func indexRow(heap *storage.Heap, cols []value.Kind, ixs []tableIndex, rid storage.RID) error {
	row, err := heap.Get(cols, rid)
	if err != nil {
		return storageErr(err)
	}
	for _, ix := range ixs {
		if v := row[ix.pos]; v.Kind != value.KindNull {
			if err := ix.st.insert(v, rid); err != nil {
				return storageErr(err)
			}
		}
	}
	return nil
}
