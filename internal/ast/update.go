package ast

import "lusql/internal/value"

// Update is UPDATE Table SET Set [WHERE Where]. Names are folded to
// lowercase; Set holds the assignments in source order, duplicates
// included. Where is nil without a WHERE clause.
type Update struct {
	Table string
	Set   []Assignment
	Where Expr
}

// Assignment is one column = literal of a SET list.
type Assignment struct {
	Column string
	Value  value.Value
}

func (Update) stmtNode() {}
