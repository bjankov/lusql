package engine

import (
	"context"
	"fmt"

	"lusql/internal/ast"
	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/value"
	"lusql/internal/wal"
)

// assignment is one bound SET item: the column's index and its new value.
type assignment struct {
	pos int
	v   value.Value
}

// update binds s, then updates the rows its WHERE matches (every row
// without WHERE) atomically through the statement log (D-09), returning the
// number of rows matched. Each matched row is planned and logged as soon as
// the scan reaches it; nothing is applied before COMMIT, so the scan sees
// only the rows as they were before the statement and plans each once. Once
// bound it checks ctx before it starts, and commit checks it again before
// COMMIT (D-49). On any error nothing is stored. The caller holds the write lock.
func (e *Engine) update(ctx context.Context, s ast.Update) (int, error) {
	t, heap, err := e.table(s.Table)
	if err != nil {
		return 0, err
	}
	set, err := bindAssignments(t, s.Set)
	if err != nil {
		return 0, err
	}
	var where expr
	if s.Where != nil {
		// Only the table name qualifies columns: UPDATE has no alias.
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
		for _, a := range set {
			row[a.pos] = a.v
		}
		change, err := batch.PlanUpdate(cols, rid, row)
		if err != nil {
			return 0, e.abort(batch, storageErr(err))
		}
		if err := checkKeys(ixs, row); err != nil {
			return 0, e.abort(batch, err)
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

// bindAssignments binds the SET list of an UPDATE on t left to right, each
// item fully before the next: its column exists, no earlier item assigned
// it (in any case), and its value fits the column (NULL fits every column).
// The first failing check is returned.
func bindAssignments(t catalog.Table, items []ast.Assignment) ([]assignment, error) {
	set := make([]assignment, len(items))
	seen := make([]bool, len(t.Columns))
	for i, item := range items {
		idx, err := t.ColumnIndex(item.Column)
		if err != nil {
			return nil, &dberr.BindError{Msg: fmt.Sprintf("column %q does not exist", item.Column)}
		}
		col := t.Columns[idx]
		if seen[idx] {
			return nil, &dberr.BindError{Msg: fmt.Sprintf("column %q specified more than once", col.Name)}
		}
		seen[idx] = true
		if err := checkFits(col, item.Value); err != nil {
			return nil, err
		}
		set[i] = assignment{pos: idx, v: item.Value}
	}
	return set, nil
}
