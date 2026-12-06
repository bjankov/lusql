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

// Step 19: a Change encodes to self-contained bytes and decodes back, so the
// log can store it and a heap can replay it (D-09, D-28, D-22, D-21, D-46).
//
// The layout is the implementer's choice, so no test reads or builds bytes by
// position. Instead the tests check what the bytes do:
//   - decoding gives the same Kind, RID, Data and Pages, and encodes again to
//     the same bytes;
//   - a decoded Change, applied in a heap's statement mode (A) and in replay
//     mode on a heap that never planned it (C), leaves the heap exactly as the
//     original Change does on a twin (T);
//   - damaged input (nil, every proper prefix, a trailing byte, every single
//     byte set to other values, random strings) gives a Change of a valid kind
//     or a *dberr.ExecError, never a panic.
//
// Every input handed to DecodeChange has cap == len, so a decoder that slices
// past the data panics instead of reading spare capacity. Helpers come from
// apply_test.go, batch_test.go, batch_change_test.go, heap_test.go,
// heap_update_test.go, heap_delete_test.go, heap_free_test.go,
// heap_open_test.go and overflow_test.go.

// --- helpers ----------------------------------------------------------------

// ecOwned is a copy of b with cap == len.
func ecOwned(b []byte) []byte {
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

func ecValidKind(k storage.ChangeKind) bool {
	return k == storage.ChangeInsert || k == storage.ChangeUpdate || k == storage.ChangeDelete
}

// ecTry runs DecodeChange(data) and reports a panic instead of crashing.
func ecTry(data []byte) (ch storage.Change, err error, panicked any) {
	defer func() { panicked = recover() }()
	ch, err = storage.DecodeChange(data)
	return ch, err, nil
}

// ecEncodeSafe runs c.Encode() and reports a panic instead of crashing.
func ecEncodeSafe(c storage.Change) (enc []byte, panicked any) {
	defer func() { panicked = recover() }()
	return c.Encode(), nil
}

// ecDecode decodes data, which must succeed without panicking.
func ecDecode(t *testing.T, data []byte, what string) storage.Change {
	t.Helper()
	ch, err, pv := ecTry(data)
	if pv != nil {
		t.Fatalf("%s: DecodeChange panicked: %v", what, pv)
	}
	if err != nil {
		t.Fatalf("%s: DecodeChange of a valid encoding (%d bytes): %v", what, len(data), err)
	}
	return ch
}

// ecDecodeFails checks that DecodeChange(data) returns a *dberr.ExecError
// without panicking.
func ecDecodeFails(t *testing.T, data []byte, what string) {
	t.Helper()
	_, err, pv := ecTry(data)
	if pv != nil {
		t.Fatalf("%s: DecodeChange panicked: %v", what, pv)
	}
	heapWantErr[*dberr.ExecError](t, what+": DecodeChange", err)
}

// ecChangeOrExecError checks that DecodeChange(data) does not panic and
// returns either a Change of a valid kind (which must encode without
// panicking) or a *dberr.ExecError. It reports whether it decoded.
func ecChangeOrExecError(t *testing.T, data []byte, what string) bool {
	t.Helper()
	ch, err, pv := ecTry(data)
	if pv != nil {
		t.Fatalf("%s: DecodeChange panicked: %v", what, pv)
	}
	if err != nil {
		heapWantErr[*dberr.ExecError](t, what+": DecodeChange", err)
		return false
	}
	if !ecValidKind(ch.Kind()) {
		t.Fatalf("%s: DecodeChange returned a Change of kind %v, which isn't ChangeInsert, ChangeUpdate or ChangeDelete", what, ch.Kind())
	}
	if _, pv := ecEncodeSafe(ch); pv != nil {
		t.Fatalf("%s: Encode of the decoded Change panicked: %v", what, pv)
	}
	return true
}

// ecSameShape checks that got has want's Kind, RID, Data and Pages (in the
// same order).
func ecSameShape(t *testing.T, what string, got, want storage.Change) {
	t.Helper()
	if got.Kind() != want.Kind() || got.RID() != want.RID() || got.Data() != want.Data() {
		t.Fatalf("%s: decoded (kind %v, RID %v, Data %v), want (kind %v, RID %v, Data %v)",
			what, got.Kind(), got.RID(), got.Data(), want.Kind(), want.RID(), want.Data())
	}
	if gp, wp := got.Pages(), want.Pages(); !slices.Equal(gp, wp) {
		t.Fatalf("%s: decoded Pages() = %v, want %v", what, gp, wp)
	}
}

// ecPinnedIs checks that p has exactly n pages pinned.
func ecPinnedIs(t *testing.T, p *storage.Pool, n int, after string) {
	t.Helper()
	if got := p.Pinned(); got != n {
		t.Fatalf("after %s: Pinned = %d, want %d (unchanged)", after, got, n)
	}
}

// ecRoundTrip encodes ch twice (identical bytes), decodes a cap == len copy,
// checks the decoded Change's shape and that it encodes to the same bytes,
// and that Pinned on p is unchanged throughout. It returns the decoded
// Change and the encoding.
func ecRoundTrip(t *testing.T, p *storage.Pool, ch storage.Change, what string) (storage.Change, []byte) {
	t.Helper()
	pin := p.Pinned()
	enc := ch.Encode()
	ecPinnedIs(t, p, pin, what+": Encode")
	if len(enc) == 0 {
		t.Fatalf("%s: Encode returned no bytes", what)
	}
	want := ecOwned(enc)
	if again := ch.Encode(); !bytes.Equal(again, want) {
		t.Fatalf("%s: a second Encode of the same Change gave different bytes (%d vs %d bytes)", what, len(again), len(want))
	}
	ecPinnedIs(t, p, pin, what+": second Encode")
	d := ecDecode(t, ecOwned(want), what)
	ecPinnedIs(t, p, pin, what+": DecodeChange")
	ecSameShape(t, what, d, ch)
	if re := d.Encode(); !bytes.Equal(re, want) {
		t.Fatalf("%s: the decoded Change encodes to different bytes (%d vs %d bytes)", what, len(re), len(want))
	}
	ecPinnedIs(t, p, pin, what+": Encode of the decoded Change")
	return d, want
}

// ecPlanOne plans op on h in a batch of its own, commits, and returns the
// Change (not applied).
func ecPlanOne(t *testing.T, p *storage.Pool, h *storage.Heap, op cpOp) storage.Change {
	t.Helper()
	return apPlanAll(t, p, h, op)[0]
}

// --- the Change shapes the step names -----------------------------------------

type ecShape struct {
	name  string
	build func(t *testing.T, p *storage.Pool, h *storage.Heap)
	cols  []value.Kind
	op    func(t *testing.T) cpOp
	check func(t *testing.T, ch storage.Change) // that the plan has the shape
}

var (
	ecV1 = value.Text(ovBytes(71, fpMax(2)))
	ecV2 = value.Text(ovBytes(72, fpMin(1)))
)

// ecKeepBuild has rows 0..3 on page 0 with two spilled values each.
func ecKeepBuild(t *testing.T, p *storage.Pool, h *storage.Heap) {
	t.Helper()
	for i := 0; i < 4; i++ {
		heapInsert(t, p, h, ovIT2, []value.Value{value.Int(int64(i)), ecV1, ecV2})
	}
}

func ecRID(page, slot int) storage.RID {
	return storage.RID{Page: storage.PageID(page), Slot: storage.SlotID(slot)}
}

func ecWant(cond bool, t *testing.T, format string, args ...any) {
	t.Helper()
	if !cond {
		t.Fatalf("test bug: "+format, args...)
	}
}

func ecShapes() []ecShape {
	return []ecShape{
		{"insert", cpFwdBuild, heapIT,
			func(t *testing.T) cpOp { return cpIns(heapIT, heapTextRow(900, 40)) },
			func(t *testing.T, ch storage.Change) {
				ecWant(ch.Kind() == storage.ChangeInsert && ch.Data() == ch.RID() && len(ch.Pages()) == 0, t,
					"plain insert: kind %v, RID %v, Data %v, Pages %v", ch.Kind(), ch.RID(), ch.Data(), ch.Pages())
			}},
		{"insert spilling onto a new slotted page", apFull, heapIT,
			func(t *testing.T) cpOp { return cpIns(heapIT, apSpill(901, 2)) },
			func(t *testing.T, ch storage.Change) {
				ecWant(ch.RID().Page == 1 && len(ch.Pages()) == 3 && ch.Pages()[0] == 1, t,
					"spilled insert at %v with Pages %v", ch.RID(), ch.Pages())
			}},
		{"in-place update", cpFwdBuild, heapIT,
			func(t *testing.T) cpOp { return cpUpd(heapIT, ecRID(0, 3), heapTextRow(902, 100)) },
			func(t *testing.T, ch storage.Change) {
				ecWant(ch.Data() == ch.RID() && len(ch.Pages()) == 0, t, "update not in place: Data %v, Pages %v", ch.Data(), ch.Pages())
			}},
		{"forwarding update with a new chain", cpFwdBuild, heapIT,
			func(t *testing.T) cpOp { return cpUpd(heapIT, ecRID(0, 3), apSpill(903, 2)) },
			func(t *testing.T, ch storage.Change) {
				ecWant(ch.Data() != ch.RID() && len(ch.Pages()) >= 2, t,
					"update does not forward with a chain: Data %v, Pages %v", ch.Data(), ch.Pages())
			}},
		{"update returning home", cpFwdBuild, heapIT,
			func(t *testing.T) cpOp { return cpUpd(heapIT, cpFwd, updRow(t, 80, 65)) },
			func(t *testing.T, ch storage.Change) {
				ecWant(ch.Data() == cpFwd, t, "update does not return home: Data %v", ch.Data())
			}},
		{"update keeping an unchanged spilled value", ecKeepBuild, ovIT2,
			func(t *testing.T) cpOp {
				return cpUpd(ovIT2, ecRID(0, 1), []value.Value{value.Int(101), ecV1, value.Text(ovBytes(73, fpMax(1)))})
			},
			func(t *testing.T, ch storage.Change) {
				ecWant(ch.Kind() == storage.ChangeUpdate && len(ch.Pages()) == 1, t,
					"update keeping one value: Pages %v, want 1 new page", ch.Pages())
			}},
		{"update keeping every spilled value", ecKeepBuild, ovIT2,
			func(t *testing.T) cpOp {
				return cpUpd(ovIT2, ecRID(0, 2), []value.Value{value.Null(), ecV1, ecV2})
			},
			func(t *testing.T, ch storage.Change) {
				ecWant(len(ch.Pages()) == 0 && ch.Data() == ch.RID(), t,
					"update keeping both values: Pages %v, Data %v", ch.Pages(), ch.Data())
			}},
		{"delete of a plain row", cpFwdBuild, heapIT,
			func(t *testing.T) cpOp { return cpDel(ecRID(0, 2)) },
			func(t *testing.T, ch storage.Change) {
				ecWant(ch.Kind() == storage.ChangeDelete && ch.RID() == ecRID(0, 2), t, "delete: kind %v, RID %v", ch.Kind(), ch.RID())
			}},
		{"delete of a spilled row", cpSpillBuild(3), heapIT,
			func(t *testing.T) cpOp { return cpDel(cpSpilled) },
			func(t *testing.T, ch storage.Change) {
				ecWant(ch.Kind() == storage.ChangeDelete, t, "delete: kind %v", ch.Kind())
			}},
		{"delete of a forwarded spilled row", apFwdSpilled, heapIT,
			func(t *testing.T) cpOp { return cpDel(cpFwd) },
			func(t *testing.T, ch storage.Change) {
				ecWant(ch.Kind() == storage.ChangeDelete && ch.RID() == cpFwd, t, "delete: kind %v, RID %v", ch.Kind(), ch.RID())
			}},
	}
}

func ecShapeNamed(name string) ecShape {
	for _, s := range ecShapes() {
		if s.name == name {
			return s
		}
	}
	panic("test bug: no shape " + name)
}

// ecPlanShape builds a heap for s, plans and commits s's op, checks its
// shape, and returns the heap, the op and the Change (not applied).
func ecPlanShape(t *testing.T, s ecShape) (*storage.Pool, *storage.Heap, cpOp, storage.Change) {
	t.Helper()
	p, h := heapNew(t)
	s.build(t, p, h)
	op := s.op(t)
	ch := ecPlanOne(t, p, h, op)
	s.check(t, ch)
	return p, h, op, ch
}

// ecEncodingOf is the encoding of s's planned Change.
func ecEncodingOf(t *testing.T, s ecShape) []byte {
	t.Helper()
	p, _, _, ch := ecPlanShape(t, s)
	_, enc := ecRoundTrip(t, p, ch, s.name)
	return enc
}

// --- acceptance 1, 3 and 9: round trip ----------------------------------------

func TestChangeEncodeDecodeRoundTrip(t *testing.T) {
	for _, s := range ecShapes() {
		t.Run(s.name, func(t *testing.T) {
			p, _, _, ch := ecPlanShape(t, s)
			d, enc := ecRoundTrip(t, p, ch, s.name)
			// The decoded Change decodes and encodes stably again.
			d2, enc2 := ecRoundTrip(t, p, d, s.name+" (decoded)")
			ecSameShape(t, s.name+" (decoded twice)", d2, ch)
			if !bytes.Equal(enc2, enc) {
				t.Fatalf("%s: encoding of the decoded Change differs from the original", s.name)
			}
		})
	}
}

// The encodings of different Changes differ, so the bytes carry the Change.
func TestChangeEncodingsDiffer(t *testing.T) {
	seen := map[string]string{}
	for _, s := range ecShapes() {
		enc := string(ecEncodingOf(t, s))
		if other, ok := seen[enc]; ok {
			t.Fatalf("%q and %q encode to the same bytes", s.name, other)
		}
		seen[enc] = s.name
	}
}

// --- acceptance 2: decoded Changes apply like the originals ---------------------

// ecRun keeps three heaps built by the same calls: A plans and commits a
// batch and applies its Changes (decoded from their encoding when aDecoded,
// else the originals); T, if not nil, plans and commits the same batch and
// applies the original Changes; C never begins a batch and replays A's
// Changes decoded from their encoding (replay mode), sometimes after being
// reopened with OpenHeap. The reference is T if there is one, else A.
type ecRun struct {
	t          *testing.T
	pa, pt, pc *storage.Pool
	a, tw, c   *storage.Heap
	aDecoded   bool
	cols       []value.Kind
	rids       []storage.RID
	ridSet     map[storage.RID]bool
	reopened   int
	decoded    int
}

func ecNewRun(t *testing.T, build func(t *testing.T, p *storage.Pool, h *storage.Heap), cols []value.Kind, twin, reopen bool) *ecRun {
	t.Helper()
	pa, a, pc, c := bpTwinsOf(t, build)
	r := &ecRun{t: t, pa: pa, a: a, pc: pc, c: c, cols: cols, ridSet: map[storage.RID]bool{}}
	if twin {
		r.pt, r.tw = heapNew(t)
		build(t, r.pt, r.tw)
		r.aDecoded = true
	}
	if reopen {
		r.reopenC()
	}
	r.addRIDs(cpScanRIDs(t, pa, a, cols)...)
	return r
}

func (r *ecRun) addRIDs(rids ...storage.RID) {
	for _, rid := range rids {
		if !r.ridSet[rid] {
			r.ridSet[rid] = true
			r.rids = append(r.rids, rid)
		}
	}
}

func (r *ecRun) reopenC() {
	r.c = opOpen(r.t, r.pc, r.c.File())
	r.reopened++
}

func (r *ecRun) ref() (*storage.Pool, *storage.Heap) {
	if r.tw != nil {
		return r.pt, r.tw
	}
	return r.pa, r.a
}

// same checks that A and C agree with the reference.
func (r *ecRun) same(when string) {
	r.t.Helper()
	pr, hr := r.ref()
	if r.tw != nil {
		bpSameReads(r.t, r.pa, r.a, pr, hr, r.cols, r.rids, when+" (A, decoded Changes, vs twin T, original Changes)")
	}
	bpSameReads(r.t, r.pc, r.c, pr, hr, r.cols, r.rids, when+" (replay twin C, decoded Changes, vs the original Changes)")
}

// plan begins a batch on h, plans every op, and returns the results.
func ecPlanBatch(t *testing.T, p *storage.Pool, h *storage.Heap, ops []cpOp) (*storage.Batch, []apResult) {
	t.Helper()
	bt := bpBegin(t, p, h)
	res := make([]apResult, len(ops))
	for i, op := range ops {
		res[i].op = op
		res[i].ch, res[i].err = apPlan(bt, op)
		heapPinned0(t, p, "plan "+apShowOp(op))
	}
	return bt, res
}

// batch plans ops on A (and T), commits, and then for each successful plan
// in order: A applies its Change (decoded if aDecoded), T applies the
// original, and C replays the decoded one. With full, A and C are compared
// with the reference after every Apply; otherwise NumPages and the applied
// row are checked per Apply.
func (r *ecRun) batch(ops []cpOp, full bool) []apResult {
	t := r.t
	t.Helper()
	n0 := heapPages(t, r.pa, r.a)
	before := bpSnapshot(t, r.pa, r.a)
	ba, res := ecPlanBatch(t, r.pa, r.a, ops)
	var rest []apResult
	if r.tw != nil {
		var bt *storage.Batch
		bt, rest = ecPlanBatch(t, r.pt, r.tw, ops)
		apCommit(t, r.pt, bt, "batch on T")
	}
	apCommit(t, r.pa, ba, "batch on A")
	bpUnchanged(t, r.pa, r.a, before, "after Commit, before any Apply")
	grow := 0
	for i, x := range res {
		what := fmt.Sprintf("op #%d %s", i, apShowOp(x.op))
		if r.tw != nil {
			if opErrKind(rest[i].err) != opErrKind(x.err) {
				t.Fatalf("%s: plan error on A %s (%v), on T %s (%v)", what, opErrKind(x.err), x.err, opErrKind(rest[i].err), rest[i].err)
			}
		}
		if x.err != nil {
			continue
		}
		ch := x.ch
		d, _ := ecRoundTrip(t, r.pa, ch, what)
		r.decoded++
		if r.aDecoded {
			apApply(t, r.pa, r.a, d, what+": decoded Change on A")
		} else {
			apApply(t, r.pa, r.a, ch, what+": original Change on A")
		}
		apWantApplied(t, r.pa, r.a, x.op, ch, what+" on A")
		if r.tw != nil {
			bpSameChange(t, what+": T's plan vs A's", rest[i].ch, ch)
			apApply(t, r.pt, r.tw, rest[i].ch, what+": original Change on T")
		}
		apApply(t, r.pc, r.c, d, what+": decoded Change replayed on C")
		r.addRIDs(ch.RID(), ch.Data())
		if full {
			r.same(what + " after Apply")
		} else {
			pr, hr := r.ref()
			nr, na, nc := heapPages(t, pr, hr), heapPages(t, r.pa, r.a), heapPages(t, r.pc, r.c)
			if na != nr || nc != nr {
				t.Fatalf("%s: NumPages A %d, C %d, reference %d", what, na, nc, nr)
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
		t.Fatalf("after the batch: NumPages on A = %d, want %d + %d", n, n0, grow)
	}
	return res
}

// Each shape alone: A applies the decoded Change in statement mode, T the
// original, C replays the decoded one (fresh or reopened).
func TestChangeDecodedAppliesLikeOriginalEachShape(t *testing.T) {
	for _, s := range ecShapes() {
		for _, reopen := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, C reopened %v", s.name, reopen), func(t *testing.T) {
				r := ecNewRun(t, s.build, s.cols, true, reopen)
				res := r.batch([]cpOp{s.op(t)}, true)
				if res[0].err != nil {
					t.Fatalf("test bug: plan failed: %v", res[0].err)
				}
				s.check(t, res[0].ch)
				r.same("after the Change")
				// Later direct calls, which take free and new pages, go the
				// same way on all three (the decoded Change kept the
				// free-page list in step).
				live := cpScanRIDs(t, r.pt, r.tw, s.cols)
				ar := &apRun{t: t, pa: r.pa, a: r.a, pb: r.pt, b: r.tw, pc: r.pc, c: r.c, cols: s.cols, ridSet: map[storage.RID]bool{}}
				ar.addRIDs(r.rids...)
				row := func(i, k int) []value.Value {
					if slices.Equal(s.cols, ovIT2) {
						return apSpill3(i, k)
					}
					return apSpill(i, k)
				}
				ar.direct(cpIns(s.cols, row(950, 2)))
				ar.direct(cpIns(s.cols, row(951, 3)))
				ar.direct(cpUpd(s.cols, live[0], row(952, 1)))
				ar.direct(cpDel(live[len(live)-1]))
				ar.same("after later direct calls")
			})
		}
	}
}

// Whole batches (the step 18 scenarios): A applies decoded Changes, T the
// originals, C replays the decoded ones; compared after every Apply.
func TestChangeDecodedAppliesLikeOriginalBatches(t *testing.T) {
	for _, sc := range apScenarios() {
		for _, reopen := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, C reopened %v", sc.name, reopen), func(t *testing.T) {
				r := ecNewRun(t, sc.build, sc.cols, true, reopen)
				gen := &apRun{t: t, pb: r.pt, b: r.tw}
				r.batch(sc.ops(t, gen), true)
				if r.decoded == 0 {
					t.Fatalf("test bug: no plan succeeded")
				}
				r.same("after the batch")
			})
		}
	}
}

// --- acceptance 4: the bytes and the Change don't share memory --------------------

func TestChangeEncodeDecodeOwnTheirBytes(t *testing.T) {
	for _, s := range ecShapes() {
		t.Run(s.name, func(t *testing.T) {
			p, h, op, ch := ecPlanShape(t, s)
			enc := ch.Encode()
			want := ecOwned(enc)
			// The caller scribbles over the bytes Encode returned.
			for i := range enc {
				enc[i] ^= 0xFF
			}
			if again := ch.Encode(); !bytes.Equal(again, want) {
				t.Fatalf("after changing Encode's result, a second Encode gave different bytes")
			}
			for i := range enc {
				enc[i] = 0
			}
			if again := ch.Encode(); !bytes.Equal(again, want) {
				t.Fatalf("after zeroing Encode's result, a second Encode gave different bytes")
			}

			// The caller changes DecodeChange's input after decoding.
			in := ecOwned(want)
			d := ecDecode(t, in, s.name)
			for i := range in {
				in[i] ^= 0xFF
			}
			ecSameShape(t, s.name+": after changing the decoded input", d, ch)
			if re := d.Encode(); !bytes.Equal(re, want) {
				t.Fatalf("after changing DecodeChange's input, the decoded Change encodes differently")
			}

			// Both Changes still apply as planned: ch on h (statement mode),
			// d on a twin in replay mode; both match a twin making the call
			// directly.
			pb, b := heapNew(t)
			s.build(t, pb, b)
			if _, err := apDo(b, op); err != nil {
				t.Fatalf("direct %s: %v", apShowOp(op), err)
			}
			heapPinned0(t, pb, "direct call")
			apApply(t, p, h, ch, "the original Change after its bytes were changed")
			apWantApplied(t, p, h, op, ch, "A")
			pc, c := heapNew(t)
			s.build(t, pc, c)
			apApply(t, pc, c, d, "the decoded Change after its input was changed")
			apWantApplied(t, pc, c, op, ch, "C")
			rids := append(cpScanRIDs(t, pb, b, s.cols), ch.RID(), ch.Data())
			bpSameReads(t, p, h, pb, b, s.cols, rids, "A (original Change) vs direct twin")
			bpSameReads(t, pc, c, pb, b, s.cols, rids, "C (decoded Change) vs direct twin")
		})
	}
}

// --- acceptance 5: a 1 MiB value travels in the bytes ---------------------------

func TestChangeEncodeOneMiBValue(t *testing.T) {
	want := ovAllBytes(19, ovMiB)
	row := ovRow(1, want)
	pa, a, pc, c := bpTwinsOf(t, cpFwdBuild)
	op := cpIns(heapIT, row)
	ch := ecPlanOne(t, pa, a, op)
	d, enc := ecRoundTrip(t, pa, ch, "1 MiB insert")
	if least := ovMiB - storage.InlineTextSize; len(enc) < least {
		t.Fatalf("len(Encode()) = %d, want at least %d (the tail travels in the bytes)", len(enc), least)
	}
	apApply(t, pc, c, d, "decoded 1 MiB insert replayed on C")
	got := heapGet(t, pc, c, heapIT, ch.RID())
	if len(got) != 2 || got[1].Kind != value.KindText {
		t.Fatalf("Get(%v) on C = %s, want a TEXT in column 1", ch.RID(), heapShow(got))
	}
	if got[1].S != want {
		i := 0
		for i < len(got[1].S) && i < len(want) && got[1].S[i] == want[i] {
			i++
		}
		t.Fatalf("Get(%v) on C: TEXT of %d bytes differs from the %d-byte value at byte %d", ch.RID(), len(got[1].S), len(want), i)
	}
	heapWantRow(t, "Get on C", got, row)
	apApply(t, pa, a, ch, "original on A")
	bpSameReads(t, pc, c, pa, a, heapIT, append(cpScanRIDs(t, pa, a, heapIT), ch.RID()), "C vs A")
}

// --- acceptance 6: nil, every proper prefix, one trailing byte ---------------------

func TestDecodeChangeNil(t *testing.T) {
	ecDecodeFails(t, nil, "nil")
	ecDecodeFails(t, []byte{}, "empty")
}

func TestDecodeChangeEveryPrefixFails(t *testing.T) {
	for _, name := range []string{
		"insert",
		"insert spilling onto a new slotted page",
		"forwarding update with a new chain",
		"delete of a forwarded spilled row",
	} {
		t.Run(name, func(t *testing.T) {
			enc := ecEncodingOf(t, ecShapeNamed(name))
			for n := 0; n < len(enc); n++ {
				ecDecodeFails(t, ecOwned(enc[:n]), fmt.Sprintf("%s: prefix of %d of %d bytes", name, n, len(enc)))
			}
		})
	}
}

func TestDecodeChangeTrailingByteFails(t *testing.T) {
	for _, s := range ecShapes() {
		t.Run(s.name, func(t *testing.T) {
			enc := ecEncodingOf(t, s)
			for _, b := range []byte{0x00, 0x01, 0xFF} {
				in := append(ecOwned(enc), b)
				ecDecodeFails(t, ecOwned(in), fmt.Sprintf("%s plus trailing byte %#x", s.name, b))
			}
			// The valid encoding itself still decodes.
			ecDecode(t, ecOwned(enc), s.name)
		})
	}
}

// --- acceptance 7: the kind must be one of the three -------------------------------

// Wherever the kind is held, setting any single byte to any value must give
// either a *dberr.ExecError or a Change whose Kind is ChangeInsert,
// ChangeUpdate or ChangeDelete: an out-of-range kind byte never decodes. Small
// encodings try all 256 values at every position; ones carrying chain tails
// try a few values at every position.
func TestDecodeChangeRejectsUnknownKind(t *testing.T) {
	for _, s := range ecShapes() {
		t.Run(s.name, func(t *testing.T) {
			enc := ecEncodingOf(t, s)
			for i := range enc {
				var vals []byte
				if len(enc) <= 1024 {
					for v := 0; v < 256; v++ {
						vals = append(vals, byte(v))
					}
				} else {
					vals = []byte{0x00, 0x03, 0x04, 0x7F, 0x80, 0xFF, enc[i] ^ 0x01, enc[i] + 3}
				}
				for _, v := range vals {
					if v == enc[i] {
						continue
					}
					in := ecOwned(enc)
					in[i] = v
					ecChangeOrExecError(t, in, fmt.Sprintf("%s with byte %d of %d set to %#x", s.name, i, len(enc), v))
				}
			}
		})
	}
}

// --- acceptance 8: random input never panics ---------------------------------

func TestDecodeChangeRandomBytes(t *testing.T) {
	rng := rand.New(rand.NewSource(19))
	ok := 0
	for i := 0; i < 10000; i++ {
		in := make([]byte, rng.Intn(513))
		rng.Read(in)
		if ecChangeOrExecError(t, in, fmt.Sprintf("random string #%d (%d bytes)", i, len(in))) {
			ok++
		}
	}
	t.Logf("%d of 10000 random strings decoded", ok)
}

// Valid encodings with a few random bytes changed (lengths, counts and ids
// that point beyond the data) decode to a valid Change or a
// *dberr.ExecError, never a panic.
func TestDecodeChangeDamagedEncodings(t *testing.T) {
	rng := rand.New(rand.NewSource(1919))
	for _, s := range ecShapes() {
		t.Run(s.name, func(t *testing.T) {
			enc := ecEncodingOf(t, s)
			for i := 0; i < 300; i++ {
				in := ecOwned(enc)
				for k := 1 + rng.Intn(4); k > 0; k-- {
					// Bias toward the start, where lengths and counts are
					// likely, but reach every byte.
					j := rng.Intn(len(in))
					if rng.Intn(2) == 0 {
						j = rng.Intn(min(len(in), 64))
					}
					in[j] = byte(rng.Intn(256))
				}
				if rng.Intn(3) == 0 {
					in = ecOwned(in[:rng.Intn(len(in)+1)])
				}
				ecChangeOrExecError(t, in, fmt.Sprintf("%s damaged #%d", s.name, i))
			}
		})
	}
}

// --- acceptance 9: Pinned is unchanged ----------------------------------------

func TestChangeEncodeDecodeLeavePinnedUnchanged(t *testing.T) {
	s := ecShapeNamed("forwarding update with a new chain")
	p, h, _, ch := ecPlanShape(t, s)
	heapPinned0(t, p, "plan")
	for _, held := range []int{0, 1, 2} {
		var hds []*storage.Handle
		for i := 0; i < held; i++ {
			hd, err := p.Fetch(h.File(), storage.PageID(i))
			if err != nil {
				t.Fatalf("test bug: Fetch(%d): %v", i, err)
			}
			hds = append(hds, hd)
		}
		what := fmt.Sprintf("with %d pages pinned", held)
		ecPinnedIs(t, p, held, what+": Fetch")
		enc := ch.Encode()
		ecPinnedIs(t, p, held, what+": Encode")
		d := ecDecode(t, ecOwned(enc), what)
		ecPinnedIs(t, p, held, what+": DecodeChange")
		_ = d.Encode()
		ecPinnedIs(t, p, held, what+": Encode of the decoded Change")
		ecDecodeFails(t, ecOwned(enc[:len(enc)-1]), what+": prefix")
		ecPinnedIs(t, p, held, what+": failed DecodeChange")
		for _, hd := range hds {
			hd.Release()
		}
		heapPinned0(t, p, what+": released")
	}
}

// --- acceptance 10: seeded random run, C replays decoded Changes -----------------

func ecRandomRun(t *testing.T, seed int64, ops int) {
	rng := rand.New(rand.NewSource(seed))
	r := ecNewRun(t, bpNoBuild, ovIT2, false, false)
	var live []storage.RID
	batches, aborted, failed, upd, del, ins, done := 0, 0, 0, 0, 0, 0, 0
	for done < ops {
		n := 1 + rng.Intn(50)
		gen := apGen(t, rng, r.pa, r.a, live, nil, false, n, done)
		done += n
		if rng.Intn(10) == 0 {
			before := bpSnapshot(t, r.pa, r.a)
			bt, _ := ecPlanBatch(t, r.pa, r.a, gen)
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
			switch x.op.kind {
			case storage.ChangeInsert:
				ins++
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
	if done < 2000 || batches < 30 || aborted < 2 || r.reopened < 6 || ins < 300 || upd < 250 || del < 150 || failed < 15 {
		t.Fatalf("test bug: %d calls, %d batches, %d aborted, %d reopens, %d inserts, %d updates, %d deletes, %d failed plans",
			done, batches, aborted, r.reopened, ins, upd, del, failed)
	}
}

func TestChangeDecodedReplayRandom(t *testing.T) {
	for _, seed := range []int64{19, 1919} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel() // each run has its own pools
			ecRandomRun(t, seed, 2000)
		})
	}
}
