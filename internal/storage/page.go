// Package storage holds the on-disk structures of the engine. This file
// implements the slotted page (D-19, D-20): a fixed header, a slot directory
// growing down from the header, and cells growing up from the end of the page.
// Slot ids never change (D-16); deleted slots are tombstones that inserts
// reuse, lowest id first (D-17). All state lives in the page bytes.
package storage

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"lusql/internal/dberr"
)

// PageSize is the size of every page in bytes (D-19).
const PageSize = 4096

// Header layout (little-endian). Space for the D-24 CRC and the D-28 pageLSN
// is reserved now; neither is written or checked in this step.
const (
	offMagic     = 0  // 4 bytes: pageMagic
	offVersion   = 4  // 2 bytes: format version
	offCRC       = 6  // 4 bytes: reserved for CRC32 (D-24)
	offLSN       = 10 // 8 bytes: reserved for pageLSN (D-28)
	offSlotCount = 18 // 2 bytes: number of directory entries
	offCellStart = 20 // 2 bytes: lowest offset used by cells
	headerSize   = 24
)

// slotSize is the size of one directory entry: cell offset and cell length,
// 2 bytes each. A length of 0 marks a deleted slot (cells are never empty).
const slotSize = 4

// MaxCellSize is the largest cell an empty page accepts.
const MaxCellSize = PageSize - headerSize - slotSize

const pageVersion = 1

var pageMagic = [4]byte{'L', 'S', 'Q', 'P'}

// SlotID identifies a cell within a page. It never changes while the cell lives.
type SlotID uint16

// SlottedPage is a view over a PageSize buffer; every change is made in place.
type SlottedPage struct {
	buf []byte
}

func execErr(format string, args ...any) error {
	return &dberr.ExecError{Msg: "page: " + fmt.Sprintf(format, args...)}
}

func checkLen(buf []byte) error {
	if len(buf) != PageSize {
		return execErr("buffer is %d bytes, want %d", len(buf), PageSize)
	}
	return nil
}

// InitSlottedPage formats buf as an empty page.
func InitSlottedPage(buf []byte) (SlottedPage, error) {
	if err := checkLen(buf); err != nil {
		return SlottedPage{}, err
	}
	clear(buf[:headerSize])
	copy(buf[offMagic:], pageMagic[:])
	binary.LittleEndian.PutUint16(buf[offVersion:], pageVersion)
	p := SlottedPage{buf: buf}
	p.setCellStart(PageSize)
	return p, nil
}

// LoadSlottedPage opens a page previously formatted by InitSlottedPage.
func LoadSlottedPage(buf []byte) (SlottedPage, error) {
	if err := checkLen(buf); err != nil {
		return SlottedPage{}, err
	}
	// Only the magic is checked; version and CRC checks come with D-24.
	if !bytes.Equal(buf[offMagic:offMagic+4], pageMagic[:]) {
		return SlottedPage{}, execErr("buffer is not a formatted page")
	}
	return SlottedPage{buf: buf}, nil
}

// SlotCount returns the number of directory entries, deleted ones included.
func (p SlottedPage) SlotCount() int {
	return int(binary.LittleEndian.Uint16(p.buf[offSlotCount:]))
}

func (p SlottedPage) setSlotCount(n int) {
	binary.LittleEndian.PutUint16(p.buf[offSlotCount:], uint16(n))
}

func (p SlottedPage) cellStart() int {
	return int(binary.LittleEndian.Uint16(p.buf[offCellStart:]))
}

func (p SlottedPage) setCellStart(off int) {
	binary.LittleEndian.PutUint16(p.buf[offCellStart:], uint16(off))
}

// slot returns the offset and length stored in directory entry s.
func (p SlottedPage) slot(s int) (off, n int) {
	e := headerSize + s*slotSize
	return int(binary.LittleEndian.Uint16(p.buf[e:])), int(binary.LittleEndian.Uint16(p.buf[e+2:]))
}

func (p SlottedPage) setSlot(s, off, n int) {
	e := headerSize + s*slotSize
	binary.LittleEndian.PutUint16(p.buf[e:], uint16(off))
	binary.LittleEndian.PutUint16(p.buf[e+2:], uint16(n))
}

// freeSlot returns the lowest deleted slot, or SlotCount() if there is none.
func (p SlottedPage) freeSlot() int {
	count := p.SlotCount()
	for s := 0; s < count; s++ {
		if _, n := p.slot(s); n == 0 {
			return s
		}
	}
	return count
}

// freeBytes returns the bytes not used by the header, the directory or live
// cells, counting holes left by deletes and shrinking updates.
func (p SlottedPage) freeBytes() int {
	count := p.SlotCount()
	free := PageSize - headerSize - count*slotSize
	for s := 0; s < count; s++ {
		_, n := p.slot(s)
		free -= n
	}
	return free
}

// liveSlot checks that s names a live slot and returns its offset and length.
func (p SlottedPage) liveSlot(s SlotID) (off, n int, err error) {
	if int(s) >= p.SlotCount() {
		return 0, 0, execErr("slot %d out of range (%d slots)", s, p.SlotCount())
	}
	off, n = p.slot(int(s))
	if n == 0 {
		return 0, 0, execErr("slot %d is deleted", s)
	}
	return off, n, nil
}

// CanInsert reports whether Insert would accept a cell of n bytes.
func (p SlottedPage) CanInsert(n int) bool {
	if n < 1 {
		return false
	}
	need := n
	if p.freeSlot() == p.SlotCount() {
		need += slotSize
	}
	return need <= p.freeBytes()
}

// Insert stores a copy of cell and returns its slot id, reusing the lowest
// deleted slot if there is one.
func (p SlottedPage) Insert(cell []byte) (SlotID, error) {
	// CanInsert also rejects empty cells.
	if !p.CanInsert(len(cell)) {
		return 0, execErr("cannot insert a %d-byte cell", len(cell))
	}
	s := p.freeSlot()
	need := len(cell)
	if s == p.SlotCount() {
		need += slotSize
	}
	p.makeGap(need)
	if s == p.SlotCount() {
		p.setSlotCount(s + 1)
	}
	p.place(s, cell)
	return SlotID(s), nil
}

// makeGap compacts the page if the space between the directory and the
// cells is smaller than need bytes. The caller has checked that the total
// free space is at least need.
func (p SlottedPage) makeGap(need int) {
	if p.cellStart()-(headerSize+p.SlotCount()*slotSize) < need {
		p.compact()
	}
}

// place writes cell just below the cell area and points slot s at it. The
// caller has made a gap of at least len(cell) bytes with makeGap.
func (p SlottedPage) place(s int, cell []byte) {
	off := p.cellStart() - len(cell)
	copy(p.buf[off:], cell)
	p.setCellStart(off)
	p.setSlot(s, off, len(cell))
}

// compact moves all live cells to the end of the page, removing the holes
// between them. Slot ids are kept; only their offsets change (D-20).
func (p SlottedPage) compact() {
	var tmp [PageSize]byte
	end := PageSize
	for s := 0; s < p.SlotCount(); s++ {
		off, n := p.slot(s)
		if n == 0 {
			continue
		}
		end -= n
		copy(tmp[end:], p.buf[off:off+n])
		p.setSlot(s, end, n)
	}
	copy(p.buf[end:], tmp[end:])
	p.setCellStart(end)
}

// Get returns a copy of the cell in slot s.
func (p SlottedPage) Get(s SlotID) ([]byte, error) {
	off, n, err := p.liveSlot(s)
	if err != nil {
		return nil, err
	}
	return bytes.Clone(p.buf[off : off+n]), nil
}

// Update replaces the cell in slot s, keeping its slot id. On error the page
// is unchanged.
func (p SlottedPage) Update(s SlotID, cell []byte) error {
	off, n, err := p.liveSlot(s)
	if err != nil {
		return err
	}
	if len(cell) == 0 {
		return execErr("empty cell")
	}
	if len(cell) <= n {
		copy(p.buf[off:], cell)
		p.setSlot(int(s), off, len(cell))
		return nil
	}
	if len(cell) > p.freeBytes()+n {
		return execErr("no room to grow slot %d to %d bytes", s, len(cell))
	}
	p.setSlot(int(s), 0, 0)
	p.makeGap(len(cell))
	p.place(int(s), cell)
	return nil
}

// Delete turns slot s into a tombstone; its id is reused by a later Insert.
func (p SlottedPage) Delete(s SlotID) error {
	if _, _, err := p.liveSlot(s); err != nil {
		return err
	}
	p.setSlot(int(s), 0, 0)
	return nil
}
