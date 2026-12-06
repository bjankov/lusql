package storage

import (
	"encoding/binary"
	"fmt"
	"slices"

	"lusql/internal/dberr"
	"lusql/internal/value"
)

// Large TEXT values (D-22). A TEXT value longer than InlineTextSize keeps its
// first InlineTextSize bytes in the row; the rest (its tail) goes into a chain
// of overflow pages in the heap's own file. In the row, such a value is
// replaced by a reference, stored as an ordinary TEXT field of refSize bytes:
//
//	0..256    the value's first InlineTextSize bytes
//	256..260  the value's full length uint32
//	260..264  the id of the first overflow page uint32
//
// An unspilled TEXT field is at most InlineTextSize bytes, so a field longer
// than that is always a reference.
//
// Overflow page layout, little-endian; the first 32 bytes mirror the slotted
// page header (D-24 magic/version/CRC, D-28 pageLSN) but with a different
// magic, so LoadSlottedPage refuses overflow pages:
//
//	0..4    magic          overflowMagic
//	4..6    format version
//	6..10   CRC32          reserved for D-24 (not written yet)
//	10..18  pageLSN        reserved for D-28 (not written yet)
//	18..22  next page id   the chain's next page; unused on the last page
//	22..26  owner page id  the home RID of the row whose value this is (D-16:
//	26..28  owner slot id  a home RID never changes while the row lives)
//	28..32  reserved
//	32..    tail bytes, OverflowDataSize per page (the last page may be partly used)
//
// The owner lets Delete, which gets no column kinds, find a row's chains.
// When the value is dropped (Delete, or an Update replacing it), its pages
// become free pages: the magic is overwritten with freeMagic, once no live
// row references them, and the page ids go on the heap's in-memory free-page
// list. Free pages are neither slotted nor overflow pages, so the list can be
// rebuilt from page markers alone (D-40), and LoadSlottedPage refuses them.

// InlineTextSize is how many bytes of a TEXT value stay in the row; longer
// values spill their tail into overflow pages.
const InlineTextSize = 256

// OverflowDataSize is how many tail bytes one overflow page holds.
const OverflowDataSize = PageSize - pageHeaderSize

const (
	overflowMagic = 0x4C55534F // "LUSO"
	freeMagic     = 0x4C555346 // "LUSF"
	offNext       = 18
	offOwner      = 22
	refSize       = InlineTextSize + 8
)

// isOverflowPage reports whether buf holds an overflow page.
func isOverflowPage(buf []byte) bool {
	return binary.LittleEndian.Uint32(buf[offMagic:]) == overflowMagic
}

// isFreePage reports whether buf holds a free page.
func isFreePage(buf []byte) bool {
	return binary.LittleEndian.Uint32(buf[offMagic:]) == freeMagic
}

// owner returns the home RID stamped on overflow page buf.
func owner(buf []byte) RID {
	return RID{Page: PageID(binary.LittleEndian.Uint32(buf[offOwner:])), Slot: SlotID(binary.LittleEndian.Uint16(buf[offOwner+4:]))}
}

// textRef builds the inline reference for s whose chain starts at first.
func textRef(s string, first PageID) string {
	b := make([]byte, refSize)
	copy(b, s[:InlineTextSize])
	binary.LittleEndian.PutUint32(b[InlineTextSize:], uint32(len(s)))
	binary.LittleEndian.PutUint32(b[InlineTextSize+4:], uint32(first))
	return string(b)
}

// spilledRow is a row whose long TEXT values are replaced by references whose
// chains are not written yet.
type spilledRow struct {
	cols []value.Kind
	orig []value.Value
	row  []value.Value
	long []int // indexes of the spilled values, ascending
}

// spill validates row against cols and returns it with its long TEXT values
// replaced by references, and the encoded inline row, whose length doesn't
// depend on where the chains go. A row whose inline part exceeds MaxRowSize
// yields a *dberr.ExecError. Nothing is written.
func spill(cols []value.Kind, row []value.Value) (spilledRow, []byte, error) {
	s := spilledRow{cols: cols, orig: row, row: append([]value.Value(nil), row...)}
	for i, v := range row {
		if v.Kind == value.KindText && len(v.S) > InlineTextSize {
			s.long = append(s.long, i)
			s.row[i] = value.Text(textRef(v.S, 0))
		}
	}
	cell, err := EncodeRow(cols, s.row)
	if err != nil {
		return spilledRow{}, nil, err
	}
	if len(cell) > MaxRowSize {
		return spilledRow{}, nil, &dberr.ExecError{Msg: fmt.Sprintf("row is %d bytes inline, max %d", len(cell), MaxRowSize)}
	}
	return s, cell, nil
}

// store writes the chain of every spilled value to h, owned by the row whose
// home is rid, and returns the encoded inline row pointing at them.
func (s spilledRow) store(h *Heap, rid RID) ([]byte, error) {
	for _, i := range s.long {
		v := s.orig[i].S
		first, err := h.writeChain(v[InlineTextSize:], rid)
		if err != nil {
			return nil, err
		}
		s.row[i] = value.Text(textRef(v, first))
	}
	return EncodeRow(s.cols, s.row)
}

// chainPages is how many overflow pages store writes for s.
func (s spilledRow) chainPages() int {
	n := 0
	for _, i := range s.long {
		n += (len(s.orig[i].S) - InlineTextSize + OverflowDataSize - 1) / OverflowDataSize
	}
	return n
}

// writeChain stores tail in overflow pages taken from allocate, each linked
// to the next and stamped with owner, and returns the first page's id. tail is
// never empty.
func (h *Heap) writeChain(tail string, owner RID) (PageID, error) {
	var first PageID
	var prev *Handle
	defer func() {
		if prev != nil {
			prev.Release()
		}
	}()
	for i := 0; i < len(tail); i += OverflowDataSize {
		hd, err := h.allocate()
		if err != nil {
			return 0, err
		}
		buf := hd.Data()
		binary.LittleEndian.PutUint32(buf[offMagic:], overflowMagic)
		binary.LittleEndian.PutUint16(buf[offVersion:], pageVersion)
		binary.LittleEndian.PutUint32(buf[offOwner:], uint32(owner.Page))
		binary.LittleEndian.PutUint16(buf[offOwner+4:], uint16(owner.Slot))
		copy(buf[pageHeaderSize:], tail[i:min(i+OverflowDataSize, len(tail))])
		if prev == nil {
			first = hd.ID()
		} else {
			binary.LittleEndian.PutUint32(prev.Data()[offNext:], uint32(hd.ID()))
			prev.Release()
		}
		prev = hd
	}
	return first, nil
}

// owned returns, ascending, the overflow pages owned by the row whose home is
// rid. Like readChain, it reads without pinning or dirtying pages.
func (h *Heap) owned(rid RID) ([]PageID, error) {
	count, err := h.pool.NumPages(h.file)
	if err != nil {
		return nil, err
	}
	var ids []PageID
	for i := 0; i < count; i++ {
		err := h.pool.read(h.file, PageID(i), func(buf []byte) error {
			if isOverflowPage(buf) && owner(buf) == rid {
				ids = append(ids, PageID(i))
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// release turns pages ids, which no live row references, into free pages
// and adds them to the free-page list.
func (h *Heap) release(ids []PageID) error {
	for _, id := range ids {
		hd, err := h.pool.Fetch(h.file, id)
		if err != nil {
			return err
		}
		binary.LittleEndian.PutUint32(hd.Data()[offMagic:], freeMagic)
		hd.Release()
		i, _ := slices.BinarySearch(h.free, id)
		h.free = slices.Insert(h.free, i, id)
	}
	return nil
}

// readChain returns n tail bytes from the chain starting at page id, and the
// ids of the pages they came from. It reads without pinning, so it doesn't
// mark pages dirty and can serve a Batch's planning.
func (h *Heap) readChain(id PageID, n int) ([]byte, []PageID, error) {
	out := make([]byte, 0, n)
	var ids []PageID
	for len(out) < n {
		err := h.pool.read(h.file, id, func(buf []byte) error {
			if !isOverflowPage(buf) {
				return &dberr.ExecError{Msg: fmt.Sprintf("heap: page %d is not an overflow page", id)}
			}
			out = append(out, buf[pageHeaderSize:pageHeaderSize+min(n-len(out), OverflowDataSize)]...)
			ids = append(ids, id)
			id = PageID(binary.LittleEndian.Uint32(buf[offNext:]))
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return out, ids, nil
}

// expand returns the full value a reference stands for and the pages of its
// chain.
func (h *Heap) expand(ref string) (string, []PageID, error) {
	b := []byte(ref[InlineTextSize:])
	n := int(binary.LittleEndian.Uint32(b))
	tail, ids, err := h.readChain(PageID(binary.LittleEndian.Uint32(b[4:])), n-InlineTextSize)
	if err != nil {
		return "", nil, err
	}
	return ref[:InlineTextSize] + string(tail), ids, nil
}

// reuse keeps the chain of every spilled value equal to the value in the
// same column of old, the row's current EncodeRow bytes: an Update doesn't
// drop such a value, so its reference is copied and its chain is not written
// again. It returns the kept chains' pages. An old row that cols can't
// decode (Update may change the row's shape) keeps nothing.
func (s *spilledRow) reuse(h *Heap, old []byte) ([]PageID, error) {
	prev, err := DecodeRow(s.cols, old)
	if err != nil {
		return nil, nil
	}
	var kept []PageID
	var long []int
	for _, i := range s.long {
		ref := prev[i].S
		if len(ref) == refSize {
			v, ids, err := h.expand(ref)
			if err != nil {
				return nil, err
			}
			if v == s.orig[i].S {
				s.row[i] = value.Text(ref)
				kept = append(kept, ids...)
				continue
			}
		}
		long = append(long, i)
	}
	s.long = long
	return kept, nil
}

// decode decodes an inline row read from the heap and reads back the full
// value of every spilled TEXT field.
func (h *Heap) decode(cols []value.Kind, cell []byte) ([]value.Value, error) {
	row, err := DecodeRow(cols, cell)
	if err != nil {
		return nil, err
	}
	for i, v := range row {
		if len(v.S) <= InlineTextSize {
			continue
		}
		if len(v.S) != refSize {
			return nil, corrupt(fmt.Sprintf("TEXT field %d is %d bytes, neither inline nor a reference", i, len(v.S)))
		}
		full, _, err := h.expand(v.S)
		if err != nil {
			return nil, err
		}
		row[i] = value.Text(full)
	}
	return row, nil
}
