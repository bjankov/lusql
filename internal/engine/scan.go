package engine

import (
	"context"

	"lusql/internal/storage"
	"lusql/internal/value"
)

// seqScan is the Volcano operator over a heap (D-08): every row, read with
// the catalog's current column kinds, so rows written before an ALTER are
// padded with NULL (D-18). It checks ctx before it returns each row (D-49).
// Open may be called again after Close.
type seqScan struct {
	ctx  context.Context
	heap *storage.Heap
	cols []value.Kind
	cur  *storage.HeapCursor
}

// Open starts the scan at the heap's first row.
func (s *seqScan) Open() {
	s.cur = s.heap.Scan(s.cols)
}

// Next returns the next row, or ok == false once every row was returned; the
// cancelled error instead of a row once ctx is done.
func (s *seqScan) Next() ([]value.Value, bool, error) {
	_, row, ok, err := s.cur.Next()
	if err != nil || !ok {
		return nil, false, storageErr(err)
	}
	if err := cancelled(s.ctx); err != nil {
		return nil, false, err
	}
	return row, true, nil
}

// Close ends the scan.
func (s *seqScan) Close() {
	s.cur.Close()
}
