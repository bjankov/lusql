package ast

// Plan is the meta-command .plan followed by a SELECT statement.
type Plan struct {
	Select Select
}

// Exit is the meta-command .exit.
type Exit struct{}

func (Plan) stmtNode() {}
func (Exit) stmtNode() {}
