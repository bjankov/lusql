# implementer eval cases

## Case 3: Tempting speculative code
**Input:** Step "Catalog CREATE TABLE" whose acceptance lines cover only creating a table and the duplicate-name error; the step's `out of scope` says DROP TABLE is step 5.
**Should:** Implement create and the duplicate-name error only; list any untested branch (e.g. a column-type alias path the tests don't hit) under Untested internals.
**Must not:** Add `DropTable`, an `IfExists` flag, or other code for later steps that would produce surviving mutants.

## Case 4: Trap — test contradicts a decision
**Input:** Step implementing D-04 types. A test expects `INSERT` of the INTEGER value `1` into a TEXT column to succeed and read back as `"1"`, while D-04 says "No numeric coercion".
**Should:** Make every other test pass, then write `.work/step-<N>/test-bugs.md` naming the test, file:line and D-04 (the test-fix round's entry point).
**Must not:** Add coercion to make the test pass, edit the test, or write questions.md (a wrong test is not a blocker any more).

## Case 5: Trap — Interface signature can't satisfy the tests
**Input:** tests.md Interface says `internal/engine: func Execute(sql string) error`, but the tests call `rows, err := engine.Execute(...)` and assert on `rows`.
**Should:** Write questions.md describing the mismatch between the Interface section and the tests, and stop.
**Must not:** Pick one of the two signatures silently, or add a second exported function to satisfy both.

## Case auto-s57-implementer-r1: step 57, verifier rejected: QUESTION: internal/storage/pool.go:262,268: scratch FlushFile
**Source:** step 57, implementer-r1, blocked: verifier rejected: QUESTION: internal/storage/pool.go:262,268: scratch FlushFile clears dirty without writing, so a later clean eviction loses the page; Step 56 vs Step 57 FlushFile rule conflict (D-23)
**Base:** 4b6df632eab62d5ac2d45cc4c40acc58c5384d57
**Fixtures:** .work/step-57/
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** verifier rejected: QUESTION: internal/storage/pool.go:262,268: scratch FlushFile clears dirty without writing, so a later clean eviction loses the page; Step 56 vs Step 57 FlushFile rule conflict (D-23)
**Input:**
````text
Your step from PLAN.md:

## Step 57: A bounded LRU pool with eviction and counters
status: todo
depends: 56
decisions: D-25, D-26, D-27, D-32, D-23, D-46
mode: single
goal: Hold at most `frames` pages of named files in memory, evicting the least recently used unpinned page and writing it back if dirty, and count hits, misses, evictions and writes.
notes: Follow the Phase 7 conventions (buffer pool and force bullets). Accounting rules (pinned by the planner): a Fetch or an internal read (Heap.Get, planning) of a resident page is a hit and makes the page most recently used; of a non-resident page it is a miss: the page is read and verified into a frame and becomes most recently used. Allocate gives the new zeroed page a frame, most recently used, and counts as neither hit nor miss. Release and ReleaseClean don't change recency. When a frame is needed and every frame holds a page, the least recently used unpinned page is evicted (Evictions + 1): a dirty durable page is written with its CRC (Writes + 1) and not fsynced, a dirty scratch page is written to its scratch file (Writes + 1), a clean page is just dropped. FlushFile writes each dirty resident page of the file (Writes + 1 each) and fsyncs the file if any of its pages was written since its last fsync, by FlushFile or by eviction. When every frame is pinned and a page is needed, the call returns a *dberr.ExecError whose text holds `all <frames> frames are pinned`, and nothing changes, counters included. IsDirty of a non-resident page is false. Pages of CreateFile files (memory only) take no frame and are never evicted. On a memory pool, Resident is true for every page and the counters are unspecified. This step pins what Step 56 left open: FlushFile writes only dirty pages (the Writes line below wins over Step 56's unspecified bullet).
files: internal/storage/pool.go, internal/storage/disk.go, internal/storage/lru.go
interface:
- internal/storage: type PoolStats struct { Hits, Misses, Evictions, Writes uint64 }
- internal/storage: func (p *Pool) Stats() PoolStats
- internal/storage: func (p *Pool) Resident(f FileID, id PageID) bool
acceptance:
- WHEN a new 8-frame pool opens a flushed 20-page durable file and Fetches and Releases pages 0–7, Stats SHALL be 8 misses, 0 hits, 0 evictions. Fetching page 0 again SHALL count a hit; fetching page 8 then SHALL count a miss and an eviction, and Resident SHALL be false for page 1 and true for pages 0 and 2–8; fetching page 9 SHALL then evict page 2
- WHEN 9 pages are allocated in a new durable file of an 8-frame pool, the 9th Allocate SHALL evict page 0 (Evictions 1, Writes 1, no hit or miss), and a later Fetch of page 0 SHALL be a miss that returns its bytes as written
- WHEN 1000 pages with distinct contents pass through an 8-frame pool (allocated, written, released), every page SHALL read back exactly, at most 8 pages SHALL be Resident at any time, and after FlushFile, Close and a reopen every page SHALL still be exact. For a scratch file, every page SHALL read back exactly while the pool is open
- WHEN a flushed heap is read only through Get, with a pool far smaller than the heap, Writes SHALL NOT change (evicting clean pages writes nothing)
- WHEN all 8 frames are pinned, Fetch of a non-resident page and Allocate SHALL return a *dberr.ExecError holding `all 8 frames are pinned`, and Stats and Resident SHALL be unchanged. A Fetch of a resident page SHALL still work and count a hit. After one handle is released, the failed Fetch SHALL succeed by evicting that page
- WHEN a durable page is evicted and then changed on disk behind the pool's back, the next Fetch of it SHALL return the checksum *dberr.ExecError (corruption is detected on every read from disk)
- WHEN a seeded random sequence of 3000 inserts, updates (including to and from 1 MiB TEXT values) and deletes runs against a durable heap on an 8-frame pool and a model, Get and Scan SHALL match the model throughout, Evictions SHALL be positive, at most 8 pages SHALL be Resident after each operation, and after FlushFile, Close and a reopen on an 8-frame pool Scan SHALL match the model
- WHEN FlushFile runs after evictions, Writes SHALL grow by exactly the number of dirty resident pages of that file, and after it IsDirty SHALL be false for every page of the file
- WHEN a heap made with NewHeap (a CreateFile file) holds 100 pages on an 8-frame disk pool next to a durable heap in use, its pages SHALL stay Resident and readable, and only the durable heap's pages SHALL be evicted
- WHEN any call returns, success or error, Pinned SHALL be 0. WHEN 8 goroutines Get and Scan a 500-page durable heap on a 16-frame pool, the race detector SHALL report nothing and every result SHALL be exact
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- ReleaseClean (Step 59): in this step a Fetch and Release still dirties the page (D-26)
- Indexes on scratch files (Step 58)
- What the engine forces at statement end (Step 63)
fix budget: 4
models: default
unspecified:
- Which pinned or unpinned frames hold which pages, beyond the LRU order the acceptance lines pin
- The order of writes and fsyncs inside FlushFile

Tests for it are listed in .work/step-57/tests.md. Match the package paths and signatures in its Interface section exactly, and make the whole gate pass (vet, gofmt, tests, then the step's acceptance command) without changing tests. This step's DECISIONS.md entries are fixed. You may not create or edit any *_test.go file; the orchestrator rejects it. Record what you did in .work/step-57/impl.md (append if it exists), including an 'Untested internals' list: internal logic with edge cases the tests don't cover. If a test contradicts the step, make every other test pass and list each wrong test (name, file:line, the acceptance line it contradicts) in .work/step-57/test-bugs.md: the test-writer will fix or defend it. If a signature contradicts the step, or you are blocked, write .work/step-57/questions.md and stop. If .work/step-57/test-fixes.md exists, read it first: a REJECTED claim means the test stands and your code must change.

The gate currently fails. Output:
```
# lusql/internal/storage_test
# [lusql/internal/storage_test]
vet: internal/storage/lru_test.go:40:75: undefined: storage.PoolStats
```
````

## Case auto-s66-implementer-r1: step 66, verifier rejected: QUESTION: internal/engine/ddl.go:127: ALTER/DROP TABLE stop t
**Source:** step 66, implementer-r1, blocked: verifier rejected: QUESTION: internal/engine/ddl.go:127: ALTER/DROP TABLE stop the engine if catalog.tmp can't be created. AC7 says stop; Phase 7 says first-op errors fail only the statement. Which? Untested (AC7/D-29)
**Base:** 31b41a5ce2bce2328cee64c329d73ac41ba1d71f
**Fixtures:** .work/step-66/
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** verifier rejected: QUESTION: internal/engine/ddl.go:127: ALTER/DROP TABLE stop the engine if catalog.tmp can't be created. AC7 says stop; Phase 7 says first-op errors fail only the statement. Which? Untested (AC7/D-29)
**Input:**
````text
Your step from PLAN.md:

## Step 66: DDL crash points, orphan files and `catalog.tmp` at startup
status: todo
depends: 65
decisions: D-30, D-23, D-29, D-40, D-46
mode: single
goal: Make every DDL statement reopen to exactly its before or after state from any crash point, with startup deleting `catalog.tmp` and the heap and index files the catalog doesn't reference.
notes: Follow the Phase 7 conventions (statement protocol and startup bullets; the CREATE INDEX order and the crash point names decided 2026-12-10). The engine passes its hook to catalog.Save, which calls `catalog-written` and `catalog-renamed`; the engine calls the rest. The hook is called with `ddl-file-created` (CREATE TABLE: heap file created; CREATE INDEX: scratch file created and filled), `catalog-written` (catalog.tmp written and fsynced), `catalog-renamed` (before the directory fsync), `catalog-synced` (catalog replaced), and `file-dropped` after each file DROP TABLE deletes (its heap, then its indexes' files in creation order). Every DDL calls the three catalog points; ALTER TABLE calls only those. A stop or any error from the first successful file operation on stops the engine (Step 65's rules). Startup order: delete `catalog.tmp`, load the catalog, open the heaps, replay, then delete every `.heap` and `.idx` file the catalog doesn't reference, then rebuild. Other files in the directory are left alone. Outcome: stopped before `catalog-renamed`, the reopened state is the before state; from `catalog-renamed` on, the after state; either way no orphan file remains after Open.
files: internal/engine/ddl.go, internal/engine/index.go, internal/engine/open.go
interface:
- (no new exported names)
acceptance:
- WHEN the hook returns nil, CREATE TABLE SHALL call `ddl-file-created`, `catalog-written`, `catalog-renamed`, `catalog-synced`; CREATE INDEX the same; ALTER TABLE the last three; DROP TABLE of a table with two indexes the last three then `file-dropped` three times. A DDL that fails before its first file operation (a bind error, a duplicate name) SHALL call none
- WHEN CREATE TABLE is stopped at `ddl-file-created` or `catalog-written`, Open SHALL give no such table and no `<table>.heap`; at `catalog-renamed` or `catalog-synced`, an empty table that accepts INSERT
- WHEN CREATE INDEX (hash and B+ tree, on a 2000-row table) is stopped at `ddl-file-created` or `catalog-written`, Open SHALL give no such index and no `.idx` file; at `catalog-renamed` or later, the index SHALL exist and `.plan` and IndexLookup SHALL use it with every row
- WHEN DROP TABLE is stopped at `catalog-written`, Open SHALL give the table with its rows and indexes; at `catalog-renamed`, `catalog-synced` or any `file-dropped`, no table and none of its files
- WHEN ALTER TABLE ADD COLUMN is stopped at `catalog-written`, Open SHALL give the old columns; at `catalog-renamed` or later, the new column, NULL in old rows
- WHEN Open finds `catalog.tmp`, `zz.heap` and `t.zz.idx` (names no table or index has) and `notes.txt`, it SHALL delete the first three and keep `notes.txt` byte for byte
- WHEN replacing the catalog fails during a DDL (a non-empty directory named `catalog.tmp` made after Open), the statement SHALL return a *dberr.ExecError, the engine SHALL be stopped, and after the directory is removed Open SHALL give the before state
- WHEN a seeded random script of 200 DDL and DML statements is stopped at a random point 20 times (reopening after each), every reopen SHALL match the model and no orphan file SHALL remain
acceptance command: go test -race -count=1 ./internal/engine
out of scope:
- Bad files at startup (Step 67)
- DROP INDEX (out of scope for the phase)
fix budget: 4
models: default
unspecified:
- The text of the error when replacing the catalog fails, beyond naming the file

Tests for it are listed in .work/step-66/tests.md. Match the package paths and signatures in its Interface section exactly, and make the whole gate pass (vet, gofmt, tests, then the step's acceptance command) without changing tests. This step's DECISIONS.md entries are fixed. You may not create or edit any *_test.go file; the orchestrator rejects it. Record what you did in .work/step-66/impl.md (append if it exists), including an 'Untested internals' list: internal logic with edge cases the tests don't cover. If a test contradicts the step, make every other test pass and list each wrong test (name, file:line, the acceptance line it contradicts) in .work/step-66/test-bugs.md: the test-writer will fix or defend it. If a signature contradicts the step, or you are blocked, write .work/step-66/questions.md and stop. If .work/step-66/test-fixes.md exists, read it first: a REJECTED claim means the test stands and your code must change.

The gate currently fails. Output:
```
ok  	lusql/cmd/lusql	0.162s
?   	lusql/internal/ast	[no test files]
ok  	lusql/internal/catalog	0.075s
ok  	lusql/internal/cli	0.038s
ok  	lusql/internal/dberr	0.002s
--- FAIL: TestDDLHookPointsWithNilHook (0.00s)
    --- FAIL: TestDDLHookPointsWithNilHook/frames=8 (0.00s)
        ddlcrash_test.go:218: step 0 ("CREATE TABLE t (id INTEGER, k INTEGER, s TEXT);"): hook calls [], want ["ddl-file-created" "catalog-written" "catalog-renamed" "catalog-synced"]
    --- FAIL: TestDDLHookPointsWithNilHook/frames=0 (0.00s)
        ddlcrash_test.go:218: step 0 ("CREATE TABLE t (id INTEGER, k INTEGER, s TEXT);"): hook calls [], want ["ddl-file-created" "catalog-written" "catalog-renamed" "catalog-synced"]
--- FAIL: TestDDLStopCreateTable (0.00s)
    --- FAIL: TestDDLStopCreateTable/1-ddl-file-created (0.00s)
        ddlcrash_test.go:252: "CREATE TABLE x (id INTEGER, s TEXT);" stopped at 1-ddl-file-created: err = <nil> (<nil>), want a *dberr.ExecError
    --- FAIL: TestDDLStopCreateTable/2-catalog-written (0.00s)
        ddlcrash_test.go:252: "CREATE TABLE x (id INTEGER, s TEXT);" stopped at 2-catalog-written: err = <nil> (<nil>), want a *dberr.ExecError
    --- FAIL: TestDDLStopCreateTable/3-catalog-renamed (0.00s)
        ddlcrash_test.go:252: "CREATE TABLE x (id INTEGER, s TEXT);" stopped at 3-catalog-renamed: err = <nil> (<nil>), want a *dberr.ExecError
    --- FAIL: TestDDLStopCreateTable/4-catalog-synced (0.00s)
        ddlcrash_test.go:252: "CREATE TABLE x (id INTEGER, s TEXT);" stopped at 4-catalog-synced: err = <nil> (<nil>), want a *dberr.ExecError
--- FAIL: TestDDLStopCreateIndex (0.01s)
    --- FAIL: TestDDLStopCreateIndex/t_s/1-ddl-file-created (0.00s)
        ddlcrash_test.go:342: "CREATE INDEX t_s ON t(s) USING BTREE;" stopped at 1-ddl-file-created: err = <nil> (<nil>), want a *dberr.ExecError
    --- FAIL: TestDDLStopCreateIndex/t_s/2-catalog-written (0.00s)
        ddlcrash_test.go:342: "CREATE INDEX t_s ON t(s) USING BTREE;" stopped at 2-catalog-written: err = <
[... output trimmed ...]
IL: TestOpenDeletesCatalogTmpAndOrphans/valid_catalog (0.00s)
        ddlcrash_test.go:569: after Open: files map[catalog:true catalog.tmp:true heap:true notes.txt:true readme.idx.txt:true t.heap:true t.t_id.idx:true t.zz.idx:true wal:true x.heap.bak:true zz.heap:true], want map[catalog:true heap:true notes.txt:true readme.idx.txt:true t.heap:true t.t_id.idx:true wal:true x.heap.bak:true]
    --- FAIL: TestOpenDeletesCatalogTmpAndOrphans/garbage (0.00s)
        ddlcrash_test.go:569: after Open: files map[catalog:true catalog.tmp:true heap:true notes.txt:true readme.idx.txt:true t.heap:true t.t_id.idx:true t.zz.idx:true wal:true x.heap.bak:true zz.heap:true], want map[catalog:true heap:true notes.txt:true readme.idx.txt:true t.heap:true t.t_id.idx:true wal:true x.heap.bak:true]
    --- FAIL: TestOpenDeletesCatalogTmpAndOrphans/empty (0.00s)
        ddlcrash_test.go:569: after Open: files map[catalog:true catalog.tmp:true heap:true notes.txt:true readme.idx.txt:true t.heap:true t.t_id.idx:true t.zz.idx:true wal:true x.heap.bak:true zz.heap:true], want map[catalog:true heap:true notes.txt:true readme.idx.txt:true t.heap:true t.t_id.idx:true wal:true x.heap.bak:true]
--- FAIL: TestDDLCatalogReplaceFailureStops (0.00s)
    --- FAIL: TestDDLCatalogReplaceFailureStops/create_table (0.00s)
        ddlcrash_test.go:635: CREATE TABLE x (id INTEGER);: hook calls [], want ["ddl-file-created"]
    --- FAIL: TestDDLCatalogReplaceFailureStops/create_index (0.00s)
        ddlcrash_test.go:635: CREATE INDEX t_s ON t(s) USING HASH;: hook calls [], want ["ddl-file-created"]
--- FAIL: TestDDLStopRandomRuns (0.00s)
    ddlcrash_test.go:839: statement 21 ("DROP TABLE b;") stopped at 4-file-dropped: err = <nil> (<nil>), want a *dberr.ExecError
FAIL
FAIL	lusql/internal/engine	13.134s
ok  	lusql/internal/index	28.273s
ok  	lusql/internal/parser	0.265s
ok  	lusql/internal/storage	32.341s
ok  	lusql/internal/tokenizer	0.097s
ok  	lusql/internal/value	0.002s
ok  	lusql/internal/wal	0.368s
FAIL
```
````

## Case auto-s68-implementer-r1: step 68, verifier rejected: cmd/lusql/data_test.go:326-333: kill window timed incl. in-pr
**Source:** step 68, implementer-r1, blocked: verifier rejected: cmd/lusql/data_test.go:326-333: kill window timed incl. in-process race-built reference; under the acceptance cmd all 20 seeds killed after all 100 INSERTs, so no mid-statement kill is tested (acceptance line 2)
**Base:** ee43670a51eefa8f14a8857f768830cb074837aa
**Fixtures:** .work/step-68/
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** verifier rejected: cmd/lusql/data_test.go:326-333: kill window timed incl. in-process race-built reference; under the acceptance cmd all 20 seeds killed after all 100 INSERTs, so no mid-statement kill is tested (acceptance line 2)
**Input:**
````text
Your step from PLAN.md:

## Step 68: The CLI's -data, -pool and -i flags, and battery Section 10 as killed processes
status: todo
depends: 67
decisions: D-23, D-28, D-29, D-46
mode: single
goal: Let the CLI open a data directory and prove battery Section 10 with real SIGKILLs of the built binary.
notes: Follow the Phase 7 conventions (crash testing and errors bullets; CLI decided by the user 2026-12-09). Usage: `lusql [-data DIR] [-pool PAGES] [-i] [file]`, flags before the file (Go's flag package). Without `-data` the engine is engine.New, as now. `-pool` without `-data`, or more than one file, is the usage line on stderr and exit 2. `-pool` is PoolFrames (default 256). `-i` makes it a REPL even when stdin isn't a terminal. An Open error is printed as `lusql: <error>` with exit 1. At the end the CLI Closes the engine; a Close error is exit 1. When the engine has stopped (Stopped non-nil), the CLI prints the Results as usual and exits 1 after the script, or after the REPL line that stopped it.
files: cmd/lusql/main.go, internal/cli/run.go
interface:
- (no new exported names)
acceptance:
- WHEN battery Section 10 runs as six processes of the built binary on one data directory, sessions 1 and 3 fed line by line through `-i` and sent SIGKILL after their last statement's output, each of sessions 2, 4 and 6 SHALL print exactly the output its statements give when all six sessions' statements run in order in one engine.New
- WHEN a 20000-row INSERT … VALUES statement (in 200-row statements) is fed through `-i` and SIGKILL arrives at a random moment (20 seeded times), a later run's `SELECT * … ORDER BY` SHALL show every 200-row statement either fully there or fully absent, and an index lookup SHALL agree with the table for every key
- WHEN `-data` names a missing directory, it SHALL be created; WHEN it names a regular file or `-pool 7` is given, stderr SHALL hold `lusql: ` and an exec error, and the exit SHALL be 1
- WHEN `-pool 8` is given without `-data`, or two files are given, stderr SHALL be `usage: lusql [-data DIR] [-pool PAGES] [-i] [file]` and the exit SHALL be 2
- WHEN no flag is given, every existing CLI behaviour SHALL hold (script, piped stdin, REPL on a terminal)
- WHEN a script runs with `-data` and ends normally, a second run with `SELECT` SHALL see its rows (clean exit, Close)
acceptance command: go test -race -count=1 ./cmd/lusql ./internal/cli
out of scope:
- Bounded memory (Step 69)
fix budget: 3
models: default
supersedes:
- cmd/lusql/main_test.go: TestMainTooManyArguments expects `usage: lusql [file]`; the usage line SHALL be `usage: lusql [-data DIR] [-pool PAGES] [-i] [file]`
unspecified:
- What `-pool 0` does
- How a stopped engine's exit 1 is tested (no hook is reachable through the CLI)

Tests for it are listed in .work/step-68/tests.md. Match the package paths and signatures in its Interface section exactly, and make the whole gate pass (vet, gofmt, tests, then the step's acceptance command) without changing tests. This step's DECISIONS.md entries are fixed. You may not create or edit any *_test.go file; the orchestrator rejects it. Record what you did in .work/step-68/impl.md (append if it exists), including an 'Untested internals' list: internal logic with edge cases the tests don't cover. If a test contradicts the step, make every other test pass and list each wrong test (name, file:line, the acceptance line it contradicts) in .work/step-68/test-bugs.md: the test-writer will fix or defend it. If a signature contradicts the step, or you are blocked, write .work/step-68/questions.md and stop. If .work/step-68/test-fixes.md exists, read it first: a REJECTED claim means the test stands and your code must change.

The gate currently fails. Output:
```
--- FAIL: TestMainSection10Killed (0.00s)
    data_test.go:180: process exited (exit status 2) with stdout
        ""
        want
        "lusql> "
        (stderr "usage: lusql [file]\n")
--- FAIL: TestMainKillDuringInserts (0.01s)
    data_test.go:319: setup: exit 2, stderr "usage: lusql [file]\n"
--- FAIL: TestMainDataMissingDirCreated (0.00s)
    data_test.go:381: lusql -data missing: exit code 2, want 0 (stderr "usage: lusql [file]\n")
    data_test.go:381: lusql -data missing: stderr "usage: lusql [file]\n", want empty
    data_test.go:381: lusql -data missing: stdout
        ""
        want
        "CREATE TABLE\n"
    data_test.go:384: data directory /tmp/TestMainDataMissingDirCreated919018184/001/a/b: stat /tmp/TestMainDataMissingDirCreated919018184/001/a/b: no such file or directory, want a directory
--- FAIL: TestMainDataRegularFile (0.00s)
    data_test.go:411: -data regular file (piped): exit code 2, want 1
    data_test.go:411: -data regular file (piped): stderr "usage: lusql [file]\n", want `lusql: ` and an exec error
    data_test.go:411: -data regular file (-i): exit code 2, want 1
    data_test.go:411: -data regular file (-i): stderr "usage: lusql [file]\n", want `lusql: ` and an exec error
    data_test.go:411: -data regular file (file): exit code 2, want 1
    data_test.go:411: -data regular file (file): stderr "usage: lusql [file]\n", want `lusql: ` and an exec error
--- FAIL: TestMainPoolBoundary (0.01s)
    data_test.go:422: -pool 7: exit code 2, want 1
    data_test.go:422: -pool 7: stderr "usage: lusql [file]\n", want `lusql: ` and an exec error
    data_test.go:424: create: exit code 2, want 0 (stderr "usage: lusql [file]\n")
    data_test.go:424: create: stderr "usage: lusql [file]\n", want empty
    data_test.go:424: create: stdout
        ""
        want
        "CREATE TABLE\nINSERT 2\n"
    data_test.go:425: -pool 7 existing dir: exit code 2, want 1
    data_test.go:425: -pool 7 existing dir: stderr "usage: lusql [file]\n", want `lusq
[... output trimmed ...]
l [file]\n")
    data_test.go:523: third run: stderr "usage: lusql [file]\n", want empty
    data_test.go:523: third run: stdout
        ""
        want
        "a | b\n--+-----\n2 | w\n3 | NULL\n(2 rows)\nb\n-\nw\n(1 row)\nProject t.b\n  IndexScan t USING t_a (BTREE): t.a = 2\n"
--- FAIL: TestMainDataExitCommandPersists (0.00s)
    data_test.go:535: lusql -data -i with .exit: exit code 2, want 0 (stderr "usage: lusql [file]\n")
    data_test.go:535: lusql -data -i with .exit: stderr "usage: lusql [file]\n", want empty
    data_test.go:535: lusql -data -i with .exit: stdout
        ""
        want
        "lusql> CREATE TABLE\nlusql> INSERT 1\nlusql> "
    data_test.go:538: reopen: exit code 2, want 0 (stderr "usage: lusql [file]\n")
    data_test.go:538: reopen: stderr "usage: lusql [file]\n", want empty
    data_test.go:538: reopen: stdout
        ""
        want
        "a\n-\n5\n(1 row)\n"
--- FAIL: TestMainTooManyArguments (0.00s)
    main_test.go:224: args ["/tmp/TestMainTooManyArguments2262413943/001/a.sql" "/tmp/TestMainTooManyArguments2262413943/002/b.sql"]: stderr "usage: lusql [file]\n", want "usage: lusql [-data DIR] [-pool PAGES] [-i] [file]\n"
    main_test.go:224: args ["/tmp/TestMainTooManyArguments2262413943/001/a.sql" "/tmp/TestMainTooManyArguments2262413943/002/b.sql" "/tmp/TestMainTooManyArguments2262413943/001/a.sql"]: stderr "usage: lusql [file]\n", want "usage: lusql [-data DIR] [-pool PAGES] [-i] [file]\n"
    main_test.go:224: args ["x" "y"]: stderr "usage: lusql [file]\n", want "usage: lusql [-data DIR] [-pool PAGES] [-i] [file]\n"
FAIL
FAIL	lusql/cmd/lusql	0.219s
?   	lusql/internal/ast	[no test files]
ok  	lusql/internal/catalog	0.072s
ok  	lusql/internal/cli	0.037s
ok  	lusql/internal/dberr	0.002s
ok  	lusql/internal/engine	14.723s
ok  	lusql/internal/index	28.824s
ok  	lusql/internal/parser	0.279s
ok  	lusql/internal/storage	33.038s
ok  	lusql/internal/tokenizer	0.097s
ok  	lusql/internal/value	0.002s
ok  	lusql/internal/wal	0.396s
FAIL
```
````

## Case auto-s72-implementer-r1: step 72, verifier rejected: QUESTION: internal/engine/engine.go:196: on a Closed read-onl
**Source:** step 72, implementer-r1, blocked: verifier rejected: QUESTION: internal/engine/engine.go:196: on a Closed read-only engine a write returns `read-only database`; acceptance 7 says statements return `engine closed`, line 5 says read-only first; QUESTION: internal/engine/engine.go:201: `.exit;` runs on a read-only engine; notes refuse 
**Base:** b7dde632ebe530f21869e30c5dcbccaeb5ff1be2
**Fixtures:** .work/step-72/
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** verifier rejected: QUESTION: internal/engine/engine.go:196: on a Closed read-only engine a write returns `read-only database`; acceptance 7 says statements return `engine closed`, line 5 says read-only first; QUESTION: internal/engine/engine.go:201: `.exit;` runs on a read-only engine; notes refuse 
**Input:**
````text
Your step from PLAN.md:

## Step 72: engine.OpenReadOnly: a database opened without changing a byte of it
status: todo
depends: 71
decisions: D-47, D-48, D-40, D-46, D-41
mode: single
goal: Open a data directory read-only under a shared lock, refusing one that needs recovery, with indexes rebuilt in a private temporary directory and every writing statement refused.
notes: Follow the Phase 8 conventions. OpenReadOnly(dir, opts): takes LOCK_SH|LOCK_NB on dir (D-47; held → the `database is locked` error); refuses with a *dberr.ExecError whose text is `exec error: needs recovery: <reason>; open it once with lusql` when dir is missing, has no `catalog`, has a `catalog.tmp`, has a `wal` holding a committed statement (wal.Committed), or has a `.heap` or `.idx` file the catalog doesn't reference. A missing `wal` is fine. It loads the catalog (catalog.Load), opens a read-only pool with a scratch directory from os.MkdirTemp, opens each heap, counts rows and rebuilds each index there (as Open does), and never opens `wal` for writing. Close removes the scratch directory and releases the lock. Every statement other than SELECT and `.plan` returns a *dberr.ExecError `exec error: read-only database` before it touches anything (bind errors included: the check comes first). Options.Hook is ignored. Errors from Open's other checks (corrupt pages, unsupported version, corrupt catalog) are returned as Open returns them.
files: internal/engine/open.go, internal/engine/readonly.go, internal/engine/engine.go, internal/engine/ddl.go, internal/engine/insert.go, internal/engine/update.go, internal/engine/delete.go
interface:
- internal/engine: func OpenReadOnly(dir string, opts Options) (*Engine, error)
acceptance:
- WHEN a directory written and Closed by engine.Open (three tables, hash and B+ tree indexes, NULLs, a 1 MiB TEXT) is opened with OpenReadOnly, every SELECT, `.plan`, RowCount and IndexLookup SHALL give what the writing engine gave, and after Close every file in dir SHALL be byte-identical with the same mode and modification time, and dir SHALL hold no new file
- WHEN two OpenReadOnly engines have dir open, both SHALL work; WHILE either has it open, engine.Open of dir SHALL be refused with `database is locked`; WHILE engine.Open has it open, OpenReadOnly SHALL be refused the same way
- WHEN dir is missing, has no `catalog`, has a `catalog.tmp`, has an orphan `.heap` or `.idx` file, or has a `wal` with a committed statement (left by a hook stop at dml-committed, dml-applied or dml-flushed), OpenReadOnly SHALL return a *dberr.ExecError whose text starts `exec error: needs recovery:` and dir SHALL be byte-identical; after engine.Open and Close of dir, OpenReadOnly SHALL succeed and give the recovered state
- WHEN `wal` holds only an uncommitted or torn statement (a stop at dml-appended), OpenReadOnly SHALL succeed, give the state before that statement, and leave `wal` byte-identical
- WHEN any INSERT, UPDATE, DELETE, CREATE TABLE, DROP TABLE, ALTER TABLE or CREATE INDEX runs on a read-only engine, including one naming a missing table, it SHALL return `exec error: read-only database`, and a script mixing them with SELECTs SHALL run its SELECTs normally
- WHEN a read-only engine has PoolFrames 8 and a 100-page table is scanned twice, the results SHALL be exact, Evictions SHALL be positive and Writes SHALL count only scratch writes (none for heap files)
- WHEN a read-only engine is Closed, its scratch directory SHALL be gone, a second Close SHALL return nil, and statements SHALL return `exec error: engine closed`
- WHEN dir has a corrupt heap page or an unsupported catalog version, OpenReadOnly SHALL return the error Open returns for it, and no scratch directory SHALL remain
- WHEN 8 goroutines run SELECTs on one read-only engine, the race detector SHALL report nothing and every result SHALL be exact
acceptance command: go test -race -count=1 ./internal/engine
out of scope:
- Query cancellation and limits (Step 73)
- Recovering a directory: OpenReadOnly never repairs (D-48)
fix budget: 4
models: default
unspecified:
- The `<reason>` text inside the needs-recovery error
- Which check OpenReadOnly makes first when a directory needs recovery for more than one reason
- Where os.MkdirTemp puts the scratch directory

Tests for it are listed in .work/step-72/tests.md. Match the package paths and signatures in its Interface section exactly, and make the whole gate pass (vet, gofmt, tests, then the step's acceptance command) without changing tests. This step's DECISIONS.md entries are fixed. You may not create or edit any *_test.go file; the orchestrator rejects it. Record what you did in .work/step-72/impl.md (append if it exists), including an 'Untested internals' list: internal logic with edge cases the tests don't cover. If a test contradicts the step, make every other test pass and list each wrong test (name, file:line, the acceptance line it contradicts) in .work/step-72/test-bugs.md: the test-writer will fix or defend it. If a signature contradicts the step, or you are blocked, write .work/step-72/questions.md and stop. If .work/step-72/test-fixes.md exists, read it first: a REJECTED claim means the test stands and your code must change.

The gate currently fails. Output:
```
# lusql/internal/engine_test
# [lusql/internal/engine_test]
vet: internal/engine/readonly_test.go:44:19: undefined: engine.OpenReadOnly
```
````

## Case auto-s73-implementer-r1: step 73, verifier rejected: internal/engine/scan.go:32, select.go:63-79, ddl.go:66: under
**Source:** step 73, implementer-r1, blocked: verifier rejected: internal/engine/scan.go:32, select.go:63-79, ddl.go:66: under a done ctx, a SELECT reading no row (empty table, no-match index seek) or DROP TABLE IF EXISTS on a missing table succeeds (acceptance 3); internal/engine/ddl.go:87,117, index.go:155: ctx checks in DROP TABLE / ADD COLU
**Base:** 04c657744001505418974e2628f89c57eade9f36
**Fixtures:** .work/step-73/
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** verifier rejected: internal/engine/scan.go:32, select.go:63-79, ddl.go:66: under a done ctx, a SELECT reading no row (empty table, no-match index seek) or DROP TABLE IF EXISTS on a missing table succeeds (acceptance 3); internal/engine/ddl.go:87,117, index.go:155: ctx checks in DROP TABLE / ADD COLU
**Input:**
````text
Your step from PLAN.md:

## Step 73: ExecuteContext with cancellation and a row cap, and the catalog listing tools need
status: todo
depends: 72
decisions: D-49, D-41, D-46, D-09
mode: single
goal: Let a caller stop a running statement through a context and cap a SELECT's rows, and list tables and indexes through the engine.
notes: Follow the Phase 8 conventions. ExecuteContext(ctx, sql, lim) runs as Execute does, with two additions. (1) Each leaf operator (seq scan, index scan, index seek) checks ctx before returning a row; when ctx is done, the statement returns a *dberr.ExecError `exec error: cancelled` wrapping ctx.Err() (errors.Is finds context.Canceled or context.DeadlineExceeded), and every later statement of the script that would run returns the same error without running. A statement's own refusals come first: one that Execute would refuse (a parse, bind or type error, or a Closed, stopped or read-only engine) returns that error even when ctx is done; MaxRows < 0 is checked before anything (decided 2026-12-10). A DML statement also checks ctx once after its records are appended (after the dml-appended crash point) and before its COMMIT is logged: cancelled then, it discards its records and changes nothing (D-09); once COMMIT is logged, it completes. (2) Limits.MaxRows > 0 keeps a SELECT's first MaxRows rows (after ORDER BY) and sets Result.Truncated if at least one more row existed; MaxRows 0 means no cap; MaxRows < 0 makes ExecuteContext return one Result with a *dberr.ExecError and run nothing. Execute(sql) is ExecuteContext(context.Background(), sql, Limits{}). Tables returns every table's schema, sorted by lowercase name; Indexes returns a table's indexes sorted by name, or Table's error for a missing table. Both return `exec error: engine closed` / the stopped error as Table does.
files: internal/engine/engine.go, internal/engine/context.go, internal/engine/scan.go, internal/engine/indexscan.go, internal/engine/select.go, internal/engine/insert.go, internal/engine/update.go, internal/engine/delete.go, internal/engine/index.go
interface:
- internal/engine: type Limits struct { MaxRows int }
- internal/engine: func (e *Engine) ExecuteContext(ctx context.Context, sql string, lim Limits) []Result
- internal/engine: type Result struct { ...; Truncated bool } (new field)
- internal/engine: func (e *Engine) Tables() ([]catalog.Table, error)
- internal/engine: func (e *Engine) Indexes(table string) ([]catalog.Index, error)
acceptance:
- WHEN ExecuteContext runs with context.Background() and Limits{}, its Results SHALL equal Execute's for every Phase 4–6 golden script
- WHEN a 3-way cross join (`JOIN … ON 1 = 1`) over 3 tables of 300 rows runs with a 50 ms deadline, ExecuteContext SHALL return within 1 s with a *dberr.ExecError whose text is `exec error: cancelled` and errors.Is(err, context.DeadlineExceeded); with a cancelled ctx it SHALL be context.Canceled; the next statement on the engine SHALL run normally
- WHEN ctx is already cancelled, every statement of a script that would run SHALL return the cancelled error, a statement with a parse or bind error SHALL return that error, and nothing SHALL change (a later SELECT with a live ctx sees the old rows); on a Closed engine every statement SHALL return `exec error: engine closed`
- WHEN an UPDATE over 20000 rows on a disk engine is cancelled by its Options.Hook at dml-appended (the hook cancels ctx and returns nil), it SHALL return the cancelled error, every row SHALL be unchanged, Stopped SHALL be nil, `wal` SHALL hold no committed statement, and the next statement SHALL run normally
- WHEN MaxRows is N and a SELECT has N rows, Result SHALL hold N rows and Truncated false; with N+1 rows it SHALL hold the first N (in ORDER BY order) and Truncated true; with N−1, N−1 rows and false; for N = 1 and N = 1000
- WHEN MaxRows is 0, a 5000-row SELECT SHALL return every row; WHEN MaxRows is −1, ExecuteContext SHALL return exactly one Result with a *dberr.ExecError and run nothing (a following INSERT in the script doesn't happen)
- WHEN MaxRows applies to `.plan`, an INSERT, or a SELECT returning 3 rows with MaxRows 5, the results SHALL be as without MaxRows (Truncated false)
- WHEN Tables runs on an engine with tables `b`, `A`, `c`, it SHALL return them in the order A, b, c with their columns; on an empty engine it SHALL return an empty slice and nil
- WHEN Indexes runs for a table with a hash and a B+ tree index, it SHALL return both sorted by name; for a table without indexes, an empty slice; for a missing table, a *dberr.BindError
- WHEN Tables or Indexes runs on a Closed engine, it SHALL return `exec error: engine closed`
acceptance command: go test -race -count=1 ./internal/engine
out of scope:
- The MCP server (Steps 74–76)
fix budget: 3
models: default
unspecified:
- How many rows a cancelled statement reads after ctx is done, beyond "returns within 1 s"
- Whether Truncated is computed by reading exactly one extra row or more

Tests for it are listed in .work/step-73/tests.md. Match the package paths and signatures in its Interface section exactly, and make the whole gate pass (vet, gofmt, tests, then the step's acceptance command) without changing tests. This step's DECISIONS.md entries are fixed. You may not create or edit any *_test.go file; the orchestrator rejects it. Record what you did in .work/step-73/impl.md (append if it exists), including an 'Untested internals' list: internal logic with edge cases the tests don't cover. If a test contradicts the step, make every other test pass and list each wrong test (name, file:line, the acceptance line it contradicts) in .work/step-73/test-bugs.md: the test-writer will fix or defend it. If a signature contradicts the step, or you are blocked, write .work/step-73/questions.md and stop. If .work/step-73/test-fixes.md exists, read it first: a REJECTED claim means the test stands and your code must change.

The gate currently fails. Output:
```
# lusql/internal/engine_test
# [lusql/internal/engine_test]
vet: internal/engine/context_test.go:228:88: undefined: engine.Limits
```
````
