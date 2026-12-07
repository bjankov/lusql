package ast

// IndexMethod is the access method named after USING (D-33).
type IndexMethod int

const (
	IndexHash IndexMethod = iota
	IndexBTree
)

// CreateIndex is CREATE INDEX Name ON Table(Column) USING Method. Names are
// folded to lowercase; one column only (D-39).
type CreateIndex struct {
	Name   string
	Table  string
	Column string
	Method IndexMethod
}

func (CreateIndex) stmtNode() {}
