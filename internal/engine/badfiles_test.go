package engine_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 67: bad files at startup (D-24, D-30, D-23, D-46; Phase 7
// conventions: page checksums, catalog file, startup, errors, new
// directory).
//
// Open of a damaged data directory returns a *dberr.ExecError naming the
// damaged file. Before replay it changes nothing but `catalog.tmp`, which it
// deletes first: every other file keeps its bytes and the file list stays as
// it was. Error texts are checked only for the parts the step pins (the file
// name, the page number, `checksum mismatch`, `unsupported format version 2`,
// `missing catalog`).
//
// Test and subtest names avoid the lowercase words the errors must hold
// (wal, catalog, heap file names), because t.TempDir's path holds the test
// name and would satisfy a substring check by itself.

// --- helpers ----------------------------------------------------------------

// bfSetup builds the fixture database: table parts, whose heap file holds a
// slotted page (page 0, holding every row's home cell), the overflow chain of
// a 1 MiB value (starting at page 1, the first page allocated after page 0)
// and, at its end, the free pages left by a deleted 1 MiB value; a B+ tree
// and a hash index on parts; and a second table other with an index.
func bfSetup() []string {
	return []string{
		"CREATE TABLE parts (id INTEGER, s TEXT);",
		"INSERT INTO parts VALUES (1, 'one'), (2, NULL);",
		"INSERT INTO parts VALUES (3, '" + crMiB("a") + "');",
		"INSERT INTO parts VALUES (4, '" + crMiB("b") + "');",
		"DELETE FROM parts WHERE id = 4;",
		"CREATE INDEX parts_id ON parts(id) USING BTREE;",
		"CREATE INDEX parts_s ON parts(s) USING HASH;",
		"CREATE TABLE other (k INTEGER, v TEXT);",
		"INSERT INTO other VALUES (10, 'x'), (20, 'y'), (30, NULL);",
		"CREATE INDEX other_v ON other(v) USING HASH;",
	}
}

// bfFiles is the file list of a closed fixture directory.
func bfFiles() map[string]bool {
	return ddFiles("parts.heap", "parts.parts_id.idx", "parts.parts_s.idx", "other.heap", "other.other_v.idx")
}

func bfProbe() dkProbe {
	return dkProbe{
		queries: []string{
			"SELECT id, s FROM parts WHERE id = 1;",
			"SELECT id, s FROM parts WHERE id = 2;",
			"SELECT id, s FROM parts WHERE id = 3;",
			"SELECT id FROM parts WHERE id = 4;",
			"SELECT id FROM parts ORDER BY id;",
			"SELECT * FROM other ORDER BY k;",
			".plan SELECT s FROM parts WHERE id = 3;",
			".plan SELECT id FROM parts WHERE s = 'one';",
			".plan SELECT k FROM other WHERE v = 'y';",
		},
		tables: []string{"parts", "other"},
		lookups: []dkLookup{
			{"parts_id", value.Int(1)},
			{"parts_id", value.Int(3)},
			{"parts_id", value.Int(4)},
			{"parts_s", value.Text("one")},
			{"parts_s", value.Text(crMiB("a"))},
			{"parts_s", value.Text(crMiB("b"))},
			{"other_v", value.Text("y")},
			{"other_v", value.Text("z")},
		},
	}
}

// bfFixture builds the fixture in a new directory, closes the engine and
// returns the directory.
func bfFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	e := dkOpen(t, dir, 0)
	for _, s := range bfSetup() {
		dkOK(t, e, s)
	}
	dkClose(t, e)
	dkWantFiles(t, "fixture", dkFiles(t, dir), bfFiles())
	return dir
}

func bfRead(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func bfWrite(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// bfFlip flips every bit of byte off of file name in dir.
func bfFlip(t *testing.T, dir, name string, off int) {
	t.Helper()
	b := bfRead(t, dir, name)
	if off >= len(b) {
		t.Fatalf("%s has %d bytes; can't flip byte %d", name, len(b), off)
	}
	b[off] ^= 0xFF
	bfWrite(t, dir, name, b)
}

// bfOpenFails opens dir, requiring a *dberr.ExecError whose text holds each
// of parts, and returns the error's text.
func bfOpenFails(t *testing.T, what, dir string, frames int, parts ...string) string {
	t.Helper()
	e, err := engine.Open(dir, engine.Options{PoolFrames: frames})
	if err == nil {
		_ = e.Close()
		t.Fatalf("%s: Open succeeded, want a *dberr.ExecError", what)
	}
	var ee *dberr.ExecError
	if !errors.As(err, &ee) {
		t.Fatalf("%s: Open err = %v (%T), want a *dberr.ExecError", what, err, err)
	}
	msg := err.Error()
	for _, p := range parts {
		if !strings.Contains(msg, p) {
			t.Fatalf("%s: Open err %q doesn't hold %q", what, msg, p)
		}
	}
	return msg
}

// bfWantNumber checks that msg holds n as a whole number (not as part of a
// longer run of digits).
func bfWantNumber(t *testing.T, what, msg string, n int) {
	t.Helper()
	re := regexp.MustCompile(fmt.Sprintf(`(^|[^0-9])%d([^0-9]|$)`, n))
	if !re.MatchString(msg) {
		t.Fatalf("%s: Open err %q doesn't hold the page number %d", what, msg, n)
	}
}

// bfStampVersion sets the format version of page id of a heap file's bytes
// to v and gives the page a correct CRC (Phase 7 page checksums bullet:
// version u16 LE at 4..6, CRC32 IEEE of the page with 6..10 as zero at
// 6..10).
func bfStampVersion(b []byte, id, v int) {
	pg := b[id*storage.PageSize : (id+1)*storage.PageSize : (id+1)*storage.PageSize]
	binary.LittleEndian.PutUint16(pg[4:6], uint16(v))
	clear(pg[6:10])
	binary.LittleEndian.PutUint32(pg[6:10], crc32.ChecksumIEEE(pg))
}

// bfCatalogVersion returns a catalog encoding with its version set to v and
// a correct CRC (Step 63 layout: magic 0..4, version u16 LE 4..6, CRC32 IEEE
// of the whole encoding with 6..10 as zero at 6..10).
func bfCatalogVersion(b []byte, v int) []byte {
	c := bytes.Clone(b)
	binary.LittleEndian.PutUint16(c[4:6], uint16(v))
	clear(c[6:10])
	binary.LittleEndian.PutUint32(c[6:10], crc32.ChecksumIEEE(c))
	return c
}

// bfWithout returns a copy of m without key.
func bfWithout(m map[string][]byte, key string) map[string][]byte {
	c := maps.Clone(m)
	delete(c, key)
	return c
}

// bfModelState is the fixture's state on an engine.New model that has run
// setup plus extra.
func bfModelState(extra ...string) dkState {
	m := crModel(append(bfSetup(), extra...))
	return dkSnapshot(m, bfProbe())
}

// --- acceptance 1: a flipped byte in a heap page ------------------------------

func TestOpenFlippedHeapPageByte(t *testing.T) {
	base := bfFixture(t)
	nPages := len(bfRead(t, base, "parts.heap")) / storage.PageSize
	// 1 MiB / OverflowDataSize pages per value, two values.
	if nPages < 2*(1<<20)/storage.PageSize {
		t.Fatalf("parts.heap holds %d pages, want at least two 1 MiB overflow chains", nPages)
	}
	last := nPages - 1
	cases := []struct {
		name   string
		page   int
		off    int
		frames int
	}{
		{"slotted page body", 0, 3000, 0},
		{"slotted page magic", 0, 0, 0},
		{"slotted page stored crc", 0, 7, 0},
		{"slotted page lsn", 0, 12, 0},
		{"slotted page last byte", 0, storage.PageSize - 1, 0},
		{"overflow page", 1, 2000, 0},
		{"overflow page mid chain", 100, 50, 0},
		{"free page", last, 2000, 0},
		{"free page eight frames", last, 4000, 8},
		{"free page first of the freed chain", last - 200, 33, 8},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := dkCopyDir(t, base)
			bfFlip(t, dir, "parts.heap", c.page*storage.PageSize+c.off)
			before := crFileBytes(t, dir)
			msg := bfOpenFails(t, "flipped byte", dir, c.frames, "parts.heap", "checksum mismatch")
			bfWantNumber(t, "flipped byte", msg, c.page)
			crSameBytes(t, "after failed Open", crFileBytes(t, dir), before)
			// Nothing was half done: a second Open fails the same way.
			bfOpenFails(t, "second Open", dir, c.frames, "parts.heap", "checksum mismatch")
			crSameBytes(t, "after second failed Open", crFileBytes(t, dir), before)
		})
	}
}

// A page of the second table is checked too, and the first table's files
// are left as they are.
func TestOpenFlippedHeapPageOfSecondTable(t *testing.T) {
	dir := dkCopyDir(t, bfFixture(t))
	bfFlip(t, dir, "other.heap", 100)
	before := crFileBytes(t, dir)
	msg := bfOpenFails(t, "flipped byte", dir, 0, "other.heap", "checksum mismatch")
	bfWantNumber(t, "flipped byte", msg, 0)
	crSameBytes(t, "after failed Open", crFileBytes(t, dir), before)
}

// Open deletes catalog.tmp first, and changes nothing else.
func TestOpenFlippedHeapPageDeletesOnlyTmp(t *testing.T) {
	dir := dkCopyDir(t, bfFixture(t))
	bfFlip(t, dir, "parts.heap", 1*storage.PageSize+10)
	bfWrite(t, dir, "catalog.tmp", bfRead(t, dir, "catalog"))
	before := crFileBytes(t, dir)
	bfOpenFails(t, "flipped byte", dir, 0, "parts.heap", "checksum mismatch")
	crSameBytes(t, "after failed Open", crFileBytes(t, dir), bfWithout(before, "catalog.tmp"))
}

// Restoring the byte gives the database back exactly: the failed Open lost
// nothing.
func TestOpenFlippedHeapPageRestored(t *testing.T) {
	dir := dkCopyDir(t, bfFixture(t))
	off := 1*storage.PageSize + 10
	bfFlip(t, dir, "parts.heap", off)
	bfOpenFails(t, "flipped byte", dir, 8, "parts.heap", "checksum mismatch")
	bfFlip(t, dir, "parts.heap", off)
	e := dkOpen(t, dir, 8)
	defer e.Close()
	dkSameState(t, "restored", dkSnapshot(e, bfProbe()), bfModelState())
}

// --- acceptance 2: version 2 with a correct CRC -------------------------------

func TestOpenHeapPageVersionTwo(t *testing.T) {
	base := bfFixture(t)
	nPages := len(bfRead(t, base, "parts.heap")) / storage.PageSize
	for _, page := range []int{0, 1, nPages - 1} {
		t.Run(fmt.Sprintf("page %d", page), func(t *testing.T) {
			dir := dkCopyDir(t, base)
			b := bfRead(t, dir, "parts.heap")
			bfStampVersion(b, page, 2)
			bfWrite(t, dir, "parts.heap", b)
			before := crFileBytes(t, dir)
			msg := bfOpenFails(t, "version 2", dir, 0, "parts.heap", "unsupported format version 2")
			if strings.Contains(msg, "checksum mismatch") {
				t.Fatalf("version 2 with a correct CRC: Open err %q reports a checksum mismatch", msg)
			}
			bfWantNumber(t, "version 2", msg, page)
			crSameBytes(t, "after failed Open", crFileBytes(t, dir), before)
		})
	}
}

// Sanity check of the stamping helper: stamping version 1 back gives a page
// that opens, so the CRC computed above is the pool's.
func TestOpenHeapPageVersionOneRestamped(t *testing.T) {
	dir := dkCopyDir(t, bfFixture(t))
	b := bfRead(t, dir, "parts.heap")
	bfStampVersion(b, 1, 1)
	bfWrite(t, dir, "parts.heap", b)
	e := dkOpen(t, dir, 0)
	defer e.Close()
	dkSameState(t, "restamped", dkSnapshot(e, bfProbe()), bfModelState())
}

// --- acceptance 3: a damaged catalog ------------------------------------------

func TestOpenDamagedCatalogFile(t *testing.T) {
	base := bfFixture(t)
	good := bfRead(t, base, "catalog")
	if len(good) < 20 {
		t.Fatalf("fixture's catalog holds %d bytes", len(good))
	}
	flip := func(off int) []byte {
		c := bytes.Clone(good)
		c[off] ^= 0xFF
		return c
	}
	cases := map[string][]byte{
		"flipped magic byte":     flip(1),
		"flipped version byte":   flip(4),
		"flipped stored crc":     flip(8),
		"flipped body byte":      flip(len(good) / 2),
		"flipped last byte":      flip(len(good) - 1),
		"cut by one byte":        good[:len(good)-1],
		"cut to half":            good[:len(good)/2],
		"cut inside the header":  good[:5],
		"empty":                  {},
		"version two, good crc":  bfCatalogVersion(good, 2),
		"one extra byte at end":  append(bytes.Clone(good), 0x00),
		"all 0xFF of same size":  bytes.Repeat([]byte{0xFF}, len(good)),
		"version three good crc": bfCatalogVersion(good, 3),
	}
	for name, data := range cases {
		for _, tmp := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s tmp=%v", name, tmp), func(t *testing.T) {
				dir := dkCopyDir(t, base)
				bfWrite(t, dir, "catalog", data)
				if tmp {
					// A valid catalog.tmp is never used: Open deletes it.
					bfWrite(t, dir, "catalog.tmp", good)
				}
				before := crFileBytes(t, dir)
				bfOpenFails(t, "damaged", dir, 0, "catalog")
				crSameBytes(t, "after failed Open", crFileBytes(t, dir), bfWithout(before, "catalog.tmp"))
			})
		}
	}
}

// The helper's version-1 stamp is the real encoding: it opens.
func TestOpenCatalogFileVersionOneRestamped(t *testing.T) {
	dir := dkCopyDir(t, bfFixture(t))
	bfWrite(t, dir, "catalog", bfCatalogVersion(bfRead(t, dir, "catalog"), 1))
	e := dkOpen(t, dir, 0)
	defer e.Close()
	dkSameState(t, "restamped", dkSnapshot(e, bfProbe()), bfModelState())
}

// --- acceptance 4: a missing heap file, or one of a bad size ------------------

func TestOpenMissingOrBadSizeHeapFile(t *testing.T) {
	base := bfFixture(t)
	type tc struct {
		name   string
		file   string
		damage func(t *testing.T, dir string)
	}
	resize := func(file string, delta int) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			b := bfRead(t, dir, file)
			if delta < 0 {
				b = b[:len(b)+delta]
			} else {
				b = append(b, bytes.Repeat([]byte{0x01}, delta)...)
			}
			bfWrite(t, dir, file, b)
		}
	}
	remove := func(file string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, file)); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := []tc{
		{"parts missing", "parts.heap", remove("parts.heap")},
		{"other missing", "other.heap", remove("other.heap")},
		{"parts plus one byte", "parts.heap", resize("parts.heap", 1)},
		{"parts minus one byte", "parts.heap", resize("parts.heap", -1)},
		{"parts plus 4095 bytes", "parts.heap", resize("parts.heap", storage.PageSize-1)},
		{"other plus 100 bytes", "other.heap", resize("other.heap", 100)},
		{"other of 4097 bytes", "other.heap", func(t *testing.T, dir string) {
			b := bfRead(t, dir, "other.heap")
			b = append(b, bytes.Repeat([]byte{0xFF}, storage.PageSize)...)
			bfWrite(t, dir, "other.heap", b[:storage.PageSize+1])
		}},
		{"other of 7 bytes", "other.heap", func(t *testing.T, dir string) {
			bfWrite(t, dir, "other.heap", []byte("garbage"))
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := dkCopyDir(t, base)
			c.damage(t, dir)
			before := crFileBytes(t, dir)
			bfOpenFails(t, "damaged", dir, 0, c.file)
			crSameBytes(t, "after failed Open", crFileBytes(t, dir), before)
		})
	}
}

// A heap file of whole pages still has every page checked: one grown by an
// all-zero page fails, since an all-zero page fails the CRC (Phase 7 page
// checksums bullet).
func TestOpenHeapFileWithAppendedZeroPage(t *testing.T) {
	dir := dkCopyDir(t, bfFixture(t))
	b := bfRead(t, dir, "other.heap")
	n := len(b) / storage.PageSize
	bfWrite(t, dir, "other.heap", append(b, make([]byte, storage.PageSize)...))
	before := crFileBytes(t, dir)
	msg := bfOpenFails(t, "zero page", dir, 0, "other.heap", "checksum mismatch")
	bfWantNumber(t, "zero page", msg, n)
	crSameBytes(t, "after failed Open", crFileBytes(t, dir), before)
}

// --- acceptance 5: a missing catalog ------------------------------------------

func TestOpenMissingCatalogFileWithEngineFiles(t *testing.T) {
	base := bfFixture(t)
	full := crFileBytes(t, base)
	keepOnly := func(names ...string) map[string][]byte {
		m := map[string][]byte{}
		for _, n := range names {
			m[n] = full[n]
		}
		return m
	}
	cases := map[string]map[string][]byte{
		"everything but it": bfWithout(full, "catalog"),
		"one heap":          keepOnly("parts.heap"),
		"one index":         keepOnly("parts.parts_id.idx"),
		"only the log":      keepOnly("wal"),
		"empty log":         {"wal": {}},
		"empty heap":        {"zz.heap": {}},
		"empty index":       {"zz.zz_i.idx": {}},
		"heap and others":   {"other.heap": full["other.heap"], "notes.txt": []byte("keep")},
		"index and others":  {"t.i.idx": bytes.Repeat([]byte{0x01}, 4096), "x.heap.bak": []byte("bak")},
		"log and others":    {"wal": full["wal"], "readme": []byte("r")},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for n, data := range files {
				bfWrite(t, dir, n, data)
			}
			before := crFileBytes(t, dir)
			bfOpenFails(t, "no catalog", dir, 0, "missing catalog")
			crSameBytes(t, "after failed Open", crFileBytes(t, dir), before)
			bfOpenFails(t, "second Open", dir, 0, "missing catalog")
			crSameBytes(t, "after second failed Open", crFileBytes(t, dir), before)
		})
	}
}

func TestOpenOnlyForeignFilesStartsNewDatabase(t *testing.T) {
	foreign := map[string][]byte{
		"notes.txt":      []byte("notes\x00\xff\nkeep me byte for byte\n"),
		"x.heap.bak":     []byte("not a heap file"),
		"readme.idx.txt": []byte("not an index file"),
		"heap":           []byte("no suffix"),
		"idx":            bytes.Repeat([]byte{0xFF}, 4096),
		"wal.old":        []byte("old log"),
		"catalog.old":    []byte("old catalog"),
	}
	dir := t.TempDir()
	for n, data := range foreign {
		bfWrite(t, dir, n, data)
	}
	e := dkOpen(t, dir, 0)
	dkHas(t, dir, "catalog")
	tb, err := e.Table("parts")
	if err == nil {
		t.Fatalf("new database has a table parts: %v", tb)
	}
	model := engine.New()
	stmts := []string{
		"CREATE TABLE parts (id INTEGER, s TEXT);",
		"INSERT INTO parts VALUES (1, 'one');",
		"CREATE INDEX parts_id ON parts(id) USING BTREE;",
	}
	for _, s := range stmts {
		dkOK(t, e, s)
		model.Execute(s)
	}
	dkClose(t, e)
	for n, data := range foreign {
		if got := bfRead(t, dir, n); !bytes.Equal(got, data) {
			t.Fatalf("%s changed: %q, want %q", n, got, data)
		}
	}
	want := ddFiles("parts.heap", "parts.parts_id.idx")
	for n := range foreign {
		want[n] = true
	}
	dkWantFiles(t, "after new database", dkFiles(t, dir), want)
	e2 := dkOpen(t, dir, 0)
	defer e2.Close()
	probe := dkProbe{
		queries: []string{"SELECT * FROM parts ORDER BY id;", ".plan SELECT s FROM parts WHERE id = 1;"},
		tables:  []string{"parts"},
		lookups: []dkLookup{{"parts_id", value.Int(1)}},
	}
	dkSameState(t, "reopened", dkSnapshot(e2, probe), dkSnapshot(model, probe))
}

// --- acceptance 6: a damaged log header; a torn tail ---------------------------

func TestOpenDamagedLogHeader(t *testing.T) {
	base := bfFixture(t)
	// The fixture's log is idle: Truncate removed every record, so its file
	// is the header alone (the header layout beyond the next LSN is Step 60's
	// unspecified, so every byte of it is flipped in turn).
	crWantIdleWal(t, "fixture", base)
	good := bfRead(t, base, "wal")
	if len(good) < 8 {
		t.Fatalf("fixture's log holds %d bytes", len(good))
	}
	flip := func(off int) []byte {
		c := bytes.Clone(good)
		c[off] ^= 0xFF
		return c
	}
	cases := map[string][]byte{
		"cut short":   good[:len(good)-1],
		"three bytes": good[:3],
		"garbage":     bytes.Repeat([]byte{0xFF}, 64),
	}
	for i := range good {
		cases[fmt.Sprintf("flipped byte %d", i)] = flip(i)
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			dir := dkCopyDir(t, base)
			bfWrite(t, dir, "wal", data)
			before := crFileBytes(t, dir)
			bfOpenFails(t, "damaged header", dir, 0, "wal")
			crSameBytes(t, "after failed Open", crFileBytes(t, dir), before)
		})
	}
}

// bfStopCommitted runs stmt on an Open of dir with a hook that stops the
// engine at dml-committed (COMMIT fsynced, nothing applied), and abandons
// the engine as a kill would.
func bfStopCommitted(t *testing.T, dir, stmt string) {
	t.Helper()
	h := &crHook{}
	e := crOpen(t, dir, 0, h)
	crAbandon(t, e)
	stop := errors.New("bf stop")
	h.arm(2, stop)
	r := dkExec(t, e, stmt)
	calls := h.disarm()
	crWantCalls(t, "stopped statement", calls, []string{ptAppended, ptCommitted})
	crWantStopErr(t, "stopped statement", r.Err, stop)
}

func TestOpenTornLogTailGivesBeforeState(t *testing.T) {
	base := bfFixture(t)
	stmt := "INSERT INTO parts VALUES (5, '" + strings.Repeat("t", 3000) + "');"
	committed := dkCopyDir(t, base)
	bfStopCommitted(t, committed, stmt)
	full := bfRead(t, committed, "wal")
	if len(full) < 3000 {
		t.Fatalf("log after the stop holds %d bytes, want the 3000-byte row in it", len(full))
	}
	flip := func(off int) []byte {
		c := bytes.Clone(full)
		c[off] ^= 0xFF
		return c
	}
	tears := map[string][]byte{
		"last byte cut":        full[:len(full)-1],
		"last byte flipped":    flip(len(full) - 1),
		"cut at three quarter": full[:len(full)*3/4],
		"record byte flipped":  flip(len(full) / 2),
		"cut at half":          full[:len(full)/2],
	}
	probe := bfProbe()
	probe.queries = append(probe.queries, "SELECT id FROM parts WHERE id = 5;")
	before := dkSnapshot(crModel(bfSetup()), probe)
	for name, data := range tears {
		t.Run(name, func(t *testing.T) {
			dir := dkCopyDir(t, committed)
			bfWrite(t, dir, "wal", data)
			e := dkOpen(t, dir, 0)
			dkSameState(t, "torn tail", dkSnapshot(e, probe), before)
			dkClose(t, e)
			e2 := dkOpen(t, dir, 0)
			defer e2.Close()
			dkSameState(t, "torn tail reopened", dkSnapshot(e2, probe), before)
		})
	}
	// Control: the untorn log replays the statement.
	e := dkOpen(t, dkCopyDir(t, committed), 0)
	defer e.Close()
	after := dkSnapshot(crModel(append(bfSetup(), stmt)), probe)
	dkSameState(t, "untorn log", dkSnapshot(e, probe), after)
}

// --- acceptance 7: a damaged or deleted index file ----------------------------

func TestOpenDamagedIndexFileIsRebuilt(t *testing.T) {
	base := bfFixture(t)
	want := bfModelState()
	cases := map[string]func(t *testing.T, dir string){
		"btree deleted": func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "parts.parts_id.idx")); err != nil {
				t.Fatal(err)
			}
		},
		"all deleted": func(t *testing.T, dir string) {
			for _, n := range []string{"parts.parts_id.idx", "parts.parts_s.idx", "other.other_v.idx"} {
				if err := os.Remove(filepath.Join(dir, n)); err != nil {
					t.Fatal(err)
				}
			}
		},
		"btree garbage pages": func(t *testing.T, dir string) {
			bfWrite(t, dir, "parts.parts_id.idx", bytes.Repeat([]byte{0xFF}, 3*storage.PageSize))
		},
		"hash garbage pages": func(t *testing.T, dir string) {
			bfWrite(t, dir, "parts.parts_s.idx", bytes.Repeat([]byte{0x01}, 5*storage.PageSize))
		},
		"odd sizes": func(t *testing.T, dir string) {
			bfWrite(t, dir, "parts.parts_id.idx", []byte("x"))
			bfWrite(t, dir, "other.other_v.idx", bytes.Repeat([]byte{0xFF}, storage.PageSize+7))
		},
		"heap bytes as index": func(t *testing.T, dir string) {
			bfWrite(t, dir, "parts.parts_s.idx", bfRead(t, dir, "parts.heap"))
		},
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			dir := dkCopyDir(t, base)
			damage(t, dir)
			e := dkOpen(t, dir, 8)
			dkSameState(t, "damaged index", dkSnapshot(e, bfProbe()), want)
			// The rebuilt index stays exact through a change.
			stmt := "INSERT INTO parts VALUES (6, 'one');"
			dkOK(t, e, stmt)
			dkSameState(t, "after insert", dkSnapshot(e, bfProbe()), bfModelState(stmt))
			dkClose(t, e)
			dkWantFiles(t, "after Close", dkFiles(t, dir), bfFiles())
		})
	}
}

// --- acceptance 8: replay onto a corrupt page ---------------------------------

func TestOpenReplayOntoCorruptPage(t *testing.T) {
	base := bfFixture(t)
	stmt := "UPDATE parts SET s = 'uno' WHERE id = 1;"
	committed := dkCopyDir(t, base)
	bfStopCommitted(t, committed, stmt)
	recs := crCommitted(t, "log after the stop", crWalCopy(t, committed))
	if len(recs) == 0 {
		t.Fatal("log after the stop holds no records")
	}
	change, err := storage.DecodeChange(recs[0].Data)
	if err != nil {
		t.Fatal(err)
	}
	// The update writes the row's data page (in place, on page 0).
	page := int(change.Data().Page)
	off := page*storage.PageSize + 2500

	dir := dkCopyDir(t, committed)
	bfFlip(t, dir, "parts.heap", off)
	before := crFileBytes(t, dir)
	for try := 1; try <= 2; try++ {
		what := fmt.Sprintf("Open %d", try)
		msg := bfOpenFails(t, what, dir, 0, "parts.heap", "checksum mismatch")
		bfWantNumber(t, what, msg, page)
		crSameBytes(t, what, crFileBytes(t, dir), before)
		got := crCommitted(t, what, crWalCopy(t, dir))
		if len(got) != len(recs) {
			t.Fatalf("%s: log holds %d records, want %d", what, len(got), len(recs))
		}
		for i := range recs {
			if got[i].Table != recs[i].Table || got[i].LSN != recs[i].LSN || !bytes.Equal(got[i].Data, recs[i].Data) {
				t.Fatalf("%s: log record %d changed", what, i)
			}
		}
	}
	// Restored, the page takes the statement: the log kept it exactly.
	bfFlip(t, dir, "parts.heap", off)
	e := dkOpen(t, dir, 0)
	defer e.Close()
	dkSameState(t, "restored", dkSnapshot(e, bfProbe()), bfModelState(stmt))
	crWantIdleWal(t, "restored", dir)
}

// A corrupt page the statement doesn't touch fails Open too, before replay,
// so the log keeps the statement.
func TestOpenReplayWithCorruptUntouchedPage(t *testing.T) {
	base := bfFixture(t)
	stmt := "UPDATE parts SET s = 'uno' WHERE id = 1;"
	dir := dkCopyDir(t, base)
	bfStopCommitted(t, dir, stmt)
	bfFlip(t, dir, "other.heap", 77)
	before := crFileBytes(t, dir)
	msg := bfOpenFails(t, "untouched page", dir, 0, "other.heap", "checksum mismatch")
	bfWantNumber(t, "untouched page", msg, 0)
	crSameBytes(t, "after failed Open", crFileBytes(t, dir), before)
	bfFlip(t, dir, "other.heap", 77)
	e := dkOpen(t, dir, 0)
	defer e.Close()
	dkSameState(t, "restored", dkSnapshot(e, bfProbe()), bfModelState(stmt))
}
