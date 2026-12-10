package storage

// PoolStats counts a disk pool's page traffic (D-25): Fetches and internal
// reads that found the page in a frame (Hits) or read it from disk (Misses),
// pages dropped from a frame (Evictions), and pages written to disk (Writes).
type PoolStats struct {
	Hits, Misses, Evictions, Writes uint64
}

// lru orders the resident pages of named files on a disk pool, most recently
// used first (D-25). It is an intrusive doubly linked list through the
// pages' prev and next fields, with root as its sentinel.
type lru struct {
	root poolPage
	n    int
}

// newLRU returns an empty list.
func newLRU() *lru {
	l := &lru{}
	l.root.prev = &l.root
	l.root.next = &l.root
	return l
}

// pushFront makes pg, not in the list, the most recently used page.
func (l *lru) pushFront(pg *poolPage) {
	pg.prev = &l.root
	pg.next = l.root.next
	l.root.next.prev = pg
	l.root.next = pg
	l.n++
}

// remove takes pg out of the list.
func (l *lru) remove(pg *poolPage) {
	pg.prev.next = pg.next
	pg.next.prev = pg.prev
	pg.prev = nil
	pg.next = nil
	l.n--
}

// touch makes pg, already in the list, the most recently used page.
func (l *lru) touch(pg *poolPage) {
	l.remove(pg)
	l.pushFront(pg)
}

// victim returns the least recently used unpinned page, or nil if every page
// in the list is pinned.
func (l *lru) victim() *poolPage {
	for pg := l.root.prev; pg != &l.root; pg = pg.prev {
		if pg.pins == 0 {
			return pg
		}
	}
	return nil
}
