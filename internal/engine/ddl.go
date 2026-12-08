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
// to the catalog and gives it a new, empty heap. The caller holds the write
// lock. On error nothing changes.
func (e *Engine) createTable(s ast.CreateTable) error {
	cols := make([]catalog.Column, len(s.Columns))
	for i, def := range s.Columns {
		col, err := resolveColumn(def)
		if err != nil {
			return err
		}
		cols[i] = col
	}
	if err := e.cat.CreateTable(s.Name, cols); err != nil {
		return err
	}
	heap, err := storage.NewHeap(e.pool)
	if err != nil {
		_ = e.cat.DropTable(s.Name)
		return err
	}
	e.heaps[s.Name] = heap
	e.counts[heap.File()] = 0
	return nil
}

// dropTable drops the table's indexes and their pool files, its heap file and
// its row count, then the table with its index definitions. With IF EXISTS a
// missing table is not an error. The caller holds the write lock.
func (e *Engine) dropTable(s ast.DropTable) error {
	if _, err := e.cat.Table(s.Name); err != nil {
		if s.IfExists {
			return nil
		}
		return err
	}
	heap, ok := e.heaps[s.Name]
	if !ok {
		return &dberr.ExecError{Msg: fmt.Sprintf("table %q has no heap", s.Name)}
	}
	if err := e.dropIndexes(s.Name); err != nil {
		return err
	}
	if err := e.pool.DropFile(heap.File()); err != nil {
		return err
	}
	delete(e.heaps, s.Name)
	delete(e.counts, heap.File())
	return e.cat.DropTable(s.Name)
}

// addColumn resolves the column's type, then appends it to the table. Stored
// rows are not rewritten (D-18). The caller holds the write lock.
func (e *Engine) addColumn(s ast.AddColumn) error {
	col, err := resolveColumn(s.Column)
	if err != nil {
		return err
	}
	return e.cat.AddColumn(s.Table, col)
}

// resolveColumn maps a column definition's type name to its Kind (D-04).
func resolveColumn(def ast.ColumnDef) (catalog.Column, error) {
	kind, err := value.ParseType(def.Type)
	if err != nil {
		return catalog.Column{}, err
	}
	return catalog.Column{Name: def.Name, Type: kind}, nil
}
