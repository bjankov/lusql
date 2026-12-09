package storage

import (
	"container/list"
	"fmt"

	"lusql/internal/dberr"
)

// PoolStats counts a disk pool's page traffic (D-25, D-32). Hits and Misses
// count reads of pages of files on disk that were and weren't in a frame;
// Evictions counts pages dropped to free a frame; Writes counts pages written
// to disk, by eviction or FlushFile.
type PoolStats struct {
	Hits, Misses, Evictions, Writes uint64
}

// frame is a page of a file on disk held in memory: an element of the
// pool's LRU list, most recently used at the front.
type frame struct {
	file *poolFile
	id   PageID
	page *poolPage
}

// Stats returns the pool's counters.
func (p *Pool) Stats() PoolStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stats
}

// Resident reports whether a page is held in memory. Pages of a memory pool
// and of CreateFile files always are; a page that doesn't exist isn't.
func (p *Pool) Resident(f FileID, id PageID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	pf, ok := p.files[f]
	if !ok || uint64(id) >= uint64(len(pf.pages)) {
		return false
	}
	return pf.pages[id].data != nil
}

// victim returns the frame to evict before a page of a file on disk can come
// into memory: nil while a frame is free, else the least recently used
// unpinned one. If every frame is pinned it returns a *dberr.ExecError. The
// caller holds p.mu.
func (p *Pool) victim(op string) (*list.Element, error) {
	if p.lru.Len() < p.frames {
		return nil, nil
	}
	for e := p.lru.Back(); e != nil; e = e.Prev() {
		if e.Value.(*frame).page.pins == 0 {
			return e, nil
		}
	}
	return nil, &dberr.ExecError{Msg: fmt.Sprintf("pool: %s: all %d frames are pinned", op, p.frames)}
}

// evict writes the frame's page if it is dirty, then drops it from memory.
// The caller holds p.mu.
func (p *Pool) evict(e *list.Element) error {
	fr := e.Value.(*frame)
	if fr.page.dirty {
		if err := p.writePage(fr.file, fr.id, fr.page); err != nil {
			return err
		}
	}
	p.lru.Remove(e)
	fr.page.data = nil
	fr.page.dirty = false
	fr.page.elem = nil
	p.stats.Evictions++
	return nil
}

// admit gives page id of pf, holding data, a frame as the most recently used
// page, evicting victim first if it isn't nil. The caller holds p.mu.
func (p *Pool) admit(pf *poolFile, id PageID, pg *poolPage, data []byte, victim *list.Element) error {
	if victim != nil {
		if err := p.evict(victim); err != nil {
			return err
		}
	}
	pg.data = data
	pg.elem = p.lru.PushFront(&frame{file: pf, id: id, page: pg})
	return nil
}
