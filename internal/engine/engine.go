// Package engine is the lusql database engine.
package engine

import (
	"fmt"
	"sync"

	"lusql/internal/ast"
	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/parser"
	"lusql/internal/storage"
	"lusql/internal/value"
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

// Engine is one database: a catalog and one heap per table in an in-memory
// pool, guarded by one engine-wide read/write lock (D-41).
type Engine struct {
	mu    sync.RWMutex
	cat   *catalog.Catalog
	pool  *storage.Pool
	heaps map[string]*storage.Heap // keyed by lowercase table name
}

// New returns an empty engine.
func New() *Engine {
	return &Engine{
		cat:   catalog.New(),
		pool:  storage.NewMemPool(),
		heaps: map[string]*storage.Heap{},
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
		return Result{Tag: TagCreateIndex, Err: notSupported("CREATE INDEX")}
	case ast.Insert:
		e.mu.Lock()
		defer e.mu.Unlock()
		return Result{Tag: TagInsert, Err: notSupported("INSERT")}
	case ast.Update:
		e.mu.Lock()
		defer e.mu.Unlock()
		return Result{Tag: TagUpdate, Err: notSupported("UPDATE")}
	case ast.Delete:
		e.mu.Lock()
		defer e.mu.Unlock()
		return Result{Tag: TagDelete, Err: notSupported("DELETE")}
	case ast.Select:
		e.mu.RLock()
		defer e.mu.RUnlock()
		return Result{Tag: TagSelect, Err: notSupported("SELECT")}
	case ast.Plan:
		e.mu.RLock()
		defer e.mu.RUnlock()
		return Result{Tag: TagPlan, Err: notSupported(".plan")}
	case ast.Exit:
		e.mu.Lock()
		defer e.mu.Unlock()
		return Result{Tag: TagExit}
	default:
		panic(fmt.Sprintf("unhandled node %T", s))
	}
}

// notSupported is the Phase 4 ExecError for a statement kind that doesn't
// run yet.
func notSupported(what string) error {
	return &dberr.ExecError{Msg: what + " is not supported yet"}
}
