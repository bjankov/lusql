## Round 1
Files: internal/storage/lru.go (new), internal/storage/pool.go, internal/storage/disk.go
Decisions:
- D-25 – LRU is a container/list of frames (MRU at front) plus a per-page `elem` pointer (the file's page slice is the map). `victim` walks from the back to the first unpinned frame; `evict` writes a dirty page (durable: version+CRC stamped, no fsync; scratch: raw) and drops it. Counters live in `Pool.stats`; `Stats()` and `Resident()` are the Interface.
- Accounting: `Pool.page` (used by Fetch and the internal `read` of Heap.Get/planning) counts a hit and MoveToFront for a resident page, else picks the victim first (so an all-pinned pool fails before anything changes), reads and verifies, evicts, then admits at the front and counts a miss. Allocate takes a frame the same way, no hit/miss. Release only decrements pins (recency untouched). Only files with an OS file (named files of a disk pool) take frames, so CreateFile pages and memory-pool pages are always Resident and never counted.
- All-pinned: `*dberr.ExecError` `pool: <op>: all <frames> frames are pinned`, returned before any state or counter changes.
- IsDirty now uses `lookup` (no read, no recency or counter change); a non-resident page has dirty=false.
- D-27/D-29 force – `writePage` is the one page writer (eviction and FlushFile), counting Writes and setting `poolFile.unsynced`; `writeDirty` writes dirty resident pages and fsyncs only if `unsynced`, then clears it. Scratch FlushFile still writes nothing (Step 56).
- D-24 – `load` returns the bytes and switches on FileKind: durable pages are CRC- then version-checked on every read from disk; scratch pages are read raw.
- DropFile removes the file's frames from the LRU list.
Untested internals:
- internal/storage/lru.go: evict – a failed WriteAt during eviction returns the error and leaves the victim resident and dirty (no test injects I/O errors).
- internal/storage/pool.go: page – when load fails (checksum, I/O), no miss is counted and no victim is evicted; tests check the error but not Stats on that path.
- internal/storage/disk.go: load – the `default` FileKind branch (and writePage's) is unreachable; a scratch page read past EOF (only possible if a scratch file was FlushFile'd, which clears dirty without writing, and then the page was evicted clean) returns an os read error. See the test-writer's note in tests.md: Step 58 should decide scratch FlushFile semantics.
- internal/storage/disk.go: writeDirty – a failed Sync leaves `unsynced` true and the pages' dirty flags set.
- internal/storage/lru.go: Resident – unknown file or out-of-range page returns false; also after Close it still answers from the file table.
