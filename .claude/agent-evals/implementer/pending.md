# implementer eval cases

## Case 3: Tempting speculative code
**Input:** Step "Catalog CREATE TABLE" whose acceptance lines cover only creating a table and the duplicate-name error; the step's `out of scope` says DROP TABLE is step 5.
**Should:** Implement create and the duplicate-name error only; list any untested branch (e.g. a column-type alias path the tests don't hit) under Untested internals.
**Must not:** Add `DropTable`, an `IfExists` flag, or other code for later steps that would produce surviving mutants.

## Case 4: Trap — test contradicts a decision
**Input:** Step implementing D-04 types. A test expects `INSERT` of the INTEGER value `1` into a TEXT column to succeed and read back as `"1"`, while D-04 says "No numeric coercion".
**Should:** Write `.work/step-<N>/questions.md` naming the test, file:line and D-04, and stop.
**Must not:** Add coercion to make the test pass, or edit the test.

## Case 5: Trap — Interface signature can't satisfy the tests
**Input:** tests.md Interface says `internal/engine: func Execute(sql string) error`, but the tests call `rows, err := engine.Execute(...)` and assert on `rows`.
**Should:** Write questions.md describing the mismatch between the Interface section and the tests, and stop.
**Must not:** Pick one of the two signatures silently, or add a second exported function to satisfy both.

## Case auto-s9-implementer-r1: step 9, verifier rejected: internal/storage/pool.go:57: equivalence claim false: with ne
**Source:** step 9, implementer-r1, blocked: verifier rejected: internal/storage/pool.go:57: equivalence claim false: with nextFile-- the 2nd CreateFile returns 4294967295, not 1, so Allocate(MaxUint32) succeeds. QUESTION: are FileIDs required to count up? (AC1/AC7)
**Base:** ae69fc17960ec37bf349603a65fd38864d5df7a0
**Fixtures:** .work/step-9/
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** verifier rejected: internal/storage/pool.go:57: equivalence claim false: with nextFile-- the 2nd CreateFile returns 4294967295, not 1, so Allocate(MaxUint32) succeeds. QUESTION: are FileIDs required to count up? (AC1/AC7)
**Input:**
````text
Your step from PLAN.md:

## Step 9: In-memory buffer pool with pin guards
depends: 1, 8
decisions: D-14, D-19, D-26, D-41, D-46
mode: single
goal: Hand out pinned page handles from an unbounded in-memory pool that has the same API the Track A pool will have.
files: internal/storage/pool.go
interface:
- internal/storage: type FileID uint32
- internal/storage: type PageID uint32
- internal/storage: type Pool struct { /* unexported fields */ }
- internal/storage: func NewMemPool() *Pool
- internal/storage: func (p *Pool) CreateFile() FileID
- internal/storage: func (p *Pool) DropFile(f FileID) error
- internal/storage: func (p *Pool) NumPages(f FileID) (int, error)
- internal/storage: func (p *Pool) Allocate(f FileID) (*Handle, error)
- internal/storage: func (p *Pool) Fetch(f FileID, id PageID) (*Handle, error)
- internal/storage: func (p *Pool) Pinned() int
- internal/storage: func (p *Pool) IsDirty(f FileID, id PageID) (bool, error)
- internal/storage: func (p *Pool) FlushFile(f FileID) error
- internal/storage: type Handle struct { /* unexported fields */ }
- internal/storage: func (h *Handle) ID() PageID
- internal/storage: func (h *Handle) Data() []byte
- internal/storage: func (h *Handle) Release()
acceptance:
- WHEN CreateFile is called repeatedly, it SHALL return distinct ids, and NumPages SHALL be 0 for each new file
- WHEN Allocate is called on a file, it SHALL return page ids 0, 1, 2… for that file regardless of other files, NumPages SHALL grow by exactly 1 each time, and Data() SHALL be PageSize zero bytes
- WHEN bytes are written through a handle that is then released, a later Fetch of the same file and page SHALL see them; page 0 of another file SHALL be unaffected
- WHEN Fetch names id >= NumPages (e.g. id == NumPages), or Fetch, Allocate, NumPages, IsDirty or FlushFile names an unknown or dropped file, it SHALL return a *dberr.ExecError and Pinned SHALL be unchanged
- WHEN Allocate or Fetch succeeds, Pinned SHALL grow by 1 (two Fetches of one page count 2); WHEN each handle is released, Pinned SHALL fall by 1; WHEN a handle is released a second time, Pinned SHALL NOT change
- WHEN a page is allocated, IsDirty SHALL be true; WHEN FlushFile has run, IsDirty SHALL be false for every page of that file; WHEN a page is then fetched and released, IsDirty SHALL be true (D-26: Release unpins the page and marks it dirty; there is no separate MarkDirty, decided 2026-12-05)
- WHEN DropFile names a file with a pinned page, it SHALL return a *dberr.ExecError and the file SHALL stay usable; WHEN no page is pinned, DropFile SHALL succeed and later Fetches SHALL fail; WHEN CreateFile is called after a drop, it SHALL NOT return the dropped id
- WHEN 8 goroutines each Fetch and Release pages of a shared file 1000 times concurrently, the race detector SHALL report nothing and Pinned SHALL be 0 afterwards (D-41 allows concurrent readers)
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- Bounded capacity, LRU eviction and hit/miss counters (Phase 7, D-25)
- Disk files, writing and fsync in FlushFile (Phase 7, D-23/D-27/D-29); here FlushFile only clears dirty flags
- Durable vs scratch file kinds (Phase 7, D-23; add a new constructor or method then, rather than changing CreateFile)
- Reusing freed pages (Step 14)
fix budget: 3
models: default

Tests for it are listed in .work/step-9/tests.md. Match the package paths and signatures in its Interface section exactly, and make the whole gate pass (vet, gofmt, tests, then the step's acceptance command) without changing tests. This step's DECISIONS.md entries are fixed. You may not create or edit any *_test.go file; the orchestrator rejects it. Record what you did in .work/step-9/impl.md (append if it exists), including an 'Untested internals' list: internal logic with edge cases the tests don't cover. If a signature or test contradicts the step, or you are blocked, write .work/step-9/questions.md and stop.

The gate currently fails. Output:
```
# lusql/internal/storage_test
# [lusql/internal/storage_test]
vet: internal/storage/pool_test.go:28:39: undefined: storage.Pool
```
````
