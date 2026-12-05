package storage

import (
	"encoding/binary"
	"fmt"

	"lusql/internal/dberr"
)

// Slotted page layout (D-19, D-20), little-endian throughout:
//
//	0..4    magic          identifies an initialised page
//	4..6    format version
//	6..10   CRC32          reserved for D-24 (not written yet)
//	10..18  pageLSN        reserved for D-28 (not written yet)
//	18..20  slot count     directory entries, live or deleted
//	20..22  cell start     lowest offset of the cell area
//	22..32  reserved
//	32..    slot directory, 4 bytes per slot: cell offset uint16, length uint16
//	...     free space
//	..4096  cells, growing down from the end of the page
//
// A deleted slot (D-17 tombstone) has offset 0; no cell can start inside the
// header, so 0 never names a live cell. The free-slot list is the set of
// tombstones in the directory; Insert takes the lowest one. Slots are never
// removed, so slot ids stay stable (D-16), and compaction moves cells but
// keeps their directory entries.

// PageSize is the size of every page in bytes (D-19).
const PageSize = 4096

const (
	pageMagic       = 0x4C555350 // "LUSP"
	pageVersion     = 1
	offMagic        = 0
	offVersion      = 4
	offSlotCount    = 18
	offCellStart    = 20
	pageHeaderSize  = 32
	slotEntrySize   = 4
	slotEntryLength = 2
)

// MaxCellSize is the largest cell an empty page accepts: the whole page minus
// the header and one directory entry.
const MaxCellSize = PageSize - pageHeaderSize - slotEntrySize

// SlotID names a cell within a page; it never changes while the cell lives.
type SlotID uint16

// SlottedPage views a PageSize buffer as a slotted page. All state lives in
// the buffer, so several SlottedPages over one buffer share it.
type SlottedPage struct {
	buf []byte
}

func checkPageLen(buf []byte) error {
	if len(buf) != PageSize {
		return &dberr.ExecError{Msg: fmt.Sprintf("page: buffer is %d bytes, want %d", len(buf), PageSize)}
	}
	return nil
}

// InitSlottedPage formats buf as an empty slotted page.
func InitSlottedPage(buf []byte) (SlottedPage, error) {
	if err := checkPageLen(buf); err != nil {
		return SlottedPage{}, err
	}
	binary.LittleEndian.PutUint32(buf[offMagic:], pageMagic)
	binary.LittleEndian.PutUint16(buf[offVersion:], pageVersion)
	p := SlottedPage{buf: buf}
	p.setSlotCount(0)
	p.setCellStart(PageSize)
	return p, nil
}

// LoadSlottedPage views buf, which must hold an initialised page.
func LoadSlottedPage(buf []byte) (SlottedPage, error) {
	if err := checkPageLen(buf); err != nil {
		return SlottedPage{}, err
	}
	if binary.LittleEndian.Uint32(buf[offMagic:]) != pageMagic {
		return SlottedPage{}, &dberr.ExecError{Msg: "page: not an initialised slotted page"}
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

func (p SlottedPage) entry(s SlotID) (off, n int) {
	e := pageHeaderSize + int(s)*slotEntrySize
	return int(binary.LittleEndian.Uint16(p.buf[e:])), int(binary.LittleEndian.Uint16(p.buf[e+slotEntryLength:]))
}

func (p SlottedPage) setEntry(s SlotID, off, n int) {
	e := pageHeaderSize + int(s)*slotEntrySize
	binary.LittleEndian.PutUint16(p.buf[e:], uint16(off))
	binary.LittleEndian.PutUint16(p.buf[e+slotEntryLength:], uint16(n))
}

// directoryEnd is the first byte after the slot directory.
func (p SlottedPage) directoryEnd() int {
	return pageHeaderSize + p.SlotCount()*slotEntrySize
}

// freeBytes is all space not used by the header, the directory or live
// cells, whether contiguous or in holes.
func (p SlottedPage) freeBytes() int {
	used := 0
	for s := 0; s < p.SlotCount(); s++ {
		off, n := p.entry(SlotID(s))
		if off != 0 {
			used += n
		}
	}
	return PageSize - p.directoryEnd() - used
}

// freeSlot returns the lowest deleted slot, or false if there is none.
func (p SlottedPage) freeSlot() (SlotID, bool) {
	for s := 0; s < p.SlotCount(); s++ {
		if off, _ := p.entry(SlotID(s)); off == 0 {
			return SlotID(s), true
		}
	}
	return 0, false
}

// live returns slot s's offset and length, or an ExecError if s is out of
// range or deleted.
func (p SlottedPage) live(op string, s SlotID) (off, n int, err error) {
	if int(s) >= p.SlotCount() {
		return 0, 0, &dberr.ExecError{Msg: fmt.Sprintf("page: %s: slot %d out of range (%d slots)", op, s, p.SlotCount())}
	}
	off, n = p.entry(s)
	if off == 0 {
		return 0, 0, &dberr.ExecError{Msg: fmt.Sprintf("page: %s: slot %d is deleted", op, s)}
	}
	return off, n, nil
}

// CanInsert reports whether Insert of an n-byte cell would succeed.
func (p SlottedPage) CanInsert(n int) bool {
	if n < 1 || n > MaxCellSize {
		return false
	}
	need := n
	if _, ok := p.freeSlot(); !ok {
		need += slotEntrySize
	}
	return need <= p.freeBytes()
}

// compact moves every live cell to the end of the page, removing holes. Slot
// ids and directory entries other than offsets are unchanged.
func (p SlottedPage) compact() {
	old := make([]byte, PageSize)
	copy(old, p.buf)
	top := PageSize
	for s := 0; s < p.SlotCount(); s++ {
		off, n := p.entry(SlotID(s))
		if off == 0 {
			continue
		}
		top -= n
		copy(p.buf[top:], old[off:off+n])
		p.setEntry(SlotID(s), top, n)
	}
	p.setCellStart(top)
}

// place writes cell into the cell area and points slot s at it, compacting
// first if the contiguous free space is smaller than grow bytes of new
// directory plus the cell. The caller has checked that the page's free bytes
// hold both.
func (p SlottedPage) place(s SlotID, cell []byte, grow int) {
	if p.cellStart()-p.directoryEnd() < grow+len(cell) {
		p.compact()
	}
	p.setSlotCount(p.SlotCount() + grow/slotEntrySize)
	top := p.cellStart() - len(cell)
	copy(p.buf[top:], cell)
	p.setEntry(s, top, len(cell))
	p.setCellStart(top)
}

// Insert stores a copy of cell in the lowest deleted slot, or in a new slot
// if none is deleted, and returns the slot id.
func (p SlottedPage) Insert(cell []byte) (SlotID, error) {
	if !p.CanInsert(len(cell)) {
		return 0, &dberr.ExecError{Msg: fmt.Sprintf("page: insert: no room for a %d-byte cell", len(cell))}
	}
	s, ok := p.freeSlot()
	grow := 0
	if !ok {
		s = SlotID(p.SlotCount())
		grow = slotEntrySize
	}
	p.place(s, cell, grow)
	return s, nil
}

// Get returns a copy of the cell in slot s.
func (p SlottedPage) Get(s SlotID) ([]byte, error) {
	off, n, err := p.live("get", s)
	if err != nil {
		return nil, err
	}
	return append([]byte(nil), p.buf[off:off+n]...), nil
}

// Update replaces the cell in slot s, keeping its slot id. A cell that grows
// may use the old cell's space; if it can't fit, the old cell is kept.
func (p SlottedPage) Update(s SlotID, cell []byte) error {
	off, n, err := p.live("update", s)
	if err != nil {
		return err
	}
	if len(cell) == 0 {
		return &dberr.ExecError{Msg: "page: update: empty cell"}
	}
	if len(cell) <= n {
		copy(p.buf[off:], cell)
		p.setEntry(s, off, len(cell))
		return nil
	}
	if len(cell) > p.freeBytes()+n {
		return &dberr.ExecError{Msg: fmt.Sprintf("page: update: no room for a %d-byte cell in slot %d", len(cell), s)}
	}
	p.setEntry(s, 0, 0)
	p.place(s, cell, 0)
	return nil
}

// Delete marks slot s deleted; its id is reused by a later Insert.
func (p SlottedPage) Delete(s SlotID) error {
	if _, _, err := p.live("delete", s); err != nil {
		return err
	}
	p.setEntry(s, 0, 0)
	return nil
}
