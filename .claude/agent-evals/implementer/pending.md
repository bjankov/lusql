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
