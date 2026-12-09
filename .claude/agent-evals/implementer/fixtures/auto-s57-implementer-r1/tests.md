## Interface

- internal/storage: type PoolStats struct { Hits, Misses, Evictions, Writes uint64 }
- internal/storage: func (p *Pool) Stats() PoolStats
- internal/storage: func (p *Pool) Resident(f FileID, id PageID) bool

(Copied verbatim from the step's `interface:`. Tests also use the existing
API: OpenPool, CreateNamed, OpenNamed, Close, CreateFile, Allocate, Fetch,
Handle.Release/Data/ID, Pinned, IsDirty, NumPages, FlushFile, DropFile,
NewMemPool, NewHeap, OpenHeap, Heap.Insert/Update/Delete/Get/Scan/File.)

## Tests

All in `internal/storage/lru_test.go` (package `storage_test`). It reuses
the Step 56 `dk*` helpers from `disk_test.go`; every helper that wraps a
call checks Pinned() == 0 afterwards (acceptance 10, first half).

Stats are compared as a whole struct (`PoolStats{...}`), so a wrong hit,
miss, eviction or write count fails. Fetch+Release dirties a page (D-26,
ReleaseClean is out of scope), so evicting a page that was fetched and
released counts a write.

| Test | Acceptance line |
|---|---|
| TestLRUNewPoolStatsZero | 1 (counters start at zero) |
| TestLRUFetchOrderAndCounters | 1: 8 misses for pages 0–7; a hit on page 0; page 8 misses and evicts page 1 (Resident false for 1, true for 0 and 2–8); page 9 evicts page 2; an evicted page reads back exact |
| TestLRUReleaseKeepsRecency | notes: Release doesn't change recency (page released last is still evicted first) |
| TestLRUSkipsPinnedPages | notes: the least recently used *unpinned* page is evicted; a pinned page keeps its bytes |
| TestLRUAllocateEvictsFirstPage | 2: 9th Allocate evicts page 0 (Evictions 1, Writes 1, no hit/miss); page 0 is on disk stamped with version and CRC; IsDirty of a non-resident page is false; Fetch of page 0 is a miss with its bytes as written |
| TestLRUAllocatedPageIsMostRecent | notes: Allocate makes the new page most recently used and counts no hit or miss |
| TestLRUThousandPagesDurable | 3: 1000 distinct pages through 8 frames read back exact (two passes), at most 8 Resident; after FlushFile, Close, reopen every page exact |
| TestLRUThousandPagesScratch | 3: scratch file: every page reads back exact (no header stamped, no CRC check), at most 8 Resident |
| TestLRUScratchEvictionWritesFile | notes: a dirty scratch page is written to its scratch file on eviction (Writes + 1) and reads back raw |
| TestLRUGetOfCleanPagesWritesNothing | 4: flushed heap (~590 pages incl. two 1 MiB values) read only through Get on 8 frames: Writes unchanged, evictions and misses happen, no page dirty |
| TestLRUGetCountsAndRecency | notes: an internal read (Heap.Get) of a resident page is a hit and makes it most recently used; of a non-resident page a miss with one eviction |
| TestLRUAllFramesPinned | 5: with 8 frames pinned, Fetch of a non-resident page, Allocate (same file and another file) and Heap.Get of a non-resident page return *dberr.ExecError holding `all 8 frames are pinned`; Stats, Resident, NumPages, Pinned unchanged; Fetch of a resident page works and counts a hit; after one Release the failed Fetch succeeds by evicting that page. Error path. |
| TestLRUAllFramesPinnedByAllocate | 5: frames pinned through Allocate on a 16-frame pool → `all 16 frames are pinned`, nothing changes; a CreateFile page needs no frame; the retried Allocate evicts |
| TestLRUCorruptionDetectedAfterEviction | 6: a page evicted, then changed on disk → next Fetch returns *dberr.ExecError with file name and `checksum mismatch`; other pages still read. Error path. |
| TestLRUCorruptionOfEvictedWrittenPage | 6: the same for a page the pool itself wrote on eviction (CRC byte changed) |
| TestLRURandomHeapAgainstModel | 7: seeded 3000 inserts/updates/deletes (including inserts of, updates to and from, and deletes of 1 MiB TEXT) on an 8-frame durable heap; Get of the touched row and a random row after every op, Scan + Get of every row every 250 ops; at most 8 Resident after each op; Evictions > 0; after FlushFile, Close, reopen on 8 frames, Scan matches the model |
| TestLRUFlushWritesDirtyResidentPages | 8: FlushFile after evictions grows Writes by exactly the dirty resident pages of that file (8, then 2, then 0); IsDirty false for every page of the file afterwards; other files' dirty pages untouched; evicting clean pages writes nothing; all data survives a reopen |
| TestLRUCreateFileHeapStaysResident | 9: NewHeap (CreateFile) heap of 100 pages beside a durable heap on 8 frames: every memory page Resident and readable, the durable heap holds exactly 8 resident pages (memory pages take no frame), evictions happen; with all 8 frames pinned by durable pages the memory heap still inserts and reads |
| TestLRUDiskPoolCreateFilePagesResident | 9 / notes: CreateFile pages on a disk pool are always Resident, never counted |
| TestLRUMemPoolResident | notes: on a memory pool Resident is true for every page (counters not asserted: unspecified) |
| TestLRUDropFileFreesFrames | Step 56 DropFile + bounded pool: after dropping a file holding all 8 frames (dirty pages), a new file can allocate and read pages, and the dropped file stays gone |
| TestLRUConcurrentGetAndScan | 10: 8 goroutines Get and Scan a 500-page durable heap on 16 frames under -race; every result exact; Pinned 0; at most 16 Resident |
| (all tests) | 10: Pinned 0 after every call, success or error (dk* helpers, dkFetchFails) |

## Not tested (and why)

- Fsync after eviction writes, and that evictions don't fsync: not observable
  black-box.
- Which frames hold which pages beyond LRU order, and the order of writes and
  fsyncs inside FlushFile: the step's `unspecified:` bullets 1 and 2.
- Counters on a memory pool (unspecified by the notes).
- Whether FlushFile on a scratch file counts Writes: the notes' Writes rule
  is ambiguous for scratch files, and Step 56 says scratch FlushFile writes
  nothing, so no test depends on it.

## Note for the planner (not blocking this step)

Step 56 has FlushFile on a scratch file clear the dirty flags without
writing, and this step drops clean pages on eviction. Together, a scratch
page that is flushed and then evicted is lost (never written to its file).
No acceptance line here exercises that, and no test does, but Step 58
(indexes on scratch files) should say whether FlushFile ever runs on a
scratch file, or whether scratch FlushFile should keep pages dirty.

## Checked against a throwaway reference

A rough LRU (container/list) was written in a scratch copy; all 22 tests
passed under `go test -race` (slowest: random model 10.6 s, clean-Get 3.8 s),
and two deliberate bugs (FlushFile writing clean pages; Release refreshing
recency) each failed at least one test. The scratch copy was deleted.
