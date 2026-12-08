// Package engine is the lusql database engine.
package engine

import (
	"errors"
	"fmt"
	"sync"

	"lusql/internal/ast"
	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/parser"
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
}

// Engine is one database: a catalog, one heap per table and one structure
// per index in an in-memory pool, each table's live row count and the statement log, guarded by one
// engine-wide read/write lock (D-41).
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
	}
}

// Execute parses sql as a script and runs its statements in order, each
// bound against the catalog as the earlier ones left it (D-13). It returns
// one Result per statement; a failing statement doesn't stop later ones.
// `.exit;` gives the last Result: nothing after it runs.
func (e *Engine) Execute(sql string) []Result {
	var results []Result
	for _, pr := range parser.ParseScript(sql) {
		if pr.Err != nil {
			results = append(results, Result{Err: pr.Err})
			continue
		}
		r := e.run(pr.Stmt)
		results = append(results, r)
		if r.Tag == TagExit {
			break
		}
	}
	return results
}

// Table returns a copy of the named table's schema, ignoring case, or a
// *dberr.BindError if there is no such table (D-43).
func (e *Engine) Table(name string) (catalog.Table, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.cat.Table(name)
}

// RowCount returns the named table's live row count, ignoring case, as kept
// by the applied changes; it never scans the heap. A missing table yields the
// catalog's *dberr.BindError (D-43).
func (e *Engine) RowCount(table string) (int, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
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
// SELECT and .plan, a write lock for everything else (D-41).
func (e *Engine) run(stmt ast.Statement) Result {
	switch s := stmt.(type) {
	case ast.CreateTable:
		e.mu.Lock()
		defer e.mu.Unlock()
		return Result{Tag: TagCreateTable, Err: e.createTable(s)}
	case ast.DropTable:
		e.mu.Lock()
		defer e.mu.Unlock()
		return Result{Tag: TagDropTable, Err: e.dropTable(s)}
	case ast.AddColumn:
		e.mu.Lock()
		defer e.mu.Unlock()
		return Result{Tag: TagAlterTable, Err: e.addColumn(s)}
	case ast.CreateIndex:
		e.mu.Lock()
		defer e.mu.Unlock()
		return Result{Tag: TagCreateIndex, Err: e.createIndex(s)}
	case ast.Insert:
		e.mu.Lock()
		defer e.mu.Unlock()
		n, err := e.insert(s)
		return Result{Tag: TagInsert, Count: n, Err: err}
	case ast.Update:
		e.mu.Lock()
		defer e.mu.Unlock()
		n, err := e.update(s)
		return Result{Tag: TagUpdate, Count: n, Err: err}
	case ast.Delete:
		e.mu.Lock()
		defer e.mu.Unlock()
		n, err := e.deleteRows(s)
		return Result{Tag: TagDelete, Count: n, Err: err}
	case ast.Select:
		e.mu.RLock()
		defer e.mu.RUnlock()
		return e.selectRows(s)
	case ast.Plan:
		e.mu.RLock()
		defer e.mu.RUnlock()
		return e.planSelect(s.Select)
	case ast.Exit:
		e.mu.Lock()
		defer e.mu.Unlock()
		return Result{Tag: TagExit}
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
