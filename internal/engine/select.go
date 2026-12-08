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

// selectRows binds s, then runs it as Project → Sort → Filter → join tree:
// the Filter only when s has WHERE, the Sort only when it has ORDER BY keys,
// so ORDER BY sorts only the rows that pass. The join tree is left-deep in
// written order: the FROM table's SeqScan, then for each JOIN a
// NestedLoopJoin of the tree so far with that table's SeqScan under its ON
// (Phase 5 conventions). The caller holds the read lock.
func (e *Engine) selectRows(s ast.Select) Result {
	b, err := e.bindSelect(s)
	if err != nil {
		return Result{Tag: TagSelect, Err: err}
	}
	first := b.tables[0]
	var input operator = &seqScan{heap: first.heap, cols: kinds(first.table)}
	for _, bt := range b.tables[1:] {
		inner := &seqScan{heap: bt.heap, cols: kinds(bt.table)}
		input = &nestedLoopJoin{outer: input, inner: inner, on: bt.on}
	}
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
