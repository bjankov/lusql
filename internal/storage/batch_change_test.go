package storage_test

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 17: a Batch plans updates and deletes by RID as well as inserts. Each
// planned change goes exactly where the same direct call would put it if every
// earlier change of the batch had been made directly (D-09, D-15, D-16, D-17,
// D-22, D-46).
//
// So most tests run heap A (planning) next to twin B (same build, the same
// calls made directly) with cpRun, and check every Change against B:
//   - the plan fails exactly when B's call fails, with the same D-46 kind;
//   - Kind() and RID() match the call (an insert's RID() is B's RID);
//   - Data() equals B.Locate(RID()) right after B's call, and a delete's
//     Data() is RID() with no Pages();
//   - the ids in Pages() that are >= B's NumPages before the call are exactly
//     [that NumPages, B's NumPages after the call), as a set;
//   - the ids below that are pages that weren't slotted pages before Begin and
//     that no earlier change took or made slotted; no id repeats;
//   - len(Pages()) is the number of overflow pages the row's new spilled values
//     need (a spilled value equal to the old row's value in the same column
//     keeps its chain and takes nothing, Step 13), plus one when the row's data
//     lands on a new slotted page (for an insert, that page comes first).
//
// Which free page an overflow page takes is out of scope, so ids below B's
// NumPages are only checked as above. After the batch, A's pages must be as
// before Begin; A aborts, makes the same calls directly, and must then agree
// with B on every Get, Locate, Scan and NumPages. Helpers come from
// batch_test.go, heap_test.go, heap_update_test.go, heap_delete_test.go,
// heap_free_test.go, heap_open_test.go and overflow_test.go.

// --- helpers ----------------------------------------------------------------

// cpCall is one call made in a batch, kept so heap A can make it directly
// after Abort.
type cpCall struct {
	kind storage.ChangeKind
	cols []value.Kind
	rid  storage.RID // the target; for an insert, the RID B's Insert returned
	row  []value.Value
	err  string // B's error kind
}

// cpRun checks one batch on heap a against direct calls on twin b. It reuses
// bpRun's bookkeeping: nA, notSl, made, used, newIDs and got.
type cpRun struct {
	*bpRun
	calls []cpCall
}

func cpStart(t *testing.T, pa *storage.Pool, a *storage.Heap, pb *storage.Pool, b *storage.Heap) *cpRun {
	t.Helper()
	return &cpRun{bpRun: bpStart(t, pa, a, pb, b)}
}

// sameErr checks that the plan and B's call failed with the same kind, and
// that a's NumPages didn't change.
func (r *cpRun) sameErr(what string, ea, eb error) {
	t := r.t
	t.Helper()
	if ka, kb := opErrKind(ea), opErrKind(eb); ka != kb {
		t.Fatalf("%s: plan error %s (%v), direct call error %s (%v)", what, ka, ea, kb, eb)
	}
	if n := heapPages(t, r.pa, r.a); n != r.nA {
		t.Fatalf("%s: NumPages of the planning heap = %d, want %d (unchanged)", what, n, r.nA)
	}
}

// isNew reports whether data page id would be a new slotted page: beyond the
// file or not a slotted page before Begin, and not made slotted by an earlier
// change.
func (r *cpRun) isNew(id storage.PageID) bool {
	return !r.made[id] && (int(id) >= r.nA || r.notSl[id])
}

// checkPages applies the Pages() rules above. newPage is the data page when
// isNew; first says it must be Pages()[0] (inserts).
func (r *cpRun) checkPages(what string, nB0, nB1 int, pages []storage.PageID, newPage storage.PageID, isNew, first bool, wantLen int) {
	t := r.t
	t.Helper()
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
			t.Fatalf("%s: Pages() = %v names page %d, beyond the file but below the direct call's NumPages %d", what, pages, id, nB0)
		case !r.notSl[id] || r.made[id]:
			t.Fatalf("%s: Pages() = %v takes page %d, a slotted page", what, pages, id)
		}
	}
	var want []storage.PageID
	for id := nB0; id < nB1; id++ {
		want = append(want, storage.PageID(id))
	}
	if !slices.Equal(bpSet(fresh), want) {
		t.Fatalf("%s: ids >= %d in Pages() = %v are %v, want %v (the pages the direct call appended)", what, nB0, pages, fresh, want)
	}
	if len(pages) != wantLen {
		t.Fatalf("%s: Pages() = %v, want %d ids", what, pages, wantLen)
	}
	if isNew {
		if !seen[newPage] {
			t.Fatalf("%s: Pages() = %v, want it to hold the new slotted page %d", what, pages, newPage)
		}
		if first && pages[0] != newPage {
			t.Fatalf("%s: Pages() = %v, want the new slotted page %d first", what, pages, newPage)
		}
		r.made[newPage] = true
	}
	for _, id := range pages {
		r.used[id] = true
	}
	r.newIDs = append(r.newIDs, bpSet(fresh)...)
}

// ins plans an insert on a and makes it on b.
func (r *cpRun) ins(cols []value.Kind, row []value.Value) (storage.Change, bool) {
	t := r.t
	t.Helper()
	what := fmt.Sprintf("call #%d PlanInsert(%s)", len(r.calls), bpShow(row))
	nB0 := heapPages(t, r.pb, r.b)
	ch, ea := r.batch.PlanInsert(cols, row)
	heapPinned0(t, r.pa, what)
	rid, eb := r.b.Insert(cols, row)
	heapPinned0(t, r.pb, what+": twin Insert")
	r.calls = append(r.calls, cpCall{storage.ChangeInsert, cols, rid, row, opErrKind(eb)})
	r.sameErr(what, ea, eb)
	if ea != nil {
		return storage.Change{}, false
	}
	bpWantInsert(t, what, ch)
	if ch.RID() != rid {
		t.Fatalf("%s: RID() = %v, direct Insert returned %v", what, ch.RID(), rid)
	}
	if loc := updLocate(t, r.pb, r.b, rid); ch.Data() != loc {
		t.Fatalf("%s: Data() = %v, twin Locate = %v", what, ch.Data(), loc)
	}
	isNew := r.isNew(rid.Page)
	wantLen := bpChains(row)
	if isNew {
		wantLen++
	}
	r.checkPages(what, nB0, heapPages(t, r.pb, r.b), ch.Pages(), rid.Page, isNew, true, wantLen)
	r.got = append(r.got, ch)
	r.rids = append(r.rids, rid)
	return ch, true
}

// cpNewChains is how many overflow pages an update of a row whose current
// values are old (nil if they can't be read with cols) to row takes: one chain
// per spilled value, except a value equal to old's value in the same column.
func cpNewChains(old, row []value.Value) int {
	n := 0
	for i, v := range row {
		if v.Kind != value.KindText || len(v.S) <= storage.InlineTextSize {
			continue
		}
		if i < len(old) && old[i].Kind == value.KindText && old[i].S == v.S {
			continue
		}
		n += ovChain(len(v.S))
	}
	return n
}

// upd plans an update on a and makes it on b.
func (r *cpRun) upd(cols []value.Kind, rid storage.RID, row []value.Value) (storage.Change, bool) {
	t := r.t
	t.Helper()
	what := fmt.Sprintf("call #%d PlanUpdate(%v, %s)", len(r.calls), rid, bpShow(row))
	nB0 := heapPages(t, r.pb, r.b)
	old, err := r.b.Get(cols, rid)
	heapPinned0(t, r.pb, what+": twin Get")
	if err != nil {
		old = nil
	}
	ch, ea := r.batch.PlanUpdate(cols, rid, row)
	heapPinned0(t, r.pa, what)
	eb := r.b.Update(cols, rid, row)
	heapPinned0(t, r.pb, what+": twin Update")
	r.calls = append(r.calls, cpCall{storage.ChangeUpdate, cols, rid, row, opErrKind(eb)})
	r.sameErr(what, ea, eb)
	if ea != nil {
		return storage.Change{}, false
	}
	if ch.Kind() != storage.ChangeUpdate {
		t.Fatalf("%s: Kind() = %v, want ChangeUpdate", what, ch.Kind())
	}
	if ch.RID() != rid {
		t.Fatalf("%s: RID() = %v, want %v", what, ch.RID(), rid)
	}
	loc := updLocate(t, r.pb, r.b, rid)
	if ch.Data() != loc {
		t.Fatalf("%s: Data() = %v, twin Locate after the direct Update = %v", what, ch.Data(), loc)
	}
	isNew := loc != rid && r.isNew(loc.Page)
	wantLen := cpNewChains(old, row)
	if isNew {
		wantLen++
	}
	r.checkPages(what, nB0, heapPages(t, r.pb, r.b), ch.Pages(), loc.Page, isNew, false, wantLen)
	r.got = append(r.got, ch)
	return ch, true
}

// del plans a delete on a and makes it on b.
func (r *cpRun) del(rid storage.RID) (storage.Change, bool) {
	t := r.t
	t.Helper()
	what := fmt.Sprintf("call #%d PlanDelete(%v)", len(r.calls), rid)
	nB0 := heapPages(t, r.pb, r.b)
	ch, ea := r.batch.PlanDelete(rid)
	heapPinned0(t, r.pa, what)
	eb := r.b.Delete(rid)
	heapPinned0(t, r.pb, what+": twin Delete")
	r.calls = append(r.calls, cpCall{storage.ChangeDelete, nil, rid, nil, opErrKind(eb)})
	r.sameErr(what, ea, eb)
	if ea != nil {
		return storage.Change{}, false
	}
	cpWantDelete(t, what, ch, rid)
	r.checkPages(what, nB0, heapPages(t, r.pb, r.b), ch.Pages(), 0, false, false, 0)
	r.got = append(r.got, ch)
	return ch, true
}

func cpWantDelete(t *testing.T, what string, ch storage.Change, rid storage.RID) {
	t.Helper()
	if ch.Kind() != storage.ChangeDelete {
		t.Fatalf("%s: Kind() = %v, want ChangeDelete", what, ch.Kind())
	}
	if ch.RID() != rid || ch.Data() != rid {
		t.Fatalf("%s: RID() = %v, Data() = %v, want both %v", what, ch.RID(), ch.Data(), rid)
	}
	if p := ch.Pages(); len(p) != 0 {
		t.Fatalf("%s: Pages() = %v, want none", what, p)
	}
}

// rejectUpd and rejectDel make a plan on a alone that must fail with a
// *dberr.ExecError; b makes no call.
func (r *cpRun) rejectUpd(cols []value.Kind, rid storage.RID, row []value.Value, why string) {
	t := r.t
	t.Helper()
	_, err := r.batch.PlanUpdate(cols, rid, row)
	heapPinned0(t, r.pa, "rejected PlanUpdate")
	heapWantErr[*dberr.ExecError](t, fmt.Sprintf("PlanUpdate(%v) (%s)", rid, why), err)
	r.sameErr("rejected PlanUpdate", nil, nil)
}

func (r *cpRun) rejectDel(rid storage.RID, why string) {
	t := r.t
	t.Helper()
	_, err := r.batch.PlanDelete(rid)
	heapPinned0(t, r.pa, "rejected PlanDelete")
	heapWantErr[*dberr.ExecError](t, fmt.Sprintf("PlanDelete(%v) (%s)", rid, why), err)
	r.sameErr("rejected PlanDelete", nil, nil)
}

// replay makes every recorded call on a directly (a's batch has ended) and
// checks each result against b's.
func (r *cpRun) replay() {
	t := r.t
	t.Helper()
	for i, c := range r.calls {
		var err error
		switch c.kind {
		case storage.ChangeInsert:
			var rid storage.RID
			rid, err = r.a.Insert(c.cols, c.row)
			if err == nil && rid != c.rid {
				t.Fatalf("direct call #%d after Abort: Insert = %v, twin %v", i, rid, c.rid)
			}
		case storage.ChangeUpdate:
			err = r.a.Update(c.cols, c.rid, c.row)
		case storage.ChangeDelete:
			err = r.a.Delete(c.rid)
		}
		heapPinned0(t, r.pa, "direct call after Abort")
		if opErrKind(err) != c.err {
			t.Fatalf("direct call #%d after Abort: error %s (%v), twin %s", i, opErrKind(err), err, c.err)
		}
	}
}

// rids is every RID the calls named or returned.
func (r *cpRun) callRIDs() []storage.RID {
	var out []storage.RID
	for _, c := range r.calls {
		out = append(out, c.rid)
	}
	return out
}

// cpScanRIDs is the RIDs of h's rows, read with cols.
func cpScanRIDs(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind) []storage.RID {
	t.Helper()
	var out []storage.RID
	for _, e := range heapScanAll(t, p, h, cols) {
		out = append(out, e.rid)
	}
	return out
}

// cpTwin builds twins with build, runs script in a batch on A against direct
// calls on B, checks A unchanged, aborts, replays the calls on A, and checks
// that A and B agree on every Get (read with cols), Locate, Scan and
// NumPages.
func cpTwin(t *testing.T, build func(t *testing.T, p *storage.Pool, h *storage.Heap), cols []value.Kind, script func(r *cpRun)) *cpRun {
	t.Helper()
	pa, a, pb, b := bpTwinsOf(t, build)
	return cpTwinOn(t, pa, a, pb, b, cols, script)
}

func cpTwinOn(t *testing.T, pa *storage.Pool, a *storage.Heap, pb *storage.Pool, b *storage.Heap, cols []value.Kind, script func(r *cpRun)) *cpRun {
	t.Helper()
	rids := cpScanRIDs(t, pb, b, cols)
	before := bpSnapshot(t, pa, a)
	r := cpStart(t, pa, a, pb, b)
	script(r)
	r.finish(before)
	r.replay()
	bpSameReads(t, pa, a, pb, b, cols, append(rids, r.callRIDs()...), "after Abort and the same direct calls")
	return r
}

// cpOp is a call that a test makes either directly (to build a probe heap)
// or planned in a batch.
type cpOp struct {
	kind storage.ChangeKind
	cols []value.Kind
	rid  storage.RID
	row  []value.Value
}

func cpIns(cols []value.Kind, row []value.Value) cpOp {
	return cpOp{storage.ChangeInsert, cols, storage.RID{}, row}
}

func cpUpd(cols []value.Kind, rid storage.RID, row []value.Value) cpOp {
	return cpOp{storage.ChangeUpdate, cols, rid, row}
}

func cpDel(rid storage.RID) cpOp {
	return cpOp{kind: storage.ChangeDelete, rid: rid}
}

// direct makes op on h; it must succeed.
func (op cpOp) direct(t *testing.T, p *storage.Pool, h *storage.Heap) {
	t.Helper()
	switch op.kind {
	case storage.ChangeInsert:
		heapInsert(t, p, h, op.cols, op.row)
	case storage.ChangeUpdate:
		updUpdate(t, p, h, op.cols, op.rid, op.row)
	default:
		heapDelete(t, p, h, op.rid)
	}
}

// plan plans op in r's batch; it must succeed.
func (r *cpRun) plan(op cpOp) storage.Change {
	r.t.Helper()
	var ch storage.Change
	var ok bool
	switch op.kind {
	case storage.ChangeInsert:
		ch, ok = r.ins(op.cols, op.row)
	case storage.ChangeUpdate:
		ch, ok = r.upd(op.cols, op.rid, op.row)
	default:
		ch, ok = r.del(op.rid)
	}
	if !ok {
		r.t.Fatalf("test bug: planned op %v on %v failed", op.kind, op.rid)
	}
	return ch
}

// cpThen is build followed by ops made directly.
func cpThen(build func(t *testing.T, p *storage.Pool, h *storage.Heap), ops []cpOp) func(t *testing.T, p *storage.Pool, h *storage.Heap) {
	return func(t *testing.T, p *storage.Pool, h *storage.Heap) {
		t.Helper()
		build(t, p, h)
		for _, op := range ops {
			op.direct(t, p, h)
		}
	}
}

// cpLargest returns the largest n in [lo, hi] for which, on a heap built by
// build, Update(cols, rid, rowOf(n)) leaves Locate(rid) satisfying ok. ok must
// hold for lo and fail for hi.
func cpLargest(t *testing.T, build func(t *testing.T, p *storage.Pool, h *storage.Heap), cols []value.Kind, rid storage.RID, rowOf func(n int) []value.Value, lo, hi int, ok func(loc storage.RID) bool) int {
	t.Helper()
	holds := func(n int) bool {
		p, h := heapNew(t)
		build(t, p, h)
		updUpdate(t, p, h, cols, rid, rowOf(n))
		return ok(updLocate(t, p, h, rid))
	}
	if !holds(lo) || holds(hi) {
		t.Fatalf("test bug: size %d holds %v, size %d holds %v", lo, holds(lo), hi, holds(hi))
	}
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		if holds(mid) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// --- acceptance 1: Kind, RID, Data and Pages of updates and deletes ------------

func TestPlanUpdateDeleteChangeShape(t *testing.T) {
	// Rows: short, spilled, forwarded and forwarded-spilled.
	build := func(t *testing.T, p *storage.Pool, h *storage.Heap) {
		updPack(t, p, h, ovIT2, func(i int) []value.Value { return opRow(i, 90, -1) })
		heapInsert(t, p, h, ovIT2, opRow(500, fpMax(2), 300))
		updUpdate(t, p, h, ovIT2, storage.RID{Page: 0, Slot: 3}, opRow(501, 256, 256))
		updUpdate(t, p, h, ovIT2, storage.RID{Page: 0, Slot: 4}, opRow(502, fpMax(1), 256))
	}
	p, h := heapNew(t)
	build(t, p, h)
	var spilled storage.RID
	for _, e := range heapScanAll(t, p, h, ovIT2) {
		if e.row[0] == value.Int(500) {
			spilled = e.rid
		}
	}
	for _, rid := range []storage.RID{{Page: 0, Slot: 3}, {Page: 0, Slot: 4}} {
		if updLocate(t, p, h, rid) == rid {
			t.Fatalf("test bug: %v not forwarded", rid)
		}
	}
	targets := []storage.RID{{Page: 0, Slot: 1}, spilled, {Page: 0, Slot: 3}, {Page: 0, Slot: 4}}
	for _, rid := range targets {
		t.Run(fmt.Sprintf("update %v", rid), func(t *testing.T) {
			cpTwin(t, build, ovIT2, func(r *cpRun) {
				ch := r.plan(cpUpd(ovIT2, rid, opRow(600, 20, -1)))
				if ch.Kind() != storage.ChangeUpdate || ch.RID() != rid {
					t.Fatalf("Kind() %v RID() %v, want ChangeUpdate %v", ch.Kind(), ch.RID(), rid)
				}
			})
		})
		t.Run(fmt.Sprintf("delete %v", rid), func(t *testing.T) {
			cpTwin(t, build, ovIT2, func(r *cpRun) {
				cpWantDelete(t, "PlanDelete", r.plan(cpDel(rid)), rid)
			})
		})
	}
	t.Run("all in one batch", func(t *testing.T) {
		cpTwin(t, build, ovIT2, func(r *cpRun) {
			r.plan(cpUpd(ovIT2, targets[0], opRow(601, 200, 200)))
			cpWantDelete(t, "PlanDelete spilled", r.plan(cpDel(targets[1])), targets[1])
			r.plan(cpUpd(ovIT2, targets[2], opRow(602, 5, -1)))
			cpWantDelete(t, "PlanDelete forwarded spilled", r.plan(cpDel(targets[3])), targets[3])
		})
	})
}

// --- acceptance 2 and 16: mixed sequences against the twin -----------------------

// cpRandomBatch plans n random calls on r: inserts (some failing), updates
// and deletes of rows in pool (each named at most once; an update sometimes
// keeps a spilled value, sometimes fails). It returns how many updates and
// deletes succeeded and how many calls failed.
func cpRandomBatch(r *cpRun, rng *rand.Rand, pool []storage.RID, n, id int) (upd, del, failed int) {
	t := r.t
	t.Helper()
	pool = slices.Clone(pool)
	pick := func() storage.RID {
		i := rng.Intn(len(pool))
		rid := pool[i]
		pool[i] = pool[len(pool)-1]
		pool = pool[:len(pool)-1]
		return rid
	}
	for i := 0; i < n; i++ {
		x := rng.Intn(100)
		var ok bool
		switch {
		case x < 40 || len(pool) == 0:
			var row []value.Value
			switch y := rng.Intn(20); {
			case y == 0:
				row = opBadRow()
			case y == 1:
				row = ovBadRows()[rng.Intn(len(ovBadRows()))].row
			case y < 6:
				row = opRow(id+i, rng.Intn(60), -1)
			default:
				row = ovRandRow(rng, id+i)
			}
			_, ok = r.ins(ovIT2, row)
		case x < 75:
			rid := pick()
			var row []value.Value
			switch y := rng.Intn(20); {
			case y == 0:
				row = ovBadRows()[rng.Intn(len(ovBadRows()))].row
			case y < 6:
				// keep a value (spilled or not) of the current row
				row = ovRandRow(rng, id+i)
				if old, err := r.b.Get(ovIT2, rid); err == nil {
					c := 1 + rng.Intn(2)
					row[c] = old[c]
				}
			case y < 9:
				row = opRow(id+i, rng.Intn(300), rng.Intn(40)-1)
			default:
				row = ovRandRow(rng, id+i)
			}
			if _, ok = r.upd(ovIT2, rid, row); ok {
				upd++
			}
		default:
			if _, ok = r.del(pick()); ok {
				del++
			}
		}
		if !ok {
			failed++
		}
	}
	return upd, del, failed
}

func TestPlanMixedAgainstTwin(t *testing.T) {
	for _, seed := range []int64{17, 170, 1700} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			build := bpMixed(seed, 400)
			pb, b := heapNew(t)
			build(t, pb, b)
			pool := cpScanRIDs(t, pb, b, ovIT2)
			var upd, del, failed int
			cpTwin(t, build, ovIT2, func(r *cpRun) {
				rng := rand.New(rand.NewSource(seed))
				upd, del, failed = cpRandomBatch(r, rng, pool, 120, 5000)
			})
			if upd < 20 || del < 10 || failed == 0 {
				t.Fatalf("test bug: %d updates, %d deletes, %d failed calls", upd, del, failed)
			}
		})
	}
}

// --- acceptance 3: capacity limits -------------------------------------------------

// cpPage0 is 20 rows of 115 bytes on page 0.
func cpPage0(t *testing.T, p *storage.Pool, h *storage.Heap) {
	t.Helper()
	heapFill(t, p, h, 20, 100)
}

func cpInserts(from, n int) []cpOp {
	var out []cpOp
	for i := 0; i < n; i++ {
		out = append(out, cpIns(heapIT, heapTextRow(from+i, 100)))
	}
	return out
}

// An update to exactly the largest size that stays home (and one byte less
// and more) on page 0, after planned inserts reserved part of its space, and
// after earlier planned changes freed part of it.
func TestPlanUpdateLargestHomeAfterPlannedInserts(t *testing.T) {
	target := storage.RID{Page: 0, Slot: 5}
	shrink := cpUpd(heapIT, storage.RID{Page: 0, Slot: 8}, updRow(t, 8, 15))
	forward := cpUpd(heapIT, storage.RID{Page: 0, Slot: 9}, updRow(t, 9, 271))
	del := cpDel(storage.RID{Page: 0, Slot: 7})
	cases := []struct {
		name  string
		early []cpOp
	}{
		{"13 inserts", cpInserts(100, 13)},
		{"14 inserts, a shrink", append(cpInserts(100, 14), shrink)},
		{"14 inserts, a forward", append(cpInserts(100, 14), forward)},
		{"14 inserts, a delete", append(cpInserts(100, 14), del)},
		{"a delete, 14 inserts", append([]cpOp{del}, cpInserts(100, 14)...)},
	}
	for _, c := range cases {
		probe := cpThen(cpPage0, c.early)
		l := cpLargest(t, probe, heapIT, target, func(n int) []value.Value { return updRow(t, 50, n) }, 15, 271,
			func(loc storage.RID) bool { return loc == target })
		for _, x := range []int{l - 1, l, l + 1} {
			t.Run(fmt.Sprintf("%s then %d bytes (largest home %d)", c.name, x, l), func(t *testing.T) {
				cpTwin(t, cpPage0, heapIT, func(r *cpRun) {
					for _, op := range c.early {
						r.plan(op)
					}
					ch := r.plan(cpUpd(heapIT, target, updRow(t, 50, x)))
					if (x <= l) != (ch.Data() == target) {
						t.Fatalf("update to %d bytes (largest home %d): Data() = %v", x, l, ch.Data())
					}
					// Later changes see the space the update took.
					r.plan(cpIns(heapIT, heapTextRow(300, 100)))
					r.plan(cpUpd(heapIT, storage.RID{Page: 0, Slot: 10}, updRow(t, 10, 200)))
					r.plan(cpIns(heapIT, heapTextRow(301, 20)))
				})
			})
		}
	}
}

// Updates to MaxRowSize and MaxRowSize-1 bytes on a page packed with small
// rows forward; MaxRowSize+1 fails like the direct Update.
func TestPlanUpdateMaxRowSizeOnPackedPage(t *testing.T) {
	cols, big := heapIntBoolRow(t, storage.MaxRowSize)
	small := func(i int) []value.Value {
		row := make([]value.Value, len(cols))
		for j := range row {
			row[j] = value.Null()
		}
		row[0] = value.Int(int64(i))
		return row
	}
	less := slices.Clone(big)
	less[len(less)-1] = value.Null()
	if enc, _ := storage.EncodeRow(cols, less); len(enc) != storage.MaxRowSize-1 {
		t.Fatalf("test bug: row is %d bytes", len(enc))
	}
	bc, brow := heapIntBoolRow(t, storage.MaxRowSize+1)
	build := func(t *testing.T, p *storage.Pool, h *storage.Heap) {
		updPack(t, p, h, cols, small)
	}
	for _, early := range []int{0, 2} {
		t.Run(fmt.Sprintf("%d MaxRowSize inserts first", early), func(t *testing.T) {
			cpTwin(t, build, cols, func(r *cpRun) {
				for i := 0; i < early; i++ {
					r.plan(cpIns(cols, big))
				}
				if ch := r.plan(cpUpd(cols, storage.RID{Page: 0, Slot: 2}, big)); ch.Data().Page == 0 {
					t.Fatalf("MaxRowSize update: Data() = %v, want another page", ch.Data())
				}
				if ch := r.plan(cpUpd(cols, storage.RID{Page: 0, Slot: 0}, less)); ch.Data().Page == 0 {
					t.Fatalf("MaxRowSize-1 update: Data() = %v, want another page", ch.Data())
				}
				if _, ok := r.upd(bc, storage.RID{Page: 0, Slot: 1}, brow); ok {
					t.Fatalf("MaxRowSize+1 update succeeded")
				}
				r.plan(cpIns(cols, big))
				r.plan(cpUpd(cols, storage.RID{Page: 0, Slot: 1}, big))
				r.plan(cpUpd(cols, storage.RID{Page: 0, Slot: 5}, small(500)))
				r.plan(cpIns(cols, small(501)))
			})
		})
	}
}

// cpFwdBuild packs page 0 with 115-byte rows and forwards row {0,10} to page
// 1 by growing it to 215 bytes (updForwarded's heap).
func cpFwdBuild(t *testing.T, p *storage.Pool, h *storage.Heap) {
	t.Helper()
	updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
	updUpdate(t, p, h, heapIT, cpFwd, updRow(t, 10, 215))
	if loc := updLocate(t, p, h, cpFwd); loc.Page != 1 {
		t.Fatalf("test bug: forwarded row's data at %v", loc)
	}
}

var cpFwd = storage.RID{Page: 0, Slot: 10}

// A forwarded row updated so that it returns home, stays on its data page, or
// moves to a new data slot, with earlier planned changes on both pages.
func TestPlanForwardedRowTransitions(t *testing.T) {
	p, h := heapNew(t)
	cpFwdBuild(t, p, h)
	data := updLocate(t, p, h, cpFwd)
	type outcome int
	const (
		home outcome = iota
		stays
		moves
	)
	check := func(t *testing.T, ch storage.Change, want outcome) {
		t.Helper()
		got := moves
		switch ch.Data() {
		case cpFwd:
			got = home
		case data:
			got = stays
		}
		if got != want {
			t.Fatalf("Data() = %v (home %v, data slot %v): outcome %d, want %d", ch.Data(), cpFwd, data, got, want)
		}
	}
	fillPage1 := cpInserts(200, 31)
	cases := []struct {
		name  string
		early []cpOp
		size  int
		want  outcome
	}{
		{"shrinks home", nil, 65, home},
		{"grows on its data page", nil, 271, stays},
		{"same size", nil, 215, stays},
		{"page 1 filled, grows", fillPage1, 271, moves},
		{"page 1 filled, shrinks home", fillPage1, 40, home},
		{"page 1 filled, stays", fillPage1, 215, stays},
		{"a delete on page 0, grows home", []cpOp{cpDel(storage.RID{Page: 0, Slot: 3}), cpDel(storage.RID{Page: 0, Slot: 4})}, 271, home},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cpTwin(t, cpFwdBuild, heapIT, func(r *cpRun) {
				for _, op := range c.early {
					r.plan(op)
				}
				check(t, r.plan(cpUpd(heapIT, cpFwd, updRow(t, 70, c.size))), c.want)
				r.plan(cpIns(heapIT, heapTextRow(400, 150)))
				r.plan(cpUpd(heapIT, storage.RID{Page: 0, Slot: 20}, updRow(t, 20, 250)))
				r.plan(cpIns(heapIT, heapTextRow(401, 100)))
			})
		})
	}
	// The largest size that returns home, and one byte more, after earlier
	// planned changes on page 0.
	for _, early := range [][]cpOp{
		nil,
		{cpDel(storage.RID{Page: 0, Slot: 3})},
		{cpUpd(heapIT, storage.RID{Page: 0, Slot: 2}, updRow(t, 2, 15))},
		{cpUpd(heapIT, storage.RID{Page: 0, Slot: 2}, updRow(t, 2, 160))},
	} {
		probe := cpThen(cpFwdBuild, early)
		l := cpLargest(t, probe, heapIT, cpFwd, func(n int) []value.Value { return updRow(t, 70, n) }, 15, 271,
			func(loc storage.RID) bool { return loc == cpFwd })
		for _, x := range []int{l - 1, l, l + 1} {
			t.Run(fmt.Sprintf("%d early changes, %d bytes (largest home %d)", len(early), x, l), func(t *testing.T) {
				cpTwin(t, cpFwdBuild, heapIT, func(r *cpRun) {
					for _, op := range early {
						r.plan(op)
					}
					want := home
					if x > l {
						want = stays
					}
					check(t, r.plan(cpUpd(heapIT, cpFwd, updRow(t, 70, x))), want)
					r.plan(cpIns(heapIT, heapTextRow(402, 200)))
				})
			})
		}
	}
}

// A one-column TEXT NULL row (smaller than a stub) on a packed page updated
// to 200 bytes, with other such rows growing in the same batch.
func TestPlanNullTextRowGrows(t *testing.T) {
	fillers := map[string]func(i int) []value.Value{
		"NULL":     func(int) []value.Value { return []value.Value{value.Null()} },
		"text 0":   func(i int) []value.Value { return updText(i, 0) },
		"text 4":   func(i int) []value.Value { return updText(i, 4) },
		"text 7":   func(i int) []value.Value { return updText(i, 7) },
		"text 8":   func(i int) []value.Value { return updText(i, 8) },
		"text 12":  func(i int) []value.Value { return updText(i, 12) },
		"text 100": func(i int) []value.Value { return updText(i, 100) },
	}
	for name, fill := range fillers {
		for _, target := range []int{0, 5} {
			t.Run(fmt.Sprintf("%s target %d", name, target), func(t *testing.T) {
				build := func(t *testing.T, p *storage.Pool, h *storage.Heap) {
					updPack(t, p, h, updTextCol, func(i int) []value.Value {
						if i%3 == target%3 {
							return []value.Value{value.Null()}
						}
						return fill(i)
					})
				}
				rid := func(s int) storage.RID { return storage.RID{Page: 0, Slot: storage.SlotID(s)} }
				cpTwin(t, build, updTextCol, func(r *cpRun) {
					r.plan(cpUpd(updTextCol, rid(target), updText(1, 200)))
					r.plan(cpUpd(updTextCol, rid(target+3), updText(2, 200)))
					r.plan(cpIns(updTextCol, updText(3, 5)))
					r.plan(cpUpd(updTextCol, rid(target+1), []value.Value{value.Null()}))
					r.plan(cpUpd(updTextCol, rid(target+6), updText(4, 200)))
					r.plan(cpIns(updTextCol, []value.Value{value.Null()}))
					r.plan(cpUpd(updTextCol, rid(target+2), updText(5, 8)))
				})
			})
		}
	}
}

// Updates to spilled lengths 256, 257, 256+O and 256+O+1 (and back), from
// short, spilled and forwarded rows, mixed with inserts of the same lengths.
func TestPlanSpilledLengthEdges(t *testing.T) {
	lens := []int{256, 257, 256 + ovO, 256 + ovO + 1}
	build := func(t *testing.T, p *storage.Pool, h *storage.Heap) {
		for i := 0; i < 12; i++ {
			heapInsert(t, p, h, ovIT2, opRow(i, 40, -1))
		}
		for i := 0; i < 8; i++ {
			heapInsert(t, p, h, ovIT2, opRow(20+i, fpMax(1+i%3), 300))
		}
	}
	pb, b := heapNew(t)
	build(t, pb, b)
	rows := cpScanRIDs(t, pb, b, ovIT2)
	if len(rows) != 20 {
		t.Fatalf("test bug: %d rows", len(rows))
	}
	for li, l := range lens {
		t.Run(fmt.Sprintf("TEXT %d", l), func(t *testing.T) {
			cpTwin(t, build, ovIT2, func(r *cpRun) {
				r.plan(cpUpd(ovIT2, rows[li], opRow(100, l, -1)))         // short -> l
				r.plan(cpUpd(ovIT2, rows[12+li], opRow(101, l, l)))       // spilled -> l, l
				r.plan(cpIns(ovIT2, opRow(102, l, 10)))                   // insert l
				r.plan(cpUpd(ovIT2, rows[4+li], opRow(103, -1, l)))       // short -> l in column 2
				r.plan(cpUpd(ovIT2, rows[16+li], opRow(104, 10, 255)))    // spilled -> short
				r.plan(cpIns(ovIT2, opRow(105, fpMax(2), l)))             // takes freed pages
				r.plan(cpUpd(ovIT2, rows[8+li], opRow(106, l, fpMin(2)))) // short -> two spills
			})
		})
	}
	t.Run("all lengths in one batch", func(t *testing.T) {
		cpTwin(t, build, ovIT2, func(r *cpRun) {
			for i, l := range lens {
				r.plan(cpUpd(ovIT2, rows[12+i], opRow(200+i, l, -1)))
				r.plan(cpIns(ovIT2, opRow(210+i, -1, l)))
				r.plan(cpUpd(ovIT2, rows[i], opRow(220+i, l, l)))
				r.plan(cpDel(rows[16+i]))
			}
		})
	})
}

// An update that keeps an unchanged spilled value keeps its chain: the chain
// is not in Pages(), and its pages are not freed for later changes.
func TestPlanKeepsUnchangedSpilledValue(t *testing.T) {
	v1 := value.Text(ovBytes(71, fpMax(2)))
	v2 := value.Text(ovBytes(72, fpMin(1)))
	build := func(t *testing.T, p *storage.Pool, h *storage.Heap) {
		for i := 0; i < 6; i++ {
			heapInsert(t, p, h, ovIT2, []value.Value{value.Int(int64(i)), v1, v2})
		}
	}
	rid := func(s int) storage.RID { return storage.RID{Page: 0, Slot: storage.SlotID(s)} }
	cpTwin(t, build, ovIT2, func(r *cpRun) {
		// Both values kept: nothing taken, stays home.
		ch := r.plan(cpUpd(ovIT2, rid(0), []value.Value{value.Int(100), v1, v2}))
		if len(ch.Pages()) != 0 || ch.Data() != rid(0) {
			t.Fatalf("update keeping both spilled values: Pages() %v, Data() %v; want none, %v", ch.Pages(), ch.Data(), rid(0))
		}
		// First kept, second replaced by a new 1-page value.
		ch = r.plan(cpUpd(ovIT2, rid(1), []value.Value{value.Int(101), v1, value.Text(ovBytes(73, fpMax(1)))}))
		if len(ch.Pages()) != 1 {
			t.Fatalf("update keeping one value: Pages() = %v, want 1 id", ch.Pages())
		}
		// First kept, second dropped: its page is free for the insert below.
		ch = r.plan(cpUpd(ovIT2, rid(2), []value.Value{value.Int(102), v1, value.Null()}))
		if len(ch.Pages()) != 0 {
			t.Fatalf("update keeping v1, dropping v2: Pages() = %v, want none", ch.Pages())
		}
		// The same value in the other column is not the same column's value.
		r.plan(cpUpd(ovIT2, rid(3), []value.Value{value.Int(103), v2, v1}))
		r.plan(cpIns(ovIT2, opRow(104, fpMax(1), -1)))
		r.plan(cpIns(ovIT2, opRow(105, fpMax(3), -1)))
		// Everything kept but the INTEGER, then a delete of a kept row.
		r.plan(cpUpd(ovIT2, rid(4), []value.Value{value.Null(), v1, v2}))
		r.plan(cpDel(rid(5)))
		r.plan(cpIns(ovIT2, opRow(106, fpMax(3), 10)))
	})
}

// --- acceptance 4: a planned delete's slot goes to the next insert ---------------

func TestPlanDeleteThenInsertReusesSlot(t *testing.T) {
	full := heapRowsToFill(t, 1, 100)
	for _, n := range []int{10, full} {
		for _, s := range []int{0, 4, n - 1} {
			t.Run(fmt.Sprintf("%d rows, slot %d", n, s), func(t *testing.T) {
				build := func(t *testing.T, p *storage.Pool, h *storage.Heap) { heapFill(t, p, h, n, 100) }
				r := cpTwin(t, build, heapIT, func(r *cpRun) {
					if r.nA != 1 {
						t.Fatalf("test bug: %d pages", r.nA)
					}
					r.plan(cpDel(storage.RID{Page: 0, Slot: storage.SlotID(s)}))
					ch := r.plan(cpIns(heapIT, heapTextRow(900, 100)))
					if ch.RID() != (storage.RID{Page: 0, Slot: storage.SlotID(s)}) || len(ch.Pages()) != 0 {
						t.Fatalf("insert after deleting {0 %d}: RID() %v, Pages() %v; want {0 %d}, none", s, ch.RID(), ch.Pages(), s)
					}
					r.plan(cpIns(heapIT, heapTextRow(901, 100)))
				})
				if n == full && r.got[2].RID().Page != 1 {
					t.Fatalf("test bug: second insert on page %d of a full page 0", r.got[2].RID().Page)
				}
			})
		}
	}
}

// --- acceptance 5 and 7: overflow pages a planned change drops are reused ----------

// cpSpillBuild is a heap of one slotted page holding small rows and row
// {0,5}, whose TEXT needs k overflow pages; no page is free.
func cpSpillBuild(k int) func(t *testing.T, p *storage.Pool, h *storage.Heap) {
	return func(t *testing.T, p *storage.Pool, h *storage.Heap) {
		t.Helper()
		heapFill(t, p, h, 5, 50)
		if rid := heapInsert(t, p, h, heapIT, ovRow(5, ovBytes(5, fpMax(k)))); rid != cpSpilled {
			t.Fatalf("test bug: spilled row at %v", rid)
		}
		for i := 0; i < 3; i++ {
			heapInsert(t, p, h, heapIT, heapTextRow(10+i, 50))
		}
		fpWantPages(t, p, h, 1+k, "spill build")
	}
}

var cpSpilled = storage.RID{Page: 0, Slot: 5}

// cpWantBelow checks that every id in ch's Pages() is below n.
func cpWantBelow(t *testing.T, what string, ch storage.Change, n int) {
	t.Helper()
	for _, id := range ch.Pages() {
		if int(id) >= n {
			t.Fatalf("%s: Pages() = %v names page %d, want every id < NumPages %d", what, ch.Pages(), id, n)
		}
	}
}

// cpWantOneNew checks that exactly one id in ch's Pages() is >= n, and that
// it is n.
func cpWantOneNew(t *testing.T, what string, ch storage.Change, n int) {
	t.Helper()
	var high []storage.PageID
	for _, id := range ch.Pages() {
		if int(id) >= n {
			high = append(high, id)
		}
	}
	if !slices.Equal(high, []storage.PageID{storage.PageID(n)}) {
		t.Fatalf("%s: Pages() = %v, want exactly one id >= NumPages %d, equal to it", what, ch.Pages(), n)
	}
}

func TestPlanDeleteFreesOverflowPages(t *testing.T) {
	for k := 1; k <= 3; k++ {
		n := 1 + k
		for _, need := range []int{k, k + 1} {
			for _, l := range []int{fpMin(need), fpMax(need)} {
				t.Run(fmt.Sprintf("k=%d, insert of %d bytes (%d pages)", k, l, need), func(t *testing.T) {
					cpTwin(t, cpSpillBuild(k), heapIT, func(r *cpRun) {
						r.plan(cpDel(cpSpilled))
						ch := r.plan(cpIns(heapIT, ovRow(50, ovBytes(50, l))))
						if len(ch.Pages()) != need {
							t.Fatalf("Pages() = %v, want %d ids", ch.Pages(), need)
						}
						if need == k {
							cpWantBelow(t, "insert after the delete", ch, n)
						} else {
							cpWantOneNew(t, "insert after the delete", ch, n)
						}
						r.plan(cpIns(heapIT, ovRow(51, ovBytes(51, 257))))
					})
				})
			}
		}
		t.Run(fmt.Sprintf("k=%d, two inserts sharing the freed pages", k), func(t *testing.T) {
			cpTwin(t, cpSpillBuild(k), heapIT, func(r *cpRun) {
				r.plan(cpDel(cpSpilled))
				taken := 0
				for i := 0; i < k; i++ {
					ch := r.plan(cpIns(heapIT, ovRow(60+i, ovBytes(60+i, fpMin(1)))))
					cpWantBelow(t, fmt.Sprintf("insert %d", i), ch, n)
					taken += len(ch.Pages())
				}
				cpWantOneNew(t, "insert past the freed pages", r.plan(cpIns(heapIT, ovRow(70, ovBytes(70, 300)))), n)
				if taken != k {
					t.Fatalf("test bug: inserts took %d pages", taken)
				}
			})
		})
	}
}

func TestPlanUpdateDropFreesOverflowPages(t *testing.T) {
	for k := 1; k <= 3; k++ {
		n := 1 + k
		for _, short := range []int{256, 10, -1} {
			t.Run(fmt.Sprintf("k=%d, replaced by TEXT %d", k, short), func(t *testing.T) {
				cpTwin(t, cpSpillBuild(k), heapIT, func(r *cpRun) {
					row := []value.Value{value.Int(5), value.Null()}
					if short >= 0 {
						row[1] = value.Text(ovBytes(6, short))
					}
					if ch := r.plan(cpUpd(heapIT, cpSpilled, row)); len(ch.Pages()) != 0 {
						t.Fatalf("update dropping the spilled value: Pages() = %v, want none", ch.Pages())
					}
					ch := r.plan(cpIns(heapIT, ovRow(50, ovBytes(50, fpMax(k)))))
					if len(ch.Pages()) != k {
						t.Fatalf("Pages() = %v, want %d ids", ch.Pages(), k)
					}
					cpWantBelow(t, "insert after the update", ch, n)
					cpWantOneNew(t, "next insert", r.plan(cpIns(heapIT, ovRow(51, ovBytes(51, 257)))), n)
				})
			})
		}
		// The update takes j new pages for its new value before it frees
		// the old k; a later insert of k pages takes the freed ones.
		for _, j := range []int{1, k + 1} {
			t.Run(fmt.Sprintf("k=%d, replaced by a %d-page value", k, j), func(t *testing.T) {
				cpTwin(t, cpSpillBuild(k), heapIT, func(r *cpRun) {
					ch := r.plan(cpUpd(heapIT, cpSpilled, ovRow(5, ovBytes(7, fpMax(j)))))
					if len(ch.Pages()) != j {
						t.Fatalf("update to a %d-page value: Pages() = %v", j, ch.Pages())
					}
					cpWantBelow(t, "insert after the update", r.plan(cpIns(heapIT, ovRow(50, ovBytes(50, fpMax(k))))), n)
				})
			})
		}
	}
}

// --- acceptance 6: a forwarded row's old data slot is reused ------------------------

// cpFwdFull is cpFwdBuild with page 1 filled by direct inserts until page 2
// starts, so page 1 is not the last page.
func cpFwdFull(t *testing.T, p *storage.Pool, h *storage.Heap) {
	t.Helper()
	cpFwdBuild(t, p, h)
	for i := 0; ; i++ {
		if rid := heapInsert(t, p, h, heapIT, heapTextRow(600+i, 100)); rid.Page == 2 {
			return
		}
	}
}

func TestPlanReturnHomeFreesDataSlot(t *testing.T) {
	p, h := heapNew(t)
	cpFwdFull(t, p, h)
	data := updLocate(t, p, h, cpFwd)
	for _, back := range []int{65, 120} {
		for _, other := range []int{20, 0, 33} {
			t.Run(fmt.Sprintf("home at %d bytes, then row %d forwards", back, other), func(t *testing.T) {
				o := storage.RID{Page: 0, Slot: storage.SlotID(other)}
				cpTwin(t, cpFwdFull, heapIT, func(r *cpRun) {
					if ch := r.plan(cpUpd(heapIT, cpFwd, updRow(t, 80, back))); ch.Data() != cpFwd {
						t.Fatalf("test bug: row did not return home: Data() = %v", ch.Data())
					}
					ch := r.plan(cpUpd(heapIT, o, updRow(t, 81, 215)))
					if ch.Data() != data {
						t.Fatalf("second forward: Data() = %v, want the first row's old data slot %v", ch.Data(), data)
					}
					r.plan(cpIns(heapIT, heapTextRow(700, 100)))
				})
			})
		}
	}
	t.Run("a bigger forward skips the freed slot", func(t *testing.T) {
		cpTwin(t, cpFwdFull, heapIT, func(r *cpRun) {
			r.plan(cpUpd(heapIT, cpFwd, updRow(t, 80, 65)))
			r.plan(cpUpd(heapIT, storage.RID{Page: 0, Slot: 20}, updRow(t, 81, 271)))
			r.plan(cpUpd(heapIT, storage.RID{Page: 0, Slot: 21}, updRow(t, 82, 215)))
		})
	})
	t.Run("deleting the forwarded row frees its data slot", func(t *testing.T) {
		cpTwin(t, cpFwdFull, heapIT, func(r *cpRun) {
			r.plan(cpDel(cpFwd))
			r.plan(cpUpd(heapIT, storage.RID{Page: 0, Slot: 20}, updRow(t, 81, 215)))
			r.plan(cpIns(heapIT, heapTextRow(701, 100)))
		})
	})
}

// --- acceptance 8: Scan while planning forwarding updates --------------------------

func TestPlanScanThenForwardEachRow(t *testing.T) {
	bigCols, big := heapIntBoolRow(t, storage.MaxRowSize)
	build := func(t *testing.T, p *storage.Pool, h *storage.Heap) {
		es := heapFill(t, p, h, 100, 100)
		updUpdate(t, p, h, heapIT, es[3].rid, updRow(t, 3, 215))
		updUpdate(t, p, h, heapIT, es[40].rid, updRow(t, 40, 271))
		for _, i := range []int{0, 17, 50} {
			heapDelete(t, p, h, es[i].rid)
		}
	}
	pa, a, pb, b := bpTwinsOf(t, build)
	want := heapScanAll(t, pa, a, heapIT)
	before := bpSnapshot(t, pa, a)
	r := cpStart(t, pa, a, pb, b)
	c := a.Scan(heapIT)
	var got []heapEntry
	for i := 0; ; i++ {
		rid, row, ok, err := c.Next()
		heapPinned0(t, pa, "Next")
		if err != nil {
			t.Fatalf("Next #%d: %v", i, err)
		}
		if !ok {
			break
		}
		if i > len(want) {
			t.Fatalf("scan returned %d rows, more than the %d it holds", i, len(want))
		}
		got = append(got, heapEntry{rid, row})
		ch, okp := r.upd(bigCols, rid, big)
		if !okp {
			t.Fatalf("PlanUpdate(%v) failed", rid)
		}
		if ch.Data() == rid {
			t.Fatalf("test bug: PlanUpdate(%v) to MaxRowSize did not forward", rid)
		}
	}
	for i := 0; i < 2; i++ {
		if _, _, ok, err := c.Next(); ok || err != nil {
			t.Fatalf("Next after the end: ok=%v err=%v", ok, err)
		}
	}
	c.Close()
	heapPinned0(t, pa, "Close")
	heapWantEntries(t, "scan while planning forwarding updates", got, want)
	r.finish(before)
}

// --- acceptance 9: planned updates and deletes change nothing visible ---------------

func TestPlanUpdateDeleteInvisible(t *testing.T) {
	for _, seed := range []int64{9, 90} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			p, h := heapNew(t)
			bpMixed(seed, 400)(t, p, h)
			n := heapPages(t, p, h)
			var probe []storage.RID
			for id := 0; id < n; id++ {
				cnt := 0
				if pg, err := storage.LoadSlottedPage(updPageBytes(t, p, h, storage.PageID(id))); err == nil {
					cnt = pg.SlotCount()
				}
				for s := 0; s <= cnt; s++ {
					probe = append(probe, storage.RID{Page: storage.PageID(id), Slot: storage.SlotID(s)})
				}
			}
			probe = append(probe, storage.RID{Page: storage.PageID(n)}, storage.RID{Page: storage.PageID(n + 2), Slot: 1})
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
			forwarded, freed, deleted := 0, 0, 0
			for i, e := range scan {
				var err error
				var ch storage.Change
				switch i % 3 {
				case 0:
					ch, err = b.PlanUpdate(ovIT2, e.rid, ovRandRow(rng, 7000+i))
					if err == nil && ch.Data() != e.rid {
						forwarded++
					}
					if err == nil && bpChains(e.row) > 0 {
						freed++
					}
				case 1:
					ch, err = b.PlanDelete(e.rid)
					deleted++
					if bpChains(e.row) > 0 {
						freed++
					}
				default:
					_, err = b.PlanInsert(ovIT2, ovRandRow(rng, 8000+i))
				}
				heapPinned0(t, p, "plan")
				if err != nil {
					t.Fatalf("plan %d on %v: %v", i, e.rid, err)
				}
			}
			if forwarded == 0 || freed == 0 || deleted == 0 {
				t.Fatalf("test bug: %d forwarded, %d freeing chains, %d deleted", forwarded, freed, deleted)
			}
			for id := 0; id < n; id++ {
				d, err := p.IsDirty(h.File(), storage.PageID(id))
				if err != nil {
					t.Fatalf("IsDirty(%d): %v", id, err)
				}
				if d {
					t.Fatalf("page %d is dirty after planning updates and deletes (flushed before Begin)", id)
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
			bpAbort(t, p, b)
			bpUnchanged(t, p, h, before, "after Abort")
		})
	}
}

// --- acceptance 10: failed plans reserve nothing ------------------------------------

// cpErrHeap names the RIDs of cpErrBuild's heap.
type cpErrHeap struct {
	live     []storage.RID // rows to plan on, the forwarded one last
	spilled  storage.RID
	bad      map[string]storage.RID // RIDs that name no row
	dataSlot storage.RID
}

// cpErrBuild builds a heap with a packed page 0, a live spilled row (its
// chain pages are overflow pages), a deleted spilled row (its chain page is
// free), a forwarded row and a deleted row.
func cpErrBuild(t *testing.T, p *storage.Pool, h *storage.Heap) cpErrHeap {
	t.Helper()
	es := updPack(t, p, h, ovIT2, func(i int) []value.Value { return opRow(i, 90, -1) })
	var e cpErrHeap
	e.spilled = heapInsert(t, p, h, ovIT2, opRow(900, fpMax(2), 20))
	overflow := fpNotSlotted(t, p, h, "after the spilled row")
	gone := heapInsert(t, p, h, ovIT2, opRow(901, fpMax(1), -1))
	var free []storage.PageID
	for _, id := range fpNotSlotted(t, p, h, "after the second spilled row") {
		if !slices.Contains(overflow, id) {
			free = append(free, id)
		}
	}
	heapDelete(t, p, h, gone)
	fwd := es[3].rid
	updUpdate(t, p, h, ovIT2, fwd, opRow(902, 256, 256))
	e.dataSlot = updLocate(t, p, h, fwd)
	if e.dataSlot == fwd {
		t.Fatalf("test bug: row not forwarded")
	}
	heapDelete(t, p, h, es[5].rid)
	if len(overflow) != 2 || len(free) != 1 {
		t.Fatalf("test bug: overflow pages %v, then %v", overflow, free)
	}
	n := heapPages(t, p, h)
	e.bad = map[string]storage.RID{
		"deleted RID":                es[5].rid,
		"deleted spilled RID":        gone,
		"page NumPages":              {Page: storage.PageID(n)},
		"page NumPages+3":            {Page: storage.PageID(n + 3), Slot: 1},
		"slot count of page 0":       {Page: 0, Slot: storage.SlotID(updSlotCount(t, p, h, 0))},
		"slot count+5 of page 1":     {Page: 1, Slot: storage.SlotID(updSlotCount(t, p, h, 1) + 5)},
		"forwarded row's data":       e.dataSlot,
		"overflow page, slot 0":      {Page: overflow[0]},
		"free page, slot 0":          {Page: free[0]},
		"last overflow page, slot 0": {Page: overflow[1]},
	}
	e.live = []storage.RID{es[1].rid, es[2].rid, e.spilled, es[6].rid, fwd}
	return e
}

func TestPlanUpdateDeleteFailures(t *testing.T) {
	type bad struct {
		name    string
		update  bool
		cols    []value.Kind
		rid     func(e cpErrHeap) storage.RID
		row     []value.Value
		typeErr bool
	}
	var bads []bad
	firstLive := func(e cpErrHeap) storage.RID { return e.live[0] }
	for _, br := range ovBadRows() {
		bads = append(bads, bad{"update with " + br.name, true, ovIT2, firstLive, br.row, br.typeErr})
	}
	bc, brow := heapIntBoolRow(t, storage.MaxRowSize+1)
	bads = append(bads,
		bad{"update to MaxRowSize+1 bytes", true, bc, firstLive, brow, false},
		bad{"update to 16 TEXT of 1000 bytes", true, fpT16, firstLive, ovTexts(4, 16, 1000), false},
		bad{"update of the spilled row to a bad kind", true, ovIT2, func(e cpErrHeap) storage.RID { return e.spilled }, opBadRow(), true},
	)
	p0, h0 := heapNew(t)
	names := cpErrBuild(t, p0, h0)
	for name := range names.bad {
		name := name
		get := func(e cpErrHeap) storage.RID { return e.bad[name] }
		bads = append(bads,
			bad{"update of " + name, true, ovIT2, get, opRow(1, 10, -1), false},
			bad{"update of " + name + " to a spilled row", true, ovIT2, get, opRow(2, fpMax(2), -1), false},
			bad{"delete of " + name, false, nil, get, nil, false})
	}
	for _, bd := range bads {
		for _, earlier := range []int{0, 3} {
			t.Run(fmt.Sprintf("%s after %d plans", bd.name, earlier), func(t *testing.T) {
				pa, a := heapNew(t)
				pt, tw := heapNew(t)
				e := cpErrBuild(t, pa, a)
				cpErrBuild(t, pt, tw)
				before := bpSnapshot(t, pa, a)
				ba, bt := bpBegin(t, pa, a), bpBegin(t, pt, tw)
				same := func(what string, f func(b *storage.Batch) (storage.Change, error)) {
					t.Helper()
					ca, ea := f(ba)
					heapPinned0(t, pa, what)
					ct, et := f(bt)
					if ea != nil || et != nil {
						t.Fatalf("%s: %v (twin batch %v)", what, ea, et)
					}
					bpSameChange(t, what, ca, ct)
				}
				// earlier plans: an insert, an update, a delete
				earlyPlans := []func(b *storage.Batch) (storage.Change, error){
					func(b *storage.Batch) (storage.Change, error) { return b.PlanInsert(ovIT2, opRow(10, fpMin(2), 30)) },
					func(b *storage.Batch) (storage.Change, error) {
						return b.PlanUpdate(ovIT2, e.live[3], opRow(11, 256, 256))
					},
					func(b *storage.Batch) (storage.Change, error) { return b.PlanDelete(e.live[1]) },
				}
				for i := 0; i < earlier; i++ {
					same(fmt.Sprintf("earlier plan %d", i), earlyPlans[i])
				}
				var err error
				if bd.update {
					_, err = ba.PlanUpdate(bd.cols, bd.rid(e), bd.row)
				} else {
					_, err = ba.PlanDelete(bd.rid(e))
				}
				heapPinned0(t, pa, "failed plan")
				if bd.typeErr {
					heapWantErr[*dberr.TypeError](t, bd.name, err)
				} else {
					heapWantErr[*dberr.ExecError](t, bd.name, err)
				}
				bpBeginFails(t, pa, a, "after a failed plan the batch is still open")
				bpUnchanged(t, pa, a, before, "after the failed plan")
				// The next plans are what they'd be without the failed call;
				// the first names the same row a failed row-check named.
				same("update of the row the failed call named", func(b *storage.Batch) (storage.Change, error) {
					return b.PlanUpdate(ovIT2, e.live[0], opRow(20, 300, 256))
				})
				same("forwarding update", func(b *storage.Batch) (storage.Change, error) {
					return b.PlanUpdate(ovIT2, e.live[4], opRow(21, 256, 250))
				})
				same("update of the spilled row", func(b *storage.Batch) (storage.Change, error) {
					return b.PlanUpdate(ovIT2, e.spilled, opRow(22, 10, fpMax(1)))
				})
				same("insert", func(b *storage.Batch) (storage.Change, error) {
					return b.PlanInsert(ovIT2, opRow(23, fpMax(3), 256))
				})
				if earlier < 3 {
					same("delete", func(b *storage.Batch) (storage.Change, error) { return b.PlanDelete(e.live[1]) })
				}
				bpUnchanged(t, pa, a, before, "after the later plans")
				bpAbort(t, pa, ba)
				bpAbort(t, pt, bt)
			})
		}
	}
}

// --- acceptance 11: one change per RID ------------------------------------------------

func TestPlanSameRIDTwiceRejected(t *testing.T) {
	var e cpErrHeap
	build := func(t *testing.T, p *storage.Pool, h *storage.Heap) { e = cpErrBuild(t, p, h) }
	pb, b := heapNew(t)
	build(t, pb, b)
	row := func(i int) []value.Value { return opRow(i, 40, -1) }
	spill := func(i int) []value.Value { return opRow(i, fpMax(2), 300) }
	reject := func(r *cpRun, rid storage.RID, why string) {
		t.Helper()
		r.rejectUpd(ovIT2, rid, row(99), why)
		r.rejectUpd(ovIT2, rid, spill(98), why+", to a spilled row")
		r.rejectDel(rid, why)
	}
	cases := map[string]func(r *cpRun){
		"updated row": func(r *cpRun) {
			r.plan(cpUpd(ovIT2, e.live[0], row(1)))
			reject(r, e.live[0], "updated in this batch")
			r.plan(cpUpd(ovIT2, e.live[2], spill(2)))
			reject(r, e.live[2], "updated in this batch")
			r.plan(cpIns(ovIT2, spill(3)))
		},
		"forwarded row updated": func(r *cpRun) {
			r.plan(cpUpd(ovIT2, e.live[4], row(1)))
			reject(r, e.live[4], "updated home in this batch")
			r.plan(cpUpd(ovIT2, e.live[3], opRow(2, 256, 256)))
		},
		"deleted row": func(r *cpRun) {
			r.plan(cpDel(e.spilled))
			reject(r, e.spilled, "deleted in this batch")
			r.plan(cpIns(ovIT2, spill(4)))
			r.plan(cpDel(e.live[4]))
			reject(r, e.live[4], "forwarded row deleted in this batch")
			r.plan(cpUpd(ovIT2, e.live[1], row(5)))
		},
		"inserted rows": func(r *cpRun) {
			small := r.plan(cpIns(ovIT2, row(6)))
			reject(r, small.RID(), "inserted in this batch")
			// Wide rows until one lands on a new page.
			for i := 0; ; i++ {
				ch := r.plan(cpIns(ovIT2, opRow(100+i, 256, 256)))
				if int(ch.RID().Page) >= r.nA {
					reject(r, ch.RID(), "inserted on a new page in this batch")
					break
				}
				if i > 20 {
					t.Fatalf("test bug: no insert reached a new page")
				}
			}
			r.plan(cpUpd(ovIT2, e.live[0], spill(7)))
		},
		"insert into a slot a planned delete freed": func(r *cpRun) {
			r.plan(cpDel(e.live[1]))
			ch := r.plan(cpIns(ovIT2, row(8)))
			if ch.RID() != e.live[1] {
				t.Fatalf("test bug: insert at %v, not the freed slot %v", ch.RID(), e.live[1])
			}
			reject(r, e.live[1], "inserted into a slot freed in this batch")
			r.plan(cpUpd(ovIT2, e.live[0], row(9)))
			r.plan(cpDel(e.live[3]))
		},
	}
	for name, script := range cases {
		t.Run(name, func(t *testing.T) {
			cpTwin(t, build, ovIT2, script)
		})
	}
}

// --- acceptance 12: freed slots are not rows ---------------------------------------------

func TestPlanFreedSlotRejected(t *testing.T) {
	p, h := heapNew(t)
	cpFwdFull(t, p, h)
	data := updLocate(t, p, h, cpFwd)
	t.Run("old data slot after the row returned home", func(t *testing.T) {
		cpTwin(t, cpFwdFull, heapIT, func(r *cpRun) {
			r.plan(cpUpd(heapIT, cpFwd, updRow(t, 80, 65)))
			r.rejectUpd(heapIT, data, updRow(t, 81, 30), "old data slot")
			r.rejectDel(data, "old data slot")
			r.plan(cpUpd(heapIT, storage.RID{Page: 0, Slot: 20}, updRow(t, 82, 30)))
		})
	})
	t.Run("old data slot reused by another row's forward", func(t *testing.T) {
		cpTwin(t, cpFwdFull, heapIT, func(r *cpRun) {
			r.plan(cpUpd(heapIT, cpFwd, updRow(t, 80, 65)))
			if ch := r.plan(cpUpd(heapIT, storage.RID{Page: 0, Slot: 20}, updRow(t, 81, 215))); ch.Data() != data {
				t.Fatalf("test bug: second forward at %v", ch.Data())
			}
			r.rejectUpd(heapIT, data, updRow(t, 82, 30), "data slot of a planned forward")
			r.rejectDel(data, "data slot of a planned forward")
		})
	})
	t.Run("data slot of a forwarded row deleted in the batch", func(t *testing.T) {
		cpTwin(t, cpFwdFull, heapIT, func(r *cpRun) {
			r.plan(cpDel(cpFwd))
			r.rejectUpd(heapIT, data, updRow(t, 81, 30), "freed data slot")
			r.rejectDel(data, "freed data slot")
			r.plan(cpIns(heapIT, heapTextRow(800, 100)))
		})
	})
	t.Run("slot freed by a planned delete", func(t *testing.T) {
		cpTwin(t, cpFwdFull, heapIT, func(r *cpRun) {
			for _, s := range []storage.SlotID{4, 30} {
				rid := storage.RID{Page: 0, Slot: s}
				r.plan(cpDel(rid))
				r.rejectUpd(heapIT, rid, updRow(t, 83, 30), "deleted in this batch")
				r.rejectDel(rid, "deleted in this batch")
			}
			r.plan(cpUpd(heapIT, storage.RID{Page: 0, Slot: 5}, updRow(t, 84, 200)))
		})
	})
}

// --- acceptance 13: aborted batches ------------------------------------------------------

func TestPlanUpdateDeleteAborted(t *testing.T) {
	for _, seed := range []int64{13, 1313} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			pa, a, pb, b := bpTwinsOf(t, bpMixed(seed, 400))
			before := bpSnapshot(t, pa, a)
			rows := cpScanRIDs(t, pa, a, ovIT2)
			rng := rand.New(rand.NewSource(seed))
			type call struct {
				del bool
				rid storage.RID
				row []value.Value
			}
			var calls []call
			for i, rid := range rows {
				if i%2 == 0 {
					calls = append(calls, call{rng.Intn(3) == 0, rid, ovRandRow(rng, 9000+i)})
				}
			}
			planAll := func(bt *storage.Batch) []storage.Change {
				var out []storage.Change
				for _, c := range calls {
					var ch storage.Change
					var err error
					if c.del {
						ch, err = bt.PlanDelete(c.rid)
					} else {
						ch, err = bt.PlanUpdate(ovIT2, c.rid, c.row)
					}
					heapPinned0(t, pa, "plan")
					if err != nil {
						t.Fatalf("plan on %v: %v", c.rid, err)
					}
					out = append(out, ch)
				}
				return out
			}
			ba := bpBegin(t, pa, a)
			first := planAll(ba)
			bpAbort(t, pa, ba)
			bpUnchanged(t, pa, a, before, "after Abort")
			for _, c := range calls[:3] {
				_, err := ba.PlanUpdate(ovIT2, c.rid, c.row)
				heapPinned0(t, pa, "PlanUpdate on an aborted batch")
				heapWantErr[*dberr.ExecError](t, "PlanUpdate on an aborted batch", err)
				_, err = ba.PlanDelete(c.rid)
				heapPinned0(t, pa, "PlanDelete on an aborted batch")
				heapWantErr[*dberr.ExecError](t, "PlanDelete on an aborted batch", err)
			}
			bpUnchanged(t, pa, a, before, "after plans on the aborted batch")
			// A new batch planning the same calls gets the same Changes.
			ba = bpBegin(t, pa, a)
			for i, ch := range planAll(ba) {
				bpSameChange(t, fmt.Sprintf("plan %d in the batch after Abort", i), ch, first[i])
			}
			bpAbort(t, pa, ba)
			bpUnchanged(t, pa, a, before, "after the second Abort")
			// Direct calls: the same results as on b, which never began.
			for i, c := range calls {
				var ea, eb error
				if c.del {
					ea, eb = a.Delete(c.rid), b.Delete(c.rid)
				} else {
					ea, eb = a.Update(ovIT2, c.rid, c.row), b.Update(ovIT2, c.rid, c.row)
				}
				heapPinned0(t, pa, "direct call")
				if ea != nil || eb != nil {
					t.Fatalf("direct call %d after Abort: %v, twin %v", i, ea, eb)
				}
				if c.del {
					continue
				}
				if la, lb := updLocate(t, pa, a, c.rid), updLocate(t, pb, b, c.rid); la != lb || la != first[i].Data() {
					t.Fatalf("direct Update %d after Abort: Locate %v, twin %v, the aborted plan's Data() %v", i, la, lb, first[i].Data())
				}
			}
			for i := 0; i < 20; i++ {
				row := ovRandRow(rng, 9900+i)
				ra, ea := a.Insert(ovIT2, row)
				rb, eb := b.Insert(ovIT2, row)
				if ea != nil || eb != nil || ra != rb {
					t.Fatalf("Insert %d after Abort: %v %v, twin %v %v", i, ra, ea, rb, eb)
				}
				rows = append(rows, ra)
			}
			bpSameReads(t, pa, a, pb, b, ovIT2, rows, "after Abort and direct calls")
		})
	}
}

// --- acceptance 14: updates after ADD COLUMN ------------------------------------------------

func TestPlanUpdateAfterAddColumn(t *testing.T) {
	fa, fb := heapAlter(t), heapAlter(t)
	k := fa.newKinds
	var rids []storage.RID
	for _, e := range fa.old {
		rids = append(rids, e.rid)
	}
	cpTwinOn(t, fa.p, fa.h, fb.p, fb.h, k, func(r *cpRun) {
		r.plan(cpUpd(k, fa.old[0].rid, []value.Value{value.Int(1), value.Text("uno"), value.Bool(true)}))
		r.plan(cpUpd(k, fa.old[10].rid, []value.Value{value.Int(10), value.Text(strings.Repeat("w", 256)), value.Bool(false)}))
		r.plan(cpUpd(k, fa.old[82].rid, []value.Value{value.Int(82), value.Text(strings.Repeat("v", 200)), value.Null()}))
		r.plan(cpIns(k, []value.Value{value.Int(7), value.Text("seven"), value.Bool(true)}))
		r.plan(cpUpd(k, fa.old[1].rid, []value.Value{value.Null(), value.Null(), value.Bool(false)}))
		if _, ok := r.upd(k, fa.old[50].rid, []value.Value{value.Int(50), value.Text("two values")}); ok {
			t.Fatalf("PlanUpdate with the new kinds and two values succeeded")
		}
		if _, ok := r.upd(k, fa.old[51].rid, []value.Value{value.Int(51), value.Text(strings.Repeat("x", 256))}); ok {
			t.Fatalf("PlanUpdate with the new kinds and two values succeeded")
		}
		r.plan(cpUpd(k, fa.old[50].rid, []value.Value{value.Int(50), value.Text(strings.Repeat("y", 250)), value.Bool(true)}))
		r.plan(cpDel(fa.old[2].rid))
		r.plan(cpUpd(k, fa.old[60].rid, []value.Value{value.Int(60), value.Text(ovBytes(60, fpMax(1))), value.Bool(true)}))
	})
	// At least one of the updates forwarded.
	forwarded := false
	for _, rid := range rids {
		if loc, err := fb.h.Locate(rid); err == nil && loc != rid {
			forwarded = true
		}
	}
	if !forwarded {
		t.Fatalf("test bug: no update forwarded")
	}
}

// --- acceptance 15: nothing pinned -----------------------------------------------------------

func TestPlanUpdateDeletePinnedZero(t *testing.T) {
	p, h := heapNew(t)
	e := cpErrBuild(t, p, h)
	b := bpBegin(t, p, h)
	calls := []func() error{
		func() error { _, err := b.PlanUpdate(ovIT2, e.live[0], opRow(1, fpMax(2), 10)); return err },
		func() error { _, err := b.PlanUpdate(ovIT2, e.live[4], opRow(2, 10, -1)); return err },
		func() error { _, err := b.PlanDelete(e.spilled); return err },
		func() error { _, err := b.PlanUpdate(ovIT2, e.live[1], opBadRow()); return err },
		func() error { _, err := b.PlanUpdate(ovIT2, e.live[0], opRow(3, 1, 1)); return err },
		func() error { _, err := b.PlanDelete(e.live[0]); return err },
		func() error { _, err := b.PlanDelete(e.dataSlot); return err },
		func() error { _, err := b.PlanUpdate(ovIT2, e.bad["page NumPages"], opRow(4, 1, 1)); return err },
		func() error { _, err := b.PlanDelete(e.bad["free page, slot 0"]); return err },
		func() error { _, err := b.PlanUpdate(fpT16, e.live[1], ovTexts(1, 16, 1000)); return err },
	}
	wantErr := []bool{false, false, false, true, true, true, true, true, true, true}
	for i, call := range calls {
		err := call()
		heapPinned0(t, p, fmt.Sprintf("plan %d", i))
		if (err != nil) != wantErr[i] {
			t.Fatalf("plan %d: error %v, want error %v", i, err, wantErr[i])
		}
	}
	bpAbort(t, p, b)
	_, err := b.PlanUpdate(ovIT2, e.live[1], opRow(5, 1, 1))
	heapPinned0(t, p, "PlanUpdate on an aborted batch")
	heapWantErr[*dberr.ExecError](t, "PlanUpdate on an aborted batch", err)
	_, err = b.PlanDelete(e.live[1])
	heapPinned0(t, p, "PlanDelete on an aborted batch")
	heapWantErr[*dberr.ExecError](t, "PlanDelete on an aborted batch", err)
}

// --- acceptance 16: seeded random sequence -------------------------------------------------

func cpRandomRun(t *testing.T, seed int64, ops int) {
	rng := rand.New(rand.NewSource(seed))
	pa, a := heapNew(t)
	pb, b := heapNew(t)
	var live []storage.RID
	batches, upd, del, failed, done := 0, 0, 0, 0, 0
	for done < ops {
		n := 1 + rng.Intn(50)
		var u, d, f int
		r := cpTwinOn(t, pa, a, pb, b, ovIT2, func(r *cpRun) {
			u, d, f = cpRandomBatch(r, rng, live, n, done)
		})
		upd, del, failed = upd+u, del+d, failed+f
		done += n
		batches++
		for _, c := range r.calls {
			if c.err != "nil" {
				continue
			}
			switch c.kind {
			case storage.ChangeInsert:
				live = append(live, c.rid)
			case storage.ChangeDelete:
				i := slices.Index(live, c.rid)
				live = slices.Delete(live, i, i+1)
			}
		}
		if got := len(cpScanRIDs(t, pb, b, ovIT2)); got != len(live) {
			t.Fatalf("test bug: twin has %d rows, tracked %d", got, len(live))
		}
	}
	if batches < 40 || upd < 500 || del < 300 || failed < 20 {
		t.Fatalf("test bug: %d batches, %d updates, %d deletes, %d failed calls", batches, upd, del, failed)
	}
}

func TestPlanRandomAgainstTwin(t *testing.T) {
	for _, seed := range []int64{17, 2027} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel() // each run has its own pools
			cpRandomRun(t, seed, 3000)
		})
	}
}
