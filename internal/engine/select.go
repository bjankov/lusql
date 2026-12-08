package engine

import (
	"lusql/internal/ast"
	"lusql/internal/value"
)

// project is the Volcano operator that maps each row of its input to the
// values at positions, in that order (D-08). A position may repeat.
type project struct {
	input     operator
	positions []int
}

// Open opens the input.
func (p *project) Open() {
	p.input.Open()
}

// Next returns the next input row, projected, or ok == false at the end.
func (p *project) Next() ([]value.Value, bool, error) {
	row, ok, err := p.input.Next()
	if err != nil || !ok {
		return nil, ok, err
	}
	out := make([]value.Value, len(p.positions))
	for i, pos := range p.positions {
		out[i] = row[pos]
	}
	return out, true, nil
}

// Close closes the input.
func (p *project) Close() {
	p.input.Close()
}

// selectRows binds s, then runs it as SeqScan → Filter → Sort → Project:
// the Filter only when s has WHERE, the Sort only when it has ORDER BY keys,
// so ORDER BY sorts only the rows that pass. The caller holds the read lock.
func (e *Engine) selectRows(s ast.Select) Result {
	b, err := e.bindSelect(s)
	if err != nil {
		return Result{Tag: TagSelect, Err: err}
	}
	var input operator = &seqScan{heap: b.heap, cols: kinds(b.table)}
	if b.where != nil {
		input = &filter{input: input, cond: b.where}
	}
	if len(b.keys) > 0 {
		input = &sortOp{input: input, keys: b.keys}
	}
	op := &project{input: input, positions: b.positions}
	op.Open()
	defer op.Close()
	rows := [][]value.Value{}
	for {
		row, ok, err := op.Next()
		if err != nil {
			return Result{Tag: TagSelect, Err: err}
		}
		if !ok {
			break
		}
		rows = append(rows, row)
	}
	return Result{Tag: TagSelect, Columns: b.names, Rows: rows, Count: len(rows)}
}
