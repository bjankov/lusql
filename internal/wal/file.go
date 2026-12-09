package wal

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"

	"lusql/internal/dberr"
)

// File layout (D-28; all integers little-endian):
//
//	header: magic "LWAL" | next LSN u64 | CRC32 u32 of the 12 bytes before it
//	record: kind u8 | LSN u64 | table length u32 | data length u32 |
//	        table | data | CRC32 u32 of every byte before it in the record
//
// A COMMIT is a record of kind kindCommit with LSN 0 and no table or data.
// Records are written only at Commit, together with a fresh header, from
// offset 0; the file is then cut to the end of the COMMIT and fsynced. So the
// file never holds uncommitted records of this session, and Discard needs no
// file operation.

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

// fileStore keeps a log's committed statement in a file.
type fileStore struct {
	f    *os.File
	path string
	lsn  uint64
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

// load reads the file into a log.
func load(f *os.File, path string) (*Log, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, fileErr("stat", path, err)
	}
	s := &fileStore{f: f, path: path, lsn: 1}
	if info.Size() == 0 {
		if err := s.initEmpty(); err != nil {
			return nil, err
		}
		return &Log{state: stateIdle, store: s}, nil
	}
	b := make([]byte, info.Size())
	if _, err := f.ReadAt(b, 0); err != nil {
		return nil, fileErr("read", path, err)
	}
	next, err := decodeHeader(b, path)
	if err != nil {
		return nil, err
	}
	s.lsn = next
	records, committed, err := decodeRecords(b[headerSize:], path)
	if err != nil {
		return nil, err
	}
	if committed {
		return &Log{state: stateCommitted, records: records, store: s}, nil
	}
	return &Log{state: stateIdle, store: s}, nil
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

// decodeRecords reads records until the first one that is cut short or
// fails its CRC (a torn tail). It returns the records of the last statement
// that ends in a COMMIT, and whether there was one.
func decodeRecords(b []byte, path string) ([]Record, bool, error) {
	var pending, last []Record
	committed := false
	for {
		kind, r, n, ok := decodeRecord(b)
		if !ok {
			return last, committed, nil
		}
		b = b[n:]
		switch kind {
		case kindData:
			pending = append(pending, r)
		case kindCommit:
			last, pending, committed = pending, nil, true
		default:
			return nil, false, &dberr.ExecError{Msg: fmt.Sprintf("wal: %s: unknown record kind %d", path, kind)}
		}
	}
}

// decodeRecord decodes the record at the start of b and returns its size, or
// ok == false if b holds no intact record there.
func decodeRecord(b []byte) (recordKind, Record, int, bool) {
	if len(b) < recordFixed {
		return 0, Record{}, 0, false
	}
	tlen := uint64(binary.LittleEndian.Uint32(b[9:13]))
	dlen := uint64(binary.LittleEndian.Uint32(b[13:17]))
	size := uint64(recordFixed) + tlen + dlen
	if size > uint64(len(b)) {
		return 0, Record{}, 0, false
	}
	body := int(size) - 4
	if crc32.ChecksumIEEE(b[:body]) != binary.LittleEndian.Uint32(b[body:size]) {
		return 0, Record{}, 0, false
	}
	tend := 17 + int(tlen)
	r := Record{
		Table: string(b[17:tend]),
		LSN:   binary.LittleEndian.Uint64(b[1:9]),
		Data:  bytes.Clone(b[tend:body]),
	}
	return recordKind(b[0]), r, int(size), true
}

func (s *fileStore) take() uint64 {
	n := s.lsn
	s.lsn++
	return n
}

func (s *fileStore) next() uint64 { return s.lsn }

// commit writes the header, rs and a COMMIT from the start of the file, cuts
// off whatever followed, and fsyncs.
func (s *fileStore) commit(rs []Record) error {
	buf := appendHeader(nil, s.lsn)
	for _, r := range rs {
		buf = appendRecord(buf, kindData, r)
	}
	buf = appendRecord(buf, kindCommit, Record{})
	if _, err := s.f.WriteAt(buf, 0); err != nil {
		return fileErr("write", s.path, err)
	}
	if err := s.f.Truncate(int64(len(buf))); err != nil {
		return fileErr("truncate", s.path, err)
	}
	if err := s.f.Sync(); err != nil {
		return fileErr("fsync", s.path, err)
	}
	return nil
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
	return nil
}

func (s *fileStore) close() error {
	if err := s.f.Close(); err != nil {
		return fileErr("close", s.path, err)
	}
	return nil
}
