package index

import (
	"encoding/binary"
	"fmt"

	"lusql/internal/storage"
	"lusql/internal/value"
)

// Layout of a B+ tree node page (D-19: 4 KiB pages), little-endian:
//
//	0       node kind (leaf or inner)
//	1       cell trailer: bytes after a cell's entry (an inner cell's child)
//	2..4    cell count
//	4..8    link: a leaf's right sibling, an inner node's leftmost child
//	8..10   cell start: lowest offset of the cell area
//	10..16  reserved
//	16..    sorted slot array, 2 bytes per cell: the cell's offset
//	...     free space
//	..4096  cells, growing down from the end of the page
//
// A leaf cell is an entry: key length (2), key bytes, RID page (4) and RID
// slot (2). An inner cell is a separator entry followed by the page id (4)
// of the child holding entries from that separator up to the next one; the
// leftmost child holds the entries below the first separator. A node that
// loses cells is rewritten whole, so the cell area has no holes.
const (
	offNodeKind  = 0
	offTrailer   = 1
	offNodeCount = 2
	offNodeLink  = 4
	offNodeFree  = 8
	nodeHeader   = 16

	nodeSlotSize = 2
	keyLenSize   = 2
	ridSize      = 6
	childSize    = 4

	// noPage ends a sibling chain: page 0 is the meta page, never a node.
	noPage storage.PageID = 0
)

// nodeKind tells leaves from inner nodes.
type nodeKind uint8

const (
	nodeLeaf nodeKind = iota + 1
	nodeInner
)

// node views a page's bytes as a B+ tree node.
type node struct {
	d []byte
}

// trailer returns the bytes a cell of a node of kind k has after its entry.
func (k nodeKind) trailer() (int, error) {
	switch k {
	case nodeLeaf:
		return 0, nil
	case nodeInner:
		return childSize, nil
	default:
		return 0, fmt.Errorf("btree: unhandled node kind %d", k)
	}
}

// initNode formats d as an empty node of kind k with the given link.
func initNode(d []byte, k nodeKind, link storage.PageID) (node, error) {
	tr, err := k.trailer()
	if err != nil {
		return node{}, err
	}
	n := node{d}
	d[offNodeKind] = byte(k)
	d[offTrailer] = byte(tr)
	n.setCount(0)
	n.setLink(link)
	binary.LittleEndian.PutUint16(d[offNodeFree:], storage.PageSize)
	return n, nil
}

func (n node) kind() nodeKind {
	return nodeKind(n.d[offNodeKind])
}

func (n node) count() int {
	return int(binary.LittleEndian.Uint16(n.d[offNodeCount:]))
}

func (n node) setCount(c int) {
	binary.LittleEndian.PutUint16(n.d[offNodeCount:], uint16(c))
}

func (n node) link() storage.PageID {
	return storage.PageID(binary.LittleEndian.Uint32(n.d[offNodeLink:]))
}

func (n node) setLink(id storage.PageID) {
	binary.LittleEndian.PutUint32(n.d[offNodeLink:], uint32(id))
}

// cellStart returns the lowest offset of the cell area (PageSize when the
// node is empty).
func (n node) cellStart() int {
	return int(binary.LittleEndian.Uint16(n.d[offNodeFree:]))
}

// cell returns cell i's bytes, sharing the page.
func (n node) cell(i int) []byte {
	off := int(binary.LittleEndian.Uint16(n.d[nodeHeader+i*nodeSlotSize:]))
	size := keyLenSize + int(binary.LittleEndian.Uint16(n.d[off:])) + ridSize + int(n.d[offTrailer])
	return n.d[off : off+size]
}

// cells returns copies of all cells in order.
func (n node) cells() [][]byte {
	out := make([][]byte, n.count())
	for i := range out {
		out[i] = append([]byte(nil), n.cell(i)...)
	}
	return out
}

// child returns the page id of an inner node's child i (0 is the leftmost).
func (n node) child(i int) storage.PageID {
	if i == 0 {
		return n.link()
	}
	c := n.cell(i - 1)
	return storage.PageID(binary.LittleEndian.Uint32(c[len(c)-childSize:]))
}

// fits reports whether a cell of size bytes and its slot fit in the free
// space.
func (n node) fits(size int) bool {
	return nodeHeader+(n.count()+1)*nodeSlotSize+size <= n.cellStart()
}

// insertCell stores cell at position i, shifting later slots right. The
// caller has checked that it fits.
func (n node) insertCell(i int, cell []byte) {
	c := n.count()
	off := n.cellStart() - len(cell)
	copy(n.d[off:], cell)
	binary.LittleEndian.PutUint16(n.d[offNodeFree:], uint16(off))
	slots := n.d[nodeHeader:]
	copy(slots[(i+1)*nodeSlotSize:(c+1)*nodeSlotSize], slots[i*nodeSlotSize:c*nodeSlotSize])
	binary.LittleEndian.PutUint16(slots[i*nodeSlotSize:], uint16(off))
	n.setCount(c + 1)
}

// writeNode rewrites d as a node of kind k holding cells, in order.
func writeNode(d []byte, k nodeKind, link storage.PageID, cells [][]byte) error {
	n, err := initNode(d, k, link)
	if err != nil {
		return err
	}
	for i, c := range cells {
		n.insertCell(i, c)
	}
	return nil
}

// encodeCell builds a leaf cell for (key, rid).
func encodeCell(key []byte, rid storage.RID) []byte {
	c := make([]byte, keyLenSize, keyLenSize+len(key)+ridSize+childSize)
	binary.LittleEndian.PutUint16(c, uint16(len(key)))
	c = append(c, key...)
	c = binary.LittleEndian.AppendUint32(c, uint32(rid.Page))
	return binary.LittleEndian.AppendUint16(c, uint16(rid.Slot))
}

// separator turns cell (of a leaf or an inner node) into an inner cell with
// the same entry pointing at child.
func separator(cell []byte, child storage.PageID) []byte {
	n := keyLenSize + int(binary.LittleEndian.Uint16(cell)) + ridSize
	s := append(make([]byte, 0, n+childSize), cell[:n]...)
	return binary.LittleEndian.AppendUint32(s, uint32(child))
}

// decodeCell returns the entry in cell for a tree of the given kind.
func decodeCell(kind value.Kind, cell []byte) (value.Value, storage.RID, error) {
	n := int(binary.LittleEndian.Uint16(cell))
	v, err := decodeKey(kind, cell[keyLenSize:keyLenSize+n])
	if err != nil {
		return value.Value{}, storage.RID{}, err
	}
	r := cell[keyLenSize+n:]
	return v, storage.RID{
		Page: storage.PageID(binary.LittleEndian.Uint32(r)),
		Slot: storage.SlotID(binary.LittleEndian.Uint16(r[4:])),
	}, nil
}

// encodeKey returns the stored bytes of key, whose kind the caller has
// checked; their length is KeySize(key).
func encodeKey(key value.Value) ([]byte, error) {
	switch key.Kind {
	case value.KindInt:
		return binary.LittleEndian.AppendUint64(nil, uint64(key.I)), nil
	case value.KindText:
		return []byte(key.S), nil
	case value.KindBool:
		if key.B {
			return []byte{1}, nil
		}
		return []byte{0}, nil
	case value.KindNull:
		return nil, fmt.Errorf("btree: cannot encode a NULL key")
	default:
		return nil, fmt.Errorf("btree: unhandled kind %v", key.Kind)
	}
}

// decodeKey is the inverse of encodeKey for a tree of the given kind.
func decodeKey(kind value.Kind, b []byte) (value.Value, error) {
	switch kind {
	case value.KindInt:
		return value.Int(int64(binary.LittleEndian.Uint64(b))), nil
	case value.KindText:
		return value.Text(string(b)), nil
	case value.KindBool:
		return value.Bool(b[0] != 0), nil
	case value.KindNull:
		return value.Value{}, fmt.Errorf("btree: cannot decode a NULL key")
	default:
		return value.Value{}, fmt.Errorf("btree: unhandled kind %v", kind)
	}
}

// splitAt chooses where to split cells, which don't fit in one node: the
// left half is cells[:k] and the right half cells[k+drop:], where drop is 1
// for an inner node (cells[k] moves up to the parent) and 0 for a leaf. It
// returns the k, leaving each half at least one cell, that makes the halves'
// sizes (cells and slots) closest, so for cells of one size the halves'
// counts differ by at most one.
func splitAt(cells [][]byte, drop int) int {
	total := 0
	for _, c := range cells {
		total += len(c) + nodeSlotSize
	}
	best, bestDiff := 1, -1
	left := 0
	for k := 1; k+drop < len(cells); k++ {
		left += len(cells[k-1]) + nodeSlotSize
		right := total - left
		if drop == 1 {
			right -= len(cells[k]) + nodeSlotSize
		}
		diff := max(left-right, right-left)
		if bestDiff < 0 || diff < bestDiff {
			best, bestDiff = k, diff
		}
	}
	return best
}
