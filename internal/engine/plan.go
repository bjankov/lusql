package engine

import (
	"fmt"
	"strconv"
	"strings"

	"lusql/internal/ast"
	"lusql/internal/value"
)

// planSelect binds and type-checks s exactly as selectRows does and
// returns the operator chain selectRows would run (Project, Sort with ORDER
// BY, Filter with WHERE, then the join tree of planJoins) as Plan lines in
// the Phase 4 and Phase 5 `.plan` format, each child indented two spaces
// more than its parent and every column qualified by its own table's scope
// name. Nothing is opened or read. The caller holds the read lock.
func (e *Engine) planSelect(s ast.Select) Result {
	b, err := e.bindSelect(s)
	if err != nil {
		return Result{Tag: TagPlan, Err: err}
	}
	tree, err := e.planJoins(b)
	if err != nil {
		return Result{Tag: TagPlan, Err: err}
	}
	cols := make([]string, len(b.positions))
	for i, pos := range b.positions {
		cols[i] = columnName(b.scope, pos)
	}
	chain := []string{"Project " + strings.Join(cols, ", ")}
	if len(b.keys) > 0 {
		keys := make([]string, len(b.keys))
		for i, k := range b.keys {
			dir := "ASC"
			if k.desc {
				dir = "DESC"
			}
			keys[i] = columnName(b.scope, k.pos) + " " + dir
		}
		chain = append(chain, "Sort "+strings.Join(keys, ", "))
	}
	if s.Where != nil {
		cond, err := formatExpr(b.scope, s.Where)
		if err != nil {
			return Result{Tag: TagPlan, Err: err}
		}
		chain = append(chain, "Filter "+cond)
	}
	nodes, err := tree.format(s, b.scope, len(tree.order)-1)
	if err != nil {
		return Result{Tag: TagPlan, Err: err}
	}
	var plan []string
	for i, n := range chain {
		plan = append(plan, strings.Repeat("  ", i)+n)
	}
	for _, n := range nodes {
		plan = append(plan, strings.Repeat("  ", len(chain))+n)
	}
	return Result{Tag: TagPlan, Plan: plan}
}

// format prints the subtree of t rooted at join k (the outermost table's
// SeqScan for k == 0) as Plan lines, the root unindented: `NestedLoopJoin`
// with its ONs, each printed in the scope it was bound in and ANDed in
// written order, then its outer and its inner child two spaces deeper.
func (t joinTree) format(s ast.Select, sc scope, k int) ([]string, error) {
	if k == 0 {
		return []string{scanLine(tableRef(s, t.order[0]))}, nil
	}
	printOn := formatExpr
	if len(t.ons[k]) > 1 {
		printOn = formatAndOperand
	}
	head := "NestedLoopJoin"
	for i, j := range t.ons[k] {
		cond, err := printOn(sc[:j+1], s.Joins[j-1].On)
		if err != nil {
			return nil, err
		}
		sep := " AND "
		if i == 0 {
			sep = " "
		}
		head += sep + cond
	}
	outer, err := t.format(s, sc, k-1)
	if err != nil {
		return nil, err
	}
	lines := []string{head}
	for _, l := range append(outer, scanLine(tableRef(s, t.order[k]))) {
		lines = append(lines, "  "+l)
	}
	return lines, nil
}

// tableRef is the table written i-th in s's FROM/JOIN list.
func tableRef(s ast.Select, i int) ast.TableRef {
	if i == 0 {
		return s.From
	}
	return s.Joins[i-1].Table
}

// scanLine is the `.plan` line of a SeqScan of ref: `SeqScan <table>`, plus
// ` <alias>` when it has one.
func scanLine(ref ast.TableRef) string {
	line := "SeqScan " + ref.Name
	if ref.Alias != "" {
		line += " " + ref.Alias
	}
	return line
}

// formatExpr prints a bound condition in SQL form with every column
// qualified by the scope name of the table in sc it resolves to. Parentheses go only around an OR that is an operand
// of AND, and around a comparison, IS, BETWEEN, AND or OR that is an
// operand of a comparison, IS or BETWEEN (Phase 4 conventions); any other
// parentheses of the input are dropped.
func formatExpr(sc scope, e ast.Expr) (string, error) {
	switch n := e.(type) {
	case ast.ColumnRef:
		pos, _, err := bindColumn(sc, n)
		if err != nil {
			return "", err
		}
		return columnName(sc, pos), nil
	case ast.Literal:
		return formatLiteral(n.Value)
	case ast.Compare:
		op, err := formatCmpOp(n.Op)
		if err != nil {
			return "", err
		}
		return formatOperands(sc, " "+op+" ", n.Left, n.Right)
	case ast.And:
		l, err := formatAndOperand(sc, n.Left)
		if err != nil {
			return "", err
		}
		r, err := formatAndOperand(sc, n.Right)
		if err != nil {
			return "", err
		}
		return l + " AND " + r, nil
	case ast.Or:
		l, r, err := formatPair(sc, n.Left, n.Right)
		if err != nil {
			return "", err
		}
		return l + " OR " + r, nil
	case ast.IsNull:
		inner, err := formatOperand(sc, n.Expr)
		if err != nil {
			return "", err
		}
		if n.Not {
			return inner + " IS NOT NULL", nil
		}
		return inner + " IS NULL", nil
	case ast.Between:
		x, err := formatOperand(sc, n.Expr)
		if err != nil {
			return "", err
		}
		bounds, err := formatOperands(sc, " AND ", n.Low, n.High)
		if err != nil {
			return "", err
		}
		return x + " BETWEEN " + bounds, nil
	default:
		panic(fmt.Sprintf("unhandled node %T", n))
	}
}

// formatPair prints a then b with no parentheses added.
func formatPair(sc scope, a, b ast.Expr) (string, string, error) {
	l, err := formatExpr(sc, a)
	if err != nil {
		return "", "", err
	}
	r, err := formatExpr(sc, b)
	if err != nil {
		return "", "", err
	}
	return l, r, nil
}

// formatOperands prints a and b as operands of a comparison, IS or BETWEEN,
// joined by sep.
func formatOperands(sc scope, sep string, a, b ast.Expr) (string, error) {
	l, err := formatOperand(sc, a)
	if err != nil {
		return "", err
	}
	r, err := formatOperand(sc, b)
	if err != nil {
		return "", err
	}
	return l + sep + r, nil
}

// formatOperand prints e as an operand of a comparison, IS or BETWEEN: in
// parentheses unless it is a column or a literal.
func formatOperand(sc scope, e ast.Expr) (string, error) {
	s, err := formatExpr(sc, e)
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
func formatAndOperand(sc scope, e ast.Expr) (string, error) {
	s, err := formatExpr(sc, e)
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
