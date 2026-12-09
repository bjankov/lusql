package storage

import (
	"container/list"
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
// in memory, evicting the least recently used unpinned page (D-25). All
// methods are safe for concurrent use (D-41).
type Pool struct {
	mu       sync.Mutex
	files    map[FileID]*poolFile
	nextFile FileID
	pinned   int
	disk     bool
	dir      string
	closed   bool
	frames   int
	lru      list.List
	stats    PoolStats
}

// poolFile is one file. name is empty for CreateFile files; osf is nil
// unless the file lives on disk, and only such files' pages take frames.
// unsynced records a page written since the file's last fsync.
type poolFile struct {
	pages    []*poolPage
	pins     int
	name     string
	kind     FileKind
	osf      *os.File
	unsynced bool
}

// poolPage is one page. A page of a file on disk has data and elem (its
// frame) only while it is resident; other pages always have data.
type poolPage struct {
	data  []byte
	dirty bool
	pins  int
	elem  *list.Element
}

// Handle is a pinned page. Release unpins it and marks the page dirty (D-26);
// releasing a handle more than once has no further effect.
type Handle struct {
	pool     *Pool
	file     *poolFile
	page     *poolPage
	id       PageID
	released bool
}

// NewMemPool returns an empty, unbounded in-memory pool.
func NewMemPool() *Pool {
	return &Pool{files: make(map[FileID]*poolFile)}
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
	if pf.pins > 0 {
		return &dberr.ExecError{Msg: fmt.Sprintf("pool: drop: file %d has %d pinned pages", f, pf.pins)}
	}
	if pf.osf != nil {
		if err := p.remove(pf); err != nil {
			return err
		}
	}
	for _, pg := range pf.pages {
		if pg.elem != nil {
			p.lru.Remove(pg.elem)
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
// page of a file on disk takes a frame as the most recently used page.
func (p *Pool) Allocate(f FileID) (*Handle, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pf, err := p.file("allocate", f)
	if err != nil {
		return nil, err
	}
	pg := &poolPage{dirty: true}
	id := PageID(len(pf.pages))
	data := make([]byte, PageSize)
	if pf.osf == nil {
		pg.data = data
	} else {
		victim, err := p.victim("allocate")
		if err != nil {
			return nil, err
		}
		if err := p.admit(pf, id, pg, data, victim); err != nil {
			return nil, err
		}
	}
	pf.pages = append(pf.pages, pg)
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

// lookup returns the named page without reading it; the caller holds p.mu.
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

// page returns the named page for use. A page of a file on disk becomes the
// most recently used: a hit if it is resident, else a miss that reads it
// from disk into a frame. The caller holds p.mu.
func (p *Pool) page(op string, f FileID, id PageID) (*poolFile, *poolPage, error) {
	pf, pg, err := p.lookup(op, f, id)
	if err != nil {
		return nil, nil, err
	}
	if pf.osf == nil {
		return pf, pg, nil
	}
	if pg.elem != nil {
		p.lru.MoveToFront(pg.elem)
		p.stats.Hits++
		return pf, pg, nil
	}
	victim, err := p.victim(op)
	if err != nil {
		return nil, nil, err
	}
	data, err := p.load(pf, id)
	if err != nil {
		return nil, nil, err
	}
	if err := p.admit(pf, id, pg, data, victim); err != nil {
		return nil, nil, err
	}
	p.stats.Misses++
	return pf, pg, nil
}

// pin counts a new pin and wraps it in a handle; the caller holds p.mu.
func (p *Pool) pin(pf *poolFile, pg *poolPage, id PageID) *Handle {
	pg.pins++
	pf.pins++
	p.pinned++
	return &Handle{pool: p, file: pf, page: pg, id: id}
}

// Pinned returns the number of unreleased handles.
func (p *Pool) Pinned() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pinned
}

// IsDirty reports whether a page has changes not yet flushed; a page not
// resident has none. It neither reads the page nor changes its recency.
func (p *Pool) IsDirty(f FileID, id PageID) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, pg, err := p.lookup("is dirty", f, id)
	if err != nil {
		return false, err
	}
	return pg.dirty, nil
}

// FlushFile clears the dirty flag of every page of a file. A durable file on
// disk first has its dirty pages written, with version and CRC, and is
// fsynced if any of its pages was written since its last fsync; scratch and
// in-memory files write nothing.
func (p *Pool) FlushFile(f FileID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	pf, err := p.file("flush", f)
	if err != nil {
		return err
	}
	if pf.osf != nil {
		switch pf.kind {
		case Durable:
			if err := p.writeDirty(pf); err != nil {
				return err
			}
		case Scratch:
		default:
			return &dberr.ExecError{Msg: fmt.Sprintf("pool: flush: unhandled file kind %d", pf.kind)}
		}
	}
	for _, pg := range pf.pages {
		pg.dirty = false
	}
	return nil
}

// ID returns the page id.
func (h *Handle) ID() PageID {
	return h.id
}

// Data returns the page's PageSize bytes; writes go straight to the page.
func (h *Handle) Data() []byte {
	return h.page.data
}

// Release unpins the page and marks it dirty (D-26), leaving its recency as
// it was. Later calls do nothing.
func (h *Handle) Release() {
	p := h.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	if h.released {
		return
	}
	h.released = true
	h.page.dirty = true
	h.page.pins--
	h.file.pins--
	p.pinned--
}
