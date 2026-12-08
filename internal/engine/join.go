package engine

import (
	"fmt"
	"sort"

	"lusql/internal/dberr"
	"lusql/internal/value"
)

// nestedLoopJoin is the Volcano NestedLoopJoin operator (D-08, D-10): for
// each outer row it re-opens inner and reads it whole, never buffering its
// rows, and returns the combined row for which on is TRUE; FALSE and
// UNKNOWN pairs are dropped. A combined row is width values wide, laid out
// in FROM/JOIN written order whatever the physical order (D-11): the outer
// row is copied in at outerAt and the inner row at innerAt, and the slots
// of tables not yet joined are never read.
type nestedLoopJoin struct {
	outer, inner     operator
	on               expr
	outerAt, innerAt int
	width            int
	row              []value.Value // the outer row being paired
	innerOpen        bool
}

// Open opens the outer input; the inner one is opened per outer row.
func (j *nestedLoopJoin) Open() {
	j.outer.Open()
	j.innerOpen = false
}

// Next returns the next combined row whose ON is TRUE, or ok == false once
// every outer row has been paired with every inner row.
func (j *nestedLoopJoin) Next() ([]value.Value, bool, error) {
	for {
		if !j.innerOpen {
			row, ok, err := j.outer.Next()
			if err != nil || !ok {
				return nil, ok, err
			}
			j.row = row
			j.inner.Open()
			j.innerOpen = true
		}
		in, ok, err := j.inner.Next()
		if err != nil {
			return nil, false, err
		}
		if !ok {
			j.inner.Close()
			j.innerOpen = false
			continue
		}
		combined := make([]value.Value, j.width)
		copy(combined[j.outerAt:], j.row)
		copy(combined[j.innerAt:], in)
		match, err := matches(j.on, combined)
		if err != nil {
			return nil, false, err
		}
		if match {
			return combined, true, nil
		}
	}
}

// Close closes the inner input if it is open, then the outer one.
func (j *nestedLoopJoin) Close() {
	if j.innerOpen {
		j.inner.Close()
	}
	j.outer.Close()
}

// joinTree is the physical shape of a SELECT (D-11, Phase 5 conventions):
// a left-deep tree over the tables in order, whose join k (1 ≤ k <
// len(order)) has the tree over order[:k] as its outer child and the
// SeqScan of order[k] as its inner child, and evaluates the ONs of the
// JOINs listed in ons[k].
type joinTree struct {
	order []int   // written indices of the tables, outermost first
	ons   [][]int // ons[k]: written indices of the tables whose JOIN's ON join k evaluates, in written order
}

// planJoins orders b's tables by their current row counts (D-13),
// descending, keeping the written order for equal counts, and places each
// ON at the lowest join where every table it references is present; an ON
// that references no table, or only the outermost one, goes to join 1.
// Nothing is read. The caller holds the read lock.
func (e *Engine) planJoins(b boundSelect) (joinTree, error) {
	n := len(b.tables)
	counts := make([]int, n)
	order := make([]int, n)
	for i, bt := range b.tables {
		c, ok := e.counts[bt.heap.File()]
		if !ok {
			return joinTree{}, &dberr.ExecError{Msg: fmt.Sprintf("table %q has no row count", bt.table.Name)}
		}
		counts[i] = c
		order[i] = i
	}
	sort.SliceStable(order, func(x, y int) bool { return counts[order[x]] > counts[order[y]] })
	rank := make([]int, n)
	for r, t := range order {
		rank[t] = r
	}
	ons := make([][]int, n)
	for j := 1; j < n; j++ {
		positions, err := columnsOf(b.tables[j].on, nil)
		if err != nil {
			return joinTree{}, err
		}
		at := 1
		for _, pos := range positions {
			at = max(at, rank[tableAt(b.scope, pos)])
		}
		ons[at] = append(ons[at], j)
	}
	return joinTree{order: order, ons: ons}, nil
}

// operator builds t's Volcano tree over b's heaps. Each join's condition is
// TRUE ANDed with its ONs in written order, which under three-valued logic
// is the same as the ONs ANDed.
func (t joinTree) operator(b boundSelect) operator {
	last := b.scope[len(b.scope)-1]
	width := last.offset + len(last.table.Columns)
	first := t.order[0]
	var input operator = scanOf(b.tables[first])
	outerAt := b.scope[first].offset
	for k := 1; k < len(t.order); k++ {
		inner := t.order[k]
		var on expr = litExpr{v: value.Bool(true)}
		for _, j := range t.ons[k] {
			on = andExpr{left: on, right: b.tables[j].on}
		}
		input = &nestedLoopJoin{
			outer:   input,
			inner:   scanOf(b.tables[inner]),
			on:      on,
			outerAt: outerAt,
			innerAt: b.scope[inner].offset,
			width:   width,
		}
		outerAt = 0
	}
	return input
}

// scanOf is a SeqScan of bt's heap.
func scanOf(bt boundTable) *seqScan {
	return &seqScan{heap: bt.heap, cols: kinds(bt.table)}
}

// columnsOf appends to into the combined-row position of every column e
// reads, left to right.
func columnsOf(e expr, into []int) ([]int, error) {
	switch n := e.(type) {
	case colExpr:
		return append(into, n.pos), nil
	case litExpr:
		return into, nil
	case cmpExpr:
		return columnsOfPair(into, n.left, n.right)
	case andExpr:
		return columnsOfPair(into, n.left, n.right)
	case orExpr:
		return columnsOfPair(into, n.left, n.right)
	case isNullExpr:
		return columnsOf(n.e, into)
	default:
		return nil, fmt.Errorf("plan: unhandled expression %T", e)
	}
}

// columnsOfPair appends the columns of a, then of b.
func columnsOfPair(into []int, a, b expr) ([]int, error) {
	into, err := columnsOf(a, into)
	if err != nil {
		return nil, err
	}
	return columnsOf(b, into)
}
