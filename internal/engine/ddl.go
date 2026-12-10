package engine

import (
	"fmt"

	"lusql/internal/ast"
	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// createTable resolves every column type, left to right, then adds the table
// to a copy of the catalog, creates its heap file `<table>.heap` (Durable)
// and saves the copy, which the engine then keeps (Phase 7 statement
// protocol). The caller holds the write lock. On an error before the heap
// file exists nothing changes.
func (e *Engine) createTable(s ast.CreateTable) error {
	cols := make([]catalog.Column, len(s.Columns))
	for i, def := range s.Columns {
		col, err := resolveColumn(def)
		if err != nil {
			return err
		}
		cols[i] = col
	}
	cat, err := e.catalogCopy()
	if err != nil {
		return err
	}
	if err := cat.CreateTable(s.Name, cols); err != nil {
		return err
	}
	f, err := e.pool.CreateNamed(heapFile(s.Name), storage.Durable)
	if err != nil {
		return storageErr(err)
	}
	heap, err := storage.OpenHeap(e.pool, f)
	if err != nil {
		return storageErr(err)
	}
	if err := e.save(cat); err != nil {
		return err
	}
	e.cat = cat
	e.heaps[s.Name] = heap
	e.counts[f] = 0
	return nil
}

// dropTable saves a copy of the catalog without the table and its index
// definitions, keeps it, then drops the table's heap file and its index
// files (Phase 7 statement protocol). With IF EXISTS a missing table is not
// an error. The caller holds the write lock.
func (e *Engine) dropTable(s ast.DropTable) error {
	t, err := e.cat.Table(s.Name)
	if err != nil {
		if s.IfExists {
			return nil
		}
		return err
	}
	heap, ok := e.heaps[t.Name]
	if !ok {
		return &dberr.ExecError{Msg: fmt.Sprintf("table %q has no heap", t.Name)}
	}
	ixs, err := e.cat.Indexes(t.Name)
	if err != nil {
		return err
	}
	cat, err := e.catalogCopy()
	if err != nil {
		return err
	}
	if err := cat.DropTable(t.Name); err != nil {
		return err
	}
	if err := e.save(cat); err != nil {
		return err
	}
	e.cat = cat
	if err := e.pool.DropFile(heap.File()); err != nil {
		return storageErr(err)
	}
	delete(e.heaps, t.Name)
	delete(e.counts, heap.File())
	return e.dropIndexes(ixs)
}

// addColumn resolves the column's type, appends it to the table in a copy of
// the catalog, saves the copy and keeps it. Stored rows are not rewritten
// (D-18). The caller holds the write lock.
func (e *Engine) addColumn(s ast.AddColumn) error {
	col, err := resolveColumn(s.Column)
	if err != nil {
		return err
	}
	cat, err := e.catalogCopy()
	if err != nil {
		return err
	}
	if err := cat.AddColumn(s.Table, col); err != nil {
		return err
	}
	if err := e.save(cat); err != nil {
		return err
	}
	e.cat = cat
	return nil
}

// catalogCopy returns a copy of the catalog for a DDL statement to change,
// made through the catalog file encoding.
func (e *Engine) catalogCopy() (*catalog.Catalog, error) {
	return catalog.Decode(e.cat.Encode())
}

// heapFile names the lowercase table's heap file (D-23).
func heapFile(table string) string {
	return table + ".heap"
}

// indexFile names the scratch file of the lowercase index on the lowercase
// table (D-23).
func indexFile(table, index string) string {
	return table + "." + index + ".idx"
}

// resolveColumn maps a column definition's type name to its Kind (D-04).
func resolveColumn(def ast.ColumnDef) (catalog.Column, error) {
	kind, err := value.ParseType(def.Type)
	if err != nil {
		return catalog.Column{}, err
	}
	return catalog.Column{Name: def.Name, Type: kind}, nil
}
