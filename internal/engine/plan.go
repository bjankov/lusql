package engine

import (
	"fmt"
	"strconv"
	"strings"

	"lusql/internal/ast"
	"lusql/internal/dberr"
	"lusql/internal/value"
)

// planSelect binds and type-checks s exactly as selectRows does. A SELECT
// with a JOIN that binds gives an ExecError until join nodes print (Step
// 44). Otherwise it returns the operator chain selectRows would run
// (Project, Sort with ORDER BY, Filter with WHERE, SeqScan) as Plan lines in
// the Phase 4 `.plan` format, each child indented two spaces more than its
// parent. Nothing is opened or read. The caller holds the read lock.
func (e *Engine) planSelect(s ast.Select) Result {
	b, err := e.bindSelect(s)
	if err != nil {
		return Result{Tag: TagPlan, Err: err}
	}
	if len(s.Joins) > 0 {
		return Result{Tag: TagPlan, Err: &dberr.ExecError{Msg: "joins are not supported yet"}}
	}
	scope := scopeOf(s.From)
	t := b.tables[0].table
	qualified := func(pos int) string {
		return scope + "." + t.Columns[pos].Name
	}
	cols := make([]string, len(b.positions))
	for i, pos := range b.positions {
		cols[i] = qualified(pos)
	}
	nodes := []string{"Project " + strings.Join(cols, ", ")}
	if len(b.keys) > 0 {
		keys := make([]string, len(b.keys))
		for i, k := range b.keys {
			dir := "ASC"
			if k.desc {
				dir = "DESC"
			}
			keys[i] = qualified(k.pos) + " " + dir
		}
		nodes = append(nodes, "Sort "+strings.Join(keys, ", "))
	}
	if s.Where != nil {
		cond, err := formatExpr(scope, s.Where)
		if err != nil {
			return Result{Tag: TagPlan, Err: err}
		}
		nodes = append(nodes, "Filter "+cond)
	}
	scan := "SeqScan " + s.From.Name
	if s.From.Alias != "" {
		scan += " " + s.From.Alias
	}
	nodes = append(nodes, scan)
	plan := make([]string, len(nodes))
	for i, n := range nodes {
		plan[i] = strings.Repeat("  ", i) + n
	}
	return Result{Tag: TagPlan, Plan: plan}
}

// formatExpr prints a bound WHERE expression in SQL form with every column
// qualified by scope. Parentheses go only around an OR that is an operand
// of AND, and around a comparison, IS, BETWEEN, AND or OR that is an
// operand of a comparison, IS or BETWEEN (Phase 4 conventions); any other
// parentheses of the input are dropped.
func formatExpr(scope string, e ast.Expr) (string, error) {
	switch n := e.(type) {
	case ast.ColumnRef:
		return scope + "." + n.Column, nil
	case ast.Literal:
		return formatLiteral(n.Value)
	case ast.Compare:
		op, err := formatCmpOp(n.Op)
		if err != nil {
			return "", err
		}
		return formatOperands(scope, " "+op+" ", n.Left, n.Right)
	case ast.And:
		l, err := formatAndOperand(scope, n.Left)
		if err != nil {
			return "", err
		}
		r, err := formatAndOperand(scope, n.Right)
		if err != nil {
			return "", err
		}
		return l + " AND " + r, nil
	case ast.Or:
		l, r, err := formatPair(scope, n.Left, n.Right)
		if err != nil {
			return "", err
		}
		return l + " OR " + r, nil
	case ast.IsNull:
		inner, err := formatOperand(scope, n.Expr)
		if err != nil {
			return "", err
		}
		if n.Not {
			return inner + " IS NOT NULL", nil
		}
		return inner + " IS NULL", nil
	case ast.Between:
		x, err := formatOperand(scope, n.Expr)
		if err != nil {
			return "", err
		}
		bounds, err := formatOperands(scope, " AND ", n.Low, n.High)
		if err != nil {
			return "", err
		}
		return x + " BETWEEN " + bounds, nil
	default:
		panic(fmt.Sprintf("unhandled node %T", n))
	}
}

// formatPair prints a then b with no parentheses added.
func formatPair(scope string, a, b ast.Expr) (string, string, error) {
	l, err := formatExpr(scope, a)
	if err != nil {
		return "", "", err
	}
	r, err := formatExpr(scope, b)
	if err != nil {
		return "", "", err
	}
	return l, r, nil
}

// formatOperands prints a and b as operands of a comparison, IS or BETWEEN,
// joined by sep.
func formatOperands(scope, sep string, a, b ast.Expr) (string, error) {
	l, err := formatOperand(scope, a)
	if err != nil {
		return "", err
	}
	r, err := formatOperand(scope, b)
	if err != nil {
		return "", err
	}
	return l + sep + r, nil
}

// formatOperand prints e as an operand of a comparison, IS or BETWEEN: in
// parentheses unless it is a column or a literal.
func formatOperand(scope string, e ast.Expr) (string, error) {
	s, err := formatExpr(scope, e)
	if err != nil {
		return "", err
	}
	switch e.(type) {
	case ast.ColumnRef, ast.Literal:
		return s, nil
	case ast.Compare, ast.And, ast.Or, ast.IsNull, ast.Between:
		return "(" + s + ")", nil
	default:
		panic(fmt.Sprintf("unhandled node %T", e))
	}
}

// formatAndOperand prints e as an operand of AND: in parentheses only when
// it is an OR.
func formatAndOperand(scope string, e ast.Expr) (string, error) {
	s, err := formatExpr(scope, e)
	if err != nil {
		return "", err
	}
	if _, ok := e.(ast.Or); ok {
		return "(" + s + ")", nil
	}
	return s, nil
}

// formatCmpOp is op as written in SQL.
func formatCmpOp(op ast.CmpOp) (string, error) {
	switch op {
	case ast.OpEq:
		return "=", nil
	case ast.OpNe:
		return "<>", nil
	case ast.OpLt:
		return "<", nil
	case ast.OpLe:
		return "<=", nil
	case ast.OpGt:
		return ">", nil
	case ast.OpGe:
		return ">=", nil
	default:
		return "", fmt.Errorf("plan: unhandled comparison operator %v", op)
	}
}

// formatLiteral prints v as a SQL literal: an integer in decimal, TEXT in
// single quotes with ' doubled and nothing else escaped, and TRUE, FALSE
// and NULL in upper case.
func formatLiteral(v value.Value) (string, error) {
	switch v.Kind {
	case value.KindNull:
		return "NULL", nil
	case value.KindInt:
		return strconv.FormatInt(v.I, 10), nil
	case value.KindText:
		return "'" + strings.ReplaceAll(v.S, "'", "''") + "'", nil
	case value.KindBool:
		if v.B {
			return "TRUE", nil
		}
		return "FALSE", nil
	default:
		return "", fmt.Errorf("plan: unhandled kind %v", v.Kind)
	}
}
