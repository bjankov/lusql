package catalog_test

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
	"testing"

	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/value"
)

// Step 63: the catalog file: encode, decode, checksum and atomic replace
// (D-30, D-29, D-24, D-46, D-43; Phase 7 conventions, catalog file bullet).

// --- helpers ---

// cfExecHolding checks that err is a *dberr.ExecError (errors.As) whose text
// holds sub. An empty sub checks only the kind.
func cfExecHolding(t *testing.T, what string, err error, sub string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: got nil error, want *dberr.ExecError holding %q", what, sub)
		return
	}
	var e *dberr.ExecError
	if !errors.As(err, &e) {
		t.Errorf("%s: got %v (%T), want *dberr.ExecError", what, err, err)
		return
	}
	if !strings.Contains(err.Error(), sub) {
		t.Errorf("%s: error %q does not hold %q", what, err.Error(), sub)
	}
}

// cfTight copies b into a buffer pre-filled with 0xFF and returns a slice of
// it with cap == len, so reads past the end or stale bytes do not look like
// zeros.
func cfTight(b []byte) []byte {
	buf := bytes.Repeat([]byte{0xFF}, len(b)+64)
	copy(buf[16:], b)
	return buf[16 : 16+len(b) : 16+len(b)]
}

// cfRestamp recomputes the header CRC as pinned: crc32.ChecksumIEEE of the
// whole encoding with bytes 6..10 taken as zero, stored u32 LE.
func cfRestamp(b []byte) {
	binary.LittleEndian.PutUint32(b[6:10], 0)
	binary.LittleEndian.PutUint32(b[6:10], crc32.ChecksumIEEE(b))
}

func cfWantHeader(t *testing.T, enc []byte) {
	t.Helper()
	if len(enc) < 10 {
		t.Fatalf("encoding is %d bytes, want at least 10", len(enc))
	}
	if string(enc[0:4]) != "LUSC" {
		t.Errorf("magic = % x, want % x (\"LUSC\")", enc[0:4], []byte("LUSC"))
	}
	if binary.LittleEndian.Uint32(enc[0:4]) != 0x4353554C {
		t.Errorf("magic as u32 LE = %#x, want 0x4353554C", binary.LittleEndian.Uint32(enc[0:4]))
	}
	if v := binary.LittleEndian.Uint16(enc[4:6]); v != 1 {
		t.Errorf("version = %d, want 1", v)
	}
	cp := slices.Clone(enc)
	binary.LittleEndian.PutUint32(cp[6:10], 0)
	want := crc32.ChecksumIEEE(cp)
	if got := binary.LittleEndian.Uint32(enc[6:10]); got != want {
		t.Errorf("CRC = %#x, want %#x", got, want)
	}
}

func cfMustDecode(t *testing.T, data []byte) *catalog.Catalog {
	t.Helper()
	c, err := catalog.Decode(cfTight(data))
	if err != nil {
		t.Fatalf("Decode: unexpected error %v", err)
	}
	if c == nil {
		t.Fatalf("Decode: nil catalog")
	}
	return c
}

// cfAllIndexNames lists every index name of c, table by table.
func cfAllIndexNames(t *testing.T, c *catalog.Catalog) []string {
	t.Helper()
	var names []string
	for _, tn := range c.TableNames() {
		ixs, err := c.Indexes(tn)
		if err != nil {
			t.Fatalf("Indexes(%q): %v", tn, err)
		}
		for _, ix := range ixs {
			names = append(names, ix.Name)
		}
	}
	return names
}

// cfWantEqual checks that got has the same TableNames, every Table, the
// Indexes of every table (creation order) and the Index of every name as want.
func cfWantEqual(t *testing.T, got, want *catalog.Catalog) {
	t.Helper()
	wn, gn := want.TableNames(), got.TableNames()
	if !slices.Equal(gn, wn) {
		t.Fatalf("TableNames = %v, want %v", gn, wn)
	}
	for _, name := range wn {
		wt, err := want.Table(name)
		if err != nil {
			t.Fatalf("original Table(%q): %v", name, err)
		}
		gt, err := got.Table(name)
		if err != nil {
			t.Errorf("Table(%q): unexpected error %v", name, err)
			continue
		}
		if gt.Name != wt.Name || !slices.Equal(gt.Columns, wt.Columns) {
			t.Errorf("Table(%q) = %+v, want %+v", name, gt, wt)
		}
		wi, err := want.Indexes(name)
		if err != nil {
			t.Fatalf("original Indexes(%q): %v", name, err)
		}
		gi, err := got.Indexes(name)
		if err != nil {
			t.Errorf("Indexes(%q): unexpected error %v", name, err)
			continue
		}
		if !slices.Equal(gi, wi) {
			t.Errorf("Indexes(%q) = %+v, want %+v", name, gi, wi)
		}
		for _, ix := range wi {
			g, err := got.Index(ix.Name)
			if err != nil {
				t.Errorf("Index(%q): unexpected error %v", ix.Name, err)
				continue
			}
			if g != ix {
				t.Errorf("Index(%q) = %+v, want %+v", ix.Name, g, ix)
			}
		}
	}
}

// cfOutcome describes an error by kind and text, or "ok".
func cfOutcome(err error) string {
	if err == nil {
		return "ok"
	}
	var b *dberr.BindError
	var e *dberr.ExecError
	var ty *dberr.TypeError
	switch {
	case errors.As(err, &b):
		return "bind: " + err.Error()
	case errors.As(err, &e):
		return "exec: " + err.Error()
	case errors.As(err, &ty):
		return "type: " + err.Error()
	}
	return fmt.Sprintf("other %T: %v", err, err)
}

func cfCols(names ...string) []catalog.Column {
	kinds := []value.Kind{value.KindInt, value.KindText, value.KindBool}
	cols := make([]catalog.Column, len(names))
	for i, n := range names {
		cols[i] = catalog.Column{Name: n, Type: kinds[i%3]}
	}
	return cols
}

// cfRich builds a catalog with tables of every column kind, an ALTERed table,
// a dropped table whose index name is free again, and hash and B+ tree
// indexes created across tables in interleaved order. The same calls always
// build the same catalog.
func cfRich(t *testing.T) *catalog.Catalog {
	t.Helper()
	c := catalog.New()
	mustCreate(t, c, "Users", []catalog.Column{
		{Name: "ID", Type: value.KindInt},
		{Name: "name", Type: value.KindText},
		{Name: "active", Type: value.KindBool},
		{Name: "age", Type: value.KindInt},
	})
	mustCreate(t, c, "flags", []catalog.Column{{Name: "on", Type: value.KindBool}})
	mustCreate(t, c, "notes", []catalog.Column{{Name: "body", Type: value.KindText}})
	mustCreate(t, c, "a", []catalog.Column{{Name: "x", Type: value.KindInt}})
	mustCreate(t, c, "gone", []catalog.Column{{Name: "g", Type: value.KindInt}})
	mustIndex(t, c, catalog.Index{Name: "ix_gone", Table: "gone", Column: "g", Method: catalog.IndexHash})
	mustIndex(t, c, catalog.Index{Name: "z_users_age", Table: "users", Column: "age", Method: catalog.IndexBTree})
	mustIndex(t, c, catalog.Index{Name: "ix_notes", Table: "notes", Column: "body", Method: catalog.IndexBTree})
	mustIndex(t, c, catalog.Index{Name: "a_users_id", Table: "users", Column: "id", Method: catalog.IndexHash})
	mustAdd(t, c, "users", catalog.Column{Name: "Email", Type: value.KindText})
	mustAdd(t, c, "users", catalog.Column{Name: "verified", Type: value.KindBool})
	mustIndex(t, c, catalog.Index{Name: "m_users_email", Table: "USERS", Column: "EMAIL", Method: catalog.IndexBTree})
	mustIndex(t, c, catalog.Index{Name: "m_users_id_b", Table: "users", Column: "id", Method: catalog.IndexBTree})
	mustIndex(t, c, catalog.Index{Name: "ix_flags", Table: "flags", Column: "on", Method: catalog.IndexHash})
	if err := c.DropTable("gone"); err != nil {
		t.Fatalf("DropTable(gone): %v", err)
	}
	mustIndex(t, c, catalog.Index{Name: "ix_gone", Table: "a", Column: "x", Method: catalog.IndexBTree})
	return c
}

// cfThree builds a 3-table catalog with an index.
func cfThree(t *testing.T) *catalog.Catalog {
	t.Helper()
	c := catalog.New()
	mustCreate(t, c, "t1", cfCols("a", "b", "c"))
	mustCreate(t, c, "t2", cfCols("d"))
	mustCreate(t, c, "t3", cfCols("e", "f"))
	mustIndex(t, c, catalog.Index{Name: "i1", Table: "t1", Column: "b", Method: catalog.IndexHash})
	mustIndex(t, c, catalog.Index{Name: "i3", Table: "t3", Column: "f", Method: catalog.IndexBTree})
	return c
}

func cfName60(prefix string, i int) string {
	s := fmt.Sprintf("%s%03d_", prefix, i)
	return s + strings.Repeat("n", 60-len(s))
}

// cfBig builds 100 tables of 50 columns, all names 60 characters, with
// indexes of both methods.
func cfBig(t *testing.T) *catalog.Catalog {
	t.Helper()
	c := catalog.New()
	// Create in descending order so TableNames order differs from creation order.
	for i := 99; i >= 0; i-- {
		cols := make([]catalog.Column, 50)
		kinds := []value.Kind{value.KindInt, value.KindText, value.KindBool}
		for j := range cols {
			cols[j] = catalog.Column{Name: cfName60("c", j), Type: kinds[(i+j)%3]}
		}
		mustCreate(t, c, cfName60("t", i), cols)
	}
	for i := 0; i < 100; i += 7 {
		m := catalog.IndexHash
		if i%2 == 0 {
			m = catalog.IndexBTree
		}
		mustIndex(t, c, catalog.Index{Name: cfName60("i", i), Table: cfName60("t", i), Column: cfName60("c", i%50), Method: m})
	}
	return c
}

// --- round trip ---

// AC1: a rich catalog survives encode and decode.
func TestCatalogFileRoundTripRich(t *testing.T) {
	c := cfRich(t)
	d := cfMustDecode(t, c.Encode())
	cfWantEqual(t, d, c)
	// Spot-check the pieces the fixture is built to exercise.
	wantSchema(t, d, "users", "users", []catalog.Column{
		{Name: "id", Type: value.KindInt},
		{Name: "name", Type: value.KindText},
		{Name: "active", Type: value.KindBool},
		{Name: "age", Type: value.KindInt},
		{Name: "email", Type: value.KindText},
		{Name: "verified", Type: value.KindBool},
	})
	wantIndexes(t, d, "users", []catalog.Index{
		{Name: "z_users_age", Table: "users", Column: "age", Method: catalog.IndexBTree},
		{Name: "a_users_id", Table: "users", Column: "id", Method: catalog.IndexHash},
		{Name: "m_users_email", Table: "users", Column: "email", Method: catalog.IndexBTree},
		{Name: "m_users_id_b", Table: "users", Column: "id", Method: catalog.IndexBTree},
	})
	wantIndexDef(t, d, "ix_gone", catalog.Index{Name: "ix_gone", Table: "a", Column: "x", Method: catalog.IndexBTree})
	if _, err := d.Table("gone"); err == nil {
		t.Errorf("Table(gone) on decoded catalog: want error, the table was dropped")
	}
	if !slices.Equal(d.TableNames(), []string{"a", "flags", "notes", "users"}) {
		t.Errorf("TableNames = %v", d.TableNames())
	}
}

// AC1: 100 tables of 50 columns with 60-character names.
func TestCatalogFileRoundTripBig(t *testing.T) {
	c := cfBig(t)
	enc := c.Encode()
	cfWantHeader(t, enc)
	d := cfMustDecode(t, enc)
	cfWantEqual(t, d, c)
	if n := len(d.TableNames()); n != 100 {
		t.Errorf("decoded %d tables, want 100", n)
	}
}

// AC1: each single kind of column survives alone.
func TestCatalogFileRoundTripEachKind(t *testing.T) {
	for _, k := range []value.Kind{value.KindInt, value.KindText, value.KindBool} {
		c := catalog.New()
		mustCreate(t, c, "t", []catalog.Column{{Name: "c", Type: k}})
		d := cfMustDecode(t, c.Encode())
		cfWantEqual(t, d, c)
		if tb := mustTable(t, d, "t"); tb.Columns[0].Type != k {
			t.Errorf("kind %v decoded as %v", k, tb.Columns[0].Type)
		}
	}
}

// AC1: the decoded catalog accepts CreateTable, CreateIndex, AddColumn and
// DropTable as the original would.
func TestCatalogFileDecodedAcceptsDDLLikeOriginal(t *testing.T) {
	orig := cfRich(t)
	dec := cfMustDecode(t, orig.Encode())
	type op struct {
		what string
		do   func(c *catalog.Catalog) error
	}
	ops := []op{
		{"CreateTable existing users", func(c *catalog.Catalog) error { return c.CreateTable("USERS", cfCols("q")) }},
		{"CreateTable named like index", func(c *catalog.Catalog) error { return c.CreateTable("a_users_id", cfCols("q")) }},
		{"CreateTable freed name gone", func(c *catalog.Catalog) error { return c.CreateTable("gone", cfCols("q", "r")) }},
		{"CreateIndex existing name", func(c *catalog.Catalog) error {
			return c.CreateIndex(catalog.Index{Name: "z_users_age", Table: "users", Column: "name", Method: catalog.IndexHash})
		}},
		{"CreateIndex named like table", func(c *catalog.Catalog) error {
			return c.CreateIndex(catalog.Index{Name: "notes", Table: "users", Column: "name", Method: catalog.IndexHash})
		}},
		{"CreateIndex on added column", func(c *catalog.Catalog) error {
			return c.CreateIndex(catalog.Index{Name: "ix_verified", Table: "users", Column: "verified", Method: catalog.IndexHash})
		}},
		{"CreateIndex missing column", func(c *catalog.Catalog) error {
			return c.CreateIndex(catalog.Index{Name: "ix_nope", Table: "users", Column: "nope", Method: catalog.IndexHash})
		}},
		{"AddColumn duplicate of added", func(c *catalog.Catalog) error {
			return c.AddColumn("users", catalog.Column{Name: "EMAIL", Type: value.KindText})
		}},
		{"AddColumn duplicate of original", func(c *catalog.Catalog) error {
			return c.AddColumn("flags", catalog.Column{Name: "on", Type: value.KindInt})
		}},
		{"AddColumn new", func(c *catalog.Catalog) error {
			return c.AddColumn("flags", catalog.Column{Name: "extra", Type: value.KindText})
		}},
		{"DropTable users", func(c *catalog.Catalog) error { return c.DropTable("users") }},
		{"Index of dropped table's index", func(c *catalog.Catalog) error { _, err := c.Index("m_users_email"); return err }},
		{"CreateTable reusing dropped index name", func(c *catalog.Catalog) error {
			return c.CreateTable("m_users_email", cfCols("k"))
		}},
		{"DropTable missing", func(c *catalog.Catalog) error { return c.DropTable("users") }},
		{"CreateTable new", func(c *catalog.Catalog) error { return c.CreateTable("fresh", cfCols("k", "l", "m")) }},
		{"CreateIndex new", func(c *catalog.Catalog) error {
			return c.CreateIndex(catalog.Index{Name: "ix_fresh", Table: "fresh", Column: "m", Method: catalog.IndexBTree})
		}},
	}
	for _, o := range ops {
		want := cfOutcome(o.do(orig))
		got := cfOutcome(o.do(dec))
		if got != want {
			t.Errorf("%s: decoded catalog gives %s, original gives %s", o.what, got, want)
		}
	}
	cfWantEqual(t, dec, orig)
	if !bytes.Equal(dec.Encode(), orig.Encode()) {
		t.Errorf("after the same DDL, encodings differ")
	}
}

// AC2: New() round trips to an empty, usable catalog.
func TestCatalogFileRoundTripEmpty(t *testing.T) {
	enc := catalog.New().Encode()
	cfWantHeader(t, enc)
	d := cfMustDecode(t, enc)
	if n := d.TableNames(); len(n) != 0 {
		t.Errorf("TableNames = %v, want none", n)
	}
	if _, err := d.Index("anything"); err == nil {
		t.Errorf("Index(anything): want error on empty catalog")
	}
	// The empty decoded catalog must be usable.
	mustCreate(t, d, "t", cfCols("a"))
	mustIndex(t, d, catalog.Index{Name: "i", Table: "t", Column: "a", Method: catalog.IndexHash})
	wantIndexes(t, d, "t", []catalog.Index{{Name: "i", Table: "t", Column: "a", Method: catalog.IndexHash}})
}

// AC2: the header is pinned for non-empty catalogs too.
func TestCatalogFileHeaderNonEmpty(t *testing.T) {
	cfWantHeader(t, cfThree(t).Encode())
	cfWantHeader(t, cfRich(t).Encode())
	if len(cfThree(t).Encode()) <= 10 {
		t.Errorf("3-table encoding has no body")
	}
}

// --- corruption ---

// AC3: every single changed byte is detected.
func TestCatalogFileEveryByteChangeDetected(t *testing.T) {
	enc := cfThree(t).Encode()
	for _, flip := range []byte{0xFF, 0x01, 0x80} {
		for off := range enc {
			bad := slices.Clone(enc)
			bad[off] ^= flip
			c, err := catalog.Decode(cfTight(bad))
			want := "checksum mismatch"
			if off < 4 {
				want = "not a catalog file"
			}
			if c != nil && err == nil {
				t.Errorf("offset %d ^%#x: Decode accepted corrupt bytes", off, flip)
				continue
			}
			cfExecHolding(t, fmt.Sprintf("offset %d ^%#x", off, flip), err, want)
		}
	}
}

// AC3: every truncation, including to 0 bytes, is an ExecError.
func TestCatalogFileTruncationDetected(t *testing.T) {
	for _, c := range []*catalog.Catalog{cfThree(t), catalog.New()} {
		enc := c.Encode()
		for n := 0; n < len(enc); n++ {
			_, err := catalog.Decode(cfTight(enc[:n]))
			cfExecHolding(t, fmt.Sprintf("cut to %d of %d", n, len(enc)), err, "")
		}
	}
	_, err := catalog.Decode(nil)
	cfExecHolding(t, "Decode(nil)", err, "")
}

// AC3: the length check comes first: a short buffer starting with the magic
// is still an ExecError, and 10+ bytes without the magic is not a catalog file.
func TestCatalogFileShortAndWrongMagic(t *testing.T) {
	for _, b := range [][]byte{[]byte("LUSC"), []byte("LUSC\x01\x00\x00\x00\x00")} {
		_, err := catalog.Decode(cfTight(b))
		cfExecHolding(t, fmt.Sprintf("Decode(%q)", b), err, "")
	}
	// Big-endian magic, with a valid CRC and version.
	enc := catalog.New().Encode()
	copy(enc[0:4], "CSUL")
	cfRestamp(enc)
	_, err := catalog.Decode(cfTight(enc))
	cfExecHolding(t, "reversed magic", err, "not a catalog file")
	// Ten zero bytes.
	_, err = catalog.Decode(make([]byte, 10))
	cfExecHolding(t, "ten zero bytes", err, "not a catalog file")
	// Not a catalog at all, e.g. a text file.
	_, err = catalog.Decode([]byte("CREATE TABLE t (a INTEGER);\n"))
	cfExecHolding(t, "text file", err, "not a catalog file")
}

// AC3 ordering: magic is checked before the CRC, the CRC before the version.
func TestCatalogFileCheckOrder(t *testing.T) {
	enc := cfThree(t).Encode()
	// Bad magic and bad CRC: magic wins.
	b := slices.Clone(enc)
	b[0] = 'X'
	b[len(b)-1] ^= 0xFF
	_, err := catalog.Decode(cfTight(b))
	cfExecHolding(t, "bad magic and CRC", err, "not a catalog file")
	// Version 2 without recomputing the CRC: checksum mismatch.
	b = slices.Clone(enc)
	binary.LittleEndian.PutUint16(b[4:6], 2)
	_, err = catalog.Decode(cfTight(b))
	cfExecHolding(t, "version 2, stale CRC", err, "checksum mismatch")
	if err != nil && strings.Contains(err.Error(), "unsupported format version") {
		t.Errorf("version 2, stale CRC: %q reports the version, want the CRC first", err.Error())
	}
}

// AC4: a version other than 1 with a correct CRC is unsupported.
// TestCatalogFileHeaderOnlyLength pins the length boundary: exactly 10 bytes
// passes the length check (notes: "at least 10 bytes"), so the later checks
// decide the error; 9 bytes fails the length check.
func TestCatalogFileHeaderOnlyLength(t *testing.T) {
	header := func(version uint16) []byte {
		b := make([]byte, 10)
		copy(b[0:4], "LUSC")
		binary.LittleEndian.PutUint16(b[4:6], version)
		cfRestamp(b)
		return b
	}
	// 10 bytes, magic right, CRC right, version 2: the version check reports it.
	_, err := catalog.Decode(cfTight(header(2)))
	cfExecHolding(t, "10-byte header, version 2", err, "unsupported format version 2")
	// 10 bytes, magic right, CRC wrong: the CRC check reports it.
	b := header(1)
	b[6] ^= 0xFF
	_, err = catalog.Decode(cfTight(b))
	cfExecHolding(t, "10-byte header, bad CRC", err, "checksum mismatch")
	// A real encoding cut to exactly 10 bytes: magic right, CRC no longer
	// matches the shorter bytes.
	enc := cfThree(t).Encode()
	_, err = catalog.Decode(cfTight(enc[:10]))
	cfExecHolding(t, "3-table encoding cut to 10 bytes", err, "checksum mismatch")
	// 9 bytes fails the length check whatever they hold.
	_, err = catalog.Decode(cfTight(header(2)[:9]))
	cfExecHolding(t, "9-byte header", err, "")
}

func TestCatalogFileUnsupportedVersion(t *testing.T) {
	for _, base := range []*catalog.Catalog{cfThree(t), catalog.New()} {
		for _, v := range []uint16{2, 0, 256, 257, 65535} {
			b := base.Encode()
			binary.LittleEndian.PutUint16(b[4:6], v)
			cfRestamp(b)
			c, err := catalog.Decode(cfTight(b))
			if err == nil {
				t.Errorf("version %d: Decode accepted it (catalog %v)", v, c != nil)
				continue
			}
			cfExecHolding(t, fmt.Sprintf("version %d", v), err, fmt.Sprintf("unsupported format version %d", v))
		}
	}
	// Restamping version 1 gives back a valid encoding (the helper is right).
	b := cfThree(t).Encode()
	cfRestamp(b)
	cfWantEqual(t, cfMustDecode(t, b), cfThree(t))
}

// --- determinism ---

// AC9: Encode is deterministic.
func TestCatalogFileEncodeDeterministic(t *testing.T) {
	c := cfBig(t)
	a := c.Encode()
	b := c.Encode()
	if !bytes.Equal(a, b) {
		t.Errorf("two Encode calls on one catalog differ")
	}
	if !bytes.Equal(cfBig(t).Encode(), a) {
		t.Errorf("two catalogs built by the same calls encode differently")
	}
	if !bytes.Equal(cfRich(t).Encode(), cfRich(t).Encode()) {
		t.Errorf("two rich catalogs built by the same calls encode differently")
	}
	// Encode must not change the catalog.
	cfWantEqual(t, c, cfBig(t))
}

// AC1/AC9: the encoding reflects content: different catalogs differ, and a
// decoded catalog re-encodes to the same bytes.
func TestCatalogFileReencodeEqual(t *testing.T) {
	for _, c := range []*catalog.Catalog{catalog.New(), cfThree(t), cfRich(t), cfBig(t)} {
		enc := c.Encode()
		if !bytes.Equal(cfMustDecode(t, enc).Encode(), enc) {
			t.Errorf("decoded catalog re-encodes differently")
		}
	}
	if bytes.Equal(cfThree(t).Encode(), catalog.New().Encode()) {
		t.Errorf("3-table catalog encodes like New()")
	}
}

// --- Save and Load ---

func cfRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	return b
}

func cfWantMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s exists (Lstat err %v), want it gone", filepath.Base(path), err)
	}
}

func cfWrite(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
}

func cfMustLoad(t *testing.T, dir string) *catalog.Catalog {
	t.Helper()
	c, err := catalog.Load(dir)
	if err != nil {
		t.Fatalf("Load: unexpected error %v", err)
	}
	return c
}

// AC5: Save writes the encoding to catalog, leaves no catalog.tmp, and Load
// returns an equal catalog.
func TestCatalogSaveLoad(t *testing.T) {
	for _, c := range []*catalog.Catalog{catalog.New(), cfThree(t), cfRich(t), cfBig(t)} {
		dir := t.TempDir()
		if err := catalog.Save(dir, c, nil); err != nil {
			t.Fatalf("Save: %v", err)
		}
		if got := cfRead(t, filepath.Join(dir, "catalog")); !bytes.Equal(got, c.Encode()) {
			t.Errorf("catalog holds %d bytes, not the %d-byte encoding", len(got), len(c.Encode()))
		}
		cfWantMissing(t, filepath.Join(dir, "catalog.tmp"))
		cfWantEqual(t, cfMustLoad(t, dir), c)
	}
}

// AC5: Save replaces an earlier, longer catalog completely.
func TestCatalogSaveReplacesLongerCatalog(t *testing.T) {
	dir := t.TempDir()
	if err := catalog.Save(dir, cfBig(t), nil); err != nil {
		t.Fatalf("Save big: %v", err)
	}
	c := cfThree(t)
	if err := catalog.Save(dir, c, nil); err != nil {
		t.Fatalf("Save three: %v", err)
	}
	if got := cfRead(t, filepath.Join(dir, "catalog")); !bytes.Equal(got, c.Encode()) {
		t.Errorf("catalog holds %d bytes, want the %d-byte encoding", len(got), len(c.Encode()))
	}
	cfWantMissing(t, filepath.Join(dir, "catalog.tmp"))
	cfWantEqual(t, cfMustLoad(t, dir), c)
}

// AC5: a stale catalog.tmp with other bytes (longer and shorter) is replaced.
func TestCatalogSaveOverStaleTmp(t *testing.T) {
	c := cfThree(t)
	enc := c.Encode()
	for _, stale := range [][]byte{
		bytes.Repeat([]byte{0xFF}, len(enc)*3),
		{0x01},
		catalog.New().Encode(),
		{},
	} {
		dir := t.TempDir()
		cfWrite(t, filepath.Join(dir, "catalog.tmp"), stale)
		if err := catalog.Save(dir, c, nil); err != nil {
			t.Fatalf("Save over %d-byte catalog.tmp: %v", len(stale), err)
		}
		if got := cfRead(t, filepath.Join(dir, "catalog")); !bytes.Equal(got, enc) {
			t.Errorf("stale tmp of %d bytes: catalog holds %d bytes, want the %d-byte encoding", len(stale), len(got), len(enc))
		}
		cfWantMissing(t, filepath.Join(dir, "catalog.tmp"))
		cfWantEqual(t, cfMustLoad(t, dir), c)
	}
}

// AC6: catalog.tmp is a non-empty directory: Save fails naming it, catalog
// keeps its earlier bytes, and the hook is never reached.
func TestCatalogSaveTmpIsDirectory(t *testing.T) {
	dir := t.TempDir()
	old := cfThree(t)
	if err := catalog.Save(dir, old, nil); err != nil {
		t.Fatalf("first Save: %v", err)
	}
	before := cfRead(t, filepath.Join(dir, "catalog"))
	tmp := filepath.Join(dir, "catalog.tmp")
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	cfWrite(t, filepath.Join(tmp, "x"), []byte("x"))
	var points []string
	err := catalog.Save(dir, cfRich(t), func(p string) error { points = append(points, p); return nil })
	cfExecHolding(t, "Save with catalog.tmp a directory", err, "catalog.tmp")
	if got := cfRead(t, filepath.Join(dir, "catalog")); !bytes.Equal(got, before) {
		t.Errorf("catalog changed after a failed Save")
	}
	if len(points) != 0 {
		t.Errorf("hook called at %v, want no calls when writing catalog.tmp fails", points)
	}
	cfWantEqual(t, cfMustLoad(t, dir), old)
}

var errCfStop = errors.New("cf: crash here")

// AC7: the hook stops Save at catalog-written.
func TestCatalogSaveHookStopsAtWritten(t *testing.T) {
	dir := t.TempDir()
	old := cfThree(t)
	if err := catalog.Save(dir, old, nil); err != nil {
		t.Fatalf("first Save: %v", err)
	}
	before := cfRead(t, filepath.Join(dir, "catalog"))
	c := cfRich(t)
	var points []string
	err := catalog.Save(dir, c, func(p string) error {
		points = append(points, p)
		if p == "catalog-written" {
			return errCfStop
		}
		return nil
	})
	cfExecHolding(t, "stop at catalog-written", err, "")
	if !errors.Is(err, errCfStop) {
		t.Errorf("errors.Is(err, hook error) = false for %v", err)
	}
	if !slices.Equal(points, []string{"catalog-written"}) {
		t.Errorf("hook points = %v, want [catalog-written]", points)
	}
	if got := cfRead(t, filepath.Join(dir, "catalog")); !bytes.Equal(got, before) {
		t.Errorf("catalog changed, want its earlier bytes")
	}
	if got := cfRead(t, filepath.Join(dir, "catalog.tmp")); !bytes.Equal(got, c.Encode()) {
		t.Errorf("catalog.tmp holds %d bytes, want the %d-byte new encoding", len(got), len(c.Encode()))
	}
	// Load still reads catalog, not catalog.tmp.
	cfWantEqual(t, cfMustLoad(t, dir), old)
}

// AC7: stopping at catalog-written with no earlier catalog leaves none.
func TestCatalogSaveHookStopsAtWrittenFirstSave(t *testing.T) {
	dir := t.TempDir()
	c := cfThree(t)
	err := catalog.Save(dir, c, func(p string) error {
		if p == "catalog-written" {
			return errCfStop
		}
		return nil
	})
	cfExecHolding(t, "stop at catalog-written", err, "")
	if !errors.Is(err, errCfStop) {
		t.Errorf("errors.Is(err, hook error) = false for %v", err)
	}
	cfWantMissing(t, filepath.Join(dir, "catalog"))
	if got := cfRead(t, filepath.Join(dir, "catalog.tmp")); !bytes.Equal(got, c.Encode()) {
		t.Errorf("catalog.tmp does not hold the new encoding")
	}
}

// AC7: the hook stops Save at catalog-renamed.
func TestCatalogSaveHookStopsAtRenamed(t *testing.T) {
	dir := t.TempDir()
	if err := catalog.Save(dir, cfThree(t), nil); err != nil {
		t.Fatalf("first Save: %v", err)
	}
	c := cfRich(t)
	var points []string
	err := catalog.Save(dir, c, func(p string) error {
		points = append(points, p)
		if p == "catalog-renamed" {
			return errCfStop
		}
		return nil
	})
	cfExecHolding(t, "stop at catalog-renamed", err, "")
	if !errors.Is(err, errCfStop) {
		t.Errorf("errors.Is(err, hook error) = false for %v", err)
	}
	if !slices.Equal(points, []string{"catalog-written", "catalog-renamed"}) {
		t.Errorf("hook points = %v, want [catalog-written catalog-renamed]", points)
	}
	if got := cfRead(t, filepath.Join(dir, "catalog")); !bytes.Equal(got, c.Encode()) {
		t.Errorf("catalog does not hold the new encoding")
	}
	cfWantMissing(t, filepath.Join(dir, "catalog.tmp"))
	cfWantEqual(t, cfMustLoad(t, dir), c)
}

// AC7: a hook returning nil sees each point in order, with the files as
// they are at that point, and Save succeeds.
func TestCatalogSaveHookOrderAndState(t *testing.T) {
	dir := t.TempDir()
	if err := catalog.Save(dir, cfThree(t), nil); err != nil {
		t.Fatalf("first Save: %v", err)
	}
	before := cfRead(t, filepath.Join(dir, "catalog"))
	c := cfRich(t)
	enc := c.Encode()
	var points []string
	err := catalog.Save(dir, c, func(p string) error {
		points = append(points, p)
		cat, cerr := os.ReadFile(filepath.Join(dir, "catalog"))
		tmp, terr := os.ReadFile(filepath.Join(dir, "catalog.tmp"))
		switch p {
		case "catalog-written":
			if cerr != nil || !bytes.Equal(cat, before) {
				t.Errorf("at catalog-written: catalog is not its earlier bytes (err %v)", cerr)
			}
			if terr != nil || !bytes.Equal(tmp, enc) {
				t.Errorf("at catalog-written: catalog.tmp is not the new encoding (err %v)", terr)
			}
		case "catalog-renamed":
			if cerr != nil || !bytes.Equal(cat, enc) {
				t.Errorf("at catalog-renamed: catalog is not the new encoding (err %v)", cerr)
			}
			if !errors.Is(terr, os.ErrNotExist) {
				t.Errorf("at catalog-renamed: catalog.tmp still exists (err %v)", terr)
			}
		default:
			t.Errorf("unexpected hook point %q", p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Save with nil-returning hook: %v", err)
	}
	if !slices.Equal(points, []string{"catalog-written", "catalog-renamed"}) {
		t.Errorf("hook points = %v, want [catalog-written catalog-renamed]", points)
	}
	if got := cfRead(t, filepath.Join(dir, "catalog")); !bytes.Equal(got, enc) {
		t.Errorf("catalog does not hold the new encoding")
	}
	cfWantMissing(t, filepath.Join(dir, "catalog.tmp"))
	cfWantEqual(t, cfMustLoad(t, dir), c)
}

// AC8: Load of a directory without catalog fails, even with catalog.tmp.
func TestCatalogLoadMissingCatalog(t *testing.T) {
	dir := t.TempDir()
	c, err := catalog.Load(dir)
	cfExecHolding(t, "Load empty dir", err, "catalog")
	if err == nil && c != nil {
		t.Errorf("Load empty dir returned a catalog")
	}
	cfWrite(t, filepath.Join(dir, "catalog.tmp"), cfThree(t).Encode())
	_, err = catalog.Load(dir)
	cfExecHolding(t, "Load dir with only catalog.tmp", err, "catalog")
}

// AC8: Save and Load of a missing directory fail.
func TestCatalogMissingDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nope")
	err := catalog.Save(dir, cfThree(t), nil)
	cfExecHolding(t, "Save missing dir", err, "catalog")
	_, err = catalog.Load(dir)
	cfExecHolding(t, "Load missing dir", err, "catalog")
	if _, serr := os.Stat(dir); !errors.Is(serr, os.ErrNotExist) {
		t.Errorf("Save created the missing directory (Stat err %v)", serr)
	}
}

// AC8: with catalog.tmp next to catalog, Load reads catalog.
func TestCatalogLoadIgnoresTmp(t *testing.T) {
	dir := t.TempDir()
	a := cfThree(t)
	if err := catalog.Save(dir, a, nil); err != nil {
		t.Fatal(err)
	}
	cfWrite(t, filepath.Join(dir, "catalog.tmp"), cfRich(t).Encode())
	cfWantEqual(t, cfMustLoad(t, dir), a)
	// And a garbage catalog.tmp does not matter either.
	cfWrite(t, filepath.Join(dir, "catalog.tmp"), []byte{0xFF, 0x01})
	cfWantEqual(t, cfMustLoad(t, dir), a)
}

// AC3/AC8: Load of a corrupt catalog file is an ExecError from the checks.
func TestCatalogLoadCorrupt(t *testing.T) {
	dir := t.TempDir()
	enc := cfThree(t).Encode()
	bad := slices.Clone(enc)
	bad[len(bad)-1] ^= 0x01
	cfWrite(t, filepath.Join(dir, "catalog"), bad)
	_, err := catalog.Load(dir)
	cfExecHolding(t, "Load corrupt", err, "checksum mismatch")
	cfWrite(t, filepath.Join(dir, "catalog"), nil)
	_, err = catalog.Load(dir)
	cfExecHolding(t, "Load empty file", err, "")
	cfWrite(t, filepath.Join(dir, "catalog"), enc)
	cfWantEqual(t, cfMustLoad(t, dir), cfThree(t))
}

// AC8: Load of a catalog that is a directory is an ExecError naming it.
func TestCatalogLoadCatalogIsDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "catalog"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := catalog.Load(dir)
	cfExecHolding(t, "Load with catalog a directory", err, "catalog")
}
