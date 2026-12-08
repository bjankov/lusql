package index_test

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/index"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 47: B+ tree insert, search and range scan
// (D-33, D-34, D-35, D-37, D-14, D-19, D-26, D-41, D-46).
//
// Results are never sorted (D-45): every Scan is compared, in the order it
// returned, against the test's own model, which is sorted by the order the
// step defines (value.Compare, then RID Page, then Slot).

// --- helpers ----------------------------------------------------------------

type btEntry struct {
	v value.Value
	r storage.RID
}

func (e btEntry) String() string {
	switch e.v.Kind {
	case value.KindText:
		s := e.v.S
		if len(s) > 24 {
			s = fmt.Sprintf("%.24q…(%d bytes)", s, len(e.v.S))
		} else {
			s = fmt.Sprintf("%q", s)
		}
		return fmt.Sprintf("(%s, %v)", s, e.r)
	case value.KindInt:
		return fmt.Sprintf("(%d, %v)", e.v.I, e.r)
	case value.KindBool:
		return fmt.Sprintf("(%t, %v)", e.v.B, e.r)
	}
	return fmt.Sprintf("(%v, %v)", e.v, e.r)
}

func btNew(t *testing.T, p *storage.Pool, kind value.Kind) *index.BTree {
	t.Helper()
	tr, err := index.NewBTree(p, kind)
	if err != nil {
		t.Fatalf("NewBTree(%v): %v", kind, err)
	}
	if tr == nil {
		t.Fatalf("NewBTree(%v): nil tree", kind)
	}
	btPinned0(t, p, "NewBTree")
	return tr
}

func btPinned0(t *testing.T, p *storage.Pool, after string) {
	t.Helper()
	if n := p.Pinned(); n != 0 {
		t.Fatalf("after %s: Pinned = %d, want 0", after, n)
	}
}

func btIsExec(err error) bool {
	var e *dberr.ExecError
	return errors.As(err, &e)
}

func btInsert(t *testing.T, p *storage.Pool, tr *index.BTree, v value.Value, r storage.RID) {
	t.Helper()
	if err := tr.Insert(v, r); err != nil {
		t.Fatalf("Insert%v: %v", btEntry{v, r}, err)
	}
	btPinned0(t, p, fmt.Sprintf("Insert%v", btEntry{v, r}))
}

// btInsertFails checks that Insert returns a *dberr.ExecError and leaves no
// pin, and returns the error.
func btInsertFails(t *testing.T, p *storage.Pool, tr *index.BTree, v value.Value, r storage.RID, why string) error {
	t.Helper()
	err := tr.Insert(v, r)
	btPinned0(t, p, "failing Insert ("+why+")")
	if !btIsExec(err) {
		t.Fatalf("Insert%v (%s): err = %v (%T), want *dberr.ExecError", btEntry{v, r}, why, err, err)
	}
	return err
}

func btScanFails(t *testing.T, p *storage.Pool, tr *index.BTree, lo, hi index.Bound, why string) {
	t.Helper()
	_, err := tr.Scan(lo, hi)
	btPinned0(t, p, "failing Scan ("+why+")")
	if !btIsExec(err) {
		t.Fatalf("Scan(%v, %v) (%s): err = %v (%T), want *dberr.ExecError", lo, hi, why, err, err)
	}
}

// btDrain reads a cursor to its end. Once Next has returned ok == false, it
// checks Pinned == 0 before Close, that later Nexts keep returning
// (ok == false, nil), that Close twice is harmless and that Next after Close
// is (ok == false, nil).
func btDrain(t *testing.T, p *storage.Pool, c *index.Cursor, what string) []btEntry {
	t.Helper()
	if c == nil {
		t.Fatalf("%s: nil cursor", what)
	}
	var out []btEntry
	for {
		v, r, ok, err := c.Next()
		if err != nil {
			c.Close()
			t.Fatalf("%s: Next: %v", what, err)
		}
		if !ok {
			break
		}
		out = append(out, btEntry{v, r})
		if len(out) > 1_000_000 {
			c.Close()
			t.Fatalf("%s: Next never ends", what)
		}
	}
	btPinned0(t, p, what+": Next returned ok == false (before Close)")
	for k := 0; k < 2; k++ {
		v, r, ok, err := c.Next()
		if ok || err != nil {
			t.Fatalf("%s: Next after the end: (%v, %v, %v, %v), want ok == false and nil error", what, v, r, ok, err)
		}
	}
	c.Close()
	c.Close()
	btPinned0(t, p, what+": Close")
	if v, r, ok, err := c.Next(); ok || err != nil {
		t.Fatalf("%s: Next after Close: (%v, %v, %v, %v), want ok == false and nil error", what, v, r, ok, err)
	}
	return out
}

func btScan(t *testing.T, p *storage.Pool, tr *index.BTree, lo, hi index.Bound) []btEntry {
	t.Helper()
	c, err := tr.Scan(lo, hi)
	if err != nil {
		t.Fatalf("Scan(%v, %v): %v", lo, hi, err)
	}
	return btDrain(t, p, c, fmt.Sprintf("Scan(%v, %v)", lo, hi))
}

func btAll(t *testing.T, p *storage.Pool, tr *index.BTree) []btEntry {
	t.Helper()
	return btScan(t, p, tr, index.Bound{}, index.Bound{})
}

func btSameValue(a, b value.Value) bool {
	if a.Kind != b.Kind {
		return false
	}
	c, err := value.Compare(a, b)
	return err == nil && c == 0
}

func btExpect(t *testing.T, got, want []btEntry, what string) {
	t.Helper()
	n := len(got)
	if len(want) < n {
		n = len(want)
	}
	for i := 0; i < n; i++ {
		if !btSameValue(got[i].v, want[i].v) || got[i].r != want[i].r {
			t.Fatalf("%s: entry %d = %v, want %v (got %d entries, want %d)", what, i, got[i], want[i], len(got), len(want))
		}
	}
	if len(got) != len(want) {
		if len(got) > n {
			t.Fatalf("%s: got %d entries, want %d; first extra %v", what, len(got), len(want), got[n])
		}
		t.Fatalf("%s: got %d entries, want %d; first missing %v", what, len(got), len(want), want[n])
	}
}

// btCmp is the order the step defines: value.Compare, then RID Page, then Slot.
func btCmp(a, b btEntry) int {
	c, err := value.Compare(a.v, b.v)
	if err != nil {
		panic(err)
	}
	if c != 0 {
		return c
	}
	switch {
	case a.r.Page < b.r.Page:
		return -1
	case a.r.Page > b.r.Page:
		return 1
	case a.r.Slot < b.r.Slot:
		return -1
	case a.r.Slot > b.r.Slot:
		return 1
	}
	return 0
}

// btSorted returns a sorted copy of the test's model (never of a result).
func btSorted(model []btEntry) []btEntry {
	out := append([]btEntry(nil), model...)
	sort.Slice(out, func(i, j int) bool { return btCmp(out[i], out[j]) < 0 })
	return out
}

func btIn(v value.Value, lo, hi index.Bound) bool {
	if lo.Value.Kind != value.KindNull {
		c, err := value.Compare(v, lo.Value)
		if err != nil {
			panic(err)
		}
		if c < 0 || (c == 0 && !lo.Inclusive) {
			return false
		}
	}
	if hi.Value.Kind != value.KindNull {
		c, err := value.Compare(v, hi.Value)
		if err != nil {
			panic(err)
		}
		if c > 0 || (c == 0 && !hi.Inclusive) {
			return false
		}
	}
	return true
}

// btSlice returns the entries of a sorted model within the bounds, in order.
func btSlice(sorted []btEntry, lo, hi index.Bound) []btEntry {
	var out []btEntry
	for _, e := range sorted {
		if btIn(e.v, lo, hi) {
			out = append(out, e)
		}
	}
	return out
}

func incl(v value.Value) index.Bound { return index.Bound{Value: v, Inclusive: true} }
func excl(v value.Value) index.Bound { return index.Bound{Value: v, Inclusive: false} }

var unb = index.Bound{}

// btRID spreads i over pages and slots, with slots above 255 so a byte-order
// mistake in either field shows; btRID is increasing in i.
func btRID(i int) storage.RID {
	return storage.RID{Page: storage.PageID(i / 300), Slot: storage.SlotID(i % 300)}
}

func btNodes(shape [][]int) int {
	n := 0
	for _, l := range shape {
		n += len(l)
	}
	return n
}

// btShape calls Shape and checks what holds for every tree: no pin, the
// level sums, at least 2 children per inner node, n entries in the leaves,
// and NumPages(File()) at most the number of nodes plus 1.
func btShape(t *testing.T, p *storage.Pool, tr *index.BTree, n int) [][]int {
	t.Helper()
	shape, err := tr.Shape()
	btPinned0(t, p, "Shape")
	if err != nil {
		t.Fatalf("Shape: %v", err)
	}
	if len(shape) == 0 || len(shape[0]) != 1 {
		t.Fatalf("Shape = %v: level 0 must hold exactly the root", shape)
	}
	for i, l := range shape {
		if len(l) == 0 {
			t.Fatalf("Shape = %v: level %d is empty", shape, i)
		}
		sum := 0
		for _, c := range l {
			sum += c
		}
		if i < len(shape)-1 {
			if sum != len(shape[i+1]) {
				t.Fatalf("Shape %v: level %d sums to %d, but level %d has %d nodes", btShort(shape), i, sum, i+1, len(shape[i+1]))
			}
			for j, c := range l {
				if c < 2 {
					t.Fatalf("Shape %v: inner node %d of level %d has %d children, want at least 2", btShort(shape), j, i, c)
				}
			}
		} else if sum != n {
			t.Fatalf("Shape %v: leaves hold %d entries, want %d", btShort(shape), sum, n)
		}
	}
	pages, err := p.NumPages(tr.File())
	if err != nil {
		t.Fatalf("NumPages: %v", err)
	}
	if nodes := btNodes(shape); pages > nodes+1 {
		t.Fatalf("NumPages = %d with %d nodes in Shape, want at most %d", pages, nodes, nodes+1)
	}
	return shape
}

func btShort(shape [][]int) string {
	s := fmt.Sprint(shape)
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// btFill checks the minimum fill for keys of one size: every node but the
// root holds at least ⌊c/2⌋ entries (a leaf) or ⌊ci/2⌋ children (an inner
// node). With maxLeaf > 0, no leaf holds more than maxLeaf entries (the
// leaf capacity C).
func btFill(t *testing.T, shape [][]int, c, ci, maxLeaf int) {
	t.Helper()
	last := len(shape) - 1
	for i := 1; i < len(shape); i++ {
		for j, k := range shape[i] {
			if i == last {
				if k < c/2 {
					t.Fatalf("Shape %v: leaf %d holds %d entries, below ⌊C/2⌋ = %d (C = %d)", btShort(shape), j, k, c/2, c)
				}
				if maxLeaf > 0 && k > maxLeaf {
					t.Fatalf("Shape %v: leaf %d holds %d entries, above the leaf capacity C = %d", btShort(shape), j, k, maxLeaf)
				}
			} else if k < ci/2 {
				t.Fatalf("Shape %v: inner node %d of level %d has %d children, below ⌊Ci/2⌋ = %d (Ci = %d)", btShort(shape), j, i, k, ci/2, ci)
			}
		}
	}
	if last == 0 && maxLeaf > 0 && shape[0][0] > maxLeaf {
		t.Fatalf("Shape %v: root leaf holds more than C = %d", shape, maxLeaf)
	}
}

func btEqualShape(a, b [][]int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if len(a[i]) != len(b[i]) {
			return false
		}
		for j := range a[i] {
			if a[i][j] != b[i][j] {
				return false
			}
		}
	}
	return true
}

type btSnap struct {
	entries []btEntry
	shape   [][]int
}

func btSnapshot(t *testing.T, p *storage.Pool, tr *index.BTree, n int) btSnap {
	t.Helper()
	return btSnap{btAll(t, p, tr), btShape(t, p, tr, n)}
}

func btUnchanged(t *testing.T, p *storage.Pool, tr *index.BTree, before btSnap, after string) {
	t.Helper()
	now := btSnapshot(t, p, tr, len(before.entries))
	btExpect(t, now.entries, before.entries, "Scan after "+after)
	if !btEqualShape(now.shape, before.shape) {
		t.Fatalf("Shape after %s = %v, want %v as before", after, btShort(now.shape), btShort(before.shape))
	}
}

func btRand(seed uint64) *rand.Rand {
	return rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
}

// btFixedText returns distinct TEXT keys of exactly s bytes, increasing in i
// (s >= 7 for n up to 10^7).
func btFixedText(s, i int) value.Value {
	return value.Text(fmt.Sprintf("%0*d", s, i))
}

// --- acceptance 1: INTEGER order -------------------------------------------

func btIntSpecials() []btEntry {
	return []btEntry{
		{value.Int(math.MinInt64), storage.RID{Page: 3, Slot: 4}},
		{value.Int(-1), storage.RID{Page: 0, Slot: 0}},
		{value.Int(0), storage.RID{Page: 0, Slot: 0}},
		{value.Int(math.MaxInt64), storage.RID{Page: math.MaxUint32, Slot: math.MaxUint16}},
		{value.Int(30), storage.RID{Page: 0, Slot: 3}},
		{value.Int(30), storage.RID{Page: 0, Slot: 1}},
		{value.Int(5), storage.RID{Page: 1, Slot: 0}},
		{value.Int(5), storage.RID{Page: 0, Slot: 9}},
		// Byte-order traps: values and RIDs whose low bytes order the
		// other way.
		{value.Int(255), storage.RID{Page: 1, Slot: 1}},
		{value.Int(256), storage.RID{Page: 1, Slot: 1}},
		{value.Int(-256), storage.RID{Page: 1, Slot: 1}},
		{value.Int(-255), storage.RID{Page: 1, Slot: 1}},
		{value.Int(1 << 32), storage.RID{Page: 1, Slot: 1}},
		{value.Int(-(1 << 32)), storage.RID{Page: 1, Slot: 1}},
		{value.Int(7), storage.RID{Page: 0, Slot: 256}},
		{value.Int(7), storage.RID{Page: 0, Slot: 1}},
		{value.Int(7), storage.RID{Page: 256, Slot: 0}},
		{value.Int(7), storage.RID{Page: 1, Slot: 65535}},
		{value.Int(7), storage.RID{Page: 65536, Slot: 0}},
		{value.Int(7), storage.RID{Page: math.MaxUint32, Slot: 0}},
	}
}

func btIndexOf(t *testing.T, got []btEntry, e btEntry) int {
	t.Helper()
	for i, g := range got {
		if btSameValue(g.v, e.v) && g.r == e.r {
			return i
		}
	}
	t.Fatalf("entry %v missing from Scan", e)
	return -1
}

func btCheckD37(t *testing.T, got []btEntry) {
	t.Helper()
	a := btIndexOf(t, got, btEntry{value.Int(30), storage.RID{Page: 0, Slot: 1}})
	b := btIndexOf(t, got, btEntry{value.Int(30), storage.RID{Page: 0, Slot: 3}})
	if a > b {
		t.Fatalf("(30, {0 1}) at %d after (30, {0 3}) at %d", a, b)
	}
	c := btIndexOf(t, got, btEntry{value.Int(5), storage.RID{Page: 0, Slot: 9}})
	d := btIndexOf(t, got, btEntry{value.Int(5), storage.RID{Page: 1, Slot: 0}})
	if c > d {
		t.Fatalf("(5, {0 9}) at %d after (5, {1 0}) at %d", c, d)
	}
}

func TestBTreeIntOrderOneLeaf(t *testing.T) {
	for seed := uint64(0); seed < 20; seed++ {
		p := storage.NewMemPool()
		tr := btNew(t, p, value.KindInt)
		model := btIntSpecials()
		rng := btRand(47_100 + seed)
		rng.Shuffle(len(model), func(i, j int) { model[i], model[j] = model[j], model[i] })
		for _, e := range model {
			btInsert(t, p, tr, e.v, e.r)
		}
		got := btAll(t, p, tr)
		btExpect(t, got, btSorted(model), fmt.Sprintf("seed %d: full Scan", seed))
		btCheckD37(t, got)
		btShape(t, p, tr, len(model))
	}
}

func TestBTreeIntOrderManyLeaves(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	rng := btRand(47_101)
	model := btIntSpecials()
	seen := map[btEntry]bool{}
	for _, e := range model {
		seen[e] = true
	}
	for len(model) < 6000 {
		var v int64
		switch rng.IntN(4) {
		case 0:
			v = int64(rng.Uint64())
		case 1:
			v = int64(rng.IntN(2000)) - 1000 // many duplicates
		case 2:
			v = int64(rng.IntN(1 << 20))
		default:
			v = -int64(rng.IntN(1 << 20))
		}
		e := btEntry{value.Int(v), storage.RID{Page: storage.PageID(rng.Uint32N(1 << 17)), Slot: storage.SlotID(rng.UintN(600))}}
		if !seen[e] {
			seen[e] = true
			model = append(model, e)
		}
	}
	rng.Shuffle(len(model), func(i, j int) { model[i], model[j] = model[j], model[i] })
	for _, e := range model {
		btInsert(t, p, tr, e.v, e.r)
	}
	got := btAll(t, p, tr)
	btExpect(t, got, btSorted(model), "full Scan")
	btCheckD37(t, got)
	if s := btShape(t, p, tr, len(model)); len(s) < 2 {
		t.Fatalf("Shape %v: 6000 INTEGER entries should need more than one leaf", s)
	}
}

func TestBTreeNextAfterEndStaysFalse(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	btInsert(t, p, tr, value.Int(1), storage.RID{})
	c, err := tr.Scan(unb, unb)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	v, r, ok, err := c.Next()
	if !ok || err != nil || !btSameValue(v, value.Int(1)) || r != (storage.RID{}) {
		t.Fatalf("first Next = (%v, %v, %v, %v), want (1, {0 0}, true, nil)", v, r, ok, err)
	}
	for k := 0; k < 5; k++ {
		if v, r, ok, err := c.Next(); ok || err != nil {
			t.Fatalf("Next %d after the end = (%v, %v, %v, %v), want ok == false and nil", k, v, r, ok, err)
		}
		btPinned0(t, p, "Next after the end")
	}
	c.Close()
	btPinned0(t, p, "Close")
}

// --- acceptance 2: TEXT and BOOLEAN order -----------------------------------

func TestBTreeTextOrder(t *testing.T) {
	keys := []string{"", "B", "a", "a\x00", "ab", "é", "\xff", "abc", "aa"}
	for seed := uint64(0); seed < 20; seed++ {
		p := storage.NewMemPool()
		tr := btNew(t, p, value.KindText)
		var model []btEntry
		for i, k := range keys {
			model = append(model, btEntry{value.Text(k), btRID(i)})
		}
		// '' is a key like any other: a second '' entry.
		model = append(model, btEntry{value.Text(""), storage.RID{Page: 0, Slot: 299}})
		rng := btRand(47_200 + seed)
		rng.Shuffle(len(model), func(i, j int) { model[i], model[j] = model[j], model[i] })
		for _, e := range model {
			btInsert(t, p, tr, e.v, e.r)
		}
		got := btAll(t, p, tr)
		want := btSorted(model)
		btExpect(t, got, want, "full Scan")
		// Spelled out: '' < 'B' < 'a' < 'ab' < 'é'.
		var order []string
		for _, e := range got {
			order = append(order, e.v.S)
		}
		wantOrder := []string{"", "", "B", "a", "a\x00", "aa", "ab", "abc", "é", "\xff"}
		if fmt.Sprintf("%q", order) != fmt.Sprintf("%q", wantOrder) {
			t.Fatalf("TEXT order %q, want %q", order, wantOrder)
		}
		if got[0].r != btRID(0) || got[1].r != (storage.RID{Page: 0, Slot: 299}) {
			t.Fatalf("'' entries %v %v, want RIDs {0 0} then {0 299}", got[0], got[1])
		}
	}
}

func TestBTreeEmptyTextIsABoundLikeAnyOther(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindText)
	model := []btEntry{
		{value.Text(""), btRID(1)},
		{value.Text(""), btRID(2)},
		{value.Text("\x00"), btRID(3)},
		{value.Text("a"), btRID(4)},
	}
	for _, e := range model {
		btInsert(t, p, tr, e.v, e.r)
	}
	btExpect(t, btScan(t, p, tr, incl(value.Text("")), incl(value.Text(""))), model[:2], "[Incl '', Incl '']")
	btExpect(t, btScan(t, p, tr, excl(value.Text("")), unb), model[2:], "(Excl '', unbounded)")
	btExpect(t, btScan(t, p, tr, unb, excl(value.Text("\x00"))), model[:2], "(unbounded, Excl '\\x00')")
	btExpect(t, btScan(t, p, tr, unb, excl(value.Text(""))), nil, "(unbounded, Excl '')")
	btExpect(t, btScan(t, p, tr, unb, incl(value.Text(""))), model[:2], "(unbounded, Incl '')")
}

func TestBTreeBoolOrder(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindBool)
	model := []btEntry{
		{value.Bool(true), storage.RID{Page: 0, Slot: 0}},
		{value.Bool(false), storage.RID{Page: 9, Slot: 9}},
		{value.Bool(true), storage.RID{Page: 0, Slot: 1}},
		{value.Bool(false), storage.RID{Page: 0, Slot: 0}},
	}
	for _, e := range model {
		btInsert(t, p, tr, e.v, e.r)
	}
	want := []btEntry{model[3], model[1], model[0], model[2]}
	btExpect(t, btAll(t, p, tr), want, "full Scan")
	btExpect(t, btScan(t, p, tr, excl(value.Bool(false)), unb), want[2:], "(Excl FALSE, unbounded)")
	btExpect(t, btScan(t, p, tr, unb, incl(value.Bool(false))), want[:2], "(unbounded, Incl FALSE)")
	btExpect(t, btScan(t, p, tr, incl(value.Bool(true)), incl(value.Bool(false))), nil, "[Incl TRUE, Incl FALSE]")
}

func TestBTreeManyEqualBoolKeys(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindBool)
	rng := btRand(47_201)
	var model []btEntry
	for i := 0; i < 3000; i++ {
		model = append(model, btEntry{value.Bool(true), storage.RID{Page: storage.PageID(i % 37 * 300), Slot: storage.SlotID(i)}})
	}
	for i := 0; i < 400; i++ {
		model = append(model, btEntry{value.Bool(false), storage.RID{Page: storage.PageID(i), Slot: storage.SlotID(i % 7)}})
	}
	rng.Shuffle(len(model), func(i, j int) { model[i], model[j] = model[j], model[i] })
	for _, e := range model {
		btInsert(t, p, tr, e.v, e.r)
	}
	want := btSorted(model)
	btExpect(t, btAll(t, p, tr), want, "full Scan")
	trues := btSlice(want, incl(value.Bool(true)), incl(value.Bool(true)))
	if len(trues) != 3000 {
		t.Fatalf("model: %d TRUE entries", len(trues))
	}
	btExpect(t, btScan(t, p, tr, incl(value.Bool(true)), incl(value.Bool(true))), trues, "[Incl TRUE, Incl TRUE]")
	btExpect(t, btScan(t, p, tr, excl(value.Bool(false)), unb), trues, "(Excl FALSE, unbounded)")
	btExpect(t, btScan(t, p, tr, unb, excl(value.Bool(true))), want[:400], "(unbounded, Excl TRUE)")
	btExpect(t, btScan(t, p, tr, incl(value.Bool(false)), incl(value.Bool(false))), want[:400], "[Incl FALSE, Incl FALSE]")
	btShape(t, p, tr, len(model))
}

// --- acceptance 3: bounds ---------------------------------------------------

func TestBTreeBoundsOnFourValues(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	e10 := btEntry{value.Int(10), storage.RID{Page: 0, Slot: 0}}
	e20a := btEntry{value.Int(20), storage.RID{Page: 0, Slot: 1}}
	e20b := btEntry{value.Int(20), storage.RID{Page: 0, Slot: 2}}
	e30 := btEntry{value.Int(30), storage.RID{Page: 0, Slot: 3}}
	for _, e := range []btEntry{e30, e20b, e10, e20a} {
		btInsert(t, p, tr, e.v, e.r)
	}
	i := value.Int
	cases := []struct {
		name   string
		lo, hi index.Bound
		want   []btEntry
	}{
		{"[Incl 20, Incl 20]", incl(i(20)), incl(i(20)), []btEntry{e20a, e20b}},
		{"(Excl 20, unbounded)", excl(i(20)), unb, []btEntry{e30}},
		{"[Incl 15, Excl 30)", incl(i(15)), excl(i(30)), []btEntry{e20a, e20b}},
		{"(unbounded, Excl 10)", unb, excl(i(10)), nil},
		{"[Incl 30, Incl 10]", incl(i(30)), incl(i(10)), nil},
		{"(Excl 20, Excl 20)", excl(i(20)), excl(i(20)), nil},
		{"[Incl MinInt64, Incl MaxInt64]", incl(i(math.MinInt64)), incl(i(math.MaxInt64)), []btEntry{e10, e20a, e20b, e30}},
		// Further boundary cases of the same rule.
		{"[Incl 20, Excl 20)", incl(i(20)), excl(i(20)), nil},
		{"(Excl 20, Incl 20]", excl(i(20)), incl(i(20)), nil},
		{"(unbounded, Incl 10]", unb, incl(i(10)), []btEntry{e10}},
		{"[Incl 30, unbounded)", incl(i(30)), unb, []btEntry{e30}},
		{"(Excl 30, unbounded)", excl(i(30)), unb, nil},
		{"(Excl 10, Excl 30)", excl(i(10)), excl(i(30)), []btEntry{e20a, e20b}},
		{"[Incl 10, Incl 30]", incl(i(10)), incl(i(30)), []btEntry{e10, e20a, e20b, e30}},
		{"[Incl 11, Incl 29]", incl(i(11)), incl(i(29)), []btEntry{e20a, e20b}},
		{"(Excl 9, Excl 11)", excl(i(9)), excl(i(11)), []btEntry{e10}},
		{"[Incl 21, Incl 29]", incl(i(21)), incl(i(29)), nil},
		{"[Incl 31, unbounded)", incl(i(31)), unb, nil},
		{"(unbounded, Incl 9]", unb, incl(i(9)), nil},
		{"(Excl MinInt64, Excl MaxInt64)", excl(i(math.MinInt64)), excl(i(math.MaxInt64)), []btEntry{e10, e20a, e20b, e30}},
		{"[Incl 0, Incl 0] (zero is a bound, not unbounded)", incl(i(0)), incl(i(0)), nil},
		{"(Excl 0, Excl 15)", excl(i(0)), excl(i(15)), []btEntry{e10}},
		// A NULL bound is unbounded whatever Inclusive says.
		{"NULL bounds, both Inclusive", index.Bound{Value: value.Null(), Inclusive: true}, index.Bound{Value: value.Null(), Inclusive: true}, []btEntry{e10, e20a, e20b, e30}},
		{"(NULL Incl, Excl 20)", index.Bound{Value: value.Null(), Inclusive: true}, excl(i(20)), []btEntry{e10}},
	}
	for _, c := range cases {
		btExpect(t, btScan(t, p, tr, c.lo, c.hi), c.want, c.name)
	}
}

func TestBTreeBoundsOnEmptyTree(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	btExpect(t, btScan(t, p, tr, incl(value.Int(0)), incl(value.Int(10))), nil, "[0, 10] on empty tree")
	btExpect(t, btScan(t, p, tr, excl(value.Int(0)), unb), nil, "(0, …) on empty tree")
	btExpect(t, btScan(t, p, tr, unb, unb), nil, "full scan on empty tree")
}

// Bounds compare values only: a run of equal values spanning many leaves is
// returned from its first entry to its last, whatever the separators hold.
func TestBTreeBoundsOverDuplicatesSpanningLeaves(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	rng := btRand(47_300)
	var model []btEntry
	for i := 0; i < 1500; i++ {
		model = append(model, btEntry{value.Int(20), btRID(i * 7)})
	}
	for i := 0; i < 500; i++ {
		model = append(model, btEntry{value.Int(10), btRID(i)}, btEntry{value.Int(30), btRID(i)})
		model = append(model, btEntry{value.Int(int64(i)), btRID(5000 + i)})
	}
	rng.Shuffle(len(model), func(i, j int) { model[i], model[j] = model[j], model[i] })
	for _, e := range model {
		btInsert(t, p, tr, e.v, e.r)
	}
	if s := btShape(t, p, tr, len(model)); len(s) < 2 {
		t.Fatalf("Shape %v: want several leaves", s)
	}
	want := btSorted(model)
	i := value.Int
	for _, b := range []struct {
		name   string
		lo, hi index.Bound
	}{
		{"[Incl 20, Incl 20]", incl(i(20)), incl(i(20))},
		{"(Excl 20, unbounded)", excl(i(20)), unb},
		{"(unbounded, Excl 20)", unb, excl(i(20))},
		{"(unbounded, Incl 20]", unb, incl(i(20))},
		{"[Incl 20, unbounded)", incl(i(20)), unb},
		{"(Excl 10, Excl 30)", excl(i(10)), excl(i(30))},
		{"[Incl 10, Incl 10]", incl(i(10)), incl(i(10))},
		{"[Incl 30, Incl 30]", incl(i(30)), incl(i(30))},
		{"(Excl 19, Excl 21)", excl(i(19)), excl(i(21))},
		{"[Incl 499, Incl 499]", incl(i(499)), incl(i(499))},
		{"(Excl 499, unbounded)", excl(i(499)), unb},
	} {
		w := btSlice(want, b.lo, b.hi)
		btExpect(t, btScan(t, p, tr, b.lo, b.hi), w, b.name)
	}
}

// --- acceptance 4: misuse ---------------------------------------------------

func TestBTreeNewBTreeKinds(t *testing.T) {
	for _, k := range []value.Kind{value.KindNull, value.Kind(9), value.Kind(-1)} {
		p := storage.NewMemPool()
		tr, err := index.NewBTree(p, k)
		btPinned0(t, p, "failing NewBTree")
		if !btIsExec(err) {
			t.Fatalf("NewBTree(%v): (%v, %v), want *dberr.ExecError", k, tr, err)
		}
	}
	for _, k := range []value.Kind{value.KindInt, value.KindText, value.KindBool} {
		p := storage.NewMemPool()
		tr := btNew(t, p, k)
		btExpect(t, btAll(t, p, tr), nil, fmt.Sprintf("new %v tree", k))
	}
}

func TestBTreeMisuseChangesNothing(t *testing.T) {
	type misuse struct {
		key  value.Value
		why  string
		scan bool // a Scan bound rather than an Insert key
	}
	kinds := []struct {
		kind  value.Kind
		key   func(i int) value.Value
		wrong []value.Value
	}{
		{value.KindInt, func(i int) value.Value { return value.Int(int64(i%700) - 350) },
			[]value.Value{value.Text("5"), value.Text(""), value.Bool(true), value.Bool(false), {Kind: value.Kind(9), I: 5}}},
		{value.KindText, func(i int) value.Value { return value.Text(fmt.Sprintf("k%05d", i%700)) },
			[]value.Value{value.Int(5), value.Int(0), value.Bool(true), {Kind: value.Kind(9), S: "k00005"}}},
		{value.KindBool, func(i int) value.Value { return value.Bool(i%3 == 0) },
			[]value.Value{value.Int(1), value.Text("true"), {Kind: value.Kind(9), B: true}}},
	}
	for _, k := range kinds {
		for _, n := range []int{0, 1, 5, 3000} {
			p := storage.NewMemPool()
			tr := btNew(t, p, k.kind)
			for i := 0; i < n; i++ {
				btInsert(t, p, tr, k.key(i), btRID(i))
			}
			before := btSnapshot(t, p, tr, n)
			ctx := fmt.Sprintf("%v tree of %d", k.kind, n)

			btInsertFails(t, p, tr, value.Null(), btRID(n+1), ctx+": NULL key")
			btInsertFails(t, p, tr, value.Value{Kind: value.KindNull, I: 5, S: "x"}, btRID(n+1), ctx+": NULL key with stray fields")
			var ms []misuse
			for _, w := range k.wrong {
				ms = append(ms, misuse{w, fmt.Sprintf("%s: key of kind %v", ctx, w.Kind), false})
				ms = append(ms, misuse{w, fmt.Sprintf("%s: bound of kind %v", ctx, w.Kind), true})
			}
			for _, m := range ms {
				if !m.scan {
					btInsertFails(t, p, tr, m.key, btRID(n+2), m.why)
					continue
				}
				btScanFails(t, p, tr, incl(m.key), unb, m.why+" (lo)")
				btScanFails(t, p, tr, unb, excl(m.key), m.why+" (hi)")
				btScanFails(t, p, tr, excl(m.key), incl(m.key), m.why+" (both)")
				btScanFails(t, p, tr, incl(k.key(0)), incl(m.key), m.why+" (hi, lo valid)")
				btScanFails(t, p, tr, excl(m.key), incl(k.key(0)), m.why+" (lo, hi valid)")
			}
			// Every held entry, inserted again.
			for i := 0; i < n; i++ {
				btInsertFails(t, p, tr, k.key(i), btRID(i), fmt.Sprintf("%s: held entry %d", ctx, i))
			}
			btUnchanged(t, p, tr, before, ctx+": misuse")
		}
	}
}

func TestBTreeDuplicateEntryFailsInManyLevelTree(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	rng := btRand(47_400)
	var model []btEntry
	for i := 0; i < 30000; i++ {
		model = append(model, btEntry{value.Int(int64(rng.IntN(5000))), btRID(i)})
	}
	for _, e := range model {
		btInsert(t, p, tr, e.v, e.r)
	}
	before := btSnapshot(t, p, tr, len(model))
	if len(before.shape) < 2 {
		t.Fatalf("Shape %v: want several leaves", btShort(before.shape))
	}
	for i := 0; i < len(model); i += 3 {
		btInsertFails(t, p, tr, model[i].v, model[i].r, fmt.Sprintf("held entry %d", i))
	}
	btUnchanged(t, p, tr, before, "inserting held entries")
	// The same value with a new RID is a new entry.
	btInsert(t, p, tr, model[0].v, btRID(30000))
	want := btSorted(append(model, btEntry{model[0].v, btRID(30000)}))
	btExpect(t, btAll(t, p, tr), want, "after a new RID under a held value")
}

func TestBTreeSameValueNewRIDIsNotDuplicate(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	btInsert(t, p, tr, value.Int(7), storage.RID{Page: 1, Slot: 2})
	btInsert(t, p, tr, value.Int(7), storage.RID{Page: 2, Slot: 1})
	btInsert(t, p, tr, value.Int(7), storage.RID{Page: 1, Slot: 3})
	btInsert(t, p, tr, value.Int(8), storage.RID{Page: 1, Slot: 2})
	btInsertFails(t, p, tr, value.Int(7), storage.RID{Page: 2, Slot: 1}, "held entry")
	want := []btEntry{
		{value.Int(7), storage.RID{Page: 1, Slot: 2}},
		{value.Int(7), storage.RID{Page: 1, Slot: 3}},
		{value.Int(7), storage.RID{Page: 2, Slot: 1}},
		{value.Int(8), storage.RID{Page: 1, Slot: 2}},
	}
	btExpect(t, btAll(t, p, tr), want, "full Scan")
}

// --- acceptance 5: key size -------------------------------------------------

func TestBTreeMaxKeySize(t *testing.T) {
	if index.MaxKeySize != 1312 {
		t.Fatalf("MaxKeySize = %d, want 1312", index.MaxKeySize)
	}
}

func TestBTreeKeySize(t *testing.T) {
	cases := []struct {
		v    value.Value
		want int
	}{
		{value.Int(0), 8},
		{value.Int(math.MinInt64), 8},
		{value.Int(math.MaxInt64), 8},
		{value.Value{Kind: value.KindInt, I: 3, S: "abcdefghijkl"}, 8},
		{value.Bool(false), 1},
		{value.Bool(true), 1},
		{value.Value{Kind: value.KindBool, B: true, S: "abc"}, 1},
		{value.Text(""), 0},
		{value.Text("é"), 2},
		{value.Text("a"), 1},
		{value.Text("hello"), 5},
		{value.Text(strings.Repeat("é", 656)), 1312},
		{value.Text(strings.Repeat("x", 1313)), 1313},
		{value.Text(strings.Repeat("x", 100000)), 100000},
		{value.Value{Kind: value.KindText, S: "abc", I: 99}, 3},
		{value.Null(), 0},
		{value.Value{Kind: value.KindNull, S: "abc", I: 7}, 0},
	}
	for _, c := range cases {
		if got := index.KeySize(c.v); got != c.want {
			t.Fatalf("KeySize(%v kind, %d-byte S) = %d, want %d", c.v.Kind, len(c.v.S), got, c.want)
		}
	}
}

// btPattern returns a TEXT value of n bytes whose every byte depends on its
// position and on tag, so truncation or mixing shows.
func btPattern(n int, tag byte) value.Value {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*31+i/251) ^ tag
	}
	if n > 0 {
		b[0] = tag
	}
	return value.Text(string(b))
}

func TestBTreeLargestKeysReturnedWhole(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindText)
	model := []btEntry{
		{btPattern(1311, 'b'), btRID(1)},
		{btPattern(1312, 'a'), btRID(2)},
		{btPattern(1312, 'c'), btRID(3)},
		{value.Text(strings.Repeat("é", 656)), btRID(4)},
		{btPattern(1311, 'a'), btRID(5)},
	}
	for _, e := range model {
		btInsert(t, p, tr, e.v, e.r)
	}
	got := btAll(t, p, tr)
	want := btSorted(model)
	btExpect(t, got, want, "full Scan")
	for i := range got {
		if got[i].v.S != want[i].v.S || len(got[i].v.S) != len(want[i].v.S) {
			t.Fatalf("entry %d: %d bytes returned, want %d bytes exactly", i, len(got[i].v.S), len(want[i].v.S))
		}
	}
	btExpect(t, btScan(t, p, tr, incl(btPattern(1312, 'c')), incl(btPattern(1312, 'c'))), []btEntry{model[2]}, "[Incl big c, Incl big c]")
	btShape(t, p, tr, len(model))
}

func TestBTreeOversizedKeyFails(t *testing.T) {
	for _, n := range []int{0, 2, 3, 4, 50} {
		p := storage.NewMemPool()
		tr := btNew(t, p, value.KindText)
		for i := 0; i < n; i++ {
			btInsert(t, p, tr, btPattern(1312, byte('a'+i%26)), btRID(i))
		}
		before := btSnapshot(t, p, tr, n)
		for _, c := range []struct {
			v   value.Value
			msg string
		}{
			{value.Text(strings.Repeat("x", 1313)), "exec error: index key size 1313 exceeds maximum 1312"},
			{value.Text(strings.Repeat("y", 100000)), "exec error: index key size 100000 exceeds maximum 1312"},
			{value.Text(strings.Repeat("é", 657)), "exec error: index key size 1314 exceeds maximum 1312"},
		} {
			err := btInsertFails(t, p, tr, c.v, btRID(9999), fmt.Sprintf("%d-byte key", len(c.v.S)))
			if err.Error() != c.msg {
				t.Fatalf("Insert of a %d-byte key: Error() = %q, want %q", len(c.v.S), err.Error(), c.msg)
			}
		}
		btUnchanged(t, p, tr, before, "oversized keys")
		// The limit itself is accepted.
		btInsert(t, p, tr, btPattern(1312, '~'), btRID(n))
		btShape(t, p, tr, n+1)
	}
}

// --- acceptance 6: new tree, and the 1312-byte split ------------------------

func TestBTreeNewTreeShape(t *testing.T) {
	for _, k := range []value.Kind{value.KindInt, value.KindText, value.KindBool} {
		p := storage.NewMemPool()
		tr := btNew(t, p, k)
		s := btShape(t, p, tr, 0)
		if !btEqualShape(s, [][]int{{0}}) {
			t.Fatalf("new %v tree: Shape = %v, want [[0]]", k, s)
		}
		btExpect(t, btAll(t, p, tr), nil, "new tree full Scan")
	}
}

func TestBTreeFourLargestKeysSplit(t *testing.T) {
	orders := [][]byte{{'a', 'b', 'c', 'd'}, {'d', 'c', 'b', 'a'}, {'b', 'd', 'a', 'c'}, {'c', 'a', 'd', 'b'}}
	for _, ord := range orders {
		p := storage.NewMemPool()
		tr := btNew(t, p, value.KindText)
		var model []btEntry
		for i, tag := range ord {
			e := btEntry{btPattern(1312, tag), btRID(int(tag))}
			btInsert(t, p, tr, e.v, e.r)
			model = append(model, e)
			s := btShape(t, p, tr, i+1)
			if i < 3 && !btEqualShape(s, [][]int{{i + 1}}) {
				t.Fatalf("order %q: Shape after %d 1312-byte keys = %v, want [[%d]]", ord, i+1, s, i+1)
			}
			if i == 3 && !btEqualShape(s, [][]int{{2}, {2, 2}}) {
				t.Fatalf("order %q: Shape after four 1312-byte keys = %v, want [[2] [2 2]]", ord, s)
			}
		}
		btExpect(t, btAll(t, p, tr), btSorted(model), fmt.Sprintf("order %q: full Scan", ord))
		// Each half by itself, through the bounds.
		w := btSorted(model)
		btExpect(t, btScan(t, p, tr, unb, excl(w[2].v)), w[:2], "lower half")
		btExpect(t, btScan(t, p, tr, incl(w[2].v), unb), w[2:], "upper half")
		btExpect(t, btScan(t, p, tr, excl(w[1].v), excl(w[3].v)), w[2:3], "across the split")
	}
}

// --- acceptance 7: capacities -----------------------------------------------

type btSized struct {
	name  string
	kind  value.Kind
	size  int
	key   func(i int) value.Value // distinct-or-not keys of one size
	floor int                     // ⌊4032 / (s + 16)⌋
}

func btSizes() []btSized {
	return []btSized{
		{"INTEGER", value.KindInt, 8, func(i int) value.Value { return value.Int(int64(i)*1_000_003 - 1<<40) }, 168},
		{"TEXT 100", value.KindText, 100, func(i int) value.Value { return btFixedText(100, i) }, 34},
		{"TEXT 0", value.KindText, 0, func(int) value.Value { return value.Text("") }, 252},
		{"BOOLEAN", value.KindBool, 1, func(i int) value.Value { return value.Bool(i%2 == 1) }, 237},
		{"TEXT 7", value.KindText, 7, func(i int) value.Value { return btFixedText(7, i) }, 175},
		{"TEXT 600", value.KindText, 600, func(i int) value.Value { return btFixedText(600, i) }, 6},
		{"TEXT 1000", value.KindText, 1000, func(i int) value.Value { return btFixedText(1000, i) }, 3},
		{"TEXT 1312", value.KindText, 1312, func(i int) value.Value { return btFixedText(1312, i) }, 3},
	}
}

func TestBTreeLeafCapacityAndSplit(t *testing.T) {
	for _, sz := range btSizes() {
		for _, order := range []string{"ascending", "descending", "random"} {
			if f := sz.floor; f != 4032/(sz.size+16) {
				t.Fatalf("%s: test floor %d, want %d", sz.name, f, 4032/(sz.size+16))
			}
			p := storage.NewMemPool()
			tr := btNew(t, p, sz.kind)
			const limit = 2000
			perm := make([]int, limit)
			for i := range perm {
				switch order {
				case "ascending":
					perm[i] = i
				case "descending":
					perm[i] = limit - 1 - i
				default:
					perm[i] = i
				}
			}
			if order == "random" {
				btRand(47_700+uint64(sz.size)).Shuffle(limit, func(i, j int) { perm[i], perm[j] = perm[j], perm[i] })
			}
			var model []btEntry
			split := false
			for n, i := range perm {
				e := btEntry{sz.key(i), btRID(i)}
				if index.KeySize(e.v) != sz.size {
					t.Fatalf("%s: key of size %d", sz.name, index.KeySize(e.v))
				}
				btInsert(t, p, tr, e.v, e.r)
				model = append(model, e)
				s := btShape(t, p, tr, n+1)
				if len(s) == 1 {
					if s[0][0] != n+1 {
						t.Fatalf("%s %s: Shape %v after %d inserts", sz.name, order, s, n+1)
					}
					continue
				}
				c := n // the leaf held C = n entries before this insert
				if c < sz.floor {
					t.Fatalf("%s %s: the tree grew to two levels at insert %d, so C = %d, below the floor %d", sz.name, order, n+1, c, sz.floor)
				}
				if len(s) != 2 || len(s[1]) != 2 || s[0][0] != 2 {
					t.Fatalf("%s %s: Shape after the leaf's first split = %v, want [[2] [a b]]", sz.name, order, s)
				}
				a, b := s[1][0], s[1][1]
				if a+b != c+1 || a-b > 1 || b-a > 1 {
					t.Fatalf("%s %s: first split gives [%d %d] from C+1 = %d entries; want halves differing by at most one", sz.name, order, a, b, c+1)
				}
				split = true
				break
			}
			if !split {
				t.Fatalf("%s %s: still one leaf after %d inserts", sz.name, order, limit)
			}
			btExpect(t, btAll(t, p, tr), btSorted(model), sz.name+" "+order+": full Scan after the split")
		}
	}
}

func TestBTreeInnerCapacityAscending(t *testing.T) {
	cases := []struct {
		name      string
		kind      value.Kind
		key       func(i int) value.Value
		minRoot   int // ⌊4032 / (s + 20)⌋ + 1 children
		stepEvery int // Shape every stepEvery inserts once two levels exist
	}{
		{"INTEGER", value.KindInt, func(i int) value.Value { return value.Int(int64(i) - 50_000) }, 145, 8},
		{"TEXT 100", value.KindText, func(i int) value.Value { return btFixedText(100, i) }, 34, 1},
		{"TEXT 1312", value.KindText, func(i int) value.Value { return btFixedText(1312, i) }, 4, 1},
	}
	for _, cs := range cases {
		p := storage.NewMemPool()
		tr := btNew(t, p, cs.kind)
		maxRoot := 0
		c := 0
		var model []btEntry
		grew := false
		for i := 0; i < 400_000; i++ {
			e := btEntry{cs.key(i), btRID(i)}
			btInsert(t, p, tr, e.v, e.r)
			model = append(model, e)
			if c > 0 && i%cs.stepEvery != 0 {
				continue
			}
			s := btShape(t, p, tr, i+1)
			switch len(s) {
			case 1:
				continue
			case 2:
				if c == 0 {
					c = i // the leaf's capacity, found at the first split
				}
				btFill(t, s, c, maxRoot, c)
				if s[0][0] > maxRoot {
					maxRoot = s[0][0]
				}
				continue
			}
			if maxRoot < cs.minRoot {
				t.Fatalf("%s: a third level grew when the root had at most %d children, want at least %d", cs.name, maxRoot, cs.minRoot)
			}
			if len(s) != 3 || len(s[1]) != 2 || s[0][0] != 2 {
				t.Fatalf("%s: Shape on growing a third level = %v, want [[2] [a b] …]", cs.name, btShort(s))
			}
			a, b := s[1][0], s[1][1]
			if a+b != maxRoot+1 || a-b > 1 || b-a > 1 {
				t.Fatalf("%s: root of Ci = %d children split into [%d %d]; want halves of Ci+1 differing by at most one", cs.name, maxRoot, a, b)
			}
			btFill(t, s, c, maxRoot, c)
			grew = true
			break
		}
		if !grew {
			t.Fatalf("%s: never grew a third level", cs.name)
		}
		btExpect(t, btAll(t, p, tr), model, cs.name+": full Scan (ascending inserts)")
	}
}

// --- acceptance 8: 100000 INTEGER entries, three orders ---------------------

func TestBTreeHundredThousandInts(t *testing.T) {
	const n = 100_000
	for _, order := range []string{"ascending", "descending", "random"} {
		t.Run(order, func(t *testing.T) {
			p := storage.NewMemPool()
			tr := btNew(t, p, value.KindInt)
			entries := make([]btEntry, n)
			for i := range entries {
				entries[i] = btEntry{value.Int(int64(i)*3 - 150_000), btRID(i)}
			}
			switch order {
			case "descending":
				for i, j := 0, n-1; i < j; i, j = i+1, j-1 {
					entries[i], entries[j] = entries[j], entries[i]
				}
			case "random":
				rng := btRand(47_800)
				// Pairs of equal values with different RIDs, too.
				for i := range entries {
					entries[i].v = value.Int(int64(i/2) - 25_000)
				}
				rng.Shuffle(n, func(i, j int) { entries[i], entries[j] = entries[j], entries[i] })
			}
			c, ci := 0, 0
			var s [][]int
			for i, e := range entries {
				btInsert(t, p, tr, e.v, e.r)
				if i >= 2000 && (i+1)%1000 != 0 {
					continue
				}
				s = btShape(t, p, tr, i+1)
				if len(s) == 1 {
					continue
				}
				if c == 0 {
					c = i // leaf capacity: entries before the first split
				}
				for l := 0; l < len(s)-1; l++ {
					for _, k := range s[l] {
						if k > ci {
							ci = k
						}
					}
				}
				btFill(t, s, c, ci, c)
			}
			if c == 0 || c >= 2000 {
				t.Fatalf("leaf capacity not found in the first 2000 inserts (C = %d)", c)
			}
			s = btShape(t, p, tr, n)
			if len(s) < 3 {
				t.Fatalf("Shape after %d inserts has %d levels, want at least 3: %v", n, len(s), btShort(s))
			}
			btFill(t, s, c, ci, c)
			btExpect(t, btAll(t, p, tr), btSorted(entries), "full Scan")
			// A few range scans across the whole tree.
			want := btSorted(entries)
			rng := btRand(47_801)
			for k := 0; k < 20; k++ {
				lo := incl(value.Int(int64(rng.IntN(300_000)) - 150_000))
				hi := excl(value.Int(lo.Value.I + int64(rng.IntN(20_000))))
				btExpect(t, btScan(t, p, tr, lo, hi), btSlice(want, lo, hi), fmt.Sprintf("range %d", k))
			}
		})
	}
}

// --- acceptance 9: 5000 random TEXT keys of 0–1312 bytes --------------------

func btRandText(rng *rand.Rand) string {
	alphabet := []byte{0x00, 'a', 'b', 0xc3, 0xa9, 0xff}
	var n int
	switch rng.IntN(4) {
	case 0:
		n = rng.IntN(5)
	case 1:
		n = 1300 + rng.IntN(13) // near the limit, up to 1312
	default:
		n = rng.IntN(1313)
	}
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[rng.IntN(len(alphabet))]
	}
	if n > 8 && rng.IntN(3) == 0 {
		copy(b, "aaaaaaaa") // shared prefixes
	}
	return string(b)
}

func btRandBound(rng *rand.Rand, values []string) index.Bound {
	switch rng.IntN(6) {
	case 0:
		return index.Bound{Value: value.Null(), Inclusive: rng.IntN(2) == 0}
	case 1, 2:
		return index.Bound{Value: value.Text(btRandText(rng)), Inclusive: rng.IntN(2) == 0}
	}
	return index.Bound{Value: value.Text(values[rng.IntN(len(values))]), Inclusive: rng.IntN(2) == 0}
}

func TestBTreeRandomTextKeys(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindText)
	rng := btRand(47_900)
	var distinct []string
	for i := 0; i < 3500; i++ {
		distinct = append(distinct, btRandText(rng))
	}
	seen := map[string]map[storage.RID]bool{}
	var model []btEntry
	for len(model) < 5000 {
		k := distinct[rng.IntN(len(distinct))]
		r := storage.RID{Page: storage.PageID(rng.UintN(40)), Slot: storage.SlotID(rng.UintN(500))}
		if seen[k] == nil {
			seen[k] = map[storage.RID]bool{}
		}
		if seen[k][r] {
			continue
		}
		seen[k][r] = true
		model = append(model, btEntry{value.Text(k), r})
		btInsert(t, p, tr, value.Text(k), r)
		if len(model)%250 == 0 {
			btShape(t, p, tr, len(model))
		}
	}
	btShape(t, p, tr, len(model))
	want := btSorted(model)
	got := btAll(t, p, tr)
	btExpect(t, got, want, "full Scan")
	for i := range got {
		if got[i].v.S != want[i].v.S {
			t.Fatalf("entry %d: TEXT not returned whole", i)
		}
	}
	for k := 0; k < 300; k++ {
		lo, hi := btRandBound(rng, distinct), btRandBound(rng, distinct)
		btExpect(t, btScan(t, p, tr, lo, hi), btSlice(want, lo, hi), fmt.Sprintf("range scan %d", k))
	}
}

// --- acceptance 10: pins and the cursor's lifecycle -------------------------

func TestBTreeCursorLifecycle(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	var model []btEntry
	for i := 0; i < 5000; i++ {
		e := btEntry{value.Int(int64(i)), btRID(i)}
		btInsert(t, p, tr, e.v, e.r)
		model = append(model, e)
	}
	if s := btShape(t, p, tr, len(model)); len(s) < 2 {
		t.Fatalf("Shape %v: want several leaves", s)
	}

	// Closed straight away.
	c, err := tr.Scan(unb, unb)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	c.Close()
	btPinned0(t, p, "Close before any Next")
	if v, r, ok, err := c.Next(); ok || err != nil {
		t.Fatalf("Next after Close = (%v, %v, %v, %v), want ok == false and nil", v, r, ok, err)
	}
	c.Close()
	btPinned0(t, p, "second Close")

	// Closed part-way, in the first leaf and in a later one.
	for _, stop := range []int{1, 3, 1000, 4999} {
		c, err := tr.Scan(unb, unb)
		if err != nil {
			t.Fatalf("Scan: %v", err)
		}
		for k := 0; k < stop; k++ {
			v, r, ok, err := c.Next()
			if !ok || err != nil || !btSameValue(v, model[k].v) || r != model[k].r {
				t.Fatalf("Next %d = (%v, %v, %v, %v), want %v", k, v, r, ok, err, model[k])
			}
		}
		c.Close()
		btPinned0(t, p, fmt.Sprintf("Close after %d Nexts", stop))
		for k := 0; k < 2; k++ {
			if v, r, ok, err := c.Next(); ok || err != nil {
				t.Fatalf("Next after Close (stopped at %d) = (%v, %v, %v, %v), want ok == false and nil", stop, v, r, ok, err)
			}
		}
		c.Close()
		btPinned0(t, p, "second Close")
	}

	// A range that ends inside a leaf, and one that ends at the last entry:
	// the end is the end, without Close.
	for _, hi := range []index.Bound{excl(value.Int(1234)), incl(value.Int(4999)), incl(value.Int(0)), excl(value.Int(0))} {
		btExpect(t, btScan(t, p, tr, unb, hi), btSlice(model, unb, hi), fmt.Sprintf("(unbounded, %v)", hi))
	}
	// A range starting past the end.
	btExpect(t, btScan(t, p, tr, excl(value.Int(4999)), unb), nil, "(Excl 4999, unbounded)")

	// Several open cursors at once.
	var cs []*index.Cursor
	for k := 0; k < 5; k++ {
		c, err := tr.Scan(incl(value.Int(int64(k*1000))), unb)
		if err != nil {
			t.Fatalf("Scan: %v", err)
		}
		if v, _, ok, err := c.Next(); !ok || err != nil || v.I != int64(k*1000) {
			t.Fatalf("cursor %d first Next = (%v, %v, %v)", k, v, ok, err)
		}
		cs = append(cs, c)
	}
	for _, c := range cs {
		c.Close()
	}
	btPinned0(t, p, "closing five open cursors")
}

func TestBTreeCursorOnEmptyTree(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindText)
	c, err := tr.Scan(unb, unb)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	btExpect(t, btDrain(t, p, c, "empty tree"), nil, "empty tree")
}

// --- acceptance 11: pages, file ids, sharing a pool, a dropped file ---------

func TestBTreeFileIDs(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	if tr.File() != 0 {
		t.Fatalf("first NewBTree on a new pool: File() = %d, want 0", tr.File())
	}
	hp, err := storage.NewHeap(p)
	if err != nil {
		t.Fatalf("NewHeap: %v", err)
	}
	if hp.File() != 1 {
		t.Fatalf("NewHeap after NewBTree: File() = %d, want 1", hp.File())
	}
	tr2 := btNew(t, p, value.KindText)
	if tr2.File() != 2 {
		t.Fatalf("NewBTree after NewHeap: File() = %d, want 2", tr2.File())
	}
}

func TestBTreesAndHeapShareAPool(t *testing.T) {
	p := storage.NewMemPool()
	a := btNew(t, p, value.KindInt)
	hp, err := storage.NewHeap(p)
	if err != nil {
		t.Fatalf("NewHeap: %v", err)
	}
	b := btNew(t, p, value.KindInt)
	cols := []value.Kind{value.KindInt, value.KindText}
	for i := 0; i < 300; i++ {
		if _, err := hp.Insert(cols, []value.Value{value.Int(int64(i)), value.Text(fmt.Sprintf("row %03d %0100d", i, i))}); err != nil {
			t.Fatalf("heap Insert: %v", err)
		}
	}
	before := heapScan(t, p, hp, cols)

	var ma, mb []btEntry
	rng := btRand(47_1100)
	for i := 0; i < 4000; i++ {
		// Interleaved, with the same values in both and some RIDs shared.
		ea := btEntry{value.Int(int64(rng.IntN(1500))), btRID(i)}
		btInsert(t, p, a, ea.v, ea.r)
		ma = append(ma, ea)
		if i%3 != 0 {
			eb := btEntry{value.Int(int64(rng.IntN(1500))), btRID(i)}
			btInsert(t, p, b, eb.v, eb.r)
			mb = append(mb, eb)
		}
	}
	btExpect(t, btAll(t, p, a), btSorted(ma), "tree a")
	btExpect(t, btAll(t, p, b), btSorted(mb), "tree b")
	btShape(t, p, a, len(ma))
	btShape(t, p, b, len(mb))

	after := heapScan(t, p, hp, cols)
	if len(after) != len(before) {
		t.Fatalf("heap scan: %d rows after tree inserts, want %d", len(after), len(before))
	}
	for i := range before {
		if after[i].rid != before[i].rid || len(after[i].row) != 2 ||
			after[i].row[0] != before[i].row[0] || after[i].row[1] != before[i].row[1] {
			t.Fatalf("heap scan row %d: %v %v, want %v %v", i, after[i].rid, after[i].row, before[i].rid, before[i].row)
		}
	}
}

func TestBTreeDroppedFileFails(t *testing.T) {
	for _, n := range []int{0, 1, 3000} {
		p := storage.NewMemPool()
		tr := btNew(t, p, value.KindInt)
		keep := btNew(t, p, value.KindInt)
		for i := 0; i < n; i++ {
			btInsert(t, p, tr, value.Int(int64(i)), btRID(i))
		}
		btInsert(t, p, keep, value.Int(5), btRID(5))
		if err := p.DropFile(tr.File()); err != nil {
			t.Fatalf("DropFile: %v", err)
		}
		btInsertFails(t, p, tr, value.Int(-1), btRID(0), fmt.Sprintf("tree of %d after DropFile", n))
		btScanFails(t, p, tr, unb, unb, "full Scan after DropFile")
		btScanFails(t, p, tr, incl(value.Int(1)), incl(value.Int(2)), "range Scan after DropFile")
		s, err := tr.Shape()
		btPinned0(t, p, "Shape after DropFile")
		if !btIsExec(err) {
			t.Fatalf("Shape after DropFile (%d entries): (%v, %v), want *dberr.ExecError", n, s, err)
		}
		btExpect(t, btAll(t, p, keep), []btEntry{{value.Int(5), btRID(5)}}, "the other tree")
	}
}

// --- acceptance 12: concurrent scans ----------------------------------------

func btCollect(tr *index.BTree, lo, hi index.Bound) ([]btEntry, error) {
	c, err := tr.Scan(lo, hi)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	var out []btEntry
	for {
		v, r, ok, err := c.Next()
		if err != nil {
			return nil, err
		}
		if !ok {
			return out, nil
		}
		out = append(out, btEntry{v, r})
	}
}

func btDiff(got, want []btEntry) string {
	if len(got) != len(want) {
		return fmt.Sprintf("%d entries, want %d", len(got), len(want))
	}
	for i := range got {
		if !btSameValue(got[i].v, want[i].v) || got[i].r != want[i].r {
			return fmt.Sprintf("entry %d = %v, want %v", i, got[i], want[i])
		}
	}
	return ""
}

func TestBTreeConcurrentScans(t *testing.T) {
	const n = 20000
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	rng := btRand(47_1200)
	var model []btEntry
	for i := 0; i < n; i++ {
		e := btEntry{value.Int(int64(rng.IntN(8000))), btRID(i)}
		model = append(model, e)
	}
	for _, e := range model {
		btInsert(t, p, tr, e.v, e.r)
	}
	want := btSorted(model)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			r := btRand(47_1201 + uint64(g))
			for k := 0; k < 12; k++ {
				var lo, hi index.Bound
				if k%4 != 0 {
					lo = index.Bound{Value: value.Int(int64(r.IntN(8200)) - 100), Inclusive: r.IntN(2) == 0}
					hi = index.Bound{Value: value.Int(lo.Value.I + int64(r.IntN(3000))), Inclusive: r.IntN(2) == 0}
				}
				got, err := btCollect(tr, lo, hi)
				if err != nil {
					t.Errorf("goroutine %d scan %d: %v", g, k, err)
					return
				}
				if d := btDiff(got, btSlice(want, lo, hi)); d != "" {
					t.Errorf("goroutine %d scan %d (%v, %v): %s", g, k, lo, hi, d)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	btPinned0(t, p, "concurrent scans")
}
