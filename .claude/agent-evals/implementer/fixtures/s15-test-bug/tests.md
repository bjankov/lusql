## Interface

- internal/storage: func OpenHeap(p *Pool, f FileID) (*Heap, error)

(Everything else the tests use already exists: NewMemPool, CreateFile, DropFile,
NumPages, Allocate, Fetch, Pinned, Heap.Insert/Get/Locate/Scan/Update/Delete/File,
LoadSlottedPage, MaxRowSize, dberr.ExecError/TypeError.)

## Tests → acceptance lines

All in `internal/storage/heap_open_test.go` (package storage_test). Helpers:
`opOpen` (succeeds, Pinned 0, File() == f, NumPages unchanged), `opOpenFails`
(*dberr.ExecError, Pinned 0, NumPages unchanged if the file exists), `opProbe`
(Get + Locate at every slot of every page, a few slots past each page's end,
one page past the file's end, and a full Scan; error kinds compared), and
`opTwin` (same ops on heap a, never reopened, and heap b on a second pool,
reopened with OpenHeap; compares every RID, error kind and NumPages, and at
checkpoints the full probe and the row model).

| Test | Acceptance line |
|---|---|
| TestOpenHeapUnknownFile (empty pool, ids past the last file incl. max uint32, dropped empty file, dropped heap file with rows/overflow; another file still opens) | 1: unknown or dropped file → *dberr.ExecError |
| TestOpenHeapZeroPages (CreateFile, NewHeap never used, first Insert spills) | 2: 0 pages → empty heap (Scan empty, Get/Locate fail), first Insert RID{0,0}, second {0,1} |
| TestOpenHeapReadsMatchOriginal | 3: after inserts, deletes, forwarding updates (spilled and not), chains freed by Delete and Update, slot reuse, a free page reused as slotted: Get, Locate, Scan identical; opening twice too |
| TestOpenHeapReadsAfterEveryRowDeleted | 3: same, heap with only tombstones and free pages |
| TestOpenHeapReadsWithMixedHeapsOnOnePool | 3: another heap's pages in the same pool don't leak in or change |
| TestOpenHeapTwinAfterBuild | 4: after the acceptance-3 history, new slotted pages (taking free pages lowest first, then growing) and chains match the twin |
| TestOpenHeapTwinFreeListOrder (chains freed in either order × wide row or chain first) | 4: new slotted page takes the lowest free page after reopen; remaining free pages used before the file grows (exact NumPages) |
| TestOpenHeapTwinNoFreePages | 4: in-use overflow pages are not free pages (file grows) |
| TestOpenHeapTwinFreedAfterReopen | 4: pages freed before and after reopen are all reused; repeated Delete error matches |
| TestOpenHeapTwinFailedCallsAfterReopen | 4 (errors): failed Insert/Update/Delete after reopen give the same error kinds and consume no free pages |
| TestOpenHeapTwinRandom (3 seeds, reopen every 400 / 97 / 1 ops; then delete all, reopen, refill exactly F free pages, then F+1) | 4: random sequence, RIDs/errors/NumPages identical throughout |
| TestOpenHeapRejectsUnknownPage (only page raw 0x00/0x01/0xFF; raw last page after rows; slotted page 0, free page, overflow page each overwritten with 0x00/0x01/0xFF) | 5: a page of no known kind → *dberr.ExecError, NumPages unchanged |
| TestOpenHeapLeavesNoPins (+ Pinned check inside opOpen / opOpenFails in every test) | 6: Pinned 0 after success and error; DropFile succeeds after a failed OpenHeap |

Error paths: acceptance 1 and 5 (and failed calls in TestOpenHeapTwinFailedCallsAfterReopen).

Notes for the implementer:
- Unknown pages are made by overwriting the *whole* page (no layout knowledge), so
  any page whose marker is none of slotted/overflow/free must be refused.
- The tests never use the original heap after reopening its file.
- I could not run these tests against an implementation (no throwaway copy
  allowed in this session); the only compile error is the missing OpenHeap.
