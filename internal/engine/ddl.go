package engine

import (
	"context"
	"fmt"

	"lusql/internal/ast"
	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// createTable resolves every column type, left to right, then adds the table
// to a copy of the catalog, creates its heap file `<table>.heap` (Durable),
// calls the `ddl-file-created` point and replaces the catalog with the copy,
// which the engine then keeps (Phase 7 statement protocol). The caller holds
// the write lock. On an error before the heap file exists nothing changes;
// from then on a hook stop or any error stops the engine (D-29). Once the
// copy accepts the table it checks ctx before it starts (D-49).
func (e *Engine) createTable(ctx context.Context, s ast.CreateTable) error {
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
	if err := cancelled(ctx); err != nil {
		return err
	}
	f, err := e.pool.CreateNamed(heapFile(s.Name), storage.Durable)
	if err != nil {
		return storageErr(err)
	}
	if err := e.point(pointFileCreated); err != nil {
		return e.stop(err)
	}
	heap, err := storage.OpenHeap(e.pool, f)
	if err != nil {
		return e.stop(storageErr(err))
	}
	if err := e.replaceCatalog(cat); err != nil {
		return err
	}
	e.heaps[s.Name] = heap
	e.counts[f] = 0
	return nil
}

// dropTable replaces the catalog with a copy without the table and its
// index definitions, keeps it, then drops the table's heap file and its
// index files in creation order, calling the `file-dropped` point after each
// (Phase 7 statement protocol). From the catalog replace on, a hook stop or
// any error stops the engine (D-29). With IF EXISTS a missing table is not
// an error, but still checks ctx (D-49); otherwise ctx is checked once the
// copy has dropped the table, before anything changes. The caller holds the
// write lock.
func (e *Engine) dropTable(ctx context.Context, s ast.DropTable) error {
	t, err := e.cat.Table(s.Name)
	if err != nil {
		if s.IfExists {
			return cancelled(ctx)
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
	if err := cancelled(ctx); err != nil {
		return err
	}
	if err := e.replaceCatalog(cat); err != nil {
		return err
	}
	if err := e.dropFile(heap.File()); err != nil {
		return err
	}
	delete(e.heaps, t.Name)
	delete(e.counts, heap.File())
	return e.dropIndexes(ixs)
}

// addColumn resolves the column's type, appends it to the table in a copy of
// the catalog, and replaces the catalog with the copy, which the engine
// keeps. Stored rows are not rewritten (D-18). Once the copy accepts the
// column it checks ctx before it starts (D-49). The caller holds the write
// lock.
func (e *Engine) addColumn(ctx context.Context, s ast.AddColumn) error {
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
	if err := cancelled(ctx); err != nil {
		return err
	}
	return e.replaceCatalog(cat)
}

// replaceCatalog makes cat durable, with Save calling the
// `catalog-written` and `catalog-renamed` points, calls the
// `catalog-synced` point and keeps cat. Any error, a hook stop included,
// stops the engine (D-29, D-30): replacing the catalog always counts as a
// file change. The caller holds the write lock.
func (e *Engine) replaceCatalog(cat *catalog.Catalog) error {
	if err := e.save(cat); err != nil {
		return e.stop(err)
	}
	if err := e.point(pointCatalogSynced); err != nil {
		return e.stop(err)
	}
	e.cat = cat
	return nil
}

// dropFile drops the pool file f of a DROP TABLE, deleting it on disk, and
// calls the `file-dropped` point. Any error stops the engine (D-29). The
// caller holds the write lock.
func (e *Engine) dropFile(f storage.FileID) error {
	if err := e.pool.DropFile(f); err != nil {
		return e.stop(storageErr(err))
	}
	if err := e.point(pointFileDropped); err != nil {
		return e.stop(err)
	}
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
