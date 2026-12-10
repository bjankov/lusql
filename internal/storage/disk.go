package storage

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"lusql/internal/dberr"
)

// FileKind says how a named file reaches disk (D-23).
type FileKind int

const (
	// Durable files hold heap pages: each written page carries the format
	// version and a CRC32 (D-24), and FlushFile writes and fsyncs them.
	Durable FileKind = iota
	// Scratch files hold index pages used only as eviction space: never
	// fsynced, and truncated when created.
	Scratch
)

// minFrames is the fewest frames a disk pool accepts.
const minFrames = 8

// Durable page header fields stamped by the pool (D-24), little-endian.
const (
	offCRC  = 6
	crcSize = 4
)

// OpenPool returns a pool backed by named files in dir, creating dir if it
// is missing. Fewer than 8 frames is an error, and then nothing is created.
func OpenPool(dir string, frames int) (*Pool, error) {
	if frames < minFrames {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("pool: open %s: %d frames, want at least %d", dir, frames, minFrames)}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, osErr("open", dir, err)
	}
	p := NewMemPool()
	p.dir = dir
	p.scratchDir = dir
	p.disk = true
	p.frames = frames
	return p, nil
}

// osErr wraps an os error in an ExecError naming the file.
func osErr(op, name string, err error) error {
	return &dberr.ExecError{Msg: fmt.Sprintf("pool: %s %s: %v", op, name, err)}
}

// closedErr is the error every call returns once the pool is closed.
func closedErr(op string) error {
	return &dberr.ExecError{Msg: fmt.Sprintf("pool: %s: pool is closed", op)}
}

// checkName rejects names that aren't a single entry of the data directory,
// and names already open in the pool. The caller holds p.mu.
func (p *Pool) checkName(op, name string) error {
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
		return &dberr.ExecError{Msg: fmt.Sprintf("pool: %s: invalid file name %q", op, name)}
	}
	for _, pf := range p.files {
		if pf.name == name {
			return &dberr.ExecError{Msg: fmt.Sprintf("pool: %s: file %s is already open", op, name)}
		}
	}
	return nil
}

// createMode returns the directory and open flags for a new file of kind,
// and whether the directory must be fsynced after it is created. A read-only
// pool refuses a durable file (D-48).
func (p *Pool) createMode(kind FileKind) (dir string, flag int, mustSync bool, err error) {
	switch kind {
	case Durable:
		if p.readOnly {
			return "", 0, false, readOnlyErr("create")
		}
		return p.dir, os.O_RDWR | os.O_CREATE | os.O_EXCL, true, nil
	case Scratch:
		return p.scratchDir, os.O_RDWR | os.O_CREATE | os.O_TRUNC, false, nil
	default:
		return "", 0, false, &dberr.ExecError{Msg: fmt.Sprintf("pool: create: unhandled file kind %d", kind)}
	}
}

// CreateNamed adds an empty named file of the given kind. On a disk pool a
// durable file must not exist yet and the directory is fsynced after it is
// created; a scratch file is created or truncated, in the scratch directory
// of a read-only pool, which refuses a durable file. A memory pool keeps the
// file in memory only.
func (p *Pool) CreateNamed(name string, kind FileKind) (FileID, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return 0, closedErr("create")
	}
	if err := p.checkName("create", name); err != nil {
		return 0, err
	}
	dir, flag, mustSync, err := p.createMode(kind)
	if err != nil {
		return 0, err
	}
	pf := &poolFile{name: name, kind: kind, dir: dir}
	if p.disk {
		osf, err := os.OpenFile(filepath.Join(dir, name), flag, 0o644)
		if err != nil {
			return 0, osErr("create", name, err)
		}
		if mustSync {
			if err := syncDir(dir); err != nil {
				osf.Close()
				return 0, err
			}
		}
		pf.osf = osf
	}
	return p.add(pf), nil
}

// OpenNamed opens an existing durable file of a disk pool, O_RDONLY on a
// read-only pool. Its pages are read from disk, and verified, when first used.
func (p *Pool) OpenNamed(name string) (FileID, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return 0, closedErr("open")
	}
	if !p.disk {
		return 0, &dberr.ExecError{Msg: fmt.Sprintf("pool: open %s: a memory pool has no files on disk", name)}
	}
	if err := p.checkName("open", name); err != nil {
		return 0, err
	}
	flag := os.O_RDWR
	if p.readOnly {
		flag = os.O_RDONLY
	}
	osf, err := os.OpenFile(filepath.Join(p.dir, name), flag, 0)
	if err != nil {
		return 0, osErr("open", name, err)
	}
	st, err := osf.Stat()
	if err != nil {
		osf.Close()
		return 0, osErr("open", name, err)
	}
	if st.Size()%PageSize != 0 {
		osf.Close()
		return 0, &dberr.ExecError{Msg: fmt.Sprintf("pool: open %s: size %d is not a multiple of %d", name, st.Size(), PageSize)}
	}
	pf := &poolFile{name: name, dir: p.dir, kind: Durable, osf: osf, pages: make([]*poolPage, st.Size()/PageSize), onDisk: int(st.Size() / PageSize)}
	for i := range pf.pages {
		pf.pages[i] = &poolPage{file: pf, id: PageID(i)}
	}
	return p.add(pf), nil
}

// syncDir fsyncs directory dir (D-29).
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return osErr("sync", dir, err)
	}
	if err := d.Sync(); err != nil {
		d.Close()
		return osErr("sync", dir, err)
	}
	if err := d.Close(); err != nil {
		return osErr("sync", dir, err)
	}
	return nil
}

// load reads page pg of file pf from disk. A durable page is verified; a
// scratch page has no header and is taken as it is. The caller holds p.mu.
func (p *Pool) load(pf *poolFile, pg *poolPage) error {
	buf := make([]byte, PageSize)
	if _, err := pf.osf.ReadAt(buf, int64(pg.id)*PageSize); err != nil {
		return osErr("read", pf.name, err)
	}
	switch pf.kind {
	case Durable:
		if got, want := binary.LittleEndian.Uint32(buf[offCRC:]), pageCRC(buf); got != want {
			return &dberr.ExecError{Msg: fmt.Sprintf("pool: file %s page %d: checksum mismatch", pf.name, pg.id)}
		}
		if v := binary.LittleEndian.Uint16(buf[offVersion:]); v != pageVersion {
			return &dberr.ExecError{Msg: fmt.Sprintf("pool: file %s page %d: unsupported format version %d", pf.name, pg.id, v)}
		}
	case Scratch:
	default:
		return &dberr.ExecError{Msg: fmt.Sprintf("pool: read: unhandled file kind %d", pf.kind)}
	}
	pg.data = buf
	return nil
}

// pageCRC is the CRC32 of a page with its CRC field taken as zero (D-24).
func pageCRC(buf []byte) uint32 {
	c := crc32.ChecksumIEEE(buf[:offCRC])
	c = crc32.Update(c, crc32.IEEETable, make([]byte, crcSize))
	return crc32.Update(c, crc32.IEEETable, buf[offCRC+crcSize:])
}

// writePage writes dirty resident page pg to its file on disk and marks it
// clean. A durable page is stamped with version and CRC first and leaves its
// file unsynced, or is refused by a read-only pool; a scratch page is written
// as it is. A durable file never has
// holes: pages between its on-disk end and pg are written first, from their
// frames, pinned or not. They are resident, since a page beyond the on-disk
// end has never been written, so it is dirty and can't have been dropped.
// The caller holds p.mu.
func (p *Pool) writePage(pg *poolPage) error {
	pf := pg.file
	switch pf.kind {
	case Durable:
		if err := p.refuseDurable("write", pf); err != nil {
			return err
		}
		for pf.onDisk < int(pg.id) {
			if err := p.writePage(pf.pages[pf.onDisk]); err != nil {
				return err
			}
		}
		binary.LittleEndian.PutUint16(pg.data[offVersion:], pageVersion)
		binary.LittleEndian.PutUint32(pg.data[offCRC:], pageCRC(pg.data))
		pf.unsynced = true
	case Scratch:
	default:
		return &dberr.ExecError{Msg: fmt.Sprintf("pool: write: unhandled file kind %d", pf.kind)}
	}
	if _, err := pf.osf.WriteAt(pg.data, int64(pg.id)*PageSize); err != nil {
		return osErr("write", pf.name, err)
	}
	pf.onDisk = max(pf.onDisk, int(pg.id)+1)
	pg.dirty = false
	p.stats.Writes++
	return nil
}

// flushDurable writes every dirty page of durable file pf, all of them
// resident, then fsyncs pf if any of its pages was written since its last
// fsync. The caller holds p.mu.
func (p *Pool) flushDurable(pf *poolFile) error {
	for _, pg := range pf.pages {
		if !pg.dirty {
			continue
		}
		if err := p.writePage(pg); err != nil {
			return err
		}
	}
	if !pf.unsynced {
		return nil
	}
	if err := pf.osf.Sync(); err != nil {
		return osErr("sync", pf.name, err)
	}
	pf.unsynced = false
	return nil
}

// remove deletes named file pf from disk and fsyncs its directory.
func remove(pf *poolFile) error {
	if err := pf.osf.Close(); err != nil {
		return osErr("close", pf.name, err)
	}
	if err := os.Remove(filepath.Join(pf.dir, pf.name)); err != nil {
		return osErr("remove", pf.name, err)
	}
	return syncDir(pf.dir)
}

// Close closes every file without writing anything. Every later call on the
// pool returns an error; closing again returns nil.
func (p *Pool) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	var errs []error
	for _, f := range slices.Sorted(maps.Keys(p.files)) {
		pf := p.files[f]
		if pf.osf == nil {
			continue
		}
		if err := pf.osf.Close(); err != nil {
			errs = append(errs, osErr("close", pf.name, err))
		}
	}
	return errors.Join(errs...)
}
