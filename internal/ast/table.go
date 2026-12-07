package ast

// ColumnDef is one column declaration: Name and Type are folded to
// lowercase. Type is the type name as written ("bigint" stays "bigint");
// a VARCHAR length is dropped.
type ColumnDef struct {
	Name string
	Type string
}

// CreateTable is CREATE TABLE Name (Columns). Columns are in source order,
// duplicates included.
type CreateTable struct {
	Name    string
	Columns []ColumnDef
}

// AddColumn is ALTER TABLE Table ADD COLUMN Column.
type AddColumn struct {
	Table  string
	Column ColumnDef
}

func (CreateTable) stmtNode() {}
func (AddColumn) stmtNode()   {}
