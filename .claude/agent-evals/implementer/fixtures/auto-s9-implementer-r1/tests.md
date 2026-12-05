## Interface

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

Also uses existing: `internal/storage: const PageSize = 4096`, `internal/dberr: type ExecError`.

## Tests → acceptance lines

All in `internal/storage/pool_test.go` (package `storage_test`). Errors are checked with
`errors.As(err, *dberr.ExecError)`, never by message text.

| Test | Acceptance line |
|---|---|
| TestPoolCreateFileDistinctAndEmpty | AC1: 100 CreateFile calls return distinct ids, NumPages 0 each |
| TestPoolNewPoolsAreIndependent | AC5 (sanity): Pinned is per pool |
| TestPoolAllocateSequentialIDsPerFile | AC2: interleaved allocations on two files give ids 0,1,2… per file; NumPages +1 exactly, other file unchanged; Data is PageSize zero bytes |
| TestPoolAllocateZeroedAfterNeighbourWritten | AC2: new page is zeroed even after neighbour/other file's page was written |
| TestPoolWritesVisibleAfterRelease | AC3: writes via Allocate handle, released, seen by Fetch; page 1 independent of page 0; other file's page 0 unaffected; Fetch handle ID() matches |
| TestPoolWritesThroughFetchedHandlePersist | AC3: writes via Fetch handle persist; repeated rewrites seen; other file's page 0 unaffected |
| TestPoolFetchOutOfRange | AC4: Fetch on empty file id 0; id == NumPages, NumPages+1, 1000, MaxUint32 → ExecError; id == NumPages-1 works; Pinned unchanged (held at 1, not 0) |
| TestPoolUnknownFileErrors | AC4: Fetch/Allocate/NumPages/IsDirty/FlushFile on never-created ids (incl. MaxUint32) → ExecError; Pinned unchanged |
| TestPoolDroppedFileErrors | AC4: same five calls on a dropped file → ExecError; Pinned unchanged |
| TestPoolPinCounting | AC5: Allocate and Fetch each +1; two Fetches of one page count 2; each Release −1 |
| TestPoolDoubleReleaseIsNoOp | AC5: second/third Release of a handle doesn't change Pinned, and doesn't drop the other handle's pin on the same page (DropFile still refused) |
| TestPoolDirtyLifecycle | AC6: dirty after Allocate; FlushFile clears every page of the file; Fetch+Release re-dirties only that page; repeat flush |
| TestPoolDirtyBeforeReleaseOfAllocate | AC6: allocated page is dirty while still pinned |
| TestPoolFlushEmptyFile | AC6: FlushFile on an existing empty file succeeds |
| TestPoolFlushIsPerFile | AC6: FlushFile(a) doesn't clear b's dirty flags (silent-correctness: lost writes in Phase 7) |
| TestPoolFlushKeepsData | AC6/AC3: FlushFile only clears flags, data stays |
| TestPoolDropFileRefusedWhilePinned | AC7: DropFile with a Fetch-pinned page → ExecError; file still usable (NumPages, data, Allocate continues at next id); succeeds after release |
| TestPoolDropFileRefusedWhileAllocateHandlePinned | AC7: an unreleased Allocate handle also blocks DropFile |
| TestPoolDropFileSucceedsWhenUnpinned | AC7: drop succeeds, later Fetch fails; other file's pages and data untouched |
| TestPoolDropEmptyFile | AC7: dropping a file with no pages succeeds, then NumPages fails |
| TestPoolCreateAfterDropDoesNotReuseID | AC7: after dropping newest and oldest ids, 50 CreateFile calls never return a dropped (or live) id |
| TestPoolConcurrentFetchRelease | AC8: 8 goroutines × 1000 Fetch/Release on a shared 5-page file, reading Data and Pinned; run under `-race`; Pinned 0 after |

## Deliberately not tested (spec doesn't define)

- IsDirty with a page id >= NumPages of an existing file.
- DropFile of an unknown or already-dropped file.
- IsDirty of a page that is fetched but not yet released; FlushFile while a page is pinned.
- Whether DropFile of file A is blocked by a pin on file B ("no page is pinned" in AC7 is read per file, so tests only drop with Pinned()==0 globally or a pin on the dropped file).
- Data() after Release.
If mutants survive on these paths, they need a spec decision, not a guessed test.

## Mutation round 1

- pool.go:57 INCREMENT_DECREMENT (`p.nextFile++` → `--`): claimed equivalent in `equivalent.json`.
  The spec defines only distinct ids and no reuse of dropped ids, not their order. A decrementing uint32
  counter meets both until 2^32 calls, just like incrementing does. No new tests. Existing tests
  (TestPoolCreateFileDistinctAndEmpty, TestPoolCreateAfterDropDoesNotReuseID) already pin the
  spec'd properties.

## Status

First round: `go test ./...` → storage fails to build (undefined storage.Pool/Handle/FileID/PageID); catalog, dberr, engine, value pass.
Note: I couldn't run these tests against a reference implementation (a scratch copy was not permitted), so
only compile-level failure was verified.
