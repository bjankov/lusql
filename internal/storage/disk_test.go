package storage_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 56: disk files for the buffer pool, with page checksums (D-23, D-24,
// D-29, D-31, D-14, D-19, D-46; Phase 7 conventions: files, page checksums,
// force).
//
// Page header bytes 4..6 hold the format version (u16 LE, 1) and 6..10 the
// CRC32 (u32 LE, crc32.ChecksumIEEE of the page with bytes 6..10 zero) on
// every durable page the pool writes. Eviction is Step 57, so these tests
// never assert residency or memory.

// --- helpers ----------------------------------------------------------------

const dkFrames = 64

// dkWantExec fails unless err is a *dberr.ExecError.
func dkWantExec(t *testing.T, what string, err error) *dberr.ExecError {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: got nil error, want *dberr.ExecError", what)
	}
	var ee *dberr.ExecError
	if !errors.As(err, &ee) {
		t.Fatalf("%s: got %T (%v), want *dberr.ExecError", what, err, err)
	}
	return ee
}

// dkWantText fails unless err's text holds every part.
func dkWantText(t *testing.T, what string, err error, parts ...string) {
	t.Helper()
	for _, s := range parts {
		if !strings.Contains(err.Error(), s) {
			t.Fatalf("%s: error %q does not hold %q", what, err.Error(), s)
		}
	}
}

func dkPinned0(t *testing.T, p *storage.Pool, what string) {
	t.Helper()
	if n := p.Pinned(); n != 0 {
		t.Fatalf("after %s: Pinned() = %d, want 0", what, n)
	}
}

func dkOpen(t *testing.T, dir string) *storage.Pool {
	t.Helper()
	p, err := storage.OpenPool(dir, dkFrames)
	if err != nil {
		t.Fatalf("OpenPool(%q, %d): %v", dir, dkFrames, err)
	}
	if p == nil {
		t.Fatalf("OpenPool(%q): nil pool", dir)
	}
	return p
}

func dkClose(t *testing.T, p *storage.Pool) {
	t.Helper()
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func dkCreate(t *testing.T, p *storage.Pool, name string, kind storage.FileKind) storage.FileID {
	t.Helper()
	f, err := p.CreateNamed(name, kind)
	dkPinned0(t, p, "CreateNamed")
	if err != nil {
		t.Fatalf("CreateNamed(%q, %d): %v", name, kind, err)
	}
	return f
}

func dkOpenNamed(t *testing.T, p *storage.Pool, name string) storage.FileID {
	t.Helper()
	f, err := p.OpenNamed(name)
	dkPinned0(t, p, "OpenNamed")
	if err != nil {
		t.Fatalf("OpenNamed(%q): %v", name, err)
	}
	return f
}

func dkNumPages(t *testing.T, p *storage.Pool, f storage.FileID) int {
	t.Helper()
	n, err := p.NumPages(f)
	dkPinned0(t, p, "NumPages")
	if err != nil {
		t.Fatalf("NumPages(%d): %v", f, err)
	}
	return n
}

func dkFlush(t *testing.T, p *storage.Pool, f storage.FileID) {
	t.Helper()
	err := p.FlushFile(f)
	dkPinned0(t, p, "FlushFile")
	if err != nil {
		t.Fatalf("FlushFile(%d): %v", f, err)
	}
}

// dkPage is page k's test content: every byte depends on k and its offset,
// and no two pages are equal.
func dkPage(k int) []byte {
	b := make([]byte, storage.PageSize)
	for i := range b {
		b[i] = byte(i*7 + k*31 + 1 + i/251)
	}
	return b
}

// dkAllocWrite allocates a page of f, copies data into it and releases it.
func dkAllocWrite(t *testing.T, p *storage.Pool, f storage.FileID, data []byte) storage.PageID {
	t.Helper()
	h, err := p.Allocate(f)
	if err != nil {
		t.Fatalf("Allocate(%d): %v", f, err)
	}
	if n := copy(h.Data(), data); n != storage.PageSize {
		t.Fatalf("Allocate: page holds %d bytes", n)
	}
	id := h.ID()
	h.Release()
	dkPinned0(t, p, "Allocate+Release")
	return id
}

// dkWrite overwrites page id of f with data.
func dkWrite(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID, data []byte) {
	t.Helper()
	h, err := p.Fetch(f, id)
	if err != nil {
		t.Fatalf("Fetch(%d, %d): %v", f, id, err)
	}
	copy(h.Data(), data)
	h.Release()
	dkPinned0(t, p, "Fetch+Release")
}

// dkRead returns a copy of page id of f.
func dkRead(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID) []byte {
	t.Helper()
	h, err := p.Fetch(f, id)
	if err != nil {
		dkPinned0(t, p, "failed Fetch")
		t.Fatalf("Fetch(%d, %d): %v", f, id, err)
	}
	got := slices.Clone(h.Data())
	h.Release()
	dkPinned0(t, p, "Fetch+Release")
	if len(got) != storage.PageSize {
		t.Fatalf("Fetch(%d, %d): %d bytes", f, id, len(got))
	}
	return got
}

// dkFetchFails fetches page id of f, which must return a *dberr.ExecError
// and leave nothing pinned.
func dkFetchFails(t *testing.T, p *storage.Pool, f storage.FileID, id storage.PageID, what string) error {
	t.Helper()
	h, err := p.Fetch(f, id)
	if err == nil && h != nil {
		h.Release()
	}
	dkPinned0(t, p, "failed Fetch: "+what)
	dkWantExec(t, what, err)
	return err
}

// dkStamped is data as the pool writes it: version 1 at 4..6 and the CRC at
// 6..10.
func dkStamped(data []byte) []byte {
	b := slices.Clone(data)
	binary.LittleEndian.PutUint16(b[4:6], 1)
	dkSeal(b)
	return b
}

// dkCRC is the page's CRC: crc32.ChecksumIEEE with bytes 6..10 as zero.
func dkCRC(page []byte) uint32 {
	b := slices.Clone(page)
	clear(b[6:10])
	return crc32.ChecksumIEEE(b)
}

// dkSeal writes page's correct CRC into bytes 6..10.
func dkSeal(page []byte) {
	binary.LittleEndian.PutUint32(page[6:10], dkCRC(page))
}

func dkSame(t *testing.T, what string, got, want []byte) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d bytes, want %d", what, len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s: byte %d = %#x, want %#x", what, i, got[i], want[i])
		}
	}
}

func dkSize(t *testing.T, path string) int64 {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return st.Size()
}

func dkExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// dkNames lists dir's entries.
func dkNames(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// dkDurableFile writes n pages (dkPage(0..n-1)) to durable file name in dir
// through a pool, flushes and closes it, and returns the pages as written.
func dkDurableFile(t *testing.T, dir, name string, n int) [][]byte {
	t.Helper()
	p := dkOpen(t, dir)
	f := dkCreate(t, p, name, storage.Durable)
	var pages [][]byte
	for k := 0; k < n; k++ {
		pg := dkPage(k)
		if id := dkAllocWrite(t, p, f, pg); int(id) != k {
			t.Fatalf("Allocate %d: id %d", k, id)
		}
		pages = append(pages, pg)
	}
	dkFlush(t, p, f)
	dkClose(t, p)
	return pages
}

// --- OpenPool ---------------------------------------------------------------

func TestDiskOpenPoolCreatesMissingDir(t *testing.T) {
	base := t.TempDir()
	for _, dir := range []string{
		filepath.Join(base, "one"),
		filepath.Join(base, "two", "deep"),
	} {
		p, err := storage.OpenPool(dir, 8)
		if err != nil {
			t.Fatalf("OpenPool(%q, 8): %v", dir, err)
		}
		st, err := os.Stat(dir)
		if err != nil || !st.IsDir() {
			t.Fatalf("OpenPool(%q) did not create the directory (%v)", dir, err)
		}
		f := dkCreate(t, p, "t.heap", storage.Durable)
		dkAllocWrite(t, p, f, dkPage(1))
		dkFlush(t, p, f)
		dkClose(t, p)
		if got := dkSize(t, filepath.Join(dir, "t.heap")); got != storage.PageSize {
			t.Fatalf("%s: file is %d bytes, want %d", dir, got, storage.PageSize)
		}
	}
}

func TestDiskOpenPoolExistingDirKeepsFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "other"), []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := dkOpen(t, dir)
	dkClose(t, p)
	got, err := os.ReadFile(filepath.Join(dir, "other"))
	if err != nil || string(got) != "keep me" {
		t.Fatalf("existing file changed: %q, %v", got, err)
	}
}

func TestDiskOpenPoolFrames(t *testing.T) {
	for _, frames := range []int{7, 0, -1} {
		dir := filepath.Join(t.TempDir(), "x", "data")
		p, err := storage.OpenPool(dir, frames)
		dkWantExec(t, fmt.Sprintf("OpenPool(frames %d)", frames), err)
		if p != nil {
			t.Fatalf("OpenPool(frames %d): non-nil pool with error", frames)
		}
		if dkExists(dir) || dkExists(filepath.Dir(dir)) {
			t.Fatalf("OpenPool(frames %d) created the directory", frames)
		}
	}
	dir := filepath.Join(t.TempDir(), "eight")
	p, err := storage.OpenPool(dir, 8)
	if err != nil {
		t.Fatalf("OpenPool(8 frames): %v", err)
	}
	f := dkCreate(t, p, "a", storage.Durable)
	for k := 0; k < 8; k++ {
		dkAllocWrite(t, p, f, dkPage(k))
	}
	for k := 0; k < 8; k++ {
		dkSame(t, fmt.Sprintf("8 frames: page %d", k), dkRead(t, p, f, storage.PageID(k)), dkPage(k))
	}
	dkClose(t, p)
}

func TestDiskOpenPoolOnRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plain")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := storage.OpenPool(path, 8)
	dkWantExec(t, "OpenPool on a regular file", err)
	if p != nil {
		t.Fatalf("OpenPool on a regular file: non-nil pool with error")
	}
	if got, _ := os.ReadFile(path); string(got) != "x" {
		t.Fatalf("OpenPool changed the regular file: %q", got)
	}
}

// --- durable round trip and CRC ---------------------------------------------

func TestDiskDurableRoundTrip(t *testing.T) {
	dir := t.TempDir()
	pages := dkDurableFile(t, dir, "five.heap", 5)
	path := filepath.Join(dir, "five.heap")
	if got := dkSize(t, path); got != 5*storage.PageSize {
		t.Fatalf("file is %d bytes, want %d", got, 5*storage.PageSize)
	}

	p := dkOpen(t, dir)
	f := dkOpenNamed(t, p, "five.heap")
	if n := dkNumPages(t, p, f); n != 5 {
		t.Fatalf("NumPages = %d, want 5", n)
	}
	for k, pg := range pages {
		got := dkRead(t, p, f, storage.PageID(k))
		if v := binary.LittleEndian.Uint16(got[4:6]); v != 1 {
			t.Fatalf("page %d: version %d, want 1", k, v)
		}
		if c, want := binary.LittleEndian.Uint32(got[6:10]), dkCRC(got); c != want {
			t.Fatalf("page %d: CRC %#x, want %#x", k, c, want)
		}
		dkSame(t, fmt.Sprintf("page %d", k), got, dkStamped(pg))
	}
	dkClose(t, p)
}

func TestDiskFlushedBytesOnDisk(t *testing.T) {
	dir := t.TempDir()
	pages := dkDurableFile(t, dir, "crc", 5)
	raw, err := os.ReadFile(filepath.Join(dir, "crc"))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 5*storage.PageSize {
		t.Fatalf("file is %d bytes", len(raw))
	}
	for k, pg := range pages {
		disk := raw[k*storage.PageSize : (k+1)*storage.PageSize]
		zero := slices.Clone(disk)
		clear(zero[6:10])
		if got, want := binary.LittleEndian.Uint32(disk[6:10]), crc32.ChecksumIEEE(zero); got != want {
			t.Fatalf("page %d on disk: CRC %#x, want %#x", k, got, want)
		}
		if v := binary.LittleEndian.Uint16(disk[4:6]); v != 1 {
			t.Fatalf("page %d on disk: version %d, want 1", k, v)
		}
		dkSame(t, fmt.Sprintf("page %d on disk", k), disk, dkStamped(pg))
	}
}

func TestDiskHandWrittenPageReads(t *testing.T) {
	dir := t.TempDir()
	var file []byte
	var want [][]byte
	for k := 0; k < 3; k++ {
		pg := bytes.Repeat([]byte{0xFF}, storage.PageSize)
		if k == 1 {
			pg = dkPage(9)
		}
		if k == 2 {
			pg = bytes.Repeat([]byte{0x01}, storage.PageSize)
		}
		binary.LittleEndian.PutUint16(pg[4:6], 1)
		dkSeal(pg)
		want = append(want, pg)
		file = append(file, pg...)
	}
	if err := os.WriteFile(filepath.Join(dir, "hand"), file, 0o644); err != nil {
		t.Fatal(err)
	}
	p := dkOpen(t, dir)
	f := dkOpenNamed(t, p, "hand")
	if n := dkNumPages(t, p, f); n != 3 {
		t.Fatalf("NumPages = %d, want 3", n)
	}
	for k := 2; k >= 0; k-- {
		dkSame(t, fmt.Sprintf("hand page %d", k), dkRead(t, p, f, storage.PageID(k)), want[k])
	}
	dkClose(t, p)
}

func TestDiskReflushWritesLatest(t *testing.T) {
	dir := t.TempDir()
	p := dkOpen(t, dir)
	f := dkCreate(t, p, "re", storage.Durable)
	dkAllocWrite(t, p, f, dkPage(0))
	dkAllocWrite(t, p, f, dkPage(1))
	dkFlush(t, p, f)
	dkWrite(t, p, f, 1, dkPage(50))
	dkAllocWrite(t, p, f, dkPage(2))
	dkFlush(t, p, f)
	dkClose(t, p)

	p = dkOpen(t, dir)
	f = dkOpenNamed(t, p, "re")
	if n := dkNumPages(t, p, f); n != 3 {
		t.Fatalf("NumPages = %d, want 3", n)
	}
	dkSame(t, "page 0", dkRead(t, p, f, 0), dkStamped(dkPage(0)))
	dkSame(t, "page 1", dkRead(t, p, f, 1), dkStamped(dkPage(50)))
	dkSame(t, "page 2", dkRead(t, p, f, 2), dkStamped(dkPage(2)))
	// A reopened file grows and keeps its pages.
	if id := dkAllocWrite(t, p, f, dkPage(3)); id != 3 {
		t.Fatalf("Allocate after reopen: id %d, want 3", id)
	}
	dkWrite(t, p, f, 0, dkPage(60))
	dkFlush(t, p, f)
	dkClose(t, p)

	p = dkOpen(t, dir)
	f = dkOpenNamed(t, p, "re")
	if n := dkNumPages(t, p, f); n != 4 {
		t.Fatalf("NumPages = %d, want 4", n)
	}
	for k, src := range []int{60, 50, 2, 3} {
		dkSame(t, fmt.Sprintf("page %d", k), dkRead(t, p, f, storage.PageID(k)), dkStamped(dkPage(src)))
	}
	dkClose(t, p)
}

func TestDiskFlushClearsDirty(t *testing.T) {
	p := dkOpen(t, t.TempDir())
	d := dkCreate(t, p, "d", storage.Durable)
	s := dkCreate(t, p, "s", storage.Scratch)
	for _, f := range []storage.FileID{d, s} {
		dkAllocWrite(t, p, f, dkPage(1))
		dkFlush(t, p, f)
		// Step 57 (decided 2026-12-10): FlushFile on a scratch file leaves
		// its pages dirty, so eviction still writes them.
		want := f == s
		dirty, err := p.IsDirty(f, 0)
		if err != nil || dirty != want {
			t.Fatalf("IsDirty(file %d) after FlushFile = %v, %v; want %v", f, dirty, err, want)
		}
	}
	dkClose(t, p)
}

func TestDiskCloseWritesNothing(t *testing.T) {
	dir := t.TempDir()
	p := dkOpen(t, dir)
	f := dkCreate(t, p, "nf", storage.Durable)
	dkAllocWrite(t, p, f, dkPage(1))
	g := dkCreate(t, p, "half", storage.Durable)
	dkAllocWrite(t, p, g, dkPage(2))
	dkFlush(t, p, g)
	dkWrite(t, p, g, 0, dkPage(3))
	dkAllocWrite(t, p, g, dkPage(4))
	dkClose(t, p)
	if got := dkSize(t, filepath.Join(dir, "nf")); got != 0 {
		t.Fatalf("unflushed file is %d bytes after Close, want 0", got)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "half"))
	if err != nil {
		t.Fatal(err)
	}
	dkSame(t, "flushed file after Close", raw, dkStamped(dkPage(2)))
}

// --- corruption ---------------------------------------------------------------

const dkCorruptPages = 12

// dkCorruptCase writes a 12-page durable file named name, lets mutate change
// page victim's bytes on disk, then checks that OpenNamed succeeds, Fetch of
// the victim fails with an error holding the file name, the page number and
// want, and every other page reads normally.
func dkCorruptCase(t *testing.T, what, name string, victim int, mutate func(page []byte), want string) {
	t.Helper()
	dir := t.TempDir()
	pages := dkDurableFile(t, dir, name, dkCorruptPages)
	path := filepath.Join(dir, name)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mutate(raw[victim*storage.PageSize : (victim+1)*storage.PageSize])
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	p := dkOpen(t, dir)
	f := dkOpenNamed(t, p, name)
	if n := dkNumPages(t, p, f); n != dkCorruptPages {
		t.Fatalf("%s: NumPages = %d, want %d", what, n, dkCorruptPages)
	}
	err = dkFetchFails(t, p, f, storage.PageID(victim), what)
	dkWantText(t, what, err, name, fmt.Sprint(victim), want)
	if want == "checksum mismatch" && strings.Contains(err.Error(), "unsupported format version") {
		t.Fatalf("%s: CRC is checked before the version, got %q", what, err.Error())
	}
	for k := dkCorruptPages - 1; k >= 0; k-- {
		if k == victim {
			continue
		}
		dkSame(t, fmt.Sprintf("%s: page %d", what, k), dkRead(t, p, f, storage.PageID(k)), dkStamped(pages[k]))
	}
	// The bad page is read from disk again, and checked again.
	err = dkFetchFails(t, p, f, storage.PageID(victim), what+" (again)")
	dkWantText(t, what+" (again)", err, want)
	dkClose(t, p)
}

func TestDiskCorruptByte(t *testing.T) {
	for _, off := range []int{0, 4, 6, 9, 10, 100, 4095} {
		what := fmt.Sprintf("byte %d changed", off)
		dkCorruptCase(t, what, "corrupt.heap", 11, func(pg []byte) { pg[off] ^= 0xFF }, "checksum mismatch")
	}
	// A single changed bit, and a change on the first page.
	dkCorruptCase(t, "bit flip", "bits.heap", 7, func(pg []byte) { pg[2000] ^= 0x10 }, "checksum mismatch")
	dkCorruptCase(t, "page 0", "first.heap", 0, func(pg []byte) { pg[300]++ }, "checksum mismatch")
}

func TestDiskCorruptAllZero(t *testing.T) {
	dkCorruptCase(t, "all-zero page", "zeros.heap", 11, func(pg []byte) { clear(pg) }, "checksum mismatch")
	dkCorruptCase(t, "all-zero page 3", "zeros3.heap", 3, func(pg []byte) { clear(pg) }, "checksum mismatch")
}

func TestDiskUnsupportedVersion(t *testing.T) {
	dkCorruptCase(t, "version 2", "v2.heap", 11, func(pg []byte) {
		binary.LittleEndian.PutUint16(pg[4:6], 2)
		dkSeal(pg)
	}, "unsupported format version 2")
	dkCorruptCase(t, "version 0", "v0.heap", 5, func(pg []byte) {
		binary.LittleEndian.PutUint16(pg[4:6], 0)
		dkSeal(pg)
	}, "unsupported format version 0")
	// Version 2 with a stale CRC fails the CRC first.
	dkCorruptCase(t, "version 2, stale CRC", "v2bad.heap", 11, func(pg []byte) {
		binary.LittleEndian.PutUint16(pg[4:6], 2)
	}, "checksum mismatch")
}

func TestDiskOpenHeapCorrupt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func([]byte)
		want   string
	}{
		{"crc", func(pg []byte) { pg[100] ^= 0x01 }, "checksum mismatch"},
		{"version", func(pg []byte) {
			binary.LittleEndian.PutUint16(pg[4:6], 2)
			dkSeal(pg)
		}, "unsupported format version 2"},
	} {
		dir := t.TempDir()
		p := dkOpen(t, dir)
		f := dkCreate(t, p, "t.heap", storage.Durable)
		h, err := storage.OpenHeap(p, f)
		if err != nil {
			t.Fatalf("OpenHeap on a new file: %v", err)
		}
		for i := 0; i < 60; i++ {
			if _, err := h.Insert(dkCols, dkRow(i, 200)); err != nil {
				t.Fatalf("Insert %d: %v", i, err)
			}
		}
		n := dkNumPages(t, p, f)
		if n < 3 {
			t.Fatalf("test bug: heap has %d pages", n)
		}
		dkFlush(t, p, f)
		dkClose(t, p)

		path := filepath.Join(dir, "t.heap")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		tc.mutate(raw[1*storage.PageSize : 2*storage.PageSize])
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		p = dkOpen(t, dir)
		f = dkOpenNamed(t, p, "t.heap")
		_, err = storage.OpenHeap(p, f)
		dkPinned0(t, p, "failed OpenHeap")
		dkWantExec(t, "OpenHeap on a corrupt file ("+tc.name+")", err)
		dkWantText(t, "OpenHeap on a corrupt file", err, "t.heap", tc.want)
		dkClose(t, p)
	}
}

// --- OpenNamed and CreateNamed errors ----------------------------------------

func TestDiskOpenNamedMissing(t *testing.T) {
	dir := t.TempDir()
	p := dkOpen(t, dir)
	_, err := p.OpenNamed("nosuch.heap")
	dkPinned0(t, p, "OpenNamed")
	dkWantExec(t, "OpenNamed of a missing file", err)
	dkWantText(t, "OpenNamed of a missing file", err, "nosuch.heap")
	if dkExists(filepath.Join(dir, "nosuch.heap")) {
		t.Fatalf("OpenNamed created the missing file")
	}
	dkClose(t, p)
}

func TestDiskOpenNamedBadSize(t *testing.T) {
	dir := t.TempDir()
	data := bytes.Repeat([]byte{0x01}, storage.PageSize+1)
	if err := os.WriteFile(filepath.Join(dir, "odd"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	p := dkOpen(t, dir)
	_, err := p.OpenNamed("odd")
	dkPinned0(t, p, "OpenNamed")
	dkWantExec(t, "OpenNamed of a 4097-byte file", err)
	dkClose(t, p)
	got, _ := os.ReadFile(filepath.Join(dir, "odd"))
	dkSame(t, "4097-byte file after OpenNamed", got, data)
}

func TestDiskOpenNamedEmpty(t *testing.T) {
	dir := t.TempDir()
	p := dkOpen(t, dir)
	dkCreate(t, p, "empty", storage.Durable)
	if got := dkSize(t, filepath.Join(dir, "empty")); got != 0 {
		t.Fatalf("CreateNamed(Durable) made a %d-byte file", got)
	}
	dkClose(t, p)
	p = dkOpen(t, dir)
	f := dkOpenNamed(t, p, "empty")
	if n := dkNumPages(t, p, f); n != 0 {
		t.Fatalf("NumPages of an empty file = %d", n)
	}
	dkClose(t, p)
}

func TestDiskOpenNamedAlreadyOpen(t *testing.T) {
	dir := t.TempDir()
	dkDurableFile(t, dir, "twice", 2)
	p := dkOpen(t, dir)
	f := dkOpenNamed(t, p, "twice")
	_, err := p.OpenNamed("twice")
	dkPinned0(t, p, "OpenNamed")
	dkWantExec(t, "second OpenNamed", err)

	g := dkCreate(t, p, "made", storage.Durable)
	_, err = p.OpenNamed("made")
	dkPinned0(t, p, "OpenNamed")
	dkWantExec(t, "OpenNamed of a file CreateNamed opened", err)
	// The open files still work.
	dkSame(t, "page 1", dkRead(t, p, f, 1), dkStamped(dkPage(1)))
	dkAllocWrite(t, p, g, dkPage(5))
	dkSame(t, "made page 0", dkRead(t, p, g, 0), dkPage(5))
	dkClose(t, p)
}

func TestDiskCreateDurableExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "exists")
	data := bytes.Repeat([]byte{0xFF, 0x01, 0x7E}, 3000)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	p := dkOpen(t, dir)
	_, err := p.CreateNamed("exists", storage.Durable)
	dkPinned0(t, p, "CreateNamed")
	dkWantExec(t, "CreateNamed(Durable) of an existing file", err)
	// A name already open in this pool is in use too.
	dkCreate(t, p, "open", storage.Durable)
	for _, kind := range []storage.FileKind{storage.Durable, storage.Scratch} {
		_, err = p.CreateNamed("open", kind)
		dkPinned0(t, p, "CreateNamed")
		dkWantExec(t, fmt.Sprintf("CreateNamed(%d) of an open name", kind), err)
	}
	dkClose(t, p)
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dkSame(t, "existing file", got, data)
}

func TestDiskInvalidNames(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "data")
	p := dkOpen(t, dir)
	for _, name := range []string{"", "a/b", ".", ".."} {
		for _, kind := range []storage.FileKind{storage.Durable, storage.Scratch} {
			_, err := p.CreateNamed(name, kind)
			dkPinned0(t, p, "CreateNamed")
			dkWantExec(t, fmt.Sprintf("CreateNamed(%q, %d)", name, kind), err)
		}
		_, err := p.OpenNamed(name)
		dkPinned0(t, p, "OpenNamed")
		dkWantExec(t, fmt.Sprintf("OpenNamed(%q)", name), err)
	}
	if got := dkNames(t, dir); len(got) != 0 {
		t.Fatalf("data directory holds %v, want nothing", got)
	}
	if got := dkNames(t, base); !slices.Equal(got, []string{"data"}) {
		t.Fatalf("parent directory holds %v, want [data]", got)
	}
	// Names with dots are fine.
	dkCreate(t, p, "t.i.idx", storage.Scratch)
	dkCreate(t, p, ".hidden", storage.Durable)
	dkCreate(t, p, "...", storage.Durable)
	dkClose(t, p)
	if got := dkNames(t, dir); !slices.Equal(got, []string{"...", ".hidden", "t.i.idx"}) {
		t.Fatalf("data directory holds %v", got)
	}
}

func TestDiskInvalidNamesSubdirExists(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := dkOpen(t, dir)
	for _, kind := range []storage.FileKind{storage.Durable, storage.Scratch} {
		_, err := p.CreateNamed("a/b", kind)
		dkWantExec(t, "CreateNamed(a/b) with a subdirectory a", err)
	}
	if got := dkNames(t, filepath.Join(dir, "a")); len(got) != 0 {
		t.Fatalf("subdirectory holds %v", got)
	}
	dkClose(t, p)
}

// --- scratch files ------------------------------------------------------------

func TestDiskScratch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "t.i.idx")
	if err := os.WriteFile(path, bytes.Repeat([]byte{0xFF}, 3*storage.PageSize), 0o644); err != nil {
		t.Fatal(err)
	}
	p := dkOpen(t, dir)
	f := dkCreate(t, p, "t.i.idx", storage.Scratch)
	if got := dkSize(t, path); got != 0 {
		t.Fatalf("CreateNamed(Scratch) left %d bytes, want 0", got)
	}
	if n := dkNumPages(t, p, f); n != 0 {
		t.Fatalf("NumPages of a new scratch file = %d", n)
	}
	for k := 0; k < 4; k++ {
		dkAllocWrite(t, p, f, dkPage(k))
	}
	dkFlush(t, p, f)
	if got := dkSize(t, path); got != 0 {
		t.Fatalf("scratch file is %d bytes after FlushFile, want 0", got)
	}
	for k := 0; k < 4; k++ {
		dkSame(t, fmt.Sprintf("scratch page %d", k), dkRead(t, p, f, storage.PageID(k)), dkPage(k))
	}
	dkWrite(t, p, f, 2, dkPage(40))
	dkFlush(t, p, f)
	dkSame(t, "scratch page 2 rewritten", dkRead(t, p, f, 2), dkPage(40))
	if n := dkNumPages(t, p, f); n != 4 {
		t.Fatalf("NumPages = %d, want 4", n)
	}
	// A new scratch name creates an empty file.
	dkCreate(t, p, "new.idx", storage.Scratch)
	if got := dkSize(t, filepath.Join(dir, "new.idx")); got != 0 {
		t.Fatalf("new scratch file is %d bytes", got)
	}
	dkClose(t, p)
	if got := dkSize(t, path); got != 0 {
		t.Fatalf("scratch file is %d bytes after Close, want 0", got)
	}
}

// --- DropFile -----------------------------------------------------------------

func TestDiskDropFile(t *testing.T) {
	dir := t.TempDir()
	dkDurableFile(t, dir, "gone.heap", 3)
	p := dkOpen(t, dir)
	f := dkOpenNamed(t, p, "gone.heap")
	dkRead(t, p, f, 1)
	if err := p.DropFile(f); err != nil {
		t.Fatalf("DropFile: %v", err)
	}
	dkPinned0(t, p, "DropFile")
	if dkExists(filepath.Join(dir, "gone.heap")) {
		t.Fatalf("DropFile left the file on disk")
	}
	_, err := p.OpenNamed("gone.heap")
	dkPinned0(t, p, "OpenNamed")
	dkWantExec(t, "OpenNamed of a dropped file", err)
	_, err = p.Fetch(f, 0)
	dkWantExec(t, "Fetch of a dropped file", err)

	g := dkCreate(t, p, "gone.heap", storage.Durable)
	if got := dkSize(t, filepath.Join(dir, "gone.heap")); got != 0 {
		t.Fatalf("recreated file is %d bytes, want 0", got)
	}
	if n := dkNumPages(t, p, g); n != 0 {
		t.Fatalf("recreated file: NumPages = %d, want 0", n)
	}
	dkClose(t, p)
	p = dkOpen(t, dir)
	g = dkOpenNamed(t, p, "gone.heap")
	if n := dkNumPages(t, p, g); n != 0 {
		t.Fatalf("recreated file after reopen: NumPages = %d, want 0", n)
	}
	dkClose(t, p)
}

func TestDiskDropScratchAndPinned(t *testing.T) {
	dir := t.TempDir()
	p := dkOpen(t, dir)
	s := dkCreate(t, p, "s.idx", storage.Scratch)
	dkAllocWrite(t, p, s, dkPage(1))
	h, err := p.Fetch(s, 0)
	if err != nil {
		t.Fatal(err)
	}
	dkWantExec(t, "DropFile with a pinned page", p.DropFile(s))
	if !dkExists(filepath.Join(dir, "s.idx")) {
		t.Fatalf("failed DropFile deleted the file")
	}
	h.Release()
	if err := p.DropFile(s); err != nil {
		t.Fatalf("DropFile: %v", err)
	}
	if dkExists(filepath.Join(dir, "s.idx")) {
		t.Fatalf("DropFile left the scratch file on disk")
	}
	dkPinned0(t, p, "DropFile")
	dkClose(t, p)
}

// --- a heap in a durable file -------------------------------------------------

var dkCols = []value.Kind{value.KindInt, value.KindText}

// dkText is a TEXT value of n bytes that depends on seed.
func dkText(seed, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + (i*13+seed*7+i/97)%26)
	}
	return string(b)
}

func dkRow(id, n int) []value.Value {
	return []value.Value{value.Int(int64(id)), value.Text(dkText(id, n))}
}

type dkHeapOp struct {
	del bool
	rid storage.RID
	row []value.Value
}

// dkScan returns every RID and row of h, in Scan order.
func dkScan(t *testing.T, p *storage.Pool, h *storage.Heap) ([]storage.RID, [][]value.Value) {
	t.Helper()
	c := h.Scan(dkCols)
	defer c.Close()
	var rids []storage.RID
	var rows [][]value.Value
	for {
		rid, row, ok, err := c.Next()
		if err != nil {
			t.Fatalf("Scan: %v", err)
		}
		if !ok {
			break
		}
		rids = append(rids, rid)
		rows = append(rows, row)
	}
	dkPinned0(t, p, "Scan")
	return rids, rows
}

func dkSameRow(t *testing.T, what string, got, want []value.Value) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d columns, want %d", what, len(got), len(want))
	}
	for i := range got {
		if got[i].Kind != want[i].Kind || got[i].I != want[i].I || got[i].S != want[i].S {
			g, w := got[i].S, want[i].S
			if len(g) > 40 {
				g = fmt.Sprintf("%s... (%d bytes)", g[:40], len(g))
			}
			if len(w) > 40 {
				w = fmt.Sprintf("%s... (%d bytes)", w[:40], len(w))
			}
			t.Fatalf("%s: column %d = {%v %d %q}, want {%v %d %q}", what, i, got[i].Kind, got[i].I, g, want[i].Kind, want[i].I, w)
		}
	}
}

func dkSameScan(t *testing.T, what string, pa *storage.Pool, a *storage.Heap, pb *storage.Pool, b *storage.Heap) int {
	t.Helper()
	ra, wa := dkScan(t, pa, a)
	rb, wb := dkScan(t, pb, b)
	if !slices.Equal(ra, rb) {
		t.Fatalf("%s: Scan RIDs differ (%d vs %d rows)", what, len(ra), len(rb))
	}
	for i := range wa {
		dkSameRow(t, fmt.Sprintf("%s: row at %v", what, ra[i]), wa[i], wb[i])
		got, err := a.Get(dkCols, ra[i])
		if err != nil {
			t.Fatalf("%s: Get(%v): %v", what, ra[i], err)
		}
		dkSameRow(t, fmt.Sprintf("%s: Get(%v)", what, ra[i]), got, wb[i])
	}
	dkPinned0(t, pa, "Get")
	return len(ra)
}

func TestDiskHeapRoundTrip(t *testing.T) {
	const mib = 1 << 20
	dir := t.TempDir()
	p := dkOpen(t, dir)
	f := dkCreate(t, p, "t.heap", storage.Durable)
	a, err := storage.OpenHeap(p, f)
	if err != nil {
		t.Fatalf("OpenHeap on a new durable file: %v", err)
	}
	mem := storage.NewMemPool()
	b, err := storage.NewHeap(mem)
	if err != nil {
		t.Fatal(err)
	}
	// both runs one insert on the disk heap a and its memory twin b.
	both := func(row []value.Value) storage.RID {
		t.Helper()
		ra, err := a.Insert(dkCols, row)
		if err != nil {
			t.Fatalf("Insert: %v", err)
		}
		rb, err := b.Insert(dkCols, row)
		if err != nil {
			t.Fatalf("twin Insert: %v", err)
		}
		if ra != rb {
			t.Fatalf("Insert: RID %v, twin %v", ra, rb)
		}
		return ra
	}
	var rids []storage.RID
	for i := 0; i < 2000; i++ {
		n := 20 + i%40
		switch {
		case i%9 == 0:
			n = 300
		case i == 500 || i == 1500 || i == 1000:
			n = mib
		}
		row := dkRow(i, n)
		if i%31 == 0 {
			row[1] = value.Null()
		}
		rids = append(rids, both(row))
	}
	// Delete some rows: short ones, 300-byte ones and two 1 MiB ones, whose
	// overflow pages become free pages.
	deleted := 0
	for i, rid := range rids {
		if i%7 == 3 || i%45 == 0 || i == 500 || i == 1500 {
			if err := a.Delete(rid); err != nil {
				t.Fatalf("Delete(%v): %v", rid, err)
			}
			if err := b.Delete(rid); err != nil {
				t.Fatalf("twin Delete(%v): %v", rid, err)
			}
			deleted++
		}
	}
	dkPinned0(t, p, "inserts and deletes")
	live := dkSameScan(t, "before flush", p, a, mem, b)
	if live != 2000-deleted {
		t.Fatalf("test bug: %d live rows, want %d", live, 2000-deleted)
	}
	pagesBefore := dkNumPages(t, p, f)
	dkFlush(t, p, f)
	dkClose(t, p)

	p = dkOpen(t, dir)
	f = dkOpenNamed(t, p, "t.heap")
	if n := dkNumPages(t, p, f); n != pagesBefore {
		t.Fatalf("reopened file: NumPages = %d, want %d", n, pagesBefore)
	}
	a, err = storage.OpenHeap(p, f)
	dkPinned0(t, p, "OpenHeap")
	if err != nil {
		t.Fatalf("OpenHeap after reopen: %v", err)
	}
	dkSameScan(t, "after reopen", p, a, mem, b)

	// New inserts reuse the freed slots and overflow pages, as on the twin.
	for i := 0; i < 30; i++ {
		both(dkRow(5000+i, 10+i))
	}
	both(dkRow(6000, mib))
	both(dkRow(6001, 300))
	both(dkRow(6002, mib-5000))
	if n, nb := dkNumPages(t, p, f), dkNumPages(t, mem, b.File()); n != nb || n != pagesBefore {
		t.Fatalf("after reusing inserts: NumPages = %d, twin %d, want %d", n, nb, pagesBefore)
	}
	dkSameScan(t, "after reusing inserts", p, a, mem, b)
	dkFlush(t, p, f)
	dkClose(t, p)

	p = dkOpen(t, dir)
	f = dkOpenNamed(t, p, "t.heap")
	a, err = storage.OpenHeap(p, f)
	if err != nil {
		t.Fatalf("OpenHeap after second reopen: %v", err)
	}
	dkSameScan(t, "after second reopen", p, a, mem, b)
	dkClose(t, p)
}

// --- memory pool and in-memory files -----------------------------------------

func TestDiskMemPoolCreateNamed(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	p := storage.NewMemPool()
	f := dkCreate(t, p, "t.heap", storage.Durable)
	s := dkCreate(t, p, "t.i.idx", storage.Scratch)
	if got := dkNames(t, cwd); len(got) != 0 {
		t.Fatalf("memory pool created %v", got)
	}
	for _, g := range []storage.FileID{f, s} {
		dkAllocWrite(t, p, g, dkPage(int(g)+3))
		dkFlush(t, p, g)
		dkSame(t, "memory named page", dkRead(t, p, g, 0), dkPage(int(g)+3))
	}
	for _, name := range []string{"t.heap", "t.i.idx"} {
		for _, kind := range []storage.FileKind{storage.Durable, storage.Scratch} {
			_, err := p.CreateNamed(name, kind)
			dkPinned0(t, p, "CreateNamed")
			dkWantExec(t, fmt.Sprintf("memory pool: second CreateNamed(%q, %d)", name, kind), err)
		}
	}
	if err := os.WriteFile(filepath.Join(cwd, "disk.heap"), dkStamped(dkPage(1)), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"t.heap", "t.i.idx", "new", "disk.heap", "", ".."} {
		_, err := p.OpenNamed(name)
		dkPinned0(t, p, "OpenNamed")
		dkWantExec(t, fmt.Sprintf("memory pool: OpenNamed(%q)", name), err)
	}
	for _, name := range []string{"", "a/b", ".", ".."} {
		_, err := p.CreateNamed(name, storage.Durable)
		dkWantExec(t, fmt.Sprintf("memory pool: CreateNamed(%q)", name), err)
	}
	if got := dkNames(t, cwd); !slices.Equal(got, []string{"disk.heap"}) {
		t.Fatalf("memory pool touched the directory: %v", got)
	}
}

func TestDiskNewHeapOnDiskPool(t *testing.T) {
	dir := t.TempDir()
	p := dkOpen(t, dir)
	h, err := storage.NewHeap(p)
	if err != nil {
		t.Fatalf("NewHeap on a disk pool: %v", err)
	}
	mem := storage.NewMemPool()
	b, err := storage.NewHeap(mem)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		row := dkRow(i, 10+i%300)
		ra, err := h.Insert(dkCols, row)
		if err != nil {
			t.Fatalf("Insert: %v", err)
		}
		rb, _ := b.Insert(dkCols, row)
		if ra != rb {
			t.Fatalf("Insert: RID %v, memory pool %v", ra, rb)
		}
	}
	dkFlush(t, p, h.File())
	dkSameScan(t, "NewHeap on a disk pool", p, h, mem, b)
	// CreateFile works as before and stays in memory.
	f := p.CreateFile()
	dkAllocWrite(t, p, f, dkPage(2))
	dkFlush(t, p, f)
	dkSame(t, "CreateFile page", dkRead(t, p, f, 0), dkPage(2))
	if got := dkNames(t, dir); len(got) != 0 {
		t.Fatalf("in-memory files created %v", got)
	}
	dkClose(t, p)
	if got := dkNames(t, dir); len(got) != 0 {
		t.Fatalf("after Close, directory holds %v", got)
	}
}

// --- Close --------------------------------------------------------------------

func TestDiskClose(t *testing.T) {
	dir := t.TempDir()
	dkDurableFile(t, dir, "old", 2)
	p := dkOpen(t, dir)
	f := dkCreate(t, p, "f", storage.Durable)
	dkAllocWrite(t, p, f, dkPage(1))
	dkFlush(t, p, f)
	o := dkOpenNamed(t, p, "old")
	dkClose(t, p)

	calls := []struct {
		name string
		call func() error
	}{
		{"Fetch", func() error {
			h, err := p.Fetch(f, 0)
			if err == nil && h != nil {
				h.Release()
			}
			return err
		}},
		{"Fetch unread page", func() error {
			h, err := p.Fetch(o, 1)
			if err == nil && h != nil {
				h.Release()
			}
			return err
		}},
		{"Allocate", func() error {
			h, err := p.Allocate(f)
			if err == nil && h != nil {
				h.Release()
			}
			return err
		}},
		{"NumPages", func() error { _, err := p.NumPages(f); return err }},
		{"CreateNamed Durable", func() error { _, err := p.CreateNamed("new", storage.Durable); return err }},
		{"CreateNamed Scratch", func() error { _, err := p.CreateNamed("new.idx", storage.Scratch); return err }},
		{"OpenNamed", func() error { _, err := p.OpenNamed("old"); return err }},
		{"FlushFile", func() error { return p.FlushFile(f) }},
		{"DropFile", func() error { return p.DropFile(f) }},
		{"IsDirty", func() error { _, err := p.IsDirty(f, 0); return err }},
	}
	for _, c := range calls {
		dkWantExec(t, c.name+" after Close", c.call())
		dkPinned0(t, p, c.name+" after Close")
	}
	if err := p.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("third Close: %v", err)
	}
	if got := dkNames(t, dir); !slices.Equal(got, []string{"f", "old"}) {
		t.Fatalf("after Close, directory holds %v", got)
	}
	if got := dkSize(t, filepath.Join(dir, "f")); got != storage.PageSize {
		t.Fatalf("file f is %d bytes", got)
	}
}

// --- concurrency ----------------------------------------------------------------

func TestDiskConcurrentLazyFetch(t *testing.T) {
	const n = 200
	dir := t.TempDir()
	pages := dkDurableFile(t, dir, "big.heap", n)
	want := make([][]byte, n)
	for k := range pages {
		want[k] = dkStamped(pages[k])
	}
	p := dkOpen(t, dir)
	f := dkOpenNamed(t, p, "big.heap")
	var wg sync.WaitGroup
	errs := make(chan string, 8*n)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < n; i++ {
				k := (i + g*25) % n
				if g%2 == 1 {
					k = n - 1 - k
				}
				h, err := p.Fetch(f, storage.PageID(k))
				if err != nil {
					errs <- fmt.Sprintf("goroutine %d: Fetch(%d): %v", g, k, err)
					continue
				}
				if !bytes.Equal(h.Data(), want[k]) {
					errs <- fmt.Sprintf("goroutine %d: page %d differs", g, k)
				}
				h.Release()
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	dkPinned0(t, p, "concurrent Fetch")
	dkClose(t, p)
}
