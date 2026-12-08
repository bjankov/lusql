package engine

import (
	"fmt"
	"strings"

	"lusql/internal/ast"
	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/index"
	"lusql/internal/value"
)

// access is the index access path of a single-table SELECT (D-12, Phase 6
// conventions): the index it reads, the conjuncts the scan serves, in
// written order, and the conjuncts left for the Filter, in written order.
type access struct {
	def    catalog.Index
	st     structure
	served []usable
	rest   []ast.Expr
}

// usable is a WHERE conjunct an index can serve, normalised to column
// first: `column op lit`, or `column BETWEEN lit AND high` when between is
// set. Neither literal is NULL.
type usable struct {
	pos     int
	op      ast.CmpOp
	between bool
	lit     value.Value
	high    value.Value
}

// conjuncts splits e at its top-level ANDs, in written order. An AND inside
// parentheses is top level too, since parentheses only shape the tree.
func conjuncts(e ast.Expr) []ast.Expr {
	if a, ok := e.(ast.And); ok {
		return append(conjuncts(a.Left), conjuncts(a.Right)...)
	}
	return []ast.Expr{e}
}

// chooseAccess picks the index access path of the bound single-table SELECT
// s, or returns nil when no conjunct of its WHERE is usable with an index of
// the table, so the SELECT scans. The choice is rule-based (D-12): an `=` on
// a hash-indexed column, else an `=` on a B+ tree-indexed column, else a
// range on a B+ tree-indexed column; ties go to the conjunct written first,
// and among indexes of one kind on the column the earliest created wins.
// With a range chosen, every usable range conjunct on that column joins the
// scan. It runs after binding, so every conjunct binds. Nothing is read.
func (e *Engine) chooseAccess(s ast.Select, b boundSelect) (*access, error) {
	if s.Where == nil || len(s.Joins) > 0 {
		return nil, nil
	}
	cs := conjuncts(s.Where)
	us := make([]*usable, len(cs))
	for i, c := range cs {
		u, err := usableOf(b.scope, c)
		if err != nil {
			return nil, err
		}
		us[i] = u
	}
	defs, err := e.cat.Indexes(b.tables[0].table.Name)
	if err != nil {
		return nil, err
	}
	tiers := []struct {
		eq     bool
		method catalog.IndexMethod
	}{{true, catalog.IndexHash}, {true, catalog.IndexBTree}, {false, catalog.IndexBTree}}
	for _, tier := range tiers {
		for i, u := range us {
			if u == nil || u.eq() != tier.eq {
				continue
			}
			def, ok, err := firstIndex(b.tables[0].table, defs, u.pos, tier.method)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			st, found := e.indexes[def.Name]
			if !found {
				return nil, &dberr.ExecError{Msg: fmt.Sprintf("index %q has no structure", def.Name)}
			}
			a := &access{def: def, st: st}
			for j, c := range cs {
				if j == i || (!tier.eq && us[j] != nil && us[j].pos == u.pos && !us[j].eq()) {
					a.served = append(a.served, *us[j])
					continue
				}
				a.rest = append(a.rest, c)
			}
			return a, nil
		}
	}
	return nil, nil
}

// eq reports whether u is an `=`.
func (u usable) eq() bool {
	return !u.between && u.op == ast.OpEq
}

// firstIndex is the earliest created index of method in defs on the column
// at pos of t.
func firstIndex(t catalog.Table, defs []catalog.Index, pos int, method catalog.IndexMethod) (catalog.Index, bool, error) {
	for _, def := range defs {
		p, err := t.ColumnIndex(def.Column)
		if err != nil {
			return catalog.Index{}, false, err
		}
		if p == pos && def.Method == method {
			return def, true, nil
		}
	}
	return catalog.Index{}, false, nil
}

// usableOf returns c normalised to column first when an index can serve it:
// `column op literal` or `literal op column` with op one of =, <, <=, >, >=,
// or `column BETWEEN literal AND literal`, no literal NULL. Anything else is
// nil.
func usableOf(sc scope, c ast.Expr) (*usable, error) {
	switch n := c.(type) {
	case ast.Compare:
		if n.Op == ast.OpNe {
			return nil, nil
		}
		col, colOK := n.Left.(ast.ColumnRef)
		lit, litOK := n.Right.(ast.Literal)
		op := n.Op
		if !colOK {
			col, colOK = n.Right.(ast.ColumnRef)
			lit, litOK = n.Left.(ast.Literal)
			flipped, err := flipOp(op)
			if err != nil {
				return nil, err
			}
			op = flipped
		}
		if !colOK || !litOK || lit.Value.Kind == value.KindNull {
			return nil, nil
		}
		pos, _, err := bindColumn(sc, col)
		if err != nil {
			return nil, err
		}
		return &usable{pos: pos, op: op, lit: lit.Value}, nil
	case ast.Between:
		col, colOK := n.Expr.(ast.ColumnRef)
		low, lowOK := n.Low.(ast.Literal)
		high, highOK := n.High.(ast.Literal)
		if !colOK || !lowOK || !highOK || low.Value.Kind == value.KindNull || high.Value.Kind == value.KindNull {
			return nil, nil
		}
		pos, _, err := bindColumn(sc, col)
		if err != nil {
			return nil, err
		}
		return &usable{pos: pos, between: true, lit: low.Value, high: high.Value}, nil
	case ast.ColumnRef, ast.Literal, ast.And, ast.Or, ast.IsNull:
		return nil, nil
	default:
		panic(fmt.Sprintf("unhandled node %T", n))
	}
}

// flipOp is the operator op becomes when its operands swap sides.
func flipOp(op ast.CmpOp) (ast.CmpOp, error) {
	switch op {
	case ast.OpEq, ast.OpNe:
		return op, nil
	case ast.OpLt:
		return ast.OpGt, nil
	case ast.OpLe:
		return ast.OpGe, nil
	case ast.OpGt:
		return ast.OpLt, nil
	case ast.OpGe:
		return ast.OpLe, nil
	default:
		return 0, fmt.Errorf("plan: unhandled comparison operator %v", op)
	}
}

// bounds is the tightest range the served conjuncts allow: the greatest
// lower and the least upper bound, a strict bound beating an inclusive one
// at an equal value. An `=` is both bounds, inclusive; BETWEEN is a lower and
// an upper one, both inclusive.
func (a *access) bounds() (index.Bound, index.Bound, error) {
	var lo, hi index.Bound
	for _, u := range a.served {
		var lower, upper []index.Bound
		switch {
		case u.between:
			lower = []index.Bound{{Value: u.lit, Inclusive: true}}
			upper = []index.Bound{{Value: u.high, Inclusive: true}}
		case u.op == ast.OpEq:
			lower = []index.Bound{{Value: u.lit, Inclusive: true}}
			upper = lower
		case u.op == ast.OpGt, u.op == ast.OpGe:
			lower = []index.Bound{{Value: u.lit, Inclusive: u.op == ast.OpGe}}
		case u.op == ast.OpLt, u.op == ast.OpLe:
			upper = []index.Bound{{Value: u.lit, Inclusive: u.op == ast.OpLe}}
		default:
			return lo, hi, fmt.Errorf("plan: unhandled comparison operator %v", u.op)
		}
		var err error
		for _, b := range lower {
			if lo, err = tighter(lo, b, 1); err != nil {
				return lo, hi, err
			}
		}
		for _, b := range upper {
			if hi, err = tighter(hi, b, -1); err != nil {
				return lo, hi, err
			}
		}
	}
	return lo, hi, nil
}

// tighter returns the tighter of the bound cur (unbounded when NULL) and b:
// the one whose value lies further in direction dir (1 for a lower bound,
// -1 for an upper one), or the strict one when their values are equal.
func tighter(cur, b index.Bound, dir int) (index.Bound, error) {
	if cur.Value.Kind == value.KindNull {
		return b, nil
	}
	c, err := value.Compare(b.Value, cur.Value)
	if err != nil {
		return cur, err
	}
	if c == dir || (c == 0 && !b.Inclusive) {
		return b, nil
	}
	return cur, nil
}

// line is the `.plan` line of the IndexScan of ref: `IndexScan <table>[
// <alias>] USING <index> (HASH|BTREE): <condition>`, the served conjuncts
// printed column first in written order, joined by AND.
func (a *access) line(ref ast.TableRef, sc scope) (string, error) {
	conds := make([]string, len(a.served))
	for i, u := range a.served {
		lit, err := formatLiteral(u.lit)
		if err != nil {
			return "", err
		}
		if u.between {
			high, err := formatLiteral(u.high)
			if err != nil {
				return "", err
			}
			conds[i] = columnName(sc, u.pos) + " BETWEEN " + lit + " AND " + high
			continue
		}
		op, err := formatCmpOp(u.op)
		if err != nil {
			return "", err
		}
		conds[i] = columnName(sc, u.pos) + " " + op + " " + lit
	}
	return "IndexScan " + tableLabel(ref) + " USING " + a.def.Name + " (" + a.def.Method.String() + "): " + strings.Join(conds, " AND "), nil
}
