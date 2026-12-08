package engine

import (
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
	if n := index.KeySize(v); n > index.MaxKeySize {
		return &dberr.ExecError{Msg: fmt.Sprintf("index row size %d exceeds maximum %d for index %q", n, index.MaxKeySize, x.name)}
	}
	return x.t.Insert(v, rid)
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
// builds the structure from the table's rows and records the definition. The
// caller holds the write lock. On error nothing is left behind.
func (e *Engine) createIndex(s ast.CreateIndex) error {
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
	st, err := e.newStructure(def, t.Columns[pos].Type)
	if err != nil {
		return err
	}
	if err := e.fill(st, heap, kinds(t), pos); err != nil {
		_ = e.pool.DropFile(st.file())
		return err
	}
	if err := e.cat.CreateIndex(def); err != nil {
		_ = e.pool.DropFile(st.file())
		return err
	}
	e.indexes[s.Name] = st
	return nil
}

// nameTaken reports whether a table or an index has the name.
func (e *Engine) nameTaken(name string) bool {
	_, tableErr := e.cat.Table(name)
	_, indexErr := e.cat.Index(name)
	return tableErr == nil || indexErr == nil
}

// newStructure creates an empty structure for def in a new pool file.
func (e *Engine) newStructure(def catalog.Index, kind value.Kind) (structure, error) {
	switch def.Method {
	case catalog.IndexHash:
		h, err := index.NewHash(e.pool)
		if err != nil {
			return nil, err
		}
		return hashIndex{h}, nil
	case catalog.IndexBTree:
		t, err := index.NewBTree(e.pool, kind)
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

// dropIndexes drops the structures of the table's indexes and their pool
// files. The caller holds the write lock and drops the definitions with the
// table.
func (e *Engine) dropIndexes(table string) error {
	ixs, err := e.cat.Indexes(table)
	if err != nil {
		return err
	}
	for _, ix := range ixs {
		st, ok := e.indexes[ix.Name]
		if !ok {
			return &dberr.ExecError{Msg: fmt.Sprintf("index %q has no structure", ix.Name)}
		}
		if err := e.pool.DropFile(st.file()); err != nil {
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
