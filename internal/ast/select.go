package ast

// Select is SELECT select_list FROM table_ref { join } [ WHERE expr ]
// [ ORDER BY order_item { "," order_item } ]. Star is set only for
// SELECT *, in which case Columns is empty. Where is nil without WHERE.
type Select struct {
	Star    bool
	Columns []ColumnRef
	From    TableRef
	Joins   []Join
	Where   Expr
	OrderBy []OrderItem
}

// TableRef is a table name with an optional alias ("" when absent), both
// folded to lowercase.
type TableRef struct {
	Name  string
	Alias string
}

// Join is an inner JOIN Table ON On.
type Join struct {
	Table TableRef
	On    Expr
}

// OrderItem is one ORDER BY column; Desc is false for ASC or no direction.
type OrderItem struct {
	Column ColumnRef
	Desc   bool
}

func (Select) stmtNode() {}
