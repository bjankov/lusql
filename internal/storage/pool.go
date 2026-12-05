package storage

import (
	"fmt"
	"sync"

	"lusql/internal/dberr"
)

// FileID names a file in a Pool. Ids count up from 0 and are never reused.
type FileID uint32

// PageID names a page within a file. Ids count up from 0 per file.
type PageID uint32

// Pool hands out pinned page handles (D-14, D-26). This is the unbounded
// in-memory pool used until Track A adds a disk manager and eviction. All
// methods are safe for concurrent use (D-41).
type Pool struct {
	mu       sync.Mutex
	files    map[FileID]*poolFile
	nextFile FileID
	pinned   int
}

type poolFile struct {
	pages []*poolPage
	pins  int
}

type poolPage struct {
	data  []byte
	dirty bool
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

// CreateFile adds an empty file and returns its id.
func (p *Pool) CreateFile() FileID {
	p.mu.Lock()
	defer p.mu.Unlock()
	f := p.nextFile
	p.nextFile++
	p.files[f] = &poolFile{}
	return f
}

// file returns the named file; the caller holds p.mu.
func (p *Pool) file(op string, f FileID) (*poolFile, error) {
	pf, ok := p.files[f]
	if !ok {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("pool: %s: unknown file %d", op, f)}
	}
	return pf, nil
}

// DropFile removes a file and its pages. It fails while any page of the file
// is pinned.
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

// Allocate appends a zeroed, dirty page to a file and returns it pinned.
func (p *Pool) Allocate(f FileID) (*Handle, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pf, err := p.file("allocate", f)
	if err != nil {
		return nil, err
	}
	pg := &poolPage{data: make([]byte, PageSize), dirty: true}
	id := PageID(len(pf.pages))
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

// page returns the named page; the caller holds p.mu.
func (p *Pool) page(op string, f FileID, id PageID) (*poolFile, *poolPage, error) {
	pf, err := p.file(op, f)
	if err != nil {
		return nil, nil, err
	}
	if uint64(id) >= uint64(len(pf.pages)) {
		return nil, nil, &dberr.ExecError{Msg: fmt.Sprintf("pool: %s: page %d out of range in file %d (%d pages)", op, id, f, len(pf.pages))}
	}
	return pf, pf.pages[id], nil
}

// pin counts a new pin and wraps it in a handle; the caller holds p.mu.
func (p *Pool) pin(pf *poolFile, pg *poolPage, id PageID) *Handle {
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

// IsDirty reports whether a page has changes not yet flushed.
func (p *Pool) IsDirty(f FileID, id PageID) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, pg, err := p.page("is dirty", f, id)
	if err != nil {
		return false, err
	}
	return pg.dirty, nil
}

// FlushFile clears the dirty flag of every page of a file. The in-memory pool
// has nowhere to write them.
func (p *Pool) FlushFile(f FileID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	pf, err := p.file("flush", f)
	if err != nil {
		return err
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

// Release unpins the page and marks it dirty (D-26). Later calls do nothing.
func (h *Handle) Release() {
	p := h.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	if h.released {
		return
	}
	h.released = true
	h.page.dirty = true
	h.file.pins--
	p.pinned--
}
