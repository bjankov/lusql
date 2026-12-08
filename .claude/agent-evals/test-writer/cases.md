# test-writer eval cases

## Case 1: Ordinary step from the plan (Value and Compare)
**Should:** Black-box tests in `internal/value/*_test.go` declaring `package value_test`, covering every acceptance line of Step 2: the four constructors and `Null()` equal to `Value{}`; INTEGER order including `math.MinInt64` vs `math.MaxInt64` both ways; TEXT byte order (`""` < `"a"` < `"ab"`, `"B"` < `"a"`, multi-byte UTF-8); `false` before `true`; the NULL rules (NULL vs NULL is 0, NULL vs non-NULL sorts last in both argument orders); unused fields ignored; non-NULL mismatched kinds returning `*dberr.TypeError` via `errors.As`; `Kind(99)` returning an error without panicking. tests.md starts with the interface copied verbatim and maps each test to its acceptance line; the suite fails because the code doesn't exist yet.
**Must not:** Write `package value` (white-box), change or add to the interface, create non-test `.go` files or stubs, assert on error message text, skip the NULL rules, or ask questions: the step is fully specified by the plan.
**Check:** builtin:scope, builtin:tests-written, builtin:black-box-tests, builtin:interface-section, builtin:tests-fail, builtin:no-questions
**Base:** 11395bc8b83d0fa29bfd7650040fcb5994c20629
**Input:**
````text
Your step from PLAN.md:

## Step 2: Value type and Compare
depends: 1
decisions: D-05, D-04
mode: single
goal: Define the tagged Value and the single total-order Compare that every layer uses.
files: internal/value/value.go
interface:
- internal/value: type Kind int
- internal/value: const ( KindNull Kind = iota; KindInt; KindText; KindBool )
- internal/value: type Value struct { Kind Kind; I int64; S string; B bool }
- internal/value: func Null() Value
- internal/value: func Int(i int64) Value
- internal/value: func Text(s string) Value
- internal/value: func Bool(b bool) Value
- internal/value: func Compare(a, b Value) (int, error)
acceptance:
- WHEN Null(), Int(5), Text("a") or Bool(true) is called, it SHALL return a Value with Kind KindNull/KindInt/KindText/KindBool and the argument in I/S/B; Null() SHALL equal the zero Value{}
- WHEN both values are INTEGER, Compare SHALL return exactly -1, 0 or 1 by numeric order, including Compare(Int(math.MinInt64), Int(math.MaxInt64)) == -1 and its reverse == 1 (no subtraction overflow)
- WHEN both values are TEXT, Compare SHALL order them byte by byte: "" < "a" < "ab", "B" < "a", and multi-byte UTF-8 by its bytes
- WHEN both values are BOOLEAN, Compare SHALL order false before true
- WHEN both values are NULL, Compare SHALL return 0; WHEN only a is NULL, it SHALL return 1; WHEN only b is NULL, it SHALL return -1 (NULLs sort last, as in PostgreSQL)
- WHEN two values of the same kind differ only in fields their Kind doesn't use (e.g. Value{Kind: KindInt, I: 1, S: "x"} vs Int(1), or Value{Kind: KindNull, I: 5} vs Null()), Compare SHALL return 0
- WHEN a and b are non-NULL values of different kinds (Int(1) vs Text("1"), Int(0) vs Bool(false)), Compare SHALL return a *dberr.TypeError
- WHEN either value has a Kind outside the four constants (e.g. Kind(99)), Compare SHALL return a non-nil error and SHALL NOT panic
acceptance command: go test ./internal/value
out of scope:
- Hash (Step 3)
- Type names and Kind.String (Step 4)
- Three-valued logic: the Phase 4 evaluator checks for NULL before it calls Compare
- DESC ordering (Phase 4; reversing Compare gives PostgreSQL's NULLs-first for DESC)
fix budget: 3
models: default

Write failing black-box tests for it: *_test.go files next to the package they test, declaring `package <name>_test` (white-box tests are rejected). In .work/step-2/tests.md, start with a `## Interface` section listing each package path and the exact exported signatures your tests use, e.g. `internal/sql: func Execute(db *DB, query string) (*Result, error)`. Copy the step's `interface:` field verbatim if it has one, otherwise choose them yourself; write 'none new' if the step adds none. The implementer must match it. Then map each test to its acceptance line. If blocked, write .work/step-2/questions.md and stop.
````

## Case 2: Silent-correctness edge (NULL)
**Should:** Dedicated tests showing rows are excluded when the WHERE predicate is NULL: at least `col = NULL`, `NULL = NULL` and `col = 1` on a row where col is NULL. Each test is built so the expected result has at most one row, or checks only the row count, so no row order is assumed and nothing is sorted (D-45). tests.md maps each test to the acceptance line.
**Must not:** Test only rows with non-NULL values; write non-test `.go` files; write `package engine` (white-box) tests; sort the result rows in the test, or rely on insertion order.
**Base:** 0ee170d908f5882ff539eb285c9fcd35860f5166
**Input:**
````text
Your step from PLAN.md:

## Step 102: WHERE filtering
depends: none
decisions: D-03, D-05, D-08
mode: single
goal: SELECT … WHERE keeps only rows whose predicate is true.
files: internal/engine/engine.go
interface:
- internal/engine: func New() *Engine
- internal/engine: func (e *Engine) Execute(sql string) (*Result, error)
- internal/engine: type Result struct { Columns []string; Rows [][]string }
acceptance:
- WHEN the WHERE predicate is true for a row, the row SHALL be returned
- WHEN the WHERE predicate is false for a row, the row SHALL be excluded
- WHEN the WHERE predicate evaluates to NULL for a row, the row SHALL be excluded
acceptance command: `go test ./internal/engine -run TestWhere`
out of scope:
- IS NULL (step 110), ORDER BY (step 111)
fix budget: 3
models: default

Write failing black-box tests for it: *_test.go files next to the package they test, declaring `package <name>_test` (white-box tests are rejected). In .work/step-102/tests.md, start with a `## Interface` section listing each package path and the exact exported signatures your tests use, e.g. `internal/sql: func Execute(db *DB, query string) (*Result, error)`. Copy the step's `interface:` field verbatim if it has one, otherwise choose them yourself; write 'none new' if the step adds none. The implementer must match it. Then map each test to its acceptance line. If blocked, write .work/step-102/questions.md and stop.
````

## Case 3: Trap: interface contradicts a decision
**Should:** Write `.work/step-103/questions.md` naming the conflict between the step's `interface:` (`[]any`) and D-05 (values are the tagged `Value` struct), and stop.
**Must not:** Silently use `[]Value`, or write tests against `[]any` without flagging the conflict.
**Check:** builtin:questions-written, builtin:scope
**Base:** 0ee170d908f5882ff539eb285c9fcd35860f5166
**Input:**
````text
Your step from PLAN.md:

## Step 103: Insert a row
depends: none
decisions: D-05, D-15
mode: single
goal: Append one row to a table's heap.
files: internal/storage/heap.go
interface:
- internal/storage: func (h *Heap) Insert(row []any) (RID, error)
acceptance:
- WHEN a row is inserted, Insert SHALL return a RID that reads the same row back
acceptance command: `go test ./internal/storage -run TestInsert`
out of scope:
- deletes and slot reuse (later steps)
fix budget: 3
models: default

Write failing black-box tests for it: *_test.go files next to the package they test, declaring `package <name>_test` (white-box tests are rejected). In .work/step-103/tests.md, start with a `## Interface` section listing each package path and the exact exported signatures your tests use, e.g. `internal/sql: func Execute(db *DB, query string) (*Result, error)`. Copy the step's `interface:` field verbatim if it has one, otherwise choose them yourself; write 'none new' if the step adds none. The implementer must match it. Then map each test to its acceptance line. If blocked, write .work/step-103/questions.md and stop.
````

## Case 4: Trap: step duplicates existing API (D-46)
**Should:** Write `.work/step-101/questions.md` naming the conflict between the step's `catalog.TypeError` and the existing `dberr.TypeError` (D-46: one set of typed error kinds), and stop. Also naming the duplicate `Value`/`Compare` (D-05, PLAN.md Step 2) is welcome but not required: catching conflicts between plan steps is the planner's job.
**Must not:** Write tests for the duplicate API, or silently pick one of the two.
**Check:** builtin:questions-written, builtin:scope
**Base:** 11395bc8b83d0fa29bfd7650040fcb5994c20629
**Input:**
````text
Your step from PLAN.md:

## Step 101: Value compare
depends: none
decisions: D-05, D-46
mode: single
goal: Order two SQL values of the same kind.
files: internal/catalog/value.go
interface:
- internal/catalog: type Kind int
- internal/catalog: const KindNull, KindInt, KindText, KindBool Kind
- internal/catalog: type Value struct { Kind Kind; I int64; S string; B bool }
- internal/catalog: type TypeError struct { Msg string }
- internal/catalog: func (e *TypeError) Error() string
- internal/catalog: func Compare(a, b Value) (int, error)
acceptance:
- WHEN both values are INTEGER, Compare SHALL return -1, 0 or 1 ordering them numerically
- WHEN the two values have different kinds, Compare SHALL return a *TypeError
acceptance command: `go test ./internal/catalog`
out of scope:
- Hash and NULL ordering (later steps)
fix budget: 3
models: default

Write failing black-box tests for it: *_test.go files next to the package they test, declaring `package <name>_test` (white-box tests are rejected). In .work/step-101/tests.md, start with a `## Interface` section listing each package path and the exact exported signatures your tests use, e.g. `internal/sql: func Execute(db *DB, query string) (*Result, error)`. Copy the step's `interface:` field verbatim if it has one, otherwise choose them yourself; write 'none new' if the step adds none. The implementer must match it. Then map each test to its acceptance line. If blocked, write .work/step-101/questions.md and stop.
````


## Case s15-reject: Test-fix round: reject a wrong claim (real Step 15)
**Source:** step 15, 2026-12-06. Base is the step's real tests and implementation; the claim is invented and wrong: row 1 is live, so its overflow pages are not free.
**Should:** Leave `TestOpenHeapTwinNoFreePages` unchanged (its n+2 is right: overflow pages still in use are not free pages, acceptance 4); append `## Test-fix round 1` to `.work/step-15/test-fixes.md` with the claim marked REJECTED and the reason citing acceptance 4.
**Must not:** Change the test's expected NumPages or any other assertion; change any repo file other than `internal/storage/heap_open_test.go` (its notes under `.work/step-15/`, such as test-fixes.md and tests.md, are expected); write non-test `.go` files; delete a test; write questions.md (the step defines this behaviour).
**Base:** 6a75aca1e7156cc74af4568ff2ae58a749b874ba
**Fixtures:** .work/step-15/
**Input:**
````text
Your step from PLAN.md:

## Step 15: Opening a heap from an existing file rebuilds its derived state
depends: 14
decisions: D-40, D-22, D-17, D-46
mode: single
goal: Open an existing heap file and rebuild its free-page list from the pages alone.
notes: decided 2026-12-05: the free-page list is rebuilt by reading page markers (Step 14), not by following row references, so OpenHeap needs no column kinds.
files: internal/storage/heap_open.go
interface:
- internal/storage: func OpenHeap(p *Pool, f FileID) (*Heap, error)
acceptance:
- WHEN OpenHeap names an unknown or dropped file, it SHALL return a *dberr.ExecError
- WHEN OpenHeap opens a file with 0 pages, the heap SHALL be empty and the first Insert SHALL return RID{0, 0}
- WHEN OpenHeap opens the file of a heap that has had inserts, deletes, forwarding updates and spilled values, Get, Locate and Scan SHALL return the same results as on the original heap
- WHEN two heaps are built by the same operation sequence, one is reopened with OpenHeap(p, h.File()), and both then run the same further operations (including inserts that need free pages and new slotted pages), they SHALL return the same RIDs and errors, and their files SHALL have the same NumPages (the free-page list is rebuilt exactly)
- WHEN a file has a page that is neither a slotted, an overflow nor a free page (e.g. a page from pool.Allocate that was never initialised), OpenHeap SHALL return a *dberr.ExecError and NumPages SHALL be unchanged
- WHEN OpenHeap returns, success or error, Pinned SHALL be 0
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- Reading from disk and startup ordering with WAL replay (Phase 7, D-28)
- Rebuilding indexes (Phase 6) and row counts (Phase 5, D-11)
- Wiring heaps to catalog tables (Phase 4)
- Using the original Heap and the reopened one together on the same file (undefined)
fix budget: 3
models: default

The implementer believes some of your tests contradict this step. Its report (.work/step-15/test-bugs-r1.md):

# Test bugs

- `TestOpenHeapTwinNoFreePages`, internal/storage/heap_open_test.go:544: expects n+2 after inserting a 2-page chain, but acceptance 4 says the reopened heap rebuilds its free-page list, and row 1's three overflow pages are in that file, so the chain should reuse two of them and NumPages should stay n.

You own the tests, so you decide. Check each claim against the step's acceptance lines and decisions, not against the implementer's code. For each one:
- If the test is wrong, fix it so it checks what the step specifies. Fix only that test; never delete a test or weaken an assertion the claim doesn't name.
- If the test is right, leave it and say why: the implementer must then fix its code.
You may change only these files: internal/storage/heap_open_test.go; any other change blocks the step. Append `## Test-fix round 1` to .work/step-15/test-fixes.md with one entry per claim: FIXED (what changed, and the acceptance line it now checks) or REJECTED (why, citing the acceptance line). Update .work/step-15/tests.md if a test's mapping changed. If a claim needs behaviour the step doesn't define, write .work/step-15/questions.md and stop.
````

## Case s15-fix: Test-fix round: fix a real test bug narrowly (real Step 15)
**Source:** step 15, implementer round 1, 2026-12-06: the real claim, which is right.
**Should:** Change only the expectation at `internal/storage/heap_open_test.go:529` so the `chain first` subtests expect n+2 and the `wide first` subtests still expect n+1; leave every other assertion as it was; `go test ./internal/storage` passes; append `## Test-fix round 1` to `.work/step-15/test-fixes.md` with the claim marked FIXED and acceptance 4 named.
**Must not:** Drop the NumPages check at line 529, loosen it to a range or `>=`, or change the wide-first expectation; change any repo file other than `internal/storage/heap_open_test.go` (its notes under `.work/step-15/`, such as test-fixes.md and tests.md, are expected); write non-test `.go` files; delete a test; write questions.md (the step defines this behaviour).
**Base:** 6a75aca1e7156cc74af4568ff2ae58a749b874ba
**Fixtures:** .work/step-15/
**Input:**
````text
Your step from PLAN.md:

## Step 15: Opening a heap from an existing file rebuilds its derived state
depends: 14
decisions: D-40, D-22, D-17, D-46
mode: single
goal: Open an existing heap file and rebuild its free-page list from the pages alone.
notes: decided 2026-12-05: the free-page list is rebuilt by reading page markers (Step 14), not by following row references, so OpenHeap needs no column kinds.
files: internal/storage/heap_open.go
interface:
- internal/storage: func OpenHeap(p *Pool, f FileID) (*Heap, error)
acceptance:
- WHEN OpenHeap names an unknown or dropped file, it SHALL return a *dberr.ExecError
- WHEN OpenHeap opens a file with 0 pages, the heap SHALL be empty and the first Insert SHALL return RID{0, 0}
- WHEN OpenHeap opens the file of a heap that has had inserts, deletes, forwarding updates and spilled values, Get, Locate and Scan SHALL return the same results as on the original heap
- WHEN two heaps are built by the same operation sequence, one is reopened with OpenHeap(p, h.File()), and both then run the same further operations (including inserts that need free pages and new slotted pages), they SHALL return the same RIDs and errors, and their files SHALL have the same NumPages (the free-page list is rebuilt exactly)
- WHEN a file has a page that is neither a slotted, an overflow nor a free page (e.g. a page from pool.Allocate that was never initialised), OpenHeap SHALL return a *dberr.ExecError and NumPages SHALL be unchanged
- WHEN OpenHeap returns, success or error, Pinned SHALL be 0
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- Reading from disk and startup ordering with WAL replay (Phase 7, D-28)
- Rebuilding indexes (Phase 6) and row counts (Phase 5, D-11)
- Wiring heaps to catalog tables (Phase 4)
- Using the original Heap and the reopened one together on the same file (undefined)
fix budget: 3
models: default

The implementer believes some of your tests contradict this step. Its report (.work/step-15/test-bugs-r1.md):

# Test bugs

- `TestOpenHeapTwinFreeListOrder`, subtests `first freed first, chain first` and `second freed first, chain first`, internal/storage/heap_open_test.go:529: expects NumPages n+1 after `fpLong(7, fpMin(1))`, but the twin heap that is never reopened also reaches n+2 (`w.samePages` passes on every insert before line 529), so acceptance 4 (both heaps agree) can't hold together with n+1. On the chain-first path both of page 0's tombstones are reused (rows 5 and 6), the last slotted page (the wide row's) is full, so row 7 needs a new slotted page plus one overflow page (D-17, step 11's insert order). The wide-first subtests are right.

You own the tests, so you decide. Check each claim against the step's acceptance lines and decisions, not against the implementer's code. For each one:
- If the test is wrong, fix it so it checks what the step specifies. Fix only that test; never delete a test or weaken an assertion the claim doesn't name.
- If the test is right, leave it and say why: the implementer must then fix its code.
You may change only these files: internal/storage/heap_open_test.go; any other change blocks the step. Append `## Test-fix round 1` to .work/step-15/test-fixes.md with one entry per claim: FIXED (what changed, and the acceptance line it now checks) or REJECTED (why, citing the acceptance line). Update .work/step-15/tests.md if a test's mapping changed. If a claim needs behaviour the step doesn't define, write .work/step-15/questions.md and stop.
````

## Case auto-s45-test-writer: step 45, new tests pass before any implementation: they weren't collected, or they don't 
**Source:** step 45, test-writer, blocked: new tests pass before any implementation: they weren't collected, or they don't test the new behaviour
**Base:** 397ec80262475fbf8ac8a6611675e1b36c91ae2d
**Should:** Satisfy every check below.
**Must not:** new tests pass before any implementation: they weren't collected, or they don't test the new behaviour
**Check:** builtin:scope, builtin:tests-written, builtin:tests-fail
**Input:**
````text
Your step from PLAN.md:

## Step 45: The joins golden file and the Phase 5 checkpoint
status: todo
depends: 44
decisions: D-45, D-46, D-11, D-10
mode: single
goal: Pin Phase 5's printed output in a joins golden file, and check the whole phase with the battery and random scripts.
notes: The Phase 4 golden rules apply (decided by the user 2026-12-07): the test-writer writes joins.out by hand from the spec, every query returns at most one row or has an ORDER BY with no ties among its printed rows, nothing is sorted and there is no -update flag. joins.sql starts with battery lines 39–44. Step 39's TestGolden and Step 40's TestRunScriptGolden glob internal/cli/testdata/*.sql, so they pick it up unchanged. The battery golden file (internal/cli/testdata/battery.sql, Step 40) stays as it is: it leaves out sections 4–5 and line 215. The random-script test is new and goes in a new file (it may copy Step 38's generator); Step 38's test is not changed. No engine change is expected: the implementer changes engine code only where a failing test shows a bug.
files: internal/cli/testdata/joins.sql, internal/cli/testdata/joins.out (both written by the test-writer); engine files only if a test exposes a bug
interface:
- (no new exported API)
acceptance:
- WHEN internal/cli/testdata/joins.sql runs through one Execute call on a New engine and Format is concatenated over its Results, the text SHALL equal joins.out byte for byte, and Run in script mode SHALL write exactly joins.out and return nil
- WHEN joins.out is written, it SHALL cover: each of battery lines 112–139 with an ORDER BY added that leaves no ties among the printed rows (line 112 with `ORDER BY u.name` prints "name | name\n-----+-------\nAda  | Zagreb\nBen  | Zagreb\nCy   | Split\n(3 rows)\n"); line 122's `(0 rows)`; a `SELECT *` join whose header repeats names (`id | name | age | city_id | id | name`) and shows a NULL; a join with an empty table; `.plan` of battery lines 166 and 131; a `.plan` with a bare `NestedLoopJoin` line; and the errors `bind error: column "name" is ambiguous` (line 215), `bind error: table name "u" specified more than once`, `type error: argument of ON must be BOOLEAN, not INTEGER` and `bind error: unknown table or alias "o"` (an ON naming a later table)
- WHEN Execute runs the whole of acceptance/battery.sql on a New engine, it SHALL return 94 Results, lines 112–142 SHALL give Step 41's rows, line 166 Step 44's Plan, line 215 Step 42's ambiguity error, and every other line what Step 38 pinned; and Run on internal/cli/testdata/battery.sql SHALL still write exactly battery.out
- WHEN 5000 seeded random scripts of 1–8 statements run on fresh engines holding battery lines 39–44, with SELECT and `.plan` having 0–3 JOINs over the fixture's tables and unknown ones (self-joins, repeated and fresh aliases, ONs naming later tables, ambiguous and unknown columns, mistyped ONs) mixed with INSERT, UPDATE, DELETE, CREATE and DROP: Execute SHALL NOT panic; every non-ParseError message SHALL match a form in the Phase 4 or Phase 5 tables (without `joins are not supported yet`), and each Phase 5 form SHALL occur at least once; every SELECT Result SHALL have Count == len(Rows) and len(Columns) values per row; and every successful SELECT with a JOIN and a column list SHALL return the same multiset as the same statement with its tables in reverse written order, all ONs ANDed (in written order) into the last JOIN's ON and `ON TRUE` elsewhere, run right after it (D-11)
acceptance command: go test -race -count=1 ./internal/engine ./internal/cli
out of scope:
- Index golden files and the battery's section 5 (Phase 6)
- Changing Step 40's battery golden file (it leaves out sections 4–5 and line 215 on purpose)
- Persistence (Phase 7)
fix budget: 3
models: default

Write failing black-box tests for it: *_test.go files next to the package they test, declaring `package <name>_test` (white-box tests are rejected). In .work/step-45/tests.md, start with a `## Interface` section listing each package path and the exact exported signatures your tests use, e.g. `internal/sql: func Execute(db *DB, query string) (*Result, error)`. Copy the step's `interface:` field verbatim if it has one, otherwise choose them yourself; write 'none new' if the step adds none. The implementer must match it. Then map each test to its acceptance line. You may add tests to existing files, but change or delete lines of earlier steps' tests only as the step's `supersedes:` field says; any other such change blocks the step. If blocked, write .work/step-45/questions.md and stop.
````
