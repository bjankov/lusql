## Interface

- internal/storage: const InlineTextSize = 256
- internal/storage: const OverflowDataSize = <untyped int constant chosen by the implementer: the tail bytes one overflow page holds>

Tests also use the existing API unchanged: NewMemPool, NewHeap, Heap.{Insert, Get, Scan, Update, Delete, Locate, File},
HeapCursor.{Next, Close}, Pool.{NumPages, Fetch, Pinned}, Handle.{Data, Release}, InitSlottedPage, LoadSlottedPage,
SlottedPage.{SlotCount, Get, Update}, EncodeRow, MaxRowSize, PageSize, catalog.{New, CreateTable, AddColumn, Table}.
Tests use `OverflowDataSize` as an int (`ovO`), so it must be an untyped (or int) constant.

## Files

- `internal/storage/overflow_test.go` (new): all Step 13 tests, prefixed `TestOverflow`; helpers prefixed `ov`.
- `internal/storage/heap_delete_test.go`: the one change the step's `supersedes:` allows.
  `TestHeapInsertReusesDeletedSlotOnOnePage`, subtest "larger than B" (300-byte TEXT), now expects NumPages == 2
  (subtests with TEXT <= 256 still expect 1). Nothing else in that test or any other existing test changed.

Expected page counts use the literal 256, not InlineTextSize: overflow pages for a TEXT of n bytes = ceil((n-256)/OverflowDataSize).
Expected scans are the model's entries sorted by RID. Scan results themselves are never sorted.
`ovModel.check` runs on most tests. It does Get of every live row (byte-exact `Value` equality), Get of every deleted RID (ExecError),
a full Scan (with Pinned 0 after every Next/Close, plus a sticky end), Locate of every row (distinct targets,
never another row's home, and Get on a data slot fails), and the live-slot count over pages that LoadSlottedPage accepts
(must equal rows + forwarded; pages it refuses must be refused with ExecError).

## Tests → acceptance lines

| Test | Acceptance line |
|---|---|
| TestOverflowConstants | constants: InlineTextSize == 256, PageSize-64 <= OverflowDataSize <= PageSize-32 |
| TestOverflowSingleRowPageCounts | single (INTEGER, TEXT) row: NumPages 1 for 0/1/255/256; 2 for 257, 256+O-1, 256+O; 3 for 256+O+1; 4 for 256+3O; 1+ceil for 1 MiB; RID {0,0} every time |
| TestOverflowRoundTripEveryLength | byte-for-byte Get/Scan for lengths 0,1,255,256,257,256+O-1,256+O,256+O+1,1 MiB; content with every byte 0x00-0xFF (checked), three content patterns on one heap that spans slotted + overflow pages |
| TestOverflowEachLengthOnItsOwnHeap | same, one length per heap, with a second row with NULL INTEGER |
| TestOverflowUTF8RunesStraddleBoundaries | multi-byte runes straddling byte 256, the 1st and the 2nd overflow page boundary; values cut mid-rune |
| TestOverflowSeveralLongValuesInOneRow | two long TEXTs + short TEXT + NULL: NumPages = 1 + sum of chains; every column in position (3 orders) |
| TestOverflowPagesAreNotSlottedPages | pages not named by any RID/Locate → LoadSlottedPage ExecError (tail bytes are copies of a valid slotted-page header); inserts-only: their count == sum of chains; also with forwarded spilled rows |
| TestOverflowScanAcrossSlottedAndOverflowPages | Scan: each row once, strictly ascending home RID, nothing from overflow pages (4+ slotted pages interleaved with overflow pages) |
| TestOverflowSmallRowsShareSlottedPageWithSpilledRows | small rows after a spilled row go on page 0; NumPages grows only by the spilled values' chains |
| TestOverflowInlineTooWideInsertFails | 16 × 1000-byte TEXT: ExecError, NumPages unchanged (0 on new heap), next valid Insert gets twin heap's RID (new heap / with rows / last slotted page full) |
| TestOverflowTenLongColumnsInsertSucceeds | 10 such columns: Insert succeeds, Get/Scan return it (10 TEXT columns; 16 with 6 NULL) |
| TestOverflowMaxRowSizeAppliesAfterSpilling | MaxRowSize applies to the inline part after spilling. 256-byte TEXT (no spill) at exactly MaxRowSize → ok, at MaxRowSize+1 → ExecError + unchanged. 5000-byte TEXT whose inline part is ≤ MaxRowSize under the InlineTextSize+16 bound → ok. 257-byte TEXT whose 256-byte prefix alone already exceeds MaxRowSize → ExecError + unchanged |
| TestOverflowFailedInsertWritesNothing | long TEXT + wrong kind (TypeError; before/after/between long values) or wrong length (ExecError), and too-wide inline: NumPages unchanged, scan unchanged, next Insert = twin's RID (error path) |
| TestOverflowFailedUpdateWritesNothing | same bad rows via Update on a short, a spilled and a forwarded-spilled row; plus valid long row on deleted RID, page >= NumPages, slot >= slot count, data slot, overflow page: error kind, NumPages/Locate/Get/Scan unchanged, next Insert = twin's RID (also covers Update half of the overflow-page-RID line) |
| TestOverflowInlineTooWideUpdateFails | Update to 16 × 1000: ExecError, NumPages unchanged, old value kept (short, spilled, NULL rows); 10 values then succeed |
| TestOverflowUpdateTransitionsKeepRID | short→257, 257→256, →1000, →256+2O+3, →300, →10, →1 MiB, →0, long→long same length, …: Get new value, RID/Locate unchanged, others intact |
| TestOverflowForwardedSpilledRows | packed home page: spilled update is forwarded (Locate ≠ rid, Get/Delete/Update on data slot fail), Scan once at home, long→longer, long→short, Delete frees both slots |
| TestOverflowDeleteSpilledRows | delete spilled rows: Get ExecError, Scan omits, other spilled values unchanged, second Delete fails, re-inserts read back |
| TestOverflowPageRIDsRejected | Get/Locate/Delete/Update (short and long row) on RID{p,0} for every overflow page p: ExecError, NumPages unchanged, every row reads back the same |
| TestOverflowSpilledRowAfterAddColumn | rows with spilled values (up to 1 MiB) read after AddColumn with new kinds: long value intact then NULL |
| TestOverflowScanClosedEarlyHoldsNoPins | Pinned 0 after Next and Close of a partial scan over spilled rows; Next after Close returns false |
| (all helpers) | Pinned 0 after every heap call, success or error, after every Next and after Close |
| TestOverflowRandomInsertUpdateDelete | seeded random 2400 ops × 2 seeds, [INTEGER, TEXT, TEXT] with lengths 0..256+3O (edges weighted), including failing Update/Insert (TypeError with a long TEXT: NumPages unchanged, old value kept) and failing Delete; model check every 300 ops |
| TestOverflowConcurrentReaders | 8 goroutines Get + Scan over spilled and forwarded-spilled rows, no writer, under -race |
| TestHeapInsertReusesDeletedSlotOnOnePage (changed) | supersedes: 300-byte TEXT → NumPages == 2 |

## Notes for the implementer

- Every test that expects an error also checks that no overflow page was written (NumPages unchanged). This holds for
  wrong kind/length, too-wide inline part, deleted/missing RIDs, data slots and overflow-page RIDs.
  Validate and resolve the target before allocating anything.
- Insert placement with overflow pages in the file: rows still go on the last *slotted* page with room (Step 12's
  wording), never on a new slotted page while an existing one has room.
- Existing Step 10–12 tests use TEXT ≤ 256 except: TestHeapGetRoundTripsValues (1000-byte TEXT, Get only) and
  TestHeapRandomInsertDeleteMixedRows (TEXT up to 3500 bytes, Get/Scan/failed-Delete NumPages checks, no placement
  checks). Both must keep passing.
