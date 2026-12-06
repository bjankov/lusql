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

// Step 13: overflow pages for TEXT values longer than 256 bytes
// (D-22, D-21, D-19, D-14, D-46). Helpers shared with heap_test.go,
// heap_delete_test.go and heap_update_test.go (heapNew, heapInsert, updPack, ...).
//
// Expected page counts use the literal 256 rather than InlineTextSize, so a
// wrong constant can't hide a wrong count. A TEXT of n bytes needs
// ovChain(n) = ceil((n-256)/OverflowDataSize) overflow pages (0 if n <= 256).
// Tests never assert NumPages after a successful Update or Delete of a spilled
// row (Step 14 territory).

// Both constants are untyped: each must convert implicitly to int and int64.
var (
	_ int   = storage.InlineTextSize
	_ int64 = storage.InlineTextSize
	_ int   = storage.OverflowDataSize
	_ int64 = storage.OverflowDataSize
)

const (
	ovO   = storage.OverflowDataSize
	ovMiB = 1 << 20
)

// --- helpers ----------------------------------------------------------------

func ovChain(n int) int {
	if n <= 256 {
		return 0
	}
	return (n - 256 + ovO - 1) / ovO
}

// ovBytes is n pseudo-random bytes (any byte value, not valid UTF-8 in
// general), different for each seed and never periodic, so a swapped or
// misplaced chunk can't read back equal.
func ovBytes(seed, n int) string {
	b := make([]byte, n)
	x := uint32(seed)*2654435761 + 12345
	for i := range b {
		x = x*1664525 + 1013904223
		b[i] = byte(x >> 24)
	}
	return string(b)
}

// ovAllBytes is n bytes where every 256-byte block holds every byte value
// 0x00-0xFF once, shifted per block so the content is not periodic.
func ovAllBytes(seed, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i) + byte(i>>8)*101 + byte(seed)
	}
	return string(b)
}

// ovHeaderCopies is n bytes: a 256-byte prefix, then repeated copies of the
// first 32 bytes of a freshly initialised slotted page. Tail bytes that are
// mistaken for a slotted page header are then likely to load.
func ovHeaderCopies(t *testing.T, seed, n int) string {
	t.Helper()
	buf := make([]byte, storage.PageSize)
	if _, err := storage.InitSlottedPage(buf); err != nil {
		t.Fatalf("InitSlottedPage: %v", err)
	}
	hdr := buf[:32]
	b := []byte(ovBytes(seed, min(n, 256)))
	for len(b) < n {
		b = append(b, hdr...)
	}
	return string(b[:n])
}

func ovHasAllBytes(s string) bool {
	var seen [256]bool
	for i := 0; i < len(s); i++ {
		seen[s[i]] = true
	}
	for _, ok := range seen {
		if !ok {
			return false
		}
	}
	return true
}

// ovPattern is a named content generator.
type ovPattern struct {
	name string
	gen  func(t *testing.T, seed, n int) string
}

var ovPatterns = []ovPattern{
	{"random", func(_ *testing.T, seed, n int) string { return ovBytes(seed, n) }},
	{"all bytes", func(_ *testing.T, seed, n int) string { return ovAllBytes(seed, n) }},
	{"header copies", ovHeaderCopies},
}

// ovRow is an [INTEGER, TEXT] row.
func ovRow(id int, s string) []value.Value {
	return []value.Value{value.Int(int64(id)), value.Text(s)}
}

// ovEdgeLengths are the TEXT lengths the step names.
func ovEdgeLengths() []int {
	return []int{0, 1, 255, 256, 257, 256 + ovO - 1, 256 + ovO, 256 + ovO + 1, ovMiB}
}

func ovInsertFails[E error](t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, row []value.Value) {
	t.Helper()
	before := heapPages(t, p, h)
	_, err := h.Insert(cols, row)
	heapWantErr[E](t, fmt.Sprintf("Insert(%s)", heapShow(row)), err)
	heapPinned0(t, p, "failed Insert")
	if n := heapPages(t, p, h); n != before {
		t.Fatalf("failed Insert(%s) changed NumPages from %d to %d", heapShow(row), before, n)
	}
}

// ovUpdateFails checks a failing Update: error kind, no pin, NumPages and
// Locate(rid) unchanged (Locate only if rid was a live row before).
func ovUpdateFails[E error](t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, rid storage.RID, row []value.Value) {
	t.Helper()
	before := heapPages(t, p, h)
	locBefore, locErr := h.Locate(rid)
	heapPinned0(t, p, "Locate")
	updUpdateFails[E](t, p, h, cols, rid, row)
	if n := heapPages(t, p, h); n != before {
		t.Fatalf("failed Update(%v, %s) changed NumPages from %d to %d", rid, heapShow(row), before, n)
	}
	if locErr == nil {
		if got := updLocate(t, p, h, rid); got != locBefore {
			t.Fatalf("failed Update(%v) moved the row: Locate %v -> %v", rid, locBefore, got)
		}
	}
}

// ovModel is the expected content of a heap: home RID -> row.
type ovModel struct {
	cols []value.Kind
	rows map[storage.RID][]value.Value
}

func ovNewModel(cols []value.Kind, es []heapEntry) *ovModel {
	m := &ovModel{cols: cols, rows: map[storage.RID][]value.Value{}}
	for _, e := range es {
		m.rows[e.rid] = e.row
	}
	return m
}

func (m *ovModel) add(rid storage.RID, row []value.Value) {
	m.rows[rid] = row
}

// entries builds the expected scan: the model's rows in ascending RID order.
func (m *ovModel) entries() []heapEntry {
	out := make([]heapEntry, 0, len(m.rows))
	for rid, row := range m.rows {
		out = append(out, heapEntry{rid, row})
	}
	heapSortEntries(out)
	return out
}

// check compares h with the model: Get of every row, the full scan, Locate of
// every row (distinct targets, never another row's home, and Get on a data
// slot fails), every page named by a row's RID or Locate loads as a slotted
// page, every page that doesn't load is refused with a *dberr.ExecError, and
// the live slots over the pages that load equal rows + forwarded rows. It
// returns the set of pages named by a row's RID or Locate result.
func (m *ovModel) check(t *testing.T, p *storage.Pool, h *storage.Heap, when string) map[storage.PageID]bool {
	t.Helper()
	want := m.entries()
	for _, e := range want {
		heapWantRow(t, fmt.Sprintf("%s: Get(%v)", when, e.rid), heapGet(t, p, h, m.cols, e.rid), e.row)
	}
	heapWantEntries(t, when+": scan", heapScanAll(t, p, h, m.cols), want)
	named := map[storage.PageID]bool{}
	seen := map[storage.RID]storage.RID{}
	forwarded := 0
	for _, e := range want {
		named[e.rid.Page] = true
		loc := updLocate(t, p, h, e.rid)
		named[loc.Page] = true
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
	live := 0
	n := heapPages(t, p, h)
	for id := 0; id < n; id++ {
		pg, err := storage.LoadSlottedPage(updPageBytes(t, p, h, storage.PageID(id)))
		if err != nil {
			heapWantErr[*dberr.ExecError](t, fmt.Sprintf("%s: LoadSlottedPage(page %d)", when, id), err)
			if named[storage.PageID(id)] {
				t.Fatalf("%s: page %d holds rows but LoadSlottedPage refuses it: %v", when, id, err)
			}
			continue
		}
		for s := 0; s < pg.SlotCount(); s++ {
			if _, err := pg.Get(storage.SlotID(s)); err == nil {
				live++
			}
		}
	}
	if wantN := len(want) + forwarded; live != wantN {
		t.Fatalf("%s: %d live slots on slotted pages, want %d (%d rows + %d forwarded)", when, live, wantN, len(want), forwarded)
	}
	return named
}

// ovNotSlotted checks that LoadSlottedPage refuses every page of h that is
// not in named with a *dberr.ExecError, and returns how many there are.
func ovNotSlotted(t *testing.T, p *storage.Pool, h *storage.Heap, named map[storage.PageID]bool, when string) int {
	t.Helper()
	count := 0
	for id := 0; id < heapPages(t, p, h); id++ {
		if named[storage.PageID(id)] {
			continue
		}
		count++
		_, err := storage.LoadSlottedPage(updPageBytes(t, p, h, storage.PageID(id)))
		heapWantErr[*dberr.ExecError](t, fmt.Sprintf("%s: LoadSlottedPage(page %d), named by no row", when, id), err)
	}
	return count
}

// ovSame checks that h and twin give the same next Insert RID and the same
// NumPages for row, and that both read it back.
func ovSame(t *testing.T, p *storage.Pool, h *storage.Heap, tp *storage.Pool, twin *storage.Heap, cols []value.Kind, row []value.Value) storage.RID {
	t.Helper()
	want := heapInsert(t, tp, twin, cols, row)
	got := heapInsert(t, p, h, cols, row)
	if got != want {
		t.Fatalf("Insert after the failed call got %v, want %v (as without the failed call)", got, want)
	}
	if a, b := heapPages(t, p, h), heapPages(t, tp, twin); a != b {
		t.Fatalf("NumPages after the next Insert = %d, want %d (as without the failed call)", a, b)
	}
	heapWantRow(t, "Get of the next Insert", heapGet(t, p, h, cols, got), row)
	return got
}

// ovTextCols returns n TEXT kinds.
func ovTextCols(n int) []value.Kind {
	out := make([]value.Kind, n)
	for i := range out {
		out[i] = value.KindText
	}
	return out
}

// ovTexts returns a row of n TEXT values of length l each, distinct by seed.
func ovTexts(seed, n, l int) []value.Value {
	out := make([]value.Value, n)
	for i := range out {
		out[i] = value.Text(ovBytes(seed*100+i, l))
	}
	return out
}

// ovTenLong is a 16-TEXT row with 10 values of 1000 bytes and 6 NULLs.
func ovTenLong(seed int) []value.Value {
	row := ovTexts(seed, 16, 1000)
	for _, i := range []int{1, 4, 7, 10, 13, 15} {
		row[i] = value.Null()
	}
	return row
}

// --- acceptance: constants ----------------------------------------------------

func TestOverflowConstants(t *testing.T) {
	if storage.InlineTextSize != 256 {
		t.Fatalf("InlineTextSize = %d, want 256", storage.InlineTextSize)
	}
	lo, hi := storage.PageSize-64, storage.PageSize-32
	if ovO < lo || ovO > hi {
		t.Fatalf("OverflowDataSize = %d, want %d <= OverflowDataSize <= %d", ovO, lo, hi)
	}
}

// --- acceptance: page counts for one row --------------------------------------

func TestOverflowSingleRowPageCounts(t *testing.T) {
	cases := []struct {
		l     int
		pages int
	}{
		{0, 1},
		{1, 1},
		{255, 1},
		{256, 1},
		{257, 2},
		{256 + ovO - 1, 2},
		{256 + ovO, 2},
		{256 + ovO + 1, 3},
		{256 + 2*ovO, 3},
		{256 + 2*ovO + 1, 4},
		{256 + 3*ovO, 4},
		{ovMiB, 1 + (ovMiB-256+ovO-1)/ovO},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("len %d", c.l), func(t *testing.T) {
			p, h := heapNew(t)
			row := ovRow(7, ovBytes(c.l, c.l))
			rid := heapInsert(t, p, h, heapIT, row)
			if rid != (storage.RID{Page: 0, Slot: 0}) {
				t.Fatalf("Insert into a new heap = %v, want {0 0}", rid)
			}
			if n := heapPages(t, p, h); n != c.pages {
				t.Fatalf("NumPages = %d, want %d", n, c.pages)
			}
			heapWantRow(t, "Get", heapGet(t, p, h, heapIT, rid), row)
		})
	}
}

// --- acceptance: byte-for-byte round trip -------------------------------------

func TestOverflowRoundTripEachLength(t *testing.T) {
	for _, l := range ovEdgeLengths() {
		for pi, pat := range ovPatterns {
			t.Run(fmt.Sprintf("len %d %s", l, pat.name), func(t *testing.T) {
				s := pat.gen(t, l+pi, l)
				if len(s) != l {
					t.Fatalf("test bug: content is %d bytes, want %d", len(s), l)
				}
				if pat.name == "all bytes" && l >= 256 && !ovHasAllBytes(s) {
					t.Fatalf("test bug: content lacks some byte value")
				}
				p, h := heapNew(t)
				m := ovNewModel(heapIT, nil)
				row := ovRow(1, s)
				m.add(heapInsert(t, p, h, heapIT, row), row)
				// A neighbour with a NULL INTEGER, and the same content
				// again, so each row must find its own chain.
				nb := []value.Value{value.Null(), value.Text(s)}
				m.add(heapInsert(t, p, h, heapIT, nb), nb)
				short := ovRow(3, "z")
				m.add(heapInsert(t, p, h, heapIT, short), short)
				m.check(t, p, h, "after inserts")
			})
		}
	}
}

func TestOverflowRoundTripManyOnOneHeap(t *testing.T) {
	p, h := heapNew(t)
	m := ovNewModel(heapIT, nil)
	id := 0
	for round := 0; round < 2; round++ {
		for _, l := range ovEdgeLengths() {
			for pi, pat := range ovPatterns {
				id++
				row := ovRow(id, pat.gen(t, id*7+pi, l))
				m.add(heapInsert(t, p, h, heapIT, row), row)
			}
		}
	}
	m.check(t, p, h, "after inserts")
}

// ovRunesAt returns n bytes of ASCII filler with the UTF-8 encoding of r
// starting at each position in at.
func ovRunesAt(t *testing.T, n int, r rune, at ...int) string {
	t.Helper()
	b := bytes.Repeat([]byte{'x'}, n)
	enc := []byte(string(r))
	for _, a := range at {
		if a < 0 || a+len(enc) > n {
			t.Fatalf("test bug: rune at %d does not fit in %d bytes", a, n)
		}
		copy(b[a:], enc)
	}
	if !utf8.Valid(b) {
		t.Fatalf("test bug: overlapping runes")
	}
	return string(b)
}

func TestOverflowUTF8RunesStraddleBoundaries(t *testing.T) {
	const euro, clef = '€', '𝄞' // 3 and 4 bytes
	b1 := 256 + ovO             // first overflow page boundary
	b2 := 256 + 2*ovO           // second overflow page boundary
	cases := []struct {
		name string
		n    int
		r    rune
		at   []int
	}{
		{"3-byte at 254, value ends inside it", 257, euro, []int{254}},
		{"3-byte at 255", 300, euro, []int{255}},
		{"4-byte at 253", 300, clef, []int{253}},
		{"4-byte at 255", 260, clef, []int{255}},
		{"3-byte at 254 and first page boundary", b1 + 100, euro, []int{254, b1 - 2}},
		{"4-byte at 253 and first page boundary", b1 + 1, clef, []int{253, b1 - 3}},
		{"4-byte at 255 and first page boundary, value ends inside it", b1 + 3, clef, []int{255, b1 - 1}},
		{"3-byte at both page boundaries", b2 + 10, euro, []int{254, b1 - 1, b2 - 2}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := ovRunesAt(t, c.n, c.r, c.at...)
			p, h := heapNew(t)
			row := ovRow(5, s)
			rid := heapInsert(t, p, h, heapIT, row)
			got := heapGet(t, p, h, heapIT, rid)
			heapWantRow(t, "Get", got, row)
			if !utf8.ValidString(got[1].S) {
				t.Fatalf("Get returned invalid UTF-8")
			}
			ovNewModel(heapIT, []heapEntry{{rid, row}}).check(t, p, h, "after insert")
		})
	}
}

// --- acceptance: several long values in one row --------------------------------

func TestOverflowSeveralLongValuesInOneRow(t *testing.T) {
	tx, in := value.KindText, value.KindInt
	a := func(n int) value.Value { return value.Text(ovBytes(1000+n, n)) }
	b := func(n int) value.Value { return value.Text(ovAllBytes(3, n)) }
	cases := []struct {
		name  string
		cols  []value.Kind
		row   []value.Value
		longs []int
	}{
		{"long short long null", []value.Kind{tx, tx, tx, in},
			[]value.Value{a(300), value.Text("hi"), b(256 + 2*ovO + 5), value.Null()}, []int{300, 256 + 2*ovO + 5}},
		{"null long long short", []value.Kind{in, tx, tx, tx},
			[]value.Value{value.Null(), b(256 + ovO + 1), a(257), value.Text("short")}, []int{256 + ovO + 1, 257}},
		{"short long null long", []value.Kind{tx, tx, tx, tx},
			[]value.Value{value.Text(ovBytes(9, 256)), a(256 + ovO), value.Null(), b(ovMiB)}, []int{256 + ovO, ovMiB}},
		{"long long short null with int", []value.Kind{tx, in, tx, tx, tx},
			[]value.Value{a(256 + ovO - 1), value.Int(-5), b(1000), value.Text(""), value.Null()}, []int{256 + ovO - 1, 1000}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, h := heapNew(t)
			rid := heapInsert(t, p, h, c.cols, c.row)
			if rid != (storage.RID{}) {
				t.Fatalf("Insert into a new heap = %v, want {0 0}", rid)
			}
			want := 1
			for _, l := range c.longs {
				want += ovChain(l)
			}
			if n := heapPages(t, p, h); n != want {
				t.Fatalf("NumPages = %d, want %d (1 + each long value's pages)", n, want)
			}
			heapWantRow(t, "Get", heapGet(t, p, h, c.cols, rid), c.row)
			ovNewModel(c.cols, []heapEntry{{rid, c.row}}).check(t, p, h, "after insert")
		})
	}
}

// --- acceptance: overflow pages are never slotted pages -------------------------

func TestOverflowPagesAreNotSlottedPages(t *testing.T) {
	t.Run("single rows", func(t *testing.T) {
		for _, l := range []int{257, 256 + ovO, 256 + ovO + 1, 256 + 3*ovO} {
			for pi, pat := range ovPatterns {
				p, h := heapNew(t)
				row := ovRow(1, pat.gen(t, pi, l))
				m := ovNewModel(heapIT, nil)
				m.add(heapInsert(t, p, h, heapIT, row), row)
				when := fmt.Sprintf("len %d %s", l, pat.name)
				named := m.check(t, p, h, when)
				if got := ovNotSlotted(t, p, h, named, when); got != ovChain(l) {
					t.Fatalf("%s: %d pages named by no row, want %d overflow pages", when, got, ovChain(l))
				}
			}
		}
	})
	t.Run("many rows over several slotted pages", func(t *testing.T) {
		p, h := heapNew(t)
		m := ovNewModel(heapIT, nil)
		chains := 0
		lens := []int{10, 300, 2000, 256, 257, 256 + ovO + 1, 50, 5000}
		for i := 0; i < 80; i++ {
			l := lens[i%len(lens)]
			row := ovRow(i, ovHeaderCopies(t, i, l))
			m.add(heapInsert(t, p, h, heapIT, row), row)
			chains += ovChain(l)
		}
		named := m.check(t, p, h, "after inserts")
		if len(named) < 2 {
			t.Fatalf("test bug: rows on %d slotted pages, want several", len(named))
		}
		if got := ovNotSlotted(t, p, h, named, "after inserts"); got != chains {
			t.Fatalf("%d pages named by no row, want %d overflow pages", got, chains)
		}
		if n := heapPages(t, p, h); n != len(named)+chains {
			t.Fatalf("NumPages = %d, want %d slotted + %d overflow", n, len(named), chains)
		}
	})
	t.Run("forwarded spilled rows", func(t *testing.T) {
		p, h := heapNew(t)
		es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
		m := ovNewModel(heapIT, es)
		for _, idx := range []int{2, 9} {
			row := ovRow(500+idx, ovHeaderCopies(t, idx, 256+ovO+1))
			updUpdate(t, p, h, heapIT, es[idx].rid, row)
			m.add(es[idx].rid, row)
			if loc := updLocate(t, p, h, es[idx].rid); loc.Page == 0 {
				t.Fatalf("Locate(%v) = %v, want forwarded off the packed page", es[idx].rid, loc)
			}
		}
		named := m.check(t, p, h, "after forwarding")
		if got := ovNotSlotted(t, p, h, named, "after forwarding"); got == 0 {
			t.Fatalf("no page outside the rows' pages, want the overflow pages")
		}
	})
}

// --- acceptance: Scan over slotted and overflow pages --------------------------

func TestOverflowScanAcrossSlottedAndOverflowPages(t *testing.T) {
	p, h := heapNew(t)
	m := ovNewModel(heapIT, nil)
	lens := []int{10, 300, 2000, 256, 257, 256 + ovO + 1, 50, 0, 1000}
	for i := 0; i < 150; i++ {
		row := ovRow(i, ovHeaderCopies(t, i, lens[i%len(lens)]))
		m.add(heapInsert(t, p, h, heapIT, row), row)
	}
	// Sanity: slotted pages are interleaved with overflow pages.
	pages := map[storage.PageID]bool{}
	for rid := range m.rows {
		pages[rid.Page] = true
	}
	maxPage := storage.PageID(0)
	for pg := range pages {
		maxPage = max(maxPage, pg)
	}
	if len(pages) < 4 || int(maxPage)+1 == len(pages) {
		t.Fatalf("test bug: want >= 4 slotted pages with overflow pages between them, got %d slotted, max %d", len(pages), maxPage)
	}
	got := heapScanAll(t, p, h, heapIT)
	for i := 1; i < len(got); i++ {
		if !heapLess(got[i-1].rid, got[i].rid) {
			t.Fatalf("scan row %d at %v does not come after %v", i, got[i].rid, got[i-1].rid)
		}
	}
	heapWantEntries(t, "scan", got, m.entries())
	m.check(t, p, h, "after inserts")
}

func TestOverflowScanClosedEarlyHoldsNoPins(t *testing.T) {
	p, h := heapNew(t)
	var es []heapEntry
	for i, l := range []int{ovMiB, 300, 10, 256 + ovO + 1} {
		row := ovRow(i, ovBytes(i, l))
		es = append(es, heapEntry{heapInsert(t, p, h, heapIT, row), row})
	}
	c := h.Scan(heapIT)
	for i := 0; i < 2; i++ {
		rid, row, ok, err := c.Next()
		heapPinned0(t, p, fmt.Sprintf("Next #%d", i))
		if err != nil || !ok {
			t.Fatalf("Next #%d: ok=%v err=%v", i, ok, err)
		}
		if rid != es[i].rid {
			t.Fatalf("Next #%d: RID %v, want %v", i, rid, es[i].rid)
		}
		heapWantRow(t, fmt.Sprintf("Next #%d", i), row, es[i].row)
	}
	c.Close()
	heapPinned0(t, p, "Close")
	if _, _, ok, err := c.Next(); ok || err != nil {
		t.Fatalf("Next after Close: ok=%v err=%v, want false, nil", ok, err)
	}
	heapPinned0(t, p, "Next after Close")
}

// --- acceptance: small rows share the slotted page -----------------------------

func TestOverflowSmallRowsShareSlottedPageWithSpilledRows(t *testing.T) {
	p, h := heapNew(t)
	m := ovNewModel(heapIT, nil)
	ins := func(row []value.Value) storage.RID {
		t.Helper()
		rid := heapInsert(t, p, h, heapIT, row)
		m.add(rid, row)
		return rid
	}
	if rid := ins(ovRow(0, ovBytes(0, 256+ovO+1))); rid != (storage.RID{}) {
		t.Fatalf("first spilled row at %v, want {0 0}", rid)
	}
	pages := 3
	if n := heapPages(t, p, h); n != pages {
		t.Fatalf("NumPages = %d, want %d", n, pages)
	}
	small := 1
	smallRows := func(k int, wantPage storage.PageID) {
		t.Helper()
		for i := 0; i < k; i++ {
			rid := ins(ovRow(small, fmt.Sprintf("small-%d", small)))
			small++
			if rid.Page != wantPage {
				t.Fatalf("small row at %v, want page %d (the slotted page with room)", rid, wantPage)
			}
			if n := heapPages(t, p, h); n != pages {
				t.Fatalf("small row changed NumPages from %d to %d", pages, n)
			}
		}
	}
	smallRows(10, 0)
	if rid := ins(ovRow(1000, ovBytes(1000, 300))); rid.Page != 0 {
		t.Fatalf("second spilled row at %v, want page 0 (it has room)", rid)
	}
	pages++
	if n := heapPages(t, p, h); n != pages {
		t.Fatalf("NumPages = %d after a 300-byte value, want %d", n, pages)
	}
	smallRows(10, 0)
	m.check(t, p, h, "page 0 shared")

	// Fill page 0; the first row that doesn't fit opens one new slotted page.
	var second storage.PageID
	for i := 0; ; i++ {
		if i > 10_000 {
			t.Fatalf("test bug: page 0 never filled")
		}
		rid := ins(ovRow(small, fmt.Sprintf("small-%d", small)))
		small++
		if rid.Page == 0 {
			if n := heapPages(t, p, h); n != pages {
				t.Fatalf("small row on page 0 changed NumPages from %d to %d", pages, n)
			}
			continue
		}
		if int(rid.Page) != pages {
			t.Fatalf("row that didn't fit on page 0 at %v, want new page %d", rid, pages)
		}
		pages++
		second = rid.Page
		break
	}
	if n := heapPages(t, p, h); n != pages {
		t.Fatalf("NumPages = %d after opening a second slotted page, want %d", n, pages)
	}
	if rid := ins(ovRow(2000, ovBytes(2000, 256+2*ovO))); rid.Page != second {
		t.Fatalf("spilled row at %v, want page %d (the last slotted page, which has room)", rid, second)
	}
	pages += 2
	if n := heapPages(t, p, h); n != pages {
		t.Fatalf("NumPages = %d, want %d", n, pages)
	}
	smallRows(5, second)
	m.check(t, p, h, "after filling")
}

// --- acceptance: MaxRowSize applies to the inline part ---------------------------

func TestOverflowInlineTooWideInsertFails(t *testing.T) {
	cols := ovTextCols(16)
	builds := []struct {
		name  string
		build func(t *testing.T) (*storage.Pool, *storage.Heap)
	}{
		{"new heap", func(t *testing.T) (*storage.Pool, *storage.Heap) { return heapNew(t) }},
		{"heap with rows", func(t *testing.T) (*storage.Pool, *storage.Heap) {
			p, h := heapNew(t)
			heapInsert(t, p, h, cols, ovTexts(1, 16, 3))
			heapInsert(t, p, h, cols, ovTenLong(2))
			heapInsert(t, p, h, cols, make([]value.Value, 16)) // all NULL
			return p, h
		}},
		{"last slotted page packed", func(t *testing.T) (*storage.Pool, *storage.Heap) {
			p, h := heapNew(t)
			es := updPack(t, p, h, cols, func(i int) []value.Value { return ovTexts(i, 16, 5) })
			heapDelete(t, p, h, es[len(es)-1].rid) // page 1 keeps a deleted slot
			return p, h
		}},
	}
	bad := []struct {
		name string
		row  []value.Value
	}{
		{"16 x 1000", ovTexts(50, 16, 1000)},
		{"16 x 257", ovTexts(51, 16, 257)},
		{"15 x 256 + 1 x 257", append(ovTexts(52, 15, 256), value.Text(ovBytes(53, 257)))},
	}
	for _, b := range builds {
		for _, bc := range bad {
			t.Run(b.name+" "+bc.name, func(t *testing.T) {
				p, h := b.build(t)
				tp, twin := b.build(t)
				before := heapScanAll(t, p, h, cols)
				ovInsertFails[*dberr.ExecError](t, p, h, cols, bc.row)
				heapWantEntries(t, "scan after failed Insert", heapScanAll(t, p, h, cols), before)
				ovSame(t, p, h, tp, twin, cols, ovTenLong(60))
				ovSame(t, p, h, tp, twin, cols, ovTexts(61, 16, 2))
				heapWantEntries(t, "scan vs twin", heapScanAll(t, p, h, cols), heapScanAll(t, tp, twin, cols))
			})
		}
	}
}

func TestOverflowTenLongColumnsInsertSucceeds(t *testing.T) {
	cases := []struct {
		name  string
		cols  []value.Kind
		row   []value.Value
		pages int
	}{
		{"10 TEXT of 1000", ovTextCols(10), ovTexts(7, 10, 1000), 1 + 10*ovChain(1000)},
		{"16 TEXT, 10 of 1000 and 6 NULL", ovTextCols(16), ovTenLong(8), 1 + 10*ovChain(1000)},
		{"10 TEXT of 256+O+1", ovTextCols(10), ovTexts(9, 10, 256+ovO+1), 1 + 10*ovChain(256+ovO+1)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, h := heapNew(t)
			rid := heapInsert(t, p, h, c.cols, c.row)
			if rid != (storage.RID{}) {
				t.Fatalf("Insert into a new heap = %v, want {0 0}", rid)
			}
			if n := heapPages(t, p, h); n != c.pages {
				t.Fatalf("NumPages = %d, want %d", n, c.pages)
			}
			heapWantRow(t, "Get", heapGet(t, p, h, c.cols, rid), c.row)
			ovNewModel(c.cols, []heapEntry{{rid, c.row}}).check(t, p, h, "after insert")
		})
	}
}

func TestOverflowMaxRowSizeAppliesAfterSpilling(t *testing.T) {
	cols := ovTextCols(16)
	// 16 TEXT columns encode to 2 + 2 + 16*4 = 68 bytes plus the text bytes.
	rowOf := func(last int) []value.Value {
		return append(ovTexts(70, 15, 256), value.Text(ovBytes(71, last)))
	}
	if enc, err := storage.EncodeRow(cols, rowOf(136)); err != nil || len(enc) != storage.MaxRowSize {
		t.Fatalf("test bug: row encodes to %d bytes (err %v), want MaxRowSize %d", len(enc), err, storage.MaxRowSize)
	}
	t.Run("no spill, exactly MaxRowSize", func(t *testing.T) {
		p, h := heapNew(t)
		row := rowOf(136)
		rid := heapInsert(t, p, h, cols, row)
		if n := heapPages(t, p, h); n != 1 || rid != (storage.RID{}) {
			t.Fatalf("Insert = %v, NumPages = %d; want {0 0}, 1", rid, n)
		}
		heapWantRow(t, "Get", heapGet(t, p, h, cols, rid), row)
	})
	t.Run("no spill, MaxRowSize+1", func(t *testing.T) {
		p, h := heapNew(t)
		ovInsertFails[*dberr.ExecError](t, p, h, cols, rowOf(137))
		if n := heapPages(t, p, h); n != 0 {
			t.Fatalf("NumPages = %d, want 0", n)
		}
	})
	t.Run("raw row too wide, inline part fits", func(t *testing.T) {
		// 14 x 256, one 5000-byte value and a NULL: at most
		// 2+2+15*4 + 14*256 + (272+4) = 3924 bytes inline, under MaxRowSize.
		p, h := heapNew(t)
		row := append(ovTexts(72, 14, 256), value.Text(ovBytes(73, 5000)), value.Null())
		rid := heapInsert(t, p, h, cols, row)
		if rid != (storage.RID{}) {
			t.Fatalf("Insert = %v, want {0 0}", rid)
		}
		if n := heapPages(t, p, h); n != 1+ovChain(5000) {
			t.Fatalf("NumPages = %d, want %d", n, 1+ovChain(5000))
		}
		heapWantRow(t, "Get", heapGet(t, p, h, cols, rid), row)
	})
}

// --- acceptance: failed calls write no overflow pages ----------------------------

var ovIT2 = []value.Kind{value.KindInt, value.KindText, value.KindText}

// ovBadRows are rows with a TEXT over 256 bytes and a wrong-kind value
// (TypeError) or the wrong length (ExecError), for cols ovIT2.
func ovBadRows() []struct {
	name    string
	row     []value.Value
	typeErr bool
} {
	l1, l2 := value.Text(ovBytes(80, 256+ovO+1)), value.Text(ovBytes(81, 1000))
	return []struct {
		name    string
		row     []value.Value
		typeErr bool
	}{
		{"wrong kind before long values", []value.Value{value.Text("x"), l1, l2}, true},
		{"wrong kind after long value", []value.Value{value.Int(1), l1, value.Int(5)}, true},
		{"bool in TEXT after long value", []value.Value{value.Int(1), l2, value.Bool(true)}, true},
		{"wrong kind between long values", []value.Value{value.Bool(false), l1, l2}, true},
		{"too few values", []value.Value{value.Int(1), l1}, false},
		{"too many values", []value.Value{value.Int(1), l1, l2, value.Text("extra")}, false},
	}
}

func ovFailOn[E error](t *testing.T, insert bool, p *storage.Pool, h *storage.Heap, rid storage.RID, row []value.Value) {
	t.Helper()
	if insert {
		ovInsertFails[E](t, p, h, ovIT2, row)
	} else {
		ovUpdateFails[E](t, p, h, ovIT2, rid, row)
	}
}

// ovFailFixture builds a heap with short, spilled and forwarded spilled rows
// on cols ovIT2. targets names rows to update.
func ovFailFixture(t *testing.T) (*storage.Pool, *storage.Heap, *ovModel, map[string]storage.RID) {
	t.Helper()
	p, h := heapNew(t)
	es := updPack(t, p, h, ovIT2, func(i int) []value.Value {
		return []value.Value{value.Int(int64(i)), value.Text(ovBytes(i, 90)), value.Null()}
	})
	m := ovNewModel(ovIT2, es)
	spilled := []value.Value{value.Int(900), value.Text(ovBytes(900, 256+2*ovO+3)), value.Text("s")}
	m.add(heapInsert(t, p, h, ovIT2, spilled), spilled)
	var spilledRID storage.RID
	for rid, row := range m.rows {
		if row[0] == value.Int(900) {
			spilledRID = rid
		}
	}
	fwd := []value.Value{value.Int(901), value.Text(ovBytes(901, 2000)), value.Text(ovBytes(902, 300))}
	updUpdate(t, p, h, ovIT2, es[3].rid, fwd)
	m.add(es[3].rid, fwd)
	if loc := updLocate(t, p, h, es[3].rid); loc.Page == 0 {
		t.Fatalf("test bug: row %v not forwarded", es[3].rid)
	}
	m.check(t, p, h, "fixture")
	return p, h, m, map[string]storage.RID{"short": es[5].rid, "spilled": spilledRID, "forwarded spilled": es[3].rid}
}

func TestOverflowFailedInsertWritesNothing(t *testing.T) {
	for _, bc := range ovBadRows() {
		t.Run(bc.name, func(t *testing.T) {
			p, h, m, _ := ovFailFixture(t)
			tp, twin, _, _ := ovFailFixture(t)
			if bc.typeErr {
				ovFailOn[*dberr.TypeError](t, true, p, h, storage.RID{}, bc.row)
			} else {
				ovFailOn[*dberr.ExecError](t, true, p, h, storage.RID{}, bc.row)
			}
			m.check(t, p, h, "after failed Insert")
			row := []value.Value{value.Int(7), value.Text(ovBytes(7, 256+ovO)), value.Text(ovBytes(8, 257))}
			m.add(ovSame(t, p, h, tp, twin, ovIT2, row), row)
			m.check(t, p, h, "after next Insert")
		})
	}
	t.Run("new heap", func(t *testing.T) {
		for _, bc := range ovBadRows() {
			p, h := heapNew(t)
			tp, twin := heapNew(t)
			if bc.typeErr {
				ovFailOn[*dberr.TypeError](t, true, p, h, storage.RID{}, bc.row)
			} else {
				ovFailOn[*dberr.ExecError](t, true, p, h, storage.RID{}, bc.row)
			}
			if n := heapPages(t, p, h); n != 0 {
				t.Fatalf("%s: NumPages = %d, want 0", bc.name, n)
			}
			ovSame(t, p, h, tp, twin, ovIT2, []value.Value{value.Int(1), value.Text(ovBytes(1, 300)), value.Null()})
		}
	})
}

func TestOverflowFailedUpdateWritesNothing(t *testing.T) {
	for _, target := range []string{"short", "spilled", "forwarded spilled"} {
		for _, bc := range ovBadRows() {
			t.Run(target+" "+bc.name, func(t *testing.T) {
				p, h, m, targets := ovFailFixture(t)
				tp, twin, _, _ := ovFailFixture(t)
				rid := targets[target]
				if bc.typeErr {
					ovFailOn[*dberr.TypeError](t, false, p, h, rid, bc.row)
				} else {
					ovFailOn[*dberr.ExecError](t, false, p, h, rid, bc.row)
				}
				heapWantRow(t, "Get after failed Update", heapGet(t, p, h, ovIT2, rid), m.rows[rid])
				m.check(t, p, h, "after failed Update")
				row := []value.Value{value.Int(7), value.Text(ovBytes(7, 256+ovO)), value.Null()}
				m.add(ovSame(t, p, h, tp, twin, ovIT2, row), row)
				m.check(t, p, h, "after next Insert")
			})
		}
	}
	t.Run("valid long row on a bad RID", func(t *testing.T) {
		p, h, m, targets := ovFailFixture(t)
		tp, twin, _, _ := ovFailFixture(t)
		long := []value.Value{value.Int(1), value.Text(ovBytes(1, 256+ovO+1)), value.Text(ovBytes(2, 1000))}
		n := heapPages(t, p, h)
		dataSlot := updLocate(t, p, h, targets["forwarded spilled"])
		victim := targets["short"]
		heapDelete(t, p, h, victim)
		heapDelete(t, tp, twin, victim)
		delete(m.rows, victim)
		for _, rid := range []storage.RID{
			victim, // deleted
			{Page: storage.PageID(n), Slot: 0},
			{Page: storage.PageID(n + 5), Slot: 0},
			{Page: 0, Slot: storage.SlotID(updSlotCount(t, p, h, 0))},
			dataSlot,
		} {
			ovUpdateFails[*dberr.ExecError](t, p, h, ovIT2, rid, long)
		}
		m.check(t, p, h, "after failed Updates")
		m.add(ovSame(t, p, h, tp, twin, ovIT2, long), long)
		m.check(t, p, h, "after next Insert")
	})
}

func TestOverflowInlineTooWideUpdateFails(t *testing.T) {
	cols := ovTextCols(16)
	p, h := heapNew(t)
	m := ovNewModel(cols, nil)
	spilled := ovTexts(2, 16, 3)
	spilled[4] = value.Text(ovBytes(4, 2000))
	rows := map[string][]value.Value{
		"short":    ovTexts(1, 16, 3),
		"spilled":  spilled,
		"null":     make([]value.Value, 16),
		"ten long": ovTenLong(3),
	}
	rids := map[string]storage.RID{}
	for _, name := range []string{"short", "spilled", "null", "ten long"} {
		rids[name] = heapInsert(t, p, h, cols, rows[name])
		m.add(rids[name], rows[name])
	}
	for _, name := range []string{"short", "spilled", "null", "ten long"} {
		for _, bad := range [][]value.Value{ovTexts(90, 16, 1000), ovTexts(91, 16, 257)} {
			ovUpdateFails[*dberr.ExecError](t, p, h, cols, rids[name], bad)
			heapWantRow(t, name+": Get after failed Update", heapGet(t, p, h, cols, rids[name]), rows[name])
		}
	}
	m.check(t, p, h, "after failed Updates")
	for _, name := range []string{"short", "null"} {
		row := ovTenLong(10 + len(name))
		updUpdate(t, p, h, cols, rids[name], row)
		m.add(rids[name], row)
		heapWantRow(t, name+": Get after Update to 10 long values", heapGet(t, p, h, cols, rids[name]), row)
	}
	m.check(t, p, h, "after Updates")
}

// --- acceptance: update transitions ----------------------------------------------

func TestOverflowUpdateTransitionsKeepRID(t *testing.T) {
	for _, start := range []int{10, 2000} {
		t.Run(fmt.Sprintf("start %d", start), func(t *testing.T) {
			p, h := heapNew(t)
			m := ovNewModel(heapIT, nil)
			var rids []storage.RID
			for i, l := range []int{300, 5, start, 256 + ovO + 1, 256} {
				row := ovRow(i, ovBytes(i, l))
				rid := heapInsert(t, p, h, heapIT, row)
				rids = append(rids, rid)
				m.add(rid, row)
			}
			rid := rids[2]
			seq := []int{257, 256, 1000, 256 + 2*ovO + 3, 300, 10, ovMiB, 0, 256 + ovO, 256 + ovO, 256 + ovO + 1, 256 + ovO - 1, 255}
			for step, l := range seq {
				row := ovRow(100+step, ovAllBytes(step, l))
				updUpdate(t, p, h, heapIT, rid, row)
				m.add(rid, row)
				heapWantRow(t, fmt.Sprintf("step %d (len %d): Get", step, l), heapGet(t, p, h, heapIT, rid), row)
				if loc := updLocate(t, p, h, rid); loc != rid {
					t.Fatalf("step %d (len %d): Locate(%v) = %v, want the row at home", step, l, rid, loc)
				}
				m.check(t, p, h, fmt.Sprintf("step %d (len %d)", step, l))
			}
		})
	}
}

func TestOverflowForwardedSpilledRows(t *testing.T) {
	// heapTextRow(i, 100) rows are 115 bytes: page 0 holds 34 with 18 bytes
	// free. Any inline image of a spilled [INTEGER, TEXT] row is at least
	// 2+1+8+4+256 = 271 bytes. Each forward leaves a 9-byte stub at home, so
	// page 0 has 18+106 = 124 free bytes after one forward and 230 after two:
	// still not room for a spilled row to come home.
	p, h := heapNew(t)
	es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
	m := ovNewModel(heapIT, es)
	a, b := es[3].rid, es[20].rid
	forwardedTo := func(rid storage.RID, when string) storage.RID {
		t.Helper()
		loc := updLocate(t, p, h, rid)
		if loc.Page == rid.Page {
			t.Fatalf("%s: Locate(%v) = %v, want forwarded off the packed page", when, rid, loc)
		}
		return loc
	}
	dataSlotRejected := func(loc storage.RID, when string) {
		t.Helper()
		updGetFails(t, p, h, heapIT, loc)
		updLocateFails(t, p, h, loc)
		updDeleteFails(t, p, h, loc)
		ovUpdateFails[*dberr.ExecError](t, p, h, heapIT, loc, ovRow(1, ovBytes(1, 400)))
		ovUpdateFails[*dberr.ExecError](t, p, h, heapIT, loc, ovRow(1, "x"))
	}
	update := func(rid storage.RID, row []value.Value, when string) {
		t.Helper()
		updUpdate(t, p, h, heapIT, rid, row)
		m.add(rid, row)
		heapWantRow(t, when+": Get", heapGet(t, p, h, heapIT, rid), row)
	}

	update(a, ovRow(1000, ovBytes(1000, 2000)), "a short->long")
	locA := forwardedTo(a, "a short->long")
	dataSlotRejected(locA, "a forwarded")
	m.check(t, p, h, "a forwarded")

	update(b, ovRow(1001, ovHeaderCopies(t, 1001, 256+ovO+1)), "b short->long")
	locB := forwardedTo(b, "b short->long")
	dataSlotRejected(locB, "b forwarded")
	m.check(t, p, h, "b forwarded")

	update(a, ovRow(1002, ovBytes(1002, ovMiB)), "a long->longer")
	locA = forwardedTo(a, "a long->longer")
	dataSlotRejected(locA, "a long->longer")
	m.check(t, p, h, "a long->longer")

	update(b, ovRow(1003, ovBytes(1003, 300)), "b long->shorter long")
	locB = forwardedTo(b, "b long->shorter long")
	m.check(t, p, h, "b long->shorter long")

	// a shrinks to a 25-byte row, which fits at home: it moves back.
	update(a, ovRow(1004, "0123456789"), "a long->short")
	if loc := updLocate(t, p, h, a); loc != a {
		t.Fatalf("a long->short: Locate(%v) = %v, want back home", a, loc)
	}
	updSlotDeleted(t, p, h, locA, "a's old data slot")
	m.check(t, p, h, "a back home")

	// Deleting forwarded spilled b frees its home slot and its data slot.
	heapDelete(t, p, h, b)
	delete(m.rows, b)
	updGetFails(t, p, h, heapIT, b)
	updSlotDeleted(t, p, h, b, "b's home slot")
	updSlotDeleted(t, p, h, locB, "b's data slot")
	m.check(t, p, h, "b deleted")
}

// --- acceptance: delete ---------------------------------------------------------

func TestOverflowDeleteSpilledRows(t *testing.T) {
	p, h := heapNew(t)
	m := ovNewModel(heapIT, nil)
	var rids []storage.RID
	for i, l := range []int{256 + ovO + 1, 10, ovMiB, 300, 256 + ovO, 256, 2000} {
		row := ovRow(i, ovHeaderCopies(t, i, l))
		rid := heapInsert(t, p, h, heapIT, row)
		rids = append(rids, rid)
		m.add(rid, row)
	}
	for _, i := range []int{0, 3, 2} {
		heapDelete(t, p, h, rids[i])
		delete(m.rows, rids[i])
		updGetFails(t, p, h, heapIT, rids[i])
		updLocateFails(t, p, h, rids[i])
		updDeleteFails(t, p, h, rids[i])
		ovUpdateFails[*dberr.ExecError](t, p, h, heapIT, rids[i], ovRow(1, ovBytes(1, 500)))
		m.check(t, p, h, fmt.Sprintf("after deleting row %d", i))
	}
	for i, l := range []int{257, 256 + 2*ovO, 5} {
		row := ovRow(50+i, ovBytes(50+i, l))
		m.add(heapInsert(t, p, h, heapIT, row), row)
	}
	m.check(t, p, h, "after re-inserting")
}

// --- acceptance: RIDs naming overflow pages ---------------------------------------

func TestOverflowPageRIDsRejected(t *testing.T) {
	p, h := heapNew(t)
	m := ovNewModel(heapIT, nil)
	for i, l := range []int{256 + ovO + 1, 20, 300, ovMiB / 4, 256 + 3*ovO} {
		row := ovRow(i, ovHeaderCopies(t, i, l))
		m.add(heapInsert(t, p, h, heapIT, row), row)
	}
	named := m.check(t, p, h, "after inserts")
	var overflow []storage.PageID
	for id := 0; id < heapPages(t, p, h); id++ {
		if !named[storage.PageID(id)] {
			overflow = append(overflow, storage.PageID(id))
		}
	}
	if len(overflow) == 0 {
		t.Fatalf("no overflow pages found")
	}
	for _, pg := range overflow {
		rid := storage.RID{Page: pg, Slot: 0}
		updGetFails(t, p, h, heapIT, rid)
		updLocateFails(t, p, h, rid)
		updDeleteFails(t, p, h, rid)
		ovUpdateFails[*dberr.ExecError](t, p, h, heapIT, rid, ovRow(1, "x"))
		ovUpdateFails[*dberr.ExecError](t, p, h, heapIT, rid, ovRow(1, ovBytes(1, 256+ovO+1)))
	}
	m.check(t, p, h, "after calls on overflow pages")
}

// --- acceptance: ALTER TABLE ADD COLUMN --------------------------------------------

func TestOverflowSpilledRowAfterAddColumn(t *testing.T) {
	cat := catalog.New()
	if err := cat.CreateTable("t", []catalog.Column{{Name: "a", Type: value.KindInt}, {Name: "b", Type: value.KindText}}); err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	oldKinds := heapKinds(t, cat, "t")
	p, h := heapNew(t)
	var es []heapEntry
	for i, l := range []int{300, ovMiB, 256 + ovO, 5, 256 + ovO + 1} {
		row := ovRow(i, ovBytes(i, l))
		if i == 2 {
			row[0] = value.Null()
		}
		es = append(es, heapEntry{heapInsert(t, p, h, oldKinds, row), row})
	}
	if err := cat.AddColumn("t", catalog.Column{Name: "c", Type: value.KindBool}); err != nil {
		t.Fatalf("AddColumn: %v", err)
	}
	newKinds := heapKinds(t, cat, "t")
	m := ovNewModel(newKinds, nil)
	for _, e := range es {
		padded := append(append([]value.Value{}, e.row...), value.Null())
		heapWantRow(t, fmt.Sprintf("Get(%v) with new kinds", e.rid), heapGet(t, p, h, newKinds, e.rid), padded)
		m.add(e.rid, padded)
	}
	m.check(t, p, h, "after AddColumn")
}

// --- acceptance: random sequence against a model ------------------------------------

func ovRandLen(rng *rand.Rand) int {
	edges := []int{0, 1, 255, 256, 257, 256 + ovO - 1, 256 + ovO, 256 + ovO + 1, 256 + 2*ovO, 256 + 2*ovO + 1, 256 + 3*ovO}
	if rng.Intn(10) < 4 {
		return edges[rng.Intn(len(edges))]
	}
	return rng.Intn(256 + 3*ovO + 1)
}

func ovRandRow(rng *rand.Rand, id int) []value.Value {
	row := []value.Value{value.Int(int64(id)), value.Null(), value.Null()}
	if rng.Intn(10) == 0 {
		row[0] = value.Null()
	}
	for i := 1; i < 3; i++ {
		if rng.Intn(8) != 0 {
			row[i] = value.Text(ovBytes(rng.Int(), ovRandLen(rng)))
		}
	}
	return row
}

func ovRandomRun(t *testing.T, seed int64, ops int) {
	rng := rand.New(rand.NewSource(seed))
	p, h := heapNew(t)
	m := ovNewModel(ovIT2, nil)
	var live []storage.RID
	dead := map[storage.RID]bool{}
	remove := func(i int) {
		live[i] = live[len(live)-1]
		live = live[:len(live)-1]
	}
	for op := 0; op < ops; op++ {
		r := rng.Intn(100)
		switch {
		case r < 42 || len(live) == 0:
			row := ovRandRow(rng, op)
			rid := heapInsert(t, p, h, ovIT2, row)
			if _, ok := m.rows[rid]; ok {
				t.Fatalf("op %d: Insert returned live RID %v", op, rid)
			}
			delete(dead, rid)
			m.add(rid, row)
			live = append(live, rid)
		case r < 72:
			rid := live[rng.Intn(len(live))]
			row := ovRandRow(rng, op)
			updUpdate(t, p, h, ovIT2, rid, row)
			m.add(rid, row)
		case r < 90:
			i := rng.Intn(len(live))
			rid := live[i]
			heapDelete(t, p, h, rid)
			delete(m.rows, rid)
			dead[rid] = true
			remove(i)
		case r < 95:
			rid := live[rng.Intn(len(live))]
			bad := []value.Value{value.Text("x"), value.Text(ovBytes(op, 256+ovO+1)), value.Null()}
			ovUpdateFails[*dberr.TypeError](t, p, h, ovIT2, rid, bad)
			heapWantRow(t, fmt.Sprintf("op %d: Get(%v) after failed Update", op, rid), heapGet(t, p, h, ovIT2, rid), m.rows[rid])
		default:
			bad := []value.Value{value.Int(1), value.Text(ovBytes(op, 2*ovO)), value.Int(2)}
			ovInsertFails[*dberr.TypeError](t, p, h, ovIT2, bad)
			for rid := range dead {
				updGetFails(t, p, h, ovIT2, rid)
				break
			}
		}
		if op%300 == 299 {
			m.check(t, p, h, fmt.Sprintf("seed %d op %d", seed, op))
		}
	}
	m.check(t, p, h, fmt.Sprintf("seed %d end", seed))
	for rid := range dead {
		updGetFails(t, p, h, ovIT2, rid)
	}
}

func TestOverflowRandomInsertUpdateDelete(t *testing.T) {
	for _, seed := range []int64{13, 2026} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			ovRandomRun(t, seed, 2400)
		})
	}
}

// --- acceptance: concurrent readers --------------------------------------------------

func TestOverflowConcurrentReaders(t *testing.T) {
	p, h := heapNew(t)
	es := updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
	m := ovNewModel(heapIT, es)
	for i, idx := range []int{4, 11} {
		row := ovRow(700+i, ovBytes(700+i, 256+ovO+1+i*3000))
		updUpdate(t, p, h, heapIT, es[idx].rid, row)
		m.add(es[idx].rid, row)
	}
	for i, l := range []int{300, 256 + 2*ovO, 100_000, 7} {
		row := ovRow(800+i, ovAllBytes(i, l))
		m.add(heapInsert(t, p, h, heapIT, row), row)
	}
	want := m.entries()
	m.check(t, p, h, "before readers")

	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for it := 0; it < 5; it++ {
				for _, e := range want {
					got, err := h.Get(heapIT, e.rid)
					if err != nil {
						errs <- fmt.Errorf("goroutine %d: Get(%v): %v", g, e.rid, err)
						return
					}
					if !heapRowsEqual(got, e.row) {
						errs <- fmt.Errorf("goroutine %d: Get(%v) = %s, want %s", g, e.rid, heapShow(got), heapShow(e.row))
						return
					}
				}
				c := h.Scan(heapIT)
				i := 0
				for {
					rid, row, ok, err := c.Next()
					if err != nil {
						errs <- fmt.Errorf("goroutine %d: Next: %v", g, err)
						return
					}
					if !ok {
						break
					}
					if i >= len(want) || rid != want[i].rid || !heapRowsEqual(row, want[i].row) {
						errs <- fmt.Errorf("goroutine %d: scan row %d at %v differs", g, i, rid)
						return
					}
					i++
				}
				c.Close()
				if i != len(want) {
					errs <- fmt.Errorf("goroutine %d: scan returned %d rows, want %d", g, i, len(want))
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	heapPinned0(t, p, "concurrent readers")
}
