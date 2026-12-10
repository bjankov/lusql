package storage

import (
	"fmt"
	"os"
	"sync"

	"lusql/internal/dberr"
)

// FileID names a file in a Pool. Ids count up from 0 and are never reused.
type FileID uint32

// PageID names a page within a file. Ids count up from 0 per file.
type PageID uint32

// Pool hands out pinned page handles (D-14, D-26). A memory pool
// (NewMemPool) keeps every file in memory; a disk pool (OpenPool) backs named
// files with files in its directory and holds at most frames of their pages
// in memory, evicting the least recently used unpinned page when it needs a
// frame (D-25, D-32). All methods are safe for concurrent use (D-41).
type Pool struct {
	mu       sync.Mutex
	files    map[FileID]*poolFile
	nextFile FileID
	pinned   int
	disk     bool
	dir      string
	// scratchDir holds the pool's scratch files: dir, unless the pool is
	// read-only (D-48).
	scratchDir string
	readOnly   bool
	closed     bool
	frames     int
	lru        *lru
	stats      PoolStats
}

// poolFile is one file. name is empty for CreateFile files; osf is nil
// unless the file lives on disk, and only pages of such files take a frame.
// unsynced is set when a page of a durable file is written and cleared when
// the file is fsynced. onDisk is how many pages the file on disk holds, and
// dir is the directory it lives in.
type poolFile struct {
	pages    []*poolPage
	pins     int
	name     string
	dir      string
	kind     FileKind
	osf      *os.File
	unsynced bool
	onDisk   int
}

// poolPage is page id of file. For a file on disk, data is nil while the
// page is not resident, and prev and next link it into the pool's LRU list
// while it is.
type poolPage struct {
	data       []byte
	dirty      bool
	pins       int
	file       *poolFile
	id         PageID
	prev, next *poolPage
}

// Handle is a pinned page. Release unpins it and marks the page dirty (D-26);
// ReleaseClean unpins it and leaves the dirty flag as it was. Only a
// handle's first release, of either kind, has any effect.
type Handle struct {
	pool     *Pool
	file     *poolFile
	page     *poolPage
	id       PageID
	released bool
}

// NewMemPool returns an empty, unbounded in-memory pool.
func NewMemPool() *Pool {
	return &Pool{files: make(map[FileID]*poolFile), lru: newLRU()}
}

// CreateFile adds an empty file, kept in memory on either kind of pool, and
// returns its id.
func (p *Pool) CreateFile() FileID {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.add(&poolFile{})
}

// add gives pf the next file id; the caller holds p.mu.
func (p *Pool) add(pf *poolFile) FileID {
	f := p.nextFile
	p.nextFile++
	p.files[f] = pf
	return f
}

// file returns the named file; the caller holds p.mu.
func (p *Pool) file(op string, f FileID) (*poolFile, error) {
	if p.closed {
		return nil, closedErr(op)
	}
	pf, ok := p.files[f]
	if !ok {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("pool: %s: unknown file %d", op, f)}
	}
	return pf, nil
}

// DropFile removes a file and its pages, deleting a file on disk too. It
// fails while any page of the file is pinned.
func (p *Pool) DropFile(f FileID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	pf, err := p.file("drop", f)
	if err != nil {
		return err
	}
	if err := p.refuseDurable("drop", pf); err != nil {
		return err
	}
	if pf.pins > 0 {
		return &dberr.ExecError{Msg: fmt.Sprintf("pool: drop: file %d has %d pinned pages", f, pf.pins)}
	}
	if pf.osf != nil {
		if err := remove(pf); err != nil {
			return err
		}
		for _, pg := range pf.pages {
			if pg.data != nil {
				p.lru.remove(pg)
			}
		}
	}
	delete(p.files, f)
	return nil
}

// NumPages returns the number of pages allocated in a file.
func (p *Pool) NumPages(f FileID) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pf, err := p.file("num pages", f)
	if err != nil {
		return 0, err
	}
	return len(pf.pages), nil
}

// Allocate appends a zeroed, dirty page to a file and returns it pinned. A
// page of a file on disk takes a frame and becomes most recently used.
func (p *Pool) Allocate(f FileID) (*Handle, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pf, err := p.file("allocate", f)
	if err != nil {
		return nil, err
	}
	if err := p.refuseDurable("allocate", pf); err != nil {
		return nil, err
	}
	if err := p.makeRoom("allocate", pf); err != nil {
		return nil, err
	}
	id := PageID(len(pf.pages))
	pg := &poolPage{data: make([]byte, PageSize), dirty: true, file: pf, id: id}
	pf.pages = append(pf.pages, pg)
	if pf.osf != nil {
		p.lru.pushFront(pg)
	}
	return p.pin(pf, pg, id), nil
}

// Fetch returns an existing page of a file, pinned.
func (p *Pool) Fetch(f FileID, id PageID) (*Handle, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pf, pg, err := p.page("fetch", f, id)
	if err != nil {
		return nil, err
	}
	return p.pin(pf, pg, id), nil
}

// lookup returns the named page as it is, resident or not; the caller holds
// p.mu.
func (p *Pool) lookup(op string, f FileID, id PageID) (*poolFile, *poolPage, error) {
	pf, err := p.file(op, f)
	if err != nil {
		return nil, nil, err
	}
	if uint64(id) >= uint64(len(pf.pages)) {
		return nil, nil, &dberr.ExecError{Msg: fmt.Sprintf("pool: %s: page %d out of range in file %d (%d pages)", op, id, f, len(pf.pages))}
	}
	return pf, pf.pages[id], nil
}

// page returns the named page in memory. For a file on disk, a resident page
// is a hit and any other page is a miss, read into a frame; either way the
// page becomes most recently used. The caller holds p.mu.
func (p *Pool) page(op string, f FileID, id PageID) (*poolFile, *poolPage, error) {
	pf, pg, err := p.lookup(op, f, id)
	if err != nil {
		return nil, nil, err
	}
	if pf.osf == nil {
		return pf, pg, nil
	}
	if pg.data != nil {
		p.stats.Hits++
		p.lru.touch(pg)
		return pf, pg, nil
	}
	if err := p.makeRoom(op, pf); err != nil {
		return nil, nil, err
	}
	if err := p.load(pf, pg); err != nil {
		return nil, nil, err
	}
	p.stats.Misses++
	p.lru.pushFront(pg)
	return pf, pg, nil
}

// makeRoom frees a frame for a new page of pf when pf lives on disk and
// every frame holds a page, by evicting the least recently used unpinned
// page. The caller holds p.mu.
func (p *Pool) makeRoom(op string, pf *poolFile) error {
	if pf.osf == nil || p.lru.n < p.frames {
		return nil
	}
	victim := p.lru.victim()
	if victim == nil {
		return &dberr.ExecError{Msg: fmt.Sprintf("pool: %s: all %d frames are pinned", op, p.frames)}
	}
	return p.evict(victim)
}

// evict writes victim if it is dirty, then drops it from its frame. The
// caller holds p.mu.
func (p *Pool) evict(victim *poolPage) error {
	if victim.dirty {
		if err := p.writePage(victim); err != nil {
			return err
		}
	}
	p.lru.remove(victim)
	victim.data = nil
	p.stats.Evictions++
	return nil
}

// Stats returns the pool's counters. They count only pages of files on disk;
// on a memory pool they stay zero.
func (p *Pool) Stats() PoolStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stats
}

// Resident reports whether a page is in memory. Pages of files that don't
// live on disk always are; a page that doesn't exist is not.
func (p *Pool) Resident(f FileID, id PageID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, pg, err := p.lookup("resident", f, id)
	return err == nil && pg.data != nil
}

// ResidentPages returns how many pages of files on disk are in a frame now,
// pinned or not.
func (p *Pool) ResidentPages() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lru.n
}

// pin counts a new pin and wraps it in a handle; the caller holds p.mu.
func (p *Pool) pin(pf *poolFile, pg *poolPage, id PageID) *Handle {
	pf.pins++
	pg.pins++
	p.pinned++
	return &Handle{pool: p, file: pf, page: pg, id: id}
}

// Pinned returns the number of unreleased handles.
func (p *Pool) Pinned() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pinned
}

// IsDirty reports whether a page has changes not yet flushed.
func (p *Pool) IsDirty(f FileID, id PageID) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, pg, err := p.lookup("is dirty", f, id)
	if err != nil {
		return false, err
	}
	return pg.dirty, nil
}

// FlushFile makes a file's changes durable. A durable file on disk has each
// dirty page written, with version and CRC, then is fsynced if any of its
// pages was written since its last fsync. A scratch file on disk writes
// nothing and keeps its pages dirty, so that eviction still writes them
// (D-23, D-27). A file not on disk just has its dirty flags cleared.
func (p *Pool) FlushFile(f FileID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	pf, err := p.file("flush", f)
	if err != nil {
		return err
	}
	if pf.osf == nil {
		for _, pg := range pf.pages {
			pg.dirty = false
		}
		return nil
	}
	switch pf.kind {
	case Durable:
		return p.flushDurable(pf)
	case Scratch:
		return nil
	default:
		return &dberr.ExecError{Msg: fmt.Sprintf("pool: flush: unhandled file kind %d", pf.kind)}
	}
}

// ID returns the page id.
func (h *Handle) ID() PageID {
	return h.id
}

// Data returns the page's PageSize bytes; writes go straight to the page.
func (h *Handle) Data() []byte {
	return h.page.data
}

// Release unpins the page and marks it dirty (D-26). Later releases of
// either kind do nothing.
func (h *Handle) Release() {
	h.release(true)
}

// ReleaseClean unpins the page and leaves its dirty flag as it was, for a
// caller that only read the page; calling it after changing the page's bytes
// is a caller bug. Later releases of either kind do nothing.
func (h *Handle) ReleaseClean() {
	h.release(false)
}

// release unpins the page once, marking it dirty if dirty is set.
func (h *Handle) release(dirty bool) {
	p := h.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	if h.released {
		return
	}
	h.released = true
	if dirty {
		h.page.dirty = true
	}
	h.page.pins--
	h.file.pins--
	p.pinned--
}
