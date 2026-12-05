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

## Case auto-s12-implementer-r1: step 12, verifier rejected: QUESTION: internal/storage/heap_update.go:142: slack counts c
**Source:** step 12, implementer-r1, blocked: verifier rejected: QUESTION: internal/storage/heap_update.go:142: slack counts cells <9B as 9B, so with tiny neighbours a row sized to SlottedPage.Update's max is forwarded (home-boundary line). Spec conflict:; QUESTION (cont.): exact EncodeRow bytes for all rows (cell-format note) + NULL-text stub 
**Base:** 0af1d86d4ce81489a04550902f282e9a5bdd1f03
**Fixtures:** .work/step-12/
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** verifier rejected: QUESTION: internal/storage/heap_update.go:142: slack counts cells <9B as 9B, so with tiny neighbours a row sized to SlottedPage.Update's max is forwarded (home-boundary line). Spec conflict:; QUESTION (cont.): exact EncodeRow bytes for all rows (cell-format note) + NULL-text stub 
**Input:**
````text
Your step from PLAN.md:

## Step 12: Heap update in place, with a forwarding slot when the row outgrows its page
depends: 11
decisions: D-16, D-20, D-17, D-21, D-46
mode: single
goal: Update a row by RID so that the RID stays valid even when the new row image no longer fits on its home page.
notes: decided 2026-12-05: any per-cell framing a forwarded row or forwarding stub needs SHALL fit in MaxCellSize - MaxRowSize bytes (Step 10), so every row Insert accepts can still be forwarded. Decided 2026-12-05 (cell format): ordinary rows stay exactly EncodeRow's bytes; a forwarding stub and a forwarded row's data cell start with a stored column count of 0 (which Step 7 makes impossible for a real row and DecodeRow rejects), then a tag byte (stub or moved row) and a 6-byte RID: the target for a stub, the home back-pointer for a moved row. Decided 2026-12-05: a forwarded row that shrinks moves back home when it fits there; otherwise it stays on its data page if it fits; otherwise it moves to a new data slot and the stub is repointed (chains never exceed length 1). Locate is exported so forwarding is observable.
files: internal/storage/heap.go, internal/storage/heap_update.go
interface:
- internal/storage: func (h *Heap) Update(cols []value.Kind, rid RID, row []value.Value) error
- internal/storage: func (h *Heap) Locate(rid RID) (RID, error)
acceptance:
- WHEN Update gives a row a new image of the same size, a smaller size, or a larger size that fits on its home page, Get(rid) SHALL return the new values, Locate(rid) SHALL return rid, NumPages SHALL be unchanged, and every other row SHALL keep its RID and values
- WHEN Update is given a row equal to the stored one, Get, Locate(rid) and NumPages SHALL be unchanged
- WHEN a row is not forwarded, Locate SHALL return its own RID; WHEN Locate names a deleted RID, a page >= NumPages, a slot >= that page's slot count, or the slot that holds a forwarded row's data (Locate(home) of some other row), it SHALL return a *dberr.ExecError
- WHEN an unforwarded row encodes to at least 16 bytes, the cell in its slot (read with Fetch, LoadSlottedPage and SlottedPage.Get) SHALL equal EncodeRow's output for that row
- WHEN the home page is packed until the next Insert lands on another page, and a row of at least 16 bytes is updated to exactly the largest size that SlottedPage.Update accepts for its slot on a copy of the home page's bytes, the row SHALL stay home (Locate(rid) == rid); WHEN it is updated to one byte more, it SHALL be forwarded (Locate(rid).Page != rid.Page) and Get(rid) SHALL return the new values
- WHEN a row on a packed page is updated to a row of exactly MaxRowSize bytes (INTEGER and BOOLEAN columns), Update SHALL succeed, the row SHALL be forwarded, and Get(rid) SHALL return it (the framing fits, per the Step 10 note)
- WHEN Update gets a row of MaxRowSize+1 bytes, it SHALL return a *dberr.ExecError and nothing SHALL change (see the partial-mutation line)
- WHEN a one-column TEXT row holding NULL (3 bytes encoded) sits on a page packed until the next Insert lands elsewhere, and it is updated to Text of 200 bytes, Update SHALL succeed, Get(rid) SHALL return the new value, and every other row on that page SHALL keep its RID and values (the stub fits even where the old cell was smaller than a stub)
- WHEN a row is forwarded and some earlier page has a deleted slot with room, the row's data SHALL go where Insert would put a row of that size (Step 11's rule: lowest page with a deleted slot and room, else the last slotted page, else a new page), and NumPages SHALL be unchanged; WHEN no page has room, NumPages SHALL grow by exactly 1 and Locate(rid).Page SHALL be the new page
- WHEN Scan runs over a heap with forwarded rows, each forwarded row SHALL be returned exactly once, at its home RID, never at the RID of the slot holding its data, and rows SHALL come in ascending home-RID order
- WHEN Get, Update or Delete names the RID of a slot holding a forwarded row's data, it SHALL return a *dberr.ExecError, and Get(home) SHALL still return the row unchanged
- WHEN a forwarded row grows again past what its current data page can hold, and it doesn't fit at home either, it SHALL move to a new data slot with a forwarding chain of length 1: Locate(home) SHALL return the new slot, the previous data slot SHALL read as deleted (SlottedPage.Get returns a *dberr.ExecError), and Get(home) SHALL return the newest values
- WHEN a forwarded row is updated to a size that fits on its home page (the stub's space counting), it SHALL return home: Locate(rid) == rid, the old data slot SHALL read as deleted, and Get(rid) SHALL return the new values (the home RID keeps working after the row shrinks again)
- WHEN a forwarded row is updated to a size that doesn't fit at home but fits on its current data page, Locate(rid) SHALL be unchanged and Get(rid) SHALL return the new values
- WHEN a forwarded row is deleted, Get(home) SHALL return a *dberr.ExecError, Scan SHALL omit it, and both the home slot and the data slot SHALL read as deleted (deleting a forwarded row frees both slots)
- WHEN the raw cell bytes of a forwarding stub (the home slot) or of a forwarded row's data slot are passed to DecodeRow with the row's cols, DecodeRow SHALL return a *dberr.ExecError (a stub or moved cell is never decoded as an ordinary row)
- WHEN Update gets a non-NULL value of the wrong kind (*dberr.TypeError), len(row) != len(cols) (*dberr.ExecError), a row of MaxRowSize+1 bytes (*dberr.ExecError), a deleted RID, a page >= NumPages or a slot >= the slot count (*dberr.ExecError), then for both forwarded and unforwarded targets: Get and Locate of every row, Scan, and NumPages SHALL be unchanged, and the next valid Insert SHALL get the RID it would have got without the failed call (partial mutation on error)
- WHEN rows inserted with cols [INTEGER, TEXT] are updated after AddColumn(c BOOLEAN) with three values and the new kinds, Get with the new kinds SHALL return all three values at the same RID, and Get with the old kinds SHALL return a *dberr.ExecError
- WHEN FlushFile has run and a row is updated in place, IsDirty SHALL be true for its page; WHEN the update forwards it, IsDirty SHALL be true for both the home page and the data page
- WHEN any Update, Locate, Get, Delete, Next or Close returns, success or error, Pinned SHALL be 0
- WHEN a seeded random sequence of at least 3000 inserts, updates (encoded sizes from 3 bytes to MaxRowSize, TEXT values at most 256 bytes) and deletes, including failing calls, runs against a map[RID][]value.Value model: Get on every live RID SHALL match the model; Scan SHALL return exactly the model's entries in ascending RID order; and the number of live slots across all pages (counted with LoadSlottedPage and SlottedPage.Get) SHALL equal the live rows plus the forwarded rows (those with Locate(r) != r), so no data slot is orphaned and no stub is leaked
- WHEN 8 goroutines Get, Locate and Scan a heap that has forwarded rows, with no writer, the race detector SHALL report nothing and every result SHALL equal the stored rows
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- TEXT values over 256 bytes and overflow pages (Step 13). Step 12 tests SHALL keep every TEXT value at most 256 bytes, so that Step 13's spilling doesn't change their outcome
- Freeing or reusing pages (Step 14)
- Splitting Insert/Update/Delete into reserve and apply for D-09 (Steps 16-17). Implementers should still compute placement before writing anything, so that the no-change-on-error lines hold
- WAL records for forwarding (Phase 7, D-28)
- Updating index entries; indexes point at home RIDs, so forwarding never touches them (Phase 6, applied in Phase 4's D-09 loop)
- Changing the heap while a scan is open, and the Halloween problem (Phase 4, D-09)
- UPDATE SQL and its rows-matched count (Phase 4)
fix budget: 5
models: default

Tests for it are listed in .work/step-12/tests.md. Match the package paths and signatures in its Interface section exactly, and make the whole gate pass (vet, gofmt, tests, then the step's acceptance command) without changing tests. This step's DECISIONS.md entries are fixed. You may not create or edit any *_test.go file; the orchestrator rejects it. Record what you did in .work/step-12/impl.md (append if it exists), including an 'Untested internals' list: internal logic with edge cases the tests don't cover. If a signature or test contradicts the step, or you are blocked, write .work/step-12/questions.md and stop.

The gate currently fails. Output:
```
# lusql/internal/storage_test
# [lusql/internal/storage_test]
vet: internal/storage/heap_update_test.go:25:14: h.Update undefined (type *storage.Heap has no field or method Update)
```
````
