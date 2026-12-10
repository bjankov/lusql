## Interface

- (no new exported names)

The tests use only existing API: `engine.Open(dir, engine.Options{PoolFrames, Hook})`,
`(*Engine).Execute`, `Close`, `Stopped`, `Table`, `RowCount`, `IndexLookup`,
`engine.New()`, and (to plant a valid `catalog.tmp`) `catalog.New`,
`(*Catalog).CreateTable`, `(*Catalog).Encode`.

Crash point names used (Step 66 notes): `ddl-file-created`, `catalog-written`,
`catalog-renamed`, `catalog-synced`, `file-dropped`.

## Tests → acceptance lines

All in `internal/engine/ddlcrash_test.go` (package `engine_test`). Helpers from
Step 64/65 tests are reused (`crHook`, `crOpen`, `crAbandon`, `dkSnapshot`, ...).
Every stop test also checks Step 65's stop rules: the statement's
`*dberr.ExecError` wraps the hook error (`errors.Is`), the calls up to the stop
are exactly the expected prefix, `Stopped()` finds the error, and a later SELECT
returns `exec error: engine stopped: an earlier write failed`.

| Test | Acceptance line |
|---|---|
| `TestDDLHookPointsWithNilHook` (frames 8 and 0) | AC1: CREATE TABLE / CREATE INDEX (hash, btree) call the four points; ALTER the three catalog points; DROP TABLE of a table with 0 indexes → 3 + 1×`file-dropped`, with 2 indexes → 3 + 3×`file-dropped`. Failing DDL before the first file op (duplicate table in any case, duplicate column, unknown type, duplicate index name, unknown column/table, ALTER unknown table / duplicate column / unknown type, DROP unknown table) calls **no** point, leaves files and catalog bytes unchanged, engine keeps running. Results equal engine.New. DML points unchanged. |
| `TestDDLStopCreateTable` (each of 4 points) | AC2: on disk at the stop `x.heap` exists and `catalog.tmp` only at `catalog-written`; after Open, at points 1–2: no table, no `x.heap`, exact file set, name reusable; at 3–4: empty table, accepts INSERT, survives another reopen. |
| `TestDDLStopCreateIndex` (hash on k, B+ tree on s, 2000 rows, each of 4 points) | AC3: at points 1–2 no index (IndexLookup fails, `.plan` doesn't name it), no `.idx` file, name reusable; at 3–4 the index exists, `.plan` names it, IndexLookup over every key returns exactly the model's rows and 2000 in total; maintained by a later INSERT. |
| `TestDDLStopDropTable` (table with 2 indexes, each of 6 points) | AC4: at `catalog-written` the table with rows and indexes; at `catalog-renamed`, `catalog-synced`, each `file-dropped`: no table, none of its files; other table untouched. Also pins on-disk order at each `file-dropped`: heap first, then index files in creation order (t_k created before t_id). |
| `TestDDLStopAlterTable` (each of 3 points) | AC5: at `catalog-written` old 3 columns; at `catalog-renamed`/`catalog-synced` 4 columns, new column NULL in old rows; INSERT behaves as the model. |
| `TestOpenDeletesCatalogTmpAndOrphans` (catalog.tmp valid / garbage / empty) | AC6: `catalog.tmp`, `zz.heap` (a real heap copy) and `t.zz.idx` deleted; `notes.txt` kept byte for byte; also other non-`.heap`/`.idx` files kept (`x.heap.bak`, `readme.idx.txt`, `heap`) — the step's "Other files in the directory are left alone"; referenced files and data kept; a later CREATE TABLE zz is empty. |
| `TestDDLCatalogReplaceFailureStops` (CREATE TABLE, CREATE INDEX) | AC7 (and error path): non-empty dir `catalog.tmp` made after Open → `*dberr.ExecError` whose text names `catalog.tmp` (the part not left unspecified), hook reached only `ddl-file-created`, engine stopped (SELECT and INSERT give the stopped error); after removing the dir, Open gives the before state and exact file set (no orphan). |
| `TestDDLStopRandomRuns` (seed 66, 200 statements, PoolFrames 8) | AC8: 20 stops alternating DDL and DML (10 each) at a random point; after each reopen the state equals the engine.New model (stopped DDL included iff the point was `catalog-renamed` or later; DML iff `dml-committed` or later) and the directory holds exactly `catalog`, `wal` and the model's tables' heaps and indexes' files. |

## Notes for the implementer

- AC7 is tested only with CREATE TABLE and CREATE INDEX: there the catalog
  write fails after the DDL's new file was created, so "the engine SHALL be
  stopped" and the step's "from the first successful file operation on" rule
  agree. For ALTER / DROP TABLE (where writing `catalog.tmp` is the first file
  operation) no test pins whether the engine stops.
- A CREATE INDEX whose fill fails (key over MaxKeySize) keeps the engine
  running (Step 64's `TestOpenCreateBTreeIndexKeyTooLarge`); no new test
  touches which points it calls.
- Which points `DROP TABLE IF EXISTS` of a missing table calls is not tested.
- The order "replay, then delete orphans" is not observable through the API
  and is not tested.
