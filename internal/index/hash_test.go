package index_test

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/index"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 46: extendible hash index over buffer-pool pages
// (D-33, D-14, D-19, D-26, D-41, D-46).

// --- helpers ----------------------------------------------------------------

type ridSet map[storage.RID]struct{}

func hashNew(t *testing.T, p *storage.Pool) *index.Hash {
	t.Helper()
	h, err := index.NewHash(p)
	if err != nil {
		t.Fatalf("NewHash: %v", err)
	}
	if h == nil {
		t.Fatalf("NewHash: nil index")
	}
	hashPinned0(t, p, "NewHash")
	return h
}

func hashPinned0(t *testing.T, p *storage.Pool, after string) {
	t.Helper()
	if n := p.Pinned(); n != 0 {
		t.Fatalf("after %s: Pinned = %d, want 0", after, n)
	}
}

func hashIsExec(err error) bool {
	var e *dberr.ExecError
	return errors.As(err, &e)
}

func hashInsert(t *testing.T, p *storage.Pool, h *index.Hash, key uint64, rid storage.RID) {
	t.Helper()
	if err := h.Insert(key, rid); err != nil {
		t.Fatalf("Insert(%#x, %v): %v", key, rid, err)
	}
	hashPinned0(t, p, fmt.Sprintf("Insert(%#x, %v)", key, rid))
}

func hashDelete(t *testing.T, p *storage.Pool, h *index.Hash, key uint64, rid storage.RID) {
	t.Helper()
	if err := h.Delete(key, rid); err != nil {
		t.Fatalf("Delete(%#x, %v): %v", key, rid, err)
	}
	hashPinned0(t, p, fmt.Sprintf("Delete(%#x, %v)", key, rid))
}

func hashInsertFails(t *testing.T, p *storage.Pool, h *index.Hash, key uint64, rid storage.RID) {
	t.Helper()
	err := h.Insert(key, rid)
	hashPinned0(t, p, fmt.Sprintf("failing Insert(%#x, %v)", key, rid))
	if !hashIsExec(err) {
		t.Fatalf("Insert(%#x, %v) of a held entry: err = %v (%T), want *dberr.ExecError", key, rid, err, err)
	}
}

func hashDeleteFails(t *testing.T, p *storage.Pool, h *index.Hash, key uint64, rid storage.RID) {
	t.Helper()
	err := h.Delete(key, rid)
	hashPinned0(t, p, fmt.Sprintf("failing Delete(%#x, %v)", key, rid))
	if !hashIsExec(err) {
		t.Fatalf("Delete(%#x, %v) of an absent entry: err = %v (%T), want *dberr.ExecError", key, rid, err, err)
	}
}

// hashLookup returns Lookup(key) as a set, failing on an error, a held pin or
// a RID returned twice.
func hashLookup(t *testing.T, p *storage.Pool, h *index.Hash, key uint64) ridSet {
	t.Helper()
	rids, err := h.Lookup(key)
	hashPinned0(t, p, fmt.Sprintf("Lookup(%#x)", key))
	if err != nil {
		t.Fatalf("Lookup(%#x): %v", key, err)
	}
	set := make(ridSet, len(rids))
	for _, r := range rids {
		if _, dup := set[r]; dup {
			t.Fatalf("Lookup(%#x) returned %v twice (%d RIDs)", key, r, len(rids))
		}
		set[r] = struct{}{}
	}
	return set
}

// hashExpect checks Lookup(key) against want, compared as sets.
func hashExpect(t *testing.T, p *storage.Pool, h *index.Hash, key uint64, want ridSet) {
	t.Helper()
	got := hashLookup(t, p, h, key)
	if len(got) != len(want) {
		t.Fatalf("Lookup(%#x): %d RIDs, want %d", key, len(got), len(want))
	}
	for r := range want {
		if _, ok := got[r]; !ok {
			t.Fatalf("Lookup(%#x): missing %v (got %d RIDs, want %d)", key, r, len(got), len(want))
		}
	}
}

func hashExpectEmpty(t *testing.T, p *storage.Pool, h *index.Hash, key uint64) {
	t.Helper()
	hashExpect(t, p, h, key, nil)
}

func hashPages(t *testing.T, p *storage.Pool, h *index.Hash) int {
	t.Helper()
	n, err := p.NumPages(h.File())
	if err != nil {
		t.Fatalf("NumPages(%d): %v", h.File(), err)
	}
	return n
}

// hashBound checks the page bound n/32 + 128 for an index of n entries.
func hashBound(t *testing.T, p *storage.Pool, h *index.Hash, n int) {
	t.Helper()
	if got, max := hashPages(t, p, h), n/32+128; got > max {
		t.Fatalf("NumPages = %d with %d entries, want at most %d", got, n, max)
	}
}

func rids(rs ...storage.RID) ridSet {
	s := make(ridSet, len(rs))
	for _, r := range rs {
		s[r] = struct{}{}
	}
	return s
}

// model is the test's map model: key -> set of RIDs.
type model map[uint64]ridSet

func (m model) add(k uint64, r storage.RID) {
	if m[k] == nil {
		m[k] = ridSet{}
	}
	m[k][r] = struct{}{}
}

func (m model) remove(k uint64, r storage.RID) {
	delete(m[k], r)
	if len(m[k]) == 0 {
		delete(m, k)
	}
}

func (m model) has(k uint64, r storage.RID) bool {
	_, ok := m[k][r]
	return ok
}

// checkModel checks Lookup of every key in keys against m.
func checkModel(t *testing.T, p *storage.Pool, h *index.Hash, m model, keys []uint64) {
	t.Helper()
	for _, k := range keys {
		hashExpect(t, p, h, k, m[k])
	}
}

// ridOf gives entry i a RID unique among the first 2^32 entries.
func ridOf(i int) storage.RID {
	return storage.RID{Page: storage.PageID(i / 97), Slot: storage.SlotID(i % 97)}
}

// distinctKeys returns n distinct seeded random keys, plus n more distinct
// keys none of which is among the first n.
func distinctKeys(seed uint64, n int) (in, out []uint64) {
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	seen := make(map[uint64]bool, 2*n)
	gen := func() uint64 {
		for {
			k := rng.Uint64()
			if !seen[k] {
				seen[k] = true
				return k
			}
		}
	}
	for i := 0; i < n; i++ {
		in = append(in, gen())
	}
	for i := 0; i < n; i++ {
		out = append(out, gen())
	}
	return in, out
}

// --- acceptance 1: file ids and the empty index -----------------------------

func TestHashFileIDsFollowCreateFile(t *testing.T) {
	p := storage.NewMemPool()
	h0 := hashNew(t, p)
	h1 := hashNew(t, p)
	hp, err := storage.NewHeap(p)
	if err != nil {
		t.Fatalf("NewHeap: %v", err)
	}
	if h0.File() != 0 || h1.File() != 1 || hp.File() != 2 {
		t.Fatalf("File() = %d, %d, %d, want 0, 1, 2", h0.File(), h1.File(), hp.File())
	}
	// The index's file exists in the pool.
	hashPages(t, p, h0)
	hashPages(t, p, h1)
}

func TestHashLookupOnNewIndexIsEmpty(t *testing.T) {
	p := storage.NewMemPool()
	h := hashNew(t, p)
	for _, k := range []uint64{0, 1, math.MaxUint64} {
		got, err := h.Lookup(k)
		hashPinned0(t, p, "Lookup")
		if err != nil {
			t.Fatalf("Lookup(%#x) on new index: %v", k, err)
		}
		if len(got) != 0 {
			t.Fatalf("Lookup(%#x) on new index = %v, want len 0", k, got)
		}
	}
}

// --- acceptance 2: insert and lookup ----------------------------------------

func TestHashInsertLookupExact(t *testing.T) {
	p := storage.NewMemPool()
	h := hashNew(t, p)
	m := model{}
	ins := func(k uint64, r storage.RID) {
		t.Helper()
		hashInsert(t, p, h, k, r)
		m.add(k, r)
	}
	ins(0, storage.RID{Page: 0, Slot: 0})
	ins(math.MaxUint64, storage.RID{Page: math.MaxUint32, Slot: math.MaxUint16})
	// Two RIDs under one key.
	ins(42, storage.RID{Page: 3, Slot: 4})
	ins(42, storage.RID{Page: 5, Slot: 6})
	// RIDs differing only in Page, and only in Slot, under one key.
	ins(1<<63, storage.RID{Page: 7, Slot: 1})
	ins(1<<63, storage.RID{Page: 8, Slot: 1})
	ins(1<<32, storage.RID{Page: 9, Slot: 1})
	ins(1<<32, storage.RID{Page: 9, Slot: 2})
	// The same RID under different keys is two entries.
	ins(7, storage.RID{Page: 3, Slot: 4})

	keys := []uint64{0, math.MaxUint64, 42, 1 << 63, 1 << 32, 7}
	checkModel(t, p, h, m, keys)
	// Keys never inserted, including neighbours in every bit position used.
	for _, k := range []uint64{1, 2, 41, 43, math.MaxUint64 - 1, 1<<63 | 1, 1<<32 | 1, 1 << 31, 1<<63 - 1, 42 | 1<<63, 42 | 1<<32} {
		hashExpectEmpty(t, p, h, k)
	}
	if got := hashLookup(t, p, h, 42); len(got) != 2 {
		t.Fatalf("Lookup(42) = %d RIDs, want 2", len(got))
	}
}

func TestHashLookupResultIsACopy(t *testing.T) {
	p := storage.NewMemPool()
	h := hashNew(t, p)
	want := rids(storage.RID{Page: 1, Slot: 1}, storage.RID{Page: 1, Slot: 2}, storage.RID{Page: 2, Slot: 1})
	for r := range want {
		hashInsert(t, p, h, 99, r)
	}
	got, err := h.Lookup(99)
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	for i := range got {
		got[i] = storage.RID{Page: 12345, Slot: 678}
	}
	// Writing past len, into any spare capacity.
	_ = append(got, storage.RID{Page: 4242, Slot: 1}, storage.RID{Page: 4242, Slot: 2})
	hashExpect(t, p, h, 99, want)
	hashExpectEmpty(t, p, h, 98)
}

// --- acceptance 3: delete ---------------------------------------------------

func TestHashDeleteRemovesOnlyThatEntry(t *testing.T) {
	p := storage.NewMemPool()
	h := hashNew(t, p)
	r1 := storage.RID{Page: 1, Slot: 1}
	r2 := storage.RID{Page: 1, Slot: 2} // differs from r1 only in Slot
	r3 := storage.RID{Page: 2, Slot: 1} // differs from r1 only in Page
	const k, other = uint64(0xabcdef0123456789), uint64(0xabcdef0123456788)
	for _, r := range []storage.RID{r1, r2, r3} {
		hashInsert(t, p, h, k, r)
	}
	hashInsert(t, p, h, other, r1)

	hashDelete(t, p, h, k, r1)
	hashExpect(t, p, h, k, rids(r2, r3))
	hashExpect(t, p, h, other, rids(r1))

	hashDelete(t, p, h, k, r3)
	hashExpect(t, p, h, k, rids(r2))
	hashDelete(t, p, h, k, r2)
	hashExpectEmpty(t, p, h, k)
	hashExpect(t, p, h, other, rids(r1))

	hashInsert(t, p, h, k, r1)
	hashExpect(t, p, h, k, rids(r1))
	hashInsert(t, p, h, k, r2)
	hashExpect(t, p, h, k, rids(r1, r2))
}

func TestHashDeleteExtremeKeys(t *testing.T) {
	p := storage.NewMemPool()
	h := hashNew(t, p)
	r := storage.RID{Page: 0, Slot: 0}
	hashInsert(t, p, h, 0, r)
	hashInsert(t, p, h, math.MaxUint64, r)
	hashDelete(t, p, h, 0, r)
	hashExpectEmpty(t, p, h, 0)
	hashExpect(t, p, h, math.MaxUint64, rids(r))
	hashDelete(t, p, h, math.MaxUint64, r)
	hashExpectEmpty(t, p, h, math.MaxUint64)
	hashInsert(t, p, h, 0, r)
	hashExpect(t, p, h, 0, rids(r))
}

// --- acceptance 4: errors change nothing ------------------------------------

func TestHashDuplicateInsertFailsAndChangesNothing(t *testing.T) {
	p := storage.NewMemPool()
	h := hashNew(t, p)
	m := model{}
	r1, r2 := storage.RID{Page: 1, Slot: 1}, storage.RID{Page: 1, Slot: 2}
	for _, e := range []struct {
		k uint64
		r storage.RID
	}{{5, r1}, {5, r2}, {0, r1}, {math.MaxUint64, r2}} {
		hashInsert(t, p, h, e.k, e.r)
		m.add(e.k, e.r)
	}
	keys := []uint64{5, 0, math.MaxUint64, 6}
	hashInsertFails(t, p, h, 5, r1)
	hashInsertFails(t, p, h, 5, r2)
	hashInsertFails(t, p, h, 0, r1)
	hashInsertFails(t, p, h, math.MaxUint64, r2)
	checkModel(t, p, h, m, keys)
	// The failed inserts left nothing behind: one delete empties each entry.
	hashDelete(t, p, h, 5, r1)
	hashExpect(t, p, h, 5, rids(r2))
	hashDeleteFails(t, p, h, 5, r1)
}

func TestHashDeleteAbsentFailsAndChangesNothing(t *testing.T) {
	p := storage.NewMemPool()
	h := hashNew(t, p)

	// Any entry of an empty index.
	hashDeleteFails(t, p, h, 0, storage.RID{})
	hashDeleteFails(t, p, h, math.MaxUint64, storage.RID{Page: 1, Slot: 1})
	hashDeleteFails(t, p, h, 77, storage.RID{Page: 3, Slot: 3})
	hashExpectEmpty(t, p, h, 0)
	hashExpectEmpty(t, p, h, 77)

	m := model{}
	r := storage.RID{Page: 4, Slot: 4}
	for _, k := range []uint64{10, 11, 0} {
		hashInsert(t, p, h, k, r)
		m.add(k, r)
	}
	hashInsert(t, p, h, 10, storage.RID{Page: 4, Slot: 5})
	m.add(10, storage.RID{Page: 4, Slot: 5})
	keys := []uint64{10, 11, 0, 12}

	hashDeleteFails(t, p, h, 12, r)                             // unknown key
	hashDeleteFails(t, p, h, 11, storage.RID{Page: 4, Slot: 5}) // known key, RID differing only in Slot
	hashDeleteFails(t, p, h, 11, storage.RID{Page: 5, Slot: 4}) // only in Page
	hashDeleteFails(t, p, h, 0, storage.RID{Page: 0, Slot: 0})
	checkModel(t, p, h, m, keys)

	hashDelete(t, p, h, 11, r)
	m.remove(11, r)
	hashDeleteFails(t, p, h, 11, r) // already deleted
	hashDelete(t, p, h, 10, r)
	m.remove(10, r)
	hashDeleteFails(t, p, h, 10, r) // already deleted, key still held
	checkModel(t, p, h, m, keys)
}

// Errors in a large index, where buckets are full or overflowing, must not
// split, duplicate or drop anything visible.
func TestHashErrorsInLargeIndexChangeNothing(t *testing.T) {
	p := storage.NewMemPool()
	h := hashNew(t, p)
	m := model{}
	in, out := distinctKeys(46_4, 3000)
	for i, k := range in {
		hashInsert(t, p, h, k, ridOf(i))
		m.add(k, ridOf(i))
	}
	const heavy = uint64(0x0123456789abcdef)
	for i := 0; i < 1500; i++ {
		hashInsert(t, p, h, heavy, ridOf(i))
		m.add(heavy, ridOf(i))
	}
	all := append(append([]uint64{heavy}, in...), out[:200]...)
	for i := 0; i < 3000; i += 7 {
		hashInsertFails(t, p, h, in[i], ridOf(i))
		hashDeleteFails(t, p, h, in[i], ridOf(i+1))
		hashDeleteFails(t, p, h, out[i], ridOf(i))
	}
	for i := 0; i < 1500; i += 11 {
		hashInsertFails(t, p, h, heavy, ridOf(i))
		hashDeleteFails(t, p, h, heavy, ridOf(1500+i))
	}
	checkModel(t, p, h, m, all)
}

// --- acceptance 5: many distinct keys ---------------------------------------

func TestHashManyDistinctKeys(t *testing.T) {
	const n = 50000
	p := storage.NewMemPool()
	h := hashNew(t, p)
	in, out := distinctKeys(46_5, n)
	for i, k := range in {
		hashInsert(t, p, h, k, ridOf(i))
		if (i+1)%1000 == 0 {
			hashBound(t, p, h, i+1)
		}
	}
	hashBound(t, p, h, n)
	for i, k := range in {
		hashExpect(t, p, h, k, rids(ridOf(i)))
	}
	for _, k := range out {
		hashExpectEmpty(t, p, h, k)
	}
	for _, k := range []uint64{0, 1, math.MaxUint64} {
		hashExpectEmpty(t, p, h, k)
	}
}

// --- acceptance 6: entries a split can't separate ---------------------------

func TestHashOneKeyManyRIDs(t *testing.T) {
	const n = 10000
	const key = uint64(0x5a5a5a5a_c3c3c3c3)
	p := storage.NewMemPool()
	h := hashNew(t, p)
	m := model{}
	entries := make([]storage.RID, n)
	for i := 0; i < n; i++ {
		entries[i] = ridOf(i)
		hashInsert(t, p, h, key, entries[i])
		m.add(key, entries[i])
		if (i+1)%1000 == 0 {
			hashBound(t, p, h, i+1)
		}
	}
	hashBound(t, p, h, n)
	hashExpect(t, p, h, key, m[key])
	near := []uint64{0, math.MaxUint64, key ^ 1, key ^ 1<<63, key ^ 1<<31, key ^ 1<<32}
	for _, k := range near {
		hashExpectEmpty(t, p, h, k)
	}

	rng := rand.New(rand.NewPCG(46, 6))
	rng.Shuffle(n, func(i, j int) { entries[i], entries[j] = entries[j], entries[i] })
	for i, r := range entries {
		hashDelete(t, p, h, key, r)
		m.remove(key, r)
		if (i+1)%1000 == 0 {
			hashExpect(t, p, h, key, m[key])
		}
	}
	hashExpectEmpty(t, p, h, key)
	for _, k := range near {
		hashExpectEmpty(t, p, h, k)
	}
	// The emptied key takes entries again.
	hashInsert(t, p, h, key, entries[0])
	hashExpect(t, p, h, key, rids(entries[0]))
}

func TestHashKeysSharingHalfTheirBits(t *testing.T) {
	const half = 5000
	p := storage.NewMemPool()
	h := hashNew(t, p)
	rng := rand.New(rand.NewPCG(46, 66))
	seen := map[uint64]bool{}
	var keys []uint64
	gen := func(f func(uint32) uint64) uint64 {
		for {
			k := f(rng.Uint32())
			if !seen[k] {
				seen[k] = true
				return k
			}
		}
	}
	lowSame := func(x uint32) uint64 { return uint64(x)<<32 | 0xdeadbeef }
	highSame := func(x uint32) uint64 { return 0xcafebabe<<32 | uint64(x) }
	for i := 0; i < half; i++ {
		keys = append(keys, gen(lowSame))
	}
	for i := 0; i < half; i++ {
		keys = append(keys, gen(highSame))
	}
	// Keys never inserted, sharing the same halves.
	var absent []uint64
	for i := 0; i < 500; i++ {
		absent = append(absent, gen(lowSame), gen(highSame))
	}

	m := model{}
	for i, k := range keys {
		hashInsert(t, p, h, k, ridOf(i))
		m.add(k, ridOf(i))
		if (i+1)%1000 == 0 {
			hashBound(t, p, h, i+1)
		}
	}
	hashBound(t, p, h, len(keys))
	checkModel(t, p, h, m, keys)
	checkModel(t, p, h, m, absent)

	order := rng.Perm(len(keys))
	for j, i := range order {
		hashDelete(t, p, h, keys[i], ridOf(i))
		m.remove(keys[i], ridOf(i))
		if (j+1)%2500 == 0 {
			checkModel(t, p, h, m, keys)
		}
	}
	for _, k := range keys {
		hashExpectEmpty(t, p, h, k)
	}
	checkModel(t, p, h, m, absent)
}

// TestHashHalfEqualKeysBoundAtEverySize covers acceptance 6 with keys equal
// in one 32-bit half whose other half varies only in its upper 16 bits (so
// they also agree in the lower 16 bits of that half). Each case gets its own
// index, and the page bound n/32+128 is checked after every insert: the
// index then holds n entries of that case, so the bound applies. (Not after
// deletes: the file need not shrink.)
func TestHashHalfEqualKeysBoundAtEverySize(t *testing.T) {
	const n = 5000
	cases := []struct {
		name string
		key  func(i int) uint64
	}{
		// Low 32 bits equal; high halves differ only in bits 48..63.
		{"low32Equal", func(i int) uint64 { return uint64(i+1)<<48 | 0x1234abcd }},
		// High 32 bits equal; low halves differ only in bits 16..31.
		{"high32Equal", func(i int) uint64 { return 0x9e3779b9<<32 | uint64(i+1)<<16 | 0x5a5a }},
	}
	for ci, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := storage.NewMemPool()
			h := hashNew(t, p)
			keys := make([]uint64, n)
			m := model{}
			for i := range keys {
				keys[i] = c.key(i)
				hashInsert(t, p, h, keys[i], ridOf(i))
				m.add(keys[i], ridOf(i))
				hashBound(t, p, h, i+1)
			}
			checkModel(t, p, h, m, keys)
			absent := []uint64{c.key(n), c.key(n + 1), c.key(-1) ^ 1, 0, math.MaxUint64}
			checkModel(t, p, h, m, absent)

			rng := rand.New(rand.NewPCG(46, uint64(100+ci)))
			order := rng.Perm(n)
			for j, i := range order {
				hashDelete(t, p, h, keys[i], ridOf(i))
				m.remove(keys[i], ridOf(i))
				if (j+1)%1000 == 0 {
					checkModel(t, p, h, m, keys)
				}
			}
			for _, k := range keys {
				hashExpectEmpty(t, p, h, k)
			}
		})
	}
}

// --- acceptance 7: random operations against a map model --------------------

func TestHashRandomOpsMatchModel(t *testing.T) {
	const ops = 100000
	const nkeys = 2000
	p := storage.NewMemPool()
	h := hashNew(t, p)
	rng := rand.New(rand.NewPCG(46, 7))

	// 2000 key values: random ones, ones sharing their low 32 bits, ones
	// sharing their high 32 bits, and the extremes.
	keySet := map[uint64]bool{0: true, math.MaxUint64: true}
	keys := []uint64{0, math.MaxUint64}
	for len(keys) < nkeys {
		var k uint64
		switch len(keys) % 4 {
		case 0, 1:
			k = rng.Uint64()
		case 2:
			k = uint64(rng.Uint32())<<32 | 0x13579bdf
		default:
			k = 0x2468ace0<<32 | uint64(rng.Uint32())
		}
		if !keySet[k] {
			keySet[k] = true
			keys = append(keys, k)
		}
	}

	type entry struct {
		k uint64
		r storage.RID
	}
	m := model{}
	var held []entry
	pos := map[entry]int{}
	randRID := func() storage.RID {
		return storage.RID{Page: storage.PageID(rng.IntN(300)), Slot: storage.SlotID(rng.IntN(40))}
	}
	absentEntry := func() entry {
		for {
			e := entry{keys[rng.IntN(nkeys)], randRID()}
			if !m.has(e.k, e.r) {
				return e
			}
		}
	}

	for op := 1; op <= ops; op++ {
		c := rng.IntN(100)
		switch {
		case c < 60 || len(held) == 0 && c < 95:
			e := absentEntry()
			if err := h.Insert(e.k, e.r); err != nil {
				t.Fatalf("op %d: Insert(%#x, %v) of a new entry: %v", op, e.k, e.r, err)
			}
			m.add(e.k, e.r)
			pos[e] = len(held)
			held = append(held, e)
		case c < 90:
			i := rng.IntN(len(held))
			e := held[i]
			if err := h.Delete(e.k, e.r); err != nil {
				t.Fatalf("op %d: Delete(%#x, %v) of a held entry: %v", op, e.k, e.r, err)
			}
			m.remove(e.k, e.r)
			last := held[len(held)-1]
			held[i] = last
			pos[last] = i
			held = held[:len(held)-1]
			delete(pos, e)
		case c < 95:
			e := absentEntry()
			if err := h.Delete(e.k, e.r); !hashIsExec(err) {
				t.Fatalf("op %d: Delete(%#x, %v) of an absent entry: err = %v, want *dberr.ExecError", op, e.k, e.r, err)
			}
		default:
			if len(held) == 0 {
				continue
			}
			e := held[rng.IntN(len(held))]
			if err := h.Insert(e.k, e.r); !hashIsExec(err) {
				t.Fatalf("op %d: Insert(%#x, %v) of a held entry: err = %v, want *dberr.ExecError", op, e.k, e.r, err)
			}
		}
		if n := p.Pinned(); n != 0 {
			t.Fatalf("op %d: Pinned = %d, want 0", op, n)
		}
		if op%1000 == 0 {
			checkModel(t, p, h, m, keys)
		}
	}
	if len(held) < 10000 {
		t.Fatalf("test setup: only %d entries held at the end", len(held))
	}
}

// --- acceptance 8: delete everything, insert again --------------------------

func TestHashReinsertDoesNotGrowFile(t *testing.T) {
	const n = 50000
	p := storage.NewMemPool()
	h := hashNew(t, p)
	in, out := distinctKeys(46_8, n)
	for i, k := range in {
		hashInsert(t, p, h, k, ridOf(i))
	}
	first := hashPages(t, p, h)

	rng := rand.New(rand.NewPCG(46, 8))
	for _, i := range rng.Perm(n) {
		hashDelete(t, p, h, in[i], ridOf(i))
	}
	for i := 0; i < n; i += 13 {
		hashExpectEmpty(t, p, h, in[i])
	}

	for i, k := range in {
		hashInsert(t, p, h, k, ridOf(i))
	}
	if got := hashPages(t, p, h); got > first {
		t.Fatalf("NumPages after delete-all and reinsert = %d, want at most %d (after the first round)", got, first)
	}
	for i, k := range in {
		hashExpect(t, p, h, k, rids(ridOf(i)))
	}
	for i := 0; i < n; i += 5 {
		hashExpectEmpty(t, p, h, out[i])
	}
}

// --- acceptance 9: no pin outlives a call -----------------------------------
//
// Every helper above checks Pinned after its call; this test adds the error
// paths in one place, including those after DropFile.

func TestHashPinnedZeroAfterEveryCall(t *testing.T) {
	p := storage.NewMemPool()
	h := hashNew(t, p)
	r := storage.RID{Page: 1, Slot: 1}
	_ = h.Delete(1, r)
	hashPinned0(t, p, "Delete on empty index")
	_ = h.Insert(1, r)
	hashPinned0(t, p, "Insert")
	_ = h.Insert(1, r)
	hashPinned0(t, p, "duplicate Insert")
	_, _ = h.Lookup(1)
	hashPinned0(t, p, "Lookup")
	_, _ = h.Lookup(2)
	hashPinned0(t, p, "Lookup of an absent key")
	_ = h.Delete(1, storage.RID{Page: 1, Slot: 2})
	hashPinned0(t, p, "Delete of an absent RID")
	_ = h.Delete(1, r)
	hashPinned0(t, p, "Delete")
	if err := p.DropFile(h.File()); err != nil {
		t.Fatalf("DropFile: %v", err)
	}
	_ = h.Insert(1, r)
	hashPinned0(t, p, "Insert after DropFile")
	_ = h.Delete(1, r)
	hashPinned0(t, p, "Delete after DropFile")
	_, _ = h.Lookup(1)
	hashPinned0(t, p, "Lookup after DropFile")
}

// --- acceptance 10: sharing a pool, and a dropped file ----------------------

type heapRow struct {
	rid storage.RID
	row []value.Value
}

func heapScan(t *testing.T, p *storage.Pool, hp *storage.Heap, cols []value.Kind) []heapRow {
	t.Helper()
	c := hp.Scan(cols)
	defer c.Close()
	var out []heapRow
	for {
		rid, row, ok, err := c.Next()
		if err != nil {
			t.Fatalf("heap Next: %v", err)
		}
		if !ok {
			break
		}
		out = append(out, heapRow{rid, row})
	}
	hashPinned0(t, p, "heap scan")
	return out
}

func TestHashIndexesAndHeapShareAPool(t *testing.T) {
	p := storage.NewMemPool()
	a := hashNew(t, p)
	hp, err := storage.NewHeap(p)
	if err != nil {
		t.Fatalf("NewHeap: %v", err)
	}
	b := hashNew(t, p)
	cols := []value.Kind{value.KindInt, value.KindText}
	for i := 0; i < 300; i++ {
		if _, err := hp.Insert(cols, []value.Value{value.Int(int64(i)), value.Text(fmt.Sprintf("row %03d %0100d", i, i))}); err != nil {
			t.Fatalf("heap Insert: %v", err)
		}
	}
	before := heapScan(t, p, hp, cols)

	ma, mb := model{}, model{}
	in, out := distinctKeys(46_10, 3000)
	for i, k := range in {
		// Interleaved: a and b take the same keys with different RIDs, and
		// each also takes keys the other never sees.
		hashInsert(t, p, a, k, ridOf(i))
		ma.add(k, ridOf(i))
		if i%3 != 0 {
			hashInsert(t, p, b, k, ridOf(i+100000))
			mb.add(k, ridOf(i+100000))
		}
		hashInsert(t, p, b, out[i], ridOf(i))
		mb.add(out[i], ridOf(i))
	}
	checkModel(t, p, a, ma, in)
	checkModel(t, p, a, ma, out)
	checkModel(t, p, b, mb, in)
	checkModel(t, p, b, mb, out)

	after := heapScan(t, p, hp, cols)
	if len(after) != len(before) {
		t.Fatalf("heap scan: %d rows after index inserts, want %d", len(after), len(before))
	}
	for i := range before {
		if after[i].rid != before[i].rid || len(after[i].row) != 2 ||
			after[i].row[0] != before[i].row[0] || after[i].row[1] != before[i].row[1] {
			t.Fatalf("heap scan row %d: %v %v, want %v %v", i, after[i].rid, after[i].row, before[i].rid, before[i].row)
		}
	}

	// Deleting from one index leaves the other alone.
	for i := 0; i < 3000; i += 2 {
		hashDelete(t, p, a, in[i], ridOf(i))
		ma.remove(in[i], ridOf(i))
	}
	checkModel(t, p, a, ma, in)
	checkModel(t, p, b, mb, in)
	checkModel(t, p, b, mb, out)
}

func TestHashDroppedFileFails(t *testing.T) {
	p := storage.NewMemPool()
	h := hashNew(t, p)
	keep := hashNew(t, p)
	r := storage.RID{Page: 2, Slot: 3}
	for i := 0; i < 1000; i++ {
		hashInsert(t, p, h, uint64(i)*0x9e3779b97f4a7c15, ridOf(i))
	}
	hashInsert(t, p, keep, 5, r)
	if err := p.DropFile(h.File()); err != nil {
		t.Fatalf("DropFile: %v", err)
	}
	if err := h.Insert(5, r); !hashIsExec(err) {
		t.Fatalf("Insert after DropFile: err = %v (%T), want *dberr.ExecError", err, err)
	}
	hashPinned0(t, p, "Insert after DropFile")
	if err := h.Delete(0, ridOf(0)); !hashIsExec(err) {
		t.Fatalf("Delete of a held entry after DropFile: err = %v (%T), want *dberr.ExecError", err, err)
	}
	hashPinned0(t, p, "Delete after DropFile")
	got, err := h.Lookup(0)
	hashPinned0(t, p, "Lookup after DropFile")
	if !hashIsExec(err) {
		t.Fatalf("Lookup after DropFile: (%v, %v), want *dberr.ExecError", got, err)
	}
	hashExpect(t, p, keep, 5, rids(r))
}

func TestHashDroppedEmptyFileFails(t *testing.T) {
	p := storage.NewMemPool()
	h := hashNew(t, p)
	if err := p.DropFile(h.File()); err != nil {
		t.Fatalf("DropFile: %v", err)
	}
	r := storage.RID{}
	if err := h.Insert(0, r); !hashIsExec(err) {
		t.Fatalf("Insert after DropFile: err = %v (%T), want *dberr.ExecError", err, err)
	}
	if err := h.Delete(0, r); !hashIsExec(err) {
		t.Fatalf("Delete after DropFile: err = %v (%T), want *dberr.ExecError", err, err)
	}
	if _, err := h.Lookup(0); !hashIsExec(err) {
		t.Fatalf("Lookup after DropFile: err = %v (%T), want *dberr.ExecError", err, err)
	}
	hashPinned0(t, p, "calls after DropFile")
}

// --- acceptance 11: concurrent lookups --------------------------------------

func TestHashConcurrentLookups(t *testing.T) {
	const n = 20000
	p := storage.NewMemPool()
	h := hashNew(t, p)
	in, out := distinctKeys(46_11, n/2)
	m := model{}
	// 10000 keys, each with two RIDs: 20000 entries.
	for i, k := range in {
		for j := 0; j < 2; j++ {
			r := ridOf(2*i + j)
			hashInsert(t, p, h, k, r)
			m.add(k, r)
		}
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(46, uint64(g)))
			bad := 0
			for _, i := range rng.Perm(len(in)) {
				for _, k := range []uint64{in[i], out[i]} {
					got, err := h.Lookup(k)
					if err != nil {
						t.Errorf("goroutine %d: Lookup(%#x): %v", g, k, err)
						return
					}
					want := m[k]
					ok := len(got) == len(want)
					seen := ridSet{}
					for _, r := range got {
						if _, in := want[r]; !in {
							ok = false
						}
						if _, dup := seen[r]; dup {
							ok = false
						}
						seen[r] = struct{}{}
					}
					if !ok {
						t.Errorf("goroutine %d: Lookup(%#x) = %v, want %d RIDs %v", g, k, got, len(want), want)
						if bad++; bad > 5 {
							return
						}
					}
				}
			}
		}(g)
	}
	wg.Wait()
	hashPinned0(t, p, "concurrent Lookups")
}
