package storage

import (
	"encoding/binary"
	"fmt"

	"lusql/internal/dberr"
)

// A Change's encoding (D-28), little-endian throughout (D-21). It carries
// everything Apply needs and nothing about the table, LSN or CRC, which the
// WAL record wraps around it:
//
//	kind   u8
//	rid    u32 page, u16 slot
//	data   u32 page, u16 slot
//	clear  u32 page, u16 slot
//	clears u8 (0 or 1)
//	pages  u32 count, then u32 each
//	row    u32 length, then the bytes
//	chains u32 count, then per chain: u32 count and u32 page ids, then u32
//	       length and the tail bytes
//	frees  u32 count, then u32 each
//
// A kept chain is referenced from the row's inline bytes, not copied.

// Encode returns c as self-contained bytes that DecodeChange turns back into
// c. The slice is new on every call.
func (c Change) Encode() []byte {
	var b []byte
	b = append(b, byte(c.kind))
	b = putRID(b, c.rid)
	b = putRID(b, c.data)
	b = putRID(b, c.clear)
	var clears byte
	if c.clears {
		clears = 1
	}
	b = append(b, clears)
	b = putPages(b, c.pages)
	b = putBytes(b, c.row)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(c.chains)))
	for _, ch := range c.chains {
		b = putPages(b, ch.pages)
		b = putBytes(b, []byte(ch.tail))
	}
	return putPages(b, c.frees)
}

func putRID(b []byte, r RID) []byte {
	b = binary.LittleEndian.AppendUint32(b, uint32(r.Page))
	return binary.LittleEndian.AppendUint16(b, uint16(r.Slot))
}

func putPages(b []byte, ids []PageID) []byte {
	b = binary.LittleEndian.AppendUint32(b, uint32(len(ids)))
	for _, id := range ids {
		b = binary.LittleEndian.AppendUint32(b, uint32(id))
	}
	return b
}

func putBytes(b []byte, p []byte) []byte {
	b = binary.LittleEndian.AppendUint32(b, uint32(len(p)))
	return append(b, p...)
}

// DecodeChange turns the bytes Encode returned back into the Change. It
// validates the kind and every length against the data, and copies what it
// keeps, so data may change afterwards. Bytes that don't hold exactly one
// encoding yield a *dberr.ExecError.
func DecodeChange(data []byte) (Change, error) {
	d := decoder{data: data}
	var c Change
	kind, err := d.byte()
	if err != nil {
		return Change{}, err
	}
	c.kind = ChangeKind(kind)
	switch c.kind {
	case ChangeInsert, ChangeUpdate, ChangeDelete:
	default:
		return Change{}, &dberr.ExecError{Msg: fmt.Sprintf("decode change: unknown kind %d", kind)}
	}
	if c.rid, err = d.rid(); err != nil {
		return Change{}, err
	}
	if c.data, err = d.rid(); err != nil {
		return Change{}, err
	}
	if c.clear, err = d.rid(); err != nil {
		return Change{}, err
	}
	clears, err := d.byte()
	if err != nil {
		return Change{}, err
	}
	c.clears = clears != 0
	if c.pages, err = d.pages(); err != nil {
		return Change{}, err
	}
	if c.row, err = d.bytes(); err != nil {
		return Change{}, err
	}
	n, err := d.count(1)
	if err != nil {
		return Change{}, err
	}
	for range n {
		var ch chain
		if ch.pages, err = d.pages(); err != nil {
			return Change{}, err
		}
		tail, err := d.bytes()
		if err != nil {
			return Change{}, err
		}
		ch.tail = string(tail)
		// Apply writes the tail across exactly these pages.
		if tailPages(InlineTextSize+len(ch.tail)) != len(ch.pages) {
			return Change{}, &dberr.ExecError{Msg: fmt.Sprintf("decode change: a %d-byte tail on %d pages", len(ch.tail), len(ch.pages))}
		}
		c.chains = append(c.chains, ch)
	}
	if c.frees, err = d.pages(); err != nil {
		return Change{}, err
	}
	if len(d.data) != 0 {
		return Change{}, &dberr.ExecError{Msg: fmt.Sprintf("decode change: %d trailing bytes", len(d.data))}
	}
	return c, nil
}

// decoder reads an encoding from the front of data, never past its end.
type decoder struct {
	data []byte
}

// next returns the next n bytes.
func (d *decoder) next(n int) ([]byte, error) {
	if n > len(d.data) {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("decode change: need %d bytes, have %d", n, len(d.data))}
	}
	p := d.data[:n]
	d.data = d.data[n:]
	return p, nil
}

func (d *decoder) byte() (byte, error) {
	p, err := d.next(1)
	if err != nil {
		return 0, err
	}
	return p[0], nil
}

func (d *decoder) rid() (RID, error) {
	p, err := d.next(6)
	if err != nil {
		return RID{}, err
	}
	return RID{Page: PageID(binary.LittleEndian.Uint32(p)), Slot: SlotID(binary.LittleEndian.Uint16(p[4:]))}, nil
}

// count reads a u32 count of items of at least size bytes each, which must
// fit in the rest of the data.
func (d *decoder) count(size int) (int, error) {
	p, err := d.next(4)
	if err != nil {
		return 0, err
	}
	n := uint64(binary.LittleEndian.Uint32(p))
	if n*uint64(size) > uint64(len(d.data)) {
		return 0, &dberr.ExecError{Msg: fmt.Sprintf("decode change: %d items of %d bytes, have %d bytes", n, size, len(d.data))}
	}
	return int(n), nil
}

func (d *decoder) pages() ([]PageID, error) {
	n, err := d.count(4)
	if err != nil {
		return nil, err
	}
	p, _ := d.next(4 * n) // count checked the length
	var ids []PageID
	for i := range n {
		ids = append(ids, PageID(binary.LittleEndian.Uint32(p[4*i:])))
	}
	return ids, nil
}

// bytes returns a copy of the next length-prefixed byte string.
func (d *decoder) bytes() ([]byte, error) {
	n, err := d.count(1)
	if err != nil {
		return nil, err
	}
	p, _ := d.next(n) // count checked the length
	return append([]byte(nil), p...), nil
}
