package storage_test

import (
	"bytes"
	"fmt"
	"math/rand"
	"sync"
	"testing"
	"unicode/utf8"

	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 13: overflow pages for large TEXT values (D-14, D-19, D-21, D-22,
// D-46). Helpers shared with heap_test.go, heap_delete_test.go and
// heap_update_test.go (heapNew, heapInsert, heapScanAll, updPack, ...).
//
// A TEXT value longer than 256 bytes keeps its first 256 bytes inline; the
// rest goes into a chain of ceil((L-256)/OverflowDataSize) overflow pages in
// the heap's own file. Expected page counts below use the literal 256 so that
// a wrong InlineTextSize can't hide behind its own value.

// --- helpers ----------------------------------------------------------------

const (
	ovO   = storage.OverflowDataSize
	ovMiB = 1 << 20
)

var (
	ovRC   = []value.Kind{value.KindInt, value.KindText, value.KindText}
	ovCols = func() []value.Kind {
		c := make([]value.Kind, 16)
		for i := range c {
			c[i] = value.KindText
		}
		return c
	}()
)

// ovChain is the number of overflow pages a TEXT of n bytes needs.
func ovChain(n int) int {
	if n <= 256 {
		return 0
	}
	return (n - 256 + ovO - 1) / ovO
}

// ovText is n bytes in which every byte value 0x00-0xFF appears once n >= 256
// (7 is coprime with 256); seed shifts which byte lands on each boundary.
func ovText(n, seed int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + seed*31)
	}
	return string(b)
}

// ovHeaderText is n bytes made of the first 32 bytes of a freshly initialised
// slotted page (over a 0xFF-filled buffer), repeated: an overflow page that
// stored its tail bytes from offset 0 would look like a valid slotted page.
func ovHeaderText(t *testing.T, n int) string {
	t.Helper()
	buf := bytes.Repeat([]byte{0xFF}, storage.PageSize)
	if _, err := storage.InitSlottedPage(buf); err != nil {
		t.Fatalf("InitSlottedPage: %v", err)
	}
	b := make([]byte, n)
	for i := range b {
		b[i] = buf[i%32]
	}
	return string(b)
}

// ovRow is an [INTEGER, TEXT] row with an n-byte TEXT.
func ovRow(id, n int) []value.Value {
	return []value.Value{value.Int(int64(id)), value.Text(ovText(n, id))}
}

func ovHdrRow(t *testing.T, id, n int) []value.Value {
	return []value.Value{value.Int(int64(id)), value.Text(ovHeaderText(t, n))}
}

// ovWide is a row for ovCols[:ncols] whose first nLong columns hold distinct
// TEXT values of length l and whose other columns are NULL.
func ovWide(ncols, nLong, l int) []value.Value {
	row := make([]value.Value, ncols)
	for i := range row {
		if i < nLong {
			row[i] = value.Text(ovText(l, 100+i))
		} else {
			row[i] = value.Null()
		}
	}
	return row
}

// ovModel is the expected content of a heap: live rows by home RID, and RIDs
// deleted and not reused since.
type ovModel struct {
	cols []value.Kind
	rows map[storage.RID][]value.Value
	dead map[storage.RID]bool
}

func ovNewModel(cols []value.Kind) *ovModel {
	return &ovModel{cols: cols, rows: map[storage.RID][]value.Value{}, dead: map[storage.RID]bool{}}
}

func (m *ovModel) put(rid storage.RID, row []value.Value) {
	m.rows[rid] = row
	delete(m.dead, rid)
}

func (m *ovModel) del(rid storage.RID) {
	delete(m.rows, rid)
	m.dead[rid] = true
}

func (m *ovModel) insert(t *testing.T, p *storage.Pool, h *storage.Heap, row []value.Value) storage.RID {
	t.Helper()
	rid := heapInsert(t, p, h, m.cols, row)
	if _, ok := m.rows[rid]; ok {
		t.Fatalf("Insert returned live RID %v", rid)
	}
	m.put(rid, row)
	return rid
}

// entries returns the expected scan: the model's rows in ascending RID order.
func (m *ovModel) entries() []heapEntry {
	out := make([]heapEntry, 0, len(m.rows))
	for rid, row := range m.rows {
		out = append(out, heapEntry{rid, row})
	}
	heapSortEntries(out)
	return out
}

func (m *ovModel) locs(t *testing.T, p *storage.Pool, h *storage.Heap) map[storage.RID]storage.RID {
	t.Helper()
	out := map[storage.RID]storage.RID{}
	for rid := range m.rows {
		out[rid] = updLocate(t, p, h, rid)
	}
	return out
}

// slotted returns the pages named by a live row's RID or Locate result.
func (m *ovModel) slotted(t *testing.T, p *storage.Pool, h *storage.Heap) map[storage.PageID]bool {
	t.Helper()
	out := map[storage.PageID]bool{}
	for rid, loc := range m.locs(t, p, h) {
		out[rid.Page] = true
		out[loc.Page] = true
	}
	return out
}

// ovLiveSlots counts live slots on every page LoadSlottedPage accepts; the
// pages it refuses must be refused with a *dberr.ExecError.
func ovLiveSlots(t *testing.T, p *storage.Pool, h *storage.Heap) int {
	t.Helper()
	n := 0
	for id := 0; id < heapPages(t, p, h); id++ {
		pg, err := storage.LoadSlottedPage(updPageBytes(t, p, h, storage.PageID(id)))
		if err != nil {
			heapWantErr[*dberr.ExecError](t, fmt.Sprintf("LoadSlottedPage(page %d)", id), err)
			continue
		}
		for s := 0; s < pg.SlotCount(); s++ {
			if _, err := pg.Get(storage.SlotID(s)); err == nil {
				n++
			}
		}
	}
	return n
}

// check compares h with the model: Get of every live row and of every dead
// RID, the full scan, Locate of every row (distinct targets, never another
// row's home, a data slot not readable with Get) and the live-slot count on
// slotted pages (live rows plus forwarded rows). It returns the number of
// forwarded rows.
func (m *ovModel) check(t *testing.T, p *storage.Pool, h *storage.Heap, when string) int {
	t.Helper()
	want := m.entries()
	for _, e := range want {
		heapWantRow(t, fmt.Sprintf("%s: Get(%v)", when, e.rid), heapGet(t, p, h, m.cols, e.rid), e.row)
	}
	for rid := range m.dead {
		_, err := h.Get(m.cols, rid)
		heapWantErr[*dberr.ExecError](t, fmt.Sprintf("%s: Get(%v) of a deleted row", when, rid), err)
		heapPinned0(t, p, "failed Get")
	}
	heapWantEntries(t, when+": scan", heapScanAll(t, p, h, m.cols), want)
	forwarded := 0
	seen := map[storage.RID]storage.RID{}
	for _, e := range want {
		loc := updLocate(t, p, h, e.rid)
		if other, ok := seen[loc]; ok {
			t.Fatalf("%s: Locate(%v) = Locate(%v) = %v", when, e.rid, other, loc)
		}
		seen[loc] = e.rid
		if loc == e.rid {
			continue
		}
		forwarded++
		if _, ok := m.rows[loc]; ok {
			t.Fatalf("%s: Locate(%v) = %v, the home RID of another live row", when, e.rid, loc)
		}
		updGetFails(t, p, h, m.cols, loc)
	}
	if got, wantN := ovLiveSlots(t, p, h), len(want)+forwarded; got != wantN {
		t.Fatalf("%s: %d live slots on slotted pages, want %d (%d rows + %d forwarded)", when, got, wantN, len(want), forwarded)
	}
	return forwarded
}

// ovSnap records what a failed call must not change.
type ovSnap struct {
	pages int
	locs  map[storage.RID]storage.RID
}

func ovTake(t *testing.T, p *storage.Pool, h *storage.Heap, m *ovModel) ovSnap {
	t.Helper()
	return ovSnap{pages: heapPages(t, p, h), locs: m.locs(t, p, h)}
}

func (s ovSnap) same(t *testing.T, p *storage.Pool, h *storage.Heap, m *ovModel, what string) {
	t.Helper()
	if n := heapPages(t, p, h); n != s.pages {
		t.Fatalf("%s: NumPages %d -> %d", what, s.pages, n)
	}
	for rid, loc := range s.locs {
		if got := updLocate(t, p, h, rid); got != loc {
			t.Fatalf("%s: Locate(%v) %v -> %v", what, rid, loc, got)
		}
	}
	m.check(t, p, h, what)
}

// ovOverflowPages returns the heap's pages that no live row's RID or Locate
// result names, in ascending order.
func ovOverflowPages(t *testing.T, p *storage.Pool, h *storage.Heap, m *ovModel) []storage.PageID {
	t.Helper()
	sl := m.slotted(t, p, h)
	var out []storage.PageID
	for id := 0; id < heapPages(t, p, h); id++ {
		if !sl[storage.PageID(id)] {
			out = append(out, storage.PageID(id))
		}
	}
	return out
}

// --- acceptance: constants ------------------------------------------------------

func TestOverflowConstants(t *testing.T) {
	if storage.InlineTextSize != 256 {
		t.Fatalf("InlineTextSize = %d, want 256", storage.InlineTextSize)
	}
	o := storage.OverflowDataSize
	if o < storage.PageSize-64 || o > storage.PageSize-32 {
		t.Fatalf("OverflowDataSize = %d, want within [%d, %d]", o, storage.PageSize-64, storage.PageSize-32)
	}
}

// --- acceptance: page counts for one row ------------------------------------------

func TestOverflowSingleRowPageCounts(t *testing.T) {
	for _, tc := range []struct {
		name  string
		n     int
		pages int
	}{
		{"0", 0, 1},
		{"1", 1, 1},
		{"255", 255, 1},
		{"256", 256, 1},
		{"257", 257, 2},
		{"256+O-1", 256 + ovO - 1, 2},
		{"256+O", 256 + ovO, 2},
		{"256+O+1", 256 + ovO + 1, 3},
		{"256+3O", 256 + 3*ovO, 4},
		{"1 MiB", ovMiB, 1 + (ovMiB-256+ovO-1)/ovO},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, h := heapNew(t)
			row := ovRow(7, tc.n)
			rid := heapInsert(t, p, h, heapIT, row)
			if rid != (storage.RID{}) {
				t.Fatalf("Insert of a %d-byte TEXT into a new heap: RID %v, want {0 0}", tc.n, rid)
			}
			if n := heapPages(t, p, h); n != tc.pages {
				t.Fatalf("NumPages = %d after one %d-byte TEXT, want %d", n, tc.n, tc.pages)
			}
			heapWantRow(t, "Get", heapGet(t, p, h, heapIT, rid), row)
			heapWantEntries(t, "scan", heapScanAll(t, p, h, heapIT), []heapEntry{{rid, row}})
		})
	}
}

// --- acceptance: byte-for-byte round trip ---------------------------------------------

var ovLens = []int{0, 1, 255, 256, 257, 256 + ovO - 1, 256 + ovO, 256 + ovO + 1, ovMiB}

func TestOverflowRoundTripEveryLength(t *testing.T) {
	p, h := heapNew(t)
	m := ovNewModel(heapIT)
	for seed := 0; seed < 3; seed++ {
		for i, n := range ovLens {
			row := []value.Value{value.Int(int64(seed*100 + i)), value.Text(ovText(n, seed))}
			if seed == 2 {
				row[1] = value.Text(ovHeaderText(t, n))
			}
			if n >= 256 {
				seen := map[byte]bool{}
				for j := 0; j < len(row[1].S); j++ {
					seen[row[1].S[j]] = true
				}
				if seed < 2 && len(seen) != 256 {
					t.Fatalf("test bug: text of %d bytes has %d byte values", n, len(seen))
				}
			}
			rid := m.insert(t, p, h, row)
			heapWantRow(t, fmt.Sprintf("Get just after Insert of %d bytes", n), heapGet(t, p, h, heapIT, rid), row)
		}
	}
	m.check(t, p, h, "after every length")
}

func TestOverflowEachLengthOnItsOwnHeap(t *testing.T) {
	for _, n := range ovLens {
		t.Run(fmt.Sprintf("%d", n), func(t *testing.T) {
			p, h := heapNew(t)
			m := ovNewModel(heapIT)
			m.insert(t, p, h, ovRow(n%97, n))
			m.insert(t, p, h, []value.Value{value.Null(), value.Text(ovText(n, 5))})
			m.check(t, p, h, "two rows")
		})
	}
}

func TestOverflowUTF8RunesStraddleBoundaries(t *testing.T) {
	n := 256 + 2*ovO + 10
	b := bytes.Repeat([]byte{'x'}, n)
	copy(b[255:], "€")         // 3 bytes: 255 | 256, 257
	copy(b[256+ovO-2:], "😀")   // 4 bytes: across the first overflow page boundary
	copy(b[256+2*ovO-1:], "é") // 2 bytes: across the second
	s := string(b)
	if !utf8.ValidString(s) {
		t.Fatalf("test bug: text is not valid UTF-8")
	}
	for _, cut := range []int{256, 256 + ovO, 256 + 2*ovO} {
		if utf8.RuneStart(s[cut]) {
			t.Fatalf("test bug: byte %d starts a rune", cut)
		}
	}
	short := string(b[:256+ovO+1]) // ends inside the 4-byte rune
	p, h := heapNew(t)
	m := ovNewModel(heapIT)
	m.insert(t, p, h, []value.Value{value.Int(1), value.Text(s)})
	m.insert(t, p, h, []value.Value{value.Int(2), value.Text(s[:257])}) // ends inside "€"
	m.insert(t, p, h, []value.Value{value.Int(3), value.Text(short)})
	m.check(t, p, h, "UTF-8 straddling")
	for rid, row := range m.rows {
		got := heapGet(t, p, h, heapIT, rid)
		if got[1].S != row[1].S {
			t.Fatalf("Get(%v): TEXT differs from the stored bytes", rid)
		}
	}
}

// --- acceptance: several long values in one row ----------------------------------------

func TestOverflowSeveralLongValuesInOneRow(t *testing.T) {
	for _, tc := range []struct {
		name string
		cols []value.Kind
		row  []value.Value
		long []int
	}{
		{
			"long, short, long, NULL",
			[]value.Kind{value.KindText, value.KindText, value.KindText, value.KindInt},
			[]value.Value{value.Text(ovText(256+ovO+1, 1)), value.Text("abc"), value.Text(ovText(300, 2)), value.Null()},
			[]int{256 + ovO + 1, 300},
		},
		{
			"NULL, long, short, long",
			[]value.Kind{value.KindInt, value.KindText, value.KindText, value.KindText},
			[]value.Value{value.Null(), value.Text(ovText(256+ovO, 3)), value.Text(""), value.Text(ovText(256+2*ovO+1, 4))},
			[]int{256 + ovO, 256 + 2*ovO + 1},
		},
		{
			"short, NULL, long, long",
			[]value.Kind{value.KindText, value.KindBool, value.KindText, value.KindText},
			[]value.Value{value.Text("x"), value.Null(), value.Text(ovText(257, 5)), value.Text(ovText(257, 6))},
			[]int{257, 257},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, h := heapNew(t)
			rid := heapInsert(t, p, h, tc.cols, tc.row)
			if rid != (storage.RID{}) {
				t.Fatalf("RID %v, want {0 0}", rid)
			}
			want := 1
			for _, n := range tc.long {
				want += ovChain(n)
			}
			if n := heapPages(t, p, h); n != want {
				t.Fatalf("NumPages = %d, want %d", n, want)
			}
			heapWantRow(t, "Get", heapGet(t, p, h, tc.cols, rid), tc.row)
			heapWantEntries(t, "scan", heapScanAll(t, p, h, tc.cols), []heapEntry{{rid, tc.row}})
		})
	}
}

// --- acceptance: overflow pages are never slotted pages ---------------------------------

func TestOverflowPagesAreNotSlottedPages(t *testing.T) {
	t.Run("inserts only", func(t *testing.T) {
		p, h := heapNew(t)
		m := ovNewModel(heapIT)
		lens := []int{256 + 2*ovO, 10, 1000, 20, 256 + ovO + 1, 257, 0, 256 + 3*ovO}
		chains := 0
		for i, n := range lens {
			m.insert(t, p, h, ovHdrRow(t, i, n))
			chains += ovChain(n)
		}
		sl := m.slotted(t, p, h)
		for id := range sl {
			updLoad(t, updPageBytes(t, p, h, id))
		}
		over := ovOverflowPages(t, p, h, m)
		if len(over) != chains {
			t.Fatalf("%d pages hold no row, want %d (the overflow pages)", len(over), chains)
		}
		for _, id := range over {
			_, err := storage.LoadSlottedPage(updPageBytes(t, p, h, id))
			heapWantErr[*dberr.ExecError](t, fmt.Sprintf("LoadSlottedPage(overflow page %d)", id), err)
		}
		m.check(t, p, h, "inserts only")
	})
	t.Run("with forwarded rows", func(t *testing.T) {
		p, h := heapNew(t)
		es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
		m := ovNewModel(heapIT)
		for _, e := range es {
			m.put(e.rid, e.row)
		}
		for k, idx := range []int{0, len(es) / 2, len(es) - 2} {
			row := ovHdrRow(t, 500+k, []int{1000, 256 + ovO + 1, 256 + 2*ovO}[k])
			updUpdate(t, p, h, heapIT, es[idx].rid, row)
			m.put(es[idx].rid, row)
		}
		m.insert(t, p, h, ovHdrRow(t, 900, 256+ovO))
		if m.check(t, p, h, "setup") == 0 {
			t.Fatalf("test bug: no row forwarded")
		}
		over := ovOverflowPages(t, p, h, m)
		if len(over) == 0 {
			t.Fatalf("no page outside the rows' RIDs and Locate results, want overflow pages")
		}
		for _, id := range over {
			_, err := storage.LoadSlottedPage(updPageBytes(t, p, h, id))
			heapWantErr[*dberr.ExecError](t, fmt.Sprintf("LoadSlottedPage(overflow page %d)", id), err)
		}
	})
}

// --- acceptance: Scan over overflow pages ------------------------------------------------

func TestOverflowScanAcrossSlottedAndOverflowPages(t *testing.T) {
	p, h := heapNew(t)
	m := ovNewModel(heapIT)
	homes := map[storage.PageID]bool{}
	for i := 0; i < 400 && len(homes) < 4; i++ {
		var row []value.Value
		switch i % 4 {
		case 0:
			row = ovHdrRow(t, i, 1000)
		case 1:
			row = heapTextRow(i, 100)
		case 2:
			row = ovRow(i, 256+ovO+1)
		default:
			row = ovRow(i, 256)
		}
		homes[m.insert(t, p, h, row).Page] = true
	}
	if len(homes) < 4 {
		t.Fatalf("test bug: rows only reached %d slotted pages", len(homes))
	}
	got := heapScanAll(t, p, h, heapIT)
	for i := 1; i < len(got); i++ {
		if !heapLess(got[i-1].rid, got[i].rid) {
			t.Fatalf("scan RIDs not strictly ascending: %v then %v", got[i-1].rid, got[i].rid)
		}
	}
	heapWantEntries(t, "scan", got, m.entries())
	m.check(t, p, h, "across pages")
}

// --- acceptance: small rows after a spilled row ------------------------------------------

func TestOverflowSmallRowsShareSlottedPageWithSpilledRows(t *testing.T) {
	p, h := heapNew(t)
	m := ovNewModel(heapIT)
	if rid := m.insert(t, p, h, ovRow(0, 256+ovO+1)); rid != (storage.RID{}) {
		t.Fatalf("first spilled row RID %v, want {0 0}", rid)
	}
	pages := 3
	if n := heapPages(t, p, h); n != pages {
		t.Fatalf("NumPages = %d, want %d", n, pages)
	}
	step := func(row []value.Value, chain int) {
		t.Helper()
		rid := m.insert(t, p, h, row)
		if rid.Page != 0 {
			t.Fatalf("Insert(%s) RID %v, want page 0 (it has room)", heapShow(row), rid)
		}
		pages += chain
		if n := heapPages(t, p, h); n != pages {
			t.Fatalf("NumPages = %d after Insert(%s), want %d", n, heapShow(row), pages)
		}
	}
	for i := 1; i <= 20; i++ {
		step(heapTextRow(i, 20), 0)
	}
	step(ovRow(21, 1000), 1)
	for i := 22; i < 32; i++ {
		step(heapTextRow(i, 30), 0)
	}
	step(ovRow(40, ovMiB), ovChain(ovMiB))
	step(heapTextRow(41, 256), 0)
	step(ovRow(42, 257), 1)
	step(heapTextRow(43, 5), 0)
	m.check(t, p, h, "mixed on one slotted page")
}

// --- acceptance: inline part over MaxRowSize after spilling ---------------------------------

func TestOverflowInlineTooWideInsertFails(t *testing.T) {
	fc := heapFailCase{"16 TEXT x 1000", ovCols, ovWide(16, 16, 1000), func(t *testing.T, err error) {
		t.Helper()
		heapWantErr[*dberr.ExecError](t, "Insert 16 x 1000-byte TEXT", err)
	}}
	t.Run("new heap", func(t *testing.T) {
		p, h := heapNew(t)
		tp, twin := heapNew(t)
		_, err := h.Insert(fc.cols, fc.row)
		fc.check(t, err)
		heapPinned0(t, p, "failed Insert")
		if n := heapPages(t, p, h); n != 0 {
			t.Fatalf("NumPages = %d after failed Insert on a new heap, want 0", n)
		}
		heapCheckFailedInsert(t, p, h, tp, twin, fc, ovRow(0, 1000))
		if n := heapPages(t, p, h); n != 2 {
			t.Fatalf("NumPages = %d after one valid 1000-byte TEXT, want 2", n)
		}
	})
	t.Run("with rows", func(t *testing.T) {
		p, h := heapNew(t)
		tp, twin := heapNew(t)
		for i, n := range []int{10, 1000, 256 + ovO + 1, 100, 257} {
			heapInsert(t, p, h, heapIT, ovRow(i, n))
			heapInsert(t, tp, twin, heapIT, ovRow(i, n))
		}
		heapCheckFailedInsert(t, p, h, tp, twin, fc, ovRow(9, 300))
	})
	t.Run("last slotted page full", func(t *testing.T) {
		k := heapRowsToFill(t, 1, 100)
		p, h := heapNew(t)
		tp, twin := heapNew(t)
		for i := 0; i < k; i++ {
			heapInsert(t, p, h, heapIT, heapTextRow(i, 100))
			heapInsert(t, tp, twin, heapIT, heapTextRow(i, 100))
		}
		heapCheckFailedInsert(t, p, h, tp, twin, fc, ovRow(k, 1000))
	})
}

func TestOverflowTenLongColumnsInsertSucceeds(t *testing.T) {
	for _, tc := range []struct {
		name string
		cols []value.Kind
		row  []value.Value
	}{
		{"10 TEXT columns", ovCols[:10], ovWide(10, 10, 1000)},
		{"16 TEXT columns, 6 NULL", ovCols, ovWide(16, 10, 1000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, h := heapNew(t)
			if _, err := h.Insert(ovCols, ovWide(16, 16, 1000)); err == nil {
				t.Fatalf("16 x 1000 accepted")
			}
			heapPinned0(t, p, "failed Insert")
			m := ovNewModel(tc.cols)
			rid := m.insert(t, p, h, tc.row)
			if rid != (storage.RID{}) {
				t.Fatalf("RID %v, want {0 0}", rid)
			}
			m.insert(t, p, h, tc.row)
			m.check(t, p, h, tc.name)
		})
	}
}

// ovBaseRow returns cols [TEXT, INTEGER..., BOOLEAN...] and a row whose
// encoding with the TEXT column NULL is exactly base bytes; the row's TEXT
// column is then set to text.
func ovBaseRow(t *testing.T, base int, text string) ([]value.Kind, []value.Value) {
	t.Helper()
	for nInt := 0; 8*nInt <= base; nInt++ {
		for nBool := 0; ; nBool++ {
			n := 1 + nInt + nBool
			size := 2 + (n+7)/8 + 8*nInt + nBool
			if size > base {
				break
			}
			if size != base {
				continue
			}
			cols := []value.Kind{value.KindText}
			row := []value.Value{value.Null()}
			for i := 0; i < nInt; i++ {
				cols = append(cols, value.KindInt)
				row = append(row, value.Int(int64(i)*977-3))
			}
			for i := 0; i < nBool; i++ {
				cols = append(cols, value.KindBool)
				row = append(row, value.Bool(i%2 == 1))
			}
			enc, err := storage.EncodeRow(cols, row)
			if err != nil || len(enc) != base {
				t.Fatalf("test bug: base row is %d bytes (%v), want %d", len(enc), err, base)
			}
			row[0] = value.Text(text)
			return cols, row
		}
	}
	t.Fatalf("test bug: no base row of %d bytes", base)
	return nil, nil
}

// MaxRowSize applies to the inline part after spilling. A spilled field keeps
// its 256-byte prefix inline and takes at most InlineTextSize+16 bytes plus
// its 4-byte offset entry; a TEXT of exactly 256 bytes doesn't spill.
func TestOverflowMaxRowSizeAppliesAfterSpilling(t *testing.T) {
	ok := func(t *testing.T, cols []value.Kind, row []value.Value) {
		t.Helper()
		p, h := heapNew(t)
		m := ovNewModel(cols)
		if rid := m.insert(t, p, h, row); rid != (storage.RID{}) {
			t.Fatalf("RID %v, want {0 0}", rid)
		}
		m.check(t, p, h, "accepted")
	}
	fails := func(t *testing.T, cols []value.Kind, row []value.Value) {
		t.Helper()
		p, h := heapNew(t)
		tp, twin := heapNew(t)
		heapCheckFailedInsert(t, p, h, tp, twin, heapFailCase{"too wide", cols, row, func(t *testing.T, err error) {
			t.Helper()
			heapWantErr[*dberr.ExecError](t, "Insert", err)
		}}, ovRow(1, 257))
	}
	t.Run("256-byte TEXT, row of exactly MaxRowSize", func(t *testing.T) {
		cols, row := ovBaseRow(t, storage.MaxRowSize-260, ovText(256, 1))
		if n := len(heapEncodeCols(t, cols, row)); n != storage.MaxRowSize {
			t.Fatalf("test bug: row is %d bytes", n)
		}
		ok(t, cols, row)
	})
	t.Run("256-byte TEXT, row of MaxRowSize+1", func(t *testing.T) {
		cols, row := ovBaseRow(t, storage.MaxRowSize-259, ovText(256, 2))
		if n := len(heapEncodeCols(t, cols, row)); n != storage.MaxRowSize+1 {
			t.Fatalf("test bug: row is %d bytes", n)
		}
		fails(t, cols, row)
	})
	t.Run("5000-byte TEXT, inline part at most MaxRowSize", func(t *testing.T) {
		cols, row := ovBaseRow(t, storage.MaxRowSize-276, ovText(5000, 3))
		ok(t, cols, row)
	})
	t.Run("257-byte TEXT, prefix alone over MaxRowSize", func(t *testing.T) {
		cols, row := ovBaseRow(t, storage.MaxRowSize-255, ovText(257, 4))
		fails(t, cols, row)
	})
}

func heapEncodeCols(t *testing.T, cols []value.Kind, row []value.Value) []byte {
	t.Helper()
	b, err := storage.EncodeRow(cols, row)
	if err != nil {
		t.Fatalf("EncodeRow: %v", err)
	}
	return b
}

// --- acceptance: invalid rows with long TEXT write nothing ----------------------------------

func ovBadRows(long string) []heapFailCase {
	typeErr := func(t *testing.T, err error) { t.Helper(); heapWantErr[*dberr.TypeError](t, "call", err) }
	execErr := func(t *testing.T, err error) { t.Helper(); heapWantErr[*dberr.ExecError](t, "call", err) }
	return []heapFailCase{
		{"wrong kind before the long TEXT", ovRC, []value.Value{value.Text("x"), value.Text(long), value.Null()}, typeErr},
		{"wrong kind after the long TEXT", ovRC, []value.Value{value.Int(1), value.Text(long), value.Int(2)}, typeErr},
		{"wrong kind between two long TEXTs", []value.Kind{value.KindText, value.KindInt, value.KindText},
			[]value.Value{value.Text(long), value.Bool(true), value.Text(long)}, typeErr},
		{"too many values", heapIT, []value.Value{value.Int(1), value.Text(long), value.Text("extra")}, execErr},
		{"too few values", ovRC, []value.Value{value.Int(1), value.Text(long)}, execErr},
		{"inline part too wide", ovCols, ovWide(16, 16, 1000), execErr},
	}
}

func TestOverflowFailedInsertWritesNothing(t *testing.T) {
	long := ovText(256+2*ovO+5, 9)
	for _, fc := range ovBadRows(long) {
		t.Run(fc.name, func(t *testing.T) {
			t.Run("new heap", func(t *testing.T) {
				p, h := heapNew(t)
				tp, twin := heapNew(t)
				heapCheckFailedInsert(t, p, h, tp, twin, fc, ovRow(0, 300))
				if n := heapPages(t, p, h); n != 2 {
					t.Fatalf("NumPages = %d after one valid 300-byte TEXT, want 2", n)
				}
			})
			t.Run("with rows", func(t *testing.T) {
				p, h := heapNew(t)
				tp, twin := heapNew(t)
				for i, n := range []int{1000, 10, 256 + ovO} {
					heapInsert(t, p, h, heapIT, ovRow(i, n))
					heapInsert(t, tp, twin, heapIT, ovRow(i, n))
				}
				heapCheckFailedInsert(t, p, h, tp, twin, fc, ovRow(5, 256+ovO+1))
			})
			t.Run("last slotted page full", func(t *testing.T) {
				k := heapRowsToFill(t, 1, 100)
				p, h := heapNew(t)
				tp, twin := heapNew(t)
				for i := 0; i < k; i++ {
					heapInsert(t, p, h, heapIT, heapTextRow(i, 100))
					heapInsert(t, tp, twin, heapIT, heapTextRow(i, 100))
				}
				heapCheckFailedInsert(t, p, h, tp, twin, fc, ovRow(k, 1000))
			})
		})
	}
}

// ovUpdFixture: page 0 packed with 115-byte rows, one of them forwarded with a
// spilled value, one deleted, and an unforwarded spilled row on page 1.
type ovUpdFixture struct {
	p       *storage.Pool
	h       *storage.Heap
	m       *ovModel
	short   storage.RID
	fwd     storage.RID
	spilled storage.RID
	deleted storage.RID
}

func ovBuildUpd(t *testing.T) ovUpdFixture {
	t.Helper()
	f := ovUpdFixture{}
	f.p, f.h = heapNew(t)
	f.m = ovNewModel(heapIT)
	es := updPack(t, f.p, f.h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
	for _, e := range es {
		f.m.put(e.rid, e.row)
	}
	f.short = es[1].rid
	f.fwd = es[3].rid
	row := ovRow(3000, 256+ovO+1)
	updUpdate(t, f.p, f.h, heapIT, f.fwd, row)
	f.m.put(f.fwd, row)
	if updLocate(t, f.p, f.h, f.fwd) == f.fwd {
		t.Fatalf("test bug: %v not forwarded", f.fwd)
	}
	f.spilled = f.m.insert(t, f.p, f.h, ovRow(3001, 1000))
	if updLocate(t, f.p, f.h, f.spilled) != f.spilled {
		t.Fatalf("test bug: %v forwarded", f.spilled)
	}
	f.deleted = es[5].rid
	heapDelete(t, f.p, f.h, f.deleted)
	f.m.del(f.deleted)
	f.m.check(t, f.p, f.h, "fixture")
	return f
}

func TestOverflowFailedUpdateWritesNothing(t *testing.T) {
	long := ovText(256+2*ovO+5, 11)
	type op struct {
		name string
		rid  func(t *testing.T, f ovUpdFixture) storage.RID
		fc   heapFailCase
	}
	var ops []op
	for _, target := range []string{"short", "forwarded spilled", "spilled"} {
		target := target
		pick := func(_ *testing.T, f ovUpdFixture) storage.RID {
			return map[string]storage.RID{"short": f.short, "forwarded spilled": f.fwd, "spilled": f.spilled}[target]
		}
		for _, fc := range ovBadRows(long) {
			ops = append(ops, op{target + ": " + fc.name, pick, fc})
		}
	}
	execErr := func(t *testing.T, err error) { t.Helper(); heapWantErr[*dberr.ExecError](t, "Update", err) }
	good := heapFailCase{"valid long row", heapIT, ovRow(4000, 256+ovO+1), execErr}
	ops = append(ops,
		op{"deleted RID", func(t *testing.T, f ovUpdFixture) storage.RID { return f.deleted }, good},
		op{"page >= NumPages", func(t *testing.T, f ovUpdFixture) storage.RID {
			return storage.RID{Page: storage.PageID(heapPages(t, f.p, f.h))}
		}, good},
		op{"slot >= slot count", func(t *testing.T, f ovUpdFixture) storage.RID {
			return storage.RID{Page: 0, Slot: storage.SlotID(updSlotCount(t, f.p, f.h, 0))}
		}, good},
		op{"forwarded row's data slot", func(t *testing.T, f ovUpdFixture) storage.RID { return updLocate(t, f.p, f.h, f.fwd) }, good},
		op{"overflow page", func(t *testing.T, f ovUpdFixture) storage.RID {
			over := ovOverflowPages(t, f.p, f.h, f.m)
			if len(over) == 0 {
				t.Fatalf("test bug: no overflow pages")
			}
			return storage.RID{Page: over[0]}
		}, good},
	)
	for _, o := range ops {
		t.Run(o.name, func(t *testing.T) {
			f := ovBuildUpd(t)
			twin := ovBuildUpd(t)
			rid := o.rid(t, f)
			snap := ovTake(t, f.p, f.h, f.m)
			err := f.h.Update(o.fc.cols, rid, o.fc.row)
			o.fc.check(t, err)
			heapPinned0(t, f.p, "failed Update")
			snap.same(t, f.p, f.h, f.m, "after failed Update")
			next := ovRow(5000, 1000)
			got := heapInsert(t, f.p, f.h, heapIT, next)
			want := heapInsert(t, twin.p, twin.h, heapIT, next)
			if got != want {
				t.Fatalf("next Insert after failed Update: RID %v, want %v", got, want)
			}
			heapWantRow(t, "Get next", heapGet(t, f.p, f.h, heapIT, got), next)
		})
	}
}

func TestOverflowInlineTooWideUpdateFails(t *testing.T) {
	p, h := heapNew(t)
	m := ovNewModel(ovCols)
	shorts := make([]value.Value, 16)
	for i := range shorts {
		shorts[i] = value.Text(string(rune('a' + i)))
	}
	nulls := ovWide(16, 0, 0)
	r1 := m.insert(t, p, h, shorts)
	r2 := m.insert(t, p, h, ovWide(16, 10, 1000))
	r3 := m.insert(t, p, h, nulls)
	r4 := m.insert(t, p, h, ovWide(16, 2, 256+ovO+1))
	for _, rid := range []storage.RID{r1, r2, r3, r4} {
		snap := ovTake(t, p, h, m)
		updUpdateFails[*dberr.ExecError](t, p, h, ovCols, rid, ovWide(16, 16, 1000))
		snap.same(t, p, h, m, fmt.Sprintf("after too-wide Update of %v", rid))
	}
	// Ten such values fit.
	row := ovWide(16, 10, 1000)
	row[15] = value.Text("tail")
	updUpdate(t, p, h, ovCols, r1, row)
	m.put(r1, row)
	m.check(t, p, h, "after 10-value Update")
}

// --- acceptance: updates to and from spilled values --------------------------------------

func TestOverflowUpdateTransitionsKeepRID(t *testing.T) {
	for _, start := range []int{0, 3} {
		t.Run(fmt.Sprintf("row %d", start), func(t *testing.T) {
			p, h := heapNew(t)
			m := ovNewModel(heapIT)
			var rids []storage.RID
			for i, n := range []int{10, 300, 256, 256 + ovO + 1, 0} {
				rids = append(rids, m.insert(t, p, h, ovRow(i, n)))
			}
			rid := rids[start]
			seq := []int{257, 256, 1000, 256 + 2*ovO + 3, 300, 10, ovMiB, 0, 256 + ovO, 256 + ovO, 255, 256 + ovO + 1}
			for k, n := range seq {
				row := ovRow(100+k, n)
				updUpdate(t, p, h, heapIT, rid, row)
				m.put(rid, row)
				if loc := updLocate(t, p, h, rid); loc != rid {
					t.Fatalf("Update #%d to %d bytes on a page with room: Locate = %v, want %v", k, n, loc, rid)
				}
				heapWantRow(t, fmt.Sprintf("Get after Update #%d to %d bytes", k, n), heapGet(t, p, h, heapIT, rid), row)
				m.check(t, p, h, fmt.Sprintf("after Update #%d to %d bytes", k, n))
			}
		})
	}
}

func TestOverflowForwardedSpilledRows(t *testing.T) {
	p, h := heapNew(t)
	es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
	m := ovNewModel(heapIT)
	for _, e := range es {
		m.put(e.rid, e.row)
	}
	onHome := es[:len(es)-1]
	first, mid, last := onHome[0].rid, onHome[len(onHome)/2].rid, onHome[len(onHome)-1].rid
	for k, rid := range []storage.RID{first, mid, last} {
		row := ovRow(500+k, []int{1000, 256 + ovO + 1, 300}[k])
		updUpdate(t, p, h, heapIT, rid, row)
		m.put(rid, row)
		loc := updLocate(t, p, h, rid)
		if loc == rid {
			t.Fatalf("Update of %v on a packed page to a spilled value: not forwarded", rid)
		}
		updGetFails(t, p, h, heapIT, loc)
		updDeleteFails(t, p, h, loc)
		updUpdateFails[*dberr.ExecError](t, p, h, heapIT, loc, ovRow(1, 10))
		heapWantRow(t, "Get(home)", heapGet(t, p, h, heapIT, rid), row)
	}
	if f := m.check(t, p, h, "three forwarded spilled rows"); f != 3 {
		t.Fatalf("%d rows forwarded, want 3", f)
	}
	// Another long value of a different length.
	row := ovRow(600, 256+2*ovO+1)
	updUpdate(t, p, h, heapIT, first, row)
	m.put(first, row)
	m.check(t, p, h, "after long -> longer")
	// Back to a short value.
	row = heapTextRow(601, 100)
	updUpdate(t, p, h, heapIT, mid, row)
	m.put(mid, row)
	m.check(t, p, h, "after long -> short")
	// Delete frees both slots.
	loc := updLocate(t, p, h, last)
	heapDelete(t, p, h, last)
	m.del(last)
	updSlotDeleted(t, p, h, last, "home slot after Delete")
	updSlotDeleted(t, p, h, loc, "data slot after Delete")
	m.check(t, p, h, "after deleting a forwarded spilled row")
}

// --- acceptance: deleting spilled rows ----------------------------------------------------

func TestOverflowDeleteSpilledRows(t *testing.T) {
	p, h := heapNew(t)
	m := ovNewModel(heapIT)
	var rids []storage.RID
	for i, n := range []int{1000, 10, 256 + ovO + 1, 257, 256 + 3*ovO, 0, 300} {
		rids = append(rids, m.insert(t, p, h, ovRow(i, n)))
	}
	for _, idx := range []int{2, 0, 6, 4} {
		heapDelete(t, p, h, rids[idx])
		m.del(rids[idx])
		heapGetFails(t, p, h, heapIT, rids[idx])
		m.check(t, p, h, fmt.Sprintf("after deleting row %d", idx))
		updDeleteFails(t, p, h, rids[idx])
	}
	for i, n := range []int{256 + 2*ovO, 5, 1000} {
		m.insert(t, p, h, ovRow(900+i, n))
		m.check(t, p, h, fmt.Sprintf("after re-insert %d", i))
	}
}

// --- acceptance: RIDs on overflow pages ------------------------------------------------------

func TestOverflowPageRIDsRejected(t *testing.T) {
	p, h := heapNew(t)
	m := ovNewModel(heapIT)
	lens := []int{256 + 2*ovO, 20, 1000, 256 + ovO + 1}
	chains := 0
	for i, n := range lens {
		m.insert(t, p, h, ovHdrRow(t, i, n))
		chains += ovChain(n)
	}
	over := ovOverflowPages(t, p, h, m)
	if len(over) != chains {
		t.Fatalf("%d pages hold no row, want %d overflow pages", len(over), chains)
	}
	long := ovRow(77, 256+ovO+1)
	for _, pg := range over {
		rid := storage.RID{Page: pg, Slot: 0}
		calls := []struct {
			name string
			call func() error
		}{
			{"Get", func() error { _, err := h.Get(heapIT, rid); return err }},
			{"Locate", func() error { _, err := h.Locate(rid); return err }},
			{"Delete", func() error { return h.Delete(rid) }},
			{"Update short", func() error { return h.Update(heapIT, rid, ovRow(78, 10)) }},
			{"Update long", func() error { return h.Update(heapIT, rid, long) }},
		}
		for _, c := range calls {
			snap := ovTake(t, p, h, m)
			err := c.call()
			heapWantErr[*dberr.ExecError](t, fmt.Sprintf("%s(%v) on an overflow page", c.name, rid), err)
			heapPinned0(t, p, c.name)
			snap.same(t, p, h, m, fmt.Sprintf("after %s(%v)", c.name, rid))
		}
	}
}

// --- acceptance: AddColumn -------------------------------------------------------------------

func TestOverflowSpilledRowAfterAddColumn(t *testing.T) {
	cat := catalog.New()
	if err := cat.CreateTable("t", []catalog.Column{{Name: "a", Type: value.KindInt}, {Name: "b", Type: value.KindText}}); err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	oldKinds := heapKinds(t, cat, "t")
	p, h := heapNew(t)
	var old []heapEntry
	for i, n := range []int{1000, 20, 256 + ovO + 1, ovMiB, 257} {
		row := ovRow(i, n)
		old = append(old, heapEntry{heapInsert(t, p, h, oldKinds, row), row})
	}
	if err := cat.AddColumn("t", catalog.Column{Name: "c", Type: value.KindBool}); err != nil {
		t.Fatalf("AddColumn: %v", err)
	}
	newKinds := heapKinds(t, cat, "t")
	m := ovNewModel(newKinds)
	for _, e := range old {
		padded := append(append([]value.Value{}, e.row...), value.Null())
		heapWantRow(t, fmt.Sprintf("Get(%v) with new kinds", e.rid), heapGet(t, p, h, newKinds, e.rid), padded)
		m.put(e.rid, padded)
	}
	m.insert(t, p, h, []value.Value{value.Int(9), value.Text(ovText(256+ovO, 9)), value.Bool(true)})
	m.check(t, p, h, "after AddColumn")
}

// --- acceptance: pins ----------------------------------------------------------------------

func TestOverflowScanClosedEarlyHoldsNoPins(t *testing.T) {
	p, h := heapNew(t)
	for i := 0; i < 10; i++ {
		heapInsert(t, p, h, heapIT, ovRow(i, 256+ovO+i))
	}
	c := h.Scan(heapIT)
	for i := 0; i < 3; i++ {
		_, row, ok, err := c.Next()
		heapPinned0(t, p, fmt.Sprintf("Next #%d", i))
		if err != nil || !ok {
			t.Fatalf("Next #%d: ok=%v err=%v", i, ok, err)
		}
		heapWantRow(t, fmt.Sprintf("row %d", i), row, ovRow(i, 256+ovO+i))
	}
	c.Close()
	heapPinned0(t, p, "Close")
	if _, _, ok, err := c.Next(); ok || err != nil {
		t.Fatalf("Next after Close: ok=%v err=%v, want false, nil", ok, err)
	}
	heapPinned0(t, p, "Next after Close")
}

// --- acceptance: seeded random model check -----------------------------------------------------

func ovRandLen(rng *rand.Rand) int {
	edges := []int{0, 1, 255, 256, 257, 256 + ovO - 1, 256 + ovO, 256 + ovO + 1, 256 + 3*ovO}
	switch r := rng.Intn(100); {
	case r < 15:
		return edges[rng.Intn(len(edges))]
	case r < 60:
		return rng.Intn(301)
	default:
		return rng.Intn(256 + 3*ovO + 1)
	}
}

func ovRandRow(rng *rand.Rand, id int) []value.Value {
	row := []value.Value{value.Int(int64(id)), value.Text(ovText(ovRandLen(rng), id)), value.Null()}
	if rng.Intn(8) == 0 {
		row[0] = value.Null()
	}
	if rng.Intn(10) == 0 {
		row[1] = value.Null()
	}
	if rng.Intn(3) == 0 {
		row[2] = value.Text(ovText(ovRandLen(rng), id+1))
	}
	return row
}

func ovRandomRun(t *testing.T, seed int64, ops int) {
	t.Helper()
	rng := rand.New(rand.NewSource(seed))
	p, h := heapNew(t)
	m := ovNewModel(ovRC)
	inserts, updates, deletes, fails, spilled := 0, 0, 0, 0, 0
	badRow := func(id int) []value.Value {
		return []value.Value{value.Int(int64(id)), value.Text(ovText(257+rng.Intn(3*ovO), id)), value.Int(1)}
	}
	for op := 0; op < ops; op++ {
		r := rng.Intn(100)
		switch {
		case r < 20 && len(m.rows) > 0:
			rid := heapPickRID(rng, heapLiveKeys(m.rows))
			row := ovRandRow(rng, 100_000+op)
			updUpdate(t, p, h, ovRC, rid, row)
			m.put(rid, row)
			updates++
		case r < 32 && len(m.rows) > 0:
			rid := heapPickRID(rng, heapLiveKeys(m.rows))
			heapDelete(t, p, h, rid)
			m.del(rid)
			deletes++
		case r < 36 && len(m.rows) > 0:
			rid := heapPickRID(rng, heapLiveKeys(m.rows))
			np := heapPages(t, p, h)
			updUpdateFails[*dberr.TypeError](t, p, h, ovRC, rid, badRow(op))
			if n := heapPages(t, p, h); n != np {
				t.Fatalf("op %d: failed Update changed NumPages %d -> %d", op, np, n)
			}
			heapWantRow(t, fmt.Sprintf("op %d: Get after failed Update", op), heapGet(t, p, h, ovRC, rid), m.rows[rid])
			fails++
		case r < 40:
			np := heapPages(t, p, h)
			_, err := h.Insert(ovRC, badRow(op))
			heapWantErr[*dberr.TypeError](t, fmt.Sprintf("op %d: Insert", op), err)
			heapPinned0(t, p, "failed Insert")
			if n := heapPages(t, p, h); n != np {
				t.Fatalf("op %d: failed Insert changed NumPages %d -> %d", op, np, n)
			}
			fails++
		case r < 43 && len(m.dead) > 0:
			rid := heapPickRID(rng, m.dead)
			np := heapPages(t, p, h)
			updDeleteFails(t, p, h, rid)
			if n := heapPages(t, p, h); n != np {
				t.Fatalf("op %d: failed Delete changed NumPages %d -> %d", op, np, n)
			}
			fails++
		default:
			m.insert(t, p, h, ovRandRow(rng, op))
			inserts++
		}
		if op%300 == 299 {
			m.check(t, p, h, fmt.Sprintf("seed %d after op %d", seed, op))
		}
	}
	m.check(t, p, h, fmt.Sprintf("seed %d final", seed))
	for _, row := range m.rows {
		if (row[1].Kind == value.KindText && len(row[1].S) > 256) || (row[2].Kind == value.KindText && len(row[2].S) > 256) {
			spilled++
		}
	}
	if inserts < 800 || updates < 300 || deletes < 150 || fails < 100 || spilled < 50 {
		t.Fatalf("test bug: weak mix: %d inserts, %d updates, %d deletes, %d failing calls, %d spilled live rows", inserts, updates, deletes, fails, spilled)
	}
}

func TestOverflowRandomInsertUpdateDelete(t *testing.T) {
	for _, seed := range []int64{13, 20261206} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			ovRandomRun(t, seed, 2400)
		})
	}
}

// --- acceptance: concurrent readers -------------------------------------------------------------

func TestOverflowConcurrentReaders(t *testing.T) {
	p, h := heapNew(t)
	es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
	m := ovNewModel(heapIT)
	for _, e := range es {
		m.put(e.rid, e.row)
	}
	for k, idx := range []int{1, 9, 20, 30} {
		row := ovRow(700+k, []int{257, 1000, 256 + ovO + 1, 256 + 2*ovO}[k])
		updUpdate(t, p, h, heapIT, es[idx].rid, row)
		m.put(es[idx].rid, row)
	}
	for i, n := range []int{256, 257, 1000, 256 + ovO, 256 + ovO + 1, 256 + 2*ovO + 7, 0, 300} {
		m.insert(t, p, h, ovRow(800+i, n))
	}
	if m.check(t, p, h, "setup") == 0 {
		t.Fatalf("test bug: no forwarded rows")
	}
	want := m.entries()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for round := 0; round < 10; round++ {
				for i := g % 3; i < len(want); i += 3 {
					got, err := h.Get(heapIT, want[i].rid)
					if err != nil || !heapRowsEqual(got, want[i].row) {
						t.Errorf("goroutine %d: Get(%v) = %s, %v", g, want[i].rid, heapShow(got), err)
						return
					}
				}
				c := h.Scan(heapIT)
				n := 0
				for {
					rid, row, ok, err := c.Next()
					if err != nil {
						t.Errorf("goroutine %d: Next: %v", g, err)
						break
					}
					if !ok {
						break
					}
					if n >= len(want) || rid != want[n].rid || !heapRowsEqual(row, want[n].row) {
						t.Errorf("goroutine %d: scan row %d = %v %s, unexpected", g, n, rid, heapShow(row))
						break
					}
					n++
				}
				c.Close()
				if n != len(want) && !t.Failed() {
					t.Errorf("goroutine %d: scan returned %d rows, want %d", g, n, len(want))
				}
			}
		}(g)
	}
	wg.Wait()
	heapPinned0(t, p, "concurrent readers")
}
