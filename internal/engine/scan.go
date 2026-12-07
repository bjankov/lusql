package engine

import (
	"lusql/internal/ast"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// seqScan is the Volcano operator over a heap (D-08): every row, read with
// the catalog's current column kinds, so rows written before an ALTER are
// padded with NULL (D-18). Open may be called again after Close.
type seqScan struct {
	heap *storage.Heap
	cols []value.Kind
	cur  *storage.HeapCursor
}

// Open starts the scan at the heap's first row.
func (s *seqScan) Open() {
	s.cur = s.heap.Scan(s.cols)
}

// Next returns the next row, or ok == false once every row was returned.
func (s *seqScan) Next() ([]value.Value, bool, error) {
	_, row, ok, err := s.cur.Next()
	if err != nil {
		return nil, false, storageErr(err)
	}
	return row, ok, nil
}

// Close ends the scan.
func (s *seqScan) Close() {
	s.cur.Close()
}

// selectStar runs SELECT * FROM <table>: a seqScan over the table's heap,
// with the column names in declared order. Any other SELECT shape is a later
// step's. The caller holds the read lock.
func (e *Engine) selectStar(s ast.Select) Result {
	if !s.Star || s.From.Alias != "" || len(s.Joins) > 0 || s.Where != nil || len(s.OrderBy) > 0 {
		return Result{Tag: TagSelect, Err: notSupported("this SELECT")}
	}
	t, heap, err := e.table(s.From.Name)
	if err != nil {
		return Result{Tag: TagSelect, Err: err}
	}
	names := make([]string, len(t.Columns))
	for i, col := range t.Columns {
		names[i] = col.Name
	}
	scan := &seqScan{heap: heap, cols: kinds(t)}
	scan.Open()
	defer scan.Close()
	rows := [][]value.Value{}
	for {
		row, ok, err := scan.Next()
		if err != nil {
			return Result{Tag: TagSelect, Err: err}
		}
		if !ok {
			break
		}
		rows = append(rows, row)
	}
	return Result{Tag: TagSelect, Columns: names, Rows: rows, Count: len(rows)}
}
