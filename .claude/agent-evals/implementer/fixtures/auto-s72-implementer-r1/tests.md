## Interface

- internal/engine: func OpenReadOnly(dir string, opts Options) (*Engine, error)

Existing API also used: engine.Open/Options{PoolFrames, Hook}/Execute/Close/
Stopped/Table/RowCount/IndexLookup/PoolStats; the step-64/67/69/70 test
helpers (dk*, cr*, bf*, lk*) in package engine_test.

Notes for the implementer:
- Errors pinned by text: `exec error: read-only database`, `exec error: engine
  closed`, and for a held lock the same text Open gives:
  `exec error: database is locked: <dir>`. The needs-recovery error is checked
  as a *dberr.ExecError with prefix `exec error: needs recovery:` and suffix
  `; open it once with lusql` (the reason in between is not checked).
- Dir snapshots compare dir's own mode and mtime, its full entry list, and
  each entry's mode, mtime and bytes. So creating and then deleting anything
  in dir fails, and so does opening `wal` or a heap file for writing in a way
  that touches it. One test chmods dir 0555 and files 0444 (skipped as root).
- Scratch removal: some tests set TMPDIR to a directory of their own and check
  that its entries are the same before OpenReadOnly and after Close (or after
  a failed OpenReadOnly). A scratch directory made somewhere else isn't
  checked, so its location stays unspecified.
- A failed OpenReadOnly (corrupt page, catalog version, corrupt catalog) must
  give the same error as Open: same D-46 kinds, same Error() text.
- Writing statements: the error must be exactly the read-only one, with no
  BindError or TypeError in its chain, even for a missing table or column.
- Not tested on purpose (the spec leaves them open or they would need a
  guess): `.exit;` on a read-only engine; a writing statement on a *closed*
  read-only engine (closed vs read-only); which check comes first when there
  is more than one reason; OpenReadOnly with PoolFrames < 8.

## Tests → acceptance lines

All in internal/engine/readonly_test.go.

| Test | Acceptance line |
|---|---|
| TestReadOnlySameStateAndUnchangedDir | 1: 3 tables, B+ tree and hash indexes, NULLs, 1 MiB TEXT (deleted 1 MiB row too); SELECTs, joins, `.plan`, Table, RowCount, IndexLookup equal the writing engine's at 0, 8 and 9 frames, twice; dir identical while open and after Close, no new file; 7: scratch gone |
| TestReadOnlyNoWritePermission | 1 / D-48 (O_RDONLY, nothing created): works with dir 0555 and files 0444; dir identical |
| TestReadOnlyMissingWalIsFine | 3 / notes (a missing `wal` is fine): opens, same state, no `wal` created |
| TestReadOnlyIgnoresHook | notes (Options.Hook ignored): a failing hook is never called, even for a refused INSERT |
| TestReadOnlySharedLock | 2: two readers (and a third) work at once; Open refused while any reader holds dir; OpenReadOnly refused with Open's locked text while Open holds dir (0 and 8 frames), dir unchanged, holder keeps working; readers see the holder's changes afterwards |
| TestReadOnlyRefusesMissingDir | 3 (error path): missing dir refused, not created; after Open+Close, opens (empty database) |
| TestReadOnlyRefusesNoCatalog | 3 (error path): empty dir, and dir with only notes.txt, refused and unchanged; after Open+Close, opens |
| TestReadOnlyRefusesCatalogTmp | 3 (error path): garbage and empty `catalog.tmp` refused, unchanged; after Open+Close, the fixture state |
| TestReadOnlyRefusesOrphanFiles | 3 (error path): orphan `.heap` (garbage, copy of a real heap) and `.idx` (garbage, empty, another table's index name) refused, unchanged; after Open+Close, the fixture state. Boundary: notes.txt, `.heap.bak` and `.idx.old` are not orphans; they open fine and stay |
| TestReadOnlyRefusesCommittedWal | 3 (error path): stops at dml-committed, first and last dml-applied, dml-flushed for insert/update/delete of 50 rows are refused, unchanged; after Open+Close, the after state. Boundary: a stop at dml-truncated (no committed statement left) opens at once with the after state |
| TestReadOnlyUncommittedWal | 4: stop at dml-appended for each statement: the before state; `wal` and dir identical |
| TestReadOnlyTornWal | 4: a committed log with the last byte cut, the last byte flipped, or cut at half: the before state; `wal` identical |
| TestReadOnlyRefusesWrites | 5 (error path): INSERT, UPDATE, DELETE, CREATE TABLE, DROP TABLE (incl. IF EXISTS), ALTER TABLE, CREATE INDEX: valid ones, and ones naming a missing table or column, a duplicate, or a type mismatch, all return exactly `exec error: read-only database` (not a bind or type error); state and dir unchanged; engine not stopped |
| TestReadOnlyMixedScript | 5: one script mixing SELECT/`.plan` with refused writes; each read equals an engine.New model's result |
| TestReadOnlySmallPoolNoHeapWrites | 6: 8 frames, 100+ page table with no index, scanned twice: exact rows, Evictions > 0, Writes == 0 (no scratch file, so no write at all), RowCount exact, dir identical |
| TestReadOnlySmallPoolWithIndex | 6: same with a B+ tree index in scratch: exact scans, evictions, IndexLookup and range exact; heap files untouched (dir identical while open and after Close) |
| TestReadOnlyClose | 7: Close nil, scratch gone, second Close nil; SELECT, `.plan` (and a SELECT on a missing table), RowCount, IndexLookup, Table return `exec error: engine closed`; dir identical; lock released (Open works) |
| TestReadOnlyBadFilesSameErrorAsOpen | 8 (error path): flipped byte in page 0 of two heaps, heap page version 2, catalog version 2, flipped catalog byte: OpenReadOnly fails with Open's kinds and text, dir identical, no scratch directory left |
| TestReadOnlyConcurrentSelects | 9: 8 goroutines on one read-only engine (16 frames), with index point, hash, range and scan SELECTs, RowCount and IndexLookup: all exact; runs under -race (acceptance command) |

Expected values were checked against a throwaway reference implementation:
all of these tests and the whole engine suite passed under -race. Each of
these hand mutants was caught: scratch dir not removed, LOCK_EX, no orphan
check, no catalog.tmp check, no committed-wal check, scratch left after a
failed open, writes not refused, a bind error before the read-only check,
and a writable pool (OpenPool) in place of the read-only one.
