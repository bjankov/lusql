package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"lusql/internal/catalog"
	"lusql/internal/dberr"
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
	// Hook, if set, is called at each crash point of a statement; a non-nil
	// error stops the engine there (Phase 7 crash testing).
	Hook func(point string) error
}

// Open returns an engine on the data directory dir, creating it if it is
// missing and writing an empty catalog if it has none (D-23). Right after
// creating dir, before touching anything in it, it takes an exclusive lock
// on dir (D-47), held until Close or a stop; a dir another engine holds is
// a *dberr.ExecError `database is locked: <dir>`. A directory
// without a catalog that holds a `.heap`, `.idx` or `wal` file is a
// *dberr.ExecError holding `missing catalog` instead. It deletes
// `catalog.tmp`, loads the catalog, opens each table's heap file and the
// log `wal` (creating it), replays the log's committed statement if it
// holds one (D-28), deletes every `.heap` and `.idx` file the catalog
// doesn't reference, then counts each table's rows and rebuilds each index
// in a new scratch file from its table's rows (D-40). Other files are left
// alone. On any error it closes what it opened, releasing the lock.
func Open(dir string, opts Options) (*Engine, error) {
	frames := opts.PoolFrames
	if frames == 0 {
		frames = defaultFrames
	}
	pool, err := storage.OpenPool(dir, frames)
	if err != nil {
		return nil, storageErr(err)
	}
	lock, err := lockDir(dir, syscall.LOCK_EX)
	if err != nil {
		_ = pool.Close()
		return nil, err
	}
	e, err := load(dir, pool)
	if err != nil {
		_ = pool.Close()
		_ = lock.Close()
		return nil, err
	}
	e.lock = lock
	e.hook = opts.Hook
	return e, nil
}

// load builds the engine of dir on pool, writing an empty catalog first if
// dir has none. On error it closes the log if it opened it; the caller
// closes pool.
func load(dir string, pool *storage.Pool) (*Engine, error) {
	tmp := filepath.Join(dir, "catalog.tmp")
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("open: remove %s: %v", tmp, err)}
	}
	if _, err := os.Stat(filepath.Join(dir, "catalog")); errors.Is(err, fs.ErrNotExist) {
		if err := refuseWithoutCatalog(dir); err != nil {
			return nil, err
		}
		if err := catalog.Save(dir, catalog.New(), nil); err != nil {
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
	}
	// The hook is read at each save, so the one Open sets afterwards is the
	// one Save calls.
	e.save = func(c *catalog.Catalog) error { return catalog.Save(dir, c, e.hook) }
	names := cat.TableNames()
	for _, name := range names {
		if err := e.openHeap(name); err != nil {
			return nil, err
		}
	}
	log, err := wal.Open(filepath.Join(dir, "wal"))
	if err != nil {
		return nil, err
	}
	e.log = log
	if err := e.replay(); err != nil {
		_ = log.Close()
		return nil, err
	}
	if err := e.deleteOrphans(dir); err != nil {
		_ = log.Close()
		return nil, err
	}
	for _, name := range names {
		if err := e.rebuild(name); err != nil {
			_ = log.Close()
			return nil, err
		}
	}
	return e, nil
}

// refuseWithoutCatalog returns a *dberr.ExecError holding `missing catalog`
// if dir, which has no catalog, holds a `.heap`, `.idx` or `wal` file: a lost
// catalog must never start a new database, whose startup would delete every
// heap file as an orphan.
func refuseWithoutCatalog(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return &dberr.ExecError{Msg: fmt.Sprintf("open: read %s: %v", dir, err)}
	}
	for _, ent := range entries {
		name := ent.Name()
		if name == "wal" || isDataFile(name) {
			return &dberr.ExecError{Msg: fmt.Sprintf("open: missing catalog in %s, which holds %s", dir, name)}
		}
	}
	return nil
}

// isDataFile reports whether name is a heap or index file's name.
func isDataFile(name string) bool {
	return strings.HasSuffix(name, ".heap") || strings.HasSuffix(name, ".idx")
}

// deleteOrphans deletes every `.heap` and `.idx` file of dir that no table
// or index of the catalog names: what a DDL stopped before or after its
// catalog replace leaves behind (Phase 7 startup step 5).
func (e *Engine) deleteOrphans(dir string) error {
	names, err := orphans(dir, e.cat)
	if err != nil {
		return err
	}
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := os.Remove(path); err != nil {
			return &dberr.ExecError{Msg: fmt.Sprintf("open: remove %s: %v", path, err)}
		}
	}
	return nil
}

// orphans returns the names of dir's `.heap` and `.idx` files that no table
// or index of cat names, in directory order.
func orphans(dir string, cat *catalog.Catalog) ([]string, error) {
	keep := map[string]struct{}{}
	for _, name := range cat.TableNames() {
		keep[heapFile(name)] = struct{}{}
		defs, err := cat.Indexes(name)
		if err != nil {
			return nil, err
		}
		for _, def := range defs {
			keep[indexFile(name, def.Name)] = struct{}{}
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("open: read %s: %v", dir, err)}
	}
	var names []string
	for _, ent := range entries {
		name := ent.Name()
		if _, kept := keep[name]; kept || !isDataFile(name) {
			continue
		}
		names = append(names, name)
	}
	return names, nil
}

// openHeap opens the named table's heap.
func (e *Engine) openHeap(name string) error {
	f, err := e.pool.OpenNamed(heapFile(name))
	if err != nil {
		return storageErr(err)
	}
	heap, err := storage.OpenHeap(e.pool, f)
	if err != nil {
		return storageErr(err)
	}
	e.heaps[name] = heap
	return nil
}

// replay applies the log's committed statement, if it holds one, to the
// heaps its records name, each record at its LSN through the live
// statement's heap apply (D-28), then forces those heaps (D-27) and
// truncates the log. A record that names no table or fails to apply is a
// *dberr.ExecError, and the log keeps the statement.
func (e *Engine) replay() error {
	cur, err := e.log.Committed()
	if err != nil {
		// An idle log: no statement to replay.
		return nil
	}
	var touched []*storage.Heap
	for {
		rec, ok, err := cur.Next()
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		heap, found := e.heaps[rec.Table]
		if !found {
			return &dberr.ExecError{Msg: fmt.Sprintf("replay: log record %d names table %q, which the catalog doesn't have", rec.LSN, rec.Table)}
		}
		change, err := storage.DecodeChange(rec.Data)
		if err != nil {
			return storageErr(err)
		}
		if err := applyHeap(heap, change, rec.LSN); err != nil {
			return fmt.Errorf("replay of log record %d: %w", rec.LSN, err)
		}
		if !slices.Contains(touched, heap) {
			touched = append(touched, heap)
		}
	}
	for _, heap := range touched {
		if err := e.pool.FlushFile(heap.File()); err != nil {
			return storageErr(err)
		}
	}
	return e.log.Truncate()
}

// rebuild counts the named table's rows and rebuilds its indexes in
// creation order.
func (e *Engine) rebuild(name string) error {
	t, err := e.cat.Table(name)
	if err != nil {
		return err
	}
	heap, ok := e.heaps[name]
	if !ok {
		return &dberr.ExecError{Msg: fmt.Sprintf("table %q has no heap", name)}
	}
	cols := kinds(t)
	n, err := countRows(heap, cols)
	if err != nil {
		return err
	}
	e.counts[heap.File()] = n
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
