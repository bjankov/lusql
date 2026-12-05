package storage_test

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"

	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 10: heap file insert, get and scan, with NULL padding after ALTER
// (D-14, D-15, D-16, D-18, D-21, D-46).

// --- helpers ----------------------------------------------------------------

type heapRec struct {
	rid storage.RID
	row []value.Value
}

func heapShow(r []value.Value) string {
	parts := make([]string, len(r))
	for i, v := range r {
		parts[i] = fmt.Sprintf("{K:%d I:%d S:%q B:%t}", v.Kind, v.I, v.S, v.B)
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func heapRowsEqual(a, b []value.Value) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func heapRIDLess(a, b storage.RID) bool {
	if a.Page != b.Page {
		return a.Page < b.Page
	}
	return a.Slot < b.Slot
}

func heapNew(t *testing.T, p *storage.Pool) *storage.Heap {
	t.Helper()
	h, err := storage.NewHeap(p)
	if err != nil {
		t.Fatalf("NewHeap: %v", err)
	}
	if h == nil {
		t.Fatal("NewHeap returned nil heap")
	}
	heapWantPinned(t, p, "after NewHeap")
	return h
}

func heapWantPinned(t *testing.T, p *storage.Pool, ctx string) {
	t.Helper()
	if n := p.Pinned(); n != 0 {
		t.Fatalf("%s: Pinned = %d, want 0", ctx, n)
	}
}

func heapNumPages(t *testing.T, p *storage.Pool, h *storage.Heap) int {
	t.Helper()
	n, err := p.NumPages(h.File())
	if err != nil {
		t.Fatalf("NumPages(File()): %v", err)
	}
	return n
}

func heapInsert(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, row []value.Value) storage.RID {
	t.Helper()
	rid, err := h.Insert(cols, row)
	heapWantPinned(t, p, "after Insert")
	if err != nil {
		t.Fatalf("Insert(%s): %v", heapShow(row), err)
	}
	return rid
}

func heapGet(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, rid storage.RID) []value.Value {
	t.Helper()
	row, err := h.Get(cols, rid)
	heapWantPinned(t, p, "after Get")
	if err != nil {
		t.Fatalf("Get(%+v): %v", rid, err)
	}
	return row
}

func heapWantRow(t *testing.T, ctx string, got, want []value.Value) {
	t.Helper()
	if !heapRowsEqual(got, want) {
		t.Fatalf("%s: got %s, want %s", ctx, heapShow(got), heapShow(want))
	}
}

func heapWantErr[E error](t *testing.T, ctx string, err error) {
	t.Helper()
	if err == nil {
		var zero E
		t.Fatalf("%s: got nil error, want %T", ctx, zero)
	}
	var target E
	if !errors.As(err, &target) {
		t.Fatalf("%s: got %T (%v), want %T", ctx, err, err, target)
	}
}

// heapScanAll drains a scan, checking Pinned after every Next and Close, and
// that Next keeps returning ok == false with a nil error at the end.
func heapScanAll(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind) []heapRec {
	t.Helper()
	c := h.Scan(cols)
	if c == nil {
		t.Fatal("Scan returned nil cursor")
	}
	heapWantPinned(t, p, "after Scan")
	var out []heapRec
	for i := 0; ; i++ {
		rid, row, ok, err := c.Next()
		heapWantPinned(t, p, fmt.Sprintf("after Next #%d", i))
		if err != nil {
			t.Fatalf("Next #%d: %v", i, err)
		}
		if !ok {
			break
		}
		out = append(out, heapRec{rid, row})
		if i > 100000 {
			t.Fatal("scan does not end")
		}
	}
	for j := 0; j < 3; j++ {
		_, _, ok, err := c.Next()
		heapWantPinned(t, p, "after Next past end")
		if err != nil || ok {
			t.Fatalf("Next past end #%d: ok=%v err=%v, want false, nil", j, ok, err)
		}
	}
	c.Close()
	heapWantPinned(t, p, "after Close")
	return out
}

func heapWantScan(t *testing.T, ctx string, got, want []heapRec) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: scan returned %d rows, want %d", ctx, len(got), len(want))
	}
	for i := range want {
		if got[i].rid != want[i].rid {
			t.Fatalf("%s: scan row %d has RID %+v, want %+v", ctx, i, got[i].rid, want[i].rid)
		}
		if !heapRowsEqual(got[i].row, want[i].row) {
			t.Fatalf("%s: scan row %d (RID %+v) = %s, want %s", ctx, i, got[i].rid, heapShow(got[i].row), heapShow(want[i].row))
		}
	}
}

var heapIT = []value.Kind{value.KindInt, value.KindText}

// heapTextRow returns [i, <n bytes derived from i>].
func heapTextRow(i, n int) []value.Value {
	b := make([]byte, n)
	for j := range b {
		b[j] = byte('a' + (i+j)%26)
	}
	return []value.Value{value.Int(int64(i)), value.Text(string(b))}
}

// heapFill inserts n rows of heapTextRow(i, size) and returns the records.
func heapFill(t *testing.T, p *storage.Pool, h *storage.Heap, start, n, size int) []heapRec {
	t.Helper()
	var out []heapRec
	for i := start; i < start+n; i++ {
		row := heapTextRow(i, size)
		out = append(out, heapRec{heapInsert(t, p, h, heapIT, row), row})
	}
	return out
}

// heapRowsPerFirstPage returns how many rows of heapTextRow(_, size) a new
// heap puts on page 0 before moving to page 1, measured on a scratch heap.
func heapRowsPerFirstPage(t *testing.T, size int) int {
	t.Helper()
	p := storage.NewMemPool()
	h := heapNew(t, p)
	for i := 0; i < 10000; i++ {
		rid := heapInsert(t, p, h, heapIT, heapTextRow(i, size))
		if rid.Page != 0 {
			if rid.Page != 1 || rid.Slot != 0 {
				t.Fatalf("row %d after a full page 0 got RID %+v, want {1 0}", i, rid)
			}
			return i
		}
	}
	t.Fatal("page 0 never filled")
	return 0
}

// --- AC1: first RID and strictly increasing RIDs ------------------------------

func TestHeapFirstInsertIsPage0Slot0(t *testing.T) {
	p := storage.NewMemPool()
	h := heapNew(t, p)
	if n := heapNumPages(t, p, h); n != 0 {
		t.Fatalf("new heap NumPages = %d, want 0", n)
	}
	rid := heapInsert(t, p, h, heapIT, heapTextRow(1, 5))
	if rid != (storage.RID{Page: 0, Slot: 0}) {
		t.Fatalf("first RID = %+v, want {0 0}", rid)
	}
	if n := heapNumPages(t, p, h); n != 1 {
		t.Fatalf("NumPages after one insert = %d, want 1", n)
	}
}

func TestHeapRIDsStrictlyIncrease(t *testing.T) {
	p := storage.NewMemPool()
	h := heapNew(t, p)
	recs := heapFill(t, p, h, 0, 300, 60)
	for i := 1; i < len(recs); i++ {
		if !heapRIDLess(recs[i-1].rid, recs[i].rid) {
			t.Fatalf("RID %d = %+v is not after RID %d = %+v", i, recs[i].rid, i-1, recs[i-1].rid)
		}
	}
	if recs[len(recs)-1].rid.Page == 0 {
		t.Fatal("300 rows of 60 bytes fit one page; test does not cross pages")
	}
}

// --- AC2: round trip ------------------------------------------------------------

func TestHeapGetReturnsInsertedValues(t *testing.T) {
	cols := []value.Kind{value.KindInt, value.KindText, value.KindBool, value.KindInt, value.KindText}
	rows := [][]value.Value{
		{value.Int(math.MaxInt64), value.Text(""), value.Bool(true), value.Int(math.MinInt64), value.Text("x")},
		{value.Null(), value.Null(), value.Null(), value.Null(), value.Null()},
		{value.Int(0), value.Text("héllo\x00wörld"), value.Bool(false), value.Null(), value.Text("")},
		{value.Int(-1), value.Null(), value.Bool(true), value.Int(1), value.Null()},
		{value.Null(), value.Text(""), value.Null(), value.Int(math.MaxInt64), value.Text(strings.Repeat("z", 300))},
	}
	p := storage.NewMemPool()
	h := heapNew(t, p)
	var rids []storage.RID
	for _, r := range rows {
		rids = append(rids, heapInsert(t, p, h, cols, r))
	}
	for i, r := range rows {
		heapWantRow(t, fmt.Sprintf("Get row %d", i), heapGet(t, p, h, cols, rids[i]), r)
	}
	// Reading again gives the same answer.
	for i, r := range rows {
		heapWantRow(t, fmt.Sprintf("second Get row %d", i), heapGet(t, p, h, cols, rids[i]), r)
	}
}

func TestHeapSingleColumnEachKind(t *testing.T) {
	cases := []struct {
		k value.Kind
		v []value.Value
	}{
		{value.KindInt, []value.Value{value.Int(math.MinInt64), value.Int(math.MaxInt64), value.Int(0), value.Null()}},
		{value.KindText, []value.Value{value.Text(""), value.Text("a"), value.Null()}},
		{value.KindBool, []value.Value{value.Bool(true), value.Bool(false), value.Null()}},
	}
	for _, c := range cases {
		p := storage.NewMemPool()
		h := heapNew(t, p)
		cols := []value.Kind{c.k}
		var rids []storage.RID
		for _, v := range c.v {
			rids = append(rids, heapInsert(t, p, h, cols, []value.Value{v}))
		}
		for i, v := range c.v {
			heapWantRow(t, fmt.Sprintf("kind %d value %d", c.k, i), heapGet(t, p, h, cols, rids[i]), []value.Value{v})
		}
	}
}

// --- AC3: 1000 rows over many pages ---------------------------------------------

func TestHeapThousandRowsManyPages(t *testing.T) {
	p := storage.NewMemPool()
	h := heapNew(t, p)
	recs := heapFill(t, p, h, 0, 1000, 100)

	seen := map[storage.RID]bool{}
	pages := map[storage.PageID]bool{}
	maxPage := storage.PageID(0)
	for _, r := range recs {
		if seen[r.rid] {
			t.Fatalf("RID %+v returned twice", r.rid)
		}
		seen[r.rid] = true
		pages[r.rid.Page] = true
		if r.rid.Page > maxPage {
			maxPage = r.rid.Page
		}
	}
	n := heapNumPages(t, p, h)
	if n <= 1 {
		t.Fatalf("NumPages = %d, want > 1", n)
	}
	if n != len(pages) {
		t.Fatalf("NumPages = %d, but RIDs name %d distinct pages (empty pages?)", n, len(pages))
	}
	if int(maxPage) != n-1 {
		t.Fatalf("highest RID page = %d, want NumPages-1 = %d", maxPage, n-1)
	}
	for i, r := range recs {
		heapWantRow(t, fmt.Sprintf("Get row %d at %+v", i, r.rid), heapGet(t, p, h, heapIT, r.rid), r.row)
	}
}

// --- AC4: scan ---------------------------------------------------------------

func TestHeapScanEmpty(t *testing.T) {
	p := storage.NewMemPool()
	h := heapNew(t, p)
	got := heapScanAll(t, p, h, heapIT)
	if len(got) != 0 {
		t.Fatalf("scan of empty heap returned %d rows", len(got))
	}
}

func TestHeapScanSingleRow(t *testing.T) {
	p := storage.NewMemPool()
	h := heapNew(t, p)
	recs := heapFill(t, p, h, 7, 1, 10)
	heapWantScan(t, "one row", heapScanAll(t, p, h, heapIT), recs)
}

func TestHeapScanReturnsAllRowsInRIDOrder(t *testing.T) {
	p := storage.NewMemPool()
	h := heapNew(t, p)
	recs := heapFill(t, p, h, 0, 1000, 100)
	got := heapScanAll(t, p, h, heapIT)
	heapWantScan(t, "1000 rows", got, recs)
	for i := 1; i < len(got); i++ {
		if !heapRIDLess(got[i-1].rid, got[i].rid) {
			t.Fatalf("scan RID %d = %+v not after %+v", i, got[i].rid, got[i-1].rid)
		}
	}
	// A second scan sees the same rows.
	heapWantScan(t, "second scan", heapScanAll(t, p, h, heapIT), recs)
}

// The last page holding exactly one row, and a full last page, are both
// scanned completely.
func TestHeapScanLastPageEdges(t *testing.T) {
	k := heapRowsPerFirstPage(t, 100)
	for _, n := range []int{k - 1, k, k + 1, 2 * k, 2*k + 1} {
		p := storage.NewMemPool()
		h := heapNew(t, p)
		recs := heapFill(t, p, h, 0, n, 100)
		heapWantScan(t, fmt.Sprintf("%d rows (page holds %d)", n, k), heapScanAll(t, p, h, heapIT), recs)
		for _, r := range recs {
			heapWantRow(t, fmt.Sprintf("n=%d Get %+v", n, r.rid), heapGet(t, p, h, heapIT, r.rid), r.row)
		}
	}
}

func TestHeapCloseMidScanReleasesPins(t *testing.T) {
	p := storage.NewMemPool()
	h := heapNew(t, p)
	recs := heapFill(t, p, h, 0, 200, 100)

	c := h.Scan(heapIT)
	heapWantPinned(t, p, "after Scan")
	c.Close()
	heapWantPinned(t, p, "after Close without Next")

	c = h.Scan(heapIT)
	for i := 0; i < 50; i++ {
		rid, row, ok, err := c.Next()
		heapWantPinned(t, p, "after Next")
		if err != nil || !ok {
			t.Fatalf("Next #%d: ok=%v err=%v", i, ok, err)
		}
		if rid != recs[i].rid {
			t.Fatalf("Next #%d RID = %+v, want %+v", i, rid, recs[i].rid)
		}
		heapWantRow(t, fmt.Sprintf("Next #%d", i), row, recs[i].row)
	}
	c.Close()
	heapWantPinned(t, p, "after Close mid-scan")
}

// --- AC5: errors leave the heap unchanged ---------------------------------------

func heapBadInserts() []struct {
	name string
	row  []value.Value
	te   bool
} {
	return []struct {
		name string
		row  []value.Value
		te   bool
	}{
		{"text in INTEGER", []value.Value{value.Text("1"), value.Text("x")}, true},
		{"int in TEXT", []value.Value{value.Int(1), value.Int(2)}, true},
		{"bool in INTEGER", []value.Value{value.Bool(true), value.Null()}, true},
		{"bool in TEXT", []value.Value{value.Null(), value.Bool(false)}, true},
		{"too few values", []value.Value{value.Int(1)}, false},
		{"no values", []value.Value{}, false},
		{"too many values", []value.Value{value.Int(1), value.Text("x"), value.Bool(true)}, false},
	}
}

func heapCheckBadInsert(t *testing.T, p *storage.Pool, h *storage.Heap, ctx string, row []value.Value, te bool) {
	t.Helper()
	_, err := h.Insert(heapIT, row)
	heapWantPinned(t, p, ctx+": after failed Insert")
	if te {
		heapWantErr[*dberr.TypeError](t, ctx, err)
	} else {
		heapWantErr[*dberr.ExecError](t, ctx, err)
	}
}

func TestHeapBadInsertOnNewHeap(t *testing.T) {
	for _, bc := range heapBadInserts() {
		t.Run(bc.name, func(t *testing.T) {
			p := storage.NewMemPool()
			h := heapNew(t, p)
			heapCheckBadInsert(t, p, h, bc.name, bc.row, bc.te)
			if n := heapNumPages(t, p, h); n != 0 {
				t.Fatalf("NumPages after failed insert = %d, want 0", n)
			}
			if got := heapScanAll(t, p, h, heapIT); len(got) != 0 {
				t.Fatalf("scan after failed insert returned %d rows", len(got))
			}
			rid := heapInsert(t, p, h, heapIT, heapTextRow(1, 10))
			if rid != (storage.RID{Page: 0, Slot: 0}) {
				t.Fatalf("first valid RID after failed insert = %+v, want {0 0}", rid)
			}
		})
	}
}

func TestHeapBadInsertOnPartlyFilledPage(t *testing.T) {
	for _, bc := range heapBadInserts() {
		t.Run(bc.name, func(t *testing.T) {
			p := storage.NewMemPool()
			h := heapNew(t, p)
			recs := heapFill(t, p, h, 0, 3, 100)
			heapCheckBadInsert(t, p, h, bc.name, bc.row, bc.te)
			if n := heapNumPages(t, p, h); n != 1 {
				t.Fatalf("NumPages after failed insert = %d, want 1", n)
			}
			heapWantScan(t, "after failed insert", heapScanAll(t, p, h, heapIT), recs)
			rid := heapInsert(t, p, h, heapIT, heapTextRow(3, 100))
			if rid != (storage.RID{Page: 0, Slot: 3}) {
				t.Fatalf("next valid RID = %+v, want {0 3}", rid)
			}
		})
	}
}

// The last page is full for the row size, so a successful insert would need
// a new page; a failed one must not leave one behind.
func TestHeapBadInsertWhenLastPageFull(t *testing.T) {
	k := heapRowsPerFirstPage(t, 100)
	for _, bc := range heapBadInserts() {
		t.Run(bc.name, func(t *testing.T) {
			p := storage.NewMemPool()
			h := heapNew(t, p)
			recs := heapFill(t, p, h, 0, k, 100)
			if n := heapNumPages(t, p, h); n != 1 {
				t.Fatalf("NumPages with a full page 0 = %d, want 1", n)
			}
			// Bad rows padded to the same encoded shape where possible.
			row := bc.row
			if bc.te && row[1].Kind == value.KindText {
				row = []value.Value{row[0], value.Text(strings.Repeat("q", 100))}
			}
			heapCheckBadInsert(t, p, h, bc.name, row, bc.te)
			if n := heapNumPages(t, p, h); n != 1 {
				t.Fatalf("NumPages after failed insert = %d, want 1", n)
			}
			heapWantScan(t, "after failed insert", heapScanAll(t, p, h, heapIT), recs)
			rid := heapInsert(t, p, h, heapIT, heapTextRow(k, 100))
			if rid != (storage.RID{Page: 1, Slot: 0}) {
				t.Fatalf("next valid RID = %+v, want {1 0}", rid)
			}
		})
	}
}

// --- AC6: rows too wide for any page ------------------------------------------

func heapWideRow(n int) ([]value.Kind, []value.Value) {
	cols := make([]value.Kind, n)
	row := make([]value.Value, n)
	for i := range cols {
		cols[i] = value.KindInt
		row[i] = value.Int(int64(i) - 300)
	}
	return cols, row
}

func TestHeapTooWideRowOnNewHeap(t *testing.T) {
	p := storage.NewMemPool()
	h := heapNew(t, p)
	cols, row := heapWideRow(600)
	_, err := h.Insert(cols, row)
	heapWantPinned(t, p, "after too-wide Insert")
	heapWantErr[*dberr.ExecError](t, "600 INTEGER columns", err)
	if n := heapNumPages(t, p, h); n != 0 {
		t.Fatalf("NumPages after too-wide insert = %d, want 0", n)
	}
	if got := heapScanAll(t, p, h, cols); len(got) != 0 {
		t.Fatalf("scan after too-wide insert returned %d rows", len(got))
	}
	// A wide row that does fit still works, and gets the first RID.
	cols2, row2 := heapWideRow(400)
	rid := heapInsert(t, p, h, cols2, row2)
	if rid != (storage.RID{Page: 0, Slot: 0}) {
		t.Fatalf("RID after failed too-wide insert = %+v, want {0 0}", rid)
	}
	heapWantRow(t, "400-column row", heapGet(t, p, h, cols2, rid), row2)
}

// Partial mutation: a failed too-wide insert must not leave an empty page
// behind on a heap that already has rows.
func TestHeapTooWideRowOnNonEmptyHeap(t *testing.T) {
	p := storage.NewMemPool()
	h := heapNew(t, p)
	cols, _ := heapWideRow(600)
	small := make([]value.Value, 600)
	for i := range small {
		small[i] = value.Null()
	}
	small[0] = value.Int(5)
	r0 := heapInsert(t, p, h, cols, small)
	_, wide := heapWideRow(600)
	_, err := h.Insert(cols, wide)
	heapWantPinned(t, p, "after too-wide Insert")
	heapWantErr[*dberr.ExecError](t, "600 INTEGER columns", err)
	if n := heapNumPages(t, p, h); n != 1 {
		t.Fatalf("NumPages after too-wide insert = %d, want 1", n)
	}
	heapWantScan(t, "after too-wide insert", heapScanAll(t, p, h, cols), []heapRec{{r0, small}})
	r1 := heapInsert(t, p, h, cols, small)
	if r1 != (storage.RID{Page: 0, Slot: 1}) {
		t.Fatalf("next RID = %+v, want {0 1}", r1)
	}
}

// --- AC7: Get out of range --------------------------------------------------

func TestHeapGetOutOfRangeOnEmptyHeap(t *testing.T) {
	p := storage.NewMemPool()
	h := heapNew(t, p)
	for _, rid := range []storage.RID{{Page: 0, Slot: 0}, {Page: 1, Slot: 0}, {Page: math.MaxUint32, Slot: 0}} {
		_, err := h.Get(heapIT, rid)
		heapWantPinned(t, p, "after failed Get")
		heapWantErr[*dberr.ExecError](t, fmt.Sprintf("Get(%+v) on empty heap", rid), err)
	}
}

func TestHeapGetOutOfRange(t *testing.T) {
	p := storage.NewMemPool()
	h := heapNew(t, p)
	recs := heapFill(t, p, h, 0, 100, 100)
	n := heapNumPages(t, p, h)
	if n < 2 {
		t.Fatalf("NumPages = %d, want >= 2", n)
	}
	slots := map[storage.PageID]int{}
	for _, r := range recs {
		slots[r.rid.Page]++
	}
	last := storage.PageID(n - 1)

	bad := []storage.RID{
		{Page: storage.PageID(n), Slot: 0},
		{Page: storage.PageID(n + 1), Slot: 0},
		{Page: math.MaxUint32, Slot: 0},
		{Page: 0, Slot: storage.SlotID(slots[0])},
		{Page: 0, Slot: storage.SlotID(slots[0] + 1)},
		{Page: 0, Slot: math.MaxUint16},
		{Page: last, Slot: storage.SlotID(slots[last])},
		{Page: last, Slot: math.MaxUint16},
	}
	for _, rid := range bad {
		_, err := h.Get(heapIT, rid)
		heapWantPinned(t, p, "after failed Get")
		heapWantErr[*dberr.ExecError](t, fmt.Sprintf("Get(%+v)", rid), err)
	}

	// The last valid slot on each page, and the last page, still work.
	byRID := map[storage.RID][]value.Value{}
	for _, r := range recs {
		byRID[r.rid] = r.row
	}
	for _, rid := range []storage.RID{
		{Page: 0, Slot: storage.SlotID(slots[0] - 1)},
		{Page: last, Slot: 0},
		{Page: last, Slot: storage.SlotID(slots[last] - 1)},
	} {
		want, ok := byRID[rid]
		if !ok {
			t.Fatalf("RID %+v was never returned by Insert", rid)
		}
		heapWantRow(t, fmt.Sprintf("Get(%+v)", rid), heapGet(t, p, h, heapIT, rid), want)
	}
	// Failed Gets changed nothing.
	heapWantScan(t, "after failed Gets", heapScanAll(t, p, h, heapIT), recs)
}

// --- AC8-10: ALTER TABLE ADD COLUMN pads on read (D-18) ------------------------

func heapKinds(t *testing.T, c *catalog.Catalog, table string) []value.Kind {
	t.Helper()
	tb, err := c.Table(table)
	if err != nil {
		t.Fatalf("Table(%q): %v", table, err)
	}
	ks := make([]value.Kind, len(tb.Columns))
	for i, col := range tb.Columns {
		ks[i] = col.Type
	}
	return ks
}

type heapAlterFixture struct {
	p      *storage.Pool
	h      *storage.Heap
	before []value.Kind
	after  []value.Kind
	old    []heapRec // inserted with before
}

func heapAlterSetup(t *testing.T, nOld int) heapAlterFixture {
	t.Helper()
	c := catalog.New()
	if err := c.CreateTable("t", []catalog.Column{{Name: "a", Type: value.KindInt}, {Name: "b", Type: value.KindText}}); err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	before := heapKinds(t, c, "t")
	if len(before) != 2 || before[0] != value.KindInt || before[1] != value.KindText {
		t.Fatalf("kinds before ALTER = %v", before)
	}
	p := storage.NewMemPool()
	h := heapNew(t, p)
	var old []heapRec
	for i := 0; i < nOld; i++ {
		var row []value.Value
		switch i % 3 {
		case 0:
			row = []value.Value{value.Int(int64(i)), value.Text(strings.Repeat("o", 100))}
		case 1:
			row = []value.Value{value.Null(), value.Text("")}
		default:
			row = []value.Value{value.Int(-int64(i)), value.Null()}
		}
		old = append(old, heapRec{heapInsert(t, p, h, before, row), row})
	}
	if err := c.AddColumn("t", catalog.Column{Name: "c", Type: value.KindBool}); err != nil {
		t.Fatalf("AddColumn: %v", err)
	}
	after := heapKinds(t, c, "t")
	if len(after) != 3 || after[2] != value.KindBool {
		t.Fatalf("kinds after ALTER = %v", after)
	}
	return heapAlterFixture{p, h, before, after, old}
}

func heapPadded(r []value.Value, n int) []value.Value {
	out := append([]value.Value(nil), r...)
	for len(out) < n {
		out = append(out, value.Null())
	}
	return out
}

func TestHeapOldRowsPaddedAfterAlter(t *testing.T) {
	f := heapAlterSetup(t, 100)
	var want []heapRec
	for _, r := range f.old {
		padded := heapPadded(r.row, 3)
		heapWantRow(t, fmt.Sprintf("Get(%+v) new schema", r.rid), heapGet(t, f.p, f.h, f.after, r.rid), padded)
		want = append(want, heapRec{r.rid, padded})
	}
	heapWantScan(t, "scan new schema", heapScanAll(t, f.p, f.h, f.after), want)
}

func TestHeapTwoAltersPadTwoColumns(t *testing.T) {
	f := heapAlterSetup(t, 5)
	four := append(append([]value.Kind(nil), f.after...), value.KindInt)
	var want []heapRec
	for _, r := range f.old {
		padded := heapPadded(r.row, 4)
		heapWantRow(t, fmt.Sprintf("Get(%+v) 4 columns", r.rid), heapGet(t, f.p, f.h, four, r.rid), padded)
		want = append(want, heapRec{r.rid, padded})
	}
	heapWantScan(t, "scan 4 columns", heapScanAll(t, f.p, f.h, four), want)
}

func heapAlterMixed(t *testing.T, f heapAlterFixture) []heapRec {
	t.Helper()
	newRows := [][]value.Value{
		{value.Int(1000), value.Text("new"), value.Bool(true)},
		{value.Int(1001), value.Text(""), value.Bool(false)},
		{value.Null(), value.Null(), value.Null()},
		{value.Int(math.MinInt64), value.Text(strings.Repeat("n", 100)), value.Null()},
		{value.Null(), value.Text("x"), value.Bool(true)},
	}
	var recs []heapRec
	for _, r := range newRows {
		recs = append(recs, heapRec{heapInsert(t, f.p, f.h, f.after, r), r})
	}
	return recs
}

func TestHeapRowsAfterAlterReadComplete(t *testing.T) {
	f := heapAlterSetup(t, 100)
	newRecs := heapAlterMixed(t, f)
	lastOld := f.old[len(f.old)-1].rid
	for i, r := range newRecs {
		if !heapRIDLess(lastOld, r.rid) {
			t.Fatalf("post-ALTER RID %+v not after last old RID %+v", r.rid, lastOld)
		}
		heapWantRow(t, fmt.Sprintf("Get new row %d", i), heapGet(t, f.p, f.h, f.after, r.rid), r.row)
	}
	var want []heapRec
	for _, r := range f.old {
		want = append(want, heapRec{r.rid, heapPadded(r.row, 3)})
	}
	want = append(want, newRecs...)
	heapWantScan(t, "mixed scan", heapScanAll(t, f.p, f.h, f.after), want)
	// Old rows still answer at their original RIDs.
	for _, r := range f.old {
		heapWantRow(t, fmt.Sprintf("Get old %+v", r.rid), heapGet(t, f.p, f.h, f.after, r.rid), heapPadded(r.row, 3))
	}
}

// A small heap where old and new rows share page 0.
func TestHeapMixedRowsOnOnePage(t *testing.T) {
	f := heapAlterSetup(t, 2)
	newRecs := heapAlterMixed(t, f)
	for _, r := range append(append([]heapRec(nil), f.old...), newRecs...) {
		if r.rid.Page != 0 {
			t.Fatalf("expected all rows on page 0, got %+v", r.rid)
		}
	}
	want := []heapRec{{f.old[0].rid, heapPadded(f.old[0].row, 3)}, {f.old[1].rid, heapPadded(f.old[1].row, 3)}}
	want = append(want, newRecs...)
	heapWantScan(t, "mixed one-page scan", heapScanAll(t, f.p, f.h, f.after), want)
}

func TestHeapOldRowsReadableWithOldKinds(t *testing.T) {
	f := heapAlterSetup(t, 100)
	heapAlterMixed(t, f)
	for _, r := range f.old {
		heapWantRow(t, fmt.Sprintf("Get(%+v) old schema", r.rid), heapGet(t, f.p, f.h, f.before, r.rid), r.row)
	}
}

func TestHeapNewRowWithOldKindsFails(t *testing.T) {
	f := heapAlterSetup(t, 100)
	newRecs := heapAlterMixed(t, f)
	for _, r := range newRecs {
		got, err := f.h.Get(f.before, r.rid)
		heapWantPinned(t, f.p, "after failed Get")
		if err == nil {
			t.Fatalf("Get(%+v) with 2 kinds on a 3-column row returned %s, want *dberr.ExecError", r.rid, heapShow(got))
		}
		heapWantErr[*dberr.ExecError](t, fmt.Sprintf("Get(%+v) old schema", r.rid), err)
	}
}

func TestHeapScanWithOldKindsFailsOnNewRow(t *testing.T) {
	f := heapAlterSetup(t, 100)
	heapAlterMixed(t, f)

	c := f.h.Scan(f.before)
	heapWantPinned(t, f.p, "after Scan")
	var err error
	n := 0
	for {
		var rid storage.RID
		var row []value.Value
		var ok bool
		rid, row, ok, err = c.Next()
		heapWantPinned(t, f.p, "after Next")
		if err != nil {
			break
		}
		if !ok {
			t.Fatalf("scan with 2 kinds ended after %d rows without an error", n)
		}
		if n >= len(f.old) {
			t.Fatalf("scan with 2 kinds returned a post-ALTER row %s at %+v", heapShow(row), rid)
		}
		if rid != f.old[n].rid {
			t.Fatalf("scan row %d RID = %+v, want %+v", n, rid, f.old[n].rid)
		}
		heapWantRow(t, fmt.Sprintf("scan row %d", n), row, f.old[n].row)
		n++
	}
	heapWantErr[*dberr.ExecError](t, "Next over a 3-column row with 2 kinds", err)
	c.Close()
	heapWantPinned(t, f.p, "after Close")
}

// --- AC11: inserts dirty the page ---------------------------------------------

func TestHeapInsertDirtiesPageAfterFlush(t *testing.T) {
	p := storage.NewMemPool()
	h := heapNew(t, p)
	heapFill(t, p, h, 0, 3, 20)
	if err := p.FlushFile(h.File()); err != nil {
		t.Fatalf("FlushFile: %v", err)
	}
	if d, err := p.IsDirty(h.File(), 0); err != nil || d {
		t.Fatalf("IsDirty after flush = %v, %v; want false, nil", d, err)
	}
	rid := heapInsert(t, p, h, heapIT, heapTextRow(3, 20))
	if rid.Page != 0 {
		t.Fatalf("4th small row went to page %d, want 0", rid.Page)
	}
	d, err := p.IsDirty(h.File(), rid.Page)
	if err != nil {
		t.Fatalf("IsDirty: %v", err)
	}
	if !d {
		t.Fatalf("page %d not dirty after insert", rid.Page)
	}
}

func TestHeapInsertDirtiesLaterPageAfterFlush(t *testing.T) {
	p := storage.NewMemPool()
	h := heapNew(t, p)
	recs := heapFill(t, p, h, 0, 100, 100)
	last := recs[len(recs)-1].rid
	if last.Page == 0 {
		t.Fatal("rows did not reach a second page")
	}
	if err := p.FlushFile(h.File()); err != nil {
		t.Fatalf("FlushFile: %v", err)
	}
	rid := heapInsert(t, p, h, heapIT, heapTextRow(100, 1))
	d, err := p.IsDirty(h.File(), rid.Page)
	if err != nil {
		t.Fatalf("IsDirty: %v", err)
	}
	if !d {
		t.Fatalf("page %d not dirty after insert", rid.Page)
	}
}

// --- AC13: two heaps on one pool ---------------------------------------------

func TestHeapTwoHeapsShareAPool(t *testing.T) {
	p := storage.NewMemPool()
	a := heapNew(t, p)
	b := heapNew(t, p)
	if a.File() == b.File() {
		t.Fatalf("both heaps use file %d", a.File())
	}
	if n := heapNumPages(t, p, b); n != 0 {
		t.Fatalf("new heap b NumPages = %d, want 0", n)
	}

	ra := heapFill(t, p, a, 0, 1, 50)
	if ra[0].rid != (storage.RID{}) {
		t.Fatalf("heap a first RID = %+v, want {0 0}", ra[0].rid)
	}
	if got := heapScanAll(t, p, b, heapIT); len(got) != 0 {
		t.Fatalf("heap b sees %d rows after insert into a", len(got))
	}
	rb := heapFill(t, p, b, 500, 1, 70)
	if rb[0].rid != (storage.RID{}) {
		t.Fatalf("heap b first RID = %+v, want {0 0}", rb[0].rid)
	}

	// Interleave many inserts.
	for i := 1; i < 120; i++ {
		ra = append(ra, heapFill(t, p, a, i, 1, 50)...)
		if i%3 == 0 {
			rb = append(rb, heapFill(t, p, b, 500+i, 1, 70)...)
		}
	}
	heapWantScan(t, "heap a", heapScanAll(t, p, a, heapIT), ra)
	heapWantScan(t, "heap b", heapScanAll(t, p, b, heapIT), rb)
	for _, r := range rb {
		heapWantRow(t, fmt.Sprintf("b Get %+v", r.rid), heapGet(t, p, b, heapIT, r.rid), r.row)
	}
	for _, r := range ra {
		heapWantRow(t, fmt.Sprintf("a Get %+v", r.rid), heapGet(t, p, a, heapIT, r.rid), r.row)
	}
}

// --- AC14: concurrent readers ---------------------------------------------------

func TestHeapConcurrentReaders(t *testing.T) {
	p := storage.NewMemPool()
	h := heapNew(t, p)
	recs := heapFill(t, p, h, 0, 300, 100)

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for iter := 0; iter < 3; iter++ {
				for i := g; i < len(recs); i += 3 {
					row, err := h.Get(heapIT, recs[i].rid)
					if err != nil {
						t.Errorf("goroutine %d Get(%+v): %v", g, recs[i].rid, err)
						return
					}
					if !heapRowsEqual(row, recs[i].row) {
						t.Errorf("goroutine %d Get(%+v) = %s, want %s", g, recs[i].rid, heapShow(row), heapShow(recs[i].row))
						return
					}
				}
				c := h.Scan(heapIT)
				n := 0
				for {
					rid, row, ok, err := c.Next()
					if err != nil {
						t.Errorf("goroutine %d Next: %v", g, err)
						c.Close()
						return
					}
					if !ok {
						break
					}
					if n >= len(recs) || rid != recs[n].rid || !heapRowsEqual(row, recs[n].row) {
						t.Errorf("goroutine %d scan row %d = %+v %s, unexpected", g, n, rid, heapShow(row))
						c.Close()
						return
					}
					n++
				}
				c.Close()
				if n != len(recs) {
					t.Errorf("goroutine %d scan returned %d rows, want %d", g, n, len(recs))
					return
				}
			}
		}(g)
	}
	wg.Wait()
	heapWantPinned(t, p, "after concurrent readers")
}
