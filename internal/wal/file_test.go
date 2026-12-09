package wal_test

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lusql/internal/storage"
	"lusql/internal/wal"
)

// Step 60: the WAL in a file (D-28, D-29, D-31, D-46).
//
// The byte layout is the implementer's choice, so these tests never parse
// the file. They corrupt it only in ways that don't depend on the layout:
// cutting it short at every length, flipping a byte in the middle of a
// record much larger than all framing put together, and appending random
// bytes. The header's size is measured, never assumed: a log that has been
// truncated holds nothing but its header.
//
// Within one session a file log keeps each record's File (in memory only);
// after a reopen every record read back has File 0. Every record handed to
// Append carries a junk LSN, so a log that keeps the caller's LSN is caught.

// --- helpers ----------------------------------------------------------------

func flPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "wal")
}

// flOpen opens path, which must succeed, and closes the log when the test
// ends (Close after Close returns nil).
func flOpen(t *testing.T, path string) *wal.Log {
	t.Helper()
	l, err := wal.Open(path)
	wlOK(t, "Open("+path+")", err)
	if l == nil {
		t.Fatal("Open returned a nil log and a nil error")
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func flClose(t *testing.T, l *wal.Log) {
	t.Helper()
	wlOK(t, "Close", l.Close())
}

// flReopen closes l and opens path again.
func flReopen(t *testing.T, l *wal.Log, path string) *wal.Log {
	t.Helper()
	flClose(t, l)
	return flOpen(t, path)
}

// flOpenErr checks that Open(path) returns a *dberr.ExecError.
func flOpenErr(t *testing.T, what, path string) {
	t.Helper()
	l, err := wal.Open(path)
	if err == nil {
		_ = l.Close()
	}
	wlWantExec(t, what, err)
}

// flRecs returns n records with distinct tables, files and data, each
// carrying a junk LSN that Append must ignore.
func flRecs(n, seed int) []wal.Record {
	out := make([]wal.Record, n)
	for i := range out {
		k := seed*1000 + i
		out[i] = wal.Record{
			File:  storage.FileID(k + 1),
			Table: fmt.Sprintf("tbl_%d", k),
			LSN:   uint64(0xDEAD0000 + k),
			Data:  wlData(k, 1+(i*13)%40),
		}
	}
	return out
}

func flClone(r wal.Record) wal.Record {
	return wal.Record{File: r.File, Table: r.Table, LSN: r.LSN, Data: bytes.Clone(r.Data)}
}

// flAppend appends each record, checking it is accepted and that NextLSN
// moves past the LSN it was given. It returns what the log should hold:
// each record with LSN = NextLSN() just before its Append.
func flAppend(t *testing.T, l *wal.Log, rs []wal.Record) []wal.Record {
	t.Helper()
	var want []wal.Record
	for i, r := range rs {
		lsn := l.NextLSN()
		w := flClone(r)
		w.LSN = lsn
		wlOK(t, fmt.Sprintf("Append #%d", i), l.Append(r))
		if got := l.NextLSN(); got <= lsn {
			t.Fatalf("Append #%d: NextLSN went from %d to %d, want it to advance", i, lsn, got)
		}
		want = append(want, w)
	}
	return want
}

// flFileZero returns want with File 0, as records read back after a reopen.
func flFileZero(want []wal.Record) []wal.Record {
	out := make([]wal.Record, len(want))
	for i, r := range want {
		out[i] = flClone(r)
		out[i].File = 0
	}
	return out
}

// flSameFull compares every field: File, Table, LSN and Data.
func flSameFull(t *testing.T, what string, got, want []wal.Record) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: cursor returned %d records, want %d", what, len(got), len(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.File != w.File || g.Table != w.Table || g.LSN != w.LSN {
			t.Fatalf("%s: record #%d is (File %d, Table %q, LSN %d), want (File %d, Table %q, LSN %d)",
				what, i, g.File, g.Table, g.LSN, w.File, w.Table, w.LSN)
		}
		if !bytes.Equal(g.Data, w.Data) {
			t.Fatalf("%s: record #%d Data differs (got %d bytes, want %d)", what, i, len(g.Data), len(w.Data))
		}
	}
}

// flCommittedFull checks a new cursor gives exactly want, every field.
func flCommittedFull(t *testing.T, l *wal.Log, what string, want []wal.Record) {
	t.Helper()
	flSameFull(t, what, wlDrain(t, wlCursor(t, l, what), what), want)
}

// flCommittedErr checks Committed() returns a *dberr.ExecError.
func flCommittedErr(t *testing.T, l *wal.Log, what string) {
	t.Helper()
	_, err := l.Committed()
	wlWantExec(t, what+": Committed()", err)
}

// flWriteFile replaces path's contents with b.
func flWriteFile(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func flReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

// flHeaderSize measures the size of a log file that holds only its header:
// one committed and truncated statement.
func flHeaderSize(t *testing.T) int {
	t.Helper()
	path := flPath(t)
	l := flOpen(t, path)
	flAppend(t, l, flRecs(1, 900))
	wlOK(t, "Commit", l.Commit())
	wlOK(t, "Truncate", l.Truncate())
	flClose(t, l)
	n := len(flReadFile(t, path))
	if n == 0 {
		t.Fatal("a log truncated after a committed statement is 0 bytes: the header with its next LSN is missing")
	}
	return n
}

// flThreeCommitted writes a log with 3 committed records (not truncated),
// closes it and returns the file's bytes and the records as read back.
func flThreeCommitted(t *testing.T, rs []wal.Record) ([]byte, []wal.Record) {
	t.Helper()
	path := flPath(t)
	l := flOpen(t, path)
	want := flAppend(t, l, rs)
	wlOK(t, "Commit", l.Commit())
	flClose(t, l)
	return flReadFile(t, path), flFileZero(want)
}

// flStillWorks checks that an idle log opened from a damaged file can take a
// new statement that survives a reopen on its own, so nothing left of the
// damage is read back with it.
func flStillWorks(t *testing.T, l *wal.Log, path, what string) {
	t.Helper()
	r := wal.Record{File: 3, Table: "after", Data: wlData(4242, 17)}
	want := flAppend(t, l, []wal.Record{r})
	wlOK(t, what+": Commit", l.Commit())
	l = flReopen(t, l, path)
	flCommittedFull(t, l, what+": new statement after reopen", flFileZero(want))
	flClose(t, l)
}

// --- acceptance 1: LSNs 1, 2, 3 and NextLSN -----------------------------------

func TestFileNewLogLSNs(t *testing.T) {
	l := flOpen(t, flPath(t))
	if got := l.NextLSN(); got != 1 {
		t.Fatalf("NextLSN on a new file log = %d, want 1", got)
	}
	rs := flRecs(3, 1)
	rs[0].LSN = 0
	rs[1].LSN = 77
	rs[2].LSN = 1 << 63
	want := make([]wal.Record, 3)
	for i, r := range rs {
		want[i] = flClone(r)
		want[i].LSN = uint64(i + 1)
	}
	wlAppendAll(t, l, rs)
	if got := l.NextLSN(); got != 4 {
		t.Fatalf("NextLSN after 3 Appends = %d, want 4", got)
	}
	wlOK(t, "Commit", l.Commit())
	if got := l.NextLSN(); got != 4 {
		t.Fatalf("NextLSN after Commit = %d, want 4 (COMMIT takes no LSN)", got)
	}
	flCommittedFull(t, l, "after Commit", want)
	wlOK(t, "Truncate", l.Truncate())
	if got := l.NextLSN(); got != 4 {
		t.Fatalf("NextLSN after Truncate = %d, want 4", got)
	}
	r := wal.Record{File: 9, Table: "next", LSN: 1, Data: wlData(9, 5)}
	w := flClone(r)
	w.LSN = 4
	wlOK(t, "Append after Truncate", l.Append(r))
	if got := l.NextLSN(); got != 5 {
		t.Fatalf("NextLSN after the 4th Append = %d, want 5", got)
	}
	wlOK(t, "Commit", l.Commit())
	flCommittedFull(t, l, "after Truncate", []wal.Record{w})
}

func TestFileLSNsSequentialAcrossStatements(t *testing.T) {
	// Within a session each Append takes the next LSN, across Truncates.
	l := flOpen(t, flPath(t))
	next := uint64(1)
	for s := range 5 {
		rs := flRecs(1+s, 10+s)
		var want []wal.Record
		for _, r := range rs {
			w := flClone(r)
			w.LSN = next
			next++
			want = append(want, w)
		}
		wlAppendAll(t, l, rs)
		wlOK(t, "Commit", l.Commit())
		flCommittedFull(t, l, fmt.Sprintf("statement %d", s), want)
		wlOK(t, "Truncate", l.Truncate())
		if got := l.NextLSN(); got != next {
			t.Fatalf("statement %d: NextLSN = %d, want %d", s, got, next)
		}
	}
}

func TestFileCreatesMissingFile(t *testing.T) {
	path := flPath(t)
	l := flOpen(t, path)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Open of a missing file did not create it: %v", err)
	}
	flIsIdleFile(t, l, "new file log")
}

func TestFileZeroByteFileIsNewLog(t *testing.T) {
	path := flPath(t)
	flWriteFile(t, path, nil)
	l := flOpen(t, path)
	if got := l.NextLSN(); got != 1 {
		t.Fatalf("NextLSN on a 0-byte file = %d, want 1", got)
	}
	flCommittedErr(t, l, "0-byte file")
	want := flAppend(t, l, flRecs(2, 20))
	if want[0].LSN != 1 || want[1].LSN != 2 {
		t.Fatalf("LSNs on a 0-byte file = %d, %d, want 1, 2", want[0].LSN, want[1].LSN)
	}
	wlOK(t, "Commit", l.Commit())
	l = flReopen(t, l, path)
	flCommittedFull(t, l, "0-byte file after Commit and reopen", flFileZero(want))
}

// flIsIdleFile checks the log is idle (as wlIsIdle) and that NextLSN is
// unchanged by the check.
func flIsIdleFile(t *testing.T, l *wal.Log, what string) {
	t.Helper()
	n := l.NextLSN()
	wlIsIdle(t, l, what)
	if got := l.NextLSN(); got != n {
		t.Fatalf("%s: NextLSN went from %d to %d on Committed() and Truncate of an idle log", what, n, got)
	}
}

// --- acceptance 2: reopen after Commit, and after Truncate ----------------------

func TestFileReopenCommitted(t *testing.T) {
	path := flPath(t)
	l := flOpen(t, path)
	want := flAppend(t, l, flRecs(3, 30))
	wlOK(t, "Commit", l.Commit())
	l = flReopen(t, l, path)

	flCommittedFull(t, l, "after reopen", flFileZero(want))
	if got := l.NextLSN(); got <= 3 {
		t.Fatalf("NextLSN after reopening a log with LSNs 1..3 committed = %d, want > 3", got)
	}
	// Committed, so the state rules refuse a new statement.
	wlWantExec(t, "Append on a reopened committed log", l.Append(flRecs(1, 31)[0]))
	wlWantExec(t, "Commit on a reopened committed log", l.Commit())
	wlWantExec(t, "Discard on a reopened committed log", l.Discard())
	flCommittedFull(t, l, "after refused calls", flFileZero(want))

	wlOK(t, "Truncate", l.Truncate())
	flCommittedErr(t, l, "after Truncate")
	l = flReopen(t, l, path)
	flCommittedErr(t, l, "reopened after Truncate")
	if got := l.NextLSN(); got <= 3 {
		t.Fatalf("NextLSN after Truncate and reopen = %d, want > 3", got)
	}
	flIsIdleFile(t, l, "reopened after Truncate")

	// A new statement in this session keeps its File in memory.
	w2 := flAppend(t, l, flRecs(2, 32))
	if w2[0].LSN <= 3 {
		t.Fatalf("first LSN after reopen = %d, want > 3", w2[0].LSN)
	}
	wlOK(t, "Commit", l.Commit())
	flCommittedFull(t, l, "new statement in session", w2)
	l = flReopen(t, l, path)
	flCommittedFull(t, l, "new statement after reopen", flFileZero(w2))
}

func TestFileReopenCommittedTwice(t *testing.T) {
	// Open reads the committed records without consuming them.
	path := flPath(t)
	l := flOpen(t, path)
	want := flFileZero(flAppend(t, l, flRecs(4, 33)))
	wlOK(t, "Commit", l.Commit())
	for i := range 3 {
		l = flReopen(t, l, path)
		flCommittedFull(t, l, fmt.Sprintf("reopen %d", i+1), want)
	}
}

func TestFileReopenCommittedCursorRules(t *testing.T) {
	// A reopened committed log follows Step 29's cursor rules: copies on
	// Next, two independent cursors, stale after Truncate.
	path := flPath(t)
	l := flOpen(t, path)
	want := flFileZero(flAppend(t, l, flRecs(3, 34)))
	wlOK(t, "Commit", l.Commit())
	l = flReopen(t, l, path)
	a := wlCursor(t, l, "a")
	got := wlDrain(t, a, "a")
	flSameFull(t, "a", got, want)
	for _, r := range got {
		for j := range r.Data {
			r.Data[j] ^= 0xFF
		}
	}
	b := wlCursor(t, l, "b")
	flCommittedFull(t, l, "after changing a's Data", want)
	wlOK(t, "Truncate", l.Truncate())
	wlNextFails(t, b, "cursor from before Truncate")
}

func TestFileReopenEmptyCommit(t *testing.T) {
	path := flPath(t)
	l := flOpen(t, path)
	wlOK(t, "Commit on an idle log", l.Commit())
	l = flReopen(t, l, path)
	flCommittedFull(t, l, "empty commit after reopen", nil)
	wlWantExec(t, "Append on a reopened committed log", l.Append(flRecs(1, 35)[0]))
	wlOK(t, "Truncate", l.Truncate())
	flIsIdleFile(t, l, "after Truncate")
}

func TestFileDiscardRemovesFromFile(t *testing.T) {
	path := flPath(t)
	l := flOpen(t, path)
	flAppend(t, l, flRecs(3, 36))
	wlOK(t, "Discard", l.Discard())
	want := flAppend(t, l, flRecs(1, 37))
	wlOK(t, "Commit", l.Commit())
	flCommittedFull(t, l, "in session", want)
	l = flReopen(t, l, path)
	flCommittedFull(t, l, "after reopen, only the record appended after Discard", flFileZero(want))
}

func TestFileDiscardThenEmptyCommit(t *testing.T) {
	path := flPath(t)
	l := flOpen(t, path)
	flAppend(t, l, flRecs(4, 38))
	wlOK(t, "Discard", l.Discard())
	wlOK(t, "Commit", l.Commit())
	l = flReopen(t, l, path)
	flCommittedFull(t, l, "after reopen, discarded records are gone", nil)
}

func TestFileDiscardBigThenSmallCommit(t *testing.T) {
	// The discarded statement is much longer than the committed one, so a
	// log that leaves its bytes behind the new COMMIT is caught.
	path := flPath(t)
	l := flOpen(t, path)
	big := flRecs(5, 39)
	for i := range big {
		big[i].Data = wlData(39+i, 3000)
	}
	flAppend(t, l, big)
	wlOK(t, "Discard", l.Discard())
	want := flAppend(t, l, flRecs(1, 40))
	wlOK(t, "Commit", l.Commit())
	l = flReopen(t, l, path)
	flCommittedFull(t, l, "after reopen", flFileZero(want))
}

// --- acceptance 3: reopen with uncommitted records -----------------------------

func TestFileReopenUncommitted(t *testing.T) {
	cases := []struct {
		name  string
		prior int // statements committed and truncated first
	}{
		{"nothing committed before", 0},
		{"one statement before", 1},
		{"two statements before", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := flPath(t)
			l := flOpen(t, path)
			var maxCommitted uint64
			for s := range tc.prior {
				w := flAppend(t, l, flRecs(2+s, 41+s))
				wlOK(t, "Commit", l.Commit())
				maxCommitted = w[len(w)-1].LSN
				wlOK(t, "Truncate", l.Truncate())
			}
			flAppend(t, l, flRecs(3, 45))
			l = flReopen(t, l, path)

			flCommittedErr(t, l, "reopened with uncommitted records")
			if n := l.NextLSN(); n <= maxCommitted {
				t.Fatalf("NextLSN after reopen = %d, want > %d", n, maxCommitted)
			}
			// No Truncate here: the new statement must read back alone even
			// with the old uncommitted records' bytes left as Open found them.
			w := flAppend(t, l, flRecs(2, 46))
			if w[0].LSN <= maxCommitted {
				t.Fatalf("first LSN after reopen = %d, want > %d", w[0].LSN, maxCommitted)
			}
			wlOK(t, "Commit", l.Commit())
			flCommittedFull(t, l, "new statement", w)
			l = flReopen(t, l, path)
			flCommittedFull(t, l, "new statement after reopen", flFileZero(w))
		})
	}
}

func TestFileReopenUncommittedAfterReopen(t *testing.T) {
	// The committed LSNs came from an earlier session.
	path := flPath(t)
	l := flOpen(t, path)
	w := flAppend(t, l, flRecs(5, 47))
	wlOK(t, "Commit", l.Commit())
	l = flReopen(t, l, path)
	wlOK(t, "Truncate", l.Truncate())
	l = flReopen(t, l, path)
	flAppend(t, l, flRecs(2, 48))
	l = flReopen(t, l, path)
	flCommittedErr(t, l, "reopened with uncommitted records")
	got := flAppend(t, l, flRecs(1, 49))
	if got[0].LSN <= w[4].LSN {
		t.Fatalf("LSN after reopen = %d, want > %d", got[0].LSN, w[4].LSN)
	}
}

// --- acceptance 4: 100 statements, LSNs only go up -----------------------------

func TestFileHundredStatementsLSNsIncrease(t *testing.T) {
	path := flPath(t)
	l := flOpen(t, path)
	rng := rand.New(rand.NewSource(60))
	var maxSeen uint64
	for s := range 100 {
		n := 1 + rng.Intn(5)
		want := flAppend(t, l, flRecs(n, 100+s))
		for i, w := range want {
			if w.LSN <= maxSeen {
				t.Fatalf("statement %d record %d: LSN %d, want > every earlier LSN (max %d)", s, i, w.LSN, maxSeen)
			}
			maxSeen = w.LSN
		}
		wlOK(t, "Commit", l.Commit())
		flCommittedFull(t, l, fmt.Sprintf("statement %d", s), want)
		if s%7 == 3 {
			// Also reopen between Commit and Truncate now and then.
			l = flReopen(t, l, path)
			flCommittedFull(t, l, fmt.Sprintf("statement %d after reopen", s), flFileZero(want))
		}
		wlOK(t, "Truncate", l.Truncate())
		if s%10 == 9 {
			l = flReopen(t, l, path)
			flCommittedErr(t, l, fmt.Sprintf("reopen after statement %d", s))
		}
		if n := l.NextLSN(); n <= maxSeen {
			t.Fatalf("after statement %d: NextLSN = %d, want > %d", s, n, maxSeen)
		}
	}
}

// --- acceptance 5: torn tail, a flipped byte, garbage after COMMIT ---------------

func TestFileTornTail(t *testing.T) {
	hdr := flHeaderSize(t)
	full, want := flThreeCommitted(t, flRecs(3, 50))
	if len(full) <= hdr {
		t.Fatalf("a log with 3 committed records is %d bytes, no more than a header-only log (%d)", len(full), hdr)
	}
	path := flPath(t)

	// Uncut, it opens committed.
	flWriteFile(t, path, full)
	l := flOpen(t, path)
	flCommittedFull(t, l, "uncut file", want)
	flClose(t, l)

	// Every cut from losing 1 byte down to the header alone loses the
	// COMMIT, or more, so the log opens idle. That covers every k from 1 up
	// to the COMMIT record's size, whatever the layout.
	for k := 1; k <= len(full)-hdr; k++ {
		flWriteFile(t, path, full[:len(full)-k])
		what := fmt.Sprintf("file cut by %d of %d bytes", k, len(full))
		l := flOpen(t, path)
		flCommittedErr(t, l, what)
		if k == 1 || k == len(full)-hdr || k%5 == 0 {
			// Straight after Open, with no Truncate to clear the file.
			flStillWorks(t, l, path, what)
		} else {
			flIsIdleFile(t, l, what)
		}
		flClose(t, l)
	}

	// Shorter than the header, a non-empty file is an error; empty, it is a
	// new log.
	flWriteFile(t, path, full[:1])
	flOpenErr(t, "Open of a 1-byte file", path)
	for n := 2; n < hdr; n++ {
		flWriteFile(t, path, full[:n])
		l, err := wal.Open(path)
		if err == nil {
			// The cut may leave a full header if this log's header is
			// shorter than the measured one; it must then be idle.
			flCommittedErr(t, l, fmt.Sprintf("file cut to %d bytes", n))
			_ = l.Close()
			continue
		}
		wlWantExec(t, fmt.Sprintf("Open of a file cut to %d bytes", n), err)
	}
	flWriteFile(t, path, nil)
	l = flOpen(t, path)
	flIsIdleFile(t, l, "file cut to 0 bytes")
}

func TestFileFlippedByteInRecord2(t *testing.T) {
	// Record 2 is far larger than records 1 and 3 and all framing together,
	// so the middle of the file, and 2000 bytes either side, lie inside it.
	rs := flRecs(3, 51)
	rs[0].Table, rs[0].Data = "a", []byte{0x11}
	rs[1].Table, rs[1].Data = "b", wlData(52, 9000)
	rs[2].Table, rs[2].Data = "c", []byte{0x22}
	full, _ := flThreeCommitted(t, rs)
	mid := len(full) / 2
	path := flPath(t)
	for _, d := range []int{-2000, -1000, -1, 0, 1, 1000, 2000} {
		for _, mask := range []byte{0x01, 0x80, 0xFF} {
			b := bytes.Clone(full)
			b[mid+d] ^= mask
			flWriteFile(t, path, b)
			what := fmt.Sprintf("byte %d of %d xor %#x", mid+d, len(full), mask)
			l := flOpen(t, path)
			flCommittedErr(t, l, what)
			if mask == 0xFF {
				// Straight after Open, with no Truncate to clear the file.
				flStillWorks(t, l, path, what)
			} else {
				flIsIdleFile(t, l, what)
			}
			flClose(t, l)
		}
	}
}

func TestFileGarbageAfterCommit(t *testing.T) {
	full, want := flThreeCommitted(t, flRecs(3, 53))
	path := flPath(t)
	for _, n := range []int{1, 2, 3, 4, 5, 8, 13, 64, 100, 4096} {
		for seed := range 3 {
			rng := rand.New(rand.NewSource(int64(n*10 + seed)))
			tail := make([]byte, n)
			rng.Read(tail)
			flWriteFile(t, path, append(bytes.Clone(full), tail...))
			what := fmt.Sprintf("%d random bytes (seed %d) after COMMIT", n, seed)
			l := flOpen(t, path)
			flCommittedFull(t, l, what, want)
			if got := l.NextLSN(); got <= 3 {
				t.Fatalf("%s: NextLSN = %d, want > 3", what, got)
			}
			if seed == 0 {
				// The next statement is read back alone.
				wlOK(t, what+": Truncate", l.Truncate())
				flStillWorks(t, l, path, what)
			}
			flClose(t, l)
		}
	}
}

// --- acceptance 6: only the last statement ---------------------------------------

func TestFileOnlyLastStatement(t *testing.T) {
	big := func(n, seed, size int) []wal.Record {
		rs := flRecs(n, seed)
		for i := range rs {
			rs[i].Data = wlData(seed+i, size)
		}
		return rs
	}
	cases := []struct {
		name          string
		s1, s2, s3    []wal.Record
		reopenBetween bool
	}{
		{"small statements", flRecs(2, 60), flRecs(3, 61), flRecs(2, 62), false},
		// A long statement before a short one: a log that overwrites in place
		// without dropping the old bytes reads the old COMMIT as the last.
		{"long then short", big(5, 63, 2000), big(5, 64, 2000), flRecs(1, 65), false},
		{"short then long", flRecs(1, 66), flRecs(1, 67), big(4, 68, 1500), false},
		{"long then short with reopens", big(5, 69, 2000), big(5, 70, 2000), flRecs(1, 71), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := flPath(t)
			l := flOpen(t, path)
			for i, rs := range [][]wal.Record{tc.s1, tc.s2} {
				want := flAppend(t, l, rs)
				wlOK(t, "Commit", l.Commit())
				flCommittedFull(t, l, fmt.Sprintf("statement %d", i+1), want)
				wlOK(t, "Truncate", l.Truncate())
				if tc.reopenBetween {
					l = flReopen(t, l, path)
				}
			}
			want := flAppend(t, l, tc.s3)
			if want[0].LSN != uint64(len(tc.s1)+len(tc.s2)+1) && !tc.reopenBetween {
				t.Fatalf("third statement starts at LSN %d, want %d", want[0].LSN, len(tc.s1)+len(tc.s2)+1)
			}
			wlOK(t, "Commit", l.Commit())
			l = flReopen(t, l, path)
			flCommittedFull(t, l, "after reopen", flFileZero(want))
		})
	}
}

// --- acceptance 7: Step 29 behaviours on a file log --------------------------------

// flBoth runs f on a memory log and on a file log. newLog returns a fresh,
// empty log each call.
func flBoth(t *testing.T, f func(t *testing.T, newLog func() *wal.Log)) {
	t.Run("mem", func(t *testing.T) {
		f(t, func() *wal.Log { return wal.NewMem() })
	})
	t.Run("file", func(t *testing.T) {
		f(t, func() *wal.Log { return flOpen(t, flPath(t)) })
	})
}

// flSame compares File, Table and Data (not LSN, which differs by log kind).
func flSame(t *testing.T, what string, got, want []wal.Record) {
	t.Helper()
	wlSame(t, what, got, want)
	for i := range want {
		if got[i].Table != want[i].Table {
			t.Fatalf("%s: record #%d has Table %q, want %q", what, i, got[i].Table, want[i].Table)
		}
	}
}

func flCommitted(t *testing.T, l *wal.Log, what string, want []wal.Record) {
	t.Helper()
	flSame(t, what, wlDrain(t, wlCursor(t, l, what), what), want)
}

func flCloneAll(rs []wal.Record) []wal.Record {
	out := make([]wal.Record, len(rs))
	for i, r := range rs {
		out[i] = flClone(r)
	}
	return out
}

func TestBothAppendCommitInOrder(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		for _, n := range []int{1, 2, 3, 17} {
			l := newLog()
			rs := flRecs(n, 200+n)
			want := flCloneAll(rs)
			wlAppendAll(t, l, rs)
			wlOK(t, "Commit", l.Commit())
			flCommitted(t, l, fmt.Sprintf("%d records", n), want)
			flCommitted(t, l, fmt.Sprintf("%d records, second cursor", n), want)
		}
	})
}

func TestBothEmptyCommit(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l := newLog()
		wlOK(t, "Commit on an idle log", l.Commit())
		flCommitted(t, l, "empty commit", nil)
		wlWantExec(t, "Append after an empty Commit", l.Append(flRecs(1, 210)[0]))
		wlWantExec(t, "Commit after an empty Commit", l.Commit())
		wlWantExec(t, "Discard after an empty Commit", l.Discard())
		flCommitted(t, l, "empty commit after refused calls", nil)
		wlOK(t, "Truncate", l.Truncate())
		wlIsIdle(t, l, "after Truncate")
	})
}

func TestBothDiscard(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l := newLog()
		wlAppendAll(t, l, flRecs(4, 220))
		wlOK(t, "Discard on an open log", l.Discard())
		flCommittedErr(t, l, "after Discard")
		wlIsIdle(t, l, "after Discard")
		r := flRecs(1, 221)
		want := flCloneAll(r)
		wlAppendAll(t, l, r)
		wlOK(t, "Commit", l.Commit())
		flCommitted(t, l, "only r'", want)

		l = newLog()
		wlOK(t, "Discard on an idle log", l.Discard())
		wlOK(t, "Discard on an idle log again", l.Discard())
		wlIsIdle(t, l, "after Discard on idle")
	})
}

func TestBothTruncate(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l := newLog()
		wlOK(t, "Truncate on a new log", l.Truncate())
		for c := range 4 {
			rs := flRecs(1+c, 230+c)
			want := flCloneAll(rs)
			wlAppendAll(t, l, rs)
			wlOK(t, "Commit", l.Commit())
			flCommitted(t, l, fmt.Sprintf("cycle %d", c), want)
			wlOK(t, "Truncate", l.Truncate())
			flCommittedErr(t, l, "after Truncate")
			wlOK(t, "Truncate again", l.Truncate())
		}
	})
}

func TestBothRefusals(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		// Idle: Committed refused.
		l := newLog()
		flCommittedErr(t, l, "idle")
		// Open: Committed and Truncate refused, records kept.
		rs := flRecs(3, 240)
		want := flCloneAll(rs)
		wlAppendAll(t, l, rs[:2])
		flCommittedErr(t, l, "open")
		wlWantExec(t, "Truncate on an open log", l.Truncate())
		wlOK(t, "Append after refused Truncate", l.Append(rs[2]))
		wlOK(t, "Commit", l.Commit())
		// Committed: Append, Commit, Discard refused, records kept.
		wlWantExec(t, "Append on a committed log", l.Append(flRecs(1, 241)[0]))
		wlWantExec(t, "Commit on a committed log", l.Commit())
		wlWantExec(t, "Discard on a committed log", l.Discard())
		flCommitted(t, l, "after refused calls", want)
	})
}

func TestBothEmptyDataRefused(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		for name, data := range map[string][]byte{"nil": nil, "empty": {}, "empty with spare cap": make([]byte, 0, 8)} {
			l := newLog()
			n := l.NextLSN()
			wlWantExec(t, "Append of "+name+" Data on an idle log", l.Append(wal.Record{File: 1, Table: "t", Data: data}))
			if got := l.NextLSN(); got != n {
				t.Fatalf("refused Append of %s Data moved NextLSN from %d to %d", name, n, got)
			}
			wlIsIdle(t, l, "after refused Append")

			rs := flRecs(2, 250)
			want := flCloneAll(rs)
			wlOK(t, "Append", l.Append(rs[0]))
			wlWantExec(t, "Append of "+name+" Data on an open log", l.Append(wal.Record{File: 1, Table: "t", Data: data}))
			wlOK(t, "Append", l.Append(rs[1]))
			wlOK(t, "Commit", l.Commit())
			flCommitted(t, l, "refused record skipped", want)
		}
	})
}

func TestBothCopies(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l := newLog()
		buf := make([]byte, 6)
		var want []wal.Record
		for i := range 4 {
			for j := range buf {
				buf[j] = byte(0x10*(i+1) + j)
			}
			r := wal.Record{File: storage.FileID(i), Table: "t", Data: buf}
			wlOK(t, fmt.Sprintf("Append #%d", i), l.Append(r))
			want = append(want, flClone(r))
		}
		spare := make([]byte, 4, 64)
		copy(spare, []byte{1, 2, 3, 4})
		wlOK(t, "Append spare", l.Append(wal.Record{File: 5, Table: "s", Data: spare}))
		want = append(want, wal.Record{File: 5, Table: "s", Data: []byte{1, 2, 3, 4}})
		_ = append(spare, 0xAA)
		spare[0] = 0xCC
		for j := range buf {
			buf[j] = 0xEE
		}
		wlOK(t, "Commit", l.Commit())
		for j := range buf {
			buf[j] = 0xDD
		}
		got := wlDrain(t, wlCursor(t, l, "first"), "first")
		flSame(t, "first", got, want)
		for _, r := range got {
			for j := range r.Data {
				r.Data[j] ^= 0xFF
			}
			_ = append(r.Data, 0xAB)
		}
		flCommitted(t, l, "after changing Next's Data", want)
	})
}

func TestBothCursors(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l := newLog()
		rs := flRecs(5, 260)
		want := flCloneAll(rs)
		wlAppendAll(t, l, rs)
		wlOK(t, "Commit", l.Commit())
		a := wlCursor(t, l, "a")
		b := wlCursor(t, l, "b")
		var ga, gb []wal.Record
		for range want {
			r, ok, err := a.Next()
			wlOK(t, "a.Next", err)
			if !ok {
				t.Fatal("cursor a ended early")
			}
			ga = append(ga, r)
			if len(ga)%2 == 0 {
				r, ok, err := b.Next()
				wlOK(t, "b.Next", err)
				if !ok {
					t.Fatal("cursor b ended early")
				}
				gb = append(gb, r)
			}
		}
		ga = append(ga, wlDrain(t, a, "a tail")...)
		gb = append(gb, wlDrain(t, b, "b tail")...)
		flSame(t, "a", ga, want)
		flSame(t, "b", gb, want)

		c := wlCursor(t, l, "c")
		_, _, err := c.Next()
		wlOK(t, "c.Next", err)
		wlOK(t, "Truncate", l.Truncate())
		wlNextFails(t, c, "after Truncate")
		// The next statement has the same shape: only invalidation keeps the
		// stale cursor from reading it.
		rs2 := flRecs(5, 261)
		wlAppendAll(t, l, rs2)
		wlNextFails(t, c, "while the next statement is open")
		wlOK(t, "Commit", l.Commit())
		wlNextFails(t, c, "after the next statement committed")
		flCommitted(t, l, "new cursor", flCloneAll(rs2))
	})
}

func TestBothLogsIndependent(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		a, b := newLog(), newLog()
		ra := flRecs(2, 270)
		wantA := flCloneAll(ra)
		wlAppendAll(t, a, ra)
		wlOK(t, "a.Commit", a.Commit())
		wlIsIdle(t, b, "b while a is committed")
		rb := flRecs(3, 271)
		wantB := flCloneAll(rb)
		wlAppendAll(t, b, rb)
		wlOK(t, "b.Commit", b.Commit())
		flCommitted(t, a, "a", wantA)
		flCommitted(t, b, "b", wantB)
		wlOK(t, "b.Truncate", b.Truncate())
		flCommitted(t, a, "a after b.Truncate", wantA)
	})
}

func TestBothTenThousandRecords(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		const n = 10000
		l := newLog()
		var want []wal.Record
		for i := range n {
			size := 1 + i%61
			if i == 5000 {
				size = 1 << 20
			}
			r := wal.Record{File: storage.FileID(i % 7), Table: fmt.Sprintf("t%d", i%5), Data: wlData(i, size)}
			want = append(want, flClone(r))
			wlOK(t, fmt.Sprintf("Append #%d", i), l.Append(r))
			for j := range r.Data {
				r.Data[j] = 0
			}
		}
		wlOK(t, "Commit", l.Commit())
		flCommitted(t, l, "10000 records", want)
	})
}

// --- acceptance 8: 1 MiB of Data, an empty Table ------------------------------------

func TestFileBigRecordAndEmptyTable(t *testing.T) {
	path := flPath(t)
	l := flOpen(t, path)
	rs := []wal.Record{
		{File: 1, Table: "", Data: wlData(1, 1<<20)},
		{File: 2, Table: "", Data: []byte{0x00}},
		{File: 3, Table: "t", Data: wlData(3, 1<<20+1)},
		{File: 4, Table: strings.Repeat("long_name_", 100), Data: wlData(4, 1)},
		{File: 5, Table: "naïve 表", Data: wlData(5, 1<<20)},
		{File: 6, Table: "", Data: wlData(6, 1<<20)},
	}
	want := flAppend(t, l, rs)
	wlOK(t, "Commit", l.Commit())
	flCommittedFull(t, l, "in session", want)
	l = flReopen(t, l, path)
	flCommittedFull(t, l, "after reopen", flFileZero(want))
}

// --- acceptance 9: Open errors, Close ---------------------------------------------------

func TestFileOpenMissingDirectory(t *testing.T) {
	flOpenErr(t, "Open in a missing directory", filepath.Join(t.TempDir(), "missing", "wal"))
}

func TestFileOpenDirectory(t *testing.T) {
	dir := t.TempDir()
	flOpenErr(t, "Open of a directory", dir)
	sub := filepath.Join(dir, "wal")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	flOpenErr(t, "Open of a directory named wal", sub)
}

func TestFileOpenRandomBytes(t *testing.T) {
	path := flPath(t)
	for seed := range 20 {
		b := make([]byte, 100)
		rand.New(rand.NewSource(int64(1000 + seed))).Read(b)
		flWriteFile(t, path, b)
		flOpenErr(t, fmt.Sprintf("Open of 100 random bytes (seed %d)", seed), path)
	}
}

func TestFileOpenCorruptHeader(t *testing.T) {
	// A header-only log. Each one-byte flip either breaks the magic or the
	// checksum (an error), or lands outside both and changes nothing the log
	// reads (idle, the same NextLSN as the intact file). It never yields a
	// log with a different next LSN.
	hdr := flHeaderSize(t)
	path := flPath(t)
	l := flOpen(t, path)
	flAppend(t, l, flRecs(1, 280))
	wlOK(t, "Commit", l.Commit())
	wlOK(t, "Truncate", l.Truncate())
	flClose(t, l)
	good := flReadFile(t, path)
	if len(good) != hdr {
		t.Fatalf("header-only log is %d bytes here and %d in another log", len(good), hdr)
	}
	l = flOpen(t, path)
	goodNext := l.NextLSN()
	if goodNext <= 1 {
		t.Fatalf("NextLSN of a reopened header-only log after LSN 1 was committed = %d, want > 1", goodNext)
	}
	flClose(t, l)
	errs := 0
	for i := range good {
		for _, mask := range []byte{0x01, 0x80, 0xFF} {
			b := bytes.Clone(good)
			b[i] ^= mask
			flWriteFile(t, path, b)
			l, err := wal.Open(path)
			if err != nil {
				wlWantExec(t, fmt.Sprintf("Open with header byte %d xor %#x", i, mask), err)
				errs++
				continue
			}
			if got := l.NextLSN(); got != goodNext {
				t.Fatalf("header byte %d xor %#x: Open succeeded with NextLSN %d, want an error or NextLSN %d", i, mask, got, goodNext)
			}
			flCommittedErr(t, l, fmt.Sprintf("header byte %d xor %#x", i, mask))
			_ = l.Close()
		}
	}
	if errs == 0 {
		t.Fatal("no flipped header byte made Open fail")
	}
	b := bytes.Clone(good)
	for i := range b {
		b[i] ^= 0xFF
	}
	flWriteFile(t, path, b)
	flOpenErr(t, "Open with every header byte flipped", path)

	// The uncorrupted header still opens.
	flWriteFile(t, path, good)
	l = flOpen(t, path)
	if got := l.NextLSN(); got != goodNext {
		t.Fatalf("NextLSN of the intact header-only log = %d, want %d as before", got, goodNext)
	}
}

func TestFileClosedRefusesEverything(t *testing.T) {
	setups := map[string]func(t *testing.T, l *wal.Log){
		"idle": func(t *testing.T, l *wal.Log) {},
		"open": func(t *testing.T, l *wal.Log) { wlAppendAll(t, l, flRecs(2, 290)) },
		"committed": func(t *testing.T, l *wal.Log) {
			wlAppendAll(t, l, flRecs(2, 291))
			wlOK(t, "Commit", l.Commit())
		},
		"after a cycle": func(t *testing.T, l *wal.Log) {
			wlAppendAll(t, l, flRecs(2, 292))
			wlOK(t, "Commit", l.Commit())
			wlOK(t, "Truncate", l.Truncate())
		},
	}
	for name, setup := range setups {
		t.Run(name, func(t *testing.T) {
			path := flPath(t)
			l := flOpen(t, path)
			setup(t, l)
			flClose(t, l)
			for round := range 2 {
				what := fmt.Sprintf("round %d after Close", round)
				wlWantExec(t, what+": Append", l.Append(flRecs(1, 293)[0]))
				wlWantExec(t, what+": Commit", l.Commit())
				wlWantExec(t, what+": Discard", l.Discard())
				_, err := l.Committed()
				wlWantExec(t, what+": Committed()", err)
				wlWantExec(t, what+": Truncate", l.Truncate())
				wlOK(t, what+": Close again", l.Close())
			}
		})
	}
}

func TestFileClosedLeavesFileAsItWas(t *testing.T) {
	// Calls refused after Close don't reach the file.
	path := flPath(t)
	l := flOpen(t, path)
	want := flAppend(t, l, flRecs(2, 295))
	wlOK(t, "Commit", l.Commit())
	flClose(t, l)
	wlWantExec(t, "Truncate after Close", l.Truncate())
	l2 := flOpen(t, path)
	flCommittedFull(t, l2, "reopened", flFileZero(want))
}

// --- acceptance 10: the memory log ------------------------------------------------------

func TestMemKeepsTableLeavesLSNZero(t *testing.T) {
	l := wal.NewMem()
	if got := l.NextLSN(); got != 0 {
		t.Fatalf("NextLSN on a new memory log = %d, want 0", got)
	}
	rs := []wal.Record{
		{File: 3, Table: "users", LSN: 42, Data: wlData(1, 5)},
		{File: 0, Table: "", LSN: 1, Data: wlData(2, 3)},
		{File: 7, Table: "orders", LSN: 1 << 63, Data: wlData(3, 9)},
	}
	want := make([]wal.Record, len(rs))
	for i, r := range rs {
		want[i] = flClone(r)
		want[i].LSN = 0
	}
	wlAppendAll(t, l, rs)
	if got := l.NextLSN(); got != 0 {
		t.Fatalf("NextLSN after Appends on a memory log = %d, want 0", got)
	}
	wlOK(t, "Commit", l.Commit())
	flCommittedFull(t, l, "memory log", want)
	wlOK(t, "Truncate", l.Truncate())
	if got := l.NextLSN(); got != 0 {
		t.Fatalf("NextLSN after Truncate on a memory log = %d, want 0", got)
	}
	// Table is copied with the record, whatever the caller does afterwards.
	r := wal.Record{File: 1, Table: "t1", Data: wlData(4, 2)}
	wlOK(t, "Append", l.Append(r))
	r.Table = "changed"
	wlOK(t, "Commit", l.Commit())
	flCommittedFull(t, l, "second statement", []wal.Record{{File: 1, Table: "t1", Data: wlData(4, 2)}})
}
