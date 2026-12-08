package index

import (
	"encoding/binary"
	"fmt"
	"slices"

	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Delete removes the entry (key, rid). It fails with an ExecError, changing
// nothing, if key is NULL, of another kind than the tree's, or if the tree
// doesn't hold the entry. A node left underflowing merges with or takes
// entries from an adjacent sibling, up to the root (D-36).
func (t *BTree) Delete(key value.Value, rid storage.RID) error {
	if key.Kind == value.KindNull {
		return &dberr.ExecError{Msg: "btree delete: NULL keys are not indexed"}
	}
	if key.Kind != t.kind {
		return &dberr.ExecError{Msg: fmt.Sprintf("btree delete: key of kind %v in an index of kind %v", key.Kind, t.kind)}
	}
	if err := t.delete(key, rid); err != nil {
		return fmt.Errorf("btree delete: %w", err)
	}
	return nil
}

// delete descends to the leaf holding (key, rid), recording the path (D-35),
// removes the entry and rebalances from that leaf up.
func (t *BTree) delete(key value.Value, rid storage.RID) error {
	id, err := t.root()
	if err != nil {
		return err
	}
	var path []crumb
	for leaf := false; !leaf; {
		err := t.page(id, func(d []byte) error {
			n := node{d}
			i, eq, err := t.find(n, key, rid)
			if err != nil {
				return err
			}
			switch n.kind() {
			case nodeLeaf:
				if !eq {
					return &dberr.ExecError{Msg: fmt.Sprintf("btree index holds no such key with RID (%d, %d)", rid.Page, rid.Slot)}
				}
				leaf = true
				return writeNode(d, nodeLeaf, n.link(), slices.Delete(n.cells(), i, i+1))
			case nodeInner:
				if eq {
					i++ // an entry equal to separator i starts child i+1
				}
				path = append(path, crumb{id, i})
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
	return t.rebalance(id, path)
}

// rebalance fixes node id, the last one changed, whose ancestors are path:
// while a non-root node underflows it merges with an adjacent sibling if
// both fit in one node, which removes a separator from the parent, or else
// shares the pair's cells evenly with it. A root inner node left with one
// child is replaced by that child.
func (t *BTree) rebalance(id storage.PageID, path []crumb) error {
	for len(path) > 0 {
		kind, _, cells, err := t.read(id)
		if err != nil {
			return err
		}
		under, err := underflows(kind, cells)
		if err != nil || !under {
			return err
		}
		parent := path[len(path)-1]
		path = path[:len(path)-1]
		// The pair is children j and j+1, separated by the parent's cell j.
		j := max(parent.at-1, 0)
		var plink, leftID, rightID storage.PageID
		var pcells [][]byte
		err = t.page(parent.id, func(d []byte) error {
			n := node{d}
			plink, pcells, leftID, rightID = n.link(), n.cells(), n.child(j), n.child(j+1)
			return nil
		})
		if err != nil {
			return err
		}
		_, leftLink, left, err := t.read(leftID)
		if err != nil {
			return err
		}
		_, rightLink, right, err := t.read(rightID)
		if err != nil {
			return err
		}
		var comb [][]byte
		var drop int
		var mergedLink storage.PageID
		switch kind {
		case nodeLeaf:
			comb, mergedLink = slices.Concat(left, right), rightLink
		case nodeInner:
			comb = slices.Concat(left, [][]byte{separator(pcells[j], rightLink)}, right)
			drop, mergedLink = 1, leftLink
		default:
			return fmt.Errorf("btree: unhandled node kind %d", kind)
		}
		if !fitsOne(comb) {
			return t.redistribute(kind, leftID, leftLink, rightID, rightLink, comb, drop, parent, j, path)
		}
		if err := t.page(leftID, func(d []byte) error { return writeNode(d, kind, mergedLink, comb) }); err != nil {
			return err
		}
		if err := t.free(rightID); err != nil {
			return err
		}
		pcells = slices.Delete(pcells, j, j+1)
		if err := t.page(parent.id, func(d []byte) error { return writeNode(d, nodeInner, plink, pcells) }); err != nil {
			return err
		}
		id = parent.id
	}
	kind, link, cells, err := t.read(id)
	if err != nil {
		return err
	}
	switch kind {
	case nodeLeaf:
		return nil
	case nodeInner:
		if len(cells) > 0 {
			return nil
		}
		if err := t.setRoot(link); err != nil {
			return err
		}
		return t.free(id)
	default:
		return fmt.Errorf("btree: unhandled node kind %d", kind)
	}
}

// redistribute splits comb, the cells of siblings leftID and rightID (with
// the parent's separator between them for inner nodes, drop = 1), evenly
// between the two and replaces separator j of parent with the new boundary.
func (t *BTree) redistribute(kind nodeKind, leftID, leftLink, rightID, rightLink storage.PageID, comb [][]byte, drop int, parent crumb, j int, path []crumb) error {
	k := splitAt(comb, drop)
	switch kind {
	case nodeLeaf: // the right leaf keeps its sibling link
	case nodeInner: // the right node's leftmost child is the one under the new separator
		rightLink = storage.PageID(binary.LittleEndian.Uint32(comb[k][len(comb[k])-childSize:]))
	default:
		return fmt.Errorf("btree: unhandled node kind %d", kind)
	}
	if err := t.page(leftID, func(d []byte) error { return writeNode(d, kind, leftLink, comb[:k]) }); err != nil {
		return err
	}
	if err := t.page(rightID, func(d []byte) error { return writeNode(d, kind, rightLink, comb[k+drop:]) }); err != nil {
		return err
	}
	up := separator(comb[k], rightID)
	_, plink, pcells, err := t.read(parent.id)
	if err != nil {
		return err
	}
	pcells = slices.Delete(pcells, j, j+1)
	if fitsOne(slices.Insert(slices.Clone(pcells), j, up)) {
		return t.page(parent.id, func(d []byte) error { return writeNode(d, nodeInner, plink, slices.Insert(pcells, j, up)) })
	}
	// A longer separator doesn't fit: the parent splits as on insert.
	if err := t.page(parent.id, func(d []byte) error { return writeNode(d, nodeInner, plink, pcells) }); err != nil {
		return err
	}
	return t.split(parent.id, j, up, path)
}

// underflows reports whether a non-root node of kind k holding cells is too
// empty. With s the largest cell plus its slot and used all cells plus
// slots, a leaf underflows when 2·used + 2s fits the cell area and an inner
// node when 2·used + 3s does: for cells of one size that is fewer than
// ⌊C/2⌋ entries or ⌊Ci/2⌋ children, and an empty node always underflows.
func underflows(k nodeKind, cells [][]byte) (bool, error) {
	var weight int
	switch k {
	case nodeLeaf:
		weight = 2
	case nodeInner:
		weight = 3
	default:
		return false, fmt.Errorf("btree: unhandled node kind %d", k)
	}
	used, s := 0, 0
	for _, c := range cells {
		used += len(c) + nodeSlotSize
		s = max(s, len(c)+nodeSlotSize)
	}
	return 2*used+weight*s <= storage.PageSize-nodeHeader, nil
}

// fitsOne reports whether cells and their slots fit in one node.
func fitsOne(cells [][]byte) bool {
	size := nodeHeader
	for _, c := range cells {
		size += len(c) + nodeSlotSize
	}
	return size <= storage.PageSize
}

// read returns node id's kind, link and a copy of its cells.
func (t *BTree) read(id storage.PageID) (nodeKind, storage.PageID, [][]byte, error) {
	var kind nodeKind
	var link storage.PageID
	var cells [][]byte
	err := t.page(id, func(d []byte) error {
		n := node{d}
		kind, link, cells = n.kind(), n.link(), n.cells()
		return nil
	})
	return kind, link, cells, err
}

// free puts page id on the tree's free list, kept in the meta page and
// chained through the free pages' first bytes, for alloc to reuse.
func (t *BTree) free(id storage.PageID) error {
	return t.page(btreeMeta, func(meta []byte) error {
		return t.page(id, func(d []byte) error {
			copy(d[:4], meta[metaFree:metaFree+4])
			binary.LittleEndian.PutUint32(meta[metaFree:], uint32(id))
			return nil
		})
	})
}
