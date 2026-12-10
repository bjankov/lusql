package engine

import (
	"context"
	"fmt"

	"lusql/internal/ast"
	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
	"lusql/internal/wal"
)

// insert binds s and inserts its rows atomically through the statement log
// (D-09), returning the number of rows inserted. Binding checks the table,
// then the column list left to right, then each row in order: its count,
// then its values left to right, then its size as the batch plans it, then
// its keys against the table's indexes. Once every row is bound and planned
// it checks ctx before it starts (D-49); then each planned change is logged
// in order, and commit checks ctx again before COMMIT. On any error nothing
// is stored. The caller holds the write lock.
func (e *Engine) insert(ctx context.Context, s ast.Insert) (int, error) {
	t, heap, err := e.table(s.Table)
	if err != nil {
		return 0, err
	}
	positions, err := insertPositions(t, s.Columns)
	if err != nil {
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
	changes := make([]storage.Change, len(s.Rows))
	for i, vals := range s.Rows {
		row, err := bindRow(t, positions, i+1, vals)
		if err != nil {
			return 0, e.abort(batch, err)
		}
		change, err := batch.PlanInsert(cols, row)
		if err != nil {
			return 0, e.abort(batch, storageErr(err))
		}
		if err := checkKeys(ixs, row); err != nil {
			return 0, e.abort(batch, err)
		}
		changes[i] = change
	}
	if err := cancelled(ctx); err != nil {
		return 0, e.abort(batch, err)
	}
	for _, change := range changes {
		if err := e.log.Append(wal.Record{File: heap.File(), Table: t.Name, Data: change.Encode()}); err != nil {
			return 0, e.abort(batch, err)
		}
	}
	if err := e.commit(ctx, heap, batch, cols, ixs); err != nil {
		return 0, err
	}
	return len(s.Rows), nil
}

// insertPositions returns, for each value position of a row, the index of
// the table column it goes to: the columns in declared order without a list,
// else the listed columns in list order. An unknown or repeated column
// yields a *dberr.BindError.
func insertPositions(t catalog.Table, names []string) ([]int, error) {
	if len(names) == 0 {
		positions := make([]int, len(t.Columns))
		for i := range positions {
			positions[i] = i
		}
		return positions, nil
	}
	positions := make([]int, len(names))
	seen := make([]bool, len(t.Columns))
	for i, name := range names {
		idx, err := t.ColumnIndex(name)
		if err != nil {
			return nil, &dberr.BindError{Msg: fmt.Sprintf("column %q does not exist", name)}
		}
		if seen[idx] {
			return nil, &dberr.BindError{Msg: fmt.Sprintf("column %q specified more than once", t.Columns[idx].Name)}
		}
		seen[idx] = true
		positions[i] = idx
	}
	return positions, nil
}

// bindRow builds row number k (from 1) of an INSERT as a full table row:
// each value goes to the column at its position and every other column is
// NULL. A count other than len(positions) yields a *dberr.BindError, and a
// non-NULL value of another kind than its column a *dberr.TypeError.
func bindRow(t catalog.Table, positions []int, k int, vals []value.Value) ([]value.Value, error) {
	if len(vals) != len(positions) {
		return nil, &dberr.BindError{Msg: fmt.Sprintf("INSERT row %d has %d values, expected %d", k, len(vals), len(positions))}
	}
	row := make([]value.Value, len(t.Columns))
	for i, v := range vals {
		if err := checkFits(t.Columns[positions[i]], v); err != nil {
			return nil, err
		}
		row[positions[i]] = v
	}
	return row, nil
}

// abort ends a statement that failed before COMMIT (D-09 step 2): the batch
// drops its reservations and the log its uncommitted records, so no page
// changes. It returns cause.
func (e *Engine) abort(batch *storage.Batch, cause error) error {
	batch.Abort()
	if err := e.log.Discard(); err != nil {
		return err
	}
	return cause
}
