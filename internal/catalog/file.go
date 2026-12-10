package catalog

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"

	"lusql/internal/dberr"
	"lusql/internal/value"
)

// The catalog file header (D-24, D-30): magic, format version, then a CRC32
// of the whole encoding taken with the CRC field as zero.
const (
	fileMagic   uint32 = 0x4353554C // "LUSC" stored little endian
	fileVersion uint16 = 1
	headerSize         = 10
	crcOffset          = 6
	fileName           = "catalog"
	tmpName            = "catalog.tmp"
)

// Encode returns the catalog file encoding: the header, then the tables in
// TableNames order with their columns, then the indexes in creation order.
// Equal catalogs encode to equal bytes.
func (c *Catalog) Encode() []byte {
	b := make([]byte, headerSize)
	binary.LittleEndian.PutUint32(b[0:4], fileMagic)
	binary.LittleEndian.PutUint16(b[4:6], fileVersion)
	names := c.TableNames()
	b = binary.AppendUvarint(b, uint64(len(names)))
	for _, name := range names {
		t := c.tables[name]
		b = appendString(b, t.Name)
		b = binary.AppendUvarint(b, uint64(len(t.Columns)))
		for _, col := range t.Columns {
			b = appendString(b, col.Name)
			b = binary.AppendUvarint(b, uint64(col.Type))
		}
	}
	b = binary.AppendUvarint(b, uint64(len(c.indexes)))
	for _, ix := range c.indexes {
		b = appendString(b, ix.Name)
		b = appendString(b, ix.Table)
		b = appendString(b, ix.Column)
		b = binary.AppendUvarint(b, uint64(ix.Method))
	}
	binary.LittleEndian.PutUint32(b[crcOffset:headerSize], checksum(b))
	return b
}

// Decode rebuilds a catalog from its encoding. It checks the length, the
// magic, the CRC and then the version, returning a *dberr.ExecError holding
// `not a catalog file`, `checksum mismatch` or `unsupported format version N`.
// data is not modified.
func Decode(data []byte) (*Catalog, error) {
	if len(data) < headerSize || binary.LittleEndian.Uint32(data[0:4]) != fileMagic {
		return nil, &dberr.ExecError{Msg: "catalog: not a catalog file"}
	}
	if checksum(data) != binary.LittleEndian.Uint32(data[crcOffset:headerSize]) {
		return nil, &dberr.ExecError{Msg: "catalog: checksum mismatch"}
	}
	if v := binary.LittleEndian.Uint16(data[4:6]); v != fileVersion {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("catalog: unsupported format version %d", v)}
	}
	// The body is rebuilt through CreateTable and CreateIndex, so a body that
	// passes the CRC but breaks a catalog rule is rejected like bad DDL.
	r := &reader{b: data[headerSize:]}
	c := New()
	for n := r.uvarint(); n > 0 && r.err == nil; n-- {
		name := r.string()
		cols := []Column{}
		for m := r.uvarint(); m > 0 && r.err == nil; m-- {
			cols = append(cols, Column{Name: r.string(), Type: value.Kind(r.uvarint())})
		}
		if r.err == nil {
			r.err = c.CreateTable(name, cols)
		}
	}
	for n := r.uvarint(); n > 0 && r.err == nil; n-- {
		ix := Index{Name: r.string(), Table: r.string(), Column: r.string(), Method: IndexMethod(r.uvarint())}
		if r.err == nil {
			r.err = c.CreateIndex(ix)
		}
	}
	if r.err != nil {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("catalog: invalid body: %v", r.err)}
	}
	return c, nil
}

// Save replaces <dir>/catalog atomically (D-30, D-29): it writes and fsyncs
// catalog.tmp, calls hook("catalog-written"), renames catalog.tmp over
// catalog, calls hook("catalog-renamed"), then fsyncs dir. A nil hook is
// skipped; a hook error stops Save at once, wrapped in a *dberr.ExecError.
// Every os error is a *dberr.ExecError naming the file.
func Save(dir string, c *Catalog, hook func(point string) error) error {
	tmp := filepath.Join(dir, tmpName)
	if err := writeSynced(tmp, c.Encode()); err != nil {
		return err
	}
	if err := callHook(hook, "catalog-written"); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, fileName)); err != nil {
		return osErr("rename", tmp, err)
	}
	if err := callHook(hook, "catalog-renamed"); err != nil {
		return err
	}
	return syncDir(dir)
}

// Load reads and decodes <dir>/catalog. A missing file, like every os error,
// is a *dberr.ExecError naming it.
func Load(dir string) (*Catalog, error) {
	path := filepath.Join(dir, fileName)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, osErr("read", path, err)
	}
	return Decode(data)
}

// writeSynced creates or truncates path, writes data and fsyncs it.
func writeSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return osErr("create", path, err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return osErr("write", path, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return osErr("fsync", path, err)
	}
	if err := f.Close(); err != nil {
		return osErr("close", path, err)
	}
	return nil
}

// syncDir fsyncs a directory so a rename in it is durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return osErr("open", dir, err)
	}
	if err := d.Sync(); err != nil {
		d.Close()
		return osErr("fsync", dir, err)
	}
	if err := d.Close(); err != nil {
		return osErr("close", dir, err)
	}
	return nil
}

// callHook calls a non-nil hook at point, wrapping its error so errors.Is
// finds it.
func callHook(hook func(point string) error, point string) error {
	if hook == nil {
		return nil
	}
	if err := hook(point); err != nil {
		return fmt.Errorf("%w: %w", &dberr.ExecError{Msg: "catalog: save stopped at " + point}, err)
	}
	return nil
}

// osErr wraps an os error in a *dberr.ExecError naming the file.
func osErr(op, path string, err error) error {
	return &dberr.ExecError{Msg: fmt.Sprintf("catalog: %s %s: %v", op, path, err)}
}

// checksum is the CRC32 (IEEE) of b with the CRC field taken as zero.
func checksum(b []byte) uint32 {
	var zero [headerSize - crcOffset]byte
	crc := crc32.Update(0, crc32.IEEETable, b[:crcOffset])
	crc = crc32.Update(crc, crc32.IEEETable, zero[:])
	return crc32.Update(crc, crc32.IEEETable, b[headerSize:])
}

// appendString appends s with a uvarint length prefix.
func appendString(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

// reader decodes a body; after its first error every read returns zero.
type reader struct {
	b   []byte
	err error
}

func (r *reader) uvarint() uint64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.err = errors.New("bad uvarint")
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *reader) string() string {
	n := r.uvarint()
	if n > uint64(len(r.b)) {
		r.err = fmt.Errorf("string of %d bytes past the end", n)
		return ""
	}
	s := string(r.b[:n])
	r.b = r.b[n:]
	return s
}
