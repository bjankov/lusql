package storage

import (
	"encoding/binary"
	"fmt"

	"lusql/internal/dberr"
)

// Slotted page layout (D-19, D-20), little-endian throughout:
//
//	0..4    magic "LSQP"
//	4..6    format version
//	6..10   CRC32, reserved for D-24 (not written yet)
//	10..18  pageLSN, reserved for D-28 (not written yet)
//	18..20  slot count
//	20..22  cell start: cells occupy [cellStart, PageSize)
//	22..24  reserved
//	24..    slot directory, 4 bytes per slot: cell offset, cell length
//
// The slot directory grows from the header towards the end of the page and
// cells grow from the end towards the header. A slot with length 0 is a
// tombstone (D-17): empty cells are rejected, so a live cell is never 0 long.
// Slot ids are never renumbered (D-16); compaction moves cells but keeps every
// slot's position in the directory (D-20).

// PageSize is the size of every page in bytes (D-19).
const PageSize = 4096

// MaxCellSize is the largest cell an empty page accepts: everything but the
// header and one slot entry.
const MaxCellSize = PageSize - pageHeaderSize - slotEntrySize

const (
	pageMagic      = "LSQP"
	pageVersion    = 1
	offVersion     = 4
	offSlotCount   = 18
	offCellStart   = 20
	pageHeaderSize = 24
	slotEntrySize  = 4
)

// SlotID names a cell within one page. It never changes while the cell lives.
type SlotID uint16

// SlottedPage is a view of a PageSize buffer; all its state lives in the
// buffer, so a copy of the bytes loads as the same page.
type SlottedPage struct {
	buf []byte
}

// InitSlottedPage formats buf as an empty page, discarding what it held.
func InitSlottedPage(buf []byte) (SlottedPage, error) {
	if err := checkPageLen(buf); err != nil {
		return SlottedPage{}, err
	}
	clear(buf)
	copy(buf, pageMagic)
	binary.LittleEndian.PutUint16(buf[offVersion:], pageVersion)
	p := SlottedPage{buf: buf}
	p.setCellStart(PageSize)
	return p, nil
}

// LoadSlottedPage opens a buffer previously formatted by InitSlottedPage.
func LoadSlottedPage(buf []byte) (SlottedPage, error) {
	if err := checkPageLen(buf); err != nil {
		return SlottedPage{}, err
	}
	if string(buf[:len(pageMagic)]) != pageMagic {
		return SlottedPage{}, &dberr.ExecError{Msg: "load page: not a slotted page"}
	}
	if v := binary.LittleEndian.Uint16(buf[offVersion:]); v != pageVersion {
		return SlottedPage{}, &dberr.ExecError{Msg: fmt.Sprintf("load page: unsupported version %d", v)}
	}
	return SlottedPage{buf: buf}, nil
}

func checkPageLen(buf []byte) error {
	if len(buf) != PageSize {
		return &dberr.ExecError{Msg: fmt.Sprintf("page: buffer is %d bytes, want %d", len(buf), PageSize)}
	}
	return nil
}

// SlotCount is the number of slots in the directory, deleted ones included.
func (p SlottedPage) SlotCount() int {
	return int(binary.LittleEndian.Uint16(p.buf[offSlotCount:]))
}

// CanInsert reports whether Insert of an n-byte cell would succeed.
func (p SlottedPage) CanInsert(n int) bool {
	if n < 1 {
		return false
	}
	need := n
	if _, ok := p.freeSlot(); !ok {
		need += slotEntrySize
	}
	return need <= p.freeSpace()
}

// Insert stores a copy of cell in the lowest deleted slot, or a new slot if
// none is deleted, compacting the page if its free space is fragmented.
func (p SlottedPage) Insert(cell []byte) (SlotID, error) {
	n := len(cell)
	if n == 0 {
		return 0, &dberr.ExecError{Msg: "page insert: empty cell"}
	}
	if !p.CanInsert(n) {
		return 0, &dberr.ExecError{Msg: fmt.Sprintf("page insert: no room for %d bytes", n)}
	}
	s, ok := p.freeSlot()
	if !ok {
		count := p.SlotCount()
		s = SlotID(count)
		binary.LittleEndian.PutUint16(p.buf[offSlotCount:], uint16(count+1))
	}
	p.place(s, cell)
	return s, nil
}

// Get returns a copy of the cell in slot s.
func (p SlottedPage) Get(s SlotID) ([]byte, error) {
	off, length, err := p.live(s)
	if err != nil {
		return nil, err
	}
	return append([]byte(nil), p.buf[off:off+length]...), nil
}

// Update replaces the cell in live slot s with a copy of cell. On error the
// page is unchanged.
func (p SlottedPage) Update(s SlotID, cell []byte) error {
	off, length, err := p.live(s)
	if err != nil {
		return err
	}
	n := len(cell)
	if n == 0 {
		return &dberr.ExecError{Msg: "page update: empty cell"}
	}
	if n <= length {
		copy(p.buf[off:], cell)
		p.setSlot(s, off, n)
		return nil
	}
	if n > p.freeSpace()+length {
		return &dberr.ExecError{Msg: fmt.Sprintf("page update: no room for %d bytes", n)}
	}
	p.setSlot(s, 0, 0)
	p.place(s, cell)
	return nil
}

// Delete turns live slot s into a tombstone; the slot id is reused later.
func (p SlottedPage) Delete(s SlotID) error {
	if _, _, err := p.live(s); err != nil {
		return err
	}
	p.setSlot(s, 0, 0)
	return nil
}

// live returns the offset and length of the cell in slot s, or an
// ExecError if s is out of range or deleted.
func (p SlottedPage) live(s SlotID) (int, int, error) {
	if int(s) >= p.SlotCount() {
		return 0, 0, &dberr.ExecError{Msg: fmt.Sprintf("page: slot %d out of range (%d slots)", s, p.SlotCount())}
	}
	off, length := p.slot(s)
	if length == 0 {
		return 0, 0, &dberr.ExecError{Msg: fmt.Sprintf("page: slot %d is deleted", s)}
	}
	return off, length, nil
}

// place writes cell into the (already allocated, currently empty) slot s,
// compacting first if the contiguous gap is too small. The caller has checked
// that the page's total free space is enough.
func (p SlottedPage) place(s SlotID, cell []byte) {
	n := len(cell)
	if p.cellStart()-p.dirEnd() < n {
		p.compact()
	}
	start := p.cellStart() - n
	copy(p.buf[start:], cell)
	p.setSlot(s, start, n)
	p.setCellStart(start)
}

// compact packs all live cells against the end of the page, keeping each
// cell in its slot.
func (p SlottedPage) compact() {
	var tmp [PageSize]byte
	end := PageSize
	for i := range p.SlotCount() {
		s := SlotID(i)
		off, length := p.slot(s)
		if length == 0 {
			continue
		}
		end -= length
		copy(tmp[end:], p.buf[off:off+length])
		p.setSlot(s, end, length)
	}
	copy(p.buf[end:], tmp[end:])
	p.setCellStart(end)
}

// freeSpace is the page's total unused space, holes included.
func (p SlottedPage) freeSpace() int {
	used := 0
	for i := range p.SlotCount() {
		_, length := p.slot(SlotID(i))
		used += length
	}
	return PageSize - p.dirEnd() - used
}

// freeSlot returns the lowest deleted slot, if any.
func (p SlottedPage) freeSlot() (SlotID, bool) {
	for i := range p.SlotCount() {
		if _, length := p.slot(SlotID(i)); length == 0 {
			return SlotID(i), true
		}
	}
	return 0, false
}

func (p SlottedPage) dirEnd() int {
	return pageHeaderSize + p.SlotCount()*slotEntrySize
}

func (p SlottedPage) cellStart() int {
	return int(binary.LittleEndian.Uint16(p.buf[offCellStart:]))
}

func (p SlottedPage) setCellStart(v int) {
	binary.LittleEndian.PutUint16(p.buf[offCellStart:], uint16(v))
}

func (p SlottedPage) slot(s SlotID) (off, length int) {
	e := pageHeaderSize + int(s)*slotEntrySize
	return int(binary.LittleEndian.Uint16(p.buf[e:])), int(binary.LittleEndian.Uint16(p.buf[e+2:]))
}

func (p SlottedPage) setSlot(s SlotID, off, length int) {
	e := pageHeaderSize + int(s)*slotEntrySize
	binary.LittleEndian.PutUint16(p.buf[e:], uint16(off))
	binary.LittleEndian.PutUint16(p.buf[e+2:], uint16(length))
}
