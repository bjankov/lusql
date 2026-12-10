package wal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"

	"lusql/internal/dberr"
	"lusql/internal/storage"
)

// File layout (D-28; all integers little-endian):
//
//	header: magic "LWAL" | next LSN u64 | CRC32 u32 of the 12 bytes before it
//	record: kind u8 | LSN u64 | table length u32 | data length u32 |
//	        table | data | CRC32 u32 of every byte before it in the record
//
// A COMMIT is a record of kind kindCommit with LSN 0 and no table or data.
// Each statement's records are written from just after the header as they
// are appended (D-09); Commit adds the COMMIT, rewrites the header, cuts the
// file after the COMMIT and fsyncs. The log keeps in memory only each
// record's File and offset, and cursors read the records back from the file.
// Records of a discarded or unfinished statement end without a COMMIT, so
// they are never read back, and the next statement writes over them.

var walMagic = []byte("LWAL")

const (
	headerSize = 16
	// recordFixed is a record's size with an empty table and no data.
	recordFixed = 1 + 8 + 4 + 4 + 4
)

// recordKind tells a change record from a COMMIT.
type recordKind byte

const (
	kindData recordKind = iota + 1
	kindCommit
)

// fileStore keeps a log's statement in a file.
type fileStore struct {
	f    *os.File
	path string
	lsn  uint64
	// files and offs hold each record's File and offset in the file.
	files []storage.FileID
	offs  []int64
	// end is the offset just past the last record: where the next record,
	// or the COMMIT, goes.
	end int64
}

func fileErr(op, path string, err error) error {
	return &dberr.ExecError{Msg: fmt.Sprintf("wal: %s %s: %v", op, path, err)}
}

// Open opens the file log at path, creating it if it is missing. A file
// whose records end with an intact COMMIT opens committed, with that
// statement's records (File 0); anything else opens idle. A non-empty file
// without a valid header is a *dberr.ExecError.
func Open(path string) (*Log, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fileErr("open", path, err)
	}
	l, err := load(f, path)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return l, nil
}

// load reads the file's header and finds its committed records.
func load(f *os.File, path string) (*Log, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, fileErr("stat", path, err)
	}
	s := &fileStore{f: f, path: path, lsn: 1, end: headerSize}
	if info.Size() == 0 {
		if err := s.initEmpty(); err != nil {
			return nil, err
		}
		return &Log{state: stateIdle, store: s}, nil
	}
	committed, err := s.decode(info.Size())
	if err != nil {
		return nil, err
	}
	if committed {
		return &Log{state: stateCommitted, store: s}, nil
	}
	return &Log{state: stateIdle, store: s}, nil
}

// decode reads the header of a non-empty file of the given size, then scans
// its records, reporting whether they end in a committed statement. It only
// reads the file.
func (s *fileStore) decode(size int64) (bool, error) {
	hdr := make([]byte, headerSize)
	n, err := s.f.ReadAt(hdr, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fileErr("read", s.path, err)
	}
	next, err := decodeHeader(hdr[:n], s.path)
	if err != nil {
		return false, err
	}
	s.lsn = next
	return s.scan(size)
}

// scan reads the records of a file of the given size until the first one
// that is cut short or fails its CRC (a torn tail). It keeps the offsets of
// the last statement that ends in a COMMIT, each with File 0, and reports
// whether there was one.
func (s *fileStore) scan(size int64) (bool, error) {
	var pending []int64
	committed := false
	off := int64(headerSize)
	for {
		kind, n, err := s.readAt(off, size)
		if err != nil {
			return false, err
		}
		if n == 0 {
			return committed, nil
		}
		switch kind {
		case kindData:
			pending = append(pending, off)
		case kindCommit:
			s.offs, s.end, pending, committed = pending, off, nil, true
			s.files = make([]storage.FileID, len(s.offs))
		default:
			return false, &dberr.ExecError{Msg: fmt.Sprintf("wal: %s: unknown record kind %d", s.path, kind)}
		}
		off += n
	}
}

// readAt reads the record at off in a file of the given size and returns
// its kind and size, or size 0 if no intact record starts there.
func (s *fileStore) readAt(off, size int64) (recordKind, int64, error) {
	if size-off < recordFixed {
		return 0, 0, nil
	}
	fixed := make([]byte, recordFixed)
	if _, err := s.f.ReadAt(fixed, off); err != nil {
		return 0, 0, fileErr("read", s.path, err)
	}
	n := int64(recordFixed) + int64(binary.LittleEndian.Uint32(fixed[9:13])) + int64(binary.LittleEndian.Uint32(fixed[13:17]))
	if n > size-off {
		return 0, 0, nil
	}
	b := make([]byte, n)
	if _, err := s.f.ReadAt(b, off); err != nil {
		return 0, 0, fileErr("read", s.path, err)
	}
	kind, _, ok := decodeRecord(b)
	if !ok {
		return 0, 0, nil
	}
	return kind, n, nil
}

// initEmpty writes a new log's header, then fsyncs the file and its
// directory, which may have just gained the file.
func (s *fileStore) initEmpty() error {
	if _, err := s.f.WriteAt(appendHeader(nil, s.lsn), 0); err != nil {
		return fileErr("write", s.path, err)
	}
	if err := s.f.Sync(); err != nil {
		return fileErr("fsync", s.path, err)
	}
	return syncDir(filepath.Dir(s.path))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fileErr("open", dir, err)
	}
	err = d.Sync()
	cerr := d.Close()
	if err != nil {
		return fileErr("fsync", dir, err)
	}
	if cerr != nil {
		return fileErr("close", dir, cerr)
	}
	return nil
}

func appendHeader(buf []byte, next uint64) []byte {
	start := len(buf)
	buf = append(buf, walMagic...)
	buf = binary.LittleEndian.AppendUint64(buf, next)
	return binary.LittleEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf[start:]))
}

// decodeHeader returns the next LSN of a file's header.
func decodeHeader(b []byte, path string) (uint64, error) {
	if len(b) < headerSize {
		return 0, &dberr.ExecError{Msg: fmt.Sprintf("wal: %s: %d bytes, shorter than the %d-byte header", path, len(b), headerSize)}
	}
	if !bytes.Equal(b[:4], walMagic) {
		return 0, &dberr.ExecError{Msg: fmt.Sprintf("wal: %s: bad header magic", path)}
	}
	if crc32.ChecksumIEEE(b[:12]) != binary.LittleEndian.Uint32(b[12:headerSize]) {
		return 0, &dberr.ExecError{Msg: fmt.Sprintf("wal: %s: header checksum mismatch", path)}
	}
	return binary.LittleEndian.Uint64(b[4:12]), nil
}

func appendRecord(buf []byte, kind recordKind, r Record) []byte {
	start := len(buf)
	buf = append(buf, byte(kind))
	buf = binary.LittleEndian.AppendUint64(buf, r.LSN)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(r.Table)))
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(r.Data)))
	buf = append(buf, r.Table...)
	buf = append(buf, r.Data...)
	return binary.LittleEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf[start:]))
}

// decodeRecord decodes b, which holds at least recordFixed bytes and should
// hold exactly one record, or returns ok == false if its lengths don't fill
// b or it fails its CRC. Data shares b's memory.
func decodeRecord(b []byte) (recordKind, Record, bool) {
	tlen := uint64(binary.LittleEndian.Uint32(b[9:13]))
	dlen := uint64(binary.LittleEndian.Uint32(b[13:17]))
	if uint64(recordFixed)+tlen+dlen != uint64(len(b)) {
		return 0, Record{}, false
	}
	body := len(b) - 4
	if crc32.ChecksumIEEE(b[:body]) != binary.LittleEndian.Uint32(b[body:]) {
		return 0, Record{}, false
	}
	tend := 17 + int(tlen)
	r := Record{
		Table: string(b[17:tend]),
		LSN:   binary.LittleEndian.Uint64(b[1:9]),
		Data:  b[tend:body],
	}
	return recordKind(b[0]), r, true
}

func (s *fileStore) take() uint64 {
	n := s.lsn
	s.lsn++
	return n
}

func (s *fileStore) next() uint64 { return s.lsn }

// append writes r at the end of the statement's records.
func (s *fileStore) append(r Record) error {
	buf := appendRecord(nil, kindData, r)
	if _, err := s.f.WriteAt(buf, s.end); err != nil {
		return fileErr("write", s.path, err)
	}
	s.files = append(s.files, r.File)
	s.offs = append(s.offs, s.end)
	s.end += int64(len(buf))
	return nil
}

// commit writes a COMMIT after the records and the header with the next
// LSN, cuts off whatever followed the COMMIT, and fsyncs.
func (s *fileStore) commit() error {
	buf := appendRecord(nil, kindCommit, Record{})
	if _, err := s.f.WriteAt(buf, s.end); err != nil {
		return fileErr("write", s.path, err)
	}
	if _, err := s.f.WriteAt(appendHeader(nil, s.lsn), 0); err != nil {
		return fileErr("write", s.path, err)
	}
	if err := s.f.Truncate(s.end + int64(len(buf))); err != nil {
		return fileErr("truncate", s.path, err)
	}
	if err := s.f.Sync(); err != nil {
		return fileErr("fsync", s.path, err)
	}
	return nil
}

// discard forgets the uncommitted records; the next statement writes over
// their bytes.
func (s *fileStore) discard() {
	s.files, s.offs, s.end = nil, nil, headerSize
}

func (s *fileStore) count() int { return len(s.offs) }

// record reads record i back from the file. A record that fails its CRC
// was changed behind the log's back and is a *dberr.ExecError.
func (s *fileStore) record(i int) (Record, error) {
	next := s.end
	if i+1 < len(s.offs) {
		next = s.offs[i+1]
	}
	b := make([]byte, next-s.offs[i])
	if _, err := s.f.ReadAt(b, s.offs[i]); err != nil {
		return Record{}, fileErr("read", s.path, err)
	}
	_, r, ok := decodeRecord(b)
	if !ok {
		return Record{}, &dberr.ExecError{Msg: fmt.Sprintf("wal: %s: record at offset %d fails its checksum", s.path, s.offs[i])}
	}
	r.File = s.files[i]
	return r, nil
}

// truncate cuts the file to its header, which already holds the next LSN
// (commit wrote it), and fsyncs.
func (s *fileStore) truncate() error {
	if err := s.f.Truncate(headerSize); err != nil {
		return fileErr("truncate", s.path, err)
	}
	if err := s.f.Sync(); err != nil {
		return fileErr("fsync", s.path, err)
	}
	s.discard()
	return nil
}

func (s *fileStore) close() error {
	if err := s.f.Close(); err != nil {
		return fileErr("close", s.path, err)
	}
	return nil
}
