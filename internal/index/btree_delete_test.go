package index_test

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"testing"

	"lusql/internal/index"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 48: B+ tree delete with merge and redistribution
// (D-36, D-34, D-35, D-37, D-26, D-46).
//
// C, Ci, Shape and "consistent" are Step 47's definitions. Results are never
// sorted (D-45): every Scan is compared, in the order it returned, against
// the test's own model sorted by value.Compare, then RID Page, then Slot.
//
// Pages freed by merges can't leave the file, so after deletes a tree has
// fewer nodes than pages; every Shape check in this file (bdTrack.shape)
// bounds NumPages by the most nodes Shape has shown in that test plus 1.

// --- helpers ----------------------------------------------------------------

func bdDelete(t *testing.T, p *storage.Pool, tr *index.BTree, v value.Value, r storage.RID) {
	t.Helper()
	if err := tr.Delete(v, r); err != nil {
		t.Fatalf("Delete%v: %v", btEntry{v, r}, err)
	}
	btPinned0(t, p, fmt.Sprintf("Delete%v", btEntry{v, r}))
}

// bdDeleteFails checks that Delete returns a *dberr.ExecError and leaves no
// pin.
func bdDeleteFails(t *testing.T, p *storage.Pool, tr *index.BTree, v value.Value, r storage.RID, why string) {
	t.Helper()
	err := tr.Delete(v, r)
	btPinned0(t, p, "failing Delete ("+why+")")
	if !btIsExec(err) {
		t.Fatalf("Delete%v (%s): err = %v (%T), want *dberr.ExecError", btEntry{v, r}, why, err, err)
	}
}

// bdTrack checks Shape for one test: the level sums, at least 2 children per
// inner node, n entries in the leaves, and NumPages(File()) at most the most
// nodes Shape has shown so far plus 1. With c > 0 (keys of one size) it also
// checks the minimum fill ⌊c/2⌋ / ⌊ci/2⌋ and that no leaf holds more than c;
// with nonEmpty, that no node but the root is empty (keys of mixed sizes).
type bdTrack struct {
	c, ci    int
	nonEmpty bool
	maxNodes int
	pages    int // NumPages when grew last looked
}

// grew reports whether NumPages(File()) has grown since its last call.
func (k *bdTrack) grew(t *testing.T, p *storage.Pool, tr *index.BTree) bool {
	t.Helper()
	n, err := p.NumPages(tr.File())
	if err != nil {
		t.Fatalf("NumPages: %v", err)
	}
	g := n > k.pages
	k.pages = n
	return g
}

func (k *bdTrack) shape(t *testing.T, p *storage.Pool, tr *index.BTree, n int) [][]int {
	t.Helper()
	shape, err := tr.Shape()
	btPinned0(t, p, "Shape")
	if err != nil {
		t.Fatalf("Shape: %v", err)
	}
	if len(shape) == 0 || len(shape[0]) != 1 {
		t.Fatalf("Shape = %v: level 0 must hold exactly the root", btShort(shape))
	}
	for i, l := range shape {
		if len(l) == 0 {
			t.Fatalf("Shape = %v: level %d is empty", btShort(shape), i)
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
	if len(shape) > 1 {
		for j, c := range shape[len(shape)-1] {
			if c == 0 {
				t.Fatalf("Shape %v: leaf %d is empty (only the root may be)", btShort(shape), j)
			}
		}
	}
	if k.c > 0 {
		for l := 0; l < len(shape)-1; l++ {
			for _, c := range shape[l] {
				if c > k.ci {
					k.ci = c // Ci is at least the most children shown
				}
			}
		}
		btFill(t, shape, k.c, k.ci, k.c)
	}
	if nodes := btNodes(shape); nodes > k.maxNodes {
		k.maxNodes = nodes
	}
	pages, err := p.NumPages(tr.File())
	if err != nil {
		t.Fatalf("NumPages: %v", err)
	}
	if pages > k.maxNodes+1 {
		t.Fatalf("NumPages = %d, but Shape has shown at most %d nodes in this test: want at most %d (freed pages are reused)", pages, k.maxNodes, k.maxNodes+1)
	}
	return shape
}

type bdCap struct{ c, ci int }

var bdCaps = map[string]bdCap{}

// bdCapacity finds C and Ci for keys of one size as Step 47 defines them,
// in a tree of its own: C is the entries a single leaf holds before the
// first split, Ci the most children the root shows before a third level
// grows, inserting the ascending entries (key(i), btRID(i)).
func bdCapacity(t *testing.T, name string, kind value.Kind, key func(i int) value.Value) (int, int) {
	t.Helper()
	if cp, ok := bdCaps[name]; ok {
		return cp.c, cp.ci
	}
	p := storage.NewMemPool()
	tr := btNew(t, p, kind)
	c, ci := 0, 0
	for i := 0; i < 1_000_000; i++ {
		btInsert(t, p, tr, key(i), btRID(i))
		if c > 0 && i%4 != 0 {
			continue
		}
		s, err := tr.Shape()
		if err != nil {
			t.Fatalf("%s capacity: Shape: %v", name, err)
		}
		switch len(s) {
		case 1:
			continue
		case 2:
			if c == 0 {
				c = i
			}
			if s[0][0] > ci {
				ci = s[0][0]
			}
			continue
		}
		bdCaps[name] = bdCap{c, ci}
		return c, ci
	}
	t.Fatalf("%s capacity: no third level", name)
	return 0, 0
}

func bdIntKey(i int) value.Value { return value.Int(int64(i)) }

func bdIntCaps(t *testing.T) (int, int) {
	t.Helper()
	return bdCapacity(t, "INTEGER", value.KindInt, bdIntKey)
}

// bdRemove returns model without e (compared by value and RID).
func bdRemove(model []btEntry, e btEntry) []btEntry {
	out := make([]btEntry, 0, len(model))
	for _, m := range model {
		if !(btSameValue(m.v, e.v) && m.r == e.r) {
			out = append(out, m)
		}
	}
	return out
}

func bdHas(model []btEntry, e btEntry) bool {
	for _, m := range model {
		if btSameValue(m.v, e.v) && m.r == e.r {
			return true
		}
	}
	return false
}

// bdModel holds a set of entries with O(1) random choice.
type bdModel struct {
	held []btEntry
	pos  map[string]int
}

func bdKey(e btEntry) string {
	b := make([]byte, 0, 32+len(e.v.S))
	b = strconv.AppendInt(b, int64(e.v.Kind), 10)
	b = append(b, '|')
	b = strconv.AppendInt(b, e.v.I, 10)
	b = append(b, '|')
	b = strconv.AppendBool(b, e.v.B)
	b = append(b, '|')
	b = strconv.AppendUint(b, uint64(e.r.Page), 10)
	b = append(b, '|')
	b = strconv.AppendUint(b, uint64(e.r.Slot), 10)
	b = append(b, '|')
	return string(append(b, e.v.S...))
}

// bdSlice is btSlice by binary search: the entries of a sorted model within
// the bounds, in order.
func bdSlice(sorted []btEntry, lo, hi index.Bound) []btEntry {
	i := sort.Search(len(sorted), func(i int) bool {
		return lo.Value.Kind == value.KindNull || btIn(sorted[i].v, lo, index.Bound{})
	})
	j := sort.Search(len(sorted), func(j int) bool {
		return hi.Value.Kind != value.KindNull && !btIn(sorted[j].v, index.Bound{}, hi)
	})
	if j <= i {
		return nil
	}
	return sorted[i:j]
}

func newBDModel() *bdModel { return &bdModel{pos: map[string]int{}} }

func (m *bdModel) has(e btEntry) bool { _, ok := m.pos[bdKey(e)]; return ok }

func (m *bdModel) add(e btEntry) {
	m.pos[bdKey(e)] = len(m.held)
	m.held = append(m.held, e)
}

func (m *bdModel) remove(e btEntry) {
	k := bdKey(e)
	i := m.pos[k]
	last := m.held[len(m.held)-1]
	m.held[i] = last
	m.pos[bdKey(last)] = i
	m.held = m.held[:len(m.held)-1]
	delete(m.pos, k)
}

// --- acceptance 1: Delete removes exactly that entry ------------------------

func TestBTreeDeleteRemovesOnlyThatEntry(t *testing.T) {
	// One leaf: each special entry deleted from a fresh tree.
	specials := btIntSpecials()
	for i, e := range specials {
		p := storage.NewMemPool()
		tr := btNew(t, p, value.KindInt)
		for _, j := range btRand(48_100 + uint64(i)).Perm(len(specials)) {
			btInsert(t, p, tr, specials[j].v, specials[j].r)
		}
		bdDelete(t, p, tr, e.v, e.r)
		want := btSorted(bdRemove(specials, e))
		btExpect(t, btAll(t, p, tr), want, fmt.Sprintf("full Scan after Delete%v", e))
		var k bdTrack
		if s := k.shape(t, p, tr, len(want)); !btEqualShape(s, [][]int{{len(want)}}) {
			t.Fatalf("Shape after Delete%v = %v, want [[%d]]", e, s, len(want))
		}
		// The deleted entry is gone from a bounded Scan of its value, too.
		btExpect(t, btScan(t, p, tr, incl(e.v), incl(e.v)), btSlice(want, incl(e.v), incl(e.v)), fmt.Sprintf("Scan of %v after its Delete", e.v))
	}

	// D-37: deleting (30, {0,1}) leaves (30, {0,3}), and the other way round.
	for _, c := range []struct{ del, keep storage.RID }{
		{storage.RID{Page: 0, Slot: 1}, storage.RID{Page: 0, Slot: 3}},
		{storage.RID{Page: 0, Slot: 3}, storage.RID{Page: 0, Slot: 1}},
	} {
		p := storage.NewMemPool()
		tr := btNew(t, p, value.KindInt)
		btInsert(t, p, tr, value.Int(30), storage.RID{Page: 0, Slot: 1})
		btInsert(t, p, tr, value.Int(30), storage.RID{Page: 0, Slot: 3})
		btInsert(t, p, tr, value.Int(25), storage.RID{Page: 0, Slot: 2})
		bdDelete(t, p, tr, value.Int(30), c.del)
		btExpect(t, btScan(t, p, tr, incl(value.Int(30)), incl(value.Int(30))), []btEntry{{value.Int(30), c.keep}}, fmt.Sprintf("D-37: Scan of 30 after deleting (30, %v)", c.del))
		btExpect(t, btAll(t, p, tr), []btEntry{{value.Int(25), storage.RID{Page: 0, Slot: 2}}, {value.Int(30), c.keep}}, "D-37: full Scan")
	}

	// The only entry of a one-leaf tree, for each kind (TEXT '' too): Shape
	// [[0]], an empty Scan, and the entry inserts again.
	for _, e := range []btEntry{
		{value.Int(0), storage.RID{}},
		{value.Int(math.MinInt64), storage.RID{Page: math.MaxUint32, Slot: math.MaxUint16}},
		{value.Text(""), storage.RID{Page: 1, Slot: 2}},
		{value.Text(strings.Repeat("z", index.MaxKeySize)), storage.RID{Page: 3, Slot: 4}},
		{value.Bool(false), storage.RID{Page: 5, Slot: 6}},
		{value.Bool(true), storage.RID{Page: 0, Slot: 0}},
	} {
		p := storage.NewMemPool()
		tr := btNew(t, p, e.v.Kind)
		var k bdTrack
		btInsert(t, p, tr, e.v, e.r)
		k.shape(t, p, tr, 1)
		bdDelete(t, p, tr, e.v, e.r)
		if s := k.shape(t, p, tr, 0); !btEqualShape(s, [][]int{{0}}) {
			t.Fatalf("Shape after deleting the only entry %v = %v, want [[0]]", e, s)
		}
		btExpect(t, btAll(t, p, tr), nil, fmt.Sprintf("full Scan after deleting the only entry %v", e))
		btExpect(t, btScan(t, p, tr, incl(e.v), incl(e.v)), nil, "bounded Scan of the deleted value")
		btInsert(t, p, tr, e.v, e.r)
		if s := k.shape(t, p, tr, 1); !btEqualShape(s, [][]int{{1}}) {
			t.Fatalf("Shape after inserting %v again = %v, want [[1]]", e, s)
		}
		btExpect(t, btAll(t, p, tr), []btEntry{e}, "full Scan after inserting again")
		bdDelete(t, p, tr, e.v, e.r)
		k.shape(t, p, tr, 0)
	}

	// Several entries of one leaf, deleted one by one down to [[0]].
	{
		p := storage.NewMemPool()
		tr := btNew(t, p, value.KindText)
		var k bdTrack
		model := []btEntry{}
		for i, s := range []string{"", "B", "a", "a\x00", "ab", "é", "\xff"} {
			e := btEntry{value.Text(s), btRID(i)}
			btInsert(t, p, tr, e.v, e.r)
			model = append(model, e)
		}
		orig := append([]btEntry(nil), model...)
		for _, i := range btRand(48_101).Perm(len(orig)) {
			e := orig[i]
			want := btSorted(model)
			want = bdRemove(want, e)
			bdDelete(t, p, tr, e.v, e.r)
			model = bdRemove(model, e)
			btExpect(t, btAll(t, p, tr), want, fmt.Sprintf("TEXT full Scan after Delete%v", e))
			if s := k.shape(t, p, tr, len(want)); !btEqualShape(s, [][]int{{len(want)}}) {
				t.Fatalf("Shape = %v, want [[%d]]", s, len(want))
			}
		}
	}

	// Many leaves: duplicates spanning leaves, each delete finds exactly its
	// entry. INTEGER (three per value), BOOLEAN and TEXT.
	type multi struct {
		name string
		kind value.Kind
		val  func(i int) value.Value
		n    int
	}
	for _, m := range []multi{
		{"INTEGER", value.KindInt, func(i int) value.Value { return value.Int(int64(i/3) - 500) }, 3000},
		{"BOOLEAN", value.KindBool, func(i int) value.Value { return value.Bool(i%3 != 0) }, 3000},
		{"TEXT", value.KindText, func(i int) value.Value { return btFixedText(100, i/2) }, 600},
	} {
		p := storage.NewMemPool()
		tr := btNew(t, p, m.kind)
		k := bdTrack{nonEmpty: true}
		var model []btEntry
		for _, i := range btRand(48_102).Perm(m.n) {
			e := btEntry{m.val(i), btRID(i)}
			btInsert(t, p, tr, e.v, e.r)
			model = append(model, e)
		}
		if s := k.shape(t, p, tr, len(model)); len(s) < 2 {
			t.Fatalf("%s: Shape %v, want several leaves", m.name, s)
		}
		sorted := btSorted(model)
		// The first, the last, and then seeded random entries.
		order := []btEntry{sorted[0], sorted[len(sorted)-1]}
		rng := btRand(48_103)
		for len(order) < 60 {
			order = append(order, sorted[1+rng.IntN(len(sorted)-2)])
		}
		seen := map[string]bool{}
		for _, e := range order {
			if seen[bdKey(e)] {
				continue
			}
			seen[bdKey(e)] = true
			bdDelete(t, p, tr, e.v, e.r)
			sorted = bdRemove(sorted, e)
			btExpect(t, btAll(t, p, tr), sorted, fmt.Sprintf("%s: full Scan after Delete%v", m.name, e))
			btExpect(t, btScan(t, p, tr, incl(e.v), incl(e.v)), btSlice(sorted, incl(e.v), incl(e.v)), fmt.Sprintf("%s: Scan of %v after Delete%v", m.name, e.v, e))
			k.shape(t, p, tr, len(sorted))
		}
	}
}

// --- acceptance 2: misuse and absent entries change nothing -----------------

// bdSnap is a tree's full Scan and Shape, taken through a tracker.
func bdSnap(t *testing.T, p *storage.Pool, tr *index.BTree, k *bdTrack, n int) btSnap {
	t.Helper()
	return btSnap{btAll(t, p, tr), k.shape(t, p, tr, n)}
}

func bdSame(t *testing.T, p *storage.Pool, tr *index.BTree, k *bdTrack, before btSnap, after string) {
	t.Helper()
	now := bdSnap(t, p, tr, k, len(before.entries))
	btExpect(t, now.entries, before.entries, "Scan after "+after)
	if !btEqualShape(now.shape, before.shape) {
		t.Fatalf("Shape after %s = %v, want %v as before", after, btShort(now.shape), btShort(before.shape))
	}
}

func TestBTreeDeleteMisuseChangesNothing(t *testing.T) {
	type tcase struct {
		name   string
		kind   value.Kind
		val    func(i int) value.Value
		n      int
		absent []value.Value // values never inserted
		other  []value.Value // keys of another kind
	}
	intVal := func(i int) value.Value { return value.Int(int64(i/2)*10 + 5) }
	textVal := func(i int) value.Value { return value.Text(fmt.Sprintf("k%05d", i/2)) }
	boolVal := func(i int) value.Value { return value.Bool(i%2 == 0) }
	bad := value.Value{Kind: value.Kind(9), I: 5}
	intAbsent := []value.Value{value.Int(0), value.Int(4), value.Int(6), value.Int(math.MinInt64), value.Int(math.MaxInt64), value.Int(-5), value.Int(1 << 40)}
	textAbsent := []value.Value{value.Text(""), value.Text("k"), value.Text("k00000\x00"), value.Text("k0000"), value.Text("l"), value.Text("K00000"), value.Text(strings.Repeat("k", index.MaxKeySize+1))}
	cases := []tcase{}
	for _, n := range []int{0, 1, 2, 5, 3000} {
		cases = append(cases,
			tcase{"INTEGER", value.KindInt, intVal, n, intAbsent, []value.Value{value.Text("5"), value.Bool(true), bad}},
			tcase{"TEXT", value.KindText, textVal, n, textAbsent, []value.Value{value.Int(5), value.Bool(false), bad}},
		)
		absentBool := []value.Value{}
		if n < 2 {
			absentBool = []value.Value{value.Bool(false)} // boolVal(0) is TRUE
		}
		cases = append(cases, tcase{"BOOLEAN", value.KindBool, boolVal, n, absentBool, []value.Value{value.Int(1), value.Text("TRUE"), bad}})
	}
	for _, cs := range cases {
		name := fmt.Sprintf("%s with %d entries", cs.name, cs.n)
		p := storage.NewMemPool()
		tr := btNew(t, p, cs.kind)
		k := bdTrack{nonEmpty: true}
		var model []btEntry
		for _, i := range btRand(48_200 + uint64(cs.n)).Perm(cs.n) {
			e := btEntry{cs.val(i), btRID(i)}
			btInsert(t, p, tr, e.v, e.r)
			model = append(model, e)
		}
		k.shape(t, p, tr, len(model))
		// In the large tree, deletes have already merged and redistributed.
		if cs.n >= 3000 {
			for _, i := range btRand(48_201).Perm(len(model))[:cs.n/2] {
				bdDelete(t, p, tr, model[i].v, model[i].r)
				model[i].r.Page = math.MaxUint32 // mark deleted
			}
			kept := model[:0]
			for _, e := range model {
				if e.r.Page != math.MaxUint32 {
					kept = append(kept, e)
				}
			}
			model = kept
		}
		before := bdSnap(t, p, tr, &k, len(model))
		btExpect(t, before.entries, btSorted(model), name+": full Scan")

		try := func(v value.Value, r storage.RID, why string) {
			t.Helper()
			bdDeleteFails(t, p, tr, v, r, name+": "+why)
			bdSame(t, p, tr, &k, before, "failing Delete ("+why+")")
		}
		rid := storage.RID{Page: 7, Slot: 7}
		for _, v := range cs.absent {
			try(v, rid, fmt.Sprintf("value %v never inserted", btEntry{v, rid}))
			try(v, storage.RID{}, "value never inserted, RID {0 0}")
		}
		try(value.Null(), rid, "NULL key")
		try(value.Null(), storage.RID{}, "NULL key, RID {0 0}")
		for _, v := range cs.other {
			try(v, rid, fmt.Sprintf("key of kind %v", v.Kind))
		}
		if len(model) > 0 {
			for _, e := range []btEntry{model[0], model[len(model)-1], model[len(model)/2]} {
				// A held value with another RID: Page or Slot alone differs.
				for _, r := range []storage.RID{
					{Page: e.r.Page + 1, Slot: e.r.Slot},
					{Page: e.r.Page, Slot: e.r.Slot + 1},
					{Page: e.r.Page + 1000, Slot: e.r.Slot},
					{Page: e.r.Page, Slot: e.r.Slot + 256},
					{Page: math.MaxUint32, Slot: math.MaxUint16},
				} {
					if bdHas(model, btEntry{e.v, r}) {
						continue // that entry is held
					}
					try(e.v, r, fmt.Sprintf("held value with RID %v instead of %v", r, e.r))
				}
				// The same RID under another kind of the held value.
				for _, v := range cs.other {
					try(v, e.r, fmt.Sprintf("held RID with a key of kind %v", v.Kind))
				}
			}
			// An entry already deleted.
			e := model[len(model)/3]
			bdDelete(t, p, tr, e.v, e.r)
			model = bdRemove(model, e)
			before = bdSnap(t, p, tr, &k, len(model))
			btExpect(t, before.entries, btSorted(model), name+": full Scan after one Delete")
			try(e.v, e.r, "entry already deleted")
			try(e.v, e.r, "entry already deleted, twice")
			// It inserts again, and then deletes again.
			btInsert(t, p, tr, e.v, e.r)
			bdDelete(t, p, tr, e.v, e.r)
			bdSame(t, p, tr, &k, before, "insert and delete again")
		}
	}
}

// --- acceptance 3: two leaves merge, and the root collapses -----------------

// bdSized are the keys of one size the leaf-level tests use: INTEGER (the
// acceptance lines) and fixed-size TEXT.
func bdSized() []btSized {
	all := btSizes()
	return append([]btSized{all[0], all[1], all[7]}, bdSizedEdge()...)
}

// bdSizedEdge are fixed-size TEXT keys whose leaf capacity C sits at the edge
// of a page: with 50-byte keys a leaf of C entries fills its page to the
// byte, and with 63-byte keys one more entry would overrun it by only a few
// bytes. The underflow rule for keys of one size ("fewer than ⌊C/2⌋
// entries") must hold exactly there too: a leaf of ⌊C/2⌋ entries is not
// underflowing, one of ⌊C/2⌋ − 1 is.
func bdSizedEdge() []btSized {
	return []btSized{
		{"TEXT 50", value.KindText, 50, func(i int) value.Value { return btFixedText(50, i) }, 4032 / (50 + 16)},
		{"TEXT 63", value.KindText, 63, func(i int) value.Value { return btFixedText(63, i) }, 4032 / (63 + 16)},
	}
}

// bdSizedRedistribute are the sizes whose ⌊C/2⌋ − 1 + C entries don't fit in
// one leaf, so that a merge is impossible and the line's redistribution is
// forced (for 1312-byte keys, C = 3, a merge would fit).
func bdSizedRedistribute() []btSized {
	all := btSizes()
	return append([]btSized{all[0], all[1]}, bdSizedEdge()...)
}

// bdTwoLeaves inserts ascending keys key(1), key(2), … until the tree has two
// levels, which is C+1 keys, and returns C and the inserted entries.
func bdTwoLeaves(t *testing.T, p *storage.Pool, tr *index.BTree, k *bdTrack, key func(i int) value.Value) (int, []btEntry) {
	t.Helper()
	var model []btEntry
	for i := 1; i < 5000; i++ {
		e := btEntry{key(i), btRID(i)}
		btInsert(t, p, tr, e.v, e.r)
		model = append(model, e)
		if s := k.shape(t, p, tr, len(model)); len(s) == 2 {
			if s[0][0] != 2 {
				t.Fatalf("Shape after the first split = %v, want [[2] [a b]]", s)
			}
			return i - 1, model
		}
	}
	t.Fatalf("no split in 5000 ascending inserts")
	return 0, nil
}

func TestBTreeDeleteMergesTwoLeaves(t *testing.T) {
	for _, sz := range bdSized() {
		// Which key the final delete removes: the left leaf's lowest or
		// highest, or the right leaf's lowest (equal to the separator) or
		// highest.
		for _, which := range []string{"left lowest", "left highest", "right lowest", "right highest"} {
			name := sz.name + ", " + which
			p := storage.NewMemPool()
			tr := btNew(t, p, sz.kind)
			k := bdTrack{}
			c, model := bdTwoLeaves(t, p, tr, &k, func(i int) value.Value { return sz.key(i) })
			k.c, k.ci = c, 2
			half := c / 2
			// Highest keys until the right leaf holds ⌊C/2⌋.
			for {
				s := k.shape(t, p, tr, len(model))
				if len(s) != 2 || len(s[1]) != 2 {
					t.Fatalf("%s: Shape %v while deleting the highest keys, want two leaves", name, s)
				}
				if s[1][1] == half {
					break
				}
				e := model[len(model)-1]
				bdDelete(t, p, tr, e.v, e.r)
				model = model[:len(model)-1]
			}
			// Lowest keys until the left leaf holds ⌊C/2⌋.
			for {
				s := k.shape(t, p, tr, len(model))
				if len(s) != 2 || len(s[1]) != 2 {
					t.Fatalf("%s: Shape %v while deleting the lowest keys, want two leaves", name, s)
				}
				if s[1][0] == half {
					break
				}
				e := model[0]
				bdDelete(t, p, tr, e.v, e.r)
				model = model[1:]
			}
			if s := k.shape(t, p, tr, len(model)); !btEqualShape(s, [][]int{{2}, {half, half}}) {
				t.Fatalf("%s: Shape = %v, want [[2] [%d %d]] (C = %d)", name, s, half, half, c)
			}
			btExpect(t, btAll(t, p, tr), model, name+": full Scan before the merge")
			// The left leaf holds model[:half], the right model[half:].
			var at int
			switch which {
			case "left lowest":
				at = 0
			case "left highest":
				at = half - 1
			case "right lowest":
				at = half
			default:
				at = len(model) - 1
			}
			e := model[at]
			bdDelete(t, p, tr, e.v, e.r)
			model = append(model[:at:at], model[at+1:]...)
			if s := k.shape(t, p, tr, len(model)); !btEqualShape(s, [][]int{{2*half - 1}}) {
				t.Fatalf("%s: Shape after the merge = %v, want [[%d]] (C = %d)", name, s, 2*half-1, c)
			}
			btExpect(t, btAll(t, p, tr), model, name+": full Scan after the merge")
			for _, m := range model {
				btExpect(t, btScan(t, p, tr, incl(m.v), incl(m.v)), []btEntry{m}, name+": Scan of one value after the merge")
			}
			btExpect(t, btScan(t, p, tr, excl(e.v), unb), btSlice(model, excl(e.v), unb), name+": Scan above the deleted key")
			btExpect(t, btScan(t, p, tr, unb, excl(e.v)), btSlice(model, unb, excl(e.v)), name+": Scan below the deleted key")
			// The tree grows again from the merged leaf, reusing the freed
			// page (the tracker bounds NumPages by 3 nodes + 1).
			for i := 0; ; i++ {
				f := btEntry{sz.key(10_000 + i), btRID(10_000 + i)}
				btInsert(t, p, tr, f.v, f.r)
				model = append(model, f)
				if s := k.shape(t, p, tr, len(model)); len(s) == 2 {
					break
				}
			}
			btExpect(t, btAll(t, p, tr), model, name+": full Scan after growing again")
		}
	}
}

// --- acceptance 4: a leaf takes entries from a full sibling -----------------

func TestBTreeDeleteRedistributesLeaves(t *testing.T) {
	for _, sz := range bdSizedRedistribute() {
		for _, which := range []string{"lowest", "left highest"} {
			name := sz.name + ", deleting the " + which
			p := storage.NewMemPool()
			tr := btNew(t, p, sz.kind)
			k := bdTrack{}
			c, model := bdTwoLeaves(t, p, tr, &k, func(i int) value.Value { return sz.key(i) })
			k.c, k.ci = c, 2
			half := c / 2
			// Keys C+2, C+3, … until the right leaf holds C entries.
			for i := len(model) + 1; ; i++ {
				s := k.shape(t, p, tr, len(model))
				if len(s) != 2 || len(s[1]) != 2 {
					t.Fatalf("%s: Shape %v while filling the right leaf, want two leaves", name, s)
				}
				if s[1][1] == c {
					break
				}
				e := btEntry{sz.key(i), btRID(i)}
				btInsert(t, p, tr, e.v, e.r)
				model = append(model, e)
			}
			// Delete from the left leaf until it holds ⌊C/2⌋; the next
			// delete would leave it with ⌊C/2⌋ − 1.
			for {
				s := k.shape(t, p, tr, len(model))
				if len(s) != 2 || len(s[1]) != 2 || s[1][1] != c {
					t.Fatalf("%s: Shape %v while deleting from the left leaf, want [[2] [x %d]]", name, s, c)
				}
				left := s[1][0]
				at := 0
				if which != "lowest" {
					at = left - 1
				}
				e := model[at]
				bdDelete(t, p, tr, e.v, e.r)
				model = append(model[:at:at], model[at+1:]...)
				btExpect(t, btAll(t, p, tr), model, fmt.Sprintf("%s: full Scan after Delete%v", name, e))
				if left > half {
					continue
				}
				s = k.shape(t, p, tr, len(model))
				if len(s) != 2 || len(s[1]) != 2 || s[0][0] != 2 {
					t.Fatalf("%s: Shape after the delete that underflows the left leaf = %v, want [[2] [x y]] (C = %d)", name, s, c)
				}
				x, y := s[1][0], s[1][1]
				if x < half || y < half || x+y != half-1+c {
					t.Fatalf("%s: Shape = %v, want [[2] [x y]] with x, y ≥ %d and x + y = %d (C = %d)", name, s, half, half-1+c, c)
				}
				break
			}
			// The separator moved with the entries: every value is found
			// by a bounded Scan, and every split point of the range is right.
			for i, m := range model {
				btExpect(t, btScan(t, p, tr, incl(m.v), incl(m.v)), []btEntry{m}, name+": Scan of one value after redistribution")
				btExpect(t, btScan(t, p, tr, incl(m.v), unb), model[i:], name+": Scan from a value")
				btExpect(t, btScan(t, p, tr, unb, excl(m.v)), model[:i], name+": Scan below a value")
			}
			// Deleting on, from the left, down to an empty tree.
			for len(model) > 0 {
				e := model[0]
				bdDelete(t, p, tr, e.v, e.r)
				model = model[1:]
				k.shape(t, p, tr, len(model))
				btExpect(t, btAll(t, p, tr), model, name+": full Scan deleting on")
			}
			if s := k.shape(t, p, tr, 0); !btEqualShape(s, [][]int{{0}}) {
				t.Fatalf("%s: Shape with no entries = %v, want [[0]]", name, s)
			}
		}
	}
}

// --- acceptance 5: the four largest keys ------------------------------------

func bdPerms(n int) [][]int {
	if n == 0 {
		return [][]int{{}}
	}
	var out [][]int
	for _, p := range bdPerms(n - 1) {
		for i := 0; i <= len(p); i++ {
			q := append(append(append([]int{}, p[:i]...), n-1), p[i:]...)
			out = append(out, q)
		}
	}
	return out
}

func TestBTreeDeleteFourLargestKeys(t *testing.T) {
	c, ci := bdCapacity(t, "TEXT 1312", value.KindText, func(i int) value.Value { return btFixedText(1312, i) })
	for _, del := range bdPerms(4) {
		p := storage.NewMemPool()
		tr := btNew(t, p, value.KindText)
		k := bdTrack{c: c, ci: ci}
		var model []btEntry
		for _, tag := range []byte{'a', 'b', 'c', 'd'} {
			e := btEntry{btPattern(1312, tag), btRID(int(tag))}
			btInsert(t, p, tr, e.v, e.r)
			model = append(model, e)
		}
		if s := k.shape(t, p, tr, 4); !btEqualShape(s, [][]int{{2}, {2, 2}}) {
			t.Fatalf("Shape after four 1312-byte keys = %v, want [[2] [2 2]]", s)
		}
		sorted := btSorted(model)
		for n, i := range del {
			e := model[i]
			bdDelete(t, p, tr, e.v, e.r)
			sorted = bdRemove(sorted, e)
			what := fmt.Sprintf("delete order %v, after %d deletes", del, n+1)
			got := btAll(t, p, tr)
			btExpect(t, got, sorted, what+": full Scan")
			for j := range got {
				if got[j].v.S != sorted[j].v.S {
					t.Fatalf("%s: key %d not returned whole", what, j)
				}
			}
			s := k.shape(t, p, tr, len(sorted))
			if len(sorted) == 1 && !btEqualShape(s, [][]int{{1}}) {
				t.Fatalf("%s: Shape with one key left = %v, want [[1]]", what, s)
			}
			if len(sorted) == 0 && !btEqualShape(s, [][]int{{0}}) {
				t.Fatalf("%s: Shape at the end = %v, want [[0]]", what, s)
			}
			for _, m := range sorted {
				btExpect(t, btScan(t, p, tr, incl(m.v), incl(m.v)), []btEntry{m}, what+": Scan of one key")
			}
		}
	}
}

// --- acceptance 6: delete all of 100000 entries -----------------------------

func TestBTreeDeleteAllOfHundredThousand(t *testing.T) {
	const n = 100_000
	c, ci := bdIntCaps(t)
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	k := bdTrack{c: c, ci: ci}
	entries := make([]btEntry, n)
	for i := range entries {
		// Pairs of equal values with different RIDs.
		entries[i] = btEntry{value.Int(int64(i/2)*7 - 300_000), btRID(i)}
	}
	for _, i := range btRand(48_600).Perm(n) {
		btInsert(t, p, tr, entries[i].v, entries[i].r)
	}
	s := k.shape(t, p, tr, n)
	if len(s) < 3 {
		t.Fatalf("Shape after %d inserts has %d levels, want at least 3", n, len(s))
	}
	height := len(s)
	sorted := btSorted(entries)
	gone := make(map[storage.RID]bool, n)
	for d, i := range btRand(48_601).Perm(n) {
		e := entries[i]
		bdDelete(t, p, tr, e.v, e.r)
		gone[e.r] = true
		left := n - d - 1
		if d < 2000 || (d+1)%1000 == 0 {
			s := k.shape(t, p, tr, left)
			if len(s) > height {
				t.Fatalf("after %d deletes: Shape has %d levels, more than the %d before", d+1, len(s), height)
			}
			height = len(s)
		}
		if (d+1)%10_000 == 0 {
			var want []btEntry
			for _, m := range sorted {
				if !gone[m.r] {
					want = append(want, m)
				}
			}
			btExpect(t, btAll(t, p, tr), want, fmt.Sprintf("full Scan after %d deletes", d+1))
		}
	}
	if s := k.shape(t, p, tr, 0); !btEqualShape(s, [][]int{{0}}) {
		t.Fatalf("Shape after deleting every entry = %v, want [[0]]", btShort(s))
	}
	btExpect(t, btAll(t, p, tr), nil, "full Scan after deleting every entry")
	// Inserts work afterwards, and grow the tree again.
	var model []btEntry
	for _, i := range btRand(48_602).Perm(n)[:3000] {
		btInsert(t, p, tr, entries[i].v, entries[i].r)
		model = append(model, entries[i])
	}
	if s := k.shape(t, p, tr, len(model)); len(s) < 2 {
		t.Fatalf("Shape after 3000 inserts into the emptied tree = %v, want several leaves", s)
	}
	btExpect(t, btAll(t, p, tr), btSorted(model), "full Scan after inserting again")
}

// --- acceptance 7: half deleted, range scans --------------------------------

func TestBTreeDeleteHalfThenRangeScans(t *testing.T) {
	const n = 100_000
	c, ci := bdIntCaps(t)
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	k := bdTrack{c: c, ci: ci}
	entries := make([]btEntry, n)
	for i := range entries {
		entries[i] = btEntry{value.Int(int64(i/3)*5 - 100_000), btRID(i)}
	}
	for _, i := range btRand(48_700).Perm(n) {
		btInsert(t, p, tr, entries[i].v, entries[i].r)
	}
	k.shape(t, p, tr, n)
	gone := map[storage.RID]bool{}
	for _, i := range btRand(48_701).Perm(n)[:n/2] {
		bdDelete(t, p, tr, entries[i].v, entries[i].r)
		gone[entries[i].r] = true
	}
	k.shape(t, p, tr, n/2)
	var want []btEntry
	for _, m := range btSorted(entries) {
		if !gone[m.r] {
			want = append(want, m)
		}
	}
	btExpect(t, btAll(t, p, tr), want, "full Scan of the survivors")
	rng := btRand(48_702)
	bound := func() index.Bound {
		switch rng.IntN(8) {
		case 0:
			return unb
		case 1:
			// A value that some entry held (maybe all deleted).
			return index.Bound{Value: entries[rng.IntN(n)].v, Inclusive: rng.IntN(2) == 0}
		}
		return index.Bound{Value: value.Int(int64(rng.IntN(180_000)) - 105_000), Inclusive: rng.IntN(2) == 0}
	}
	for q := 0; q < 300; q++ {
		lo := bound()
		var hi index.Bound
		if lo.Value.Kind != value.KindNull && rng.IntN(3) > 0 {
			hi = index.Bound{Value: value.Int(lo.Value.I + int64(rng.IntN(5000))), Inclusive: rng.IntN(2) == 0}
		} else {
			hi = bound()
		}
		btExpect(t, btScan(t, p, tr, lo, hi), btSlice(want, lo, hi), fmt.Sprintf("range Scan %d (%v, %v)", q, lo, hi))
	}
}

// --- acceptance 8: 5000 entries of one value --------------------------------

func TestBTreeDeleteManyEntriesOfOneValue(t *testing.T) {
	const n = 5000
	c, ci := bdIntCaps(t)
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	k := bdTrack{c: c, ci: ci}
	seven := value.Int(7)
	var rest []btEntry // neighbouring values, left alone
	for i := 0; i < 40; i++ {
		rest = append(rest, btEntry{value.Int(6), btRID(i * 7)}, btEntry{value.Int(8), btRID(i * 11)})
	}
	var mine []btEntry
	for i := 0; i < n; i++ {
		mine = append(mine, btEntry{seven, btRID(i * 13)})
	}
	all := append(append([]btEntry{}, rest...), mine...)
	for _, i := range btRand(48_800).Perm(len(all)) {
		btInsert(t, p, tr, all[i].v, all[i].r)
	}
	k.shape(t, p, tr, len(all))
	want := btSorted(mine) // RID order
	restSorted := btSorted(rest)
	for d, i := range btRand(48_801).Perm(n) {
		e := mine[i]
		bdDelete(t, p, tr, e.v, e.r)
		want = bdRemove(want, e)
		btExpect(t, btScan(t, p, tr, incl(seven), incl(seven)), want, fmt.Sprintf("Scan of 7 after %d deletes", d+1))
		k.shape(t, p, tr, len(rest)+len(want))
		if (d+1)%500 == 0 {
			btExpect(t, btScan(t, p, tr, unb, excl(seven)), restSorted[:40], "Scan below 7")
			btExpect(t, btScan(t, p, tr, excl(seven), unb), restSorted[40:], "Scan above 7")
		}
	}
	btExpect(t, btAll(t, p, tr), restSorted, "full Scan after deleting every 7")
}

// --- acceptance 9: random operations against a model ------------------------

func TestBTreeDeleteRandomOpsMatchModel(t *testing.T) {
	type tcase struct {
		name string
		kind value.Kind
		val  func(rng *rand.Rand) value.Value
		fill bool
	}
	rngText := btRand(48_900)
	var texts []string
	// Keys of 0–1312 bytes: both extremes, many short keys and some long
	// ones, so that leaves mix sizes.
	texts = append(texts, "", strings.Repeat("\xff", index.MaxKeySize), strings.Repeat("a", index.MaxKeySize))
	for len(texts) < 3000 {
		switch x := rngText.IntN(10); {
		case x < 6:
			b := make([]byte, rngText.IntN(17))
			for i := range b {
				b[i] = "\x00ab\xc3\xa9\xff"[rngText.IntN(6)]
			}
			texts = append(texts, string(b))
		case x < 9:
			texts = append(texts, btRandText(rngText))
		default:
			n := index.MaxKeySize - rngText.IntN(20)
			texts = append(texts, strings.Repeat("ab", n)[:n])
		}
	}
	cases := []tcase{
		{"INTEGER", value.KindInt, func(rng *rand.Rand) value.Value { return value.Int(int64(rng.IntN(51))) }, true},
		{"TEXT", value.KindText, func(rng *rand.Rand) value.Value { return value.Text(texts[rng.IntN(len(texts))]) }, false},
		{"BOOLEAN", value.KindBool, func(rng *rand.Rand) value.Value { return value.Bool(rng.IntN(2) == 0) }, true},
	}
	for ci, cs := range cases {
		t.Run(cs.name, func(t *testing.T) {
			const ops = 100_000
			k := bdTrack{nonEmpty: true}
			if cs.fill {
				switch cs.kind {
				case value.KindInt:
					k.c, k.ci = bdIntCaps(t)
				default:
					k.c, k.ci = bdCapacity(t, "BOOLEAN", value.KindBool, func(int) value.Value { return value.Bool(true) })
				}
			}
			p := storage.NewMemPool()
			tr := btNew(t, p, cs.kind)
			rng := btRand(48_910 + uint64(ci))
			m := newBDModel()
			randEntry := func() btEntry {
				return btEntry{cs.val(rng), storage.RID{Page: storage.PageID(rng.IntN(300)), Slot: storage.SlotID(rng.IntN(300))}}
			}
			absent := func() btEntry {
				for {
					if e := randEntry(); !m.has(e) {
						return e
					}
				}
			}
			randBound := func() index.Bound {
				switch cs.kind {
				case value.KindText:
					return btRandBound(rng, texts)
				case value.KindInt:
					if rng.IntN(6) == 0 {
						return unb
					}
					return index.Bound{Value: value.Int(int64(rng.IntN(55)) - 2), Inclusive: rng.IntN(2) == 0}
				}
				if rng.IntN(3) == 0 {
					return unb
				}
				return index.Bound{Value: value.Bool(rng.IntN(2) == 0), Inclusive: rng.IntN(2) == 0}
			}
			for op := 1; op <= ops; op++ {
				x := rng.IntN(100)
				switch {
				case x < 55 || len(m.held) == 0 && x < 90:
					e := absent()
					if err := tr.Insert(e.v, e.r); err != nil {
						t.Fatalf("op %d: Insert%v of a new entry: %v", op, e, err)
					}
					m.add(e)
				case x < 90:
					e := m.held[rng.IntN(len(m.held))]
					if err := tr.Delete(e.v, e.r); err != nil {
						t.Fatalf("op %d: Delete%v of a held entry: %v", op, e, err)
					}
					m.remove(e)
				case x < 95:
					e := absent()
					if err := tr.Delete(e.v, e.r); !btIsExec(err) {
						t.Fatalf("op %d: Delete%v of an absent entry: err = %v, want *dberr.ExecError", op, e, err)
					}
				default:
					if len(m.held) == 0 {
						continue
					}
					e := m.held[rng.IntN(len(m.held))]
					if err := tr.Insert(e.v, e.r); !btIsExec(err) {
						t.Fatalf("op %d: Insert%v of a held entry: err = %v, want *dberr.ExecError", op, e, err)
					}
				}
				btPinned0(t, p, fmt.Sprintf("op %d", op))
				if op%1000 != 0 {
					// Shape also after every operation that grew the file.
					// A tree that reuses freed pages first grows its file
					// only when every page but one is a node, so these
					// checks see its peak, and the most nodes Shape has
					// shown bounds NumPages as acceptance 10 says, though
					// the tree shrinks and grows between the 1000-op checks.
					if k.grew(t, p, tr) {
						k.shape(t, p, tr, len(m.held))
					}
					continue
				}
				want := btSorted(m.held)
				btExpect(t, btAll(t, p, tr), want, fmt.Sprintf("op %d: full Scan", op))
				for q := 0; q < 20; q++ {
					lo, hi := randBound(), randBound()
					btExpect(t, btScan(t, p, tr, lo, hi), bdSlice(want, lo, hi), fmt.Sprintf("op %d: range Scan (%v, %v)", op, lo, hi))
				}
				k.shape(t, p, tr, len(want))
			}
			if len(m.held) < 10_000 {
				t.Fatalf("test setup: only %d entries held at the end", len(m.held))
			}
		})
	}
}

// --- acceptance 10: freed pages are reused ----------------------------------

func TestBTreeDeleteAllAndReinsertReusesPages(t *testing.T) {
	const n = 50_000
	c, ci := bdIntCaps(t)
	for _, order := range []string{"random", "ascending"} {
		t.Run(order, func(t *testing.T) {
			p := storage.NewMemPool()
			tr := btNew(t, p, value.KindInt)
			k := bdTrack{c: c, ci: ci}
			entries := make([]btEntry, n)
			for i := range entries {
				entries[i] = btEntry{value.Int(int64(i)*11 - 9_000), btRID(i)}
			}
			ins := make([]int, n)
			for i := range ins {
				ins[i] = i
			}
			del := append([]int{}, ins...)
			if order == "random" {
				ins = btRand(48_1000).Perm(n)
				del = btRand(48_1001).Perm(n)
			}
			for _, i := range ins {
				btInsert(t, p, tr, entries[i].v, entries[i].r)
			}
			k.shape(t, p, tr, n)
			first, err := p.NumPages(tr.File())
			if err != nil {
				t.Fatalf("NumPages: %v", err)
			}
			for d, i := range del {
				bdDelete(t, p, tr, entries[i].v, entries[i].r)
				if (d+1)%5000 == 0 {
					k.shape(t, p, tr, n-d-1)
				}
			}
			if s := k.shape(t, p, tr, 0); !btEqualShape(s, [][]int{{0}}) {
				t.Fatalf("Shape after deleting every entry = %v, want [[0]]", btShort(s))
			}
			for j, i := range ins {
				btInsert(t, p, tr, entries[i].v, entries[i].r)
				if (j+1)%5000 == 0 {
					k.shape(t, p, tr, j+1)
				}
			}
			again, err := p.NumPages(tr.File())
			if err != nil {
				t.Fatalf("NumPages: %v", err)
			}
			if again > first {
				t.Fatalf("NumPages after delete-all and reinsert = %d, want at most %d (after the first round)", again, first)
			}
			btExpect(t, btAll(t, p, tr), btSorted(entries), "full Scan after inserting again")
		})
	}
}

// --- acceptance 11: no pin outlives a Delete --------------------------------
//
// Every Delete above goes through bdDelete or bdDeleteFails, which check
// Pinned == 0 after the call; this test adds a dropped file.

func TestBTreeDeleteOnDroppedFileLeavesNoPin(t *testing.T) {
	p := storage.NewMemPool()
	tr := btNew(t, p, value.KindInt)
	for i := 0; i < 3000; i++ {
		btInsert(t, p, tr, value.Int(int64(i)), btRID(i))
	}
	if err := p.DropFile(tr.File()); err != nil {
		t.Fatalf("DropFile: %v", err)
	}
	err := tr.Delete(value.Int(5), btRID(5))
	btPinned0(t, p, "Delete on a dropped file")
	if err == nil {
		t.Fatalf("Delete on a dropped file: nil error")
	}
}
