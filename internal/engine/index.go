package engine

import (
	"context"
	"fmt"

	"lusql/internal/ast"
	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/index"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// structure is an index's data, one file of the engine's pool (D-33). The
// catalog keeps the definition; the engine owns the structure.
type structure interface {
	// insert adds the entry for a non-NULL value v of the row at rid.
	insert(v value.Value, rid storage.RID) error
	// remove deletes the entry for a non-NULL value v of the row at rid.
	remove(v value.Value, rid storage.RID) error
	// check reports whether a non-NULL value v can be inserted: a B+ tree
	// rejects a key over index.MaxKeySize, a hash index accepts any value.
	check(v value.Value) error
	// candidates returns the RIDs of the entries for a non-NULL key of the
	// column's kind. A hash index may return rows of other values with the
	// same hash, so the caller rechecks each row (D-05).
	candidates(key value.Value) ([]storage.RID, error)
	file() storage.FileID
}

// hashIndex keys a hash index by value.Hash (D-05).
type hashIndex struct{ h *index.Hash }

func (x hashIndex) insert(v value.Value, rid storage.RID) error {
	k, err := value.Hash(v)
	if err != nil {
		return err
	}
	return x.h.Insert(k, rid)
}

func (x hashIndex) remove(v value.Value, rid storage.RID) error {
	k, err := value.Hash(v)
	if err != nil {
		return err
	}
	return x.h.Delete(k, rid)
}

func (hashIndex) check(value.Value) error { return nil }

func (x hashIndex) candidates(key value.Value) ([]storage.RID, error) {
	k, err := value.Hash(key)
	if err != nil {
		return nil, err
	}
	return x.h.Lookup(k)
}

func (x hashIndex) file() storage.FileID { return x.h.File() }

// btreeIndex holds (value, RID) entries (D-37) and names its index in the
// key-size error.
type btreeIndex struct {
	t    *index.BTree
	name string
}

func (x btreeIndex) insert(v value.Value, rid storage.RID) error {
	if err := x.check(v); err != nil {
		return err
	}
	return x.t.Insert(v, rid)
}

func (x btreeIndex) remove(v value.Value, rid storage.RID) error {
	return x.t.Delete(v, rid)
}

func (x btreeIndex) check(v value.Value) error {
	if n := index.KeySize(v); n > index.MaxKeySize {
		return &dberr.ExecError{Msg: fmt.Sprintf("index row size %d exceeds maximum %d for index %q", n, index.MaxKeySize, x.name)}
	}
	return nil
}

func (x btreeIndex) candidates(key value.Value) ([]storage.RID, error) {
	b := index.Bound{Value: key, Inclusive: true}
	c, err := x.t.Scan(b, b)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	var rids []storage.RID
	for {
		_, rid, ok, err := c.Next()
		if err != nil {
			return nil, err
		}
		if !ok {
			return rids, nil
		}
		rids = append(rids, rid)
	}
}

func (x btreeIndex) file() storage.FileID { return x.t.File() }

// catalogMethod maps the parsed method to the catalog's.
func catalogMethod(m ast.IndexMethod) (catalog.IndexMethod, error) {
	switch m {
	case ast.IndexHash:
		return catalog.IndexHash, nil
	case ast.IndexBTree:
		return catalog.IndexBTree, nil
	default:
		return 0, &dberr.ExecError{Msg: fmt.Sprintf("create index: unhandled method %d", int(m))}
	}
}

// createIndex binds the table, the column and the name, in that order, then
// creates the index's scratch file, fills it from the table's rows, calls
// the `ddl-file-created` point and replaces the catalog with a copy holding
// the definition, which the engine keeps (Phase 7 statement protocol: the
// catalog names the index only once it is built). The caller holds the
// write lock. If creating or filling fails, the file is dropped and nothing
// changes; from the point on, a hook stop or any error stops the engine
// (D-29). Once the copy accepts the definition it checks ctx before it
// starts (D-49).
func (e *Engine) createIndex(ctx context.Context, s ast.CreateIndex) error {
	method, err := catalogMethod(s.Method)
	if err != nil {
		return err
	}
	def := catalog.Index{Name: s.Name, Table: s.Table, Column: s.Column, Method: method}
	t, heap, err := e.table(s.Table)
	if err != nil {
		return err
	}
	pos, err := t.ColumnIndex(s.Column)
	if err != nil || e.nameTaken(s.Name) {
		// The catalog reports the column or name fault with its message and
		// stores nothing.
		return e.cat.CreateIndex(def)
	}
	cat, err := e.catalogCopy()
	if err != nil {
		return err
	}
	if err := cat.CreateIndex(def); err != nil {
		return err
	}
	if err := cancelled(ctx); err != nil {
		return err
	}
	st, err := e.newStructure(t.Name, def, t.Columns[pos].Type)
	if err != nil {
		return err
	}
	if err := e.fill(st, heap, kinds(t), pos); err != nil {
		_ = e.pool.DropFile(st.file())
		return err
	}
	if err := e.point(pointFileCreated); err != nil {
		return e.stop(err)
	}
	if err := e.replaceCatalog(cat); err != nil {
		return err
	}
	e.indexes[s.Name] = st
	return nil
}

// tableIndex is one index of a table as maintenance sees it: its structure
// and the position of its column in the table's rows.
type tableIndex struct {
	st  structure
	pos int
}

// tableIndexes returns t's indexes in creation order.
func (e *Engine) tableIndexes(t catalog.Table) ([]tableIndex, error) {
	defs, err := e.cat.Indexes(t.Name)
	if err != nil {
		return nil, err
	}
	ixs := make([]tableIndex, len(defs))
	for i, def := range defs {
		pos, err := t.ColumnIndex(def.Column)
		if err != nil {
			return nil, err
		}
		st, ok := e.indexes[def.Name]
		if !ok {
			return nil, &dberr.ExecError{Msg: fmt.Sprintf("index %q has no structure", def.Name)}
		}
		ixs[i] = tableIndex{st: st, pos: pos}
	}
	return ixs, nil
}

// checkKeys checks a planned row image against ixs before COMMIT (D-09
// step 1): the first index, in creation order, that rejects the row's value
// gives the error. A NULL's KeySize is 0, so no index rejects it.
func checkKeys(ixs []tableIndex, row []value.Value) error {
	for _, ix := range ixs {
		if err := ix.st.check(row[ix.pos]); err != nil {
			return err
		}
	}
	return nil
}

// nameTaken reports whether a table or an index has the name.
func (e *Engine) nameTaken(name string) bool {
	_, tableErr := e.cat.Table(name)
	_, indexErr := e.cat.Index(name)
	return tableErr == nil || indexErr == nil
}

// newStructure creates an empty structure for def, an index of the
// lowercase table with a lowercase name, in its scratch file
// `<table>.<index>.idx`, created or truncated. If the structure can't be laid
// out the file is dropped.
func (e *Engine) newStructure(table string, def catalog.Index, kind value.Kind) (structure, error) {
	f, err := e.pool.CreateNamed(indexFile(table, def.Name), storage.Scratch)
	if err != nil {
		return nil, storageErr(err)
	}
	st, err := e.layOut(def, f, kind)
	if err != nil {
		_ = e.pool.DropFile(f)
		return nil, storageErr(err)
	}
	return st, nil
}

// layOut lays out an empty structure for def in the empty file f.
func (e *Engine) layOut(def catalog.Index, f storage.FileID, kind value.Kind) (structure, error) {
	switch def.Method {
	case catalog.IndexHash:
		h, err := index.NewHashIn(e.pool, f)
		if err != nil {
			return nil, err
		}
		return hashIndex{h}, nil
	case catalog.IndexBTree:
		t, err := index.NewBTreeIn(e.pool, f, kind)
		if err != nil {
			return nil, err
		}
		return btreeIndex{t: t, name: def.Name}, nil
	default:
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("create index: unhandled method %v", def.Method)}
	}
}

// fill inserts every row of heap whose column pos isn't NULL (D-38).
func (e *Engine) fill(st structure, heap *storage.Heap, cols []value.Kind, pos int) error {
	cur := heap.Scan(cols)
	defer cur.Close()
	for {
		rid, row, ok, err := cur.Next()
		if err != nil {
			return storageErr(err)
		}
		if !ok {
			return nil
		}
		if row[pos].Kind == value.KindNull {
			continue
		}
		if err := st.insert(row[pos], rid); err != nil {
			return storageErr(err)
		}
	}
}

// dropIndexes drops the structures of ixs, a dropped table's indexes in
// creation order, and their pool files, calling the `file-dropped` point
// after each. Any error stops the engine (D-29). The caller holds the write
// lock; the definitions went with the table.
func (e *Engine) dropIndexes(ixs []catalog.Index) error {
	for _, ix := range ixs {
		st, ok := e.indexes[ix.Name]
		if !ok {
			return e.stop(&dberr.ExecError{Msg: fmt.Sprintf("index %q has no structure", ix.Name)})
		}
		if err := e.dropFile(st.file()); err != nil {
			return err
		}
		delete(e.indexes, ix.Name)
	}
	return nil
}

// IndexLookup returns the full rows, in the current schema and in no
// particular order, whose indexed value equals key, found through the named
// index (any case). A missing index gives the catalog's *dberr.BindError, a
// NULL key no rows, and a key of another kind than the column's a
// *dberr.TypeError (D-43).
func (e *Engine) IndexLookup(name string, key value.Value) ([][]value.Value, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if err := e.available(); err != nil {
		return nil, err
	}
	ix, err := e.cat.Index(name)
	if err != nil {
		return nil, err
	}
	if key.Kind == value.KindNull {
		return nil, nil
	}
	t, heap, err := e.table(ix.Table)
	if err != nil {
		return nil, err
	}
	pos, err := t.ColumnIndex(ix.Column)
	if err != nil {
		return nil, err
	}
	if col := t.Columns[pos].Type; key.Kind != col {
		return nil, &dberr.TypeError{Msg: fmt.Sprintf("cannot compare %v with %v", col, key.Kind)}
	}
	st, ok := e.indexes[ix.Name]
	if !ok {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("index %q has no structure", ix.Name)}
	}
	rids, err := st.candidates(key)
	if err != nil {
		return nil, storageErr(err)
	}
	cols := kinds(t)
	var rows [][]value.Value
	for _, rid := range rids {
		row, err := heap.Get(cols, rid)
		if err != nil {
			return nil, storageErr(err)
		}
		// The recheck: a hash index's entry holds only the value's hash.
		c, err := value.Compare(row[pos], key)
		if err != nil {
			return nil, err
		}
		if c == 0 {
			rows = append(rows, row)
		}
	}
	return rows, nil
}
