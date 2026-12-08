package engine

import (
	"fmt"

	"lusql/internal/ast"
	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/value"
)

// expr is a bound expression: an ast.Expr whose columns are resolved to
// positions in the scanned row. The unexported method seals the set to this
// package. A condition evaluates to a BOOLEAN Value, or to NULL for UNKNOWN.
type expr interface {
	eval(row []value.Value) (value.Value, error)
}

// colExpr is the value at pos in the row.
type colExpr struct{ pos int }

// litExpr is a constant.
type litExpr struct{ v value.Value }

// cmpExpr is left op right; UNKNOWN if either side is NULL.
type cmpExpr struct {
	op          ast.CmpOp
	left, right expr
}

// andExpr is left AND right under three-valued logic.
type andExpr struct{ left, right expr }

// orExpr is left OR right under three-valued logic.
type orExpr struct{ left, right expr }

// isNullExpr is e IS NULL, or e IS NOT NULL when not is set; never UNKNOWN.
type isNullExpr struct {
	e   expr
	not bool
}

// bindExpr resolves e against t, known by scope, depth-first and left to
// right, so the leftmost unknown column is the one reported. BETWEEN becomes
// x >= low AND x <= high (GRAMMAR §3).
func bindExpr(t catalog.Table, scope string, e ast.Expr) (expr, error) {
	switch n := e.(type) {
	case ast.ColumnRef:
		idx, err := bindColumn(t, scope, n)
		if err != nil {
			return nil, err
		}
		return colExpr{pos: idx}, nil
	case ast.Literal:
		return litExpr{v: n.Value}, nil
	case ast.Compare:
		l, r, err := bindPair(t, scope, n.Left, n.Right)
		if err != nil {
			return nil, err
		}
		return cmpExpr{op: n.Op, left: l, right: r}, nil
	case ast.And:
		l, r, err := bindPair(t, scope, n.Left, n.Right)
		if err != nil {
			return nil, err
		}
		return andExpr{left: l, right: r}, nil
	case ast.Or:
		l, r, err := bindPair(t, scope, n.Left, n.Right)
		if err != nil {
			return nil, err
		}
		return orExpr{left: l, right: r}, nil
	case ast.IsNull:
		inner, err := bindExpr(t, scope, n.Expr)
		if err != nil {
			return nil, err
		}
		return isNullExpr{e: inner, not: n.Not}, nil
	case ast.Between:
		x, err := bindExpr(t, scope, n.Expr)
		if err != nil {
			return nil, err
		}
		low, high, err := bindPair(t, scope, n.Low, n.High)
		if err != nil {
			return nil, err
		}
		return andExpr{
			left:  cmpExpr{op: ast.OpGe, left: x, right: low},
			right: cmpExpr{op: ast.OpLe, left: x, right: high},
		}, nil
	default:
		panic(fmt.Sprintf("unhandled node %T", n))
	}
}

// bindPair binds a then b, in that order.
func bindPair(t catalog.Table, scope string, a, b ast.Expr) (expr, expr, error) {
	l, err := bindExpr(t, scope, a)
	if err != nil {
		return nil, nil, err
	}
	r, err := bindExpr(t, scope, b)
	if err != nil {
		return nil, nil, err
	}
	return l, r, nil
}

func (c colExpr) eval(row []value.Value) (value.Value, error) { return row[c.pos], nil }

func (l litExpr) eval([]value.Value) (value.Value, error) { return l.v, nil }

func (c cmpExpr) eval(row []value.Value) (value.Value, error) {
	l, r, err := evalPair(row, c.left, c.right)
	if err != nil {
		return value.Value{}, err
	}
	if l.Kind == value.KindNull || r.Kind == value.KindNull {
		return value.Null(), nil
	}
	cmp, err := value.Compare(l, r)
	if err != nil {
		return value.Value{}, err
	}
	switch c.op {
	case ast.OpEq:
		return value.Bool(cmp == 0), nil
	case ast.OpNe:
		return value.Bool(cmp != 0), nil
	case ast.OpLt:
		return value.Bool(cmp < 0), nil
	case ast.OpLe:
		return value.Bool(cmp <= 0), nil
	case ast.OpGt:
		return value.Bool(cmp > 0), nil
	case ast.OpGe:
		return value.Bool(cmp >= 0), nil
	default:
		return value.Value{}, fmt.Errorf("eval: unhandled comparison operator %v", c.op)
	}
}

// AND is the lesser truth value of its sides (FALSE < UNKNOWN < TRUE).
func (a andExpr) eval(row []value.Value) (value.Value, error) {
	l, r, err := evalTruths(row, a.left, a.right)
	if err != nil {
		return value.Value{}, err
	}
	return min(l, r).value()
}

// OR is the greater truth value of its sides (FALSE < UNKNOWN < TRUE).
func (o orExpr) eval(row []value.Value) (value.Value, error) {
	l, r, err := evalTruths(row, o.left, o.right)
	if err != nil {
		return value.Value{}, err
	}
	return max(l, r).value()
}

func (n isNullExpr) eval(row []value.Value) (value.Value, error) {
	v, err := n.e.eval(row)
	if err != nil {
		return value.Value{}, err
	}
	return value.Bool((v.Kind == value.KindNull) != n.not), nil
}

// evalPair evaluates a then b on row.
func evalPair(row []value.Value, a, b expr) (value.Value, value.Value, error) {
	l, err := a.eval(row)
	if err != nil {
		return value.Value{}, value.Value{}, err
	}
	r, err := b.eval(row)
	if err != nil {
		return value.Value{}, value.Value{}, err
	}
	return l, r, nil
}

// evalTruths evaluates a then b on row as conditions.
func evalTruths(row []value.Value, a, b expr) (truth, truth, error) {
	l, r, err := evalPair(row, a, b)
	if err != nil {
		return 0, 0, err
	}
	lt, err := truthOf(l)
	if err != nil {
		return 0, 0, err
	}
	rt, err := truthOf(r)
	if err != nil {
		return 0, 0, err
	}
	return lt, rt, nil
}

// truth is a three-valued logic result, ordered so that AND is min and OR
// is max.
type truth int

const (
	truthFalse truth = iota
	truthUnknown
	truthTrue
)

// truthOf reads v as a condition: NULL is UNKNOWN, a BOOLEAN its value.
func truthOf(v value.Value) (truth, error) {
	switch v.Kind {
	case value.KindNull:
		return truthUnknown, nil
	case value.KindBool:
		if v.B {
			return truthTrue, nil
		}
		return truthFalse, nil
	case value.KindInt, value.KindText:
		return 0, &dberr.TypeError{Msg: fmt.Sprintf("condition must be BOOLEAN, got kind %d", v.Kind)}
	default:
		return 0, fmt.Errorf("eval: unhandled kind %v", v.Kind)
	}
}

// value is t as a Value: UNKNOWN is NULL.
func (t truth) value() (value.Value, error) {
	switch t {
	case truthFalse:
		return value.Bool(false), nil
	case truthUnknown:
		return value.Null(), nil
	case truthTrue:
		return value.Bool(true), nil
	default:
		return value.Value{}, fmt.Errorf("eval: unhandled truth %d", t)
	}
}
