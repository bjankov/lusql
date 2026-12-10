// Package index holds the engine's index structures (D-33), each stored in
// the pages of one buffer-pool file (D-14, D-26).
package index

import (
	"encoding/binary"
	"fmt"

	"lusql/internal/dberr"
	"lusql/internal/storage"
)

// Layout of a hash index file (D-19: 4 KiB pages).
//
// Page 0 is the meta page: the global depth, the number of directory pages
// and their page ids. The directory holds 2^depth bucket page ids, 4 bytes
// each, spread over the directory pages in order.
//
// A bucket is a chain of pages: a primary page, which the directory points
// at, and the overflow pages linked from it. Every page of a chain has a
// header (next page id, entry count, local depth) followed by its entries.
// Page 0 is never part of a chain, so a next id of 0 ends it.
const (
	metaPage   storage.PageID = 0
	endOfChain storage.PageID = 0

	metaDepth    = 0
	metaDirCount = 4
	metaDirPages = 8

	dirSlotSize = 4
	dirPerPage  = storage.PageSize / dirSlotSize

	bucketNext   = 0
	bucketCount  = 4
	bucketDepth  = 6
	bucketHeader = 8

	entrySize = 14 // key (8), RID page (4), RID slot (2)
	bucketCap = (storage.PageSize - bucketHeader) / entrySize

	// maxDepth caps the local (and so the global) depth, so the directory
	// stays bounded. A full bucket splits until its local depth reaches
	// maxDepth; only then does it get overflow pages. Its entries agree in
	// all maxDepth directory bits, as does every key routed to it, so a
	// bucket with overflow pages is never split.
	maxDepth = 16
)

// Hash is an extendible hash index mapping 64-bit keys to RIDs (D-33). An
// entry is a (key, RID) pair and is unique; one key may hold many RIDs.
// Lookups may run concurrently; writers are serialised by the engine (D-41).
type Hash struct {
	pool *storage.Pool
	file storage.FileID
}

type entry struct {
	key uint64
	rid storage.RID
}

// NewHash creates an empty hash index in a new file of p: a meta page, one
// empty bucket of local depth 0, and a directory of global depth 0.
func NewHash(p *storage.Pool) (*Hash, error) {
	return newHash(p, p.CreateFile())
}

// NewHashIn creates an empty hash index in file f of p, which must exist and
// hold no pages; otherwise it returns an ExecError and leaves f as it was.
func NewHashIn(p *storage.Pool, f storage.FileID) (*Hash, error) {
	if err := checkEmpty(p, f); err != nil {
		return nil, fmt.Errorf("hash create: %w", err)
	}
	return newHash(p, f)
}

// checkEmpty returns an ExecError unless file f exists in p and holds no
// pages.
func checkEmpty(p *storage.Pool, f storage.FileID) error {
	n, err := p.NumPages(f)
	if err != nil {
		return err
	}
	if n != 0 {
		return &dberr.ExecError{Msg: fmt.Sprintf("index: file %d holds %d pages, want an empty file", f, n)}
	}
	return nil
}

// newHash lays out an empty hash index in the empty file f.
func newHash(p *storage.Pool, f storage.FileID) (*Hash, error) {
	h := &Hash{pool: p, file: f}
	if _, err := h.alloc(); err != nil { // metaPage
		return nil, fmt.Errorf("hash create: %w", err)
	}
	b, err := h.alloc()
	if err != nil {
		return nil, fmt.Errorf("hash create: %w", err)
	}
	if err := h.writeDir(0, []storage.PageID{b}); err != nil {
		return nil, fmt.Errorf("hash create: %w", err)
	}
	return h, nil
}

// File returns the pool file holding the index's pages.
func (h *Hash) File() storage.FileID {
	return h.file
}

// Insert adds the entry (key, rid). It fails with an ExecError, changing
// nothing, if the index already holds the entry.
func (h *Hash) Insert(key uint64, rid storage.RID) error {
	if err := h.insert(entry{key, rid}); err != nil {
		return fmt.Errorf("hash insert: %w", err)
	}
	return nil
}

// insert stores e in its bucket, splitting the bucket while it is full and
// below maxDepth; a full bucket at maxDepth grows an overflow page.
func (h *Hash) insert(e entry) error {
	for {
		b, err := h.bucketFor(e.key)
		if err != nil {
			return err
		}
		pages, entries, depth, err := h.readChain(b)
		if err != nil {
			return err
		}
		for _, x := range entries {
			if x == e {
				return &dberr.ExecError{Msg: fmt.Sprintf("hash index already holds key %#x with RID (%d, %d)", e.key, e.rid.Page, e.rid.Slot)}
			}
		}
		if len(entries) < len(pages)*bucketCap || depth == maxDepth {
			return h.writeChain(pages, append(entries, e), depth)
		}
		if err := h.split(b, entries, depth); err != nil {
			return err
		}
	}
}

// Delete removes the entry (key, rid). It fails with an ExecError, changing
// nothing, if the index doesn't hold the entry.
func (h *Hash) Delete(key uint64, rid storage.RID) error {
	if err := h.delete(entry{key, rid}); err != nil {
		return fmt.Errorf("hash delete: %w", err)
	}
	return nil
}

func (h *Hash) delete(e entry) error {
	b, err := h.bucketFor(e.key)
	if err != nil {
		return err
	}
	pages, entries, depth, err := h.readChain(b)
	if err != nil {
		return err
	}
	for i, x := range entries {
		if x == e {
			return h.writeChain(pages, append(entries[:i], entries[i+1:]...), depth)
		}
	}
	return &dberr.ExecError{Msg: fmt.Sprintf("hash index holds no key %#x with RID (%d, %d)", e.key, e.rid.Page, e.rid.Slot)}
}

// Lookup returns the RIDs held under key, in no particular order, in a new
// slice.
func (h *Hash) Lookup(key uint64) ([]storage.RID, error) {
	b, err := h.bucketFor(key)
	if err != nil {
		return nil, fmt.Errorf("hash lookup: %w", err)
	}
	_, entries, _, err := h.readChain(b)
	if err != nil {
		return nil, fmt.Errorf("hash lookup: %w", err)
	}
	rids := []storage.RID{}
	for _, x := range entries {
		if x.key == key {
			rids = append(rids, x.rid)
		}
	}
	return rids, nil
}

// dirBits returns the bits the directory indexes by: the key's two halves
// folded together, so keys equal in either half still spread out.
func dirBits(key uint64) uint64 {
	return key ^ key>>32
}

// split splits bucket b, of local depth depth < maxDepth, by directory bit
// depth: entries with the bit clear stay in b, the others move to a new
// bucket. The directory doubles first if depth equals the global depth.
// Below maxDepth a bucket is a single page (see maxDepth), so b has no
// overflow pages and each half fits in one page.
func (h *Hash) split(b storage.PageID, entries []entry, depth uint) error {
	global, dir, err := h.readDir()
	if err != nil {
		return err
	}
	if depth == global {
		dir = append(dir, dir...)
		global++
	}
	q, err := h.alloc()
	if err != nil {
		return err
	}
	bit := uint64(1) << depth
	var stay, move []entry
	for _, x := range entries {
		if dirBits(x.key)&bit == 0 {
			stay = append(stay, x)
		} else {
			move = append(move, x)
		}
	}
	if err := h.writeChain([]storage.PageID{b}, stay, depth+1); err != nil {
		return err
	}
	if err := h.writeChain([]storage.PageID{q}, move, depth+1); err != nil {
		return err
	}
	for i, id := range dir {
		if id == b && uint64(i)&bit != 0 {
			dir[i] = q
		}
	}
	return h.writeDir(global, dir)
}

// bucketFor returns the primary page of key's bucket.
func (h *Hash) bucketFor(key uint64) (storage.PageID, error) {
	var slot uint64
	var dirPage storage.PageID
	err := h.view(metaPage, func(d []byte) {
		depth := binary.LittleEndian.Uint32(d[metaDepth:])
		slot = dirBits(key) & (1<<depth - 1)
		dirPage = storage.PageID(binary.LittleEndian.Uint32(d[metaDirPages+slot/dirPerPage*4:]))
	})
	if err != nil {
		return 0, err
	}
	var b storage.PageID
	err = h.view(dirPage, func(d []byte) {
		b = storage.PageID(binary.LittleEndian.Uint32(d[slot%dirPerPage*dirSlotSize:]))
	})
	return b, err
}

// readDir returns the global depth and the whole directory.
func (h *Hash) readDir() (uint, []storage.PageID, error) {
	var depth uint
	var dirPages []storage.PageID
	err := h.view(metaPage, func(d []byte) {
		depth = uint(binary.LittleEndian.Uint32(d[metaDepth:]))
		n := int(binary.LittleEndian.Uint32(d[metaDirCount:]))
		for i := 0; i < n; i++ {
			dirPages = append(dirPages, storage.PageID(binary.LittleEndian.Uint32(d[metaDirPages+i*4:])))
		}
	})
	if err != nil {
		return 0, nil, err
	}
	dir := make([]storage.PageID, 1<<depth)
	for i := range dir {
		if i%dirPerPage == 0 {
			err := h.view(dirPages[i/dirPerPage], func(d []byte) {
				for j := i; j < len(dir) && j < i+dirPerPage; j++ {
					dir[j] = storage.PageID(binary.LittleEndian.Uint32(d[(j-i)*dirSlotSize:]))
				}
			})
			if err != nil {
				return 0, nil, err
			}
		}
	}
	return depth, dir, nil
}

// writeDir stores the global depth and the directory, allocating directory
// pages as it grows.
func (h *Hash) writeDir(depth uint, dir []storage.PageID) error {
	var dirPages []storage.PageID
	err := h.view(metaPage, func(d []byte) {
		n := int(binary.LittleEndian.Uint32(d[metaDirCount:]))
		for i := 0; i < n; i++ {
			dirPages = append(dirPages, storage.PageID(binary.LittleEndian.Uint32(d[metaDirPages+i*4:])))
		}
	})
	if err != nil {
		return err
	}
	for len(dirPages)*dirPerPage < len(dir) {
		id, err := h.alloc()
		if err != nil {
			return err
		}
		dirPages = append(dirPages, id)
	}
	for p, id := range dirPages {
		chunk := dir[p*dirPerPage : min(len(dir), (p+1)*dirPerPage)]
		err := h.page(id, func(d []byte) {
			for j, b := range chunk {
				binary.LittleEndian.PutUint32(d[j*dirSlotSize:], uint32(b))
			}
		})
		if err != nil {
			return err
		}
	}
	return h.page(metaPage, func(d []byte) {
		binary.LittleEndian.PutUint32(d[metaDepth:], uint32(depth))
		binary.LittleEndian.PutUint32(d[metaDirCount:], uint32(len(dirPages)))
		for i, id := range dirPages {
			binary.LittleEndian.PutUint32(d[metaDirPages+i*4:], uint32(id))
		}
	})
}

// readChain returns the pages of the bucket chain starting at b, all their
// entries and the bucket's local depth.
func (h *Hash) readChain(b storage.PageID) ([]storage.PageID, []entry, uint, error) {
	var pages []storage.PageID
	var entries []entry
	var depth uint
	for id := b; ; {
		pages = append(pages, id)
		next := endOfChain
		err := h.view(id, func(d []byte) {
			next = storage.PageID(binary.LittleEndian.Uint32(d[bucketNext:]))
			depth = uint(binary.LittleEndian.Uint16(d[bucketDepth:]))
			n := int(binary.LittleEndian.Uint16(d[bucketCount:]))
			for i := 0; i < n; i++ {
				e := d[bucketHeader+i*entrySize:]
				entries = append(entries, entry{
					key: binary.LittleEndian.Uint64(e),
					rid: storage.RID{
						Page: storage.PageID(binary.LittleEndian.Uint32(e[8:])),
						Slot: storage.SlotID(binary.LittleEndian.Uint16(e[12:])),
					},
				})
			}
		})
		if err != nil {
			return nil, nil, 0, err
		}
		if next == endOfChain {
			return pages, entries, depth, nil
		}
		id = next
	}
}

// writeChain packs entries into the chain's pages in order, leaving later
// pages empty but linked, and appends overflow pages when they don't fit.
func (h *Hash) writeChain(pages []storage.PageID, entries []entry, depth uint) error {
	for i := 0; i < len(pages) || len(entries) > 0; i++ {
		if i == len(pages) {
			id, err := h.alloc()
			if err != nil {
				return err
			}
			err = h.page(pages[i-1], func(d []byte) {
				binary.LittleEndian.PutUint32(d[bucketNext:], uint32(id))
			})
			if err != nil {
				return err
			}
			pages = append(pages, id)
		}
		n := min(len(entries), bucketCap)
		err := h.page(pages[i], func(d []byte) {
			binary.LittleEndian.PutUint16(d[bucketCount:], uint16(n))
			binary.LittleEndian.PutUint16(d[bucketDepth:], uint16(depth))
			for j, x := range entries[:n] {
				e := d[bucketHeader+j*entrySize:]
				binary.LittleEndian.PutUint64(e, x.key)
				binary.LittleEndian.PutUint32(e[8:], uint32(x.rid.Page))
				binary.LittleEndian.PutUint16(e[12:], uint16(x.rid.Slot))
			}
		})
		if err != nil {
			return err
		}
		entries = entries[n:]
	}
	return nil
}

// page fetches page id, runs fn on its bytes and releases it dirty (D-26).
func (h *Hash) page(id storage.PageID, fn func([]byte)) error {
	hd, err := h.pool.Fetch(h.file, id)
	if err != nil {
		return err
	}
	defer hd.Release()
	fn(hd.Data())
	return nil
}

// view fetches page id, runs fn on its bytes, which fn must not change, and
// releases it clean.
func (h *Hash) view(id storage.PageID, fn func([]byte)) error {
	hd, err := h.pool.Fetch(h.file, id)
	if err != nil {
		return err
	}
	defer hd.ReleaseClean()
	fn(hd.Data())
	return nil
}

// alloc appends a zeroed page to the index's file and returns its id.
func (h *Hash) alloc() (storage.PageID, error) {
	hd, err := h.pool.Allocate(h.file)
	if err != nil {
		return 0, err
	}
	hd.Release()
	return hd.ID(), nil
}
