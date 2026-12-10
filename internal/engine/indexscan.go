package engine

import (
	"context"
	"fmt"

	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/index"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// indexScan is the Volcano operator that reads a table's rows through an
// index (D-08): the full row at each candidate RID, read from the heap with
// the catalog's current column kinds, so columns added by ALTER read NULL
// (D-18). It checks ctx before it returns each row (D-49). Open may be
// called again after Close.
type indexScan struct {
	ctx  context.Context
	heap *storage.Heap
	cols []value.Kind
	path accessPath
	rids ridSource
	err  error
}

// accessPath is how an indexScan finds its candidate rows, and which of
// them it keeps.
type accessPath interface {
	open() (ridSource, error)
	keeps(row []value.Value) (bool, error)
}

// ridSource yields an index scan's candidate RIDs.
type ridSource interface {
	next() (storage.RID, bool, error)
	close()
}

// hashLookup finds the rows whose column pos equals the non-NULL key
// through an index's candidates. A hash index holds only value.Hash of each
// value, so each candidate row is rechecked with value.Compare (D-05); a B+
// tree's candidates are every entry with that value (D-37), all kept.
type hashLookup struct {
	st  structure
	pos int
	key value.Value
}

func (h hashLookup) open() (ridSource, error) {
	rids, err := h.st.candidates(h.key)
	if err != nil {
		return nil, err
	}
	return &ridList{rids: rids}, nil
}

func (h hashLookup) keeps(row []value.Value) (bool, error) {
	c, err := value.Compare(row[h.pos], h.key)
	if err != nil {
		return false, err
	}
	return c == 0, nil
}

// btreeRange finds the rows whose value lies between lo and hi through a B+
// tree. Its entries hold the values themselves, so every candidate is kept.
type btreeRange struct {
	t      *index.BTree
	lo, hi index.Bound
}

func (b btreeRange) open() (ridSource, error) {
	c, err := b.t.Scan(b.lo, b.hi)
	if err != nil {
		return nil, err
	}
	return btreeCursor{c}, nil
}

func (btreeRange) keeps([]value.Value) (bool, error) { return true, nil }

// ridList yields the RIDs of a slice in order.
type ridList struct {
	rids []storage.RID
	i    int
}

func (l *ridList) next() (storage.RID, bool, error) {
	if l.i == len(l.rids) {
		return storage.RID{}, false, nil
	}
	l.i++
	return l.rids[l.i-1], true, nil
}

func (l *ridList) close() {}

// btreeCursor yields the RIDs of a B+ tree scan in key order.
type btreeCursor struct{ c *index.Cursor }

func (b btreeCursor) next() (storage.RID, bool, error) {
	_, rid, ok, err := b.c.Next()
	return rid, ok, err
}

func (b btreeCursor) close() { b.c.Close() }

// pathOf is the accessPath that serves a's conjuncts on the column at pos:
// a hash lookup of the `=`'s literal, or a B+ tree scan between a's
// tightest bounds.
func pathOf(a *access) (accessPath, error) {
	switch a.def.Method {
	case catalog.IndexHash:
		return hashLookup{st: a.st, pos: a.served[0].pos, key: a.served[0].lit}, nil
	case catalog.IndexBTree:
		bt, ok := a.st.(btreeIndex)
		if !ok {
			return nil, &dberr.ExecError{Msg: fmt.Sprintf("index %q is not a B+ tree", a.def.Name)}
		}
		lo, hi, err := a.bounds()
		if err != nil {
			return nil, err
		}
		return btreeRange{t: bt.t, lo: lo, hi: hi}, nil
	default:
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("index scan: unhandled method %v", a.def.Method)}
	}
}

// Open starts the scan; an error is returned by the first Next, and the
// scan yields nothing.
func (s *indexScan) Open() {
	s.rids, s.err = s.path.open()
	if s.err != nil {
		s.rids = &ridList{}
	}
}

// Next returns the next kept row, or ok == false once every candidate was
// read; the cancelled error instead of a row once ctx is done.
func (s *indexScan) Next() ([]value.Value, bool, error) {
	if s.err != nil {
		return nil, false, storageErr(s.err)
	}
	for {
		rid, ok, err := s.rids.next()
		if err != nil || !ok {
			return nil, false, storageErr(err)
		}
		row, err := s.heap.Get(s.cols, rid)
		if err != nil {
			return nil, false, storageErr(err)
		}
		keep, err := s.path.keeps(row)
		if err != nil {
			return nil, false, err
		}
		if keep {
			if err := cancelled(s.ctx); err != nil {
				return nil, false, err
			}
			return row, true, nil
		}
	}
}

// Close ends the scan.
func (s *indexScan) Close() {
	s.rids.close()
}
