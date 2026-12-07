package wal_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
	"lusql/internal/wal"
)

// Step 29: the in-memory statement log (D-09, D-28, D-46).
//
// The log is idle (no records), open (records appended, not committed) or
// committed (after Commit, until Truncate). Every call the step doesn't allow
// in the current state must return a *dberr.ExecError and change nothing, so
// each such test checks the error kind and then the state, by what later
// calls do:
//   - idle:      Truncate returns nil (it errors when open), Committed errors
//   - open:      Truncate errors, Committed errors, Commit's cursor has the records
//   - committed: Committed's cursor has the records, Append errors
//
// Every Data handed to Append has cap == len and no zero bytes, so a log that
// keeps a slice it was given, or slices past its end, is caught.

// --- helpers ----------------------------------------------------------------

// wlData is a fresh slice of n bytes with cap == len, none of them zero, that
// differs for each seed.
func wlData(seed, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(1 + (seed*31+i*7)%255)
	}
	return b
}

func wlRec(f storage.FileID, data []byte) wal.Record {
	return wal.Record{File: f, Data: data}
}

// wlRecs returns n records with distinct files and data. The test keeps its
// own copies to compare against, so a log that aliases them is caught.
func wlRecs(n, seed int) []wal.Record {
	out := make([]wal.Record, n)
	for i := range out {
		out[i] = wlRec(storage.FileID(seed*1000+i), wlData(seed*1000+i, 1+(i*13)%40))
	}
	return out
}

// wlClone deep-copies records.
func wlClone(rs []wal.Record) []wal.Record {
	out := make([]wal.Record, len(rs))
	for i, r := range rs {
		out[i] = wal.Record{File: r.File, Data: bytes.Clone(r.Data)}
	}
	return out
}

func wlWantExec(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: got nil error, want *dberr.ExecError", what)
	}
	var e *dberr.ExecError
	if !errors.As(err, &e) {
		t.Fatalf("%s: got %T (%v), want *dberr.ExecError", what, err, err)
	}
}

func wlOK(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: unexpected error: %v", what, err)
	}
}

func wlAppendAll(t *testing.T, l *wal.Log, rs []wal.Record) {
	t.Helper()
	for i, r := range rs {
		wlOK(t, fmt.Sprintf("Append #%d", i), l.Append(r))
	}
}

// wlCursor returns a cursor from Committed(), which must succeed.
func wlCursor(t *testing.T, l *wal.Log, what string) *wal.Cursor {
	t.Helper()
	c, err := l.Committed()
	wlOK(t, what+": Committed()", err)
	if c == nil {
		t.Fatalf("%s: Committed() returned a nil cursor and nil error", what)
	}
	return c
}

// wlDrain reads c to its end, then checks that Next keeps returning
// ok == false with a nil error.
func wlDrain(t *testing.T, c *wal.Cursor, what string) []wal.Record {
	t.Helper()
	var out []wal.Record
	for {
		r, ok, err := c.Next()
		wlOK(t, fmt.Sprintf("%s: Next #%d", what, len(out)), err)
		if !ok {
			break
		}
		out = append(out, r)
		if len(out) > 1_000_000 {
			t.Fatalf("%s: cursor never ends", what)
		}
	}
	for i := range 3 {
		r, ok, err := c.Next()
		wlOK(t, fmt.Sprintf("%s: Next %d after the end", what, i+1), err)
		if ok {
			t.Fatalf("%s: Next %d after the end returned ok == true (record file %d, %d bytes)", what, i+1, r.File, len(r.Data))
		}
	}
	return out
}

func wlSame(t *testing.T, what string, got, want []wal.Record) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: cursor returned %d records, want %d", what, len(got), len(want))
	}
	for i := range want {
		if got[i].File != want[i].File {
			t.Fatalf("%s: record #%d has File %d, want %d", what, i, got[i].File, want[i].File)
		}
		if !bytes.Equal(got[i].Data, want[i].Data) {
			t.Fatalf("%s: record #%d Data differs (got %d bytes, want %d)", what, i, len(got[i].Data), len(want[i].Data))
		}
	}
}

// wlCommitted checks that Committed() gives exactly want, from a new cursor.
func wlCommitted(t *testing.T, l *wal.Log, what string, want []wal.Record) {
	t.Helper()
	wlSame(t, what, wlDrain(t, wlCursor(t, l, what), what), want)
}

// wlIsIdle checks the log is idle by a call that ends idle either way:
// Truncate is allowed only when idle or committed, and Committed() errors
// when idle, so together they tell idle from open and committed. The log is
// idle afterwards.
func wlIsIdle(t *testing.T, l *wal.Log, what string) {
	t.Helper()
	_, err := l.Committed()
	wlWantExec(t, what+": Committed() on a log that should be idle", err)
	wlOK(t, what+": Truncate on a log that should be idle", l.Truncate())
}

// wlCycle runs Append(rs...), Commit, checks the cursor, then Truncate.
func wlCycle(t *testing.T, l *wal.Log, what string, rs []wal.Record) {
	t.Helper()
	want := wlClone(rs)
	wlAppendAll(t, l, rs)
	wlOK(t, what+": Commit", l.Commit())
	wlCommitted(t, l, what, want)
	wlOK(t, what+": Truncate", l.Truncate())
}

// --- acceptance 1: append, commit, read back in order -------------------------

func TestAppendCommitReadsInOrder(t *testing.T) {
	for _, n := range []int{1, 2, 3, 17} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			l := wal.NewMem()
			rs := wlRecs(n, n)
			want := wlClone(rs)
			wlAppendAll(t, l, rs)
			wlOK(t, "Commit", l.Commit())
			wlCommitted(t, l, "after Commit", want)
		})
	}
}

func TestRecordFileKeptPerRecord(t *testing.T) {
	// Files repeat and go down as well as up: the log keeps each record's own
	// File, in Append order, never sorted or grouped.
	files := []storage.FileID{5, 0, 5, 4294967295, 2, 0}
	l := wal.NewMem()
	var rs []wal.Record
	for i, f := range files {
		rs = append(rs, wlRec(f, wlData(i, 3)))
	}
	want := wlClone(rs)
	wlAppendAll(t, l, rs)
	wlOK(t, "Commit", l.Commit())
	wlCommitted(t, l, "mixed files", want)
}

func TestSameDataDifferentRecords(t *testing.T) {
	// Identical records are kept as separate records.
	l := wal.NewMem()
	rs := []wal.Record{wlRec(1, []byte{9}), wlRec(1, []byte{9}), wlRec(1, []byte{9})}
	want := wlClone(rs)
	wlAppendAll(t, l, rs)
	wlOK(t, "Commit", l.Commit())
	wlCommitted(t, l, "duplicates", want)
}

// --- acceptance 2: committing nothing ----------------------------------------

func TestCommitIdleLog(t *testing.T) {
	l := wal.NewMem()
	wlOK(t, "Commit on an idle log", l.Commit())
	c := wlCursor(t, l, "after an empty Commit")
	r, ok, err := c.Next()
	wlOK(t, "Next", err)
	if ok {
		t.Fatalf("Next on an empty commit returned ok == true (file %d, %d bytes)", r.File, len(r.Data))
	}
	wlDrain(t, c, "empty commit")
	// The log is committed now, not idle: Append is refused until Truncate.
	wlWantExec(t, "Append after an empty Commit", l.Append(wlRec(1, wlData(1, 4))))
	wlCommitted(t, l, "empty commit after refused Append", nil)
	wlOK(t, "Truncate after an empty Commit", l.Truncate())
	wlIsIdle(t, l, "after Truncate")
}

// --- acceptance 3: Discard ----------------------------------------------------

func TestDiscardOpenLog(t *testing.T) {
	l := wal.NewMem()
	wlAppendAll(t, l, wlRecs(4, 1))
	wlOK(t, "Discard on an open log", l.Discard())
	_, err := l.Committed()
	wlWantExec(t, "Committed() after Discard", err)

	r2 := wlRec(77, wlData(77, 9))
	want := wlClone([]wal.Record{r2})
	wlOK(t, "Append r'", l.Append(r2))
	wlOK(t, "Commit", l.Commit())
	wlCommitted(t, l, "after Discard, Append r', Commit", want)
}

func TestDiscardMakesIdle(t *testing.T) {
	l := wal.NewMem()
	wlAppendAll(t, l, wlRecs(2, 2))
	wlOK(t, "Discard", l.Discard())
	// Idle again: Truncate is allowed (it isn't on an open log).
	wlIsIdle(t, l, "after Discard")

	l = wal.NewMem()
	wlAppendAll(t, l, wlRecs(2, 3))
	wlOK(t, "Discard", l.Discard())
	wlOK(t, "Commit after Discard", l.Commit())
	wlCommitted(t, l, "Commit right after Discard", nil)
}

func TestDiscardIdleLog(t *testing.T) {
	l := wal.NewMem()
	wlOK(t, "Discard on a new log", l.Discard())
	wlOK(t, "second Discard", l.Discard())
	wlIsIdle(t, l, "after Discard on an idle log")

	// Idle after a full cycle too.
	l = wal.NewMem()
	wlCycle(t, l, "cycle 1", wlRecs(3, 4))
	wlOK(t, "Discard after Truncate", l.Discard())
	wlIsIdle(t, l, "Discard after Truncate")
	wlCycle(t, l, "cycle 2", wlRecs(2, 5))
}

func TestDiscardTwiceThenCycle(t *testing.T) {
	l := wal.NewMem()
	wlAppendAll(t, l, wlRecs(3, 6))
	wlOK(t, "Discard", l.Discard())
	wlOK(t, "Discard again", l.Discard())
	rs := wlRecs(2, 7)
	want := wlClone(rs)
	wlAppendAll(t, l, rs)
	wlOK(t, "Commit", l.Commit())
	wlCommitted(t, l, "after two Discards", want)
}

// --- acceptance 4: Truncate ---------------------------------------------------

func TestTruncateCommittedLog(t *testing.T) {
	l := wal.NewMem()
	wlAppendAll(t, l, wlRecs(5, 8))
	wlOK(t, "Commit", l.Commit())
	wlOK(t, "Truncate on a committed log", l.Truncate())
	_, err := l.Committed()
	wlWantExec(t, "Committed() after Truncate", err)

	rs := wlRecs(2, 9)
	want := wlClone(rs)
	wlAppendAll(t, l, rs)
	wlOK(t, "Commit", l.Commit())
	wlCommitted(t, l, "next cycle", want)
}

func TestTruncateIdleLog(t *testing.T) {
	l := wal.NewMem()
	wlOK(t, "Truncate on a new log", l.Truncate())
	wlOK(t, "Truncate again", l.Truncate())
	wlIsIdle(t, l, "after Truncate on an idle log")
	wlCycle(t, l, "cycle after idle Truncates", wlRecs(3, 10))
}

func TestManyCyclesShowOnlyOwnRecords(t *testing.T) {
	l := wal.NewMem()
	for i := range 6 {
		// Cycles of different sizes, including an empty one, so neither a
		// leftover tail nor a leftover head can pass.
		n := []int{5, 1, 0, 3, 7, 2}[i]
		wlCycle(t, l, fmt.Sprintf("cycle %d", i), wlRecs(n, 20+i))
		wlIsIdle(t, l, fmt.Sprintf("after cycle %d", i))
	}
}

func TestTruncateEmptyCommit(t *testing.T) {
	l := wal.NewMem()
	wlOK(t, "Commit", l.Commit())
	wlOK(t, "Truncate", l.Truncate())
	_, err := l.Committed()
	wlWantExec(t, "Committed() after Truncate", err)
	wlCycle(t, l, "next cycle", wlRecs(2, 30))
}

// --- acceptance 5: a committed log refuses Append, Commit, Discard ------------

func TestCommittedLogRefusesChanges(t *testing.T) {
	l := wal.NewMem()
	rs := wlRecs(3, 40)
	want := wlClone(rs)
	wlAppendAll(t, l, rs)
	wlOK(t, "Commit", l.Commit())

	wlWantExec(t, "Append on a committed log", l.Append(wlRec(99, wlData(99, 5))))
	wlCommitted(t, l, "after refused Append", want)
	wlWantExec(t, "Commit on a committed log", l.Commit())
	wlCommitted(t, l, "after refused Commit", want)
	wlWantExec(t, "Discard on a committed log", l.Discard())
	wlCommitted(t, l, "after refused Discard", want)

	// Still committed (not idle, not open): Append still refused, Truncate
	// works and leads to a clean cycle.
	wlWantExec(t, "Append again", l.Append(wlRec(98, wlData(98, 5))))
	wlCommitted(t, l, "after second refused Append", want)
	wlOK(t, "Truncate", l.Truncate())
	wlCycle(t, l, "next cycle", wlRecs(1, 41))
}

func TestCommittedLogRefusesEachAlone(t *testing.T) {
	// Each refused call on its own, then the records and a clean Truncate.
	calls := map[string]func(l *wal.Log) error{
		"Append":       func(l *wal.Log) error { return l.Append(wlRec(7, wlData(7, 2))) },
		"Append empty": func(l *wal.Log) error { return l.Append(wlRec(7, nil)) },
		"Commit":       func(l *wal.Log) error { return l.Commit() },
		"Discard":      func(l *wal.Log) error { return l.Discard() },
	}
	for name, call := range calls {
		for _, n := range []int{0, 2} {
			t.Run(fmt.Sprintf("%s/%d", name, n), func(t *testing.T) {
				l := wal.NewMem()
				rs := wlRecs(n, 50+n)
				want := wlClone(rs)
				wlAppendAll(t, l, rs)
				wlOK(t, "Commit", l.Commit())
				wlWantExec(t, name+" on a committed log", call(l))
				wlCommitted(t, l, "after refused "+name, want)
				wlOK(t, "Truncate", l.Truncate())
				wlIsIdle(t, l, "after Truncate")
			})
		}
	}
}

// --- acceptance 6: Committed() before commit, Truncate on an open log ---------

func TestCommittedOnIdleOrOpenLog(t *testing.T) {
	l := wal.NewMem()
	_, err := l.Committed()
	wlWantExec(t, "Committed() on a new log", err)
	// Still idle.
	wlIsIdle(t, l, "after refused Committed()")

	rs := wlRecs(3, 60)
	want := wlClone(rs)
	wlAppendAll(t, l, rs[:2])
	_, err = l.Committed()
	wlWantExec(t, "Committed() on an open log", err)
	// Still open: more appends go on the end.
	wlOK(t, "Append after refused Committed()", l.Append(rs[2]))
	wlOK(t, "Commit", l.Commit())
	wlCommitted(t, l, "after refused Committed()", want)
}

func TestTruncateOpenLog(t *testing.T) {
	l := wal.NewMem()
	rs := wlRecs(4, 70)
	want := wlClone(rs)
	wlAppendAll(t, l, rs[:3])
	wlWantExec(t, "Truncate on an open log", l.Truncate())
	wlWantExec(t, "Truncate on an open log again", l.Truncate())
	_, err := l.Committed()
	wlWantExec(t, "Committed() after refused Truncate", err)
	wlOK(t, "Append after refused Truncate", l.Append(rs[3]))
	wlOK(t, "Commit", l.Commit())
	wlCommitted(t, l, "after refused Truncate", want)
}

func TestTruncateOpenLogOneRecord(t *testing.T) {
	l := wal.NewMem()
	r := wlRec(3, []byte{0xFF})
	want := wlClone([]wal.Record{r})
	wlOK(t, "Append", l.Append(r))
	wlWantExec(t, "Truncate on an open log", l.Truncate())
	wlOK(t, "Commit", l.Commit())
	wlCommitted(t, l, "one record", want)
}

func TestTruncateAfterDiscardThenAppend(t *testing.T) {
	// Open again after Discard: Truncate is refused once more.
	l := wal.NewMem()
	wlAppendAll(t, l, wlRecs(2, 80))
	wlOK(t, "Discard", l.Discard())
	r := wlRec(1, wlData(81, 6))
	want := wlClone([]wal.Record{r})
	wlOK(t, "Append", l.Append(r))
	wlWantExec(t, "Truncate on a reopened log", l.Truncate())
	wlOK(t, "Commit", l.Commit())
	wlCommitted(t, l, "reopened", want)
}

func TestTruncateOpenAfterCycle(t *testing.T) {
	l := wal.NewMem()
	wlCycle(t, l, "cycle 1", wlRecs(2, 90))
	rs := wlRecs(2, 91)
	want := wlClone(rs)
	wlAppendAll(t, l, rs)
	wlWantExec(t, "Truncate on an open log after a cycle", l.Truncate())
	wlOK(t, "Commit", l.Commit())
	wlCommitted(t, l, "cycle 2", want)
}

// --- acceptance 7: empty Data -------------------------------------------------

func TestAppendEmptyDataOnIdleLog(t *testing.T) {
	for name, data := range map[string][]byte{"nil": nil, "empty": {}, "empty with spare cap": make([]byte, 0, 8)} {
		t.Run(name, func(t *testing.T) {
			l := wal.NewMem()
			wlWantExec(t, "Append of "+name+" Data", l.Append(wlRec(4, data)))
			// Still idle.
			wlIsIdle(t, l, "after refused Append")

			l = wal.NewMem()
			wlWantExec(t, "Append of "+name+" Data", l.Append(wlRec(4, data)))
			wlOK(t, "Commit", l.Commit())
			wlCommitted(t, l, "Commit after refused Append", nil)
		})
	}
}

func TestAppendEmptyDataOnOpenLog(t *testing.T) {
	for name, data := range map[string][]byte{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			l := wal.NewMem()
			rs := wlRecs(3, 100)
			want := wlClone(rs)
			wlOK(t, "Append r1", l.Append(rs[0]))
			wlWantExec(t, "Append of "+name+" Data", l.Append(wlRec(4, data)))
			wlOK(t, "Append r2", l.Append(rs[1]))
			wlWantExec(t, "Append of "+name+" Data again", l.Append(wlRec(5, data)))
			wlOK(t, "Append r3", l.Append(rs[2]))
			wlOK(t, "Commit", l.Commit())
			wlCommitted(t, l, "refused empties skipped", want)
		})
	}
}

func TestAppendEmptyDataAfterCycle(t *testing.T) {
	l := wal.NewMem()
	wlCycle(t, l, "cycle 1", wlRecs(2, 110))
	wlWantExec(t, "Append of nil Data", l.Append(wlRec(0, nil)))
	wlIsIdle(t, l, "after refused Append")
}

func TestAppendOneByteData(t *testing.T) {
	// One byte is the smallest Data allowed, including a zero byte.
	l := wal.NewMem()
	rs := []wal.Record{wlRec(0, []byte{0}), wlRec(1, []byte{0xFF}), wlRec(2, []byte{0x01})}
	want := wlClone(rs)
	wlAppendAll(t, l, rs)
	wlOK(t, "Commit", l.Commit())
	wlCommitted(t, l, "one-byte records", want)
}

// --- acceptance 8: copies -------------------------------------------------------

func TestAppendCopiesData(t *testing.T) {
	l := wal.NewMem()
	// One buffer reused for every Append, the way a caller encoding into a
	// scratch buffer would.
	buf := make([]byte, 6)
	var want []wal.Record
	for i := range 4 {
		for j := range buf {
			buf[j] = byte(0x10*(i+1) + j)
		}
		wlOK(t, fmt.Sprintf("Append #%d", i), l.Append(wlRec(storage.FileID(i), buf)))
		want = append(want, wal.Record{File: storage.FileID(i), Data: bytes.Clone(buf)})
	}
	for j := range buf {
		buf[j] = 0xEE
	}
	wlOK(t, "Commit", l.Commit())
	for j := range buf {
		buf[j] = 0xDD
	}
	wlCommitted(t, l, "buffer reused and changed", want)
}

func TestAppendCopiesDataNotSpareCapacity(t *testing.T) {
	// Data with spare capacity: a log that keeps the slice sees later
	// appends to the caller's array.
	l := wal.NewMem()
	backing := make([]byte, 4, 64)
	copy(backing, []byte{1, 2, 3, 4})
	wlOK(t, "Append", l.Append(wlRec(1, backing)))
	_ = append(backing, 0xAA, 0xBB)
	backing[0] = 0xCC
	wlOK(t, "Commit", l.Commit())
	wlCommitted(t, l, "spare capacity", []wal.Record{wlRec(1, []byte{1, 2, 3, 4})})
}

func TestNextCopiesData(t *testing.T) {
	l := wal.NewMem()
	rs := wlRecs(3, 120)
	want := wlClone(rs)
	wlAppendAll(t, l, rs)
	wlOK(t, "Commit", l.Commit())

	c := wlCursor(t, l, "first cursor")
	got := wlDrain(t, c, "first cursor")
	wlSame(t, "first cursor", got, want)
	for _, r := range got {
		for j := range r.Data {
			r.Data[j] ^= 0xFF
		}
		// Growing into spare capacity must not reach the log either.
		_ = append(r.Data, 0xAB, 0xCD)
	}
	wlCommitted(t, l, "after changing Next's Data", want)
	wlCommitted(t, l, "and again", want)
}

func TestNextCopiesDataMidCursor(t *testing.T) {
	// A change to one Next's Data reaches neither the rest of this cursor
	// nor another cursor.
	l := wal.NewMem()
	rs := []wal.Record{wlRec(1, wlData(1, 8)), wlRec(1, wlData(1, 8))}
	want := wlClone(rs)
	wlAppendAll(t, l, rs)
	wlOK(t, "Commit", l.Commit())
	c := wlCursor(t, l, "cursor")
	r, ok, err := c.Next()
	wlOK(t, "Next", err)
	if !ok {
		t.Fatal("Next returned ok == false on a log with 2 records")
	}
	for j := range r.Data {
		r.Data[j] = 0
	}
	r2, ok, err := c.Next()
	wlOK(t, "Next", err)
	if !ok || !bytes.Equal(r2.Data, want[1].Data) {
		t.Fatalf("second record after changing the first: ok %v, Data %v, want %v", ok, r2.Data, want[1].Data)
	}
	wlCommitted(t, l, "new cursor", want)
}

// --- acceptance 9: cursors ------------------------------------------------------

func TestTwoCursorsIndependent(t *testing.T) {
	l := wal.NewMem()
	rs := wlRecs(5, 130)
	want := wlClone(rs)
	wlAppendAll(t, l, rs)
	wlOK(t, "Commit", l.Commit())

	a := wlCursor(t, l, "cursor a")
	b := wlCursor(t, l, "cursor b")
	var ga, gb []wal.Record
	// Interleave unevenly: a takes two, b one, ...
	for len(ga) < len(want) || len(gb) < len(want) {
		for range 2 {
			if len(ga) < len(want) {
				r, ok, err := a.Next()
				wlOK(t, "a.Next", err)
				if !ok {
					t.Fatalf("cursor a ended after %d records, want %d", len(ga), len(want))
				}
				ga = append(ga, r)
			}
		}
		if len(gb) < len(want) {
			r, ok, err := b.Next()
			wlOK(t, "b.Next", err)
			if !ok {
				t.Fatalf("cursor b ended after %d records, want %d", len(gb), len(want))
			}
			gb = append(gb, r)
		}
	}
	ga = append(ga, wlDrain(t, a, "cursor a tail")...)
	gb = append(gb, wlDrain(t, b, "cursor b tail")...)
	wlSame(t, "cursor a", ga, want)
	wlSame(t, "cursor b", gb, want)
	// A third cursor after both are done starts from the first record.
	wlCommitted(t, l, "cursor c", want)
}

func TestCursorAfterDrainedCursor(t *testing.T) {
	l := wal.NewMem()
	rs := wlRecs(3, 135)
	want := wlClone(rs)
	wlAppendAll(t, l, rs)
	wlOK(t, "Commit", l.Commit())
	a := wlCursor(t, l, "a")
	wlSame(t, "a", wlDrain(t, a, "a"), want)
	b := wlCursor(t, l, "b")
	wlSame(t, "b", wlDrain(t, b, "b"), want)
}

// wlNextFails checks c.Next returns a *dberr.ExecError, and keeps doing so.
func wlNextFails(t *testing.T, c *wal.Cursor, what string) {
	t.Helper()
	for i := range 2 {
		r, ok, err := c.Next()
		if err == nil {
			t.Fatalf("%s: Next #%d on a stale cursor returned nil error (ok %v, file %d, %d bytes)", what, i, ok, r.File, len(r.Data))
		}
		wlWantExec(t, what, err)
		if ok {
			t.Fatalf("%s: Next on a stale cursor returned ok == true with an error", what)
		}
	}
}

func TestStaleCursorAfterTruncate(t *testing.T) {
	cases := []struct {
		name string
		read int // records read from the cursor before Truncate
	}{
		{"unread", 0},
		{"part read", 2},
		{"fully read", 4},
		{"read past end", 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := wal.NewMem()
			wlAppendAll(t, l, wlRecs(4, 140))
			wlOK(t, "Commit", l.Commit())
			c := wlCursor(t, l, "old")
			for i := range tc.read {
				_, _, err := c.Next()
				wlOK(t, fmt.Sprintf("Next #%d", i), err)
			}
			wlOK(t, "Truncate", l.Truncate())
			wlNextFails(t, c, "after Truncate")

			// Open the next statement: the old cursor still fails.
			rs := wlRecs(6, 141)
			want := wlClone(rs)
			wlAppendAll(t, l, rs)
			wlNextFails(t, c, "while the next statement is open")
			wlOK(t, "Commit", l.Commit())
			wlNextFails(t, c, "after the next statement committed")
			wlCommitted(t, l, "new cursor", want)
			wlNextFails(t, c, "after a new cursor read")
		})
	}
}

func TestStaleCursorSameShapeNextStatement(t *testing.T) {
	// The next statement has the same number of records and the same files
	// as the old one, so only invalidation, not a length or bounds check,
	// keeps the old cursor from reading it.
	l := wal.NewMem()
	old := []wal.Record{wlRec(1, wlData(1, 4)), wlRec(1, wlData(2, 4))}
	wlAppendAll(t, l, old)
	wlOK(t, "Commit", l.Commit())
	c := wlCursor(t, l, "old")
	_, _, err := c.Next()
	wlOK(t, "Next", err)
	wlOK(t, "Truncate", l.Truncate())
	wlAppendAll(t, l, []wal.Record{wlRec(1, wlData(3, 4)), wlRec(1, wlData(4, 4))})
	wlOK(t, "Commit", l.Commit())
	wlNextFails(t, c, "stale cursor")
}

func TestStaleCursorEmptyCommit(t *testing.T) {
	l := wal.NewMem()
	wlOK(t, "Commit", l.Commit())
	c := wlCursor(t, l, "old")
	wlOK(t, "Truncate", l.Truncate())
	wlNextFails(t, c, "after Truncate")
	wlAppendAll(t, l, wlRecs(2, 150))
	wlOK(t, "Commit", l.Commit())
	wlNextFails(t, c, "after the next commit")
}

func TestStaleCursorsAcrossCycles(t *testing.T) {
	// Cursors from every earlier cycle stay invalid; the current one works.
	l := wal.NewMem()
	var stale []*wal.Cursor
	for i := range 4 {
		rs := wlRecs(3, 160+i)
		want := wlClone(rs)
		wlAppendAll(t, l, rs)
		wlOK(t, "Commit", l.Commit())
		for j, c := range stale {
			wlNextFails(t, c, fmt.Sprintf("cycle %d, cursor from cycle %d", i, j))
		}
		c := wlCursor(t, l, "current")
		wlSame(t, fmt.Sprintf("cycle %d", i), wlDrain(t, c, "current"), want)
		stale = append(stale, c)
		wlOK(t, "Truncate", l.Truncate())
	}
}

func TestCursorSurvivesRefusedCalls(t *testing.T) {
	// Refused calls change nothing, so a cursor taken before them is still
	// valid and reads every record.
	l := wal.NewMem()
	rs := wlRecs(3, 170)
	want := wlClone(rs)
	wlAppendAll(t, l, rs)
	wlOK(t, "Commit", l.Commit())
	c := wlCursor(t, l, "cursor")
	r, ok, err := c.Next()
	wlOK(t, "Next", err)
	if !ok {
		t.Fatal("Next returned ok == false")
	}
	wlWantExec(t, "Append", l.Append(wlRec(9, wlData(9, 3))))
	wlWantExec(t, "Commit", l.Commit())
	wlWantExec(t, "Discard", l.Discard())
	rest := wlDrain(t, c, "cursor after refused calls")
	wlSame(t, "cursor", append([]wal.Record{r}, rest...), want)
}

func TestLogsAreIndependent(t *testing.T) {
	a, b := wal.NewMem(), wal.NewMem()
	ra := wlRecs(2, 180)
	wantA := wlClone(ra)
	wlAppendAll(t, a, ra)
	wlOK(t, "a.Commit", a.Commit())
	wlIsIdle(t, b, "b while a is committed")
	rb := wlRecs(3, 181)
	wantB := wlClone(rb)
	wlAppendAll(t, b, rb)
	wlOK(t, "b.Commit", b.Commit())
	wlCommitted(t, a, "a", wantA)
	wlCommitted(t, b, "b", wantB)
	ca := wlCursor(t, a, "a")
	wlOK(t, "b.Truncate", b.Truncate())
	wlSame(t, "a after b.Truncate", wlDrain(t, ca, "a"), wantA)
}

// --- acceptance 10: volume and Change bytes ----------------------------------

func TestTenThousandRecordsOneMiB(t *testing.T) {
	const n = 10000
	const big = 5000
	l := wal.NewMem()
	var sums [][]byte
	for i := range n {
		size := 1 + i%61
		if i == big {
			size = 1 << 20
		}
		d := wlData(i, size)
		sums = append(sums, bytes.Clone(d))
		wlOK(t, fmt.Sprintf("Append #%d", i), l.Append(wlRec(storage.FileID(i%7), d)))
		// The caller reuses nothing here, but scribbles over what it gave.
		for j := range d {
			d[j] = 0
		}
	}
	wlOK(t, "Commit", l.Commit())
	c := wlCursor(t, l, "cursor")
	for i := range n {
		r, ok, err := c.Next()
		wlOK(t, fmt.Sprintf("Next #%d", i), err)
		if !ok {
			t.Fatalf("cursor ended after %d records, want %d", i, n)
		}
		if r.File != storage.FileID(i%7) {
			t.Fatalf("record #%d has File %d, want %d", i, r.File, i%7)
		}
		if !bytes.Equal(r.Data, sums[i]) {
			t.Fatalf("record #%d: Data differs (got %d bytes, want %d)", i, len(r.Data), len(sums[i]))
		}
	}
	r, ok, err := c.Next()
	wlOK(t, "Next after the last", err)
	if ok {
		t.Fatalf("cursor returned a record (file %d, %d bytes) after %d records", r.File, len(r.Data), n)
	}
}

func wlSameShape(t *testing.T, what string, got, want storage.Change) {
	t.Helper()
	if got.Kind() != want.Kind() || got.RID() != want.RID() || got.Data() != want.Data() {
		t.Fatalf("%s: decoded (kind %v, RID %v, Data %v), want (kind %v, RID %v, Data %v)",
			what, got.Kind(), got.RID(), got.Data(), want.Kind(), want.RID(), want.Data())
	}
	if gp, wp := got.Pages(), want.Pages(); !slices.Equal(gp, wp) {
		t.Fatalf("%s: decoded Pages() = %v, want %v", what, gp, wp)
	}
}

func TestChangeBytesRoundTrip(t *testing.T) {
	cols := []value.Kind{value.KindInt, value.KindText}
	p := storage.NewMemPool()
	h, err := storage.NewHeap(p)
	wlOK(t, "NewHeap", err)
	h2, err := storage.NewHeap(p)
	wlOK(t, "NewHeap 2", err)
	if h.File() == h2.File() {
		t.Fatalf("two heaps share file %d", h.File())
	}
	long := strings.Repeat("x", 3*storage.InlineTextSize+17)
	var rids []storage.RID
	for i := range 6 {
		s := fmt.Sprintf("row %d", i)
		if i == 2 {
			s = long // a spilled value, so a delete frees overflow pages
		}
		rid, err := h.Insert(cols, []value.Value{value.Int(int64(i)), value.Text(s)})
		wlOK(t, fmt.Sprintf("Insert %d", i), err)
		rids = append(rids, rid)
	}

	b, err := h.Begin()
	wlOK(t, "Begin", err)
	b2, err := h2.Begin()
	wlOK(t, "Begin 2", err)
	var changes []storage.Change
	var files []storage.FileID
	add := func(what string, f storage.FileID, ch storage.Change, err error) {
		t.Helper()
		wlOK(t, what, err)
		changes = append(changes, ch)
		files = append(files, f)
	}
	ch, err := b.PlanInsert(cols, []value.Value{value.Int(100), value.Text("new")})
	add("PlanInsert", h.File(), ch, err)
	ch, err = b.PlanInsert(cols, []value.Value{value.Int(101), value.Text(long + "y")})
	add("PlanInsert spilled", h.File(), ch, err)
	ch, err = b.PlanInsert(cols, []value.Value{value.Null(), value.Null()})
	add("PlanInsert nulls", h.File(), ch, err)
	ch, err = b2.PlanInsert(cols, []value.Value{value.Int(7), value.Text("other heap")})
	add("PlanInsert on heap 2", h2.File(), ch, err)
	ch, err = b.PlanUpdate(cols, rids[0], []value.Value{value.Int(0), value.Text("changed")})
	add("PlanUpdate", h.File(), ch, err)
	ch, err = b.PlanUpdate(cols, rids[1], []value.Value{value.Int(1), value.Text(long + "z")})
	add("PlanUpdate grows and spills", h.File(), ch, err)
	ch, err = b.PlanUpdate(cols, rids[3], []value.Value{value.Null(), value.Text("")})
	add("PlanUpdate to nulls", h.File(), ch, err)
	ch, err = b.PlanDelete(rids[2])
	add("PlanDelete spilled", h.File(), ch, err)
	ch, err = b.PlanDelete(rids[4])
	add("PlanDelete", h.File(), ch, err)
	b.Abort()
	b2.Abort()

	kinds := map[storage.ChangeKind]bool{}
	for _, c := range changes {
		kinds[c.Kind()] = true
	}
	if len(kinds) != 3 {
		t.Fatalf("planned changes cover kinds %v, want insert, update and delete", kinds)
	}

	l := wal.NewMem()
	var encs [][]byte
	for i, c := range changes {
		enc := c.Encode()
		encs = append(encs, bytes.Clone(enc))
		wlOK(t, fmt.Sprintf("Append change #%d", i), l.Append(wal.Record{File: files[i], Data: enc}))
	}
	wlOK(t, "Commit", l.Commit())
	c := wlCursor(t, l, "cursor")
	for i, want := range changes {
		r, ok, err := c.Next()
		wlOK(t, fmt.Sprintf("Next #%d", i), err)
		if !ok {
			t.Fatalf("cursor ended after %d records, want %d", i, len(changes))
		}
		if r.File != files[i] {
			t.Fatalf("record #%d has File %d, want %d", i, r.File, files[i])
		}
		if !bytes.Equal(r.Data, encs[i]) {
			t.Fatalf("record #%d: Data differs from the Change's encoding", i)
		}
		got, err := storage.DecodeChange(r.Data)
		wlOK(t, fmt.Sprintf("DecodeChange #%d", i), err)
		wlSameShape(t, fmt.Sprintf("change #%d", i), got, want)
		if !bytes.Equal(got.Encode(), encs[i]) {
			t.Fatalf("change #%d: decoded Change encodes to different bytes", i)
		}
	}
	wlDrain(t, c, "cursor tail")
}
