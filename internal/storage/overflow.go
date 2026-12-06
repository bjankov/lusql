package storage

import (
	"encoding/binary"
	"fmt"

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
//	22..32  reserved
//	32..    tail bytes, OverflowDataSize per page (the last page may be partly used)

// InlineTextSize is how many bytes of a TEXT value stay in the row; longer
// values spill their tail into overflow pages.
const InlineTextSize = 256

// OverflowDataSize is how many tail bytes one overflow page holds.
const OverflowDataSize = PageSize - pageHeaderSize

const (
	overflowMagic = 0x4C55534F // "LUSO"
	offNext       = 18
	refSize       = InlineTextSize + 8
)

// isOverflowPage reports whether buf holds an overflow page.
func isOverflowPage(buf []byte) bool {
	return binary.LittleEndian.Uint32(buf[offMagic:]) == overflowMagic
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

// store writes the chain of every spilled value to h and returns the encoded
// inline row pointing at them.
func (s spilledRow) store(h *Heap) ([]byte, error) {
	for _, i := range s.long {
		v := s.orig[i].S
		first, err := h.writeChain(v[InlineTextSize:])
		if err != nil {
			return nil, err
		}
		s.row[i] = value.Text(textRef(v, first))
	}
	return EncodeRow(s.cols, s.row)
}

// writeChain stores tail in newly allocated overflow pages, each linked to the
// next, and returns the first page's id. tail is never empty.
func (h *Heap) writeChain(tail string) (PageID, error) {
	var first PageID
	var prev *Handle
	defer func() {
		if prev != nil {
			prev.Release()
		}
	}()
	for i := 0; i < len(tail); i += OverflowDataSize {
		hd, err := h.pool.Allocate(h.file)
		if err != nil {
			return 0, err
		}
		buf := hd.Data()
		binary.LittleEndian.PutUint32(buf[offMagic:], overflowMagic)
		binary.LittleEndian.PutUint16(buf[offVersion:], pageVersion)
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

// readChain returns n tail bytes from the chain starting at page id.
func (h *Heap) readChain(id PageID, n int) ([]byte, error) {
	out := make([]byte, 0, n)
	for len(out) < n {
		hd, err := h.pool.Fetch(h.file, id)
		if err != nil {
			return nil, err
		}
		buf := hd.Data()
		if !isOverflowPage(buf) {
			hd.Release()
			return nil, &dberr.ExecError{Msg: fmt.Sprintf("heap: page %d is not an overflow page", id)}
		}
		out = append(out, buf[pageHeaderSize:pageHeaderSize+min(n-len(out), OverflowDataSize)]...)
		id = PageID(binary.LittleEndian.Uint32(buf[offNext:]))
		hd.Release()
	}
	return out, nil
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
		ref := []byte(v.S[InlineTextSize:])
		n := int(binary.LittleEndian.Uint32(ref))
		tail, err := h.readChain(PageID(binary.LittleEndian.Uint32(ref[4:])), n-InlineTextSize)
		if err != nil {
			return nil, err
		}
		row[i] = value.Text(v.S[:InlineTextSize] + string(tail))
	}
	return row, nil
}
