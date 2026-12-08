// Package catalog keeps table schemas: create, drop and look up (D-43).
// Table and column names are folded to lowercase, as PostgreSQL does.
package catalog

import (
	"fmt"
	"slices"
	"strings"

	"lusql/internal/dberr"
	"lusql/internal/value"
)

// Column is one column of a table schema.
type Column struct {
	Name string
	Type value.Kind
}

// Table is a table schema: its lowercase name and columns in declared order.
type Table struct {
	Name    string
	Columns []Column
}

// Catalog holds the schemas of all tables, keyed by lowercase name.
type Catalog struct {
	tables map[string]Table
	// indexes holds the index definitions in creation order.
	indexes []Index
}

// New returns an empty catalog.
func New() *Catalog {
	return &Catalog{tables: map[string]Table{}}
}

// CreateTable adds a table. Names are folded to lowercase. It returns a
// *dberr.ExecError for a name a table or an index has, no columns or a duplicate column
// name, and a *dberr.TypeError for a column type that is not INTEGER, TEXT or
// BOOLEAN. On error the catalog is unchanged.
func (c *Catalog) CreateTable(name string, cols []Column) error {
	key := strings.ToLower(name)
	if err := c.nameTaken(key); err != nil {
		return err
	}
	if len(cols) == 0 {
		return &dberr.ExecError{Msg: fmt.Sprintf("table %q has no columns", key)}
	}
	stored := make([]Column, len(cols))
	seen := make(map[string]bool, len(cols))
	for i, col := range cols {
		colName := strings.ToLower(col.Name)
		if seen[colName] {
			return &dberr.ExecError{Msg: fmt.Sprintf("column %q specified more than once in table %q", colName, key)}
		}
		seen[colName] = true
		switch col.Type {
		case value.KindInt, value.KindText, value.KindBool:
		default:
			return &dberr.TypeError{Msg: fmt.Sprintf("column %q has invalid type %v", colName, col.Type)}
		}
		stored[i] = Column{Name: colName, Type: col.Type}
	}
	c.tables[key] = Table{Name: key, Columns: stored}
	return nil
}

// DropTable removes a table and its indexes, ignoring case. It returns a *dberr.BindError if
// the table does not exist.
func (c *Catalog) DropTable(name string) error {
	key := strings.ToLower(name)
	if _, ok := c.tables[key]; !ok {
		return unknownTable(key)
	}
	delete(c.tables, key)
	c.dropIndexesOf(key)
	return nil
}

// Table returns a copy of the named table's schema, ignoring case. It returns
// a *dberr.BindError if the table does not exist.
func (c *Catalog) Table(name string) (Table, error) {
	key := strings.ToLower(name)
	t, ok := c.tables[key]
	if !ok {
		return Table{}, unknownTable(key)
	}
	return Table{Name: t.Name, Columns: slices.Clone(t.Columns)}, nil
}

// TableNames returns the lowercase table names in ascending order.
func (c *Catalog) TableNames() []string {
	names := make([]string, 0, len(c.tables))
	for name := range c.tables {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// ColumnIndex returns the position of the named column, ignoring case. It
// returns a *dberr.BindError if the table has no such column.
func (t Table) ColumnIndex(name string) (int, error) {
	key := strings.ToLower(name)
	for i, col := range t.Columns {
		if col.Name == key {
			return i, nil
		}
	}
	return 0, &dberr.BindError{Msg: fmt.Sprintf("column %q does not exist in table %q", key, t.Name)}
}

func unknownTable(name string) error {
	return &dberr.BindError{Msg: fmt.Sprintf("table %q does not exist", name)}
}
