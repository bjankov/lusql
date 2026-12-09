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

// selectRows binds s, then runs it as Project → Sort → Filter → access:
// the Sort only when s has ORDER BY keys, so ORDER BY sorts only the rows
// that pass. A single-table SELECT whose WHERE has a conjunct an index
// serves reads through an IndexScan, with the other conjuncts in the Filter
// (none: no Filter); otherwise the Filter holds the whole WHERE, when there
// is one, over planJoins' left-deep tree over the tables ordered by row
// count (Phase 5 conventions). The caller holds the read lock.
func (e *Engine) selectRows(s ast.Select) Result {
	b, err := e.bindSelect(s)
	if err != nil {
		return Result{Tag: TagSelect, Err: err}
	}
	input, err := e.rowSource(s, b)
	if err != nil {
		return Result{Tag: TagSelect, Err: err}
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

// rowSource is the operator below Sort and Project that yields the rows of
// the bound SELECT s passing its WHERE: an IndexScan under a Filter of the
// remaining conjuncts when chooseAccess picks an index, else the join tree
// under a Filter of the whole WHERE.
func (e *Engine) rowSource(s ast.Select, b boundSelect) (operator, error) {
	a, err := e.chooseAccess(s, b)
	if err != nil {
		return nil, err
	}
	if a == nil {
		tree, err := e.planJoins(s, b)
		if err != nil {
			return nil, err
		}
		input := tree.operator(b)
		if b.where != nil {
			input = &filter{input: input, cond: b.where}
		}
		return input, nil
	}
	path, err := pathOf(a)
	if err != nil {
		return nil, err
	}
	bt := b.tables[0]
	var input operator = &indexScan{heap: bt.heap, cols: kinds(bt.table), path: path}
	if len(a.rest) == 0 {
		return input, nil
	}
	// TRUE ANDed with the remaining conjuncts in written order is, under
	// three-valued logic, the same as the conjuncts ANDed.
	var cond expr = litExpr{v: value.Bool(true)}
	for _, c := range a.rest {
		bound, _, err := bindExpr(b.scope, c)
		if err != nil {
			return nil, err
		}
		cond = andExpr{left: cond, right: bound}
	}
	return &filter{input: input, cond: cond}, nil
}
