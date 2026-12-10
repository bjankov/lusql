package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/wal"
)

// OpenReadOnly returns an engine on the data directory dir that never
// creates, writes, truncates or deletes anything in it (D-48). It takes a
// shared lock on dir (D-47; a held one is a *dberr.ExecError `database is
// locked: <dir>`) and refuses a directory that needs recovery: dir missing,
// without a `catalog`, with a `catalog.tmp`, with a `wal` holding a
// committed statement, or with a `.heap` or `.idx` file the catalog doesn't
// reference, each a *dberr.ExecError `needs recovery: <reason>; open it
// once with lusql`. It loads the catalog, opens a read-only pool whose
// scratch files live in a new temporary directory, opens each heap, counts
// its rows and rebuilds its indexes there (D-40). The engine has no file
// log, and every writing statement returns `exec error: read-only
// database`. Options.Hook is ignored. Close removes the scratch directory
// and releases the lock; so does a failed OpenReadOnly.
func OpenReadOnly(dir string, opts Options) (*Engine, error) {
	frames := opts.PoolFrames
	if frames == 0 {
		frames = defaultFrames
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, needsRecovery(fmt.Sprintf("%s is missing", dir))
	}
	lock, err := lockDir(dir, syscall.LOCK_SH)
	if err != nil {
		return nil, err
	}
	cat, err := loadReadOnly(dir)
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	scratch, err := os.MkdirTemp("", "lusql-readonly-")
	if err != nil {
		_ = lock.Close()
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("open: scratch directory: %v", err)}
	}
	e, err := openReadOnlyIn(dir, scratch, cat, frames)
	if err != nil {
		_ = os.RemoveAll(scratch)
		_ = lock.Close()
		return nil, err
	}
	e.lock = lock
	return e, nil
}

// needsRecovery is the error for a directory OpenReadOnly refuses because
// only Open can repair it (D-48).
func needsRecovery(reason string) error {
	return &dberr.ExecError{Msg: fmt.Sprintf("needs recovery: %s; open it once with lusql", reason)}
}

// errReadOnly is what every writing statement on a read-only engine
// returns.
func errReadOnly() error {
	return &dberr.ExecError{Msg: "read-only database"}
}

// loadReadOnly checks that dir needs no recovery and returns its catalog,
// reading files only.
func loadReadOnly(dir string) (*catalog.Catalog, error) {
	if _, err := os.Stat(filepath.Join(dir, "catalog")); errors.Is(err, fs.ErrNotExist) {
		return nil, needsRecovery("no catalog")
	}
	if _, err := os.Lstat(filepath.Join(dir, "catalog.tmp")); err == nil {
		return nil, needsRecovery("a catalog.tmp is left from an interrupted catalog replace")
	}
	n, err := wal.Committed(filepath.Join(dir, "wal"))
	if err != nil {
		return nil, err
	}
	if n > 0 {
		return nil, needsRecovery("wal holds a committed statement")
	}
	cat, err := catalog.Load(dir)
	if err != nil {
		return nil, err
	}
	names, err := orphans(dir, cat)
	if err != nil {
		return nil, err
	}
	if len(names) > 0 {
		return nil, needsRecovery(fmt.Sprintf("%s is not in the catalog", names[0]))
	}
	return cat, nil
}

// openReadOnlyIn builds the read-only engine of dir with catalog cat on a
// read-only pool of frames whose scratch files go in scratch. On error it
// closes the pool; the caller removes scratch.
func openReadOnlyIn(dir, scratch string, cat *catalog.Catalog, frames int) (*Engine, error) {
	pool, err := storage.OpenPoolReadOnly(dir, scratch, frames)
	if err != nil {
		return nil, storageErr(err)
	}
	e := &Engine{
		cat:      cat,
		pool:     pool,
		heaps:    map[string]*storage.Heap{},
		indexes:  map[string]structure{},
		counts:   map[storage.FileID]int{},
		log:      wal.NewMem(),
		save:     func(*catalog.Catalog) error { return errReadOnly() },
		readOnly: true,
		scratch:  scratch,
	}
	names := cat.TableNames()
	for _, name := range names {
		if err := e.openHeap(name); err != nil {
			_ = pool.Close()
			return nil, err
		}
	}
	for _, name := range names {
		if err := e.rebuild(name); err != nil {
			_ = pool.Close()
			return nil, err
		}
	}
	return e, nil
}
