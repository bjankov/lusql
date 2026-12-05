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

var heapIT = []value.Kind{value.KindInt, value.KindText}

// heapNew returns a fresh heap on its own pool.
func heapNew(t *testing.T) (*storage.Pool, *storage.Heap) {
	t.Helper()
	p := storage.NewMemPool()
	return p, heapOn(t, p)
}

func heapOn(t *testing.T, p *storage.Pool) *storage.Heap {
	t.Helper()
	h, err := storage.NewHeap(p)
	if err != nil {
		t.Fatalf("NewHeap: %v", err)
	}
	if h == nil {
		t.Fatalf("NewHeap: nil heap")
	}
	heapPinned0(t, p, "NewHeap")
	return h
}

func heapPinned0(t *testing.T, p *storage.Pool, after string) {
	t.Helper()
	if n := p.Pinned(); n != 0 {
		t.Fatalf("after %s: Pinned = %d, want 0", after, n)
	}
}

func heapPages(t *testing.T, p *storage.Pool, h *storage.Heap) int {
	t.Helper()
	n, err := p.NumPages(h.File())
	if err != nil {
		t.Fatalf("NumPages(%d): %v", h.File(), err)
	}
	return n
}

func heapInsert(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, row []value.Value) storage.RID {
	t.Helper()
	rid, err := h.Insert(cols, row)
	if err != nil {
		t.Fatalf("Insert(%v): %v", heapShow(row), err)
	}
	heapPinned0(t, p, "Insert")
	return rid
}

func heapGet(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, rid storage.RID) []value.Value {
	t.Helper()
	got, err := h.Get(cols, rid)
	if err != nil {
		t.Fatalf("Get(%v): %v", rid, err)
	}
	heapPinned0(t, p, "Get")
	return got
}

type heapEntry struct {
	rid storage.RID
	row []value.Value
}

// heapScanAll drains a scan, checking Pinned after every Next and Close, and
// that the end is sticky.
func heapScanAll(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind) []heapEntry {
	t.Helper()
	c := h.Scan(cols)
	if c == nil {
		t.Fatalf("Scan returned nil cursor")
	}
	var out []heapEntry
	for i := 0; ; i++ {
		rid, row, ok, err := c.Next()
		heapPinned0(t, p, fmt.Sprintf("Next #%d", i))
		if err != nil {
			t.Fatalf("Next #%d: %v", i, err)
		}
		if !ok {
			break
		}
		out = append(out, heapEntry{rid, row})
		if i > 1_000_000 {
			t.Fatalf("scan does not end")
		}
	}
	for i := 0; i < 3; i++ {
		_, _, ok, err := c.Next()
		heapPinned0(t, p, "Next after end")
		if err != nil || ok {
			t.Fatalf("Next after end #%d: ok=%v err=%v, want false, nil", i, ok, err)
		}
	}
	c.Close()
	heapPinned0(t, p, "Close")
	return out
}

func heapShow(row []value.Value) string {
	parts := make([]string, len(row))
	for i, v := range row {
		switch v.Kind {
		case value.KindNull:
			parts[i] = "NULL"
		case value.KindInt:
			parts[i] = fmt.Sprintf("%d", v.I)
		case value.KindText:
			if len(v.S) > 20 {
				parts[i] = fmt.Sprintf("%q...(%d)", v.S[:20], len(v.S))
			} else {
				parts[i] = fmt.Sprintf("%q", v.S)
			}
		case value.KindBool:
			parts[i] = fmt.Sprintf("%v", v.B)
		default:
			parts[i] = fmt.Sprintf("kind%d", v.Kind)
		}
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

func heapWantRow(t *testing.T, what string, got, want []value.Value) {
	t.Helper()
	if !heapRowsEqual(got, want) {
		t.Fatalf("%s: got %s, want %s", what, heapShow(got), heapShow(want))
	}
}

func heapLess(a, b storage.RID) bool {
	if a.Page != b.Page {
		return a.Page < b.Page
	}
	return a.Slot < b.Slot
}

func heapWantEntries(t *testing.T, what string, got, want []heapEntry) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: scan returned %d rows, want %d", what, len(got), len(want))
	}
	for i := range want {
		if got[i].rid != want[i].rid {
			t.Fatalf("%s: row %d: RID %v, want %v", what, i, got[i].rid, want[i].rid)
		}
		heapWantRow(t, fmt.Sprintf("%s: row %d at %v", what, i, want[i].rid), got[i].row, want[i].row)
	}
}

func heapWantErr[E error](t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		var zero E
		t.Fatalf("%s: got nil error, want %T", what, zero)
	}
	var target E
	if !errors.As(err, &target) {
		t.Fatalf("%s: got %T (%v), want %T", what, err, err, target)
	}
}

// heapTextRow is row i of the standard [INTEGER, TEXT] workload, with a
// textLen-byte TEXT value distinct per i.
func heapTextRow(i, textLen int) []value.Value {
	s := fmt.Sprintf("r%05d-", i)
	s += strings.Repeat(string(rune('a'+i%26)), textLen-len(s))
	return []value.Value{value.Int(int64(i)), value.Text(s)}
}

// heapIntBoolRow returns cols and a row of non-NULL INTEGER and BOOLEAN
// columns whose EncodeRow output is exactly size bytes.
func heapIntBoolRow(t *testing.T, size int) ([]value.Kind, []value.Value) {
	t.Helper()
	for nInt := 0; 8*nInt <= size; nInt++ {
		for nBool := 0; ; nBool++ {
			n := nInt + nBool
			if n == 0 {
				continue
			}
			got := 2 + (n+7)/8 + 8*nInt + nBool
			if got > size {
				break
			}
			if got != size {
				continue
			}
			cols := make([]value.Kind, 0, n)
			row := make([]value.Value, 0, n)
			for i := 0; i < nInt; i++ {
				cols = append(cols, value.KindInt)
				row = append(row, value.Int(int64(i)*1_000_003-7))
			}
			for i := 0; i < nBool; i++ {
				cols = append(cols, value.KindBool)
				row = append(row, value.Bool(i%3 == 0))
			}
			enc, err := storage.EncodeRow(cols, row)
			if err != nil {
				t.Fatalf("EncodeRow: %v", err)
			}
			if len(enc) != size {
				t.Fatalf("test bug: built row encodes to %d bytes, want %d", len(enc), size)
			}
			return cols, row
		}
	}
	t.Fatalf("test bug: no INTEGER/BOOLEAN row encodes to %d bytes", size)
	return nil, nil
}

// --- acceptance: RIDs ---------------------------------------------------------

func TestHeapNewHasNoPagesAndDistinctFiles(t *testing.T) {
	p := storage.NewMemPool()
	a := heapOn(t, p)
	b := heapOn(t, p)
	if a.File() == b.File() {
		t.Fatalf("two heaps share file %d", a.File())
	}
	if n := heapPages(t, p, a); n != 0 {
		t.Fatalf("new heap NumPages = %d, want 0", n)
	}
	if n := heapPages(t, p, b); n != 0 {
		t.Fatalf("new heap NumPages = %d, want 0", n)
	}
}

func TestHeapFirstInsertIsRID00(t *testing.T) {
	p, h := heapNew(t)
	rid := heapInsert(t, p, h, heapIT, []value.Value{value.Int(1), value.Text("x")})
	if rid != (storage.RID{Page: 0, Slot: 0}) {
		t.Fatalf("first RID = %v, want {0 0}", rid)
	}
	if n := heapPages(t, p, h); n != 1 {
		t.Fatalf("NumPages after one insert = %d, want 1", n)
	}
}

func TestHeapRIDsIncreaseStrictly(t *testing.T) {
	p, h := heapNew(t)
	var prev storage.RID
	pagesSeen := 0
	for i := 0; i < 300; i++ {
		rid := heapInsert(t, p, h, heapIT, heapTextRow(i, 100))
		if i > 0 && !heapLess(prev, rid) {
			t.Fatalf("insert %d: RID %v not greater than previous %v", i, rid, prev)
		}
		prev = rid
		pagesSeen = int(rid.Page) + 1
	}
	if pagesSeen < 2 {
		t.Fatalf("300 rows of ~120 bytes stayed on one page")
	}
}

// --- acceptance: Get round trip -----------------------------------------------

func TestHeapGetRoundTripsValues(t *testing.T) {
	p, h := heapNew(t)
	cols := []value.Kind{value.KindInt, value.KindText, value.KindBool, value.KindInt, value.KindText}
	rows := [][]value.Value{
		{value.Int(math.MinInt64), value.Text(""), value.Bool(false), value.Int(math.MaxInt64), value.Text("héllo\x00\xff")},
		{value.Null(), value.Null(), value.Null(), value.Null(), value.Null()},
		{value.Int(0), value.Null(), value.Bool(true), value.Int(-1), value.Text("")},
		{value.Null(), value.Text("only text"), value.Null(), value.Int(math.MaxInt64), value.Null()},
		{value.Int(math.MaxInt64), value.Text(strings.Repeat("z", 1000)), value.Bool(true), value.Int(math.MinInt64), value.Text("end")},
	}
	rids := make([]storage.RID, len(rows))
	for i, r := range rows {
		rids[i] = heapInsert(t, p, h, cols, r)
	}
	for i, r := range rows {
		heapWantRow(t, fmt.Sprintf("Get row %d", i), heapGet(t, p, h, cols, rids[i]), r)
	}
}

func TestHeapThousandRowsAcrossPages(t *testing.T) {
	p, h := heapNew(t)
	const n = 1000
	rids := make([]storage.RID, n)
	seen := map[storage.RID]int{}
	pages := map[storage.PageID]bool{}
	for i := 0; i < n; i++ {
		rid := heapInsert(t, p, h, heapIT, heapTextRow(i, 100))
		if j, dup := seen[rid]; dup {
			t.Fatalf("rows %d and %d share RID %v", j, i, rid)
		}
		seen[rid] = i
		rids[i] = rid
		pages[rid.Page] = true
	}
	for i := 0; i < n; i++ {
		heapWantRow(t, fmt.Sprintf("Get row %d", i), heapGet(t, p, h, heapIT, rids[i]), heapTextRow(i, 100))
	}
	np := heapPages(t, p, h)
	if np <= 1 {
		t.Fatalf("NumPages = %d, want > 1", np)
	}
	if np != len(pages) {
		t.Fatalf("NumPages = %d, but RIDs use %d distinct pages (empty pages?)", np, len(pages))
	}
}

// --- acceptance: Scan -----------------------------------------------------------

func TestHeapScanEmpty(t *testing.T) {
	p, h := heapNew(t)
	if got := heapScanAll(t, p, h, heapIT); len(got) != 0 {
		t.Fatalf("empty heap scan returned %d rows", len(got))
	}
}

func TestHeapScanReturnsAllRowsInRIDOrder(t *testing.T) {
	p, h := heapNew(t)
	var want []heapEntry
	for i := 0; i < 250; i++ {
		row := heapTextRow(i, 100)
		want = append(want, heapEntry{heapInsert(t, p, h, heapIT, row), row})
	}
	if want[len(want)-1].rid.Page == 0 {
		t.Fatalf("test needs several pages")
	}
	got := heapScanAll(t, p, h, heapIT)
	heapWantEntries(t, "scan", got, want)
	for i := 1; i < len(got); i++ {
		if !heapLess(got[i-1].rid, got[i].rid) {
			t.Fatalf("scan RIDs not ascending at %d: %v then %v", i, got[i-1].rid, got[i].rid)
		}
	}
}

func TestHeapScanSingleRow(t *testing.T) {
	p, h := heapNew(t)
	row := []value.Value{value.Null(), value.Text("")}
	rid := heapInsert(t, p, h, heapIT, row)
	heapWantEntries(t, "scan", heapScanAll(t, p, h, heapIT), []heapEntry{{rid, row}})
}

func TestHeapScanTwiceGivesSameRows(t *testing.T) {
	p, h := heapNew(t)
	var want []heapEntry
	for i := 0; i < 60; i++ {
		row := heapTextRow(i, 100)
		want = append(want, heapEntry{heapInsert(t, p, h, heapIT, row), row})
	}
	heapWantEntries(t, "first scan", heapScanAll(t, p, h, heapIT), want)
	heapWantEntries(t, "second scan", heapScanAll(t, p, h, heapIT), want)
}

func TestHeapCloseBeforeEndReleasesPins(t *testing.T) {
	p, h := heapNew(t)
	for i := 0; i < 100; i++ {
		heapInsert(t, p, h, heapIT, heapTextRow(i, 100))
	}
	c := h.Scan(heapIT)
	for i := 0; i < 5; i++ {
		_, _, ok, err := c.Next()
		if err != nil || !ok {
			t.Fatalf("Next #%d: ok=%v err=%v", i, ok, err)
		}
		heapPinned0(t, p, "Next")
	}
	c.Close()
	heapPinned0(t, p, "Close")
	// A fresh cursor after Close still opens and sees every row.
	if got := heapScanAll(t, p, h, heapIT); len(got) != 100 {
		t.Fatalf("scan after Close returned %d rows, want 100", len(got))
	}
}

// --- acceptance: errors leave the heap unchanged ---------------------------------

// heapFailCase is an Insert that must fail without changing the heap.
type heapFailCase struct {
	name string
	cols []value.Kind
	row  []value.Value
	// check asserts the error kind.
	check func(t *testing.T, err error)
}

func heapFailCases(t *testing.T) []heapFailCase {
	t.Helper()
	typeErr := func(t *testing.T, err error) { t.Helper(); heapWantErr[*dberr.TypeError](t, "Insert", err) }
	execErr := func(t *testing.T, err error) { t.Helper(); heapWantErr[*dberr.ExecError](t, "Insert", err) }
	wide := make([]value.Kind, 600)
	wideRow := make([]value.Value, 600)
	for i := range wide {
		wide[i] = value.KindInt
		wideRow[i] = value.Int(int64(i))
	}
	overCols, overRow := heapIntBoolRow(t, storage.MaxRowSize+1)
	return []heapFailCase{
		{"text in INTEGER column", heapIT, []value.Value{value.Text("1"), value.Text("x")}, typeErr},
		{"int in TEXT column", heapIT, []value.Value{value.Int(1), value.Int(2)}, typeErr},
		{"bool in INTEGER column", heapIT, []value.Value{value.Bool(true), value.Null()}, typeErr},
		{"wrong kind in last column", []value.Kind{value.KindInt, value.KindText, value.KindBool},
			[]value.Value{value.Int(1), value.Text("a"), value.Int(0)}, typeErr},
		{"too few values", heapIT, []value.Value{value.Int(1)}, execErr},
		{"too many values", heapIT, []value.Value{value.Int(1), value.Text("x"), value.Null()}, execErr},
		{"no values", heapIT, nil, execErr},
		{"600 INTEGER columns", wide, wideRow, execErr},
		{"MaxRowSize+1 bytes", overCols, overRow, execErr},
	}
}

// heapCheckFailedInsert runs a failing Insert on h and checks that the heap
// is unchanged: same scan, same NumPages, and the next valid insert gets the
// RID that twin (which never saw the failure) gives for the same row.
func heapCheckFailedInsert(t *testing.T, p *storage.Pool, h *storage.Heap, twinP *storage.Pool, twin *storage.Heap, fc heapFailCase, nextRow []value.Value) {
	t.Helper()
	before := heapScanAll(t, p, h, heapIT)
	pagesBefore := heapPages(t, p, h)
	_, err := h.Insert(fc.cols, fc.row)
	fc.check(t, err)
	heapPinned0(t, p, "failed Insert")
	if n := heapPages(t, p, h); n != pagesBefore {
		t.Fatalf("NumPages changed from %d to %d by a failed Insert", pagesBefore, n)
	}
	heapWantEntries(t, "scan after failed Insert", heapScanAll(t, p, h, heapIT), before)
	got := heapInsert(t, p, h, heapIT, nextRow)
	want := heapInsert(t, twinP, twin, heapIT, nextRow)
	if got != want {
		t.Fatalf("next Insert after failure got RID %v, want %v", got, want)
	}
	heapWantRow(t, "Get next row", heapGet(t, p, h, heapIT, got), nextRow)
}

func TestHeapFailedInsertOnNewHeap(t *testing.T) {
	for _, fc := range heapFailCases(t) {
		t.Run(fc.name, func(t *testing.T) {
			p, h := heapNew(t)
			tp, twin := heapNew(t)
			heapCheckFailedInsert(t, p, h, tp, twin, fc, heapTextRow(0, 10))
			if n := heapPages(t, p, h); n != 1 {
				t.Fatalf("NumPages = %d after one valid insert, want 1", n)
			}
		})
	}
}

func TestHeapFailedInsertWithRows(t *testing.T) {
	for _, fc := range heapFailCases(t) {
		t.Run(fc.name, func(t *testing.T) {
			p, h := heapNew(t)
			tp, twin := heapNew(t)
			for i := 0; i < 5; i++ {
				heapInsert(t, p, h, heapIT, heapTextRow(i, 100))
				heapInsert(t, tp, twin, heapIT, heapTextRow(i, 100))
			}
			heapCheckFailedInsert(t, p, h, tp, twin, fc, heapTextRow(5, 100))
		})
	}
}

// When the last page is full, a failed insert must not allocate the page the
// next valid insert will use.
func TestHeapFailedInsertWhenLastPageFull(t *testing.T) {
	for _, fc := range heapFailCases(t) {
		t.Run(fc.name, func(t *testing.T) {
			// Find k: the first row index that lands on page 1.
			probeP, probe := heapNew(t)
			k := -1
			for i := 0; i < 1000; i++ {
				if heapInsert(t, probeP, probe, heapIT, heapTextRow(i, 100)).Page == 1 {
					k = i
					break
				}
			}
			if k < 0 {
				t.Fatalf("test bug: page 0 never filled")
			}
			p, h := heapNew(t)
			tp, twin := heapNew(t)
			for i := 0; i < k; i++ {
				heapInsert(t, p, h, heapIT, heapTextRow(i, 100))
				heapInsert(t, tp, twin, heapIT, heapTextRow(i, 100))
			}
			heapCheckFailedInsert(t, p, h, tp, twin, fc, heapTextRow(k, 100))
			if n := heapPages(t, p, h); n != 2 {
				t.Fatalf("NumPages = %d, want 2", n)
			}
		})
	}
}

func TestHeapTooWideRowOnNewHeapKeepsZeroPages(t *testing.T) {
	p, h := heapNew(t)
	cols := make([]value.Kind, 600)
	row := make([]value.Value, 600)
	for i := range cols {
		cols[i] = value.KindInt
		row[i] = value.Int(math.MaxInt64 - int64(i))
	}
	_, err := h.Insert(cols, row)
	heapWantErr[*dberr.ExecError](t, "Insert 600 INTEGER columns", err)
	heapPinned0(t, p, "failed Insert")
	if n := heapPages(t, p, h); n != 0 {
		t.Fatalf("NumPages = %d after failed insert on new heap, want 0", n)
	}
	if got := heapScanAll(t, p, h, cols); len(got) != 0 {
		t.Fatalf("scan returned %d rows", len(got))
	}
}

// --- acceptance: MaxRowSize boundary ---------------------------------------------

func TestHeapMaxRowSizeRange(t *testing.T) {
	m := storage.MaxRowSize
	if m < storage.MaxCellSize-16 || m > storage.MaxCellSize {
		t.Fatalf("MaxRowSize = %d, want within [%d, %d]", m, storage.MaxCellSize-16, storage.MaxCellSize)
	}
}

func TestHeapRowOfExactlyMaxRowSize(t *testing.T) {
	p, h := heapNew(t)
	cols, row := heapIntBoolRow(t, storage.MaxRowSize)
	rid := heapInsert(t, p, h, cols, row)
	if rid != (storage.RID{}) {
		t.Fatalf("RID = %v, want {0 0}", rid)
	}
	heapWantRow(t, "Get max row", heapGet(t, p, h, cols, rid), row)
	got := heapScanAll(t, p, h, cols)
	heapWantEntries(t, "scan", got, []heapEntry{{rid, row}})
}

func TestHeapRowOfMaxRowSizeMinusOne(t *testing.T) {
	p, h := heapNew(t)
	cols, row := heapIntBoolRow(t, storage.MaxRowSize-1)
	rid := heapInsert(t, p, h, cols, row)
	heapWantRow(t, "Get", heapGet(t, p, h, cols, rid), row)
}

func TestHeapRowOfMaxRowSizePlusOneFails(t *testing.T) {
	p, h := heapNew(t)
	cols, row := heapIntBoolRow(t, storage.MaxRowSize+1)
	_, err := h.Insert(cols, row)
	heapWantErr[*dberr.ExecError](t, "Insert MaxRowSize+1", err)
	heapPinned0(t, p, "failed Insert")
	if n := heapPages(t, p, h); n != 0 {
		t.Fatalf("NumPages = %d after failed insert, want 0", n)
	}
	if got := heapScanAll(t, p, h, cols); len(got) != 0 {
		t.Fatalf("scan returned %d rows", len(got))
	}
}

// Max-size rows after a small row: no page holding a cell has room for a
// MaxRowSize row (MaxRowSize >= MaxCellSize-16), so each takes a new page;
// with no empty pages that is exactly 3 pages.
func TestHeapMaxRowSizeRowsAfterSmallRows(t *testing.T) {
	p, h := heapNew(t)
	small := heapInsert(t, p, h, heapIT, heapTextRow(0, 10))
	cols, row := heapIntBoolRow(t, storage.MaxRowSize)
	r1 := heapInsert(t, p, h, cols, row)
	r2 := heapInsert(t, p, h, cols, row)
	if !heapLess(small, r1) || !heapLess(r1, r2) {
		t.Fatalf("RIDs not increasing: %v %v %v", small, r1, r2)
	}
	heapWantRow(t, "Get r1", heapGet(t, p, h, cols, r1), row)
	heapWantRow(t, "Get r2", heapGet(t, p, h, cols, r2), row)
	heapWantRow(t, "Get small", heapGet(t, p, h, heapIT, small), heapTextRow(0, 10))
	if n := heapPages(t, p, h); n != 3 {
		t.Fatalf("NumPages = %d, want 3 (a max-size row needs an empty page)", n)
	}
}

// --- acceptance: Get out of range ------------------------------------------------

func TestHeapGetOutOfRange(t *testing.T) {
	p, h := heapNew(t)
	_, err := h.Get(heapIT, storage.RID{})
	heapWantErr[*dberr.ExecError](t, "Get {0 0} on empty heap", err)
	heapPinned0(t, p, "failed Get")

	// Fill two pages and part of a third; count slots per page from RIDs.
	slots := map[storage.PageID]int{}
	var last storage.RID
	for i := 0; last.Page < 2; i++ {
		last = heapInsert(t, p, h, heapIT, heapTextRow(i, 100))
		slots[last.Page]++
	}
	np := heapPages(t, p, h)
	if np != 3 {
		t.Fatalf("NumPages = %d, want 3", np)
	}

	bad := []storage.RID{
		{Page: storage.PageID(np), Slot: 0},
		{Page: storage.PageID(np + 1), Slot: 0},
		{Page: math.MaxUint32, Slot: 0},
	}
	for pg := 0; pg < np; pg++ {
		n := slots[storage.PageID(pg)]
		bad = append(bad,
			storage.RID{Page: storage.PageID(pg), Slot: storage.SlotID(n)},
			storage.RID{Page: storage.PageID(pg), Slot: storage.SlotID(n + 1)},
			storage.RID{Page: storage.PageID(pg), Slot: math.MaxUint16},
		)
	}
	for _, rid := range bad {
		_, err := h.Get(heapIT, rid)
		heapWantErr[*dberr.ExecError](t, fmt.Sprintf("Get(%v)", rid), err)
		heapPinned0(t, p, "failed Get")
	}
	// The valid edges still work.
	for pg := 0; pg < np; pg++ {
		n := slots[storage.PageID(pg)]
		heapGet(t, p, h, heapIT, storage.RID{Page: storage.PageID(pg), Slot: storage.SlotID(n - 1)})
		heapGet(t, p, h, heapIT, storage.RID{Page: storage.PageID(pg), Slot: 0})
	}
}

// --- acceptance: ALTER TABLE ADD COLUMN pads on read (D-18) -----------------------

func heapKinds(t *testing.T, c *catalog.Catalog, table string) []value.Kind {
	t.Helper()
	tab, err := c.Table(table)
	if err != nil {
		t.Fatalf("Table(%q): %v", table, err)
	}
	kinds := make([]value.Kind, len(tab.Columns))
	for i, col := range tab.Columns {
		kinds[i] = col.Type
	}
	return kinds
}

type heapAlterFixture struct {
	p           *storage.Pool
	h           *storage.Heap
	oldKinds    []value.Kind
	newKinds    []value.Kind
	old         []heapEntry // stored before ALTER, two values
	newer       []heapEntry // stored after ALTER, three values
	oldSnapshot []heapEntry // old rows as read with the new kinds
}

func heapAlter(t *testing.T) heapAlterFixture {
	t.Helper()
	cat := catalog.New()
	if err := cat.CreateTable("t", []catalog.Column{{Name: "a", Type: value.KindInt}, {Name: "b", Type: value.KindText}}); err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	f := heapAlterFixture{}
	f.p, f.h = heapNew(t)
	f.oldKinds = heapKinds(t, cat, "t")
	oldRows := [][]value.Value{
		{value.Int(1), value.Text("one")},
		{value.Null(), value.Text("")},
		{value.Int(math.MinInt64), value.Null()},
	}
	for i := 0; i < 80; i++ {
		oldRows = append(oldRows, heapTextRow(i, 100))
	}
	for _, r := range oldRows {
		f.old = append(f.old, heapEntry{heapInsert(t, f.p, f.h, f.oldKinds, r), r})
	}
	if err := cat.AddColumn("t", catalog.Column{Name: "c", Type: value.KindBool}); err != nil {
		t.Fatalf("AddColumn: %v", err)
	}
	f.newKinds = heapKinds(t, cat, "t")
	if len(f.newKinds) != 3 || f.newKinds[2] != value.KindBool {
		t.Fatalf("new kinds = %v", f.newKinds)
	}
	for _, e := range f.old {
		padded := append(append([]value.Value{}, e.row...), value.Null())
		f.oldSnapshot = append(f.oldSnapshot, heapEntry{e.rid, padded})
	}
	return f
}

func (f *heapAlterFixture) insertNew(t *testing.T) {
	t.Helper()
	newRows := [][]value.Value{
		{value.Int(7), value.Text("seven"), value.Bool(true)},
		{value.Int(8), value.Text("eight"), value.Bool(false)},
		{value.Null(), value.Null(), value.Bool(true)},
		{value.Int(9), value.Text("nine"), value.Null()},
	}
	for _, r := range newRows {
		f.newer = append(f.newer, heapEntry{heapInsert(t, f.p, f.h, f.newKinds, r), r})
	}
}

func TestHeapAlterPadsOldRowsWithNull(t *testing.T) {
	f := heapAlter(t)
	for _, e := range f.oldSnapshot {
		heapWantRow(t, fmt.Sprintf("Get(%v) with new kinds", e.rid), heapGet(t, f.p, f.h, f.newKinds, e.rid), e.row)
	}
	heapWantEntries(t, "scan with new kinds", heapScanAll(t, f.p, f.h, f.newKinds), f.oldSnapshot)
}

func TestHeapAlterNewRowsCompleteAndMixedScan(t *testing.T) {
	f := heapAlter(t)
	f.insertNew(t)
	for _, e := range f.newer {
		heapWantRow(t, fmt.Sprintf("Get(%v) new row", e.rid), heapGet(t, f.p, f.h, f.newKinds, e.rid), e.row)
	}
	for _, e := range f.oldSnapshot {
		heapWantRow(t, fmt.Sprintf("Get(%v) old row", e.rid), heapGet(t, f.p, f.h, f.newKinds, e.rid), e.row)
	}
	want := append(append([]heapEntry{}, f.oldSnapshot...), f.newer...)
	heapWantEntries(t, "mixed scan", heapScanAll(t, f.p, f.h, f.newKinds), want)
}

func TestHeapAlterOldKindsStillReadOldRows(t *testing.T) {
	f := heapAlter(t)
	f.insertNew(t)
	for _, e := range f.old {
		heapWantRow(t, fmt.Sprintf("Get(%v) with old kinds", e.rid), heapGet(t, f.p, f.h, f.oldKinds, e.rid), e.row)
	}
}

func TestHeapAlterNewRowWithOldKindsFails(t *testing.T) {
	f := heapAlter(t)
	f.insertNew(t)
	for _, e := range f.newer {
		_, err := f.h.Get(f.oldKinds, e.rid)
		heapWantErr[*dberr.ExecError](t, fmt.Sprintf("Get(%v) three-column row with two kinds", e.rid), err)
		heapPinned0(t, f.p, "failed Get")
	}

	// The cursor returns the old rows, then an error at the first new row.
	c := f.h.Scan(f.oldKinds)
	for i, e := range f.old {
		rid, row, ok, err := c.Next()
		heapPinned0(t, f.p, "Next")
		if err != nil || !ok {
			t.Fatalf("Next #%d: ok=%v err=%v", i, ok, err)
		}
		if rid != e.rid {
			t.Fatalf("Next #%d: RID %v, want %v", i, rid, e.rid)
		}
		heapWantRow(t, fmt.Sprintf("Next #%d", i), row, e.row)
	}
	_, _, _, err := c.Next()
	heapPinned0(t, f.p, "failing Next")
	heapWantErr[*dberr.ExecError](t, "Next at three-column row with two kinds", err)
	c.Close()
	heapPinned0(t, f.p, "Close")
}

// --- acceptance: dirty pages --------------------------------------------------------

func TestHeapInsertAfterFlushDirtiesPage(t *testing.T) {
	p, h := heapNew(t)
	var last storage.RID
	for i := 0; i < 3; i++ {
		last = heapInsert(t, p, h, heapIT, heapTextRow(i, 100))
	}
	if err := p.FlushFile(h.File()); err != nil {
		t.Fatalf("FlushFile: %v", err)
	}
	if d, err := p.IsDirty(h.File(), last.Page); err != nil || d {
		t.Fatalf("IsDirty after flush = %v, %v; want false, nil", d, err)
	}
	rid := heapInsert(t, p, h, heapIT, heapTextRow(3, 100))
	d, err := p.IsDirty(h.File(), rid.Page)
	if err != nil {
		t.Fatalf("IsDirty: %v", err)
	}
	if !d {
		t.Fatalf("page %d not dirty after insert following flush", rid.Page)
	}
	heapWantRow(t, "Get", heapGet(t, p, h, heapIT, rid), heapTextRow(3, 100))
}

func TestHeapInsertAfterFlushDirtiesEveryNewRowsPage(t *testing.T) {
	p, h := heapNew(t)
	for i := 0; i < 200; i++ {
		if err := p.FlushFile(h.File()); err != nil {
			t.Fatalf("FlushFile: %v", err)
		}
		rid := heapInsert(t, p, h, heapIT, heapTextRow(i, 100))
		d, err := p.IsDirty(h.File(), rid.Page)
		if err != nil || !d {
			t.Fatalf("insert %d at %v: IsDirty = %v, %v; want true, nil", i, rid, d, err)
		}
	}
}

// --- acceptance: two heaps on one pool ------------------------------------------------

func TestHeapTwoHeapsShareAPool(t *testing.T) {
	p := storage.NewMemPool()
	a := heapOn(t, p)
	b := heapOn(t, p)
	ra := heapInsert(t, p, a, heapIT, []value.Value{value.Int(1), value.Text("a")})
	if ra != (storage.RID{}) {
		t.Fatalf("heap a first RID = %v, want {0 0}", ra)
	}
	if got := heapScanAll(t, p, b, heapIT); len(got) != 0 {
		t.Fatalf("heap b sees %d rows after insert into a", len(got))
	}
	rb := heapInsert(t, p, b, heapIT, []value.Value{value.Int(2), value.Text("b")})
	if rb != (storage.RID{}) {
		t.Fatalf("heap b first RID = %v, want {0 0}", rb)
	}
	var wantA, wantB []heapEntry
	wantA = append(wantA, heapEntry{ra, []value.Value{value.Int(1), value.Text("a")}})
	wantB = append(wantB, heapEntry{rb, []value.Value{value.Int(2), value.Text("b")}})
	for i := 0; i < 150; i++ {
		rowA := heapTextRow(i, 100)
		wantA = append(wantA, heapEntry{heapInsert(t, p, a, heapIT, rowA), rowA})
		if i%3 == 0 {
			rowB := heapTextRow(1000+i, 50)
			wantB = append(wantB, heapEntry{heapInsert(t, p, b, heapIT, rowB), rowB})
		}
	}
	heapWantEntries(t, "scan a", heapScanAll(t, p, a, heapIT), wantA)
	heapWantEntries(t, "scan b", heapScanAll(t, p, b, heapIT), wantB)
	heapWantRow(t, "Get b first", heapGet(t, p, b, heapIT, rb), wantB[0].row)
	heapWantRow(t, "Get a first", heapGet(t, p, a, heapIT, ra), wantA[0].row)
}

// --- acceptance: concurrent readers ---------------------------------------------------

func TestHeapConcurrentReaders(t *testing.T) {
	p, h := heapNew(t)
	var want []heapEntry
	for i := 0; i < 300; i++ {
		row := heapTextRow(i, 100)
		want = append(want, heapEntry{heapInsert(t, p, h, heapIT, row), row})
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for round := 0; round < 3; round++ {
				for i := g; i < len(want); i += 8 {
					got, err := h.Get(heapIT, want[i].rid)
					if err != nil {
						t.Errorf("goroutine %d: Get(%v): %v", g, want[i].rid, err)
						return
					}
					if !heapRowsEqual(got, want[i].row) {
						t.Errorf("goroutine %d: Get(%v) = %s, want %s", g, want[i].rid, heapShow(got), heapShow(want[i].row))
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
