package engine

import (
	"context"
	"fmt"
	"sort"

	"lusql/internal/ast"
	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/value"
)

// nestedLoopJoin is the Volcano NestedLoopJoin operator (D-08, D-10): for
// each outer row it re-opens inner and reads it whole, never buffering its
// rows, and returns the combined row for which on is TRUE; FALSE and
// UNKNOWN pairs are dropped. A combined row is width values wide, laid out
// in FROM/JOIN written order whatever the physical order (D-11): the outer
// row is copied in at outerAt and the inner row at innerAt, and the slots
// of tables not yet joined are never read. With a probe, the inner input
// is an IndexScan re-aimed at each outer row's key before it is opened.
type nestedLoopJoin struct {
	outer, inner     operator
	on               expr
	probe            *probe
	outerAt, innerAt int
	width            int
	row              []value.Value // the outer row being paired
	innerOpen        bool
}

// probe aims an index nested loop's inner IndexScan at the inner rows whose
// indexed column, at pos of the inner row, equals the outer row's value at
// at.
type probe struct {
	scan *indexScan
	st   structure
	pos  int
	at   int
}

// aim points the scan at the inner rows matching outer and reports whether
// any can match: none can when the outer value is NULL, since NULL equals
// nothing.
func (p *probe) aim(outer []value.Value) bool {
	key := outer[p.at]
	if key.Kind == value.KindNull {
		return false
	}
	p.scan.path = hashLookup{st: p.st, pos: p.pos, key: key}
	return true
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
			if j.probe != nil && !j.probe.aim(row) {
				continue
			}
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

// joinTree is the physical shape of a SELECT (D-11, Phase 5 and 6
// conventions): a left-deep tree over the tables in order, whose join k
// (1 ≤ k < len(order)) has the tree over order[:k] as its outer child and
// order[k] as its inner child, read through seeks[k] when that is set and
// by a SeqScan otherwise, and evaluates conds[k].
type joinTree struct {
	order []int        // written indices of the tables, outermost first
	conds [][]joinCond // conds[k]: the conjuncts join k evaluates, in written order
	seeks []*seek      // seeks[k]: the index lookup of join k's inner side, or nil
}

// joinCond is one top-level conjunct of the ON of the JOIN of the table
// written on-th, as written and bound in that ON's scope.
type joinCond struct {
	on    int
	cond  ast.Expr
	bound expr
}

// seek is an index nested loop's inner lookup: the index on the inner
// column at combined-row position inner, probed with the value at outer, a
// column of a table already joined.
type seek struct {
	def          catalog.Index
	st           structure
	inner, outer int
}

// planJoins orders b's tables (Phase 6 conventions, D-11): every table no
// join can reach through an index before every table one can, then by
// current row count (D-13), descending, then in written order. It places
// each ON at the lowest join where every table it references is present; an
// ON that references no table, or only the outermost one, goes to join 1.
// Each join's ONs are split at top-level AND, and chooseSeek may serve one
// conjunct with an index of the inner table. Nothing is read. The caller
// holds the read lock.
func (e *Engine) planJoins(s ast.Select, b boundSelect) (joinTree, error) {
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
	bound := make([][]joinCond, n)
	var all []joinCond
	for j := 1; j < n; j++ {
		for _, c := range conjuncts(s.Joins[j-1].On) {
			be, _, err := bindExpr(b.scope[:j+1], c)
			if err != nil {
				return joinTree{}, err
			}
			bound[j] = append(bound[j], joinCond{on: j, cond: c, bound: be})
		}
		all = append(all, bound[j]...)
	}
	reach, err := e.reachable(b, all)
	if err != nil {
		return joinTree{}, err
	}
	sort.SliceStable(order, func(x, y int) bool {
		tx, ty := order[x], order[y]
		if reach[tx] != reach[ty] {
			return reach[ty]
		}
		return counts[tx] > counts[ty]
	})
	rank := make([]int, n)
	for r, t := range order {
		rank[t] = r
	}
	t := joinTree{order: order, conds: make([][]joinCond, n), seeks: make([]*seek, n)}
	for j := 1; j < n; j++ {
		positions, err := columnsOf(b.tables[j].on, nil)
		if err != nil {
			return joinTree{}, err
		}
		at := 1
		for _, pos := range positions {
			at = max(at, rank[tableAt(b.scope, pos)])
		}
		t.conds[at] = append(t.conds[at], bound[j]...)
	}
	for k := 1; k < n; k++ {
		if err := e.chooseSeek(b, &t, k); err != nil {
			return joinTree{}, err
		}
	}
	return t, nil
}

// reachable reports, per table of b in written order, whether some
// conjunct of conds equates a column of that table that has an index of
// either kind with a column of another table (Phase 6 conventions).
func (e *Engine) reachable(b boundSelect, conds []joinCond) ([]bool, error) {
	reach := make([]bool, len(b.tables))
	for t, bt := range b.tables {
		defs, err := e.cat.Indexes(bt.table.Name)
		if err != nil {
			return nil, err
		}
		for _, c := range conds {
			sk := equiJoin(b.scope, c, t)
			if sk == nil {
				continue
			}
			ok, err := indexed(bt.table, defs, sk.inner-b.scope[t].offset)
			if err != nil {
				return nil, err
			}
			if ok {
				reach[t] = true
				break
			}
		}
	}
	return reach, nil
}

// indexed reports whether the column at pos of t has an index of either
// kind among defs.
func indexed(t catalog.Table, defs []catalog.Index, pos int) (bool, error) {
	for _, method := range []catalog.IndexMethod{catalog.IndexHash, catalog.IndexBTree} {
		_, ok, err := firstIndex(t, defs, pos, method)
		if err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

// chooseSeek makes join k's inner side an index lookup when a conjunct of
// conds[k] equates a column of the inner table that has an index with a
// column of a table already joined (Phase 6 conventions): a hash-indexed
// conjunct first, then a B+ tree-indexed one, ties to the conjunct written
// first, and among indexes of one kind on the column the earliest created.
// The chosen conjunct leaves conds[k]. Nothing is read.
func (e *Engine) chooseSeek(b boundSelect, t *joinTree, k int) error {
	inner := t.order[k]
	bt := b.tables[inner]
	defs, err := e.cat.Indexes(bt.table.Name)
	if err != nil {
		return err
	}
	for _, method := range []catalog.IndexMethod{catalog.IndexHash, catalog.IndexBTree} {
		for i, c := range t.conds[k] {
			sk := equiJoin(b.scope, c, inner)
			if sk == nil {
				continue
			}
			def, ok, err := firstIndex(bt.table, defs, sk.inner-b.scope[inner].offset, method)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			st, found := e.indexes[def.Name]
			if !found {
				return &dberr.ExecError{Msg: fmt.Sprintf("index %q has no structure", def.Name)}
			}
			sk.def, sk.st = def, st
			t.seeks[k] = sk
			t.conds[k] = append(t.conds[k][:i:i], t.conds[k][i+1:]...)
			return nil
		}
	}
	return nil
}

// equiJoin returns c as a seek, its index not yet chosen, when c is
// `T.c = X.d` or `X.d = T.c` with T the table written inner-th and X
// another table; anything else is nil. The ON's placement makes X a table
// already joined.
func equiJoin(sc scope, c joinCond, inner int) *seek {
	cmp, ok := c.bound.(cmpExpr)
	if !ok || cmp.op != ast.OpEq {
		return nil
	}
	l, lok := cmp.left.(colExpr)
	r, rok := cmp.right.(colExpr)
	if !lok || !rok {
		return nil
	}
	if tableAt(sc, r.pos) == inner {
		l, r = r, l
	}
	if tableAt(sc, l.pos) != inner || tableAt(sc, r.pos) == inner {
		return nil
	}
	return &seek{inner: l.pos, outer: r.pos}
}

// operator builds t's Volcano tree over b's heaps, its leaves checking ctx. Each join's condition is
// TRUE ANDed with its conjuncts in written order, which under three-valued
// logic is the same as the conjuncts ANDed.
func (t joinTree) operator(ctx context.Context, b boundSelect) operator {
	last := b.scope[len(b.scope)-1]
	width := last.offset + len(last.table.Columns)
	first := t.order[0]
	var input operator = scanOf(ctx, b.tables[first])
	outerAt := b.scope[first].offset
	for k := 1; k < len(t.order); k++ {
		inner := t.order[k]
		var on expr = litExpr{v: value.Bool(true)}
		for _, c := range t.conds[k] {
			on = andExpr{left: on, right: c.bound}
		}
		j := &nestedLoopJoin{
			outer:   input,
			inner:   scanOf(ctx, b.tables[inner]),
			on:      on,
			outerAt: outerAt,
			innerAt: b.scope[inner].offset,
			width:   width,
		}
		if sk := t.seeks[k]; sk != nil {
			bt := b.tables[inner]
			scan := &indexScan{ctx: ctx, heap: bt.heap, cols: kinds(bt.table)}
			j.inner = scan
			j.probe = &probe{scan: scan, st: sk.st, pos: sk.inner - j.innerAt, at: sk.outer - outerAt}
		}
		input = j
		outerAt = 0
	}
	return input
}

// scanOf is a SeqScan of bt's heap checking ctx.
func scanOf(ctx context.Context, bt boundTable) *seqScan {
	return &seqScan{ctx: ctx, heap: bt.heap, cols: kinds(bt.table)}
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
