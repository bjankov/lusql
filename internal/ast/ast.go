// Package ast holds the parsed statement nodes. Nodes are position-free
// values; names are folded to lowercase.
package ast

// Statement is the sealed set of statement nodes (D-07).
type Statement interface{ stmtNode() }

// DropTable is DROP TABLE [IF EXISTS] name.
type DropTable struct {
	Name     string
	IfExists bool
}

func (DropTable) stmtNode() {}
