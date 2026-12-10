package engine

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"lusql/internal/catalog"
	"lusql/internal/storage"
	"lusql/internal/value"
	"lusql/internal/wal"
)

// defaultFrames is the pool size Open uses when Options.PoolFrames is 0.
const defaultFrames = 256

// Options configures Open.
type Options struct {
	// PoolFrames is the buffer pool's size in pages; 0 means 256, and fewer
	// than 8 is an error.
	PoolFrames int
}

// Open returns an engine on the data directory dir, creating it if it is
// missing and writing an empty catalog if it has none (D-23). It loads the
// catalog, opens each table's heap file, counts its rows and rebuilds each
// index in a new scratch file from its table's rows (D-40). The statement
// log is kept in memory.
func Open(dir string, opts Options) (*Engine, error) {
	frames := opts.PoolFrames
	if frames == 0 {
		frames = defaultFrames
	}
	pool, err := storage.OpenPool(dir, frames)
	if err != nil {
		return nil, storageErr(err)
	}
	e, err := load(dir, pool)
	if err != nil {
		_ = pool.Close()
		return nil, err
	}
	return e, nil
}

// load builds the engine of dir on pool, writing an empty catalog first if
// dir has none.
func load(dir string, pool *storage.Pool) (*Engine, error) {
	save := func(c *catalog.Catalog) error { return catalog.Save(dir, c, nil) }
	if _, err := os.Stat(filepath.Join(dir, "catalog")); errors.Is(err, fs.ErrNotExist) {
		if err := save(catalog.New()); err != nil {
			return nil, err
		}
	}
	cat, err := catalog.Load(dir)
	if err != nil {
		return nil, err
	}
	e := &Engine{
		cat:     cat,
		pool:    pool,
		heaps:   map[string]*storage.Heap{},
		indexes: map[string]structure{},
		counts:  map[storage.FileID]int{},
		log:     wal.NewMem(),
		save:    save,
	}
	for _, name := range cat.TableNames() {
		if err := e.openTable(name); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// openTable opens the named table's heap, counts its rows and rebuilds its
// indexes in creation order.
func (e *Engine) openTable(name string) error {
	t, err := e.cat.Table(name)
	if err != nil {
		return err
	}
	f, err := e.pool.OpenNamed(heapFile(name))
	if err != nil {
		return storageErr(err)
	}
	heap, err := storage.OpenHeap(e.pool, f)
	if err != nil {
		return storageErr(err)
	}
	cols := kinds(t)
	n, err := countRows(heap, cols)
	if err != nil {
		return err
	}
	e.heaps[name] = heap
	e.counts[f] = n
	defs, err := e.cat.Indexes(name)
	if err != nil {
		return err
	}
	for _, def := range defs {
		pos, err := t.ColumnIndex(def.Column)
		if err != nil {
			return err
		}
		st, err := e.newStructure(name, def, t.Columns[pos].Type)
		if err != nil {
			return err
		}
		if err := e.fill(st, heap, cols, pos); err != nil {
			return err
		}
		e.indexes[def.Name] = st
	}
	return nil
}

// countRows counts heap's live rows by scanning it.
func countRows(heap *storage.Heap, cols []value.Kind) (int, error) {
	cur := heap.Scan(cols)
	defer cur.Close()
	n := 0
	for {
		_, _, ok, err := cur.Next()
		if err != nil {
			return 0, storageErr(err)
		}
		if !ok {
			return n, nil
		}
		n++
	}
}
