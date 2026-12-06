package storage_test

import (
	"bytes"
	"fmt"
	"math/rand"
	"slices"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 16: a Batch plans inserts on a heap without changing any page: each
// PlanInsert returns a Change naming the row's final RID and the pages it
// takes, and Abort drops every reservation (D-09, D-15, D-16, D-17, D-22,
// D-46).
//
// Where a planned insert goes is defined as "where the same direct Insert
// would put it if every earlier planned change had been made". So most tests
// run heap A (planning) next to twin B (same build, direct Inserts) and
// compare. Which free page an overflow page takes is unspecified, so Pages()
// is compared only as a set plus a count. The one ordered case is a new
// slotted page, which comes first. Helpers come from heap_test.go,
// overflow_test.go, heap_free_test.go, heap_update_test.go and
// heap_open_test.go.

// --- helpers ----------------------------------------------------------------

// The closed set of change kinds, declared with iota in this order.
var (
	_ storage.ChangeKind = storage.ChangeInsert
	_ storage.ChangeKind = storage.ChangeUpdate
	_ storage.ChangeKind = storage.ChangeDelete
)

func bpBegin(t *testing.T, p *storage.Pool, h *storage.Heap) *storage.Batch {
	t.Helper()
	b, err := h.Begin()
	heapPinned0(t, p, "Begin")
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if b == nil {
		t.Fatalf("Begin: nil batch")
	}
	return b
}

func bpBeginFails(t *testing.T, p *storage.Pool, h *storage.Heap, what string) {
	t.Helper()
	_, err := h.Begin()
	heapPinned0(t, p, what+": failed Begin")
	heapWantErr[*dberr.ExecError](t, what+": Begin", err)
}

// bpPlan plans row, which must succeed as an insert with Data() == RID().
func bpPlan(t *testing.T, p *storage.Pool, b *storage.Batch, cols []value.Kind, row []value.Value) storage.Change {
	t.Helper()
	ch, err := b.PlanInsert(cols, row)
	heapPinned0(t, p, "PlanInsert")
	if err != nil {
		t.Fatalf("PlanInsert(%s): %v", bpShow(row), err)
	}
	bpWantInsert(t, "PlanInsert("+bpShow(row)+")", ch)
	return ch
}

func bpWantInsert(t *testing.T, what string, ch storage.Change) {
	t.Helper()
	if ch.Kind() != storage.ChangeInsert {
		t.Fatalf("%s: Kind() = %v, want ChangeInsert", what, ch.Kind())
	}
	if ch.Data() != ch.RID() {
		t.Fatalf("%s: Data() = %v, want RID() = %v", what, ch.Data(), ch.RID())
	}
}

func bpPlanFails[E error](t *testing.T, p *storage.Pool, b *storage.Batch, cols []value.Kind, row []value.Value, what string) {
	t.Helper()
	_, err := b.PlanInsert(cols, row)
	heapPinned0(t, p, what+": failed PlanInsert")
	heapWantErr[E](t, what+": PlanInsert", err)
}

func bpAbort(t *testing.T, p *storage.Pool, b *storage.Batch) {
	t.Helper()
	b.Abort()
	heapPinned0(t, p, "Abort")
}

// bpShow is heapShow, shortened for rows of many columns.
func bpShow(row []value.Value) string {
	if len(row) > 16 {
		return fmt.Sprintf("[%d values]", len(row))
	}
	return heapShow(row)
}

// bpSnap is a heap file's NumPages and the bytes of each page.
type bpSnap struct {
	n     int
	pages [][]byte
}

func bpSnapshot(t *testing.T, p *storage.Pool, h *storage.Heap) bpSnap {
	t.Helper()
	s := bpSnap{n: heapPages(t, p, h)}
	for id := 0; id < s.n; id++ {
		s.pages = append(s.pages, updPageBytes(t, p, h, storage.PageID(id)))
	}
	return s
}

// bpUnchanged checks that h's file has the snapshot's NumPages and bytes.
func bpUnchanged(t *testing.T, p *storage.Pool, h *storage.Heap, s bpSnap, what string) {
	t.Helper()
	if n := heapPages(t, p, h); n != s.n {
		t.Fatalf("%s: NumPages = %d, want %d (as before Begin)", what, n, s.n)
	}
	for id := 0; id < s.n; id++ {
		if got := updPageBytes(t, p, h, storage.PageID(id)); !bytes.Equal(got, s.pages[id]) {
			t.Fatalf("%s: page %d's bytes changed", what, id)
		}
	}
}

// bpSet is a sorted copy of ids, for comparing page ids as a set.
func bpSet(ids []storage.PageID) []storage.PageID {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

// bpChains is how many overflow pages row's TEXT values need.
func bpChains(row []value.Value) int {
	n := 0
	for _, v := range row {
		if v.Kind == value.KindText {
			n += ovChain(len(v.S))
		}
	}
	return n
}

// bpSameChange checks that got equals want: Kind, RID, Data, and Pages as a
// set of the same size, with the same first id.
func bpSameChange(t *testing.T, what string, got, want storage.Change) {
	t.Helper()
	if got.Kind() != want.Kind() || got.RID() != want.RID() || got.Data() != want.Data() {
		t.Fatalf("%s: Change (kind %v, RID %v, Data %v), want (kind %v, RID %v, Data %v)",
			what, got.Kind(), got.RID(), got.Data(), want.Kind(), want.RID(), want.Data())
	}
	gp, wp := got.Pages(), want.Pages()
	if !slices.Equal(bpSet(gp), bpSet(wp)) {
		t.Fatalf("%s: Pages() = %v, want the ids %v", what, gp, wp)
	}
	if len(wp) > 0 && wp[0] == want.RID().Page && gp[0] != wp[0] {
		t.Fatalf("%s: Pages() = %v, want the new slotted page %d first", what, gp, wp[0])
	}
}

// bpRun checks one batch on heap a against direct Inserts on twin b, which
// was built by the same calls. A's NumPages and non-slotted pages are taken
// before Begin; a's pages never change while the batch is open.
type bpRun struct {
	t      *testing.T
	pa, pb *storage.Pool
	a, b   *storage.Heap
	batch  *storage.Batch
	nA     int
	notSl  map[storage.PageID]bool // pages of a that LoadSlottedPage refuses
	made   map[storage.PageID]bool // pages an earlier change made slotted
	used   map[storage.PageID]bool // ids in earlier changes' Pages()
	newIDs []storage.PageID        // ids >= nA, in plan order
	got    []storage.Change        // successful changes, in plan order
	rids   []storage.RID           // b's RIDs for them
}

func bpStart(t *testing.T, pa *storage.Pool, a *storage.Heap, pb *storage.Pool, b *storage.Heap) *bpRun {
	t.Helper()
	r := &bpRun{t: t, pa: pa, pb: pb, a: a, b: b,
		notSl: map[storage.PageID]bool{}, made: map[storage.PageID]bool{}, used: map[storage.PageID]bool{}}
	if na, nb := heapPages(t, pa, a), heapPages(t, pb, b); na != nb {
		t.Fatalf("test bug: twins have %d and %d pages", na, nb)
	}
	r.nA = heapPages(t, pa, a)
	for _, id := range fpNotSlotted(t, pa, a, "before Begin") {
		r.notSl[id] = true
	}
	r.batch = bpBegin(t, pa, a)
	return r
}

// plan plans row on a and inserts it into b directly. Both must fail with the
// same error kind, or both succeed with the rules of acceptance lines 3-6.
// It returns the Change and whether it succeeded.
func (r *bpRun) plan(cols []value.Kind, row []value.Value) (storage.Change, bool) {
	t := r.t
	t.Helper()
	what := fmt.Sprintf("plan #%d %s", len(r.got), bpShow(row))
	nB0 := heapPages(t, r.pb, r.b)
	ch, ea := r.batch.PlanInsert(cols, row)
	heapPinned0(t, r.pa, what+": PlanInsert")
	rid, eb := r.b.Insert(cols, row)
	heapPinned0(t, r.pb, what+": twin Insert")
	if ka, kb := opErrKind(ea), opErrKind(eb); ka != kb {
		t.Fatalf("%s: PlanInsert error %s (%v), direct Insert error %s (%v)", what, ka, ea, kb, eb)
	}
	if n := heapPages(t, r.pa, r.a); n != r.nA {
		t.Fatalf("%s: NumPages of the planning heap = %d, want %d (unchanged)", what, n, r.nA)
	}
	if ea != nil {
		return storage.Change{}, false
	}
	nB1 := heapPages(t, r.pb, r.b)
	bpWantInsert(t, what, ch)
	if ch.RID() != rid {
		t.Fatalf("%s: RID() = %v, direct Insert returned %v", what, ch.RID(), rid)
	}
	pages := ch.Pages()
	var fresh []storage.PageID
	seen := map[storage.PageID]bool{}
	for _, id := range pages {
		if seen[id] {
			t.Fatalf("%s: Pages() = %v repeats page %d", what, pages, id)
		}
		seen[id] = true
		if r.used[id] {
			t.Fatalf("%s: Pages() = %v takes page %d, already taken by an earlier change", what, pages, id)
		}
		switch {
		case int(id) >= nB0:
			fresh = append(fresh, id)
		case int(id) >= r.nA:
			t.Fatalf("%s: Pages() = %v names page %d, beyond the file but before the direct Insert's NumPages %d", what, pages, id, nB0)
		case !r.notSl[id] || r.made[id]:
			t.Fatalf("%s: Pages() = %v takes page %d, a slotted page", what, pages, id)
		}
	}
	var want []storage.PageID
	for id := nB0; id < nB1; id++ {
		want = append(want, storage.PageID(id))
	}
	if !slices.Equal(bpSet(fresh), want) {
		t.Fatalf("%s: ids >= %d in Pages() = %v are %v, want %v (the pages the direct Insert appended)", what, nB0, pages, fresh, want)
	}
	isNew := !r.made[rid.Page] && (int(rid.Page) >= r.nA || r.notSl[rid.Page])
	wantLen := bpChains(row)
	if isNew {
		wantLen++
	}
	if len(pages) != wantLen {
		t.Fatalf("%s: Pages() = %v, want %d ids (new slotted page %v, %d overflow pages)", what, pages, wantLen, isNew, bpChains(row))
	}
	if isNew {
		if pages[0] != rid.Page {
			t.Fatalf("%s: Pages() = %v, want the new slotted page %d first", what, pages, rid.Page)
		}
		r.made[rid.Page] = true
	}
	for _, id := range pages {
		r.used[id] = true
	}
	r.newIDs = append(r.newIDs, bpSet(fresh)...)
	r.got = append(r.got, ch)
	r.rids = append(r.rids, rid)
	return ch, true
}

// planAll plans every row with cols.
func (r *bpRun) planAll(cols []value.Kind, rows [][]value.Value) {
	r.t.Helper()
	for _, row := range rows {
		r.plan(cols, row)
	}
}

// finish checks that a is unchanged and that its new page ids are
// consecutive from nA, then aborts.
func (r *bpRun) finish(before bpSnap) {
	t := r.t
	t.Helper()
	bpUnchanged(t, r.pa, r.a, before, "batch open")
	for i, id := range r.newIDs {
		if int(id) != r.nA+i {
			t.Fatalf("new page ids across the batch = %v, want %d, %d, ... in plan order", r.newIDs, r.nA, r.nA+1)
		}
	}
	bpAbort(t, r.pa, r.batch)
}

// bpTwinsOf builds two heaps with build, each on its own pool.
func bpTwinsOf(t *testing.T, build func(t *testing.T, p *storage.Pool, h *storage.Heap)) (*storage.Pool, *storage.Heap, *storage.Pool, *storage.Heap) {
	t.Helper()
	pa, a := heapNew(t)
	pb, b := heapNew(t)
	build(t, pa, a)
	build(t, pb, b)
	return pa, a, pb, b
}

// bpPlanned plans rows on a batch of heap a against twin b, checks a is
// unchanged, aborts, and returns the batch's run.
func bpPlanned(t *testing.T, build func(t *testing.T, p *storage.Pool, h *storage.Heap), cols []value.Kind, rows [][]value.Value) *bpRun {
	t.Helper()
	pa, a, pb, b := bpTwinsOf(t, build)
	before := bpSnapshot(t, pa, a)
	r := bpStart(t, pa, a, pb, b)
	r.planAll(cols, rows)
	r.finish(before)
	return r
}

func bpNoBuild(*testing.T, *storage.Pool, *storage.Heap) {}

// bpMixed builds the opBuildMixed heap for seed: inserts, forwarding
// updates, spilled values, deletes that free chains, failed calls.
func bpMixed(seed int64, ops int) func(t *testing.T, p *storage.Pool, h *storage.Heap) {
	return func(t *testing.T, p *storage.Pool, h *storage.Heap) {
		t.Helper()
		// opBuildMixed makes its own heap, so replay it onto h.
		rng := rand.New(rand.NewSource(seed))
		m := ovNewModel(ovIT2, nil)
		var live []storage.RID
		for op := 0; op < ops; op++ {
			r := rng.Intn(100)
			switch {
			case r < 45 || len(live) == 0:
				row := ovRandRow(rng, op)
				if rng.Intn(3) == 0 {
					row = opRow(op, rng.Intn(40), -1)
				}
				live = append(live, fpIns(t, p, h, m, row))
			case r < 75:
				rid := live[rng.Intn(len(live))]
				row := ovRandRow(rng, op)
				updUpdate(t, p, h, ovIT2, rid, row)
				m.add(rid, row)
			case r < 95:
				i := rng.Intn(len(live))
				fpDel(t, p, h, m, live[i])
				live[i] = live[len(live)-1]
				live = live[:len(live)-1]
			default:
				ovInsertFails[*dberr.TypeError](t, p, h, ovIT2, opBadRow())
			}
		}
	}
}

// bpLenRows are [INTEGER, TEXT] rows with TEXT lengths cycling through lens,
// rounds times.
func bpLenRows(rounds int, lens ...int) [][]value.Value {
	var out [][]value.Value
	for r := 0; r < rounds; r++ {
		for _, l := range lens {
			i := len(out)
			out = append(out, ovRow(i, ovBytes(1000+i, l)))
		}
	}
	return out
}

// bpEdgeLens are the TEXT lengths the step names.
var bpEdgeLens = []int{255, 256, 257, 256 + ovO, 256 + ovO + 1}

// --- acceptance 1: three small rows on a new heap -----------------------------

func TestBatchThreeSmallRows(t *testing.T) {
	p, h := heapNew(t)
	cols := []value.Kind{value.KindInt}
	b := bpBegin(t, p, h)
	var chs []storage.Change
	for i := 0; i < 3; i++ {
		chs = append(chs, bpPlan(t, p, b, cols, []value.Value{value.Int(int64(i))}))
		fpWantPages(t, p, h, 0, fmt.Sprintf("after plan %d", i))
	}
	for i, ch := range chs {
		if want := (storage.RID{Page: 0, Slot: storage.SlotID(i)}); ch.RID() != want {
			t.Fatalf("change %d: RID() = %v, want %v", i, ch.RID(), want)
		}
	}
	if got := chs[0].Pages(); !slices.Equal(got, []storage.PageID{0}) {
		t.Fatalf("change 0: Pages() = %v, want [0]", got)
	}
	for i := 1; i < 3; i++ {
		if got := chs[i].Pages(); len(got) != 0 {
			t.Fatalf("change %d: Pages() = %v, want none", i, got)
		}
	}
	bpAbort(t, p, b)
	fpWantPages(t, p, h, 0, "after Abort")
}

func TestBatchChangeKindsDistinct(t *testing.T) {
	ks := []storage.ChangeKind{storage.ChangeInsert, storage.ChangeUpdate, storage.ChangeDelete}
	for i := range ks {
		if int(ks[i]) != i {
			t.Fatalf("change kind %d has value %d, want %d (iota order)", i, ks[i], i)
		}
	}
}

// --- acceptance 2: first row spills on a new heap -------------------------------

func TestBatchFirstRowSpills(t *testing.T) {
	cases := []struct {
		n, k int
	}{
		{257, 1}, {256 + ovO, 1}, {256 + ovO + 1, 2}, {256 + 2*ovO, 2}, {256 + 2*ovO + 1, 3},
	}
	for _, c := range cases {
		for _, shape := range []string{"TEXT", "INTEGER,TEXT,TEXT"} {
			t.Run(fmt.Sprintf("len %d %s", c.n, shape), func(t *testing.T) {
				if ovChain(c.n) != c.k {
					t.Fatalf("test bug: %d bytes need %d pages", c.n, ovChain(c.n))
				}
				cols := []value.Kind{value.KindText}
				row := []value.Value{value.Text(ovBytes(c.n, c.n))}
				if shape != "TEXT" {
					cols, row = ovIT2, opRow(3, 10, c.n)
				}
				p, h := heapNew(t)
				b := bpBegin(t, p, h)
				ch := bpPlan(t, p, b, cols, row)
				if ch.RID() != (storage.RID{}) {
					t.Fatalf("RID() = %v, want {0 0}", ch.RID())
				}
				got := ch.Pages()
				if len(got) != 1+c.k || got[0] != 0 {
					t.Fatalf("Pages() = %v, want 0 then %d overflow pages", got, c.k)
				}
				var want []storage.PageID
				for i := 1; i <= c.k; i++ {
					want = append(want, storage.PageID(i))
				}
				if s := bpSet(got[1:]); !slices.Equal(s, want) {
					t.Fatalf("Pages() = %v, want 0 then the ids %v in some order", got, want)
				}
				fpWantPages(t, p, h, 0, "after planning")
				bpAbort(t, p, b)
			})
		}
	}
}

// --- acceptances 3 and 4: planned inserts go where direct Inserts go --------------

func TestBatchMatchesDirectMixedHeaps(t *testing.T) {
	for _, seed := range []int64{16, 1600, 77} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed * 3))
			var rows [][]value.Value
			for i := 0; i < 60; i++ {
				switch rng.Intn(10) {
				case 0:
					rows = append(rows, opBadRow())
				case 1:
					rows = append(rows, []value.Value{value.Int(1), value.Text(ovBytes(i, fpMax(2)))})
				case 2, 3:
					rows = append(rows, opRow(5000+i, rng.Intn(40), -1))
				default:
					rows = append(rows, ovRandRow(rng, 5000+i))
				}
			}
			r := bpPlanned(t, bpMixed(seed, 500), ovIT2, rows)
			if len(r.got) < 40 {
				t.Fatalf("test bug: only %d successful plans", len(r.got))
			}
		})
	}
}

func TestBatchFillsPageZero(t *testing.T) {
	n := heapRowsToFill(t, 1, 100)
	var rows [][]value.Value
	for i := 0; i < n+3; i++ {
		rows = append(rows, heapTextRow(i, 100))
	}
	r := bpPlanned(t, bpNoBuild, heapIT, rows)
	for i, ch := range r.got {
		switch {
		case i < n:
			if ch.RID().Page != 0 {
				t.Fatalf("change %d: RID() = %v, want page 0", i, ch.RID())
			}
		case i == n:
			if ch.RID() != (storage.RID{Page: 1, Slot: 0}) {
				t.Fatalf("change %d (first that doesn't fit page 0): RID() = %v, want {1 0}", i, ch.RID())
			}
			if got := ch.Pages(); !slices.Equal(got, []storage.PageID{1}) {
				t.Fatalf("change %d: Pages() = %v, want [1]", i, got)
			}
		default:
			if ch.RID().Page != 1 || len(ch.Pages()) != 0 {
				t.Fatalf("change %d: RID() = %v, Pages() = %v, want page 1 and none", i, ch.RID(), ch.Pages())
			}
		}
	}

	// The same with page 0 filled directly before Begin, all but one row.
	pre := func(t *testing.T, p *storage.Pool, h *storage.Heap) { heapFill(t, p, h, n-1, 100) }
	r = bpPlanned(t, pre, heapIT, [][]value.Value{heapTextRow(n-1, 100), heapTextRow(n, 100), heapTextRow(n+1, 100)})
	if r.got[0].RID().Page != 0 || r.got[1].RID() != (storage.RID{Page: 1}) || !slices.Equal(r.got[1].Pages(), []storage.PageID{1}) {
		t.Fatalf("after %d direct rows: RIDs %v %v, Pages %v, want the last row of page 0, then {1 0} with [1]", n-1, r.got[0].RID(), r.got[1].RID(), r.got[1].Pages())
	}
}

func TestBatchMaxRowSize(t *testing.T) {
	type sized struct {
		cols []value.Kind
		row  []value.Value
	}
	mk := func(n int) sized {
		c, r := heapIntBoolRow(t, n)
		return sized{c, r}
	}
	smallC, smallR := heapIntBoolRow(t, 20)
	seqs := map[string][]sized{
		"max-1, max":            {mk(storage.MaxRowSize - 1), mk(storage.MaxRowSize)},
		"max, max-1, max":       {mk(storage.MaxRowSize), mk(storage.MaxRowSize - 1), mk(storage.MaxRowSize)},
		"small, max, small":     {{smallC, smallR}, mk(storage.MaxRowSize), {smallC, smallR}},
		"small, max-1, small":   {{smallC, smallR}, mk(storage.MaxRowSize - 1), {smallC, smallR}},
		"max+1 between":         {mk(storage.MaxRowSize), mk(storage.MaxRowSize + 1), mk(storage.MaxRowSize - 1)},
		"max-1 after max+1 x 2": {mk(storage.MaxRowSize + 1), mk(storage.MaxRowSize + 1), mk(storage.MaxRowSize - 1), {smallC, smallR}},
	}
	for name, seq := range seqs {
		for _, build := range []struct {
			name string
			fn   func(t *testing.T, p *storage.Pool, h *storage.Heap)
		}{{"new heap", bpNoBuild}, {"mixed heap", bpMixed(160, 200)}} {
			t.Run(name+" on "+build.name, func(t *testing.T) {
				pa, a, pb, b := bpTwinsOf(t, build.fn)
				before := bpSnapshot(t, pa, a)
				r := bpStart(t, pa, a, pb, b)
				for _, s := range seq {
					r.plan(s.cols, s.row)
				}
				r.finish(before)
			})
		}
	}
}

func TestBatchTextLengthEdges(t *testing.T) {
	for _, build := range []struct {
		name string
		fn   func(t *testing.T, p *storage.Pool, h *storage.Heap)
	}{{"new heap", bpNoBuild}, {"mixed heap", bpMixed(1616, 400)}} {
		t.Run(build.name, func(t *testing.T) {
			r := bpPlanned(t, build.fn, heapIT, bpLenRows(10, bpEdgeLens...))
			if len(r.got) != 10*len(bpEdgeLens) {
				t.Fatalf("%d of %d plans succeeded", len(r.got), 10*len(bpEdgeLens))
			}
		})
		for _, l := range bpEdgeLens {
			t.Run(fmt.Sprintf("%s, only length %d", build.name, l), func(t *testing.T) {
				bpPlanned(t, build.fn, heapIT, bpLenRows(30, l))
			})
		}
	}
}

// One deleted slot on page 0, the last slotted page 1: the first planned row
// of the deleted row's size takes the slot, the second goes elsewhere.
func TestBatchDeletedSlotReusedOnce(t *testing.T) {
	n2 := heapRowsToFill(t, 2, 100)
	for _, idx := range []int{0, 5, n2/2 - 1} {
		t.Run(fmt.Sprintf("row %d deleted", idx), func(t *testing.T) {
			var gone storage.RID
			build := func(t *testing.T, p *storage.Pool, h *storage.Heap) {
				es := heapFill(t, p, h, n2-2, 100)
				if es[idx].rid.Page != 0 || es[len(es)-1].rid.Page != 1 {
					t.Fatalf("test bug: row %d on page %d, last row on page %d", idx, es[idx].rid.Page, es[len(es)-1].rid.Page)
				}
				gone = es[idx].rid
				heapDelete(t, p, h, gone)
			}
			rows := [][]value.Value{heapTextRow(9000, 100), heapTextRow(9001, 100), heapTextRow(9002, 100)}
			r := bpPlanned(t, build, heapIT, rows)
			if r.got[0].RID() != gone {
				t.Fatalf("first planned row: RID() = %v, want the deleted slot %v", r.got[0].RID(), gone)
			}
			for i := 1; i < 3; i++ {
				if r.got[i].RID() == gone || r.got[i].RID().Page == 0 {
					t.Fatalf("planned row %d: RID() = %v, want a slot on page 1 (the deleted slot %v is taken)", i, r.got[i].RID(), gone)
				}
			}
		})
	}
}

// bpLargest returns the largest heapIntBoolRow size whose direct Insert, on a
// heap built by build, lands on page `on`.
func bpLargest(t *testing.T, build func(t *testing.T, p *storage.Pool, h *storage.Heap), on storage.PageID) int {
	t.Helper()
	lands := func(n int) bool {
		p, h := heapNew(t)
		build(t, p, h)
		c, r := heapIntBoolRow(t, n)
		return heapInsert(t, p, h, c, r).Page == on
	}
	lo, hi := 4, storage.MaxRowSize
	if !lands(lo) || lands(hi) {
		t.Fatalf("test bug: size %d lands %v, size %d lands %v on page %d", lo, lands(lo), hi, lands(hi), on)
	}
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		if lands(mid) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// Page 0 partly filled with k rows of size s, then rows of the largest size
// that still fits, one byte less and one byte more, then more rows. The
// prefix is either made directly before Begin or planned in the same batch.
func TestBatchExactPageLimit(t *testing.T) {
	cases := []struct{ s, k int }{{4, 250}, {8, 200}, {9, 150}, {12, 100}, {37, 60}, {200, 12}, {1000, 3}, {1500, 2}}
	for _, c := range cases {
		sc, sr := heapIntBoolRow(t, c.s)
		prefix := func(t *testing.T, p *storage.Pool, h *storage.Heap) {
			for i := 0; i < c.k; i++ {
				if rid := heapInsert(t, p, h, sc, sr); rid.Page != 0 {
					t.Fatalf("test bug: prefix row %d of size %d on page %d", i, c.s, rid.Page)
				}
			}
		}
		withDelete := func(t *testing.T, p *storage.Pool, h *storage.Heap) {
			prefix(t, p, h)
			heapDelete(t, p, h, storage.RID{Page: 0, Slot: storage.SlotID(c.k / 2)})
		}
		for _, v := range []struct {
			name  string
			build func(t *testing.T, p *storage.Pool, h *storage.Heap)
		}{{"plain", prefix}, {"one deleted", withDelete}} {
			l := bpLargest(t, v.build, 0)
			for _, x := range []int{l - 1, l, l + 1} {
				xc, xr := heapIntBoolRow(t, x)
				t.Run(fmt.Sprintf("%s s=%d k=%d then %d (largest %d), prefix direct", v.name, c.s, c.k, x, l), func(t *testing.T) {
					pa, a, pb, b := bpTwinsOf(t, v.build)
					before := bpSnapshot(t, pa, a)
					r := bpStart(t, pa, a, pb, b)
					ch, _ := r.plan(xc, xr)
					if wantPage := storage.PageID(0); (x <= l) != (ch.RID().Page == wantPage) {
						t.Fatalf("row of %d bytes (largest fitting %d): RID() = %v", x, l, ch.RID())
					}
					r.plan(sc, sr)
					r.plan(xc, xr)
					r.plan(sc, sr)
					r.finish(before)
				})
				if v.name != "plain" {
					continue
				}
				t.Run(fmt.Sprintf("s=%d k=%d then %d (largest %d), prefix planned", c.s, c.k, x, l), func(t *testing.T) {
					pa, a, pb, b := bpTwinsOf(t, bpNoBuild)
					before := bpSnapshot(t, pa, a)
					r := bpStart(t, pa, a, pb, b)
					for i := 0; i < c.k; i++ {
						r.plan(sc, sr)
					}
					ch, _ := r.plan(xc, xr)
					if (x <= l) != (ch.RID().Page == 0) {
						t.Fatalf("planned row of %d bytes (largest fitting %d): RID() = %v", x, l, ch.RID())
					}
					r.plan(sc, sr)
					r.plan(xc, xr)
					r.finish(before)
				})
			}
		}
	}
}

// Small rows (smaller than a forwarding stub) planned until several pages
// fill, on a new heap.
func TestBatchSmallestRowsFillPages(t *testing.T) {
	for _, s := range []int{4, 5, 8, 9, 10} {
		t.Run(fmt.Sprintf("size %d", s), func(t *testing.T) {
			c, row := heapIntBoolRow(t, s)
			var rows [][]value.Value
			for i := 0; i < 700; i++ {
				rows = append(rows, row)
			}
			r := bpPlanned(t, bpNoBuild, c, rows)
			if last := r.got[len(r.got)-1].RID().Page; last < 1 {
				t.Fatalf("test bug: 700 rows of %d bytes stayed on page %d", s, last)
			}
		})
	}
}

// --- acceptance 5: free pages ------------------------------------------------

// bpFreeHeap builds a 16-TEXT heap where page 0 holds a 100-byte row and a
// deleted spilled row whose 3-page chain (pages 1-3) is free, and page 4 is
// full. A MaxRowSize row then fits on neither slotted page.
func bpFreeHeap(t *testing.T, p *storage.Pool, h *storage.Heap) {
	t.Helper()
	x := heapInsert(t, p, h, fpT16, fpLong(1, fpMax(3)))
	heapInsert(t, p, h, fpT16, fpWide(t, 2, 100))
	if y := heapInsert(t, p, h, fpT16, fpWide(t, 3, storage.MaxRowSize)); y.Page != 4 {
		t.Fatalf("test bug: big row on page %d, want 4", y.Page)
	}
	heapDelete(t, p, h, x)
	if n := heapPages(t, p, h); n != 5 {
		t.Fatalf("test bug: %d pages, want 5", n)
	}
}

// bpWideSpill is a 16-TEXT row whose first value is a TEXT of tail bytes
// (spilled) and whose inline part encodes to exactly n bytes.
func bpWideSpill(t *testing.T, seed, n, tail int) []value.Value {
	t.Helper()
	for base := 256; base >= 0; base-- {
		for last := 0; last <= 256; last++ {
			row := make([]value.Value, 16)
			row[0] = value.Text(ovBytes(seed, tail))
			inline := make([]value.Value, 16)
			inline[0] = value.Text(ovBytes(seed, 264))
			for i := 1; i < 15; i++ {
				row[i] = value.Text(ovBytes(seed*31+i, base))
				inline[i] = row[i]
			}
			row[15] = value.Text(ovBytes(seed*31+15, last))
			inline[15] = row[15]
			enc, err := storage.EncodeRow(fpT16, inline)
			if err != nil {
				t.Fatalf("EncodeRow: %v", err)
			}
			if len(enc) == n {
				return row
			}
		}
	}
	t.Fatalf("test bug: no spilled 16-TEXT row is %d bytes inline", n)
	return nil
}

func TestBatchNewSlottedPageTakesLowestFreePage(t *testing.T) {
	big := func(i int) []value.Value { return fpWide(t, 10+i, storage.MaxRowSize) }
	t.Run("four big rows", func(t *testing.T) {
		rows := [][]value.Value{big(0), big(1), big(2), big(3)}
		r := bpPlanned(t, bpFreeHeap, fpT16, rows)
		for i, want := range []storage.PageID{1, 2, 3, 5} {
			ch := r.got[i]
			if ch.RID() != (storage.RID{Page: want}) || !slices.Equal(ch.Pages(), []storage.PageID{want}) {
				t.Fatalf("big row %d: RID() = %v, Pages() = %v, want {%d 0} and [%d]", i, ch.RID(), ch.Pages(), want, want)
			}
		}
	})
	t.Run("big row with a spilled value", func(t *testing.T) {
		row := bpWideSpill(t, 20, storage.MaxRowSize-8, fpMax(2))
		r := bpPlanned(t, bpFreeHeap, fpT16, [][]value.Value{row, big(5)})
		ch := r.got[0]
		got := ch.Pages()
		if ch.RID() != (storage.RID{Page: 1}) || len(got) != 3 || got[0] != 1 || !slices.Equal(bpSet(got[1:]), []storage.PageID{2, 3}) {
			t.Fatalf("RID() = %v, Pages() = %v, want {1 0} and 1 then {2, 3}", ch.RID(), got)
		}
		if next := r.got[1]; next.RID() != (storage.RID{Page: 5}) || !slices.Equal(next.Pages(), []storage.PageID{5}) {
			t.Fatalf("next big row: RID() = %v, Pages() = %v, want {5 0} and [5]", next.RID(), next.Pages())
		}
	})
}

// F free pages, no new slotted page needed: plans needing F overflow pages in
// total take only free pages, each once; the next ones take NumPages, then
// NumPages+1.
func TestBatchFreePagesThenNewPages(t *testing.T) {
	split := map[string][]int{
		"one row of F": {12},
		"single pages": {1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1},
		"3+2+1+4+2":    {3, 2, 1, 4, 2},
		"2 then 10":    {2, 10},
		"11 then 1":    {11, 1},
	}
	for name, ks := range split {
		for _, then := range []string{"two rows of 1", "one row of 2"} {
			t.Run(name+", then "+then, func(t *testing.T) {
				pa, a := opMixedHeap(t, true)
				pb, b := opMixedHeap(t, true)
				n := heapPages(t, pa, a)
				free := opPick(t, pa, a, 'n')
				if len(free) != 12 {
					t.Fatalf("test bug: %d free pages, want 12", len(free))
				}
				isFree := map[storage.PageID]bool{}
				for _, id := range free {
					isFree[id] = true
				}
				before := bpSnapshot(t, pa, a)
				r := bpStart(t, pa, a, pb, b)
				for i, k := range ks {
					ch, ok := r.plan(ovIT2, opRow(300+i, 10, fpMax(k)))
					if !ok {
						t.Fatalf("plan %d failed", i)
					}
					if len(ch.Pages()) != k {
						t.Fatalf("plan %d: Pages() = %v, want %d free pages (no new slotted page)", i, ch.Pages(), k)
					}
					for _, id := range ch.Pages() {
						if int(id) >= n || !isFree[id] {
							t.Fatalf("plan %d: Pages() = %v names page %d, not one of the free pages %v", i, ch.Pages(), id, free)
						}
					}
				}
				if then == "two rows of 1" {
					c1, _ := r.plan(ovIT2, opRow(400, 10, fpMin(1)))
					c2, _ := r.plan(ovIT2, opRow(401, 10, fpMin(1)))
					if !slices.Equal(c1.Pages(), []storage.PageID{storage.PageID(n)}) || !slices.Equal(c2.Pages(), []storage.PageID{storage.PageID(n + 1)}) {
						t.Fatalf("after the free pages: Pages() = %v then %v, want [%d] then [%d]", c1.Pages(), c2.Pages(), n, n+1)
					}
				} else {
					c, _ := r.plan(ovIT2, opRow(400, 10, fpMax(2)))
					if !slices.Equal(bpSet(c.Pages()), []storage.PageID{storage.PageID(n), storage.PageID(n + 1)}) {
						t.Fatalf("after the free pages: Pages() = %v, want the ids %d and %d", c.Pages(), n, n+1)
					}
				}
				fpWantPages(t, pa, a, n, "planning heap")
				r.finish(before)
			})
		}
	}
}

// --- acceptance 6: new page ids are consecutive ---------------------------------

func TestBatchNewPageIDsConsecutive(t *testing.T) {
	build := func(t *testing.T, p *storage.Pool, h *storage.Heap) {
		heapFill(t, p, h, 50, 100)
	}
	big := func(i int) []value.Value { return opRow(i, 256, 256) }
	rows := [][]value.Value{
		opRow(1, 10, fpMax(2)), big(2), opRow(3, fpMin(1), fpMin(3)), big(4), big(5),
		opRow(6, 5, 5), big(7), opRow(8, fpMax(1), -1), big(9), big(10), big(11), big(12), big(13),
		opRow(14, -1, fpMax(4)), big(15),
	}
	r := bpPlanned(t, build, ovIT2, rows)
	if len(r.newIDs) < 12 {
		t.Fatalf("test bug: only %d new pages", len(r.newIDs))
	}
	for i, id := range r.newIDs {
		if int(id) != r.nA+i {
			t.Fatalf("new ids in plan order %v, want %d, %d, ...", r.newIDs, r.nA, r.nA+1)
		}
	}
}

// --- acceptance 7: planning changes nothing visible -------------------------------

func TestBatchInvisible(t *testing.T) {
	for _, seed := range []int64{7, 70} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			p, h := heapNew(t)
			bpMixed(seed, 400)(t, p, h)
			n := heapPages(t, p, h)
			free := len(fpNotSlotted(t, p, h, "built"))
			if free == 0 {
				t.Fatalf("test bug: no non-slotted pages")
			}
			// Every RID to probe: every slot that exists, one past each page's
			// slot count, and pages past the end.
			var probe []storage.RID
			for id := 0; id < n; id++ {
				buf := updPageBytes(t, p, h, storage.PageID(id))
				cnt := 0
				if pg, err := storage.LoadSlottedPage(buf); err == nil {
					cnt = pg.SlotCount()
				}
				for s := 0; s <= cnt; s++ {
					probe = append(probe, storage.RID{Page: storage.PageID(id), Slot: storage.SlotID(s)})
				}
			}
			probe = append(probe, storage.RID{Page: storage.PageID(n)}, storage.RID{Page: storage.PageID(n + 3), Slot: 2})
			want := make([]opObs, len(probe))
			for i, rid := range probe {
				want[i] = opObserve(t, p, h, rid)
			}
			scan := heapScanAll(t, p, h, ovIT2)
			before := bpSnapshot(t, p, h)
			if err := p.FlushFile(h.File()); err != nil {
				t.Fatalf("FlushFile: %v", err)
			}

			b := bpBegin(t, p, h)
			rng := rand.New(rand.NewSource(seed))
			var planned []storage.Change
			for i := 0; i < 40; i++ {
				planned = append(planned, bpPlan(t, p, b, ovIT2, ovRandRow(rng, 7000+i)))
			}
			// planned inserts on new pages, free pages and existing pages
			onNew, taken := false, false
			for _, ch := range planned {
				for _, id := range ch.Pages() {
					onNew = onNew || int(id) >= n
					taken = taken || int(id) < n
				}
			}
			if !onNew || !taken {
				t.Fatalf("test bug: plans took new pages %v, free pages %v", onNew, taken)
			}

			// IsDirty first: reading a page through the pool dirties it.
			for id := 0; id < n; id++ {
				d, err := p.IsDirty(h.File(), storage.PageID(id))
				if err != nil {
					t.Fatalf("IsDirty(%d): %v", id, err)
				}
				if d {
					t.Fatalf("page %d is dirty after Begin and PlanInsert (flushed before Begin)", id)
				}
			}
			bpUnchanged(t, p, h, before, "batch open")
			for i, rid := range probe {
				got := opObserve(t, p, h, rid)
				if got.getErr != want[i].getErr || got.locErr != want[i].locErr || got.loc != want[i].loc {
					t.Fatalf("batch open: Get/Locate(%v) = (%s, %v %s), before Begin (%s, %v %s)", rid, got.getErr, got.loc, got.locErr, want[i].getErr, want[i].loc, want[i].locErr)
				}
				if got.getErr == "nil" {
					heapWantRow(t, fmt.Sprintf("batch open: Get(%v)", rid), got.row, want[i].row)
				}
			}
			heapWantEntries(t, "batch open: scan", heapScanAll(t, p, h, ovIT2), scan)
			for _, ch := range planned {
				updGetFails(t, p, h, ovIT2, ch.RID())
				updLocateFails(t, p, h, ch.RID())
			}
			bpAbort(t, p, b)
			bpUnchanged(t, p, h, before, "after Abort")
		})
	}
}

// Get and Locate on a planned RID fail whether it is a new slot on an
// existing page, a deleted slot, or a slot on a page beyond the file.
func TestBatchPlannedRIDNotReadable(t *testing.T) {
	p, h := heapNew(t)
	es := heapFill(t, p, h, 10, 100)
	heapDelete(t, p, h, es[3].rid)
	b := bpBegin(t, p, h)
	reused := bpPlan(t, p, b, heapIT, heapTextRow(100, 100))
	if reused.RID() != es[3].rid {
		t.Fatalf("RID() = %v, want the deleted slot %v", reused.RID(), es[3].rid)
	}
	newSlot := bpPlan(t, p, b, heapIT, heapTextRow(101, 100))
	if newSlot.RID() != (storage.RID{Page: 0, Slot: 10}) {
		t.Fatalf("RID() = %v, want {0 10}", newSlot.RID())
	}
	c, row := heapIntBoolRow(t, storage.MaxRowSize)
	newPage := bpPlan(t, p, b, c, row)
	if newPage.RID() != (storage.RID{Page: 1}) {
		t.Fatalf("RID() = %v, want {1 0}", newPage.RID())
	}
	for _, ch := range []storage.Change{reused, newSlot, newPage} {
		updGetFails(t, p, h, heapIT, ch.RID())
		updLocateFails(t, p, h, ch.RID())
	}
	bpAbort(t, p, b)
}

// --- acceptance 8: failed plans ----------------------------------------------------

func TestBatchFailedPlanReservesNothing(t *testing.T) {
	big := []value.Value{value.Int(1), value.Text(ovBytes(1, fpMax(2))), value.Text(ovBytes(2, fpMax(1)))}
	sixteen := ovTexts(4, 16, 1000)
	bc, brow := heapIntBoolRow(t, storage.MaxRowSize+1)
	type bad struct {
		name    string
		cols    []value.Kind
		row     []value.Value
		typeErr bool
	}
	bads := []bad{
		{"16 TEXT of 1000 bytes", fpT16, sixteen, false},
		{"MaxRowSize+1 bytes", bc, brow, false},
	}
	for _, br := range ovBadRows() {
		bads = append(bads, bad{br.name, ovIT2, br.row, br.typeErr})
	}
	nextRows := [][]value.Value{opRow(1, 20, -1), big, opRow(3, 256, 256)}
	builds := []struct {
		name string
		fn   func(t *testing.T, p *storage.Pool, h *storage.Heap)
	}{{"new heap", bpNoBuild}, {"mixed heap", bpMixed(88, 300)}}
	for _, bd := range bads {
		for _, build := range builds {
			for _, earlier := range []int{0, 1, 6} {
				t.Run(fmt.Sprintf("%s on %s after %d plans", bd.name, build.name, earlier), func(t *testing.T) {
					// The twin batch plans the same rows without the failed call.
					pa, a, pt, tw := bpTwinsOf(t, build.fn)
					before := bpSnapshot(t, pa, a)
					ba, bt := bpBegin(t, pa, a), bpBegin(t, pt, tw)
					for i := 0; i < earlier; i++ {
						row := opRow(50+i, 10*i, fpMin(1+i%2))
						bpSameChange(t, fmt.Sprintf("earlier plan %d", i), bpPlan(t, pa, ba, ovIT2, row), bpPlan(t, pt, bt, ovIT2, row))
					}
					if bd.typeErr {
						bpPlanFails[*dberr.TypeError](t, pa, ba, bd.cols, bd.row, bd.name)
					} else {
						bpPlanFails[*dberr.ExecError](t, pa, ba, bd.cols, bd.row, bd.name)
					}
					bpBeginFails(t, pa, a, "after a failed plan the batch is still open")
					for i, row := range nextRows {
						bpSameChange(t, fmt.Sprintf("plan %d after the failed call", i), bpPlan(t, pa, ba, ovIT2, row), bpPlan(t, pt, bt, ovIT2, row))
					}
					bpUnchanged(t, pa, a, before, "after the failed plan")
					bpAbort(t, pa, ba)
					bpAbort(t, pt, bt)
				})
			}
		}
	}
}

// --- acceptance 9: Begin on an open batch ---------------------------------------

func TestBatchBeginTwice(t *testing.T) {
	for _, planned := range []int{0, 3} {
		t.Run(fmt.Sprintf("%d planned", planned), func(t *testing.T) {
			pa, a, pt, tw := bpTwinsOf(t, bpMixed(9, 200))
			before := bpSnapshot(t, pa, a)
			ba, bt := bpBegin(t, pa, a), bpBegin(t, pt, tw)
			rows := bpLenRows(2, 10, fpMax(2), 257, 256)
			for i := 0; i < planned; i++ {
				bpSameChange(t, "before the second Begin", bpPlan(t, pa, ba, heapIT, rows[i]), bpPlan(t, pt, bt, heapIT, rows[i]))
			}
			bpBeginFails(t, pa, a, "second Begin")
			bpBeginFails(t, pa, a, "third Begin")
			for i := planned; i < len(rows); i++ {
				bpSameChange(t, fmt.Sprintf("plan %d after a failed Begin", i), bpPlan(t, pa, ba, heapIT, rows[i]), bpPlan(t, pt, bt, heapIT, rows[i]))
			}
			bpUnchanged(t, pa, a, before, "batch open")
			bpAbort(t, pa, ba)
			bpAbort(t, pt, bt)
		})
	}
}

// --- acceptance 10: direct writes while a batch is open ---------------------------

func TestBatchDirectWritesRefused(t *testing.T) {
	ops := []struct {
		name string
		do   func(h *storage.Heap, live storage.RID) error
	}{
		{"Insert small", func(h *storage.Heap, _ storage.RID) error {
			_, err := h.Insert(ovIT2, opRow(1, 10, -1))
			return err
		}},
		{"Insert spilled", func(h *storage.Heap, _ storage.RID) error {
			_, err := h.Insert(ovIT2, opRow(2, fpMax(3), 257))
			return err
		}},
		{"Update to a spilled row", func(h *storage.Heap, live storage.RID) error {
			return h.Update(ovIT2, live, opRow(3, fpMax(2), 256))
		}},
		{"Update to a small row", func(h *storage.Heap, live storage.RID) error {
			return h.Update(ovIT2, live, opRow(4, 1, 1))
		}},
		{"Delete", func(h *storage.Heap, live storage.RID) error { return h.Delete(live) }},
	}
	for _, op := range ops {
		for _, planned := range []int{0, 4} {
			t.Run(fmt.Sprintf("%s after %d plans", op.name, planned), func(t *testing.T) {
				pa, a, pt, tw := bpTwinsOf(t, bpMixed(10, 300))
				// A live row with a spilled value, so Update and Delete would
				// free pages.
				var live storage.RID
				found := false
				for _, e := range heapScanAll(t, pa, a, ovIT2) {
					if bpChains(e.row) > 0 {
						live, found = e.rid, true
						break
					}
				}
				if !found {
					t.Fatalf("test bug: no live spilled row")
				}
				ba, bt := bpBegin(t, pa, a), bpBegin(t, pt, tw)
				rows := bpLenRows(2, fpMax(1), 30, 256+ovO+1, 300)
				for i := 0; i < planned; i++ {
					bpSameChange(t, "before the direct call", bpPlan(t, pa, ba, heapIT, rows[i]), bpPlan(t, pt, bt, heapIT, rows[i]))
				}
				before := bpSnapshot(t, pa, a)
				for try := 0; try < 2; try++ {
					err := op.do(a, live)
					heapPinned0(t, pa, op.name)
					heapWantErr[*dberr.ExecError](t, op.name+" with a batch open", err)
					bpUnchanged(t, pa, a, before, op.name+" refused")
				}
				for i := planned; i < len(rows); i++ {
					bpSameChange(t, fmt.Sprintf("plan %d after the refused call", i), bpPlan(t, pa, ba, heapIT, rows[i]), bpPlan(t, pt, bt, heapIT, rows[i]))
				}
				bpAbort(t, pa, ba)
				bpAbort(t, pt, bt)
				// After Abort the same call works, as on the twin.
				ea, et := op.do(a, live), op.do(tw, live)
				heapPinned0(t, pa, op.name+" after Abort")
				if ea != nil || et != nil {
					t.Fatalf("%s after Abort: %v (twin %v), want success", op.name, ea, et)
				}
				if na, nt := heapPages(t, pa, a), heapPages(t, pt, tw); na != nt {
					t.Fatalf("%s after Abort: NumPages %d, twin %d", op.name, na, nt)
				}
			})
		}
	}
}

// --- acceptance 11: Abort restores everything ------------------------------------

// bpSameReads checks that a and b agree on Get and Locate of every RID in
// rids (and of every Locate target), on Scan and on NumPages.
func bpSameReads(t *testing.T, pa *storage.Pool, a *storage.Heap, pb *storage.Pool, b *storage.Heap, cols []value.Kind, rids []storage.RID, when string) {
	t.Helper()
	if na, nb := heapPages(t, pa, a), heapPages(t, pb, b); na != nb {
		t.Fatalf("%s: NumPages %d, twin %d", when, na, nb)
	}
	probe := slices.Clone(rids)
	for _, rid := range rids {
		if loc, err := b.Locate(rid); err == nil && loc != rid {
			probe = append(probe, loc)
		}
	}
	heapPinned0(t, pb, "Locate")
	for _, rid := range probe {
		ga, gea := a.Get(cols, rid)
		gb, geb := b.Get(cols, rid)
		la, lea := a.Locate(rid)
		lb, leb := b.Locate(rid)
		heapPinned0(t, pa, "Get/Locate")
		heapPinned0(t, pb, "Get/Locate")
		if opErrKind(gea) != opErrKind(geb) || opErrKind(lea) != opErrKind(leb) {
			t.Fatalf("%s: Get/Locate(%v) errors %s/%s, twin %s/%s", when, rid, opErrKind(gea), opErrKind(lea), opErrKind(geb), opErrKind(leb))
		}
		if gea == nil {
			heapWantRow(t, fmt.Sprintf("%s: Get(%v) vs twin", when, rid), ga, gb)
		}
		if lea == nil && la != lb {
			t.Fatalf("%s: Locate(%v) = %v, twin %v", when, rid, la, lb)
		}
	}
	heapWantEntries(t, when+": scan vs twin", heapScanAll(t, pa, a, cols), heapScanAll(t, pb, b, cols))
}

func TestBatchAbortRestores(t *testing.T) {
	for _, seed := range []int64{11, 1111} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			pa, a, pb, b := bpTwinsOf(t, bpMixed(seed, 400))
			before := bpSnapshot(t, pa, a)
			rng := rand.New(rand.NewSource(seed))
			var rows [][]value.Value
			for i := 0; i < 30; i++ {
				rows = append(rows, ovRandRow(rng, 8000+i))
			}
			// First batch, then a second planning the same rows.
			ba := bpBegin(t, pa, a)
			var first []storage.Change
			for _, row := range rows {
				first = append(first, bpPlan(t, pa, ba, ovIT2, row))
			}
			bpAbort(t, pa, ba)
			bpUnchanged(t, pa, a, before, "after Abort")
			ba = bpBegin(t, pa, a)
			for i, row := range rows {
				bpSameChange(t, fmt.Sprintf("plan %d in the batch after Abort", i), bpPlan(t, pa, ba, ovIT2, row), first[i])
			}
			bpAbort(t, pa, ba)
			bpUnchanged(t, pa, a, before, "after the second Abort")

			// Direct calls after Abort: same results as on twin b, which
			// never began a batch.
			var rids []storage.RID
			for _, e := range heapScanAll(t, pb, b, ovIT2) {
				rids = append(rids, e.rid)
			}
			for i, row := range rows {
				ra, ea := a.Insert(ovIT2, row)
				rb, eb := b.Insert(ovIT2, row)
				heapPinned0(t, pa, "Insert")
				if ea != nil || eb != nil || ra != rb {
					t.Fatalf("Insert %d after Abort: %v %v, twin %v %v", i, ra, ea, rb, eb)
				}
				if ra != first[i].RID() {
					t.Fatalf("Insert %d after Abort = %v, the aborted plan said %v", i, ra, first[i].RID())
				}
				rids = append(rids, ra)
			}
			for i := 0; i < 40; i++ {
				rid := rids[rng.Intn(len(rids))]
				var ea, eb error
				switch rng.Intn(3) {
				case 0:
					row := ovRandRow(rng, 9000+i)
					ea, eb = a.Update(ovIT2, rid, row), b.Update(ovIT2, rid, row)
				case 1:
					ea, eb = a.Delete(rid), b.Delete(rid)
				default:
					row := ovRandRow(rng, 9000+i)
					var ra, rb storage.RID
					ra, ea = a.Insert(ovIT2, row)
					rb, eb = b.Insert(ovIT2, row)
					if ra != rb {
						t.Fatalf("Insert after Abort = %v, twin %v", ra, rb)
					}
					rids = append(rids, ra)
				}
				heapPinned0(t, pa, "direct call")
				if opErrKind(ea) != opErrKind(eb) {
					t.Fatalf("direct call %d after Abort: error %v, twin %v", i, ea, eb)
				}
				if na, nb := heapPages(t, pa, a), heapPages(t, pb, b); na != nb {
					t.Fatalf("direct call %d after Abort: NumPages %d, twin %d", i, na, nb)
				}
			}
			bpSameReads(t, pa, a, pb, b, ovIT2, rids, "after Abort and direct calls")
		})
	}
}

// --- acceptance 12: aborted batches -------------------------------------------------

func TestBatchAbortedBatch(t *testing.T) {
	pa, a, pt, tw := bpTwinsOf(t, bpMixed(12, 200))
	before := bpSnapshot(t, pa, a)
	old := bpBegin(t, pa, a)
	bpPlan(t, pa, old, heapIT, ovRow(1, ovBytes(1, fpMax(2))))
	bpAbort(t, pa, old)
	bpPlanFails[*dberr.ExecError](t, pa, old, heapIT, ovRow(2, "x"), "aborted batch")
	bpPlanFails[*dberr.ExecError](t, pa, old, heapIT, ovRow(3, ovBytes(3, fpMax(1))), "aborted batch, spilled row")
	bpAbort(t, pa, old)
	bpUnchanged(t, pa, a, before, "second Abort")

	// Begin succeeds after Abort; the old batch's calls don't touch the new one.
	cur, twin := bpBegin(t, pa, a), bpBegin(t, pt, tw)
	rows := bpLenRows(2, 300, 10, fpMax(2))
	bpSameChange(t, "new batch, plan 0", bpPlan(t, pa, cur, heapIT, rows[0]), bpPlan(t, pt, twin, heapIT, rows[0]))
	bpAbort(t, pa, old)
	bpPlanFails[*dberr.ExecError](t, pa, old, heapIT, rows[1], "old batch while a new one is open")
	bpBeginFails(t, pa, a, "the old batch's Abort must not end the new batch")
	if _, err := a.Insert(heapIT, rows[1]); err == nil {
		t.Fatalf("Insert succeeded: the old batch's Abort ended the new batch")
	}
	heapPinned0(t, pa, "refused Insert")
	for i := 1; i < len(rows); i++ {
		bpSameChange(t, fmt.Sprintf("new batch, plan %d", i), bpPlan(t, pa, cur, heapIT, rows[i]), bpPlan(t, pt, twin, heapIT, rows[i]))
	}
	bpUnchanged(t, pa, a, before, "new batch open")
	bpAbort(t, pa, cur)
	bpAbort(t, pa, cur)
	bpAbort(t, pt, twin)
	bpUnchanged(t, pa, a, before, "after Abort")
	bpAbort(t, pa, bpBegin(t, pa, a))
}

// --- acceptance 13: empty batch on a 0-page heap -------------------------------------

func TestBatchEmptyOnNewHeap(t *testing.T) {
	for _, times := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d empty batches", times), func(t *testing.T) {
			p, h := heapNew(t)
			for i := 0; i < times; i++ {
				bpAbort(t, p, bpBegin(t, p, h))
				fpWantPages(t, p, h, 0, "after Begin and Abort")
			}
			if rid := heapInsert(t, p, h, heapIT, heapTextRow(0, 10)); rid != (storage.RID{}) {
				t.Fatalf("first Insert = %v, want {0 0}", rid)
			}
			fpWantPages(t, p, h, 1, "after the first Insert")
		})
	}
	t.Run("raw file", func(t *testing.T) {
		p := storage.NewMemPool()
		h := opOpen(t, p, p.CreateFile())
		bpAbort(t, p, bpBegin(t, p, h))
		fpWantPages(t, p, h, 0, "after Begin and Abort")
		if rid := heapInsert(t, p, h, heapIT, heapTextRow(0, 10)); rid != (storage.RID{}) {
			t.Fatalf("first Insert = %v, want {0 0}", rid)
		}
		fpWantPages(t, p, h, 1, "after the first Insert")
	})
}

// --- acceptance 14: Pages() returns a fresh slice ------------------------------------

func TestBatchPagesFreshSlice(t *testing.T) {
	p, h := heapNew(t)
	b := bpBegin(t, p, h)
	ch := bpPlan(t, p, b, heapIT, ovRow(1, ovBytes(1, fpMax(3))))
	orig := slices.Clone(ch.Pages())
	if len(orig) != 4 {
		t.Fatalf("test bug: Pages() = %v", orig)
	}
	got := ch.Pages()
	for i := range got {
		got[i] = 999
	}
	_ = append(got[:1], 777, 778)
	if again := ch.Pages(); !slices.Equal(again, orig) {
		t.Fatalf("Pages() after changing an earlier result = %v, want %v", again, orig)
	}
	cp := ch
	x := cp.Pages()
	x[0] = 555
	if again := ch.Pages(); !slices.Equal(again, orig) {
		t.Fatalf("Pages() of the original after changing a copy's result = %v, want %v", again, orig)
	}
	next := bpPlan(t, p, b, heapIT, ovRow(2, ovBytes(2, fpMax(1))))
	if s := bpSet(next.Pages()); len(s) != 1 || slices.Contains(orig, s[0]) {
		t.Fatalf("next plan's Pages() = %v; earlier change took %v", s, orig)
	}
	bpAbort(t, p, b)
}

// --- acceptance 15: nothing pinned ---------------------------------------------------

func TestBatchPinnedZero(t *testing.T) {
	p, h := heapNew(t)
	bpMixed(15, 200)(t, p, h)
	b := bpBegin(t, p, h) // checks Pinned
	for i := 0; i < 10; i++ {
		bpPlan(t, p, b, ovIT2, opRow(i, 30*i, fpMin(1+i%3)))
	}
	bpPlanFails[*dberr.TypeError](t, p, b, ovIT2, opBadRow(), "bad row")
	bpPlanFails[*dberr.ExecError](t, p, b, fpT16, ovTexts(1, 16, 1000), "too wide")
	bpBeginFails(t, p, h, "second Begin")
	// Reads while the batch is open, a cursor abandoned halfway included.
	es := heapScanAll(t, p, h, ovIT2) // Pinned after every Next and Close
	for _, e := range es {
		heapGet(t, p, h, ovIT2, e.rid)
		updLocate(t, p, h, e.rid)
	}
	c := h.Scan(ovIT2)
	for i := 0; i < 3; i++ {
		if _, _, _, err := c.Next(); err != nil {
			t.Fatalf("Next: %v", err)
		}
		heapPinned0(t, p, "Next")
	}
	c.Close()
	heapPinned0(t, p, "Close")
	bpAbort(t, p, b)
	bpPlanFails[*dberr.ExecError](t, p, b, ovIT2, opRow(1, 1, 1), "aborted")
	bpAbort(t, p, b)
}

// --- acceptance 16: seeded random run -------------------------------------------------

func bpRandomRun(t *testing.T, seed int64, ops int) {
	rng := rand.New(rand.NewSource(seed))
	pa, a := heapNew(t)
	pb, b := heapNew(t)
	m := ovNewModel(ovIT2, nil)
	var live, seen []storage.RID
	batches, planned, failedPlans := 0, 0, 0
	done := 0
	direct := func(op int) {
		t.Helper()
		r := rng.Intn(100)
		switch {
		case r < 40 || len(live) == 0:
			row := ovRandRow(rng, op)
			ra, ea := a.Insert(ovIT2, row)
			rb, eb := b.Insert(ovIT2, row)
			if ea != nil || eb != nil || ra != rb {
				t.Fatalf("op %d: Insert = %v %v, twin %v %v", op, ra, ea, rb, eb)
			}
			m.add(ra, row)
			live = append(live, ra)
			seen = append(seen, ra)
		case r < 65:
			rid := live[rng.Intn(len(live))]
			row := ovRandRow(rng, op)
			ea, eb := a.Update(ovIT2, rid, row), b.Update(ovIT2, rid, row)
			if ea != nil || eb != nil {
				t.Fatalf("op %d: Update(%v) = %v, twin %v", op, rid, ea, eb)
			}
			m.add(rid, row)
		case r < 85:
			i := rng.Intn(len(live))
			ea, eb := a.Delete(live[i]), b.Delete(live[i])
			if ea != nil || eb != nil {
				t.Fatalf("op %d: Delete(%v) = %v, twin %v", op, live[i], ea, eb)
			}
			delete(m.rows, live[i])
			live[i] = live[len(live)-1]
			live = live[:len(live)-1]
		default:
			// Failing calls: bad rows, and Update or Delete of RIDs that
			// aren't live.
			var ea, eb error
			switch rng.Intn(4) {
			case 0:
				_, ea = a.Insert(ovIT2, opBadRow())
				_, eb = b.Insert(ovIT2, opBadRow())
			case 1:
				bad := ovBadRows()[rng.Intn(len(ovBadRows()))].row
				rid := live[rng.Intn(len(live))]
				ea, eb = a.Update(ovIT2, rid, bad), b.Update(ovIT2, rid, bad)
			case 2:
				rid := storage.RID{Page: storage.PageID(rng.Intn(heapPages(t, pa, a) + 2)), Slot: storage.SlotID(rng.Intn(40))}
				if _, ok := m.rows[rid]; ok {
					return
				}
				ea, eb = a.Delete(rid), b.Delete(rid)
			default:
				rid := storage.RID{Page: storage.PageID(rng.Intn(heapPages(t, pa, a) + 2)), Slot: storage.SlotID(rng.Intn(40))}
				if _, ok := m.rows[rid]; ok {
					return
				}
				row := ovRandRow(rng, op)
				ea, eb = a.Update(ovIT2, rid, row), b.Update(ovIT2, rid, row)
			}
			if ea == nil || opErrKind(ea) != opErrKind(eb) {
				t.Fatalf("op %d: failing call returned %v, twin %v", op, ea, eb)
			}
		}
		heapPinned0(t, pa, "direct op")
		heapPinned0(t, pb, "direct op")
		if na, nb := heapPages(t, pa, a), heapPages(t, pb, b); na != nb {
			t.Fatalf("op %d: NumPages %d, twin %d", op, na, nb)
		}
	}
	for done < ops {
		for k := rng.Intn(30); k > 0; k-- {
			direct(done)
			done++
		}
		// A batch on a, direct Inserts on b.
		before := bpSnapshot(t, pa, a)
		r := bpStart(t, pa, a, pb, b)
		n := 1 + rng.Intn(50)
		var rows [][]value.Value
		for i := 0; i < n; i++ {
			var row []value.Value
			switch x := rng.Intn(20); {
			case x == 0:
				row = opBadRow()
			case x == 1:
				row = ovBadRows()[rng.Intn(len(ovBadRows()))].row
			case x < 6:
				row = opRow(done, rng.Intn(60), -1)
			default:
				row = ovRandRow(rng, done)
			}
			if _, ok := r.plan(ovIT2, row); ok {
				rows = append(rows, row)
				planned++
			} else {
				failedPlans++
			}
			done++
		}
		for _, ch := range r.got {
			updGetFails(t, pa, a, ovIT2, ch.RID())
			updLocateFails(t, pa, a, ch.RID())
		}
		r.finish(before)
		batches++
		// a makes the same Inserts directly.
		for i, row := range rows {
			rid := heapInsert(t, pa, a, ovIT2, row)
			if rid != r.rids[i] {
				t.Fatalf("batch %d: direct Insert %d after Abort = %v, twin %v", batches, i, rid, r.rids[i])
			}
			m.add(rid, row)
			live = append(live, rid)
			seen = append(seen, rid)
		}
		bpSameReads(t, pa, a, pb, b, ovIT2, seen, fmt.Sprintf("seed %d after batch %d", seed, batches))
	}
	m.check(t, pb, b, fmt.Sprintf("seed %d end (twin)", seed))
	if batches < 20 || planned < 500 || failedPlans == 0 {
		t.Fatalf("test bug: %d batches, %d planned, %d failed plans", batches, planned, failedPlans)
	}
}

func TestBatchRandomAgainstTwin(t *testing.T) {
	for _, seed := range []int64{16, 2026} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel() // each run has its own pools
			bpRandomRun(t, seed, 2000)
		})
	}
}
