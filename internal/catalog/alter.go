package catalog

import (
	"fmt"
	"strings"

	"lusql/internal/dberr"
	"lusql/internal/value"
)

// AddColumn appends col as the last column of the named table, ignoring case
// for both names and storing the column name in lowercase (D-18: stored rows
// are padded with NULL on read, not rewritten). It returns a *dberr.BindError
// if the table does not exist, a *dberr.ExecError if the column name is
// already used, and a *dberr.TypeError for a type that is not INTEGER, TEXT
// or BOOLEAN (D-04). On error the catalog is unchanged.
func (c *Catalog) AddColumn(table string, col Column) error {
	key := strings.ToLower(table)
	t, ok := c.tables[key]
	if !ok {
		return unknownTable(key)
	}
	colName := strings.ToLower(col.Name)
	if _, err := t.ColumnIndex(colName); err == nil {
		return &dberr.ExecError{Msg: fmt.Sprintf("column %q of table %q already exists", colName, key)}
	}
	switch col.Type {
	case value.KindInt, value.KindText, value.KindBool:
	default:
		return &dberr.TypeError{Msg: fmt.Sprintf("column %q has invalid type %v", colName, col.Type)}
	}
	// Appending in place is safe: the stored slice is never handed out, since
	// Table returns a clone.
	t.Columns = append(t.Columns, Column{Name: colName, Type: col.Type})
	c.tables[key] = t
	return nil
}
