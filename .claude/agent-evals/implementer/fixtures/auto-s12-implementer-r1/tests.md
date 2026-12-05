## Interface

- internal/storage: func (h *Heap) Update(cols []value.Kind, rid RID, row []value.Value) error
- internal/storage: func (h *Heap) Locate(rid RID) (RID, error)

Existing API the tests also use: storage.{NewMemPool, NewHeap, RID, PageID,
SlotID, PageSize, MaxCellSize, MaxRowSize, EncodeRow, DecodeRow,
LoadSlottedPage}, SlottedPage.{Get, Update, SlotCount}, Heap.{Insert, Get,
Delete, Scan, File}, HeapCursor.{Next, Close}, Pool.{Fetch, NumPages, Pinned,
IsDirty, FlushFile}, Handle.{Data, Release}, dberr.{ExecError, TypeError}.
Helpers come from heap_test.go and heap_delete_test.go (same package
storage_test).

## Notes for the implementer

- "Fits on its home page" is measured the way the step says: the largest n
  that `SlottedPage.Update` accepts for the row's slot, on a copy of the page's
  bytes (`updMaxInPlace`). For a forwarded row that slot holds the stub, so the
  stub's bytes count.
- `TestHeapUpdateNullTextRowGrowsOnPackedPage` packs page 0 with rows whose
  slot-plus-cell size gives many different leftover byte counts (all-NULL rows,
  texts of 0–12 bytes, 100 bytes). In some of them the page has fewer than
  `stub size - 3` free bytes, so a 3-byte row's slot must still be able to take
  a stub there. Only rows of at least 16 bytes are required to be stored as
  exactly EncodeRow's bytes, so how you guarantee this is your choice.
- Placement of forwarded data is checked against a twin heap: same history,
  then `Insert` of the new row. Every placement case has wide margins, so the
  stub/moved-cell framing (at most 16 bytes) never decides the outcome.
- The stub and moved-row cells are checked only for what the step's note fixes:
  the first two bytes are a column count of 0, at least 9 bytes in total, and the
  stub and moved-row tag bytes differ. Tag values and the RID byte layout are free.
- Deliberately untested (the spec leaves it open): an Update with a row *equal
  to* (or larger than) the stored one, on a forwarded row whose home page has
  since gained room. Line 2 says Locate stays unchanged, and the
  return-home line says a row that fits at home returns home. Every test keeps
  such a home page packed, and the random test checks only values, Scan and
  slot counts, never Locate after an update.

## Round-0 check

No reference implementation was run: making a scratch copy of the repo outside
the test files was denied in this session. Instead, each placement and
capacity premise was worked out by hand (a 115-byte row plus its slot entry
takes 119 bytes, so a packed page holds 34 rows with 18 bytes left), and each
test checks its own premises at run time with `t.Fatalf("test bug: ...")`. If
one of those fires, the test is wrong, not the code: report it in
questions.md, and don't work around it.

## Tests (internal/storage/heap_update_test.go) → acceptance lines

Every Update/Locate/Get/Delete/Next/Close goes through a helper that checks
`Pool.Pinned() == 0` afterwards, on success and on error (`updUpdate`,
`updLocate`, `updLocateFails`, `heapGet`, `heapGetFails`, `heapDelete`,
`heapDeleteFails`, `heapScanAll`, and inline checks after failing calls). So
every test also covers **"Pinned SHALL be 0 after any Update, Locate, Get,
Delete, Next or Close"**. Most tests end with `check`: Get of every live row and the full
Scan match the model (ascending home RID), and the live-slot count equals the live
rows plus the forwarded rows.

| Test | Acceptance line |
|---|---|
| TestHeapUpdateInPlaceSameSmallerLarger | same / smaller / larger-that-fits / 16-byte image at the first, middle and last slot: Get new values, Locate == rid, NumPages unchanged, other rows keep RID+values; cell == EncodeRow |
| TestHeapUpdateInPlaceOnPackedPage | same line on a packed page: shrinking stays home; growing into space that neighbours freed by shrinking (only fits if the page compacts) stays home, NumPages 1 |
| TestHeapUpdateEqualRowChangesNothing | equal row → Get, Locate, NumPages unchanged (unforwarded rows, and a forwarded row whose home stays packed) |
| TestHeapLocateUnforwardedReturnsOwnRID | unforwarded → Locate returns own RID (every row over 3 pages) |
| TestHeapLocateOnEmptyHeapFails | Locate page >= NumPages (NumPages 0) → *ExecError |
| TestHeapLocateErrors | Locate of a deleted RID, a forwarded row's data slot, page NumPages / NumPages+1 / MaxUint32, slot count / count+1 / MaxUint16 on every page → *ExecError; the last slot is still valid (boundary) |
| TestHeapUnforwardedCellIsEncodeRow | unforwarded row ≥ 16 bytes (16, 17, 22, 115, 271, MaxRowSize-1, MaxRowSize): raw cell (Fetch + LoadSlottedPage + SlottedPage.Get) == EncodeRow, after Insert and after in-place Update |
| TestHeapUpdateHomeBoundary | packed home page, 16- and 115-byte rows at the first/middle/last slot: size max-1 and max (max = what SlottedPage.Update accepts on a copy of the page) stay home with cell == EncodeRow; max+1 is forwarded to another page, and Get returns the new values (L1) |
| TestHeapUpdateToMaxRowSizeOnPackedPage | packed page (INTEGER+BOOLEAN schema): update to exactly MaxRowSize (and MaxRowSize-1) succeeds, is forwarded, Get returns it; updating it again at MaxRowSize size still works |
| TestHeapUpdateNullTextRowGrowsOnPackedPage | 3-byte [TEXT NULL] row on a page packed many ways (target slot 0 and 5) → 200-byte text: succeeds, Get, the other rows keep RID+values; then back to NULL |
| TestHeapForwardPlacementFollowsInsertRule | forwarded data goes where Insert would put the row (twin heap): an earlier page with freed slots and room, its first freed slot, the lowest of two pages with room, a later page with room, a freed slot too small (→ last page), no deletes (→ last page); NumPages unchanged |
| TestHeapForwardToNewPageWhenNoRoom | no page has room → NumPages grows by exactly 1 and Locate(rid).Page is the new page |
| TestHeapScanForwardedRowsAtHomeRID | Scan with rows forwarded to earlier and later pages: each exactly once, at its home RID, never a data-slot RID, ascending home-RID order |
| TestHeapDataSlotRIDRejected | Get / Update (small and large row) / Delete / Locate of a data-slot RID → *ExecError; Get(home) unchanged |
| TestHeapForwardedRowMovesToNewDataSlot | forwarded row outgrows its data page and doesn't fit home → new data slot on the last page with room, Locate(home) = new slot, previous data slot reads deleted (and Locate of it fails), Get newest; slot count shows no orphan or leaked stub |
| TestHeapForwardedRowReturnsHome | forwarded row updated to max-1 / max of the home slot (the stub's space counting) → Locate == rid, old data slot reads deleted, home cell == EncodeRow, Get; the home RID keeps working after it grows and shrinks again. max+1 → stays on its data page (Locate unchanged). Home freed by deletes → returns home |
| TestHeapForwardedRowStaysOnDataPage | doesn't fit home, fits the current data page (grow and shrink) → Locate unchanged, Get new values |
| TestHeapDeleteForwardedRow | delete a forwarded row (data on an existing page / a new page): Get(home) *ExecError, Scan omits it, home and data slots both read deleted, Locate(home) and a second Delete fail |
| TestHeapForwardCellsDoNotDecode | raw stub and moved-row cells → DecodeRow *ExecError (with the row's cols and with longer cols); column count 0, tag bytes differ (cell format note) |
| TestHeapFailedUpdateChangesNothing | partial mutation on error: wrong kind (*TypeError), too few/many values, MaxRowSize+1 (*ExecError), on unforwarded and forwarded targets on two pages; deleted RID, deleted formerly-forwarded RID, page NumPages / NumPages+1 / MaxUint32, slot count on pages 0/1/2, slot MaxUint16 (small and large row) → *ExecError. Afterwards Get and Locate of every row, Scan, NumPages and the live-slot count are unchanged, and the next Inserts (115 B, 271 B, MaxRowSize) get the same RIDs as a twin heap that never made the failed call |
| TestHeapUpdateAfterAlterAddColumn | after AddColumn(c BOOLEAN): updates with three values and the new kinds (in place, shrinking, and forwarded) → Get with the new kinds returns all three at the same RID; Get with the old kinds → *ExecError; the other old rows still pad with NULL |
| TestHeapUpdateAfterFlushDirtiesPages | after FlushFile: an in-place Update dirties the row's page (pages 0/1/2); a forwarding Update dirties the home page and the data page (data on a later page and on an earlier page), checked before any other call touches them |
| TestHeapRandomInsertUpdateDelete | 3 seeds × 3000 ops: inserts, updates (encoded sizes 3..MaxRowSize including the edges 3, 4, 15, 16, 17, MaxRowSize-1 and MaxRowSize; TEXT ≤ 256; rows stored with a prefix of the columns, read back padded, D-18), deletes, and failing calls (MaxRowSize+1, wrong kind, wrong length, page >= NumPages, slot >= count, data-slot or deleted RID through Update/Delete/Locate). Every 250 ops and at the end: Get of every live RID == model, Get of deleted RIDs fails, Scan == model in ascending RID order, live slots == live rows + forwarded rows, Locate targets distinct and never another row's home. Checks that the run is strong enough (≥500 inserts and updates, ≥200 deletes and failures, some rows forwarded) |
| TestHeapConcurrentReadersWithForwardedRows | 8 goroutines × 20 rounds of Get + Locate on every row and a full Scan, over a heap with forwarded rows, no writer: every result equals the stored rows (the acceptance command runs it with -race) |

## Round-0 status

`go test ./...`: internal/storage fails to compile only because
`(*Heap).Update` and `(*Heap).Locate` are missing (checked with
`go test -c -gcflags=-e`: no other errors). catalog, dberr, engine and value
pass. gofmt is clean.

## Mutation round 1

| Test | Acceptance line | Catches |
|---|---|---|
| TestHeapUpdateOnExactlyFullPage | page 0 filled with **zero** free bytes (32 rows grown in place from 115 to 123 bytes; the last growth is exactly the largest size SlottedPage.Update accepts, so it stays home per the home-boundary line). Then equal and same-size updates at slots 0/15/31 stay home (Locate == rid, NumPages 1, cell == EncodeRow), per the in-place and equal-row lines. Then every row is deleted and 32 same-size rows are inserted: all on page 0, NumPages 1 (Step 11: "every row of a full page deleted → same number of same-size inserts SHALL NOT allocate a page") | heap_update.go:74 `s <= SlotCount` (reads the lowest cell's bytes as a phantom directory entry on a page with no free bytes, so an equal update gets forwarded); heap_update.go:88 `need < slack` (the 32nd refill insert, which fills the page exactly, goes to a new page) |

Both mutants were applied by hand and each one makes this test fail; the unmutated code passes. No equivalence claims.
