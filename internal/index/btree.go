package index

import (
	"encoding/binary"
	"fmt"
	"slices"

	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// MaxKeySize is the largest KeySize a B+ tree accepts: three entries of this
// size, their overhead and a node header fit in one page (D-19).
const MaxKeySize = 1312

// KeySize returns the bytes a value takes as a B+ tree key: 8 for INTEGER,
// 1 for BOOLEAN, a TEXT value's length in bytes and 0 for NULL, which is
// never indexed (D-38).
func KeySize(v value.Value) int {
	switch v.Kind {
	case value.KindNull:
		return 0
	case value.KindInt:
		return 8
	case value.KindText:
		return len(v.S)
	case value.KindBool:
		return 1
	default:
		// No size for an undefined kind; Insert rejects such keys first.
		return 0
	}
}

// Page 0 of a B+ tree file is the meta page, holding the root's page id (the
// root moves when it splits or collapses) and the head of the free list of
// pages merges released. Every other page is a node (see btree_node.go) or
// free.
const (
	btreeMeta storage.PageID = 0
	metaRoot                 = 0
	metaFree                 = 4
)

// BTree is a B+ tree of (value, RID) entries of one value kind, stored in the
// pages of one pool file (D-33, D-34). Entries are unique and ordered by
// value.Compare, then by RID page, then slot (D-37). Inserts descend with a
// breadcrumb stack, without parent pointers (D-35), and leaves link to their
// right sibling. Scans may run concurrently; writers are serialised by the
// engine (D-41).
type BTree struct {
	pool *storage.Pool
	file storage.FileID
	kind value.Kind
}

// Bound is one side of a Scan's range. A NULL Value leaves the side
// unbounded; otherwise Inclusive says whether Value itself is in range.
// Bounds compare values only, never RIDs.
type Bound struct {
	Value     value.Value
	Inclusive bool
}

// NewBTree creates an empty B+ tree for keys of the given kind in a new file
// of p: a meta page and an empty root leaf.
func NewBTree(p *storage.Pool, kind value.Kind) (*BTree, error) {
	if err := checkKind(kind); err != nil {
		return nil, err
	}
	return newBTree(p, p.CreateFile(), kind)
}

// NewBTreeIn creates an empty B+ tree for keys of the given kind in file f
// of p, which must exist and hold no pages; otherwise it returns an
// ExecError and leaves f as it was.
func NewBTreeIn(p *storage.Pool, f storage.FileID, kind value.Kind) (*BTree, error) {
	if err := checkKind(kind); err != nil {
		return nil, err
	}
	if err := checkEmpty(p, f); err != nil {
		return nil, fmt.Errorf("btree create: %w", err)
	}
	return newBTree(p, f, kind)
}

// checkKind returns an ExecError unless a tree can index keys of kind.
func checkKind(kind value.Kind) error {
	switch kind {
	case value.KindInt, value.KindText, value.KindBool:
	case value.KindNull:
		return &dberr.ExecError{Msg: "btree: cannot index kind NULL"}
	default:
		return &dberr.ExecError{Msg: fmt.Sprintf("btree: unhandled kind %v", kind)}
	}
	return nil
}

// newBTree lays out an empty tree in the empty file f: a meta page and an
// empty root leaf.
func newBTree(p *storage.Pool, f storage.FileID, kind value.Kind) (*BTree, error) {
	t := &BTree{pool: p, file: f, kind: kind}
	meta, err := p.Allocate(t.file) // btreeMeta, with an empty free list
	if err != nil {
		return nil, fmt.Errorf("btree create: %w", err)
	}
	meta.Release()
	root, err := t.alloc(func(d []byte) error { return writeNode(d, nodeLeaf, noPage, nil) })
	if err != nil {
		return nil, fmt.Errorf("btree create: %w", err)
	}
	if err := t.setRoot(root); err != nil {
		return nil, fmt.Errorf("btree create: %w", err)
	}
	return t, nil
}

// File returns the pool file holding the tree's pages.
func (t *BTree) File() storage.FileID {
	return t.file
}

// Insert adds the entry (key, rid). It fails with an ExecError, changing
// nothing, if key is NULL, of another kind than the tree's, larger than
// MaxKeySize, or if the tree already holds the entry.
func (t *BTree) Insert(key value.Value, rid storage.RID) error {
	if key.Kind == value.KindNull {
		return &dberr.ExecError{Msg: "btree insert: NULL keys are not indexed"}
	}
	if key.Kind != t.kind {
		return &dberr.ExecError{Msg: fmt.Sprintf("btree insert: key of kind %v in an index of kind %v", key.Kind, t.kind)}
	}
	if n := KeySize(key); n > MaxKeySize {
		return &dberr.ExecError{Msg: fmt.Sprintf("index key size %d exceeds maximum %d", n, MaxKeySize)}
	}
	if err := t.insert(key, rid); err != nil {
		return fmt.Errorf("btree insert: %w", err)
	}
	return nil
}

// crumb records one step of a descent: an inner node and the index of the
// child taken (D-35).
type crumb struct {
	id storage.PageID
	at int
}

// insert descends to the leaf for (key, rid), recording the path, and stores
// the entry there, splitting the leaf if it is full.
func (t *BTree) insert(key value.Value, rid storage.RID) error {
	k, err := encodeKey(key)
	if err != nil {
		return err
	}
	cell := encodeCell(k, rid)
	id, err := t.root()
	if err != nil {
		return err
	}
	var path []crumb
	for {
		var at int
		var next storage.PageID
		var leaf, stored bool
		err := t.access(id, func(d []byte) (bool, error) {
			n := node{d}
			i, eq, err := t.find(n, key, rid)
			if err != nil {
				return false, err
			}
			switch n.kind() {
			case nodeLeaf:
				if eq {
					return false, &dberr.ExecError{Msg: fmt.Sprintf("btree index already holds this key with RID (%d, %d)", rid.Page, rid.Slot)}
				}
				leaf, at = true, i
				if n.fits(len(cell)) {
					n.insertCell(i, cell)
					stored = true
				}
				return stored, nil
			case nodeInner:
				if eq {
					i++ // an entry equal to separator i starts child i+1
				}
				at, next = i, n.child(i)
				return false, nil
			default:
				return false, fmt.Errorf("btree: unhandled node kind %d", n.kind())
			}
		})
		if err != nil {
			return err
		}
		if stored {
			return nil
		}
		if leaf {
			return t.split(id, at, cell, path)
		}
		path = append(path, crumb{id, at})
		id = next
	}
}

// split inserts cell at position at of the full node id, splitting the node
// into two halves and inserting a separator for the new right half into the
// parent, the last node on path. A full parent splits in turn; a split root
// gets a new root above it.
func (t *BTree) split(id storage.PageID, at int, cell []byte, path []crumb) error {
	for {
		kind, link, cells, err := t.read(id)
		if err != nil {
			return err
		}
		cells = slices.Insert(cells, at, cell)
		newID, err := t.alloc(func([]byte) error { return nil })
		if err != nil {
			return err
		}
		var left, right [][]byte
		var leftLink, rightLink storage.PageID
		var mid []byte
		switch kind {
		case nodeLeaf:
			k := splitAt(cells, 0)
			left, right, mid = cells[:k], cells[k:], cells[k]
			leftLink, rightLink = newID, link
		case nodeInner:
			k := splitAt(cells, 1)
			left, right, mid = cells[:k], cells[k+1:], cells[k]
			leftLink = link
			rightLink = storage.PageID(binary.LittleEndian.Uint32(mid[len(mid)-childSize:]))
		default:
			return fmt.Errorf("btree: unhandled node kind %d", kind)
		}
		if err := t.page(newID, func(d []byte) error { return writeNode(d, kind, rightLink, right) }); err != nil {
			return err
		}
		if err := t.page(id, func(d []byte) error { return writeNode(d, kind, leftLink, left) }); err != nil {
			return err
		}
		up := separator(mid, newID)
		if len(path) == 0 {
			return t.newRoot(id, up)
		}
		parent := path[len(path)-1]
		path = path[:len(path)-1]
		stored := false
		err = t.page(parent.id, func(d []byte) error {
			n := node{d}
			if n.fits(len(up)) {
				n.insertCell(parent.at, up)
				stored = true
			}
			return nil
		})
		if err != nil || stored {
			return err
		}
		id, at, cell = parent.id, parent.at, up
	}
}

// newRoot makes an inner node with children left and up's child, separated
// by up's entry, the tree's root.
func (t *BTree) newRoot(left storage.PageID, up []byte) error {
	root, err := t.alloc(func(d []byte) error { return writeNode(d, nodeInner, left, [][]byte{up}) })
	if err != nil {
		return err
	}
	return t.setRoot(root)
}

// find returns the number of n's cells whose entry is below (key, rid), and
// whether the next cell holds (key, rid) itself.
func (t *BTree) find(n node, key value.Value, rid storage.RID) (int, bool, error) {
	lo, hi := 0, n.count()
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		c, err := t.compare(n.cell(m), key, rid)
		if err != nil {
			return 0, false, err
		}
		if c < 0 {
			lo = m + 1
		} else {
			hi = m
		}
	}
	if lo == n.count() {
		return lo, false, nil
	}
	c, err := t.compare(n.cell(lo), key, rid)
	return lo, c == 0, err
}

// compare orders cell's entry against (key, rid): by value.Compare, then by
// RID page, then slot (D-37).
func (t *BTree) compare(cell []byte, key value.Value, rid storage.RID) (int, error) {
	v, r, err := decodeCell(t.kind, cell)
	if err != nil {
		return 0, err
	}
	c, err := value.Compare(v, key)
	if err != nil || c != 0 {
		return c, err
	}
	if r.Page != rid.Page {
		return cmpOrdered(r.Page, rid.Page), nil
	}
	return cmpOrdered(r.Slot, rid.Slot), nil
}

func cmpOrdered[T storage.PageID | storage.SlotID](a, b T) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// Scan returns a cursor over the entries whose value lies within lo and hi,
// in order. A bound of another kind than the tree's (other than NULL) fails
// with an ExecError.
func (t *BTree) Scan(lo, hi Bound) (*Cursor, error) {
	for _, b := range []Bound{lo, hi} {
		if b.Value.Kind != value.KindNull && b.Value.Kind != t.kind {
			return nil, &dberr.ExecError{Msg: fmt.Sprintf("btree scan: bound of kind %v in an index of kind %v", b.Value.Kind, t.kind)}
		}
	}
	c := &Cursor{tree: t, hi: hi}
	if err := t.seek(c, lo); err != nil {
		return nil, fmt.Errorf("btree scan: %w", err)
	}
	return c, nil
}

// seek descends to the leftmost leaf that may hold an entry not below lo and
// loads c with that leaf's entries from the first one not below lo. Every
// later leaf holds only entries not below lo, because the separators chosen
// on the way down are not below it.
func (t *BTree) seek(c *Cursor, lo Bound) error {
	id, err := t.root()
	if err != nil {
		return err
	}
	for leaf := false; !leaf; {
		err := t.view(id, func(d []byte) error {
			n := node{d}
			i, err := t.start(n, lo)
			if err != nil {
				return err
			}
			switch n.kind() {
			case nodeLeaf:
				leaf = true
				return c.load(n, i)
			case nodeInner:
				id = n.child(i)
				return nil
			default:
				return fmt.Errorf("btree: unhandled node kind %d", n.kind())
			}
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// start returns the number of n's cells whose value lies below lo.
func (t *BTree) start(n node, lo Bound) (int, error) {
	a, b := 0, n.count()
	for a < b {
		m := int(uint(a+b) >> 1)
		v, _, err := decodeCell(t.kind, n.cell(m))
		if err != nil {
			return 0, err
		}
		below, err := lo.below(v)
		if err != nil {
			return 0, err
		}
		if below {
			a = m + 1
		} else {
			b = m
		}
	}
	return a, nil
}

// below reports whether v lies below b taken as a lower bound.
func (b Bound) below(v value.Value) (bool, error) {
	if b.Value.Kind == value.KindNull {
		return false, nil
	}
	c, err := value.Compare(v, b.Value)
	return c < 0 || c == 0 && !b.Inclusive, err
}

// above reports whether v lies above b taken as an upper bound.
func (b Bound) above(v value.Value) (bool, error) {
	if b.Value.Kind == value.KindNull {
		return false, nil
	}
	c, err := value.Compare(v, b.Value)
	return c > 0 || c == 0 && !b.Inclusive, err
}

// Shape returns the tree level by level from the root: each level lists its
// nodes left to right, giving an inner node's number of children or a
// leaf's number of entries.
func (t *BTree) Shape() ([][]int, error) {
	root, err := t.root()
	if err != nil {
		return nil, fmt.Errorf("btree shape: %w", err)
	}
	var out [][]int
	for level := []storage.PageID{root}; len(level) > 0; {
		counts := make([]int, 0, len(level))
		var next []storage.PageID
		for _, id := range level {
			err := t.view(id, func(d []byte) error {
				n := node{d}
				switch n.kind() {
				case nodeLeaf:
					counts = append(counts, n.count())
					return nil
				case nodeInner:
					for i := 0; i <= n.count(); i++ {
						next = append(next, n.child(i))
					}
					counts = append(counts, n.count()+1)
					return nil
				default:
					return fmt.Errorf("btree: unhandled node kind %d", n.kind())
				}
			})
			if err != nil {
				return nil, fmt.Errorf("btree shape: %w", err)
			}
		}
		out = append(out, counts)
		level = next
	}
	return out, nil
}

// root returns the root's page id.
func (t *BTree) root() (storage.PageID, error) {
	var root storage.PageID
	err := t.view(btreeMeta, func(d []byte) error {
		root = storage.PageID(binary.LittleEndian.Uint32(d[metaRoot:]))
		return nil
	})
	return root, err
}

// setRoot records id as the root's page id.
func (t *BTree) setRoot(id storage.PageID) error {
	return t.page(btreeMeta, func(d []byte) error {
		binary.LittleEndian.PutUint32(d[metaRoot:], uint32(id))
		return nil
	})
}

// page fetches page id, runs fn on its bytes and releases it dirty (D-26).
func (t *BTree) page(id storage.PageID, fn func([]byte) error) error {
	return t.access(id, func(d []byte) (bool, error) { return true, fn(d) })
}

// view fetches page id, runs fn on its bytes, which fn must not change, and
// releases it clean.
func (t *BTree) view(id storage.PageID, fn func([]byte) error) error {
	return t.access(id, func(d []byte) (bool, error) { return false, fn(d) })
}

// access fetches page id and runs fn on its bytes, then releases it dirty
// (D-26) if fn reports that it changed them, and clean otherwise.
func (t *BTree) access(id storage.PageID, fn func([]byte) (bool, error)) error {
	hd, err := t.pool.Fetch(t.file, id)
	if err != nil {
		return err
	}
	changed, err := fn(hd.Data())
	if changed {
		hd.Release()
	} else {
		hd.ReleaseClean()
	}
	return err
}

// alloc takes a page from the free list, or appends one to the tree's file
// when the list is empty, runs fn on its bytes and returns its id.
func (t *BTree) alloc(fn func([]byte) error) (storage.PageID, error) {
	var id storage.PageID
	err := t.page(btreeMeta, func(meta []byte) error {
		id = storage.PageID(binary.LittleEndian.Uint32(meta[metaFree:]))
		if id == noPage {
			return nil
		}
		return t.page(id, func(d []byte) error {
			copy(meta[metaFree:metaFree+4], d[:4])
			return fn(d)
		})
	})
	if err != nil || id != noPage {
		return id, err
	}
	hd, err := t.pool.Allocate(t.file)
	if err != nil {
		return 0, err
	}
	defer hd.Release()
	return hd.ID(), fn(hd.Data())
}

// Cursor walks a Scan's entries in order, leaf by leaf along the
// right-sibling links. It holds no pin between calls: it keeps a copy of the
// current leaf's entries in range and the page id of the next leaf.
type Cursor struct {
	tree   *BTree
	hi     Bound
	buf    []cursorEntry
	pos    int
	next   storage.PageID
	closed bool
}

type cursorEntry struct {
	v   value.Value
	rid storage.RID
}

// load replaces c's entries with leaf n's from index from on, stopping at the
// first entry above c's upper bound, after which the scan has no next leaf.
func (c *Cursor) load(n node, from int) error {
	c.buf, c.pos, c.next = c.buf[:0], 0, n.link()
	for i := from; i < n.count(); i++ {
		v, rid, err := decodeCell(c.tree.kind, n.cell(i))
		if err != nil {
			return err
		}
		above, err := c.hi.above(v)
		if err != nil {
			return err
		}
		if above {
			c.next = noPage
			return nil
		}
		c.buf = append(c.buf, cursorEntry{v, rid})
	}
	return nil
}

// Next returns the next entry in range and true, or false once the range is
// exhausted or the cursor is closed.
func (c *Cursor) Next() (value.Value, storage.RID, bool, error) {
	for !c.closed {
		if c.pos < len(c.buf) {
			e := c.buf[c.pos]
			c.pos++
			return e.v, e.rid, true, nil
		}
		if c.next == noPage {
			break
		}
		if err := c.tree.view(c.next, func(d []byte) error { return c.load(node{d}, 0) }); err != nil {
			return value.Null(), storage.RID{}, false, fmt.Errorf("btree scan: %w", err)
		}
	}
	return value.Null(), storage.RID{}, false, nil
}

// Close ends the scan; later Nexts return false. Closing again does nothing.
func (c *Cursor) Close() {
	c.closed = true
	c.buf = nil
}
