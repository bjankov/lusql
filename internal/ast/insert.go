package ast

import "lusql/internal/value"

// Insert is INSERT INTO Table [ "(" Columns ")" ] VALUES Rows. Names are
// folded to lowercase; Columns has len 0 without a column list. Each row
// holds literal values in source order; counts and types are not checked
// by the parser.
type Insert struct {
	Table   string
	Columns []string
	Rows    [][]value.Value
}

func (Insert) stmtNode() {}
