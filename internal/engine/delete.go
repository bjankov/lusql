package engine

import (
	"context"

	"lusql/internal/ast"
	"lusql/internal/wal"
)

// deleteRows binds s, then deletes the rows its WHERE matches (every row
// without WHERE) atomically through the statement log (D-09), returning the
// number of rows matched. Each matched row is planned and logged as soon as
// the scan reaches it; nothing is applied before COMMIT. Once bound it
// checks ctx before it starts, and commit checks it again before COMMIT
// (D-49). On any error
// nothing is deleted. The caller holds the write lock.
func (e *Engine) deleteRows(ctx context.Context, s ast.Delete) (int, error) {
	t, heap, err := e.table(s.Table)
	if err != nil {
		return 0, err
	}
	var where expr
	if s.Where != nil {
		// Only the table name qualifies columns: DELETE has no alias.
		where, err = bindWhere(singleScope(t, s.Table), s.Where)
		if err != nil {
			return 0, err
		}
	}
	if err := cancelled(ctx); err != nil {
		return 0, err
	}
	cols := kinds(t)
	ixs, err := e.tableIndexes(t)
	if err != nil {
		return 0, err
	}
	batch, err := heap.Begin()
	if err != nil {
		return 0, storageErr(err)
	}
	cur := heap.Scan(cols)
	defer cur.Close()
	n := 0
	for {
		rid, row, ok, err := cur.Next()
		if err != nil {
			return 0, e.abort(batch, storageErr(err))
		}
		if !ok {
			break
		}
		if where != nil {
			match, err := matches(where, row)
			if err != nil {
				return 0, e.abort(batch, err)
			}
			if !match {
				continue
			}
		}
		change, err := batch.PlanDelete(rid)
		if err != nil {
			return 0, e.abort(batch, storageErr(err))
		}
		if err := e.log.Append(wal.Record{File: heap.File(), Table: t.Name, Data: change.Encode()}); err != nil {
			return 0, e.abort(batch, err)
		}
		n++
	}
	if err := e.commit(ctx, heap, batch, cols, ixs); err != nil {
		return 0, err
	}
	return n, nil
}
