## Interface

- internal/engine: type Limits struct { MaxRows int }
- internal/engine: func (e *Engine) ExecuteContext(ctx context.Context, sql string, lim Limits) []Result
- internal/engine: type Result struct { ...; Truncated bool } (new field)
- internal/engine: func (e *Engine) Tables() ([]catalog.Table, error)
- internal/engine: func (e *Engine) Indexes(table string) ([]catalog.Index, error)

Existing API also used: engine.New, engine.Open, engine.OpenReadOnly, Options{Hook},
Execute, Close, Stopped, Table, RowCount, IndexLookup; wal.Committed;
catalog.Table/Column/Index/IndexHash/IndexBTree; dberr kinds.

All tests are in `internal/engine/context_test.go` (package engine_test, helper prefix `cx`).

## What the tests assume (from the step text)

- The cancelled error: `errors.As(err, *dberr.ExecError)`, `err.Error() == "exec error: cancelled"`,
  and `errors.Is(err, context.Canceled)` / `context.DeadlineExceeded` as appropriate.
- A statement Execute would refuse (parse, bind, type, Closed, stopped, read-only) returns
  the same kind and text as Execute gives for it on an engine in the same state, and does
  not wrap a context error. Statement 10 of the script test (`INSERT INTO u`) is a bind
  error because the `CREATE TABLE u` before it was cancelled and never ran (D-13 binding
  against the catalog as earlier statements left it).
- "Empty slice" for Tables/Indexes is checked as non-nil with length 0 (the step contrasts
  "an empty slice and nil").
- MaxRows < 0: only "one Result with a *dberr.ExecError"; its text and Tag are not pinned.
- Truncated SELECT's Count is not checked (only Rows and Truncated).
- Not tested (unspecified): how many rows are read after ctx is done, beyond 1 s; how
  Truncated is computed.
- DDL as the *first* statement under an already-cancelled ctx is not tested (the notes'
  mechanism doesn't cover it); DDL *after* a cancelled statement is (notes: "every later
  statement of the script that would run returns the same error without running").

## Test → acceptance line

1. Background + Limits{} equals Execute on every Phase 4–6 golden script
   - TestExecuteContextBackgroundEqualsExecuteOnGoldenScripts (all `internal/cli/testdata/*.sql`, two fresh engines; Tag, Columns, Rows, Count, Plan, error kind+text, Truncated false)
   - TestExecuteContextBackgroundEqualsExecuteOnDisk (indexes.sql on two disk engines)
2. 3-way cross join, 50 ms deadline → within 1 s, cancelled + DeadlineExceeded; cancelled ctx → Canceled; next statement normal
   - TestExecuteContextDeadlineStopsCrossJoin (`SELECT * … JOIN … ON 1 = 1` ×2)
   - TestExecuteContextDeadlineStopsCrossJoinReturningNoRows (same join with a WHERE no row passes, so only leaf checks can stop it)
   - TestExecuteContextCancelStopsCrossJoin (cancel after 50 ms, both variants)
   - TestExecuteContextCancelStopsIndexSeekJoin (BTREE and HASH: inner tables reached only by index seeks — notes' "index seek" leaf)
3. Already-cancelled ctx: every statement that would run → cancelled; parse/bind errors as such; nothing changes; Closed → engine closed
   - TestExecuteContextAlreadyCancelledEachStatement (INSERT ×2, UPDATE ×2, DELETE ×2, SELECT seq/hash index/btree range/join, each alone; rows, indexes and RowCount unchanged) — also silent-correctness: index/table sync
   - TestExecuteContextAlreadyCancelledScript (mixed script incl. parse, bind, type errors; later live SELECT sees old rows)
   - TestExecuteContextLaterStatementsAfterCancelDoNotRun (cancel during statement 1; later INSERT and CREATE TABLE return the same error and don't run; bind error still a bind error)
   - TestExecuteContextClosedEngineBeforeCancel (error path: `exec error: engine closed` for every statement, cancelled or live ctx)
   - TestExecuteContextStoppedEngineBeforeCancel (notes: stopped error first)
   - TestExecuteContextReadOnlyBeforeCancel (notes: read-only error first; SELECT cancelled)
4. UPDATE over 20000 rows on disk cancelled by Hook at dml-appended
   - TestExecuteContextUpdateCancelledAtAppended (cancelled error; later INSERT in script cancelled; Stopped nil; wal.Committed == 0; rows, RowCount and B+ tree index unchanged; next UPDATE runs; after Close+reopen only the second UPDATE is on disk) — D-09 partial mutation, catalog/disk desync
   - TestExecuteContextInsertDeleteCancelledAtAppended (notes: INSERT, DELETE, UPDATE on a small table; hash index unchanged; next INSERT runs; reopen)
   - TestExecuteContextCancelledAfterCommitCompletes (notes/D-49: cancelled at dml-committed → completes, Err nil, Count 2, persisted)
5. MaxRows N with N−1, N, N+1 rows, N = 1 and 1000, first N in ORDER BY order
   - TestMaxRowsAtTheLimit (ASC and DESC, data inserted scrambled)
   - TestMaxRowsWithoutOrderBy (counts only, distinct rows; 1000/1001/1002/1 against 1001 rows)
   - TestMaxRowsPerStatement (Truncated per SELECT in one script)
   - TestMaxRowsOnJoin (cap after ORDER BY over a join)
6. MaxRows 0 → no cap (5000 rows); MaxRows −1 → exactly one ExecError Result, nothing runs
   - TestMaxRowsZeroMeansNoCap
   - TestMaxRowsNegativeRunsNothing (error path: −1, MinInt, −2; SELECT first, parse error, bind error, empty script, cancelled ctx, DDL — "checked before anything")
   - TestMaxRowsNegativeOnClosedEngine
7. MaxRows doesn't affect `.plan`, INSERT, SELECT of 3 rows with MaxRows 5
   - TestMaxRowsLeavesOtherStatementsAlone (multi-line join plan with MaxRows 1; INSERT/UPDATE/DELETE counts of 3 with MaxRows 1; 3-row SELECT with MaxRows 5 and 3 → Truncated false)
8. Tables: b, A, c → A, b, c with columns; empty engine → empty slice, nil
   - TestTablesSortedWithColumns, TestTablesEmptyEngine, TestTablesFollowsCatalog (drop, ALTER, mixed case), TestTablesAfterReopen
9. Indexes: hash + B+ tree sorted by name; none → empty slice; missing → BindError
   - TestIndexesSortedByName (creation order ≠ name order ≠ reverse; other table's index excluded)
   - TestIndexesNoneAndMissing (error path: missing table and an index name → BindError equal to Table's; recreated table has none)
10. Tables/Indexes on a Closed engine → `exec error: engine closed`
   - TestTablesIndexesClosedEngine (error path)
   - TestTablesIndexesStoppedEngine (notes: stopped error as Table gives)
   - TestTablesIndexesConcurrentWithStatements (D-41, under -race)

## Checked against a throwaway reference

A rough implementation in `.work/step-73/scratch` passed every new test (and the existing
engine suite without -race); removing the index-scan ctx check or the post-append check
made the seek-join, already-cancelled and dml-appended tests fail. Scratch removed.
