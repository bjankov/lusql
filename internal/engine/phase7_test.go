package engine_test

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"lusql/internal/engine"
	"lusql/internal/value"
)

// Step 69: bounded memory with a tiny pool and a large dataset (D-32, D-25,
// D-27, D-09). Memory is the Go heap in use (runtime.MemStats.HeapInuse)
// after runtime.GC. Results are held in memory (a documented limitation),
// so the checks use selective queries and RowCount, never a full SELECT.

const (
	bmFrames    = 8
	bmPerStmt   = 200
	bmStmts     = 1024
	bmRows      = bmPerStmt * bmStmts // 204800
	bmPadLen    = 256                 // bmRows * bmPadLen = 50 MiB exactly
	bmHeapLimit = 32 << 20
	bmKMul      = 7919 // prime, coprime with bmRows: k is a permutation of 0..bmRows-1
)

// bmK is row id's value of the B+ tree indexed column k, a permutation of
// the ids so the tree's inserts don't arrive in key order.
func bmK(id int) int { return (id * bmKMul) % bmRows }

// bmPad is row id's TEXT value: 256 bytes, distinct per row.
func bmPad(id int) string {
	s := fmt.Sprintf("p%07d-", id)
	return strings.Repeat(s, bmPadLen/len(s)+1)[:bmPadLen]
}

// bmInsert is statement n (0-based) of the load: rows n*200 .. n*200+199.
func bmInsert(n int) string {
	var b strings.Builder
	b.WriteString("INSERT INTO big VALUES ")
	for i := 0; i < bmPerStmt; i++ {
		id := n*bmPerStmt + i
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "(%d, %d, '%s')", id, bmK(id), bmPad(id))
	}
	b.WriteString(";")
	return b.String()
}

func bmHeapInUse() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapInuse
}

func bmResident(t *testing.T, e *engine.Engine, when string) {
	t.Helper()
	if n := e.ResidentPages(); n > bmFrames {
		t.Fatalf("%s: ResidentPages %d, want at most %d", when, n, bmFrames)
	}
}

func bmRowCount(t *testing.T, e *engine.Engine, when string) {
	t.Helper()
	n, err := e.RowCount("big")
	if err != nil {
		t.Fatalf("%s: RowCount(big): %v", when, err)
	}
	if n != bmRows {
		t.Fatalf("%s: RowCount(big) = %d, want %d", when, n, bmRows)
	}
}

// bmPlanHas runs `.plan sql` and requires a Plan line containing want.
func bmPlanHas(t *testing.T, e *engine.Engine, sql, want string) {
	t.Helper()
	r := dkOK(t, e, ".plan "+sql)
	for _, l := range r.Plan {
		if strings.Contains(l, want) {
			return
		}
	}
	t.Fatalf(".plan %s = %q, want a line holding %q", sql, r.Plan, want)
}

func bmWantRows(t *testing.T, e *engine.Engine, sql string, want [][]value.Value) {
	t.Helper()
	r := dkOK(t, e, sql)
	if len(want) == 0 && len(r.Rows) == 0 {
		return
	}
	if !reflect.DeepEqual(r.Rows, want) {
		t.Fatalf("%s:\n got  %v\n want %v", sql, r.Rows, want)
	}
}

// Step 69, acceptance 1 and 2.
func TestBoundedMemoryLargeDataset(t *testing.T) {
	if testing.Short() {
		t.Skip("loads 50 MiB of rows")
	}
	dir := t.TempDir()
	e := dkOpen(t, dir, bmFrames)
	closed := false
	defer func() {
		if !closed {
			_ = e.Close()
		}
	}()

	// ---- acceptance 1: load 50 MiB through 200-row INSERTs, two indexes.
	dkOK(t, e, "CREATE TABLE big (id INTEGER, k INTEGER, pad TEXT);")
	dkOK(t, e, "CREATE INDEX big_id ON big(id) USING HASH;")
	dkOK(t, e, "CREATE INDEX big_k ON big(k) USING BTREE;")
	bmResident(t, e, "after DDL")
	for n := 0; n < bmStmts; n++ {
		r := dkOK(t, e, bmInsert(n))
		if r.Count != bmPerStmt {
			t.Fatalf("statement %d: INSERT count %d, want %d", n, r.Count, bmPerStmt)
		}
		bmResident(t, e, fmt.Sprintf("after INSERT statement %d", n+1))
		if (n+1)%1000 == 0 || n+1 == bmStmts {
			if h := bmHeapInUse(); h >= bmHeapLimit {
				t.Fatalf("after %d INSERT statements: Go heap in use %d bytes (%.1f MiB), want under 32 MiB",
					n+1, h, float64(h)/(1<<20))
			}
		}
	}
	bmRowCount(t, e, "after the load")
	if ev := e.PoolStats().Evictions; ev <= 10000 {
		t.Fatalf("after the load: Evictions %d, want more than 10000", ev)
	}

	if err := e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	closed = true

	// ---- acceptance 2: selective SELECTs after Close and Open are exact.
	e = dkOpen(t, dir, bmFrames)
	closed = false
	bmResident(t, e, "after reopen")
	bmRowCount(t, e, "after reopen")
	if h := bmHeapInUse(); h >= bmHeapLimit {
		t.Fatalf("after reopen: Go heap in use %d bytes, want under 32 MiB", h)
	}

	// Hash index scan: one row by id, near the end of the load.
	const hid = 187654
	hashQ := fmt.Sprintf("SELECT id, k, pad FROM big WHERE id = %d;", hid)
	bmPlanHas(t, e, hashQ, "IndexScan big USING big_id (HASH)")
	bmWantRows(t, e, hashQ, [][]value.Value{{value.Int(hid), value.Int(int64(bmK(hid))), value.Text(bmPad(hid))}})
	bmResident(t, e, "after the hash index scan")

	// A missing id gives no rows.
	bmWantRows(t, e, fmt.Sprintf("SELECT id FROM big WHERE id = %d;", bmRows), nil)

	// B+ tree index scan: 12 consecutive k values, rows scattered over the heap.
	const klo, khi = 100000, 100011
	treeQ := fmt.Sprintf("SELECT k, id FROM big WHERE k >= %d AND k <= %d ORDER BY k;", klo, khi)
	bmPlanHas(t, e, treeQ, "IndexScan big USING big_k (BTREE)")
	idOfK := map[int]int{}
	for id := 0; id < bmRows; id++ {
		if k := bmK(id); k >= klo && k <= khi {
			idOfK[k] = id
		}
	}
	var treeWant [][]value.Value
	for k := klo; k <= khi; k++ {
		id, ok := idOfK[k]
		if !ok {
			t.Fatalf("test bug: no id has k %d", k)
		}
		treeWant = append(treeWant, []value.Value{value.Int(int64(k)), value.Int(int64(id))})
	}
	bmWantRows(t, e, treeQ, treeWant)
	bmResident(t, e, "after the B+ tree index scan")

	// Seq scan with a filter on the unindexed pad column: exactly one row.
	const sid = 3141
	seqQ := fmt.Sprintf("SELECT id, k FROM big WHERE pad = '%s';", bmPad(sid))
	bmPlanHas(t, e, seqQ, "SeqScan big")
	bmPlanHas(t, e, seqQ, "Filter big.pad = ")
	seqWant := [][]value.Value{{value.Int(sid), value.Int(int64(bmK(sid)))}}
	bmWantRows(t, e, seqQ, seqWant)
	bmResident(t, e, "after the first seq scan")

	// The table doesn't stay resident: the same seq scan again misses.
	before := e.PoolStats().Misses
	bmWantRows(t, e, seqQ, seqWant)
	after := e.PoolStats().Misses
	if after <= before {
		t.Fatalf("second seq scan: Misses %d -> %d, want new misses (the table must not stay resident)", before, after)
	}
	bmResident(t, e, "after the second seq scan")
	if h := bmHeapInUse(); h >= bmHeapLimit {
		t.Fatalf("after the SELECTs: Go heap in use %d bytes, want under 32 MiB", h)
	}

	if err := e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	closed = true
}

// ---- Step 69, acceptance 5: planning an insert reads only the candidate
// pages of the free-space map (D-17, D-40), not every heap page.

// fsTextLen is the length of each of fsRow's six TEXT values: inline
// (at most storage.InlineTextSize), and six of them make a row of about
// 1400 bytes, so exactly two rows fit a 4 KiB slotted page whatever the
// few bytes of row and slot framing: 3 × 1384 > 4096.
const fsTextLen = 230

// fsRow is row id of table name, all six TEXT values distinct per row.
func fsRow(id int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "(%d", id)
	for c := 0; c < 6; c++ {
		s := fmt.Sprintf("r%06dc%d-", id, c)
		fmt.Fprintf(&b, ", '%s'", strings.Repeat(s, fsTextLen/len(s)+1)[:fsTextLen])
	}
	b.WriteString(")")
	return b.String()
}

// fsHeapPages is the page count of name's heap file, `<name>.heap`.
func fsHeapPages(t *testing.T, dir, name string) int64 {
	t.Helper()
	fi, err := os.Stat(filepath.Join(dir, name+".heap"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size()%4096 != 0 {
		t.Fatalf("%s.heap is %d bytes, not whole 4 KiB pages", name, fi.Size())
	}
	return fi.Size() / 4096
}

// fsInsertCost builds table t with rows rows (no deletes) in a new
// directory, reopens it with PoolFrames 8, and returns how much
// PoolStats Hits + Misses grow during one single-row INSERT.
func fsInsertCost(t *testing.T, rows int, wantPages int64) uint64 {
	t.Helper()
	dir := t.TempDir()
	e := dkOpen(t, dir, bmFrames)
	dkOK(t, e, "CREATE TABLE t (id INTEGER, a TEXT, b TEXT, c TEXT, d TEXT, e TEXT, f TEXT);")
	for start := 0; start < rows; start += 100 {
		var b strings.Builder
		b.WriteString("INSERT INTO t VALUES ")
		for id := start; id < rows && id < start+100; id++ {
			if id > start {
				b.WriteString(", ")
			}
			b.WriteString(fsRow(id))
		}
		b.WriteString(";")
		dkOK(t, e, b.String())
	}
	dkClose(t, e)
	// rows is odd, so the last page holds one row and has room for another.
	if p := fsHeapPages(t, dir, "t"); p != wantPages {
		t.Fatalf("test premise: %d rows fill %d heap pages, want %d (two rows per page)", rows, p, wantPages)
	}

	e = dkOpen(t, dir, bmFrames)
	defer dkClose(t, e)
	before := e.PoolStats()
	r := dkOK(t, e, "INSERT INTO t VALUES "+fsRow(rows)+";")
	after := e.PoolStats()
	if r.Count != 1 {
		t.Fatalf("INSERT count %d, want 1", r.Count)
	}
	if n, err := e.RowCount("t"); err != nil || n != rows+1 {
		t.Fatalf("RowCount(t) = %d, %v, want %d", n, err, rows+1)
	}
	// The new row goes on the last page, which has room: no new page.
	if p := fsHeapPages(t, dir, "t"); p != wantPages {
		t.Fatalf("after the INSERT: %d heap pages, want %d (the last page had room)", p, wantPages)
	}
	bmWantRows(t, e, fmt.Sprintf("SELECT id FROM t WHERE id = %d;", rows),
		[][]value.Value{{value.Int(int64(rows))}})
	return (after.Hits + after.Misses) - (before.Hits + before.Misses)
}

// Step 69, acceptance 5.
func TestInsertCostIndependentOfHeapSize(t *testing.T) {
	small := fsInsertCost(t, 19, 10)
	large := fsInsertCost(t, 3999, 2000)
	if small == 0 {
		t.Fatalf("INSERT on the 10-page table: Hits + Misses grew by 0, want the pages it read")
	}
	if large != small {
		t.Fatalf("one INSERT: Hits + Misses grew by %d on a 2000-page table and by %d on a 10-page table, want the same",
			large, small)
	}
}
