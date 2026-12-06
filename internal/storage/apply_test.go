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
// committed Change at exactly its planned slots and pages, using only what the
// Change carries (D-09, D-28, D-16, D-17, D-22, D-40, D-46).
//
// Most tests run three heaps built by the same calls, each on its own pool:
//   - A plans a batch, commits it and applies its Changes in plan order;
//   - B makes the same calls directly, one after each of A's Applies;
//   - C never begins a batch and is given A's Change values through Apply
//     alone (replay mode), sometimes after being reopened with OpenHeap.
//
// After each Apply, A must agree with B, and C with A, on every Get, Locate,
// Scan and NumPages (bpSameReads). Which free page an overflow page takes is
// out of scope, so pages are only counted. Helpers come from batch_test.go,
// batch_change_test.go, heap_test.go, heap_update_test.go,
// heap_delete_test.go, heap_free_test.go, heap_open_test.go and
// overflow_test.go.

// --- helpers ----------------------------------------------------------------

// apCommit commits b, which must succeed and leave nothing pinned.
func apCommit(t *testing.T, p *storage.Pool, b *storage.Batch, what string) {
	t.Helper()
	err := b.Commit()
	heapPinned0(t, p, what+": Commit")
	if err != nil {
		t.Fatalf("%s: Commit: %v", what, err)
	}
}

// apCommitFails checks that Commit returns a *dberr.ExecError and leaves
// nothing pinned.
func apCommitFails(t *testing.T, p *storage.Pool, b *storage.Batch, what string) {
	t.Helper()
	err := b.Commit()
	heapPinned0(t, p, what+": failed Commit")
	heapWantErr[*dberr.ExecError](t, what+": Commit", err)
}

// apApply applies ch to h, which must succeed and leave nothing pinned.
func apApply(t *testing.T, p *storage.Pool, h *storage.Heap, ch storage.Change, what string) {
	t.Helper()
	err := h.Apply(ch)
	heapPinned0(t, p, what+": Apply")
	if err != nil {
		t.Fatalf("%s: Apply(kind %v, RID %v, Data %v, Pages %v): %v", what, ch.Kind(), ch.RID(), ch.Data(), ch.Pages(), err)
	}
}

// apApplyFails checks that Apply(ch) returns a *dberr.ExecError, leaves
// nothing pinned, and changes no page's bytes nor NumPages.
func apApplyFails(t *testing.T, p *storage.Pool, h *storage.Heap, ch storage.Change, what string) {
	t.Helper()
	before := bpSnapshot(t, p, h)
	err := h.Apply(ch)
	heapPinned0(t, p, what+": failed Apply")
	heapWantErr[*dberr.ExecError](t, what+": Apply", err)
	bpUnchanged(t, p, h, before, what+": after the failed Apply")
}

// apPlan plans op in b.
func apPlan(b *storage.Batch, op cpOp) (storage.Change, error) {
	switch op.kind {
	case storage.ChangeInsert:
		return b.PlanInsert(op.cols, op.row)
	case storage.ChangeUpdate:
		return b.PlanUpdate(op.cols, op.rid, op.row)
	default:
		return b.PlanDelete(op.rid)
	}
}

// apDo makes op on h directly; it returns the RID Insert returned, or op's
// target.
func apDo(h *storage.Heap, op cpOp) (storage.RID, error) {
	switch op.kind {
	case storage.ChangeInsert:
		return h.Insert(op.cols, op.row)
	case storage.ChangeUpdate:
		return op.rid, h.Update(op.cols, op.rid, op.row)
	default:
		return op.rid, h.Delete(op.rid)
	}
}

func apShowOp(op cpOp) string {
	switch op.kind {
	case storage.ChangeInsert:
		return fmt.Sprintf("Insert(%s)", bpShow(op.row))
	case storage.ChangeUpdate:
		return fmt.Sprintf("Update(%v, %s)", op.rid, bpShow(op.row))
	default:
		return fmt.Sprintf("Delete(%v)", op.rid)
	}
}

// apPlanAll begins a batch on h, plans every op (which must succeed), commits,
// and returns the Changes.
func apPlanAll(t *testing.T, p *storage.Pool, h *storage.Heap, ops ...cpOp) []storage.Change {
	t.Helper()
	b := bpBegin(t, p, h)
	var out []storage.Change
	for _, op := range ops {
		ch, err := apPlan(b, op)
		heapPinned0(t, p, "plan")
		if err != nil {
			t.Fatalf("test bug: plan %s: %v", apShowOp(op), err)
		}
		out = append(out, ch)
	}
	apCommit(t, p, b, "apPlanAll")
	return out
}

// apWantApplied checks a just-applied change on h: for an insert or update,
// Get(RID()) returns the planned row and Locate(RID()) equals Data(); after a
// delete, Get(RID()) returns a *dberr.ExecError.
func apWantApplied(t *testing.T, p *storage.Pool, h *storage.Heap, op cpOp, ch storage.Change, what string) {
	t.Helper()
	if op.kind == storage.ChangeDelete {
		_, err := h.Get(op.cols, ch.RID())
		heapPinned0(t, p, what+": Get")
		heapWantErr[*dberr.ExecError](t, what+": Get of the deleted row", err)
		return
	}
	heapWantRow(t, what+": Get(RID())", heapGet(t, p, h, op.cols, ch.RID()), op.row)
	if loc := updLocate(t, p, h, ch.RID()); loc != ch.Data() {
		t.Fatalf("%s: Locate(%v) = %v, want Data() = %v", what, ch.RID(), loc, ch.Data())
	}
}

// apSlotted is how many pages of h LoadSlottedPage accepts.
func apSlotted(t *testing.T, p *storage.Pool, h *storage.Heap) int {
	t.Helper()
	return heapPages(t, p, h) - len(fpNotSlotted(t, p, h, "count slotted"))
}

// apBlocked checks that, while h has a batch, Begin, Insert(cols, row),
// Update(cols, live, row) and Delete(live) each return a *dberr.ExecError and
// change nothing. live is a row of h.
func apBlocked(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, live storage.RID, row []value.Value, what string) {
	t.Helper()
	before := bpSnapshot(t, p, h)
	_, err := h.Begin()
	heapPinned0(t, p, what+": Begin")
	heapWantErr[*dberr.ExecError](t, what+": Begin", err)
	bpUnchanged(t, p, h, before, what+": after the refused Begin")
	_, err = h.Insert(cols, row)
	heapPinned0(t, p, what+": Insert")
	heapWantErr[*dberr.ExecError](t, what+": Insert", err)
	bpUnchanged(t, p, h, before, what+": after the refused Insert")
	err = h.Update(cols, live, row)
	heapPinned0(t, p, what+": Update")
	heapWantErr[*dberr.ExecError](t, what+": Update", err)
	bpUnchanged(t, p, h, before, what+": after the refused Update")
	err = h.Delete(live)
	heapPinned0(t, p, what+": Delete")
	heapWantErr[*dberr.ExecError](t, what+": Delete", err)
	bpUnchanged(t, p, h, before, what+": after the refused Delete")
}

// apWorks checks that Begin (then Abort), Insert(cols, row), Update of the
// new row and Delete of it all succeed on h.
func apWorks(t *testing.T, p *storage.Pool, h *storage.Heap, cols []value.Kind, row, row2 []value.Value, what string) {
	t.Helper()
	b, err := h.Begin()
	heapPinned0(t, p, what+": Begin")
	if err != nil {
		t.Fatalf("%s: Begin: %v", what, err)
	}
	bpAbort(t, p, b)
	rid, err := h.Insert(cols, row)
	heapPinned0(t, p, what+": Insert")
	if err != nil {
		t.Fatalf("%s: Insert: %v", what, err)
	}
	if err := h.Update(cols, rid, row2); err != nil {
		t.Fatalf("%s: Update: %v", what, err)
	}
	heapPinned0(t, p, what+": Update")
	if err := h.Delete(rid); err != nil {
		t.Fatalf("%s: Delete: %v", what, err)
	}
	heapPinned0(t, p, what+": Delete")
}

// apRun keeps the three heaps: A applies, B makes the calls directly, C
// replays A's Changes.
type apRun struct {
	t          *testing.T
	pa, pb, pc *storage.Pool
	a, b, c    *storage.Heap
	cols       []value.Kind
	rids       []storage.RID
	ridSet     map[storage.RID]bool
	reopened   int
}

// apResult is one planned call: its Change if the plan succeeded, else the
// plan's error.
type apResult struct {
	op  cpOp
	ch  storage.Change
	err error
}

func apNewRun(t *testing.T, build func(t *testing.T, p *storage.Pool, h *storage.Heap), cols []value.Kind, reopen bool) *apRun {
	t.Helper()
	pa, a, pb, b := bpTwinsOf(t, build)
	pc, c := heapNew(t)
	build(t, pc, c)
	r := &apRun{t: t, pa: pa, pb: pb, pc: pc, a: a, b: b, c: c, cols: cols, ridSet: map[storage.RID]bool{}}
	if reopen {
		r.reopenC()
	}
	r.addRIDs(cpScanRIDs(t, pb, b, cols)...)
	return r
}

func (r *apRun) addRIDs(rids ...storage.RID) {
	for _, rid := range rids {
		if !r.ridSet[rid] {
			r.ridSet[rid] = true
			r.rids = append(r.rids, rid)
		}
	}
}

// reopenC reopens C with OpenHeap on its pool.
func (r *apRun) reopenC() {
	r.c = opOpen(r.t, r.pc, r.c.File())
	r.reopened++
}

// same checks that A agrees with B and with C.
func (r *apRun) same(when string) {
	r.t.Helper()
	bpSameReads(r.t, r.pa, r.a, r.pb, r.b, r.cols, r.rids, when+" (A vs B)")
	bpSameReads(r.t, r.pa, r.a, r.pc, r.c, r.cols, r.rids, when+" (A vs replay twin C)")
}

// batch plans ops on A, commits, checks A and its reads are unchanged, then
// for each op in order: B makes the call directly; if the plan succeeded, A
// applies the Change, then C applies it in replay mode. With full, A is
// compared with B and C with A after every Apply; otherwise only NumPages and
// the applied row are checked per Apply. Finally A's NumPages must be its
// value before Begin plus the number of ids >= that value in the Changes'
// Pages().
func (r *apRun) batch(ops []cpOp, full bool) []apResult {
	t := r.t
	t.Helper()
	n0 := heapPages(t, r.pa, r.a)
	before := bpSnapshot(t, r.pa, r.a)
	bt := bpBegin(t, r.pa, r.a)
	res := make([]apResult, len(ops))
	for i, op := range ops {
		res[i].op = op
		res[i].ch, res[i].err = apPlan(bt, op)
		heapPinned0(t, r.pa, "plan "+apShowOp(op))
	}
	apCommit(t, r.pa, bt, "batch")
	bpUnchanged(t, r.pa, r.a, before, "after Commit, before any Apply")
	if full {
		bpSameReads(t, r.pa, r.a, r.pc, r.c, r.cols, r.rids, "after Commit, before any Apply (A vs untouched C)")
	}
	grow := 0
	for i, x := range res {
		what := fmt.Sprintf("op #%d %s", i, apShowOp(x.op))
		ridB, eb := apDo(r.b, x.op)
		heapPinned0(t, r.pb, what+": direct call on B")
		if x.err != nil {
			if opErrKind(eb) != opErrKind(x.err) {
				t.Fatalf("%s: plan error %s (%v), direct call error %s (%v)", what, opErrKind(x.err), x.err, opErrKind(eb), eb)
			}
			continue
		}
		if eb != nil {
			t.Fatalf("%s: plan succeeded, direct call failed: %v", what, eb)
		}
		ch := x.ch
		apApply(t, r.pa, r.a, ch, what+" on A")
		if x.op.kind == storage.ChangeInsert && ridB != ch.RID() {
			t.Fatalf("%s: RID() = %v, direct Insert returned %v", what, ch.RID(), ridB)
		}
		r.addRIDs(ch.RID(), ch.Data())
		apWantApplied(t, r.pa, r.a, x.op, ch, what+" on A")
		apApply(t, r.pc, r.c, ch, what+" replayed on C")
		if full {
			bpSameReads(t, r.pa, r.a, r.pb, r.b, r.cols, r.rids, what+": A after Apply vs B after the call")
			bpSameReads(t, r.pa, r.a, r.pc, r.c, r.cols, r.rids, what+": A vs C after both applied it")
		} else {
			na, nb, nc := heapPages(t, r.pa, r.a), heapPages(t, r.pb, r.b), heapPages(t, r.pc, r.c)
			if na != nb || na != nc {
				t.Fatalf("%s: NumPages A %d, B %d, C %d", what, na, nb, nc)
			}
			apWantApplied(t, r.pc, r.c, x.op, ch, what+" on C")
		}
		for _, id := range ch.Pages() {
			if int(id) >= n0 {
				grow++
			}
		}
	}
	if n := heapPages(t, r.pa, r.a); n != n0+grow {
		t.Fatalf("after the batch: NumPages = %d, want %d before Begin + %d new ids in Pages()", n, n0, grow)
	}
	return res
}

// direct makes op on A, B and C directly; all must return the same RID (for
// an insert), the same error kind and the same NumPages.
func (r *apRun) direct(op cpOp) {
	t := r.t
	t.Helper()
	what := "direct " + apShowOp(op)
	ra, ea := apDo(r.a, op)
	rb, eb := apDo(r.b, op)
	rc, ec := apDo(r.c, op)
	heapPinned0(t, r.pa, what)
	heapPinned0(t, r.pb, what)
	heapPinned0(t, r.pc, what)
	if ka, kb, kc := opErrKind(ea), opErrKind(eb), opErrKind(ec); ka != kb || ka != kc {
		t.Fatalf("%s: errors A %s (%v), B %s (%v), C %s (%v)", what, ka, ea, kb, eb, kc, ec)
	}
	if ea == nil && (ra != rb || ra != rc) {
		t.Fatalf("%s: RIDs A %v, B %v, C %v", what, ra, rb, rc)
	}
	na, nb, nc := heapPages(t, r.pa, r.a), heapPages(t, r.pb, r.b), heapPages(t, r.pc, r.c)
	if na != nb || na != nc {
		t.Fatalf("%s: NumPages A %d, B %d, C %d", what, na, nb, nc)
	}
	if ea == nil {
		r.addRIDs(ra)
	}
}

// apHeapBad fails heapIT's type check.
func apHeapBad() []value.Value {
	return []value.Value{value.Text("x"), value.Text("y")}
}

// apSpill is a heapIT row whose TEXT needs exactly k overflow pages.
func apSpill(id, k int) []value.Value {
	return ovRow(id, ovBytes(4000+id, fpMax(k)))
}

// apSpill3 is an ovIT2 row whose first TEXT needs exactly k overflow pages.
func apSpill3(id, k int) []value.Value {
	return []value.Value{value.Int(int64(id)), value.Text(ovBytes(7000+id, fpMax(k))), value.Null()}
}

// apFull fills page 0 with 115-byte rows, so the next row needs page 1.
func apFull(t *testing.T, p *storage.Pool, h *storage.Heap) {
	t.Helper()
	heapFill(t, p, h, heapRowsToFill(t, 1, 100), 100)
	fpWantPages(t, p, h, 1, "apFull")
}

// apFwdSpilled is cpFwdBuild with the forwarded row cpFwd updated to a
// spilled row, still forwarded.
func apFwdSpilled(t *testing.T, p *storage.Pool, h *storage.Heap) {
	t.Helper()
	cpFwdBuild(t, p, h)
	updUpdate(t, p, h, heapIT, cpFwd, apSpill(10, 1))
	if loc := updLocate(t, p, h, cpFwd); loc == cpFwd {
		t.Fatalf("test bug: spilled row %v is not forwarded", cpFwd)
	}
}

// apGen makes n random ovIT2 calls against the rows of live (as they are on
// b before the batch), naming each row at most once: inserts (some failing),
// updates (some keeping a value, some failing), deletes, and calls on a slot
// no page has. With extra (single-call batches only), failing calls also name
// rows in dead (deleted earlier), forwarded rows' data slots, and rows over
// MaxRowSize.
func apGen(t *testing.T, rng *rand.Rand, pb *storage.Pool, b *storage.Heap, live, dead []storage.RID, extra bool, n, id int) []cpOp {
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
		x := rng.Intn(100)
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
			ops = append(ops, cpIns(ovIT2, row))
		case x < 72:
			rid := pick()
			var row []value.Value
			switch y := rng.Intn(20); {
			case y == 0:
				row = ovBadRows()[rng.Intn(len(ovBadRows()))].row
			case y < 6:
				row = ovRandRow(rng, id+i)
				if old, err := b.Get(ovIT2, rid); err == nil {
					c := 1 + rng.Intn(2)
					row[c] = old[c]
				}
				heapPinned0(t, pb, "Get")
			case y < 9:
				row = opRow(id+i, rng.Intn(300), rng.Intn(40)-1)
			default:
				row = ovRandRow(rng, id+i)
			}
			ops = append(ops, cpUpd(ovIT2, rid, row))
		case x < 92:
			ops = append(ops, cpDel(pick()))
		default:
			// A failing call on a RID that names no row.
			rid := storage.RID{Page: storage.PageID(rng.Intn(heapPages(t, pb, b) + 2)), Slot: 4000}
			if extra {
				switch rng.Intn(4) {
				case 0:
					if len(dead) > 0 {
						rid = dead[rng.Intn(len(dead))]
					}
				case 1:
					for _, l := range live {
						if loc, err := b.Locate(l); err == nil && loc != l {
							rid = loc
							break
						}
					}
					heapPinned0(t, pb, "Locate")
				case 2:
					bc, brow := heapIntBoolRow(t, storage.MaxRowSize+1)
					if rng.Intn(2) == 0 || len(live) == 0 {
						ops = append(ops, cpIns(bc, brow))
					} else {
						ops = append(ops, cpUpd(bc, live[rng.Intn(len(live))], brow))
					}
					continue
				}
			}
			if rng.Intn(2) == 0 {
				ops = append(ops, cpDel(rid))
			} else {
				ops = append(ops, cpUpd(ovIT2, rid, ovRandRow(rng, id+i)))
			}
		}
	}
	return ops
}

// --- acceptance 1-5: fixed batches against B and a replay twin -------------------

type apScenario struct {
	name  string
	build func(t *testing.T, p *storage.Pool, h *storage.Heap)
	cols  []value.Kind
	ops   func(t *testing.T, b *apRun) []cpOp
}

func apScenarios() []apScenario {
	return []apScenario{
		{"inserts from empty", bpNoBuild, heapIT, func(t *testing.T, r *apRun) []cpOp {
			var ops []cpOp
			for i := 0; i < 70; i++ {
				switch i % 7 {
				case 0:
					ops = append(ops, cpIns(heapIT, apSpill(i, 1+i%3)))
				case 1:
					ops = append(ops, cpIns(heapIT, updRow(t, i, 271)))
				case 2:
					ops = append(ops, cpIns(heapIT, apHeapBad()))
				default:
					ops = append(ops, cpIns(heapIT, heapTextRow(i, 100)))
				}
			}
			return ops
		}},
		{"forwarded row transitions", cpFwdFull, heapIT, func(t *testing.T, r *apRun) []cpOp {
			return []cpOp{
				cpUpd(heapIT, storage.RID{Page: 0, Slot: 3}, heapTextRow(500, 100)), // in place
				cpUpd(heapIT, storage.RID{Page: 0, Slot: 4}, apSpill(501, 2)),       // forwards with a chain
				cpUpd(heapIT, cpFwd, updRow(t, 80, 65)),                             // returns home
				cpDel(storage.RID{Page: 0, Slot: 6}),
				cpIns(heapIT, heapTextRow(502, 20)), // reuses a freed slot
				cpIns(heapIT, apHeapBad()),
				cpUpd(heapIT, storage.RID{Page: 0, Slot: 4000}, heapTextRow(503, 10)),
				cpDel(storage.RID{Page: 1, Slot: 2}),
				cpUpd(heapIT, storage.RID{Page: 0, Slot: 7}, updRow(t, 7, 271)),
				cpIns(heapIT, apSpill(504, 1)),
				cpIns(heapIT, updRow(t, 505, 271)),
			}
		}},
		{"spilled rows free and take pages", cpSpillBuild(3), heapIT, func(t *testing.T, r *apRun) []cpOp {
			return []cpOp{
				cpDel(cpSpilled),
				cpIns(heapIT, apSpill(600, 2)),
				cpUpd(heapIT, storage.RID{Page: 0, Slot: 1}, apSpill(601, 2)),
				cpUpd(heapIT, storage.RID{Page: 0, Slot: 2}, heapTextRow(602, 30)),
				cpIns(heapIT, apSpill(603, 1)),
			}
		}},
		{"forwarded spilled row deleted", apFwdSpilled, heapIT, func(t *testing.T, r *apRun) []cpOp {
			return []cpOp{
				cpDel(cpFwd),
				cpIns(heapIT, apSpill(700, 1)),
				cpUpd(heapIT, storage.RID{Page: 0, Slot: 2}, apSpill(701, 1)),
				cpIns(heapIT, heapTextRow(702, 100)),
			}
		}},
		{"random mixed", bpMixed(18, 400), ovIT2, func(t *testing.T, r *apRun) []cpOp {
			rng := rand.New(rand.NewSource(18))
			return apGen(t, rng, r.pb, r.b, cpScanRIDs(t, r.pb, r.b, ovIT2), nil, false, 80, 9000)
		}},
	}
}

func TestApplyBatchAgainstTwinAndReplay(t *testing.T) {
	for _, sc := range apScenarios() {
		for _, reopen := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, C reopened %v", sc.name, reopen), func(t *testing.T) {
				r := apNewRun(t, sc.build, sc.cols, reopen)
				res := r.batch(sc.ops(t, r), true)
				ok := 0
				for _, x := range res {
					if x.err == nil {
						ok++
					}
				}
				if ok == 0 {
					t.Fatalf("test bug: no plan succeeded")
				}
				r.same("after the batch")
			})
		}
	}
}

// Acceptance 1: after Commit nothing is visible, even across several Changes
// and with Insert-reused slots.
func TestCommitChangesNothing(t *testing.T) {
	pa, a, pb, b := bpTwinsOf(t, cpFwdFull)
	before := bpSnapshot(t, pa, a)
	rids := cpScanRIDs(t, pb, b, heapIT)
	chs := apPlanAll(t, pa, a,
		cpDel(storage.RID{Page: 0, Slot: 2}),
		cpIns(heapIT, heapTextRow(900, 100)),
		cpUpd(heapIT, cpFwd, updRow(t, 80, 65)),
		cpIns(heapIT, apSpill(901, 2)),
	)
	bpUnchanged(t, pa, a, before, "after Commit")
	for _, ch := range chs {
		rids = append(rids, ch.RID(), ch.Data())
	}
	bpSameReads(t, pa, a, pb, b, heapIT, rids, "after Commit (vs the untouched twin)")
	apApply(t, pa, a, chs[0], "first Apply")
}

// --- acceptance 5: the free-page list is kept in step ----------------------------

func TestApplyKeepsFreeListInStep(t *testing.T) {
	for _, i := range []int{1, 2, 3} {
		sc := apScenarios()[i]
		for _, reopen := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, C reopened %v", sc.name, reopen), func(t *testing.T) {
				r := apNewRun(t, sc.build, sc.cols, reopen)
				r.batch(sc.ops(t, r), false)
				r.same("after the batch")
				live := cpScanRIDs(t, r.pb, r.b, heapIT)
				r.direct(cpIns(heapIT, apSpill(800, 1)))
				r.direct(cpIns(heapIT, apSpill(801, 3)))
				r.direct(cpUpd(heapIT, live[0], apSpill(802, 2)))
				r.direct(cpDel(live[1]))
				r.direct(cpDel(storage.RID{Page: 0, Slot: 4000}))
				for i := 0; i < 45; i++ { // past at least one new slotted page
					r.direct(cpIns(heapIT, heapTextRow(810+i, 100)))
				}
				r.direct(cpIns(heapIT, apSpill(860, 2)))
				r.direct(cpUpd(heapIT, live[0], heapTextRow(861, 10)))
				r.direct(cpIns(heapIT, apSpill(862, 3)))
				r.same("after the further direct calls")
			})
		}
	}
}

// --- acceptance 6: applying the same Change twice in replay mode ------------------

func TestReplayApplyTwiceIsIdempotent(t *testing.T) {
	cases := []struct {
		name  string
		build func(t *testing.T, p *storage.Pool, h *storage.Heap)
		op    func(t *testing.T) cpOp
		check func(t *testing.T, ch storage.Change)
	}{
		{"insert", cpFwdBuild, func(t *testing.T) cpOp { return cpIns(heapIT, heapTextRow(900, 40)) }, nil},
		{"insert of a spilled row on a new slotted page", apFull,
			func(t *testing.T) cpOp { return cpIns(heapIT, apSpill(901, 2)) },
			func(t *testing.T, ch storage.Change) {
				if ch.RID().Page != 1 || len(ch.Pages()) != 3 {
					t.Fatalf("test bug: insert at %v with Pages %v", ch.RID(), ch.Pages())
				}
			}},
		{"in-place update", cpFwdBuild,
			func(t *testing.T) cpOp {
				return cpUpd(heapIT, storage.RID{Page: 0, Slot: 3}, heapTextRow(902, 100))
			},
			func(t *testing.T, ch storage.Change) {
				if ch.Data() != ch.RID() || len(ch.Pages()) != 0 {
					t.Fatalf("test bug: update not in place: Data %v, Pages %v", ch.Data(), ch.Pages())
				}
			}},
		{"forwarding update with a new chain", cpFwdBuild,
			func(t *testing.T) cpOp { return cpUpd(heapIT, storage.RID{Page: 0, Slot: 3}, apSpill(903, 2)) },
			func(t *testing.T, ch storage.Change) {
				if ch.Data() == ch.RID() || len(ch.Pages()) < 2 {
					t.Fatalf("test bug: update does not forward with a chain: Data %v, Pages %v", ch.Data(), ch.Pages())
				}
			}},
		{"update returning home", cpFwdBuild,
			func(t *testing.T) cpOp { return cpUpd(heapIT, cpFwd, updRow(t, 80, 65)) },
			func(t *testing.T, ch storage.Change) {
				if ch.Data() != cpFwd {
					t.Fatalf("test bug: update does not return home: Data %v", ch.Data())
				}
			}},
		{"delete of a forwarded spilled row", apFwdSpilled,
			func(t *testing.T) cpOp { return cpDel(cpFwd) }, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pa, a := heapNew(t)
			c.build(t, pa, a)
			op := c.op(t)
			ch := apPlanAll(t, pa, a, op)[0]
			if c.check != nil {
				c.check(t, ch)
			}
			apApply(t, pa, a, ch, "A")
			// C1 applies it twice, C2 once; neither began a batch.
			p1, c1, p2, c2 := bpTwinsOf(t, c.build)
			apApply(t, p1, c1, ch, "first replay Apply on C1")
			apApply(t, p2, c2, ch, "replay Apply on C2")
			rids := append(cpScanRIDs(t, pa, a, heapIT), ch.RID(), ch.Data())
			bpSameReads(t, p1, c1, pa, a, heapIT, rids, "C1 after one Apply vs A")
			if err := c1.Apply(ch); err != nil {
				t.Fatalf("second replay Apply on C1: %v, want nil", err)
			}
			heapPinned0(t, p1, "second replay Apply")
			apWantApplied(t, p1, c1, op, ch, "C1 after the second Apply")
			bpSameReads(t, p1, c1, p2, c2, heapIT, rids, "C1 after two Applies vs C2 after one")
			// Later direct calls, including ones that take free and new
			// pages, go the same way on both.
			r := &apRun{t: t, pa: p1, a: c1, pb: p2, b: c2, pc: pa, c: a, cols: heapIT, ridSet: map[storage.RID]bool{}}
			r.addRIDs(rids...)
			live := cpScanRIDs(t, p2, c2, heapIT)
			r.direct(cpIns(heapIT, apSpill(950, 2)))
			r.direct(cpIns(heapIT, apSpill(951, 3)))
			r.direct(cpUpd(heapIT, live[1], apSpill(952, 1)))
			r.direct(cpDel(live[2]))
			for i := 0; i < 45; i++ {
				r.direct(cpIns(heapIT, heapTextRow(960+i, 100)))
			}
			r.direct(cpIns(heapIT, apSpill(1010, 2)))
			r.same("after the later direct calls")
		})
	}
}

// --- acceptance 7, 8 and 13: detectable out-of-order Applies --------------------

// apOutOfOrder plans pred then later on A (built by build), checks the
// Changes with check, and then:
//   - replay mode: C applies later first (ExecError, nothing changes), then
//     pred and later, and must agree with A, which applied them in order;
//   - statement mode: a second heap A2 commits the same plans and applies
//     later first (ExecError, nothing changes, and it doesn't count), then
//     pred; it still has a batch until later is applied, and must then agree
//     with B, which made the calls directly.
func apOutOfOrder(t *testing.T, build func(t *testing.T, p *storage.Pool, h *storage.Heap), pred, later cpOp, check func(t *testing.T, pred, later storage.Change, n int)) {
	t.Helper()
	t.Run("replay mode", func(t *testing.T) {
		pa, a, pc, c := bpTwinsOf(t, build)
		chs := apPlanAll(t, pa, a, pred, later)
		check(t, chs[0], chs[1], heapPages(t, pc, c))
		apApply(t, pa, a, chs[0], "A: pred")
		apApply(t, pa, a, chs[1], "A: later")
		apApplyFails(t, pc, c, chs[1], "C: later before pred")
		apApply(t, pc, c, chs[0], "C: pred")
		apApply(t, pc, c, chs[1], "C: later after pred")
		rids := append(cpScanRIDs(t, pa, a, heapIT), chs[1].RID())
		bpSameReads(t, pc, c, pa, a, heapIT, rids, "C vs A")
	})
	t.Run("statement mode", func(t *testing.T) {
		pa, a, pb, b := bpTwinsOf(t, build)
		chs := apPlanAll(t, pa, a, pred, later)
		check(t, chs[0], chs[1], heapPages(t, pa, a))
		live := cpScanRIDs(t, pa, a, heapIT)[0]
		apApplyFails(t, pa, a, chs[1], "A: later before pred")
		apBlocked(t, pa, a, heapIT, live, heapTextRow(990, 10), "after the failed Apply")
		apApply(t, pa, a, chs[0], "A: pred")
		// The failed Apply didn't count: one of two is applied.
		apBlocked(t, pa, a, heapIT, live, heapTextRow(990, 10), "after 1 of 2 Applies")
		apApply(t, pa, a, chs[1], "A: later")
		for _, op := range []cpOp{pred, later} {
			if _, err := apDo(b, op); err != nil {
				t.Fatalf("test bug: direct %s on B: %v", apShowOp(op), err)
			}
		}
		rids := append(cpScanRIDs(t, pb, b, heapIT), chs[1].RID())
		bpSameReads(t, pa, a, pb, b, heapIT, rids, "A vs B")
		apWorks(t, pa, a, heapIT, heapTextRow(991, 10), heapTextRow(992, 30), "after both Applies")
	})
}

func apWantBeyond(t *testing.T, later storage.Change, n int) {
	t.Helper()
	if len(later.Pages()) == 0 || int(slices.Max(later.Pages())) <= n {
		t.Fatalf("test bug: later Change's Pages() %v need no page beyond NumPages %d", later.Pages(), n)
	}
}

func TestApplyMissingPredecessorPage(t *testing.T) {
	t.Run("overflow page NumPages+1", func(t *testing.T) {
		build := func(t *testing.T, p *storage.Pool, h *storage.Heap) { heapFill(t, p, h, 5, 50) }
		apOutOfOrder(t, build, cpIns(heapIT, apSpill(1, 1)), cpIns(heapIT, apSpill(2, 1)),
			func(t *testing.T, pred, later storage.Change, n int) {
				if !slices.Equal(pred.Pages(), []storage.PageID{1}) || !slices.Equal(later.Pages(), []storage.PageID{2}) || n != 1 {
					t.Fatalf("test bug: Pages %v then %v, NumPages %d", pred.Pages(), later.Pages(), n)
				}
			})
	})
	t.Run("new slotted page then an overflow page", func(t *testing.T) {
		apOutOfOrder(t, apFull, cpIns(heapIT, updRow(t, 1, 271)), cpIns(heapIT, apSpill(2, 1)),
			func(t *testing.T, pred, later storage.Change, n int) {
				if !slices.Equal(pred.Pages(), []storage.PageID{1}) || later.RID().Page != 1 {
					t.Fatalf("test bug: pred Pages %v, later at %v", pred.Pages(), later.RID())
				}
				apWantBeyond(t, later, n)
			})
	})
	t.Run("new slotted page with its chain, then a longer chain", func(t *testing.T) {
		apOutOfOrder(t, apFull, cpIns(heapIT, apSpill(1, 1)), cpIns(heapIT, apSpill(2, 2)),
			func(t *testing.T, pred, later storage.Change, n int) {
				if len(pred.Pages()) != 2 || pred.Pages()[0] != 1 || later.RID().Page != 1 {
					t.Fatalf("test bug: pred Pages %v", pred.Pages())
				}
				apWantBeyond(t, later, n)
			})
	})
}

func TestApplyMissingPredecessorSlot(t *testing.T) {
	build := func(t *testing.T, p *storage.Pool, h *storage.Heap) { heapFill(t, p, h, 3, 50) }
	apOutOfOrder(t, build, cpIns(heapIT, heapTextRow(10, 50)), cpIns(heapIT, heapTextRow(11, 50)),
		func(t *testing.T, pred, later storage.Change, n int) {
			if pred.RID() != (storage.RID{Page: 0, Slot: 3}) || later.RID() != (storage.RID{Page: 0, Slot: 4}) {
				t.Fatalf("test bug: inserts at %v and %v", pred.RID(), later.RID())
			}
		})
}

// apLargestAt returns the largest n in [15, 271] for which Insert(heapIT,
// updRow(n)) on a heap built by build returns want.
func apLargestAt(t *testing.T, build func(t *testing.T, p *storage.Pool, h *storage.Heap), want storage.RID) int {
	t.Helper()
	lands := func(n int) bool {
		p, h := heapNew(t)
		build(t, p, h)
		return heapInsert(t, p, h, heapIT, updRow(t, 900, n)) == want
	}
	lo, hi := 15, 271
	if !lands(lo) || lands(hi) {
		t.Fatalf("test bug: probe bounds for %v", want)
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

// A cell going into the next new slot, or a deleted slot, of a page that has
// room for it only once an earlier shrink or delete is applied. The largest
// such cell leaves exactly 0 free bytes.
func TestApplyMissingPredecessorRoom(t *testing.T) {
	type roomCase struct {
		name  string
		build func(t *testing.T, p *storage.Pool, h *storage.Heap)
		pred  func(t *testing.T) cpOp
		want  storage.RID
	}
	nFull := heapRowsToFill(t, 1, 100)
	nSmall := heapRowsToFill(t, 1, 35)
	cases := []roomCase{
		{"next new slot after a shrinking update",
			func(t *testing.T, p *storage.Pool, h *storage.Heap) { heapFill(t, p, h, nFull, 100) },
			func(t *testing.T) cpOp { return cpUpd(heapIT, storage.RID{Page: 0, Slot: 5}, updRow(t, 5, 15)) },
			storage.RID{Page: 0, Slot: storage.SlotID(nFull)}},
		{"deleted slot after a delete",
			func(t *testing.T, p *storage.Pool, h *storage.Heap) {
				heapFill(t, p, h, nSmall, 35)
				heapDelete(t, p, h, storage.RID{Page: 0, Slot: 2})
			},
			func(t *testing.T) cpOp { return cpDel(storage.RID{Page: 0, Slot: 5}) },
			storage.RID{Page: 0, Slot: 2}},
	}
	for _, c := range cases {
		after := func(t *testing.T, p *storage.Pool, h *storage.Heap) {
			c.build(t, p, h)
			c.pred(t).direct(t, p, h)
		}
		l := apLargestAt(t, after, c.want)
		for _, n := range []int{l, l - 1} {
			t.Run(fmt.Sprintf("%s, %d-byte row (largest %d)", c.name, n, l), func(t *testing.T) {
				row := updRow(t, 900, n)
				p, h := heapNew(t)
				c.build(t, p, h)
				if rid := heapInsert(t, p, h, heapIT, row); rid == c.want {
					t.Fatalf("test bug: the row lands at %v without the earlier change", rid)
				}
				apOutOfOrder(t, c.build, c.pred(t), cpIns(heapIT, row),
					func(t *testing.T, pred, later storage.Change, _ int) {
						if later.RID() != c.want {
							t.Fatalf("test bug: insert planned at %v, want %v", later.RID(), c.want)
						}
					})
			})
		}
	}
}

// --- acceptance 9 and 13: deleting or clearing a slot that doesn't exist yet -------

// apMissingSlot runs first (one batch) and then second (a later batch) on A,
// applying each. second must have one call, which deletes or clears a slot
// that only first creates; check sees the Changes and the slot count of that
// slot's page before first. Then:
//   - replay mode: C, built like A, applies second's Change first (ExecError,
//     nothing changes), then first's Changes and second's, and must agree with
//     A;
//   - committed batch pending: E, built like A, commits first's plans and is
//     given second's Change before applying them (ExecError, nothing changes,
//     and it doesn't count: E still has a batch until every one of first's
//     Changes is applied); then second's Change applies in replay mode and E
//     must agree with A.
func apMissingSlot(t *testing.T, build func(t *testing.T, p *storage.Pool, h *storage.Heap), first []cpOp, second cpOp, check func(t *testing.T, first []storage.Change, second storage.Change, p *storage.Pool, h *storage.Heap)) {
	t.Helper()
	pa, a := heapNew(t)
	build(t, pa, a)
	pc, c := heapNew(t)
	build(t, pc, c)
	pe, e := heapNew(t)
	build(t, pe, e)
	chs := apPlanAll(t, pa, a, first...)
	for i, ch := range chs {
		apApply(t, pa, a, ch, fmt.Sprintf("A: first batch, Change %d", i))
	}
	ch2 := apPlanAll(t, pa, a, second)[0]
	check(t, chs, ch2, pc, c)
	apApply(t, pa, a, ch2, "A: second batch")
	rids := append(cpScanRIDs(t, pa, a, heapIT), ch2.RID())
	for _, ch := range chs {
		rids = append(rids, ch.RID(), ch.Data())
	}
	live := storage.RID{Page: 0, Slot: 0}

	t.Run("replay mode", func(t *testing.T) {
		apApplyFails(t, pc, c, ch2, "C: second batch's Change before the first's")
		for i, ch := range chs {
			apApply(t, pc, c, ch, fmt.Sprintf("C: first batch, Change %d", i))
		}
		apApply(t, pc, c, ch2, "C: second batch's Change after the first's")
		bpSameReads(t, pc, c, pa, a, heapIT, rids, "C vs A")
	})
	t.Run("committed batch pending", func(t *testing.T) {
		own := apPlanAll(t, pe, e, first...)
		apApplyFails(t, pe, e, ch2, "E: second batch's Change while the first is pending")
		apBlocked(t, pe, e, heapIT, live, heapTextRow(990, 10), "E: after the failed Apply, 0 applied")
		for i, ch := range own {
			if i > 0 {
				apApplyFails(t, pe, e, ch2, fmt.Sprintf("E: second batch's Change with %d of %d applied", i, len(own)))
			}
			apBlocked(t, pe, e, heapIT, live, heapTextRow(990, 10), fmt.Sprintf("E: %d of %d applied", i, len(own)))
			apApply(t, pe, e, ch, fmt.Sprintf("E: first batch, Change %d", i))
		}
		apApply(t, pe, e, ch2, "E: second batch's Change in replay mode")
		bpSameReads(t, pe, e, pa, a, heapIT, rids, "E vs A")
		apWorks(t, pe, e, heapIT, heapTextRow(991, 10), heapTextRow(992, 30), "E after every Apply")
	})
}

// apWantMissing checks that slot rid doesn't exist yet on h: rid.Slot is >=
// its page's slot count.
func apWantMissing(t *testing.T, p *storage.Pool, h *storage.Heap, rid storage.RID, what string) {
	t.Helper()
	if n := updSlotCount(t, p, h, rid.Page); int(rid.Slot) < n {
		t.Fatalf("test bug: %s: slot %v exists (page has %d slots)", what, rid, n)
	}
}

func TestApplyMissingPredecessorClearedSlot(t *testing.T) {
	small := func(t *testing.T, p *storage.Pool, h *storage.Heap) { heapFill(t, p, h, 3, 50) }
	// page 0 packed, one row on page 1 at {1,0}.
	packed := func(t *testing.T, p *storage.Pool, h *storage.Heap) {
		updPack(t, p, h, heapIT, func(i int) []value.Value { return heapTextRow(i, 100) })
		fpWantPages(t, p, h, 2, "packed build")
	}
	forward := cpUpd(heapIT, cpFwd, updRow(t, 10, 215))
	wantFwd := func(t *testing.T, first []storage.Change, p *storage.Pool, h *storage.Heap) {
		t.Helper()
		if d := first[0].Data(); d != (storage.RID{Page: 1, Slot: 1}) {
			t.Fatalf("test bug: forwarding update's Data() = %v, want {1 1}", d)
		}
		apWantMissing(t, p, h, first[0].Data(), "data slot")
	}
	t.Run("delete before its row's insert (slot == slot count)", func(t *testing.T) {
		apMissingSlot(t, small, []cpOp{cpIns(heapIT, heapTextRow(10, 50))}, cpDel(storage.RID{Page: 0, Slot: 3}),
			func(t *testing.T, first []storage.Change, second storage.Change, p *storage.Pool, h *storage.Heap) {
				if first[0].RID() != (storage.RID{Page: 0, Slot: 3}) {
					t.Fatalf("test bug: insert at %v", first[0].RID())
				}
				apWantMissing(t, p, h, second.RID(), "deleted row")
			})
	})
	t.Run("delete before its row's insert (slot > slot count)", func(t *testing.T) {
		apMissingSlot(t, small, []cpOp{cpIns(heapIT, heapTextRow(10, 50)), cpIns(heapIT, heapTextRow(11, 50))}, cpDel(storage.RID{Page: 0, Slot: 4}),
			func(t *testing.T, first []storage.Change, second storage.Change, p *storage.Pool, h *storage.Heap) {
				if first[1].RID() != (storage.RID{Page: 0, Slot: 4}) || updSlotCount(t, p, h, 0) != 3 {
					t.Fatalf("test bug: inserts at %v, %v", first[0].RID(), first[1].RID())
				}
			})
	})
	t.Run("delete of a spilled row before its insert", func(t *testing.T) {
		apMissingSlot(t, small, []cpOp{cpIns(heapIT, apSpill(10, 2))}, cpDel(storage.RID{Page: 0, Slot: 3}),
			func(t *testing.T, first []storage.Change, second storage.Change, p *storage.Pool, h *storage.Heap) {
				if first[0].RID() != (storage.RID{Page: 0, Slot: 3}) || len(first[0].Pages()) != 2 {
					t.Fatalf("test bug: insert at %v, Pages %v", first[0].RID(), first[0].Pages())
				}
				apWantMissing(t, p, h, second.RID(), "deleted row")
			})
	})
	t.Run("update returning home before the forwarding update", func(t *testing.T) {
		apMissingSlot(t, packed, []cpOp{forward}, cpUpd(heapIT, cpFwd, updRow(t, 80, 65)),
			func(t *testing.T, first []storage.Change, second storage.Change, p *storage.Pool, h *storage.Heap) {
				wantFwd(t, first, p, h)
				if second.Data() != cpFwd {
					t.Fatalf("test bug: second update's Data() = %v, want home %v", second.Data(), cpFwd)
				}
			})
	})
	t.Run("delete of a forwarded row before the forwarding update", func(t *testing.T) {
		apMissingSlot(t, packed, []cpOp{forward}, cpDel(cpFwd),
			func(t *testing.T, first []storage.Change, second storage.Change, p *storage.Pool, h *storage.Heap) {
				wantFwd(t, first, p, h)
			})
	})
}

// --- acceptance 10: Apply while a batch is open -----------------------------------

func TestApplyWhileBatchOpen(t *testing.T) {
	t.Run("its own planned Change", func(t *testing.T) {
		pa, a, pb, b := bpTwinsOf(t, cpFwdBuild)
		bt := bpBegin(t, pa, a)
		ch1, err := bt.PlanInsert(heapIT, apSpill(1, 1))
		if err != nil {
			t.Fatalf("PlanInsert: %v", err)
		}
		apApplyFails(t, pa, a, ch1, "Apply while the batch is open")
		ch2, err := bt.PlanUpdate(heapIT, storage.RID{Page: 0, Slot: 3}, heapTextRow(2, 200))
		heapPinned0(t, pa, "PlanUpdate")
		if err != nil {
			t.Fatalf("PlanUpdate after the refused Apply: %v", err)
		}
		apCommit(t, pa, bt, "after the refused Apply")
		apApply(t, pa, a, ch1, "first")
		apApply(t, pa, a, ch2, "second")
		heapInsert(t, pb, b, heapIT, apSpill(1, 1))
		updUpdate(t, pb, b, heapIT, storage.RID{Page: 0, Slot: 3}, heapTextRow(2, 200))
		bpSameReads(t, pa, a, pb, b, heapIT, append(cpScanRIDs(t, pb, b, heapIT), ch2.Data()), "A vs B")
		apWorks(t, pa, a, heapIT, heapTextRow(3, 10), heapTextRow(4, 20), "after the batch")
	})
	t.Run("an earlier batch's Change", func(t *testing.T) {
		pa, a := heapNew(t)
		cpFwdBuild(t, pa, a)
		old := apPlanAll(t, pa, a, cpIns(heapIT, heapTextRow(1, 30)))[0]
		apApply(t, pa, a, old, "earlier batch")
		bt := bpBegin(t, pa, a)
		apApplyFails(t, pa, a, old, "Apply while a batch is open")
		ch, err := bt.PlanDelete(storage.RID{Page: 0, Slot: 1})
		heapPinned0(t, pa, "PlanDelete")
		if err != nil {
			t.Fatalf("PlanDelete after the refused Apply: %v", err)
		}
		apCommit(t, pa, bt, "batch")
		apApply(t, pa, a, ch, "delete")
		updGetFails(t, pa, a, heapIT, storage.RID{Page: 0, Slot: 1})
	})
}

// --- acceptance 11: Commit twice, Commit after Abort, Abort after Commit -------------

func TestCommitTwiceOrAfterAbortFails(t *testing.T) {
	t.Run("committed, then committed again", func(t *testing.T) {
		pa, a := heapNew(t)
		cpFwdBuild(t, pa, a)
		bt := bpBegin(t, pa, a)
		ch, err := bt.PlanInsert(heapIT, heapTextRow(1, 30))
		if err != nil {
			t.Fatalf("PlanInsert: %v", err)
		}
		apCommit(t, pa, bt, "first")
		before := bpSnapshot(t, pa, a)
		apCommitFails(t, pa, bt, "second Commit")
		bpUnchanged(t, pa, a, before, "after the second Commit")
		// The failed Commit leaves the batch waiting for its one Apply.
		apBlocked(t, pa, a, heapIT, storage.RID{Page: 0, Slot: 1}, heapTextRow(9, 10), "after the second Commit, 0 of 1 applied")
		apApply(t, pa, a, ch, "the Change")
		apCommitFails(t, pa, bt, "Commit after the Change was applied")
		apWorks(t, pa, a, heapIT, heapTextRow(10, 10), heapTextRow(11, 20), "after the Apply and a third Commit")
	})
	t.Run("plans after Commit", func(t *testing.T) {
		// Commit ends planning (step notes): a plan on a committed batch is
		// refused, and the batch's Changes still apply.
		pa, a, pb, b := bpTwinsOf(t, cpFwdBuild)
		bt := bpBegin(t, pa, a)
		ch, err := bt.PlanInsert(heapIT, heapTextRow(1, 30))
		heapPinned0(t, pa, "PlanInsert")
		if err != nil {
			t.Fatalf("PlanInsert: %v", err)
		}
		apCommit(t, pa, bt, "batch")
		before := bpSnapshot(t, pa, a)
		_, err = bt.PlanInsert(heapIT, heapTextRow(2, 30))
		heapPinned0(t, pa, "PlanInsert after Commit")
		heapWantErr[*dberr.ExecError](t, "PlanInsert after Commit", err)
		_, err = bt.PlanUpdate(heapIT, storage.RID{Page: 0, Slot: 1}, heapTextRow(3, 30))
		heapPinned0(t, pa, "PlanUpdate after Commit")
		heapWantErr[*dberr.ExecError](t, "PlanUpdate after Commit", err)
		_, err = bt.PlanDelete(storage.RID{Page: 0, Slot: 2})
		heapPinned0(t, pa, "PlanDelete after Commit")
		heapWantErr[*dberr.ExecError](t, "PlanDelete after Commit", err)
		bpUnchanged(t, pa, a, before, "after the refused plans")
		apApply(t, pa, a, ch, "the Change")
		heapInsert(t, pb, b, heapIT, heapTextRow(1, 30))
		bpSameReads(t, pa, a, pb, b, heapIT, append(cpScanRIDs(t, pb, b, heapIT), storage.RID{Page: 0, Slot: 2}), "A vs B")
		apWorks(t, pa, a, heapIT, heapTextRow(10, 10), heapTextRow(11, 20), "after the one Apply")
	})
	t.Run("empty batch committed twice", func(t *testing.T) {
		pa, a := heapNew(t)
		bt := bpBegin(t, pa, a)
		apCommit(t, pa, bt, "first")
		apCommitFails(t, pa, bt, "second Commit")
	})
	t.Run("aborted, then committed", func(t *testing.T) {
		pa, a := heapNew(t)
		cpFwdBuild(t, pa, a)
		bt := bpBegin(t, pa, a)
		if _, err := bt.PlanInsert(heapIT, heapTextRow(1, 30)); err != nil {
			t.Fatalf("PlanInsert: %v", err)
		}
		bpAbort(t, pa, bt)
		apCommitFails(t, pa, bt, "Commit after Abort")
	})
	t.Run("empty batch aborted, then committed", func(t *testing.T) {
		pa, a := heapNew(t)
		bt := bpBegin(t, pa, a)
		bpAbort(t, pa, bt)
		apCommitFails(t, pa, bt, "Commit after Abort")
	})
}

func TestAbortAfterCommitDoesNothing(t *testing.T) {
	pa, a, pb, b := bpTwinsOf(t, cpFwdBuild)
	ops := []cpOp{
		cpIns(heapIT, apSpill(1, 2)),
		cpUpd(heapIT, cpFwd, updRow(t, 80, 65)),
		cpDel(storage.RID{Page: 0, Slot: 4}),
	}
	bt := bpBegin(t, pa, a)
	var chs []storage.Change
	for _, op := range ops {
		ch, err := apPlan(bt, op)
		if err != nil {
			t.Fatalf("plan %s: %v", apShowOp(op), err)
		}
		chs = append(chs, ch)
	}
	apCommit(t, pa, bt, "batch")
	before := bpSnapshot(t, pa, a)
	bpAbort(t, pa, bt)
	bpUnchanged(t, pa, a, before, "Abort after Commit")
	live := storage.RID{Page: 0, Slot: 1}
	apBlocked(t, pa, a, heapIT, live, heapTextRow(9, 10), "after Abort, 0 of 3 applied")
	rids := cpScanRIDs(t, pb, b, heapIT)
	for i, ch := range chs {
		apApply(t, pa, a, ch, fmt.Sprintf("Change %d", i))
		if _, err := apDo(b, ops[i]); err != nil {
			t.Fatalf("test bug: direct %s: %v", apShowOp(ops[i]), err)
		}
		bpSameReads(t, pa, a, pb, b, heapIT, append(rids, ch.RID()), fmt.Sprintf("after Change %d", i))
		if i < len(chs)-1 {
			before := bpSnapshot(t, pa, a)
			bpAbort(t, pa, bt)
			bpUnchanged(t, pa, a, before, "Abort mid-way")
			apBlocked(t, pa, a, heapIT, live, heapTextRow(9, 10), fmt.Sprintf("after Abort, %d of 3 applied", i+1))
		}
	}
	apWorks(t, pa, a, heapIT, heapTextRow(10, 10), heapTextRow(11, 20), "after the last Apply")
}

// --- acceptance 12: a committed batch blocks direct calls until applied --------

func TestCommittedBatchBlocksUntilApplied(t *testing.T) {
	live := storage.RID{Page: 0, Slot: 1}
	t.Run("n = 3", func(t *testing.T) {
		pa, a := heapNew(t)
		cpFwdBuild(t, pa, a)
		bt := bpBegin(t, pa, a)
		var chs []storage.Change
		for _, op := range []cpOp{
			cpIns(heapIT, heapTextRow(1, 30)),
			cpIns(heapIT, apHeapBad()), // fails: not counted
			cpUpd(heapIT, storage.RID{Page: 0, Slot: 3}, apSpill(2, 1)),
			cpDel(storage.RID{Page: 0, Slot: 4}),
		} {
			if ch, err := apPlan(bt, op); err == nil {
				chs = append(chs, ch)
			}
		}
		heapPinned0(t, pa, "plans")
		if len(chs) != 3 {
			t.Fatalf("test bug: %d plans succeeded", len(chs))
		}
		apCommit(t, pa, bt, "batch")
		for i, ch := range chs {
			apBlocked(t, pa, a, heapIT, live, heapTextRow(9, 10), fmt.Sprintf("%d of 3 applied", i))
			apApply(t, pa, a, ch, fmt.Sprintf("Change %d", i))
		}
		apWorks(t, pa, a, heapIT, heapTextRow(10, 10), heapTextRow(11, 20), "all 3 applied")
	})
	t.Run("n = 0, nothing planned", func(t *testing.T) {
		pa, a := heapNew(t)
		cpFwdBuild(t, pa, a)
		bt := bpBegin(t, pa, a)
		apCommit(t, pa, bt, "empty batch")
		apWorks(t, pa, a, heapIT, heapTextRow(10, 10), heapTextRow(11, 20), "after an empty Commit")
	})
	t.Run("n = 0, only failed plans", func(t *testing.T) {
		pa, a := heapNew(t)
		cpFwdBuild(t, pa, a)
		bt := bpBegin(t, pa, a)
		for _, op := range []cpOp{
			cpIns(heapIT, apHeapBad()),
			cpUpd(heapIT, storage.RID{Page: 0, Slot: 4000}, heapTextRow(1, 10)),
			cpDel(storage.RID{Page: 9, Slot: 0}),
		} {
			if _, err := apPlan(bt, op); err == nil {
				t.Fatalf("test bug: plan %s succeeded", apShowOp(op))
			}
		}
		heapPinned0(t, pa, "failed plans")
		apCommit(t, pa, bt, "batch of failed plans")
		apWorks(t, pa, a, heapIT, heapTextRow(10, 10), heapTextRow(11, 20), "after Commit")
	})
	t.Run("each call works right after the n-th Apply", func(t *testing.T) {
		for _, call := range []string{"Begin", "Insert", "Update", "Delete"} {
			t.Run(call, func(t *testing.T) {
				pa, a := heapNew(t)
				cpFwdBuild(t, pa, a)
				chs := apPlanAll(t, pa, a, cpIns(heapIT, heapTextRow(1, 30)), cpDel(storage.RID{Page: 0, Slot: 4}))
				apApply(t, pa, a, chs[0], "first")
				apBlocked(t, pa, a, heapIT, live, heapTextRow(9, 10), "1 of 2 applied")
				apApply(t, pa, a, chs[1], "second")
				var err error
				switch call {
				case "Begin":
					var b *storage.Batch
					b, err = a.Begin()
					if err == nil {
						b.Abort()
					}
				case "Insert":
					_, err = a.Insert(heapIT, heapTextRow(5, 10))
				case "Update":
					err = a.Update(heapIT, live, heapTextRow(5, 10))
				default:
					err = a.Delete(live)
				}
				heapPinned0(t, pa, call)
				if err != nil {
					t.Fatalf("%s after the last Apply: %v", call, err)
				}
			})
		}
	})
}

// --- acceptance 14: dirty pages ------------------------------------------------------

func TestApplyDirtiesPages(t *testing.T) {
	cases := []struct {
		name  string
		build func(t *testing.T, p *storage.Pool, h *storage.Heap)
		op    func(t *testing.T) cpOp
		extra func(t *testing.T, p *storage.Pool, h *storage.Heap, n0 int) []storage.PageID // cleared or freed pages
	}{
		{"insert of a spilled row on a new slotted page", apFull,
			func(t *testing.T) cpOp { return cpIns(heapIT, apSpill(1, 2)) }, nil},
		{"in-place update", cpFwdBuild,
			func(t *testing.T) cpOp {
				return cpUpd(heapIT, storage.RID{Page: 0, Slot: 3}, heapTextRow(2, 100))
			}, nil},
		{"forwarding update with a new chain", cpFwdBuild,
			func(t *testing.T) cpOp { return cpUpd(heapIT, storage.RID{Page: 0, Slot: 3}, apSpill(3, 2)) }, nil},
		{"update returning home", cpFwdBuild,
			func(t *testing.T) cpOp { return cpUpd(heapIT, cpFwd, updRow(t, 80, 65)) },
			func(t *testing.T, p *storage.Pool, h *storage.Heap, _ int) []storage.PageID {
				return []storage.PageID{updLocate(t, p, h, cpFwd).Page}
			}},
		{"forwarded row moving to a new page", cpFwdFull,
			func(t *testing.T) cpOp {
				bc, brow := heapIntBoolRow(t, storage.MaxRowSize)
				return cpUpd(bc, cpFwd, brow)
			},
			func(t *testing.T, p *storage.Pool, h *storage.Heap, _ int) []storage.PageID {
				return []storage.PageID{updLocate(t, p, h, cpFwd).Page}
			}},
		{"update dropping a spilled value", cpSpillBuild(2),
			func(t *testing.T) cpOp { return cpUpd(heapIT, cpSpilled, heapTextRow(5, 50)) },
			func(t *testing.T, p *storage.Pool, h *storage.Heap, _ int) []storage.PageID {
				return []storage.PageID{1, 2}
			}},
		{"delete of a spilled row", cpSpillBuild(3),
			func(t *testing.T) cpOp { return cpDel(cpSpilled) },
			func(t *testing.T, p *storage.Pool, h *storage.Heap, _ int) []storage.PageID {
				return []storage.PageID{1, 2, 3}
			}},
		{"delete of a forwarded spilled row", apFwdSpilled,
			func(t *testing.T) cpOp { return cpDel(cpFwd) },
			func(t *testing.T, p *storage.Pool, h *storage.Heap, _ int) []storage.PageID {
				// The data page, and the chain: cpFwdBuild's file has only
				// slotted pages, so every other page is the row's chain.
				return append([]storage.PageID{updLocate(t, p, h, cpFwd).Page}, fpNotSlotted(t, p, h, "chain")...)
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, h := heapNew(t)
			c.build(t, p, h)
			var extra []storage.PageID
			if c.extra != nil {
				extra = c.extra(t, p, h, heapPages(t, p, h))
			}
			ch := apPlanAll(t, p, h, c.op(t))[0]
			updFlush(t, p, h)
			before := bpSnapshot(t, p, h)
			apApply(t, p, h, ch, c.name)
			want := append([]storage.PageID{ch.RID().Page, ch.Data().Page}, ch.Pages()...)
			want = append(want, extra...)
			for _, id := range want {
				updWantDirty(t, p, h, id, c.name)
			}
			// Every page whose bytes changed is dirty (D-26).
			for id := 0; id < before.n; id++ {
				if !bytes.Equal(updPageBytes(t, p, h, storage.PageID(id)), before.pages[id]) {
					updWantDirty(t, p, h, storage.PageID(id), c.name+" (changed bytes)")
				}
			}
		})
	}
}

// --- acceptance 15: direct calls equal one-change batches -----------------------------

func TestDirectCallsMatchOneChangeBatches(t *testing.T) {
	for _, seed := range []int64{14, 1814} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewSource(seed))
			build := bpMixed(seed, 300)
			pa, a, pb, b := bpTwinsOf(t, build)
			live := cpScanRIDs(t, pb, b, ovIT2)
			seen := slices.Clone(live)
			var dead []storage.RID
			fails, oks := 0, 0
			for i := 0; i < 700; i++ {
				op := apGen(t, rng, pb, b, live, dead, true, 1, 20000+i)[0]
				what := fmt.Sprintf("call #%d %s", i, apShowOp(op))
				ridB, eb := apDo(b, op)
				heapPinned0(t, pb, what+" direct")
				bt := bpBegin(t, pa, a)
				ch, ea := apPlan(bt, op)
				heapPinned0(t, pa, what+" plan")
				apCommit(t, pa, bt, what)
				if ea == nil {
					apApply(t, pa, a, ch, what)
				}
				if opErrKind(ea) != opErrKind(eb) {
					t.Fatalf("%s: batch error %s (%v), direct error %s (%v)", what, opErrKind(ea), ea, opErrKind(eb), eb)
				}
				if eb != nil {
					fails++
				} else {
					oks++
					switch op.kind {
					case storage.ChangeInsert:
						if ch.RID() != ridB {
							t.Fatalf("%s: batch RID %v, direct %v", what, ch.RID(), ridB)
						}
						live = append(live, ridB)
						seen = append(seen, ridB)
						dead = slices.DeleteFunc(dead, func(r storage.RID) bool { return r == ridB })
					case storage.ChangeDelete:
						live = slices.DeleteFunc(live, func(r storage.RID) bool { return r == op.rid })
						dead = append(dead, op.rid)
					}
				}
				if na, nb := heapPages(t, pa, a), heapPages(t, pb, b); na != nb {
					t.Fatalf("%s: NumPages %d, direct twin %d", what, na, nb)
				}
				if i%50 == 49 {
					bpSameReads(t, pa, a, pb, b, ovIT2, seen, what)
				}
			}
			bpSameReads(t, pa, a, pb, b, ovIT2, seen, "end")
			if fails < 40 || oks < 400 {
				t.Fatalf("test bug: %d failing and %d successful calls", fails, oks)
			}
		})
	}
}

// --- acceptance 17 and 18: seeded random run on A, B and C ------------------------------

func apRandomRun(t *testing.T, seed int64, ops int) {
	rng := rand.New(rand.NewSource(seed))
	r := apNewRun(t, bpNoBuild, ovIT2, false)
	var live []storage.RID
	batches, aborted, applied, failed, upd, del, done := 0, 0, 0, 0, 0, 0, 0
	for done < ops {
		n := 1 + rng.Intn(50)
		gen := apGen(t, rng, r.pb, r.b, live, nil, false, n, done)
		done += n
		if rng.Intn(10) == 0 {
			before := bpSnapshot(t, r.pa, r.a)
			bt := bpBegin(t, r.pa, r.a)
			for _, op := range gen {
				_, _ = apPlan(bt, op)
				heapPinned0(t, r.pa, "plan")
			}
			bpAbort(t, r.pa, bt)
			bpUnchanged(t, r.pa, r.a, before, "aborted batch")
			aborted++
			continue
		}
		if batches%4 == 3 {
			r.reopenC()
		}
		for _, x := range r.batch(gen, false) {
			if x.err != nil {
				failed++
				continue
			}
			applied++
			switch x.op.kind {
			case storage.ChangeInsert:
				live = append(live, x.ch.RID())
			case storage.ChangeUpdate:
				upd++
			default:
				del++
				live = slices.DeleteFunc(live, func(rid storage.RID) bool { return rid == x.op.rid })
			}
		}
		batches++
		r.same(fmt.Sprintf("seed %d after batch %d", seed, batches))
	}
	if batches < 40 || aborted < 3 || r.reopened < 8 || upd < 400 || del < 250 || failed < 20 {
		t.Fatalf("test bug: %d batches, %d aborted, %d reopens, %d updates, %d deletes, %d failed plans",
			batches, aborted, r.reopened, upd, del, failed)
	}

	// Acceptance 18: delete every row through a batch, then every
	// non-slotted page must be free, reusable once, and shared by no chain.
	var all []cpOp
	for _, rid := range live {
		all = append(all, cpDel(rid))
	}
	r.batch(all, false)
	r.same("after deleting every row")
	for _, h := range []struct {
		name string
		p    *storage.Pool
		h    *storage.Heap
	}{{"A", r.pa, r.a}, {"C", r.pc, r.c}} {
		n := heapPages(t, h.p, h.h)
		f := n - apSlotted(t, h.p, h.h)
		if f == 0 {
			t.Fatalf("test bug: no free pages after the random run")
		}
		var ks []int
		for rem := f; rem > 0; {
			k := min(rem, f/3+1)
			ks = append(ks, k)
			rem -= k
		}
		var rows []heapEntry
		for i, k := range ks {
			row := apSpill3(50000+i, k)
			rows = append(rows, heapEntry{heapInsert(t, h.p, h.h, ovIT2, row), row})
		}
		fpWantPages(t, h.p, h.h, n, fmt.Sprintf("%s: rows needing all %d free pages", h.name, f))
		row := apSpill3(60000, 1)
		rows = append(rows, heapEntry{heapInsert(t, h.p, h.h, ovIT2, row), row})
		fpWantPages(t, h.p, h.h, n+1, h.name+": one more overflow page")
		for _, e := range rows {
			heapWantRow(t, fmt.Sprintf("%s: Get(%v)", h.name, e.rid), heapGet(t, h.p, h.h, ovIT2, e.rid), e.row)
		}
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
