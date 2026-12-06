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

// Step 18: Commit ends a batch's planning, and Heap.Apply makes each
// committed Change at exactly its planned slots and pages, using only what
// the Change carries, so that a heap which never planned it can replay it
// (D-09, D-16, D-17, D-22, D-28, D-40, D-46).
//
// Most tests run three heaps built by the same calls:
//   - A plans a batch, commits it and applies its Changes in plan order;
//   - B (the twin) makes the same Insert/Update/Delete calls directly, one
//     after each of A's Applies (a failed plan's call must fail on B with the
//     same D-46 kind);
//   - C (the replay heap) never begins a batch and is given A's Change values
//     through Apply alone (replay mode), sometimes after OpenHeap.
//
// They must agree on every Get, Locate, Scan and NumPages. Expected values
// come from the twins, never from predicted page numbers, except for the two
// counts the step fixes (NumPages after a batch, and the no-leak check).
// Helpers come from batch_test.go, batch_change_test.go, heap_test.go,
// heap_update_test.go, heap_delete_test.go, heap_free_test.go,
// heap_open_test.go and overflow_test.go.

// --- helpers ----------------------------------------------------------------

// apHeap is a heap and its pool.
type apHeap struct {
	p *storage.Pool
	h *storage.Heap
}

// apNew builds a heap on its own pool with build.
func apNew(t *testing.T, build func(t *testing.T, p *storage.Pool, h *storage.Heap)) *apHeap {
	t.Helper()
	p, h := heapNew(t)
	build(t, p, h)
	return &apHeap{p: p, h: h}
}

// apThree builds A, B and C with build.
func apThree(t *testing.T, build func(t *testing.T, p *storage.Pool, h *storage.Heap)) (*apHeap, *apHeap, *apHeap) {
	t.Helper()
	return apNew(t, build), apNew(t, build), apNew(t, build)
}

// reopen replaces x's heap with OpenHeap of its file.
func (x *apHeap) reopen(t *testing.T) {
	t.Helper()
	x.h = opOpen(t, x.p, x.h.File())
}

func (x *apHeap) pages(t *testing.T) int {
	t.Helper()
	return heapPages(t, x.p, x.h)
}

func (x *apHeap) snap(t *testing.T) bpSnap {
	t.Helper()
	return bpSnapshot(t, x.p, x.h)
}

// apDirect makes op on x directly.
func apDirect(t *testing.T, x *apHeap, op cpOp) (storage.RID, error) {
	t.Helper()
	var rid storage.RID
	var err error
	switch op.kind {
	case storage.ChangeInsert:
		rid, err = x.h.Insert(op.cols, op.row)
	case storage.ChangeUpdate:
		err = x.h.Update(op.cols, op.rid, op.row)
	default:
		err = x.h.Delete(op.rid)
	}
	heapPinned0(t, x.p, fmt.Sprintf("direct %v on %v", op.kind, op.rid))
	return rid, err
}

// apPlan plans op in b.
func apPlan(t *testing.T, p *storage.Pool, b *storage.Batch, op cpOp) (storage.Change, error) {
	t.Helper()
	var ch storage.Change
	var err error
	switch op.kind {
	case storage.ChangeInsert:
		ch, err = b.PlanInsert(op.cols, op.row)
	case storage.ChangeUpdate:
		ch, err = b.PlanUpdate(op.cols, op.rid, op.row)
	default:
		ch, err = b.PlanDelete(op.rid)
	}
	heapPinned0(t, p, fmt.Sprintf("plan %v on %v", op.kind, op.rid))
	return ch, err
}

func apApply(t *testing.T, x *apHeap, ch storage.Change, what string) error {
	t.Helper()
	err := x.h.Apply(ch)
	heapPinned0(t, x.p, what+": Apply")
	return err
}

func apApplyOK(t *testing.T, x *apHeap, ch storage.Change, what string) {
	t.Helper()
	if err := apApply(t, x, ch, what); err != nil {
		t.Fatalf("%s: Apply(%v change at %v, data %v, pages %v): %v", what, ch.Kind(), ch.RID(), ch.Data(), ch.Pages(), err)
	}
}

func apApplyFails(t *testing.T, x *apHeap, ch storage.Change, what string) {
	t.Helper()
	heapWantErr[*dberr.ExecError](t, what+": Apply", apApply(t, x, ch, what))
}

func apCommit(t *testing.T, p *storage.Pool, b *storage.Batch, what string) {
	t.Helper()
	err := b.Commit()
	heapPinned0(t, p, what+": Commit")
	if err != nil {
		t.Fatalf("%s: Commit: %v", what, err)
	}
}

func apCommitFails(t *testing.T, p *storage.Pool, b *storage.Batch, what string) {
	t.Helper()
	err := b.Commit()
	heapPinned0(t, p, what+": Commit")
	heapWantErr[*dberr.ExecError](t, what+": Commit", err)
}

// apRefused checks that Begin, Insert, Update and Delete on x all return a
// *dberr.ExecError and change nothing. upd and del name live rows that the
// calls would otherwise change.
func apRefused(t *testing.T, x *apHeap, upd, del storage.RID, what string) {
	t.Helper()
	before := x.snap(t)
	bpBeginFails(t, x.p, x.h, what)
	_, err := x.h.Insert(ovIT2, opRow(9001, 20, fpMax(1)))
	heapPinned0(t, x.p, what+": Insert")
	heapWantErr[*dberr.ExecError](t, what+": Insert", err)
	err = x.h.Update(ovIT2, upd, opRow(9002, fpMax(2), 5))
	heapPinned0(t, x.p, what+": Update")
	heapWantErr[*dberr.ExecError](t, what+": Update", err)
	err = x.h.Delete(del)
	heapPinned0(t, x.p, what+": Delete")
	heapWantErr[*dberr.ExecError](t, what+": Delete", err)
	bpUnchanged(t, x.p, x.h, before, what+": refused calls")
}

// apRun is one batch: planned on A, committed, applied on A in plan order,
// made directly on B, and replayed on C (if not nil).
type apRun struct {
	t       *testing.T
	cols    []value.Kind
	a, b    *apHeap
	c       *apHeap
	batch   *storage.Batch
	n0      int    // NumPages before Begin
	before  bpSnap // A before Begin
	probe   []storage.RID
	ops     []cpOp
	chs     []storage.Change // per op; zero if its plan failed
	errs    []string         // per op: the plan's error kind
	next    int              // ops[next] is the next op to make
	applied int              // successful Applies on A
}

func apStart(t *testing.T, cols []value.Kind, a, b, c *apHeap) *apRun {
	t.Helper()
	if na, nb := a.pages(t), b.pages(t); na != nb {
		t.Fatalf("test bug: A has %d pages, twin %d", na, nb)
	}
	if c != nil && c.pages(t) != a.pages(t) {
		t.Fatalf("test bug: A has %d pages, replay heap %d", a.pages(t), c.pages(t))
	}
	r := &apRun{t: t, cols: cols, a: a, b: b, c: c}
	r.n0 = a.pages(t)
	r.probe = cpScanRIDs(t, b.p, b.h, cols)
	r.before = a.snap(t)
	r.batch = bpBegin(t, a.p, a.h)
	return r
}

func (r *apRun) plan(op cpOp) (storage.Change, error) {
	r.t.Helper()
	ch, err := apPlan(r.t, r.a.p, r.batch, op)
	r.ops = append(r.ops, op)
	r.chs = append(r.chs, ch)
	r.errs = append(r.errs, opErrKind(err))
	if err == nil {
		r.probe = append(r.probe, ch.RID(), ch.Data())
	} else if op.kind != storage.ChangeInsert {
		r.probe = append(r.probe, op.rid)
	}
	return ch, err
}

func (r *apRun) mustPlan(op cpOp) storage.Change {
	r.t.Helper()
	ch, err := r.plan(op)
	if err != nil {
		r.t.Fatalf("test bug: plan %v on %v failed: %v", op.kind, op.rid, err)
	}
	return ch
}

func (r *apRun) planAll(ops []cpOp) {
	r.t.Helper()
	for _, op := range ops {
		r.plan(op)
	}
}

// planned is the successful plans' Changes, in plan order.
func (r *apRun) planned() []storage.Change {
	var out []storage.Change
	for i, ch := range r.chs {
		if r.errs[i] == "nil" {
			out = append(out, ch)
		}
	}
	return out
}

// commit commits and checks that nothing is visible yet (acceptance 1):
// A's bytes and NumPages are as before Begin, and A agrees with B, which
// hasn't made any call, on every read.
func (r *apRun) commit() {
	t := r.t
	t.Helper()
	apCommit(t, r.a.p, r.batch, "batch")
	bpUnchanged(t, r.a.p, r.a.h, r.before, "after Commit")
	r.same(r.b, "after Commit, before the first Apply")
	bpUnchanged(t, r.a.p, r.a.h, r.before, "after Commit and reads")
}

func (r *apRun) same(x *apHeap, when string) {
	r.t.Helper()
	bpSameReads(r.t, r.a.p, r.a.h, x.p, x.h, r.cols, r.probe, when)
}

// applyNext makes the next op: for a failed plan, B's direct call, which
// must fail with the same kind; for a Change, A.Apply, the acceptance 2
// checks on A, B's direct call, and C.Apply. It returns false when no
// Change is left.
func (r *apRun) applyNext() (storage.Change, bool) {
	t := r.t
	t.Helper()
	for r.next < len(r.ops) {
		i := r.next
		r.next++
		op := r.ops[i]
		what := fmt.Sprintf("op #%d (%v on %v, %s)", i, op.kind, op.rid, bpShow(op.row))
		if r.errs[i] != "nil" {
			_, err := apDirect(t, r.b, op)
			if k := opErrKind(err); k != r.errs[i] {
				t.Fatalf("%s: plan error %s, twin's direct call error %s (%v)", what, r.errs[i], k, err)
			}
			continue
		}
		ch := r.chs[i]
		apApplyOK(t, r.a, ch, what)
		r.applied++
		apWantApplied(t, r.a, r.cols, op, ch, what)
		rid, err := apDirect(t, r.b, op)
		if err != nil {
			t.Fatalf("%s: twin's direct call failed: %v", what, err)
		}
		if op.kind == storage.ChangeInsert && rid != ch.RID() {
			t.Fatalf("%s: twin's Insert = %v, RID() = %v", what, rid, ch.RID())
		}
		if r.c != nil {
			apApplyOK(t, r.c, ch, what+" on the replay heap")
		}
		return ch, true
	}
	return storage.Change{}, false
}

// apWantApplied checks a just-applied Change on x: Get(RID()) returns the
// planned row and Locate(RID()) is Data(); after a delete, Get(RID()) is a
// *dberr.ExecError.
func apWantApplied(t *testing.T, x *apHeap, cols []value.Kind, op cpOp, ch storage.Change, what string) {
	t.Helper()
	if op.kind == storage.ChangeDelete {
		_, err := x.h.Get(cols, ch.RID())
		heapPinned0(t, x.p, what+": Get")
		heapWantErr[*dberr.ExecError](t, what+": Get of the deleted row", err)
		return
	}
	heapWantRow(t, what+": Get(RID())", heapGet(t, x.p, x.h, op.cols, ch.RID()), op.row)
	if loc := updLocate(t, x.p, x.h, ch.RID()); loc != ch.Data() {
		t.Fatalf("%s: Locate(RID()) = %v, Data() = %v", what, loc, ch.Data())
	}
}

// applyAll applies every remaining Change; each says whether to compare A
// with B (and C) after every Apply. Then it checks the final reads and
// acceptance 3's NumPages.
func (r *apRun) applyAll(each bool) {
	t := r.t
	t.Helper()
	for {
		_, ok := r.applyNext()
		if !ok {
			break
		}
		if each {
			when := fmt.Sprintf("after Apply #%d", r.applied)
			r.same(r.b, when+" (twin after the same call)")
			if r.c != nil {
				r.same(r.c, when+" (replay heap)")
			}
		}
	}
	r.same(r.b, "after the batch (twin)")
	if r.c != nil {
		r.same(r.c, "after the batch (replay heap)")
	}
	r.wantPages()
}

// wantPages checks acceptance 3: NumPages is its value before Begin plus the
// ids >= that value across the batch's Pages().
func (r *apRun) wantPages() {
	t := r.t
	t.Helper()
	want := r.n0
	for _, ch := range r.planned() {
		for _, id := range ch.Pages() {
			if int(id) >= r.n0 {
				want++
			}
		}
	}
	if n := r.a.pages(t); n != want {
		t.Fatalf("after the batch: NumPages = %d, want %d (%d before Begin + new ids in Pages())", n, want, r.n0)
	}
}

// live updates live (row RIDs) with the batch's successful inserts and
// deletes.
func (r *apRun) live(live []storage.RID) []storage.RID {
	for i, op := range r.ops {
		if r.errs[i] != "nil" {
			continue
		}
		switch op.kind {
		case storage.ChangeInsert:
			live = append(live, r.chs[i].RID())
		case storage.ChangeDelete:
			j := slices.Index(live, op.rid)
			live = slices.Delete(live, j, j+1)
		}
	}
	return live
}

// apFind returns the RID of x's row whose first value is id.
func apFind(t *testing.T, x *apHeap, id int) storage.RID {
	t.Helper()
	for _, e := range heapScanAll(t, x.p, x.h, ovIT2) {
		if e.row[0] == value.Int(int64(id)) {
			return e.rid
		}
	}
	t.Fatalf("test bug: no row %d", id)
	return storage.RID{}
}

// apBuild: page 0 packed with ~110-byte ovIT2 rows (the last one on page
// 1), row 500 spilled (3 overflow pages), {0,3} forwarded, {0,4} forwarded
// with a spilled value, and row 501's overflow page freed by a delete.
func apBuild(t *testing.T, p *storage.Pool, h *storage.Heap) {
	t.Helper()
	updPack(t, p, h, ovIT2, func(i int) []value.Value { return opRow(i, 90, -1) })
	heapInsert(t, p, h, ovIT2, opRow(500, fpMax(2), 300))
	gone := heapInsert(t, p, h, ovIT2, opRow(501, fpMax(1), -1))
	updUpdate(t, p, h, ovIT2, storage.RID{Page: 0, Slot: 3}, opRow(502, 256, 256))
	updUpdate(t, p, h, ovIT2, storage.RID{Page: 0, Slot: 4}, opRow(503, fpMax(1), 256))
	heapDelete(t, p, h, gone)
	for _, rid := range []storage.RID{{Page: 0, Slot: 3}, {Page: 0, Slot: 4}} {
		if updLocate(t, p, h, rid) == rid {
			t.Fatalf("test bug: %v not forwarded", rid)
		}
	}
}

var (
	apInPlace = storage.RID{Page: 0, Slot: 1}
	apGrows   = storage.RID{Page: 0, Slot: 2}
	apFwd     = storage.RID{Page: 0, Slot: 3}
	apFwdSpil = storage.RID{Page: 0, Slot: 4}
)

// apScript is a batch on apBuild's heap x covering each kind of change:
// an insert taking the free page, an in-place update, a forwarding update
// with a new chain, a forwarded row returning home, a delete of a forwarded
// spilled row, an update freeing 3 overflow pages, an insert taking them, a
// delete and an insert reusing a slot, inserts that need new slotted pages,
// and two failing plans.
func apScript(t *testing.T, x *apHeap) []cpOp {
	t.Helper()
	ops := []cpOp{
		cpIns(ovIT2, opRow(600, fpMax(1), -1)),
		cpUpd(ovIT2, apInPlace, opRow(601, 50, -1)),
		cpUpd(ovIT2, apGrows, opRow(602, fpMax(2), 256)),
		cpUpd(ovIT2, apFwd, opRow(603, 20, -1)),
		cpDel(apFwdSpil),
		cpUpd(ovIT2, apFind(t, x, 500), opRow(604, 10, 10)),
		cpIns(ovIT2, opRow(605, fpMax(3), -1)),
		cpDel(storage.RID{Page: 0, Slot: 5}),
		cpIns(ovIT2, opRow(606, 30, -1)),
	}
	for i := 0; i < 10; i++ {
		ops = append(ops, cpIns(ovIT2, opRow(610+i, 256, 256)))
	}
	return append(ops,
		cpIns(ovIT2, opBadRow()),
		cpUpd(ovIT2, storage.RID{Page: 0, Slot: 6}, ovBadRows()[4].row),
		cpUpd(ovIT2, storage.RID{Page: 0, Slot: 7}, opRow(620, 60, fpMax(1))),
	)
}

// TestApplyScriptShape checks, on direct calls, that apScript does what its
// comment says, so the tests built on it cover each kind of change.
func TestApplyScriptShape(t *testing.T) {
	x := apNew(t, apBuild)
	n0 := x.pages(t)
	free := len(fpNotSlotted(t, x.p, x.h, "built"))
	ops := apScript(t, x)
	for i, op := range ops {
		rid, err := apDirect(t, x, op)
		if (err != nil) != (i == 19 || i == 20) {
			t.Fatalf("test bug: op #%d error %v", i, err)
		}
		switch i {
		case 0:
			if x.pages(t) != n0 {
				t.Fatalf("test bug: op 0 grew the file")
			}
		case 2:
			if updLocate(t, x.p, x.h, apGrows) == apGrows {
				t.Fatalf("test bug: %v not forwarded", apGrows)
			}
		case 3:
			if updLocate(t, x.p, x.h, apFwd) != apFwd {
				t.Fatalf("test bug: %v not home", apFwd)
			}
		case 8:
			if rid.Page != 0 {
				t.Fatalf("test bug: op 8 at %v", rid)
			}
		}
	}
	if x.pages(t) <= n0+1 || free == 0 {
		t.Fatalf("test bug: %d -> %d pages, %d free", n0, x.pages(t), free)
	}
}

// apRandomOps returns n random calls for a batch on x: inserts (some
// failing), and updates and deletes of rows in live, each named at most
// once (an update sometimes keeps a value of the row, sometimes fails).
func apRandomOps(t *testing.T, rng *rand.Rand, x *apHeap, live []storage.RID, n, id int) []cpOp {
	t.Helper()
	pool := slices.Clone(live)
	pick := func() storage.RID {
		i := rng.Intn(len(pool))
		rid := pool[i]
		pool[i] = pool[len(pool)-1]
		pool = pool[:len(pool)-1]
		return rid
	}
	var ops []cpOp
	for i := 0; i < n; i++ {
		k := rng.Intn(100)
		switch {
		case k < 40 || len(pool) == 0:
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
			ops = append(ops, cpIns(ovIT2, row))
		case k < 75:
			rid := pick()
			var row []value.Value
			switch y := rng.Intn(20); {
			case y == 0:
				row = ovBadRows()[rng.Intn(len(ovBadRows()))].row
			case y < 6:
				row = ovRandRow(rng, id+i)
				old := heapGet(t, x.p, x.h, ovIT2, rid)
				c := 1 + rng.Intn(2)
				row[c] = old[c]
			case y < 9:
				row = opRow(id+i, rng.Intn(300), rng.Intn(40)-1)
			default:
				row = ovRandRow(rng, id+i)
			}
			ops = append(ops, cpUpd(ovIT2, rid, row))
		default:
			ops = append(ops, cpDel(pick()))
		}
	}
	return ops
}

// apFurtherOps are direct calls to make after a batch on x: inserts needing
// 1-3 free pages, a failing insert, inserts needing new slotted pages, and
// updates and deletes of x's rows (if it has 3 or more) that free and take
// overflow pages.
func apFurtherOps(t *testing.T, x *apHeap) []cpOp {
	t.Helper()
	rids := cpScanRIDs(t, x.p, x.h, ovIT2)
	var ops []cpOp
	for k := 1; k <= 3; k++ {
		ops = append(ops, cpIns(ovIT2, opRow(800+k, fpMax(k), -1)), cpIns(ovIT2, opRow(810+k, fpMin(k), fpMin(1))))
	}
	ops = append(ops, cpIns(ovIT2, opBadRow()))
	for i := 0; i < 12; i++ {
		ops = append(ops, cpIns(ovIT2, opRow(820+i, 256, 256)))
	}
	if len(rids) < 3 {
		return ops
	}
	return append(ops,
		cpUpd(ovIT2, rids[0], opRow(840, fpMax(2), 30)),
		cpDel(rids[1]),
		cpDel(rids[len(rids)-1]),
		cpIns(ovIT2, opRow(841, fpMax(2), fpMax(1))),
		cpUpd(ovIT2, rids[2], opRow(842, 5, -1)),
		cpIns(ovIT2, opRow(843, fpMax(3), 7)),
		cpDel(rids[1]),
	)
}

// apSameCalls makes ops directly on every heap and checks that each call
// returns what it returns on hs[0] (RID and error kind) and that NumPages
// stays equal; then every heap must agree with hs[0] on every read.
func apSameCalls(t *testing.T, hs []*apHeap, ops []cpOp, when string) {
	t.Helper()
	probe := cpScanRIDs(t, hs[0].p, hs[0].h, ovIT2)
	for i, op := range ops {
		rid0, err0 := apDirect(t, hs[0], op)
		for j, x := range hs[1:] {
			rid, err := apDirect(t, x, op)
			if opErrKind(err) != opErrKind(err0) || rid != rid0 {
				t.Fatalf("%s: call #%d (%v on %v): heap %d returned %v, %s (%v); heap 0 returned %v, %s (%v)",
					when, i, op.kind, op.rid, j+1, rid, opErrKind(err), err, rid0, opErrKind(err0), err0)
			}
			if n, n0 := x.pages(t), hs[0].pages(t); n != n0 {
				t.Fatalf("%s: after call #%d: heap %d has NumPages %d, heap 0 %d", when, i, j+1, n, n0)
			}
		}
		probe = append(probe, op.rid, rid0)
	}
	for j, x := range hs[1:] {
		bpSameReads(t, hs[0].p, hs[0].h, x.p, x.h, ovIT2, probe, fmt.Sprintf("%s: heap %d after the calls", when, j+1))
	}
}

// --- acceptance 1: nothing is visible between Commit and the first Apply -----

func TestApplyCommitInvisible(t *testing.T) {
	t.Run("script", func(t *testing.T) {
		a, b, _ := apThree(t, apBuild)
		r := apStart(t, ovIT2, a, b, nil)
		r.planAll(apScript(t, a))
		r.commit()
		// Reading again changes nothing either.
		r.same(b, "after Commit, second read")
		bpUnchanged(t, a.p, a.h, r.before, "after Commit, second read")
		r.applyAll(true)
	})
	for _, seed := range []int64{18, 1818} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			a, b, _ := apThree(t, bpMixed(seed, 300))
			rng := rand.New(rand.NewSource(seed))
			r := apStart(t, ovIT2, a, b, nil)
			r.planAll(apRandomOps(t, rng, a, cpScanRIDs(t, a.p, a.h, ovIT2), 60, 5000))
			r.commit()
			r.applyAll(false)
		})
	}
}

// --- acceptance 2, 3 and 4: apply, direct calls and replay agree -----------------

func TestApplyMatchesDirectAndReplay(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		name := "replay heap kept"
		if reopen {
			name = "replay heap reopened"
		}
		t.Run(name+"/script", func(t *testing.T) {
			a, b, c := apThree(t, apBuild)
			if reopen {
				c.reopen(t)
			}
			r := apStart(t, ovIT2, a, b, c)
			r.planAll(apScript(t, a))
			r.commit()
			r.applyAll(true)
		})
		for _, seed := range []int64{4, 44, 444} {
			t.Run(fmt.Sprintf("%s/seed %d", name, seed), func(t *testing.T) {
				a, b, c := apThree(t, bpMixed(seed, 400))
				rng := rand.New(rand.NewSource(seed))
				r := apStart(t, ovIT2, a, b, c)
				r.planAll(apRandomOps(t, rng, a, cpScanRIDs(t, a.p, a.h, ovIT2), 80, 5000))
				if reopen {
					c.reopen(t)
				}
				r.commit()
				r.applyAll(true)
			})
		}
	}
	t.Run("from an empty heap", func(t *testing.T) {
		a, b, c := apThree(t, bpNoBuild)
		r := apStart(t, ovIT2, a, b, c)
		r.mustPlan(cpIns(ovIT2, opRow(1, 10, -1)))
		r.mustPlan(cpIns(ovIT2, opRow(2, fpMax(2), fpMin(1))))
		for i := 0; i < 9; i++ {
			r.mustPlan(cpIns(ovIT2, opRow(3+i, 256, 256)))
		}
		r.commit()
		r.applyAll(true)
	})
	t.Run("deleting every row", func(t *testing.T) {
		a, b, c := apThree(t, apBuild)
		r := apStart(t, ovIT2, a, b, c)
		for _, rid := range cpScanRIDs(t, a.p, a.h, ovIT2) {
			r.mustPlan(cpDel(rid))
		}
		r.commit()
		r.applyAll(true)
		if n := len(cpScanRIDs(t, a.p, a.h, ovIT2)); n != 0 {
			t.Fatalf("%d rows left", n)
		}
	})
}

// --- acceptance 5: later direct calls agree (the free-page list is kept) --------

func TestApplyKeepsFreeListInStep(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		t.Run(fmt.Sprintf("script, replay heap reopened %v", reopen), func(t *testing.T) {
			a, b, c := apThree(t, apBuild)
			if reopen {
				c.reopen(t)
			}
			r := apStart(t, ovIT2, a, b, c)
			r.planAll(apScript(t, a))
			r.commit()
			r.applyAll(false)
			apSameCalls(t, []*apHeap{b, a, c}, apFurtherOps(t, b), "after the batch")
		})
	}
	// A batch that only frees pages, and one that only takes free pages.
	t.Run("frees only", func(t *testing.T) {
		a, b, c := apThree(t, apBuild)
		r := apStart(t, ovIT2, a, b, c)
		r.mustPlan(cpDel(apFind(t, a, 500)))
		r.mustPlan(cpUpd(ovIT2, apFwdSpil, opRow(700, 3, 3)))
		r.commit()
		r.applyAll(true)
		apSameCalls(t, []*apHeap{b, a, c}, apFurtherOps(t, b), "after a freeing batch")
	})
	t.Run("takes only", func(t *testing.T) {
		build := func(t *testing.T, p *storage.Pool, h *storage.Heap) {
			apBuild(t, p, h)
			heapDelete(t, p, h, apFind(t, &apHeap{p, h}, 500))
		}
		a, b, c := apThree(t, build)
		r := apStart(t, ovIT2, a, b, c)
		r.mustPlan(cpIns(ovIT2, opRow(701, fpMax(1), -1)))
		r.mustPlan(cpUpd(ovIT2, apInPlace, opRow(702, fpMax(2), 4)))
		r.commit()
		r.applyAll(true)
		apSameCalls(t, []*apHeap{b, a, c}, apFurtherOps(t, b), "after a taking batch")
	})
	for _, seed := range []int64{5, 55} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			a, b, c := apThree(t, bpMixed(seed, 400))
			rng := rand.New(rand.NewSource(seed))
			r := apStart(t, ovIT2, a, b, c)
			r.planAll(apRandomOps(t, rng, a, cpScanRIDs(t, a.p, a.h, ovIT2), 60, 5000))
			r.commit()
			r.applyAll(false)
			apSameCalls(t, []*apHeap{b, a, c}, apFurtherOps(t, b), "after the batch")
		})
	}
}

// --- acceptance 6: applying the same Change again in replay mode -----------------

// apTwice runs a batch of ops on apBuild-like heaps: A applies each Change
// once, B makes the calls, and C applies each Change twice in a row. After
// every second Apply, C must agree with B; then later direct calls must
// agree on A, B and C.
func apTwice(t *testing.T, build func(t *testing.T, p *storage.Pool, h *storage.Heap), ops func(x *apHeap) []cpOp) {
	t.Helper()
	a, b, c := apThree(t, build)
	r := apStart(t, ovIT2, a, b, nil)
	r.planAll(ops(a))
	r.commit()
	for {
		ch, ok := r.applyNext()
		if !ok {
			break
		}
		apApplyOK(t, c, ch, "replay")
		r.same(c, "replay heap after the first Apply")
		apApplyOK(t, c, ch, "same Change again")
		r.same(c, "replay heap after the same Change again")
		r.same(b, "A after its Apply")
	}
	r.wantPages()
	if c.pages(t) != a.pages(t) {
		t.Fatalf("replay heap NumPages %d, A %d", c.pages(t), a.pages(t))
	}
	apSameCalls(t, []*apHeap{b, a, c}, apFurtherOps(t, b), "after the batch")
}

func TestApplyAgainIsNoOp(t *testing.T) {
	one := func(op func(x *apHeap) cpOp) func(x *apHeap) []cpOp {
		return func(x *apHeap) []cpOp { return []cpOp{op(x)} }
	}
	cases := []struct {
		name string
		ops  func(x *apHeap) []cpOp
	}{
		{"insert", one(func(*apHeap) cpOp { return cpIns(ovIT2, opRow(700, 30, -1)) })},
		{"spilled insert taking the free page and new pages", one(func(*apHeap) cpOp { return cpIns(ovIT2, opRow(701, fpMax(3), -1)) })},
		{"in-place update", one(func(*apHeap) cpOp { return cpUpd(ovIT2, apInPlace, opRow(702, 60, -1)) })},
		{"forwarding update with a new chain", one(func(*apHeap) cpOp { return cpUpd(ovIT2, apGrows, opRow(703, fpMax(2), 256)) })},
		{"update returning home", one(func(*apHeap) cpOp { return cpUpd(ovIT2, apFwd, opRow(704, 20, -1)) })},
		{"delete of a forwarded spilled row", one(func(*apHeap) cpOp { return cpDel(apFwdSpil) })},
		{"update freeing overflow pages", one(func(x *apHeap) cpOp { return cpUpd(ovIT2, apFind(t, x, 500), opRow(705, 5, 5)) })},
		{"inserts on new slotted pages", func(*apHeap) []cpOp {
			var ops []cpOp
			for i := 0; i < 10; i++ {
				ops = append(ops, cpIns(ovIT2, opRow(710+i, 256, 256)))
			}
			return ops
		}},
		{"the script", func(x *apHeap) []cpOp { return apScript(t, x) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			apTwice(t, apBuild, c.ops)
		})
	}
	for _, seed := range []int64{6, 66} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			apTwice(t, bpMixed(seed, 400), func(x *apHeap) []cpOp {
				rng := rand.New(rand.NewSource(seed))
				return apRandomOps(t, rng, x, cpScanRIDs(t, x.p, x.h, ovIT2), 60, 5000)
			})
		})
	}
	// Once A's batch is fully applied, A has no batch: applying its last
	// Change again is replay mode too.
	t.Run("on the planning heap after its batch", func(t *testing.T) {
		a, b, _ := apThree(t, apBuild)
		r := apStart(t, ovIT2, a, b, nil)
		r.mustPlan(cpIns(ovIT2, opRow(720, 20, -1)))
		last := r.mustPlan(cpDel(apFwdSpil))
		r.commit()
		r.applyAll(false)
		apApplyOK(t, a, last, "last Change again")
		r.same(b, "after the last Change again")
		apSameCalls(t, []*apHeap{b, a}, apFurtherOps(t, b), "after the batch")
	})
}

// --- acceptance 7 and 11: out-of-order Applies are detected ----------------------

func TestApplyOutOfOrderDetected(t *testing.T) {
	threeRows := threeRowsBuild
	bigPacked := func(t *testing.T, p *storage.Pool, h *storage.Heap) {
		updPack(t, p, h, ovIT2, func(i int) []value.Value { return opRow(i, 256, 256) })
	}
	type outOfOrder struct {
		name  string
		build func(t *testing.T, p *storage.Pool, h *storage.Heap)
		ops   []cpOp
		early int // the Change applied before its predecessors
		check func(t *testing.T, n0 int, chs []storage.Change)
	}
	var bigInserts []cpOp
	bigInserts = append(bigInserts, cpIns(ovIT2, opRow(100, fpMax(1), -1)))
	for i := 0; i < 8; i++ {
		bigInserts = append(bigInserts, cpIns(ovIT2, opRow(101+i, 256, 256)))
	}
	// The first big insert that lands on page n0+1, a new slotted page.
	firstOnNewPage := func(t *testing.T, n0 int, chs []storage.Change) int {
		for i, ch := range chs {
			if int(ch.RID().Page) == n0+1 {
				return i
			}
		}
		t.Fatalf("test bug: no change lands on page %d", n0+1)
		return 0
	}
	cases := []outOfOrder{
		{"insert at a slot beyond the slot count", threeRows,
			[]cpOp{cpIns(ovIT2, opRow(10, 20, -1)), cpIns(ovIT2, opRow(11, 20, -1))}, 1,
			func(t *testing.T, n0 int, chs []storage.Change) {
				if chs[0].RID() != (storage.RID{Page: 0, Slot: 3}) || chs[1].RID() != (storage.RID{Page: 0, Slot: 4}) {
					t.Fatalf("test bug: RIDs %v, %v", chs[0].RID(), chs[1].RID())
				}
			}},
		{"spilled insert at a slot beyond the slot count, chain at NumPages", threeRows,
			[]cpOp{cpIns(ovIT2, opRow(10, 20, -1)), cpIns(ovIT2, opRow(11, fpMax(2), -1))}, 1,
			func(t *testing.T, n0 int, chs []storage.Change) {
				if chs[1].RID() != (storage.RID{Page: 0, Slot: 4}) || !slices.Equal(bpSet(chs[1].Pages()), []storage.PageID{1, 2}) || n0 != 1 {
					t.Fatalf("test bug: RID %v, Pages %v, n0 %d", chs[1].RID(), chs[1].Pages(), n0)
				}
			}},
		{"update with a chain beyond NumPages", threeRows,
			[]cpOp{cpIns(ovIT2, opRow(10, fpMax(1), -1)), cpUpd(ovIT2, storage.RID{Page: 0, Slot: 0}, opRow(11, fpMax(1), -1))}, 1,
			func(t *testing.T, n0 int, chs []storage.Change) {
				if !slices.Equal(chs[0].Pages(), []storage.PageID{1}) || !slices.Equal(chs[1].Pages(), []storage.PageID{2}) {
					t.Fatalf("test bug: Pages %v, %v", chs[0].Pages(), chs[1].Pages())
				}
			}},
		{"spilled insert after a new heap's first insert", bpNoBuild,
			[]cpOp{cpIns(ovIT2, opRow(10, 20, -1)), cpIns(ovIT2, opRow(11, fpMax(1), -1))}, 1,
			func(t *testing.T, n0 int, chs []storage.Change) {
				if !slices.Equal(chs[1].Pages(), []storage.PageID{1}) {
					t.Fatalf("test bug: Pages %v", chs[1].Pages())
				}
			}},
		{"insert on a new slotted page beyond NumPages", bigPacked, bigInserts, -1,
			func(t *testing.T, n0 int, chs []storage.Change) {
				if !slices.Equal(chs[0].Pages(), []storage.PageID{storage.PageID(n0)}) {
					t.Fatalf("test bug: first Pages %v, n0 %d", chs[0].Pages(), n0)
				}
				j := firstOnNewPage(t, n0, chs)
				if chs[j].Pages()[0] != storage.PageID(n0+1) {
					t.Fatalf("test bug: Pages %v", chs[j].Pages())
				}
				for _, ch := range chs[1:j] {
					if int(ch.RID().Page) >= n0 || len(ch.Pages()) != 0 {
						t.Fatalf("test bug: change at %v, Pages %v", ch.RID(), ch.Pages())
					}
				}
			}},
	}
	for _, c := range cases {
		for _, replay := range []bool{false, true} {
			mode := "pending batch"
			if replay {
				mode = "replay mode"
			}
			t.Run(c.name+"/"+mode, func(t *testing.T) {
				a, b, x := apThree(t, c.build)
				var cc *apHeap
				if replay {
					cc = x
				}
				r := apStart(t, ovIT2, a, b, cc)
				for _, op := range c.ops {
					r.mustPlan(op)
				}
				chs := r.planned()
				c.check(t, r.n0, chs)
				early := c.early
				if early < 0 {
					early = firstOnNewPage(t, r.n0, chs)
				}
				r.commit()
				target := a
				if replay {
					target = x
				}
				before := target.snap(t)
				apApplyFails(t, target, chs[early], "out of order")
				bpUnchanged(t, target.p, target.h, before, "after the failed Apply")
				apApplyFails(t, target, chs[early], "out of order, again")
				bpUnchanged(t, target.p, target.h, before, "after the second failed Apply")
				// The failed Applies don't count: the batch still waits for
				// all n Applies.
				for {
					if !replay && r.applied < len(chs) {
						apRefused(t, a, storage.RID{Page: 0, Slot: 0}, storage.RID{Page: 0, Slot: 1},
							fmt.Sprintf("after %d of %d Applies and a failed one", r.applied, len(chs)))
					}
					if _, ok := r.applyNext(); !ok {
						break
					}
					r.same(b, fmt.Sprintf("after Apply #%d", r.applied))
					if replay {
						r.same(x, fmt.Sprintf("replay heap after Apply #%d", r.applied))
					}
				}
				r.wantPages()
				hs := []*apHeap{b, a}
				if replay {
					hs = append(hs, x)
				}
				apSameCalls(t, hs, apFurtherOps(t, b), "after the batch")
			})
		}
	}
}

// --- acceptance 8: Apply while a batch is open ----------------------------------

func TestApplyWhileBatchOpen(t *testing.T) {
	t.Run("own Change", func(t *testing.T) {
		a, b, _ := apThree(t, apBuild)
		r := apStart(t, ovIT2, a, b, nil)
		ops := apScript(t, a)
		c0 := r.mustPlan(ops[0])
		c1 := r.mustPlan(ops[1])
		apApplyFails(t, a, c1, "batch open")
		apApplyFails(t, a, c0, "batch open")
		bpUnchanged(t, a.p, a.h, r.before, "after Apply on an open batch")
		bpBeginFails(t, a.p, a.h, "batch still open")
		r.planAll(ops[2:])
		r.commit()
		r.applyAll(true)
	})
	t.Run("another heap's Change, nothing planned yet", func(t *testing.T) {
		a, b, x := apThree(t, apBuild)
		bx := bpBegin(t, x.p, x.h)
		cx, err := apPlan(t, x.p, bx, cpIns(ovIT2, opRow(900, fpMax(1), -1)))
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		apCommit(t, x.p, bx, "other heap")
		r := apStart(t, ovIT2, a, b, nil)
		apApplyFails(t, a, cx, "batch open, nothing planned")
		bpUnchanged(t, a.p, a.h, r.before, "after Apply on an open batch")
		r.planAll(apScript(t, a))
		r.commit()
		r.applyAll(true)
	})
	t.Run("second batch open after the first was applied", func(t *testing.T) {
		a, b, _ := apThree(t, apBuild)
		r := apStart(t, ovIT2, a, b, nil)
		last := r.mustPlan(cpIns(ovIT2, opRow(901, 30, -1)))
		r.commit()
		r.applyAll(false)
		r2 := apStart(t, ovIT2, a, b, nil)
		r2.mustPlan(cpUpd(ovIT2, apInPlace, opRow(902, fpMax(1), 1)))
		apApplyFails(t, a, last, "second batch open")
		bpUnchanged(t, a.p, a.h, r2.before, "after Apply on an open batch")
		r2.mustPlan(cpDel(apFwdSpil))
		r2.commit()
		r2.applyAll(true)
	})
}

// --- acceptance 9: Commit twice, Commit after Abort, Abort after Commit ----------

func TestApplyCommitAndAbortEnds(t *testing.T) {
	three := func(r *apRun) {
		r.mustPlan(cpIns(ovIT2, opRow(910, fpMax(1), -1)))
		r.mustPlan(cpUpd(ovIT2, apGrows, opRow(911, fpMax(2), 256)))
		r.mustPlan(cpDel(apFwdSpil))
	}
	t.Run("commit twice", func(t *testing.T) {
		a, b, _ := apThree(t, apBuild)
		r := apStart(t, ovIT2, a, b, nil)
		three(r)
		r.commit()
		apCommitFails(t, a.p, r.batch, "second Commit")
		bpUnchanged(t, a.p, a.h, r.before, "after the second Commit")
		apRefused(t, a, apInPlace, apFwd, "after the second Commit")
		r.applyAll(true)
		apCommitFails(t, a.p, r.batch, "Commit after the batch was applied")
		apSameCalls(t, []*apHeap{b, a}, apFurtherOps(t, b), "after the batch")
	})
	t.Run("commit twice with nothing planned", func(t *testing.T) {
		a, b, _ := apThree(t, apBuild)
		r := apStart(t, ovIT2, a, b, nil)
		r.commit()
		apCommitFails(t, a.p, r.batch, "second Commit")
		apSameCalls(t, []*apHeap{b, a}, apFurtherOps(t, b), "after the empty batch")
	})
	t.Run("abort after commit", func(t *testing.T) {
		a, b, _ := apThree(t, apBuild)
		r := apStart(t, ovIT2, a, b, nil)
		three(r)
		r.commit()
		bpAbort(t, a.p, r.batch)
		bpUnchanged(t, a.p, a.h, r.before, "after Abort")
		apRefused(t, a, apInPlace, apFwd, "after Abort")
		r.applyNext()
		bpAbort(t, a.p, r.batch)
		apRefused(t, a, apInPlace, apFwd, "after one Apply and Abort")
		r.applyAll(true)
		after := a.snap(t)
		bpAbort(t, a.p, r.batch)
		bpUnchanged(t, a.p, a.h, after, "Abort after the batch was applied")
		apSameCalls(t, []*apHeap{b, a}, apFurtherOps(t, b), "after the batch")
	})
	t.Run("commit after abort", func(t *testing.T) {
		a, b, _ := apThree(t, apBuild)
		before := a.snap(t)
		ba := bpBegin(t, a.p, a.h)
		apPlan(t, a.p, ba, cpIns(ovIT2, opRow(920, fpMax(1), -1)))
		bpAbort(t, a.p, ba)
		apCommitFails(t, a.p, ba, "Commit after Abort")
		bpUnchanged(t, a.p, a.h, before, "after Commit of an aborted batch")
		apSameCalls(t, []*apHeap{b, a}, apFurtherOps(t, b), "after the aborted batch")
		bpAbort(t, a.p, bpBegin(t, a.p, a.h))
	})
	t.Run("stale commit while a newer batch is open", func(t *testing.T) {
		a, b, _ := apThree(t, apBuild)
		old := bpBegin(t, a.p, a.h)
		apPlan(t, a.p, old, cpIns(ovIT2, opRow(921, 10, -1)))
		bpAbort(t, a.p, old)
		r := apStart(t, ovIT2, a, b, nil)
		r.mustPlan(cpIns(ovIT2, opRow(922, fpMax(1), -1)))
		apCommitFails(t, a.p, old, "stale Commit")
		bpBeginFails(t, a.p, a.h, "newer batch still open")
		three(r)
		r.commit()
		r.applyAll(true)
	})
}

// --- acceptance 10: direct calls and Begin wait for the n-th Apply ----------------

func TestApplyRefusesCallsUntilLastApply(t *testing.T) {
	// Rows {0,8} and {0,9} are not touched by the batches below.
	upd, del := storage.RID{Page: 0, Slot: 8}, storage.RID{Page: 0, Slot: 9}
	later := func(t *testing.T, a, b *apHeap) {
		t.Helper()
		apSameCalls(t, []*apHeap{b, a}, []cpOp{
			cpUpd(ovIT2, upd, opRow(930, fpMax(2), 5)),
			cpDel(del),
			cpIns(ovIT2, opRow(931, 20, fpMax(1))),
		}, "direct calls after the batch")
		bpAbort(t, a.p, bpBegin(t, a.p, a.h))
	}
	t.Run("n = 4 with two failed plans", func(t *testing.T) {
		a, b, _ := apThree(t, apBuild)
		r := apStart(t, ovIT2, a, b, nil)
		r.mustPlan(cpIns(ovIT2, opRow(932, fpMax(1), -1)))
		r.plan(cpIns(ovIT2, opBadRow()))
		r.mustPlan(cpUpd(ovIT2, apGrows, opRow(933, fpMax(2), 256)))
		r.mustPlan(cpDel(apFwdSpil))
		r.plan(cpUpd(ovIT2, apFwd, ovBadRows()[5].row))
		r.mustPlan(cpUpd(ovIT2, apFwd, opRow(934, 20, -1)))
		r.commit()
		n := len(r.planned())
		if n != 4 {
			t.Fatalf("test bug: %d successful plans", n)
		}
		for k := 0; k < n; k++ {
			apRefused(t, a, upd, del, fmt.Sprintf("after %d of %d Applies", k, n))
			r.applyNext()
		}
		r.applyAll(true)
		later(t, a, b)
	})
	t.Run("n = 1", func(t *testing.T) {
		a, b, _ := apThree(t, apBuild)
		r := apStart(t, ovIT2, a, b, nil)
		r.mustPlan(cpIns(ovIT2, opRow(935, 20, -1)))
		r.commit()
		apRefused(t, a, upd, del, "before the only Apply")
		r.applyAll(true)
		later(t, a, b)
	})
	t.Run("n = 0, nothing planned", func(t *testing.T) {
		a, b, _ := apThree(t, apBuild)
		r := apStart(t, ovIT2, a, b, nil)
		r.commit()
		later(t, a, b)
	})
	t.Run("n = 0, only failed plans", func(t *testing.T) {
		a, b, _ := apThree(t, apBuild)
		r := apStart(t, ovIT2, a, b, nil)
		r.plan(cpIns(ovIT2, opBadRow()))
		r.plan(cpUpd(ovIT2, upd, ovBadRows()[4].row))
		r.plan(cpDel(storage.RID{Page: 0, Slot: 5000}))
		r.plan(cpUpd(ovIT2, storage.RID{Page: 99, Slot: 0}, opRow(936, 1, 1)))
		if len(r.planned()) != 0 {
			t.Fatalf("test bug: a plan succeeded")
		}
		r.commit()
		later(t, a, b)
	})
}

// --- acceptance 12: Apply marks the pages it writes dirty -------------------------

// apDirtyRun applies a committed batch on A, flushing A before each Apply,
// and checks that the change's pages are dirty right after it: RID().Page,
// Data().Page, every id in Pages(), and every page whose bytes the twin's
// direct call changed (the slots it clears and the pages it frees).
func apDirtyRun(t *testing.T, build func(t *testing.T, p *storage.Pool, h *storage.Heap), ops func(x *apHeap) []cpOp) {
	t.Helper()
	a, b, _ := apThree(t, build)
	r := apStart(t, ovIT2, a, b, nil)
	r.planAll(ops(a))
	r.commit()
	dirty := func(id storage.PageID, why string, what string) {
		t.Helper()
		d, err := a.p.IsDirty(a.h.File(), id)
		heapPinned0(t, a.p, "IsDirty")
		if err != nil {
			t.Fatalf("%s: IsDirty(page %d): %v", what, id, err)
		}
		if !d {
			t.Fatalf("%s: page %d (%s) is not dirty after Apply", what, id, why)
		}
	}
	for i, op := range r.ops {
		what := fmt.Sprintf("op #%d (%v on %v)", i, op.kind, op.rid)
		if r.errs[i] != "nil" {
			apDirect(t, b, op)
			continue
		}
		ch := r.chs[i]
		updFlush(t, a.p, a.h)
		bBefore := b.snap(t)
		apApplyOK(t, a, ch, what)
		dirty(ch.RID().Page, "RID().Page", what)
		dirty(ch.Data().Page, "Data().Page", what)
		for _, id := range ch.Pages() {
			dirty(id, "in Pages()", what)
		}
		if _, err := apDirect(t, b, op); err != nil {
			t.Fatalf("%s: twin: %v", what, err)
		}
		bAfter := b.snap(t)
		for id := 0; id < bAfter.n; id++ {
			if id >= bBefore.n || !bytes.Equal(bBefore.pages[id], bAfter.pages[id]) {
				dirty(storage.PageID(id), "changed by the twin's direct call", what)
			}
		}
	}
	r.next = len(r.ops)
	r.same(b, "after the batch")
	r.wantPages()
}

func TestApplyMarksPagesDirty(t *testing.T) {
	t.Run("script", func(t *testing.T) {
		apDirtyRun(t, apBuild, func(x *apHeap) []cpOp { return apScript(t, x) })
	})
	t.Run("forwarded row returning home to another page", func(t *testing.T) {
		apDirtyRun(t, apBuild, func(*apHeap) []cpOp {
			return []cpOp{cpUpd(ovIT2, storage.RID{Page: 0, Slot: 1}, opRow(940, 5, -1)), cpUpd(ovIT2, apFwd, opRow(941, 20, -1))}
		})
	})
	t.Run("delete of a forwarded spilled row", func(t *testing.T) {
		apDirtyRun(t, apBuild, func(*apHeap) []cpOp { return []cpOp{cpDel(apFwdSpil)} })
	})
	for _, seed := range []int64{12, 1212} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			apDirtyRun(t, bpMixed(seed, 300), func(x *apHeap) []cpOp {
				rng := rand.New(rand.NewSource(seed))
				return apRandomOps(t, rng, x, cpScanRIDs(t, x.p, x.h, ovIT2), 60, 5000)
			})
		})
	}
}

// --- acceptance 13: direct calls equal one-change batches --------------------------

// apViaBatch makes op on x as Begin, the plan, Commit and (if the plan
// succeeded) Apply.
func apViaBatch(t *testing.T, x *apHeap, op cpOp) (storage.RID, error) {
	t.Helper()
	b := bpBegin(t, x.p, x.h)
	ch, err := apPlan(t, x.p, b, op)
	apCommit(t, x.p, b, "one-change batch")
	if err != nil {
		return storage.RID{}, err
	}
	apApplyOK(t, x, ch, "one-change batch")
	if op.kind != storage.ChangeInsert {
		return storage.RID{}, nil
	}
	return ch.RID(), nil
}

func apOneChangeRun(t *testing.T, seed int64, ops int) {
	rng := rand.New(rand.NewSource(seed))
	x := apNew(t, bpNoBuild) // direct calls
	y := apNew(t, bpNoBuild) // one-change batches
	var live, dead []storage.RID
	failed := 0
	for i := 0; i < ops; i++ {
		var op cpOp
		k := rng.Intn(100)
		switch {
		case k < 40 || len(live) == 0:
			row := ovRandRow(rng, i)
			switch y := rng.Intn(20); {
			case y == 0:
				row = opBadRow()
			case y == 1:
				row = ovBadRows()[rng.Intn(len(ovBadRows()))].row
			case y < 5:
				row = opRow(i, rng.Intn(60), -1)
			}
			op = cpIns(ovIT2, row)
		case k < 85:
			rid := live[rng.Intn(len(live))]
			switch rng.Intn(20) {
			case 0:
				if len(dead) > 0 {
					rid = dead[rng.Intn(len(dead))]
				}
			case 1:
				if loc := updLocate(t, x.p, x.h, rid); loc != rid {
					rid = loc // a forwarded row's data slot
				}
			case 2:
				rid = storage.RID{Page: storage.PageID(x.pages(t)), Slot: 0}
			case 3:
				rid = storage.RID{Page: 0, Slot: 5000}
			}
			if k < 70 {
				row := ovRandRow(rng, i)
				if rng.Intn(15) == 0 {
					row = ovBadRows()[rng.Intn(len(ovBadRows()))].row
				}
				op = cpUpd(ovIT2, rid, row)
			} else {
				op = cpDel(rid)
			}
		default:
			op = cpDel(live[rng.Intn(len(live))])
		}
		ridX, errX := apDirect(t, x, op)
		ridY, errY := apViaBatch(t, y, op)
		if opErrKind(errX) != opErrKind(errY) || ridX != ridY {
			t.Fatalf("call #%d (%v on %v): direct %v, %s (%v); one-change batch %v, %s (%v)",
				i, op.kind, op.rid, ridX, opErrKind(errX), errX, ridY, opErrKind(errY), errY)
		}
		if nx, ny := x.pages(t), y.pages(t); nx != ny {
			t.Fatalf("call #%d: NumPages direct %d, one-change batch %d", i, nx, ny)
		}
		if errX != nil {
			failed++
		} else {
			switch op.kind {
			case storage.ChangeInsert:
				live = append(live, ridX)
			case storage.ChangeDelete:
				j := slices.Index(live, op.rid)
				live = slices.Delete(live, j, j+1)
				dead = append(dead, op.rid)
			}
		}
		if i%40 == 39 {
			bpSameReads(t, x.p, x.h, y.p, y.h, ovIT2, append(slices.Clone(live), dead...), fmt.Sprintf("after call #%d", i))
		}
	}
	bpSameReads(t, x.p, x.h, y.p, y.h, ovIT2, append(slices.Clone(live), dead...), "at the end")
	if failed < 30 || len(dead) < 50 {
		t.Fatalf("test bug: %d failed calls, %d deletes", failed, len(dead))
	}
}

func TestApplyDirectCallsEqualOneChangeBatches(t *testing.T) {
	for _, seed := range []int64{13, 1313} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel() // each run has its own pools
			apOneChangeRun(t, seed, 600)
		})
	}
	t.Run("edge rows", func(t *testing.T) {
		x, y := apNew(t, apBuild), apNew(t, apBuild)
		cols, big := heapIntBoolRow(t, storage.MaxRowSize)
		bc, brow := heapIntBoolRow(t, storage.MaxRowSize+1)
		ops := []cpOp{
			cpIns(cols, big),
			cpIns(bc, brow),
			cpUpd(bc, apInPlace, brow),
			cpUpd(ovIT2, apFwd, opRow(950, fpMax(3), fpMax(2))),
			cpDel(updLocate(t, x.p, x.h, apFwdSpil)), // a data slot
			cpDel(apFwdSpil),
			cpDel(apFwdSpil),
			cpUpd(ovIT2, apFwdSpil, opRow(951, 1, 1)),
			cpIns(ovIT2, opRow(952, 256, 256)),
		}
		for i, op := range ops {
			rx, ex := apDirect(t, x, op)
			ry, ey := apViaBatch(t, y, op)
			if opErrKind(ex) != opErrKind(ey) || rx != ry {
				t.Fatalf("call #%d: direct %v %s, one-change batch %v %s", i, rx, opErrKind(ex), ry, opErrKind(ey))
			}
			if x.pages(t) != y.pages(t) {
				t.Fatalf("call #%d: NumPages %d vs %d", i, x.pages(t), y.pages(t))
			}
		}
	})
}

// --- acceptance 14: nothing pinned after Commit or Apply ---------------------------

func TestApplyCommitPinnedZero(t *testing.T) {
	a, _, c := apThree(t, threeRowsBuild)
	b := bpBegin(t, a.p, a.h)
	c1, _ := apPlan(t, a.p, b, cpIns(ovIT2, opRow(10, 20, -1)))
	c2, _ := apPlan(t, a.p, b, cpIns(ovIT2, opRow(11, fpMax(1), -1)))
	if err := a.h.Apply(c1); err == nil {
		t.Fatalf("Apply while the batch is open succeeded")
	}
	heapPinned0(t, a.p, "Apply while open")
	if err := b.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	heapPinned0(t, a.p, "Commit")
	if err := b.Commit(); err == nil {
		t.Fatalf("second Commit succeeded")
	}
	heapPinned0(t, a.p, "second Commit")
	if err := a.h.Apply(c2); err == nil {
		t.Fatalf("out-of-order Apply succeeded")
	}
	heapPinned0(t, a.p, "out-of-order Apply")
	if err := c.h.Apply(c2); err == nil {
		t.Fatalf("out-of-order replay Apply succeeded")
	}
	heapPinned0(t, c.p, "out-of-order replay Apply")
	for _, ch := range []storage.Change{c1, c2} {
		for _, x := range []*apHeap{a, c} {
			if err := x.h.Apply(ch); err != nil {
				t.Fatalf("Apply: %v", err)
			}
			heapPinned0(t, x.p, "Apply")
		}
	}
	if err := c.h.Apply(c2); err != nil {
		t.Fatalf("Apply again: %v", err)
	}
	heapPinned0(t, c.p, "Apply again")
}

func threeRowsBuild(t *testing.T, p *storage.Pool, h *storage.Heap) {
	t.Helper()
	for i := 0; i < 3; i++ {
		heapInsert(t, p, h, ovIT2, opRow(i, 20, -1))
	}
}

// --- acceptance 15 and 16: seeded random batches, then no page leaked ----------------

func apRandomRun(t *testing.T, seed int64, ops int) {
	rng := rand.New(rand.NewSource(seed))
	a, b, c := apThree(t, bpNoBuild)
	var live []storage.RID
	batches, aborted, reopened, failed, done := 0, 0, 0, 0, 0
	for done < ops {
		n := 1 + rng.Intn(50)
		list := apRandomOps(t, rng, a, live, n, done)
		done += n
		batches++
		if batches%4 == 0 {
			c.reopen(t)
			reopened++
		}
		r := apStart(t, ovIT2, a, b, c)
		r.planAll(list)
		for _, e := range r.errs {
			if e != "nil" {
				failed++
			}
		}
		if rng.Intn(10) == 0 {
			bpAbort(t, a.p, r.batch)
			bpUnchanged(t, a.p, a.h, r.before, "after Abort")
			aborted++
			continue
		}
		r.commit()
		r.applyAll(false)
		live = r.live(live)
		if got := len(cpScanRIDs(t, b.p, b.h, ovIT2)); got != len(live) {
			t.Fatalf("test bug: twin has %d rows, tracked %d", got, len(live))
		}
	}
	if batches < 60 || aborted < 3 || failed < 50 || len(live) < 50 {
		t.Fatalf("test bug: %d batches, %d aborted, %d failed plans, %d rows", batches, aborted, failed, len(live))
	}
	// Acceptance 16: delete every row through a batch, then fill the free
	// pages exactly.
	r := apStart(t, ovIT2, a, b, c)
	for _, rid := range cpScanRIDs(t, a.p, a.h, ovIT2) {
		r.mustPlan(cpDel(rid))
	}
	r.commit()
	r.applyAll(false)
	for name, x := range map[string]*apHeap{"A": a, "B": b, "C": c} {
		apNoLeak(t, x, name)
	}
}

// apNoLeak checks that x, holding no rows, has every non-slotted page free:
// rows needing exactly F overflow pages in total leave NumPages unchanged,
// and one more overflow page grows it by exactly 1.
func apNoLeak(t *testing.T, x *apHeap, name string) {
	t.Helper()
	n := x.pages(t)
	f := len(fpNotSlotted(t, x.p, x.h, name))
	if n-f == 0 || f == 0 {
		t.Fatalf("test bug: %s has %d pages, %d not slotted", name, n, f)
	}
	for left, i := f, 0; left > 0; i++ {
		k := min(left, 200)
		heapInsert(t, x.p, x.h, ovIT2, []value.Value{value.Int(int64(i)), value.Text(ovBytes(i, fpMax(k))), value.Null()})
		left -= k
		if got := x.pages(t); got != n {
			t.Fatalf("%s: NumPages %d after taking %d of its %d free pages, want %d (a page was leaked or shared)", name, got, f-left, f, n)
		}
	}
	heapInsert(t, x.p, x.h, ovIT2, opRow(99999, fpMin(1), -1))
	if got := x.pages(t); got != n+1 {
		t.Fatalf("%s: NumPages %d after one more overflow page, want %d", name, got, n+1)
	}
}

func TestApplyRandomAgainstTwinAndReplay(t *testing.T) {
	for _, seed := range []int64{18, 2028} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel() // each run has its own pools
			apRandomRun(t, seed, 3000)
		})
	}
}
