package catalog

import (
	"fmt"
	"slices"
	"strings"

	"lusql/internal/dberr"
)

// IndexMethod is the structure an index uses (D-33).
type IndexMethod int

// The index methods.
const (
	IndexHash IndexMethod = iota
	IndexBTree
)

// String returns the SQL name of the method, or IndexMethod(n) for an unknown
// one.
func (m IndexMethod) String() string {
	switch m {
	case IndexHash:
		return "HASH"
	case IndexBTree:
		return "BTREE"
	default:
		return fmt.Sprintf("IndexMethod(%d)", int(m))
	}
}

// Index is an index definition: its lowercase name, the lowercase table and
// column it covers (D-39: single-column only), and its method. The catalog
// keeps only the definition; the engine owns the structure.
type Index struct {
	Name   string
	Table  string
	Column string
	Method IndexMethod
}

// CreateIndex records an index definition. Names are folded to lowercase, and
// index and table names share one namespace. It checks, in order: the method
// (*dberr.ExecError), the table and the column (*dberr.BindError), then the
// name (*dberr.ExecError if an index or table has it). On error the catalog is
// unchanged.
func (c *Catalog) CreateIndex(ix Index) error {
	switch ix.Method {
	case IndexHash, IndexBTree:
	default:
		return &dberr.ExecError{Msg: fmt.Sprintf("unknown index method %d", int(ix.Method))}
	}
	table := strings.ToLower(ix.Table)
	t, ok := c.tables[table]
	if !ok {
		return unknownTable(table)
	}
	column := strings.ToLower(ix.Column)
	if _, err := t.ColumnIndex(column); err != nil {
		return &dberr.BindError{Msg: fmt.Sprintf("column %q does not exist", column)}
	}
	name := strings.ToLower(ix.Name)
	if err := c.nameTaken(name); err != nil {
		return err
	}
	c.indexes = append(c.indexes, Index{Name: name, Table: table, Column: column, Method: ix.Method})
	return nil
}

// Index returns the named index's definition, ignoring case. It returns a
// *dberr.BindError if no index has that name.
func (c *Catalog) Index(name string) (Index, error) {
	key := strings.ToLower(name)
	for _, ix := range c.indexes {
		if ix.Name == key {
			return ix, nil
		}
	}
	return Index{}, &dberr.BindError{Msg: fmt.Sprintf("index %q does not exist", key)}
}

// Indexes returns the named table's indexes in creation order, ignoring case.
// It returns a *dberr.BindError if the table does not exist.
func (c *Catalog) Indexes(table string) ([]Index, error) {
	key := strings.ToLower(table)
	if _, ok := c.tables[key]; !ok {
		return nil, unknownTable(key)
	}
	out := []Index{}
	for _, ix := range c.indexes {
		if ix.Table == key {
			out = append(out, ix)
		}
	}
	return out, nil
}

// nameTaken returns a *dberr.ExecError if a table or an index already has the
// lowercase name.
func (c *Catalog) nameTaken(name string) error {
	if _, ok := c.tables[name]; ok {
		return &dberr.ExecError{Msg: fmt.Sprintf("table %q already exists", name)}
	}
	if slices.ContainsFunc(c.indexes, func(ix Index) bool { return ix.Name == name }) {
		return &dberr.ExecError{Msg: fmt.Sprintf("index %q already exists", name)}
	}
	return nil
}

// dropIndexesOf removes the lowercase table's indexes, freeing their names.
func (c *Catalog) dropIndexesOf(table string) {
	c.indexes = slices.DeleteFunc(c.indexes, func(ix Index) bool { return ix.Table == table })
}
