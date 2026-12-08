package engine

import (
	"fmt"

	"lusql/internal/ast"
	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/value"
)

// bindWhere binds and type-checks the condition e of a WHERE against t,
// known by scope, in one depth-first, left-to-right pass (Phase 4 type
// rules), so every error is found before any row is read and the table's
// contents never change the outcome. The result is BOOLEAN or NULL, so
// Filter never meets a mistyped condition or comparison.
func bindWhere(t catalog.Table, scope string, e ast.Expr) (expr, error) {
	return bindCondition(t, scope, e, "WHERE")
}

// bindCondition binds e fully, then checks that its type is acceptable as
// the argument of parent (WHERE, AND or OR).
func bindCondition(t catalog.Table, scope string, e ast.Expr, parent string) (expr, error) {
	b, typ, err := bindExpr(t, scope, e)
	if err != nil {
		return nil, err
	}
	if err := checkCondition(parent, typ); err != nil {
		return nil, err
	}
	return b, nil
}

// checkCondition accepts BOOLEAN and NULL as the argument of parent; any
// other type is a *dberr.TypeError.
func checkCondition(parent string, typ value.Kind) error {
	switch typ {
	case value.KindNull, value.KindBool:
		return nil
	case value.KindInt, value.KindText:
		return &dberr.TypeError{Msg: fmt.Sprintf("argument of %s must be BOOLEAN, not %v", parent, typ)}
	default:
		return fmt.Errorf("typecheck: unhandled kind %v", typ)
	}
}

// checkComparable accepts two operand types of a comparison when they are
// equal or either is NULL; otherwise it is a *dberr.TypeError naming the
// left type first.
func checkComparable(left, right value.Kind) error {
	if left == value.KindNull || right == value.KindNull || left == right {
		return nil
	}
	return &dberr.TypeError{Msg: fmt.Sprintf("cannot compare %v with %v", left, right)}
}
