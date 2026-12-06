package ast

import "lusql/internal/value"

// Expr is the sealed set of expression nodes used in WHERE and ON (D-07).
// Parentheses only shape the tree, so there is no Paren node.
type Expr interface{ exprNode() }

// ColumnRef is a column, optionally qualified by a table or alias. Both
// names are folded to lowercase; Table is "" when unqualified.
type ColumnRef struct {
	Table  string
	Column string
}

// Literal is a constant value built with value.Int/Text/Bool/Null.
type Literal struct {
	Value value.Value
}

// CmpOp is the closed set of comparison operators.
type CmpOp int

const (
	OpEq CmpOp = iota // =
	OpNe              // <>
	OpLt              // <
	OpLe              // <=
	OpGt              // >
	OpGe              // >=
)

// Compare is Left Op Right.
type Compare struct {
	Op    CmpOp
	Left  Expr
	Right Expr
}

// And is Left AND Right.
type And struct {
	Left  Expr
	Right Expr
}

// Or is Left OR Right.
type Or struct {
	Left  Expr
	Right Expr
}

// IsNull is Expr IS NULL, or Expr IS NOT NULL when Not is set.
type IsNull struct {
	Expr Expr
	Not  bool
}

// Between is Expr BETWEEN Low AND High.
type Between struct {
	Expr Expr
	Low  Expr
	High Expr
}

func (ColumnRef) exprNode() {}
func (Literal) exprNode()   {}
func (Compare) exprNode()   {}
func (And) exprNode()       {}
func (Or) exprNode()        {}
func (IsNull) exprNode()    {}
func (Between) exprNode()   {}
