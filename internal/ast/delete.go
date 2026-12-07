package ast

// Delete is DELETE FROM Table [WHERE Where]. Table is folded to lowercase;
// Where is nil without a WHERE clause.
type Delete struct {
	Table string
	Where Expr
}

func (Delete) stmtNode() {}
