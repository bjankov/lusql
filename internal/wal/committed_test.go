package wal_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"lusql/internal/dberr"
	"lusql/internal/wal"
)

// Step 71: wal.Committed(path) reports how many committed statements a log
// file holds (0 or 1, D-28), reading it O_RDONLY and decoding it as Open
// does (checksums, torn tail); a missing file is 0 (D-48, D-46).
//
// As in Step 60's tests, the byte layout is never parsed: files are made by
// a real log and damaged only in layout-free ways (cuts, flips, appended
// bytes). Where the answer depends on the decoding, wal.Open on a copy of
// the file is the oracle: Committed must say 1 exactly when Open's log has
// a committed statement, and fail with the same D-46 kind exactly when Open
// fails. Every call is checked to leave the file and its directory as they
// were: bytes, mode and modification time.

// --- helpers ----------------------------------------------------------------

type cmState struct {
	exists bool
	data   []byte
	mode   fs.FileMode
	mtime  time.Time
}

func cmStat(t *testing.T, path string) cmState {
	t.Helper()
	st, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return cmState{}
	}
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	s := cmState{exists: true, mode: st.Mode(), mtime: st.ModTime()}
	if !st.IsDir() {
		if s.data, err = os.ReadFile(path); err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
	}
	return s
}

func cmSameState(t *testing.T, what, path string, before cmState) {
	t.Helper()
	after := cmStat(t, path)
	if after.exists != before.exists {
		t.Fatalf("%s: %s exists went from %v to %v", what, path, before.exists, after.exists)
	}
	if after.mode != before.mode || !after.mtime.Equal(before.mtime) {
		t.Fatalf("%s: %s mode/mtime changed from %v %v to %v %v", what, path, before.mode, before.mtime, after.mode, after.mtime)
	}
	if !bytes.Equal(after.data, before.data) {
		t.Fatalf("%s: %s bytes changed (%d before, %d after)", what, path, len(before.data), len(after.data))
	}
}

// cmCall runs Committed(path) and checks that neither path nor its
// directory changed.
func cmCall(t *testing.T, what, path string) (int, error) {
	t.Helper()
	dir := filepath.Dir(path)
	fBefore, dBefore := cmStat(t, path), cmStat(t, dir)
	names := cmNames(t, dir)
	n, err := wal.Committed(path)
	cmSameState(t, what+": file", path, fBefore)
	cmSameState(t, what+": directory", dir, dBefore)
	if got := cmNames(t, dir); fmt.Sprint(got) != fmt.Sprint(names) {
		t.Fatalf("%s: directory went from %v to %v", what, names, got)
	}
	return n, err
}

func cmNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// cmWant checks Committed(path) returns n and no error.
func cmWant(t *testing.T, what, path string, n int) {
	t.Helper()
	got, err := cmCall(t, what, path)
	if err != nil {
		t.Fatalf("%s: Committed: %v", what, err)
	}
	if got != n {
		t.Fatalf("%s: Committed = %d, want %d", what, got, n)
	}
}

// cmKind classifies err by its D-46 kind.
func cmKind(err error) string {
	var pe *dberr.ParseError
	var be *dberr.BindError
	var te *dberr.TypeError
	var ee *dberr.ExecError
	switch {
	case err == nil:
		return "nil"
	case errors.As(err, &pe):
		return "ParseError"
	case errors.As(err, &be):
		return "BindError"
	case errors.As(err, &te):
		return "TypeError"
	case errors.As(err, &ee):
		return "ExecError"
	default:
		return fmt.Sprintf("other %T", err)
	}
}

// cmOracle opens a copy of b with wal.Open and returns how many committed
// statements its log holds, or Open's error.
func cmOracle(t *testing.T, b []byte) (int, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wal")
	flWriteFile(t, path, b)
	l, err := wal.Open(path)
	if err != nil {
		return 0, err
	}
	defer l.Close()
	if _, err := l.Committed(); err != nil {
		return 0, nil
	}
	return 1, nil
}

// cmAgrees writes b to path and checks Committed agrees with Open on it.
// It returns Committed's count.
func cmAgrees(t *testing.T, what, path string, b []byte) int {
	t.Helper()
	flWriteFile(t, path, b)
	want, werr := cmOracle(t, b)
	got, err := cmCall(t, what, path)
	if cmKind(err) != cmKind(werr) {
		t.Fatalf("%s: Committed error %v (%s), wal.Open error %v (%s): want the same kind", what, err, cmKind(err), werr, cmKind(werr))
	}
	if err == nil && got != want {
		t.Fatalf("%s: Committed = %d, wal.Open's log has %d committed statements", what, got, want)
	}
	return got
}

// cmCommittedFile writes a log at path with one committed statement of rs,
// not truncated.
func cmCommittedFile(t *testing.T, path string, rs []wal.Record) {
	t.Helper()
	l := flOpen(t, path)
	flAppend(t, l, rs)
	wlOK(t, "Commit", l.Commit())
	flClose(t, l)
}

// --- acceptance 7: 0 or 1, and the file unchanged ----------------------------------

func TestCommittedMissingFile(t *testing.T) {
	path := flPath(t)
	cmWant(t, "missing file", path, 0)
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Committed of a missing file left %s behind (%v)", path, err)
	}
}

func TestCommittedEmptyFile(t *testing.T) {
	path := flPath(t)
	flWriteFile(t, path, nil)
	cmWant(t, "empty file", path, 0)
}

func TestCommittedOneStatement(t *testing.T) {
	path := flPath(t)
	cmCommittedFile(t, path, flRecs(3, 700))
	cmWant(t, "committed statement", path, 1)
	// Asking again gives the same answer: nothing was consumed.
	cmWant(t, "committed statement, asked again", path, 1)
	// And the log still opens committed.
	l := flOpen(t, path)
	if _, err := l.Committed(); err != nil {
		t.Fatalf("wal.Open after Committed: log not committed: %v", err)
	}
}

func TestCommittedNoCommit(t *testing.T) {
	t.Run("records without COMMIT", func(t *testing.T) {
		path := flPath(t)
		l := flOpen(t, path)
		flAppend(t, l, flRecs(4, 710))
		flClose(t, l)
		cmWant(t, "records without COMMIT", path, 0)
	})
	t.Run("header only", func(t *testing.T) {
		path := flPath(t)
		l := flOpen(t, path)
		flAppend(t, l, flRecs(2, 711))
		wlOK(t, "Commit", l.Commit())
		wlOK(t, "Truncate", l.Truncate())
		flClose(t, l)
		cmWant(t, "header only, after Truncate", path, 0)
	})
	t.Run("new log", func(t *testing.T) {
		path := flPath(t)
		flClose(t, flOpen(t, path))
		cmWant(t, "a new log's file", path, 0)
	})
	t.Run("committed, truncated, then an unfinished statement", func(t *testing.T) {
		path := flPath(t)
		l := flOpen(t, path)
		flAppend(t, l, flRecs(5, 712))
		wlOK(t, "Commit", l.Commit())
		wlOK(t, "Truncate", l.Truncate())
		flAppend(t, l, flRecs(2, 713))
		flClose(t, l)
		cmWant(t, "last statement without COMMIT", path, 0)
	})
	t.Run("discarded statement", func(t *testing.T) {
		path := flPath(t)
		l := flOpen(t, path)
		flAppend(t, l, flRecs(3, 714))
		wlOK(t, "Discard", l.Discard())
		flClose(t, l)
		cmWant(t, "discarded statement", path, 0)
	})
}

// The COMMIT is the last thing in a committed file, so its last byte lies
// in the COMMIT record: flipped, the COMMIT fails its checksum.
func TestCommittedCommitFailsChecksum(t *testing.T) {
	path := flPath(t)
	cmCommittedFile(t, path, flRecs(3, 720))
	good := flReadFile(t, path)
	for _, mask := range []byte{0x01, 0x80, 0xFF} {
		b := bytes.Clone(good)
		b[len(b)-1] ^= mask
		flWriteFile(t, path, b)
		what := fmt.Sprintf("last byte xor %#x", mask)
		cmWant(t, what, path, 0)
		cmAgrees(t, what, path, b)
	}
}

// A torn tail: every cut of a committed file that loses part of it, down to
// the header alone, loses the COMMIT.
func TestCommittedTornTail(t *testing.T) {
	hdr := flHeaderSize(t)
	path := flPath(t)
	cmCommittedFile(t, path, flRecs(3, 730))
	full := flReadFile(t, path)
	for k := 1; k <= len(full)-hdr; k++ {
		b := full[:len(full)-k]
		flWriteFile(t, path, b)
		what := fmt.Sprintf("file cut by %d of %d bytes", k, len(full))
		cmWant(t, what, path, 0)
		if k%7 == 1 {
			cmAgrees(t, what, path, b)
		}
	}
}

// A flipped byte inside a record before the COMMIT stops decoding there, so
// the COMMIT is never reached.
func TestCommittedFlippedRecord(t *testing.T) {
	rs := flRecs(3, 740)
	rs[0].Table, rs[0].Data = "a", []byte{0x11}
	rs[1].Table, rs[1].Data = "b", wlData(741, 9000)
	rs[2].Table, rs[2].Data = "c", []byte{0x22}
	path := flPath(t)
	cmCommittedFile(t, path, rs)
	full := flReadFile(t, path)
	mid := len(full) / 2
	for _, d := range []int{-2000, 0, 2000} {
		b := bytes.Clone(full)
		b[mid+d] ^= 0x80
		what := fmt.Sprintf("byte %d of %d flipped", mid+d, len(full))
		if n := cmAgrees(t, what, path, b); n != 0 {
			t.Fatalf("%s: Committed = %d, want 0", what, n)
		}
	}
}

// Bytes after an intact COMMIT don't hide it.
func TestCommittedGarbageAfterCommit(t *testing.T) {
	path := flPath(t)
	cmCommittedFile(t, path, flRecs(2, 750))
	full := flReadFile(t, path)
	for _, n := range []int{1, 5, 17, 4096} {
		tail := make([]byte, n)
		rand.New(rand.NewSource(int64(n))).Read(tail)
		b := append(bytes.Clone(full), tail...)
		what := fmt.Sprintf("%d random bytes after COMMIT", n)
		if got := cmAgrees(t, what, path, b); got != 1 {
			t.Fatalf("%s: Committed = %d, want 1", what, got)
		}
	}
}

// Only the last statement counts: a long committed statement followed by a
// short one is still one committed statement.
func TestCommittedAfterSeveralStatements(t *testing.T) {
	path := flPath(t)
	l := flOpen(t, path)
	big := flRecs(4, 760)
	for i := range big {
		big[i].Data = wlData(760+i, 2000)
	}
	flAppend(t, l, big)
	wlOK(t, "Commit", l.Commit())
	wlOK(t, "Truncate", l.Truncate())
	flAppend(t, l, flRecs(1, 761))
	wlOK(t, "Commit", l.Commit())
	flClose(t, l)
	cmWant(t, "second statement committed", path, 1)
}

// D-48: the file is opened O_RDONLY, so a file and directory without write
// permission are read, and a missing file in such a directory is 0.
func TestCommittedNoWritePermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "wal")
	cmCommittedFile(t, path, flRecs(2, 770))
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	cmWant(t, "read-only committed file", path, 1)
	cmWant(t, "missing file in a read-only directory", filepath.Join(dir, "other"), 0)

	dir2 := t.TempDir()
	empty := filepath.Join(dir2, "wal")
	flWriteFile(t, empty, nil)
	if err := os.Chmod(empty, 0o444); err != nil {
		t.Fatal(err)
	}
	cmWant(t, "read-only empty file", empty, 0)
}

// --- acceptance 8: a corrupt header gives Open's error kind ------------------------

func TestCommittedCorruptHeader(t *testing.T) {
	hdr := flHeaderSize(t)
	path := flPath(t)
	cmCommittedFile(t, path, flRecs(2, 780))
	good := flReadFile(t, path)
	errs := 0
	for i := range hdr {
		for _, mask := range []byte{0x01, 0x80, 0xFF} {
			b := bytes.Clone(good)
			b[i] ^= mask
			what := fmt.Sprintf("header byte %d xor %#x", i, mask)
			flWriteFile(t, path, b)
			if _, err := cmOracle(t, b); err != nil {
				errs++
			}
			cmAgrees(t, what, path, b)
		}
	}
	if errs == 0 {
		t.Fatal("test bug: no flipped header byte made wal.Open fail")
	}
	// Every header byte flipped.
	b := bytes.Clone(good)
	for i := range hdr {
		b[i] ^= 0xFF
	}
	cmAgrees(t, "every header byte flipped", path, b)
	_, err := cmCall(t, "every header byte flipped", path)
	wlWantExec(t, "Committed with every header byte flipped", err)
}

func TestCommittedShortOrRandomFile(t *testing.T) {
	hdr := flHeaderSize(t)
	path := flPath(t)
	cmCommittedFile(t, path, flRecs(1, 790))
	good := flReadFile(t, path)
	for n := 1; n < hdr; n++ {
		cmAgrees(t, fmt.Sprintf("file cut to %d bytes", n), path, good[:n])
	}
	flWriteFile(t, path, good[:1])
	_, err := cmCall(t, "1-byte file", path)
	wlWantExec(t, "Committed of a 1-byte file", err)
	for seed := range 10 {
		b := make([]byte, 100)
		rand.New(rand.NewSource(int64(2000 + seed))).Read(b)
		what := fmt.Sprintf("100 random bytes (seed %d)", seed)
		cmAgrees(t, what, path, b)
		_, err := cmCall(t, what, path)
		wlWantExec(t, "Committed of "+what, err)
	}
}
