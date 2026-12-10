package wal_test

import (
	"fmt"
	"os"
	"runtime"
	"testing"

	"lusql/internal/storage"
	"lusql/internal/wal"
)

// Step 62: the file log streams its records (D-09, D-28, D-32, D-46).
//
// A file log keeps no row images in memory: each record goes to the file as
// it is appended and Committed's cursor reads it back from there. When the
// bytes reach the file (at once or in bounded chunks) is unspecified, so no
// test looks at the file before Commit; the memory line and what a reopen
// finds are what pin the streaming down.
//
// As in Step 60, the byte layout is never parsed. A committed record is
// changed behind the log's back by flipping a byte in the middle of the file,
// where a record far larger than all the others and their framing lies.

// --- helpers ----------------------------------------------------------------

// stHeap returns the Go heap in use after a full collection.
func stHeap() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapInuse
}

// stData returns n (>= 4) bytes with cap == len and no zero byte, distinct
// for every i: the first 4 bytes spell i in base 255.
func stData(i, n int) []byte {
	b := wlData(i, n)
	k := i
	for j := range 4 {
		b[j] = byte(1 + k%255)
		k /= 255
	}
	return b
}

var stTables = []string{"users", "orders", "t"}

// stRec is record i of a statement whose records all hold size bytes. Its
// LSN is junk that Append must replace.
func stRec(i, size int) wal.Record {
	return wal.Record{
		File:  storage.FileID(1 + i%7),
		Table: stTables[i%3],
		LSN:   0xDEAD0000,
		Data:  stData(i, size),
	}
}

// stCheck checks that got is record i of a statement built by stRec, whose
// first LSN was first. file is the File the record should have (in session,
// or 0 after a reopen).
func stCheck(t *testing.T, what string, got wal.Record, i, size int, first uint64, file storage.FileID) {
	t.Helper()
	want := stRec(i, size)
	if got.File != file || got.Table != want.Table || got.LSN != first+uint64(i) {
		t.Fatalf("%s: record #%d is (File %d, Table %q, LSN %d), want (File %d, Table %q, LSN %d)",
			what, i, got.File, got.Table, got.LSN, file, want.Table, first+uint64(i))
	}
	if string(got.Data) != string(want.Data) {
		t.Fatalf("%s: record #%d Data differs (got %d bytes, want %d)", what, i, len(got.Data), len(want.Data))
	}
}

// stGrowth fails the test if the heap in use grew by limit or more since base.
func stGrowth(t *testing.T, what string, base, limit uint64) {
	t.Helper()
	now := stHeap()
	if now > base && now-base >= limit {
		t.Fatalf("%s: Go heap in use grew by %d bytes (%.2f MiB), want less than %d MiB",
			what, now-base, float64(now-base)/(1<<20), limit>>20)
	}
}

// stAppendSized appends records of the given Data sizes and returns what
// the log should hold, as flAppend does.
func stAppendSized(t *testing.T, l *wal.Log, seed int, sizes []int) []wal.Record {
	t.Helper()
	rs := make([]wal.Record, len(sizes))
	for i, n := range sizes {
		rs[i] = wal.Record{
			File:  storage.FileID(100 + i),
			Table: fmt.Sprintf("s%d_%d", seed, i%4),
			LSN:   0xBEEF,
			Data:  wlData(seed*1000+i, n),
		}
	}
	return flAppend(t, l, rs)
}

// stFlipMiddle xors one byte in the middle of the file's records (after the
// header of hdr bytes) through a handle of its own, behind the log's back.
func stFlipMiddle(t *testing.T, path string, hdr int) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	off := int64(hdr) + (info.Size()-int64(hdr))/2
	b := make([]byte, 1)
	if _, err := f.ReadAt(b, off); err != nil {
		t.Fatalf("read byte %d of %s: %v", off, path, err)
	}
	b[0] ^= 0xFF
	if _, err := f.WriteAt(b, off); err != nil {
		t.Fatalf("write byte %d of %s: %v", off, path, err)
	}
}

// --- acceptance 1: 20000 records of 1 KiB, heap grows by less than 4 MiB -----

func TestFileStreamHeapBound(t *testing.T) {
	const (
		n     = 20000
		size  = 1024
		limit = 4 << 20
	)
	path := flPath(t)
	l := flOpen(t, path)
	first := l.NextLSN()
	base := stHeap()

	for i := range n {
		r := stRec(i, size)
		if err := l.Append(r); err != nil {
			t.Fatalf("Append #%d: %v", i, err)
		}
		// The log must not keep the caller's slice.
		for j := range r.Data {
			r.Data[j] = 0
		}
	}
	stGrowth(t, "after 20000 appends of 1 KiB", base, limit)

	wlOK(t, "Commit", l.Commit())
	stGrowth(t, "after Commit", base, limit)

	c := wlCursor(t, l, "cursor")
	for i := range n {
		r, ok, err := c.Next()
		wlOK(t, fmt.Sprintf("Next #%d", i), err)
		if !ok {
			t.Fatalf("cursor ended after %d records, want %d", i, n)
		}
		stCheck(t, "cursor", r, i, size, first, storage.FileID(1+i%7))
		if i%2000 == 1999 {
			stGrowth(t, fmt.Sprintf("while reading, after record #%d", i), base, limit)
		}
	}
	_, ok, err := c.Next()
	wlOK(t, "Next after the last record", err)
	if ok {
		t.Fatalf("cursor returned more than %d records", n)
	}
	stGrowth(t, "after reading every record", base, limit)
}

// --- acceptance 2: two interleaved cursors --------------------------------------

// stSizes straddle the buffer sizes a cursor might use (4 KiB, 64 KiB, 1 MiB).
var stSizes = []int{1, 4095, 4096, 4097, 7, 65535, 65536, 65537, 13, 1, 70000, 2, 1 << 20, 3, 100, 4096, 1, 9000}

// stInterleave reads two cursors over want in an irregular interleaving:
// a reads 1, b reads 2, a reads 3, b reads 1, ... and checks every record.
func stInterleave(t *testing.T, l *wal.Log, what string, want []wal.Record) {
	t.Helper()
	a := wlCursor(t, l, what+": a")
	b := wlCursor(t, l, what+": b")
	var ga, gb []wal.Record
	steps := []int{1, 2, 3, 1, 2, 5}
	for k := 0; len(ga) < len(want) || len(gb) < len(want); k++ {
		c, got, name := a, &ga, "a"
		if k%2 == 1 {
			c, got, name = b, &gb, "b"
		}
		for range steps[k%len(steps)] {
			if len(*got) == len(want) {
				break
			}
			r, ok, err := c.Next()
			wlOK(t, fmt.Sprintf("%s: %s.Next #%d", what, name, len(*got)), err)
			if !ok {
				t.Fatalf("%s: cursor %s ended after %d records, want %d", what, name, len(*got), len(want))
			}
			flSameFull(t, fmt.Sprintf("%s: cursor %s record #%d", what, name, len(*got)), []wal.Record{r}, want[len(*got):len(*got)+1])
			*got = append(*got, r)
		}
	}
	flSameFull(t, what+": a", append(ga, wlDrain(t, a, what+": a")...), want)
	flSameFull(t, what+": b", append(gb, wlDrain(t, b, what+": b")...), want)
}

func TestFileStreamTwoCursorsInterleaved(t *testing.T) {
	path := flPath(t)
	l := flOpen(t, path)
	want := stAppendSized(t, l, 1, stSizes)
	wlOK(t, "Commit", l.Commit())
	stInterleave(t, l, "in session", want)

	l = flReopen(t, l, path)
	stInterleave(t, l, "after reopen", flFileZero(want))

	// A second, shorter statement: each cursor starts at its first record.
	wlOK(t, "Truncate", l.Truncate())
	want2 := stAppendSized(t, l, 2, []int{65537, 1, 4097, 2})
	wlOK(t, "Commit", l.Commit())
	stInterleave(t, l, "second statement", want2)
	l = flReopen(t, l, path)
	stInterleave(t, l, "second statement after reopen", flFileZero(want2))
}

func TestFileStreamCursorStartedMidway(t *testing.T) {
	// b is taken after a has read half; both still return every record.
	path := flPath(t)
	l := flOpen(t, path)
	want := stAppendSized(t, l, 3, stSizes)
	wlOK(t, "Commit", l.Commit())
	a := wlCursor(t, l, "a")
	half := len(want) / 2
	var ga []wal.Record
	for i := range half {
		r, ok, err := a.Next()
		wlOK(t, fmt.Sprintf("a.Next #%d", i), err)
		if !ok {
			t.Fatalf("a ended after %d records", i)
		}
		ga = append(ga, r)
	}
	b := wlCursor(t, l, "b")
	flSameFull(t, "b", wlDrain(t, b, "b"), want)
	flSameFull(t, "a", append(ga, wlDrain(t, a, "a")...), want)
}

// --- acceptance 3: Close without Commit opens idle; after Commit, File 0 -------

func TestFileStreamReopenUncommittedBig(t *testing.T) {
	// 6 MiB of uncommitted records: far more than any bounded buffer, so
	// most of them reach the file before Close.
	for _, prior := range []bool{false, true} {
		t.Run(fmt.Sprintf("committed statement before: %v", prior), func(t *testing.T) {
			path := flPath(t)
			l := flOpen(t, path)
			var maxCommitted uint64
			if prior {
				w := stAppendSized(t, l, 4, []int{10, 20, 30})
				wlOK(t, "Commit", l.Commit())
				maxCommitted = w[len(w)-1].LSN
				wlOK(t, "Truncate", l.Truncate())
			}
			for i := range 6000 {
				wlOK(t, fmt.Sprintf("Append #%d", i), l.Append(stRec(i, 1024)))
			}
			l = flReopen(t, l, path)
			flIsIdleFile(t, l, "reopened after 6000 appends and no Commit")
			if got := l.NextLSN(); got <= maxCommitted {
				t.Fatalf("NextLSN after reopen = %d, want > %d", got, maxCommitted)
			}

			// Close again without Commit: still idle.
			for i := range 3000 {
				wlOK(t, fmt.Sprintf("second Append #%d", i), l.Append(stRec(i, 1024)))
			}
			l = flReopen(t, l, path)
			flIsIdleFile(t, l, "reopened twice without Commit")

			// A short statement after the long uncommitted ones reads back
			// alone, in session and after a reopen.
			want := stAppendSized(t, l, 5, []int{1, 2})
			wlOK(t, "Commit", l.Commit())
			flCommittedFull(t, l, "short statement in session", want)
			l = flReopen(t, l, path)
			flCommittedFull(t, l, "short statement after reopen", flFileZero(want))
		})
	}
}

func TestFileStreamReopenCommittedBig(t *testing.T) {
	// After Commit a reopen returns every streamed record, with File 0.
	const n = 6000
	path := flPath(t)
	l := flOpen(t, path)
	first := l.NextLSN()
	for i := range n {
		wlOK(t, fmt.Sprintf("Append #%d", i), l.Append(stRec(i, 1024)))
	}
	wlOK(t, "Commit", l.Commit())
	l = flReopen(t, l, path)
	c := wlCursor(t, l, "after reopen")
	for i := range n {
		r, ok, err := c.Next()
		wlOK(t, fmt.Sprintf("Next #%d", i), err)
		if !ok {
			t.Fatalf("cursor ended after %d records, want %d", i, n)
		}
		stCheck(t, "after reopen", r, i, 1024, first, 0)
	}
	if _, ok, err := c.Next(); err != nil || ok {
		t.Fatalf("Next after the last record = (ok %v, err %v), want (false, nil)", ok, err)
	}
	if got := l.NextLSN(); got <= first+n-1 {
		t.Fatalf("NextLSN after reopen = %d, want > %d", got, first+n-1)
	}
}

// --- acceptance 4: Discard after 1000 appends -----------------------------------

func TestFileStreamDiscardThousand(t *testing.T) {
	cases := []struct {
		name  string
		sizes []int // the next statement's records
	}{
		{"two short records", []int{1, 2}},
		{"nothing", nil},
		{"one record", []int{5}},
		{"more records than were discarded", func() []int {
			s := make([]int, 1500)
			for i := range s {
				s[i] = 1 + i%300
			}
			return s
		}()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := flPath(t)
			l := flOpen(t, path)
			for i := range 1000 {
				wlOK(t, fmt.Sprintf("Append #%d", i), l.Append(stRec(i, 1024)))
			}
			wlOK(t, "Discard", l.Discard())
			flIsIdleFile(t, l, "after Discard")
			want := stAppendSized(t, l, 6, tc.sizes)
			wlOK(t, "Commit", l.Commit())
			flCommittedFull(t, l, "in session", want)
			l = flReopen(t, l, path)
			flCommittedFull(t, l, "after reopen", flFileZero(want))
		})
	}
}

func TestFileStreamDiscardTwiceThenCommit(t *testing.T) {
	// Two discarded statements, the second shorter than the first, then a
	// committed one shorter than both.
	path := flPath(t)
	l := flOpen(t, path)
	for i := range 1000 {
		wlOK(t, fmt.Sprintf("Append #%d", i), l.Append(stRec(i, 1024)))
	}
	wlOK(t, "Discard", l.Discard())
	for i := range 500 {
		wlOK(t, fmt.Sprintf("second Append #%d", i), l.Append(stRec(i, 2048)))
	}
	wlOK(t, "Discard", l.Discard())
	want := stAppendSized(t, l, 7, []int{3, 70000, 4})
	wlOK(t, "Commit", l.Commit())
	flCommittedFull(t, l, "in session", want)
	l = flReopen(t, l, path)
	flCommittedFull(t, l, "after reopen", flFileZero(want))
}

func TestFileStreamDiscardThenClose(t *testing.T) {
	// Discard after 1000 appends, then Close with nothing committed: idle.
	path := flPath(t)
	l := flOpen(t, path)
	w := stAppendSized(t, l, 8, []int{1, 2})
	wlOK(t, "Commit", l.Commit())
	wlOK(t, "Truncate", l.Truncate())
	for i := range 1000 {
		wlOK(t, fmt.Sprintf("Append #%d", i), l.Append(stRec(i, 1024)))
	}
	wlOK(t, "Discard", l.Discard())
	l = flReopen(t, l, path)
	flIsIdleFile(t, l, "reopened after Discard")
	if got := l.NextLSN(); got <= w[1].LSN {
		t.Fatalf("NextLSN after reopen = %d, want > %d", got, w[1].LSN)
	}
}

// --- acceptance 5: a record changed behind the log's back -------------------------

// stCorrupt commits records with the given Data sizes; exactly one of them
// (index bad) is far larger than the rest, so the middle of the file lies in
// it. reopen says whether the log is closed and reopened before the change.
func stCorrupt(t *testing.T, sizes []int, bad int, reopen bool) {
	t.Helper()
	hdr := flHeaderSize(t)
	path := flPath(t)
	l := flOpen(t, path)
	want := stAppendSized(t, l, 9, sizes)
	wlOK(t, "Commit", l.Commit())
	if reopen {
		l = flReopen(t, l, path)
		want = flFileZero(want)
	}
	stFlipMiddle(t, path, hdr)
	c := wlCursor(t, l, "after the change")
	for i := range bad {
		r, ok, err := c.Next()
		wlOK(t, fmt.Sprintf("Next #%d, before the changed record", i), err)
		if !ok {
			t.Fatalf("cursor ended after %d records", i)
		}
		flSameFull(t, fmt.Sprintf("record #%d", i), []wal.Record{r}, want[i:i+1])
	}
	_, _, err := c.Next()
	wlWantExec(t, fmt.Sprintf("Next #%d, on the changed record", bad), err)
}

func TestFileStreamChangedRecord(t *testing.T) {
	cases := []struct {
		name  string
		sizes []int
		bad   int
	}{
		{"record 2 of 3", []int{1, 9000, 1}, 1},
		{"record 3 of 4", []int{1, 1, 9000, 1}, 2},
		{"record 1 of 1", []int{9000}, 0},
		{"record 2 of 2", []int{1, 9000}, 1},
	}
	for _, tc := range cases {
		for _, reopen := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, reopened %v", tc.name, reopen), func(t *testing.T) {
				stCorrupt(t, tc.sizes, tc.bad, reopen)
			})
		}
	}
}

func TestFileStreamChangedRecordOtherCursorEarlier(t *testing.T) {
	// A cursor that read the whole statement before the change got it
	// exact; one taken after the change fails on the changed record.
	hdr := flHeaderSize(t)
	path := flPath(t)
	l := flOpen(t, path)
	want := stAppendSized(t, l, 10, []int{1, 9000, 1})
	wlOK(t, "Commit", l.Commit())
	flCommittedFull(t, l, "before the change", want)
	stFlipMiddle(t, path, hdr)
	c := wlCursor(t, l, "after the change")
	r, ok, err := c.Next()
	wlOK(t, "Next #0", err)
	if !ok {
		t.Fatal("cursor ended before record #0")
	}
	flSameFull(t, "record #0", []wal.Record{r}, want[:1])
	_, _, err = c.Next()
	wlWantExec(t, "Next #1, on the changed record", err)
}

// --- acceptance 6: 1 MiB of Data -------------------------------------------------

func TestFileStreamMiBRecords(t *testing.T) {
	cases := []struct {
		name  string
		sizes []int
	}{
		{"one record of 1 MiB", []int{1 << 20}},
		{"1 MiB - 1, 1 MiB, 1 MiB + 1 among small ones", []int{1, 1<<20 - 1, 2, 1 << 20, 3, 1<<20 + 1, 4}},
		{"two 1 MiB records back to back", []int{1 << 20, 1 << 20}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := flPath(t)
			l := flOpen(t, path)
			want := stAppendSized(t, l, 11, tc.sizes)
			wlOK(t, "Commit", l.Commit())
			flCommittedFull(t, l, "in session", want)
			l = flReopen(t, l, path)
			flCommittedFull(t, l, "after Close and Open", flFileZero(want))
			wlOK(t, "Truncate", l.Truncate())

			// And again in the reopened session.
			want2 := stAppendSized(t, l, 12, tc.sizes)
			wlOK(t, "Commit", l.Commit())
			flCommittedFull(t, l, "second session", want2)
			l = flReopen(t, l, path)
			flCommittedFull(t, l, "second session after Close and Open", flFileZero(want2))
		})
	}
}
