// Package engine is the lusql database engine.
package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"lusql/internal/ast"
	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
	"lusql/internal/wal"
)

// Tag names the kind of statement a Result belongs to. TagNone is for a
// statement that failed to parse.
type Tag int

const (
	TagNone Tag = iota
	TagCreateTable
	TagDropTable
	TagAlterTable
	TagCreateIndex
	TagInsert
	TagUpdate
	TagDelete
	TagSelect
	TagPlan
	TagExit
)

// Result is the outcome of one statement of a script.
type Result struct {
	Tag     Tag
	Columns []string
	Rows    [][]value.Value
	Count   int
	Plan    []string
	Err     error
	// Truncated is set on a SELECT that Limits.MaxRows cut short: at
	// least one more row existed.
	Truncated bool
}

// Engine is one database: a catalog, one heap per table and one structure
// per index in its pool (in memory for New, on disk for Open), each table's
// live row count and the statement log, guarded by one engine-wide
// read/write lock (D-41).
type Engine struct {
	mu    sync.RWMutex
	cat   *catalog.Catalog
	pool  *storage.Pool
	heaps map[string]*storage.Heap // keyed by lowercase table name
	// indexes holds each index's structure, keyed by lowercase index name;
	// the catalog holds the definitions.
	indexes map[string]structure
	// counts is derived state (D-40): each heap's live rows, kept by the
	// changes applied after COMMIT (D-09 step 4), never persisted.
	counts map[storage.FileID]int
	log    *wal.Log
	// save makes a DDL statement's new catalog durable before the engine
	// keeps it (D-30); New's does nothing.
	save func(*catalog.Catalog) error
	// hook, if set, is called at each crash point (Options.Hook).
	hook func(point string) error
	// stopErr is the error that stopped the engine (D-29), nil while it
	// runs.
	stopErr error
	closed  bool
	// lock is the data directory, open and flocked while Open's engine
	// holds it (D-47); nil for New, and once a stop or Close releases it.
	lock *os.File
	// readOnly is set by OpenReadOnly: every writing statement is refused
	// (D-48).
	readOnly bool
	// scratch is OpenReadOnly's private directory of index scratch files,
	// removed by Close; empty for New and Open.
	scratch string
}

// New returns an empty engine.
func New() *Engine {
	return &Engine{
		cat:     catalog.New(),
		pool:    storage.NewMemPool(),
		heaps:   map[string]*storage.Heap{},
		indexes: map[string]structure{},
		counts:  map[storage.FileID]int{},
		log:     wal.NewMem(),
		save:    func(*catalog.Catalog) error { return nil },
	}
}

// errClosed is what every call on a closed engine returns.
func errClosed() error {
	return &dberr.ExecError{Msg: "engine closed"}
}

// Close closes the engine's pool and log. Afterwards every statement that
// parses, Table, RowCount and IndexLookup return `exec error: engine
// closed`; Close again returns nil. It releases the directory lock if a
// stop hasn't already (D-47). On a stopped engine Close writes
// nothing (neither does a running one) and returns nil whatever closing the
// files gives, since the stop has already been reported.
func (e *Engine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	err := errors.Join(e.pool.Close(), e.log.Close(), e.removeScratch(), e.unlock())
	if e.stopErr != nil {
		return nil
	}
	return err
}

// removeScratch removes OpenReadOnly's scratch directory, if e has one.
func (e *Engine) removeScratch() error {
	if e.scratch == "" {
		return nil
	}
	if err := os.RemoveAll(e.scratch); err != nil {
		return &dberr.ExecError{Msg: fmt.Sprintf("close: remove scratch: %v", err)}
	}
	return nil
}

// PoolStats returns the counters of the engine's pool (D-25).
func (e *Engine) PoolStats() storage.PoolStats {
	return e.pool.Stats()
}

// ResidentPages returns how many pages of the engine's files on disk are in
// a frame now.
func (e *Engine) ResidentPages() int {
	return e.pool.ResidentPages()
}

// Execute parses sql as a script and runs its statements in order, each
// bound against the catalog as the earlier ones left it (D-13). It returns
// one Result per statement; a failing statement doesn't stop later ones.
// `.exit;` gives the last Result: nothing after it runs. It is
// ExecuteContext without a deadline or a row cap.
func (e *Engine) Execute(sql string) []Result {
	return e.ExecuteContext(context.Background(), sql, Limits{})
}

// Table returns a copy of the named table's schema, ignoring case, or a
// *dberr.BindError if there is no such table (D-43).
func (e *Engine) Table(name string) (catalog.Table, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if err := e.available(); err != nil {
		return catalog.Table{}, err
	}
	return e.cat.Table(name)
}

// Tables returns a copy of every table's schema, sorted by lowercase name;
// an engine without tables gives an empty slice.
func (e *Engine) Tables() ([]catalog.Table, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if err := e.available(); err != nil {
		return nil, err
	}
	names := e.cat.TableNames()
	tables := make([]catalog.Table, len(names))
	for i, name := range names {
		t, err := e.cat.Table(name)
		if err != nil {
			return nil, err
		}
		tables[i] = t
	}
	return tables, nil
}

// Indexes returns the named table's index definitions sorted by name,
// ignoring the table name's case, or a *dberr.BindError if there is no
// such table (D-43).
func (e *Engine) Indexes(table string) ([]catalog.Index, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if err := e.available(); err != nil {
		return nil, err
	}
	ixs, err := e.cat.Indexes(table)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(ixs, func(a, b catalog.Index) int { return strings.Compare(a.Name, b.Name) })
	return ixs, nil
}

// RowCount returns the named table's live row count, ignoring case, as kept
// by the applied changes; it never scans the heap. A missing table yields the
// catalog's *dberr.BindError (D-43).
func (e *Engine) RowCount(table string) (int, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if err := e.available(); err != nil {
		return 0, err
	}
	_, heap, err := e.table(table)
	if err != nil {
		return 0, err
	}
	n, ok := e.counts[heap.File()]
	if !ok {
		return 0, &dberr.ExecError{Msg: fmt.Sprintf("table %q has no row count", table)}
	}
	return n, nil
}

// run executes one parsed statement under the engine lock: a read lock for
// SELECT and .plan, a write lock for everything else (D-41). On a closed or
// stopped engine it returns the statement's Tag with that error; then, on a
// read-only engine, a writing statement returns `exec error: read-only
// database` before it is bound (D-48). ctx and lim are ExecuteContext's:
// every statement but `.plan` and `.exit;` checks ctx (D-49), and lim caps
// a SELECT's rows.
func (e *Engine) run(ctx context.Context, stmt ast.Statement, lim Limits) Result {
	tag := tagOf(stmt)
	writes := false
	switch tag {
	case TagSelect, TagPlan:
		e.mu.RLock()
		defer e.mu.RUnlock()
	case TagExit:
		e.mu.Lock()
		defer e.mu.Unlock()
	case TagCreateTable, TagDropTable, TagAlterTable, TagCreateIndex, TagInsert, TagUpdate, TagDelete:
		writes = true
		e.mu.Lock()
		defer e.mu.Unlock()
	default:
		return Result{Tag: tag, Err: &dberr.ExecError{Msg: fmt.Sprintf("run: unhandled tag %v", tag)}}
	}
	if err := e.available(); err != nil {
		return Result{Tag: tag, Err: err}
	}
	if writes && e.readOnly {
		return Result{Tag: tag, Err: errReadOnly()}
	}
	switch s := stmt.(type) {
	case ast.CreateTable:
		return Result{Tag: tag, Err: e.createTable(ctx, s)}
	case ast.DropTable:
		return Result{Tag: tag, Err: e.dropTable(ctx, s)}
	case ast.AddColumn:
		return Result{Tag: tag, Err: e.addColumn(ctx, s)}
	case ast.CreateIndex:
		return Result{Tag: tag, Err: e.createIndex(ctx, s)}
	case ast.Insert:
		n, err := e.insert(ctx, s)
		return Result{Tag: tag, Count: n, Err: err}
	case ast.Update:
		n, err := e.update(ctx, s)
		return Result{Tag: tag, Count: n, Err: err}
	case ast.Delete:
		n, err := e.deleteRows(ctx, s)
		return Result{Tag: tag, Count: n, Err: err}
	case ast.Select:
		return e.selectRows(ctx, s, lim)
	case ast.Plan:
		return e.planSelect(s.Select)
	case ast.Exit:
		return Result{Tag: tag}
	default:
		panic(fmt.Sprintf("unhandled node %T", s))
	}
}

// tagOf returns the Tag of a parsed statement's kind.
func tagOf(stmt ast.Statement) Tag {
	switch s := stmt.(type) {
	case ast.CreateTable:
		return TagCreateTable
	case ast.DropTable:
		return TagDropTable
	case ast.AddColumn:
		return TagAlterTable
	case ast.CreateIndex:
		return TagCreateIndex
	case ast.Insert:
		return TagInsert
	case ast.Update:
		return TagUpdate
	case ast.Delete:
		return TagDelete
	case ast.Select:
		return TagSelect
	case ast.Plan:
		return TagPlan
	case ast.Exit:
		return TagExit
	default:
		panic(fmt.Sprintf("unhandled node %T", s))
	}
}

// table returns the named table's schema and its heap. A missing table
// yields the catalog's *dberr.BindError.
func (e *Engine) table(name string) (catalog.Table, *storage.Heap, error) {
	t, err := e.cat.Table(name)
	if err != nil {
		return catalog.Table{}, nil, err
	}
	heap, ok := e.heaps[t.Name]
	if !ok {
		return catalog.Table{}, nil, &dberr.ExecError{Msg: fmt.Sprintf("table %q has no heap", t.Name)}
	}
	return t, heap, nil
}

// kinds returns the column kinds of t in declared order.
func kinds(t catalog.Table) []value.Kind {
	ks := make([]value.Kind, len(t.Columns))
	for i, col := range t.Columns {
		ks[i] = col.Type
	}
	return ks
}

// storageErr unwraps a storage error to the *dberr.ExecError inside it, so
// that Error() starts with the kind's prefix (Phase 4 conventions).
func storageErr(err error) error {
	var ee *dberr.ExecError
	if errors.As(err, &ee) {
		return ee
	}
	return err
}
