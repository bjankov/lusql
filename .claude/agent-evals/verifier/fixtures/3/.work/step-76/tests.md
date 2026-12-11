## Interface

- (no new exported names)

The tests drive the built binary only (`go build -o … .` of cmd/lusql-mcp, plus
`../lusql` to write and recover data dirs). Existing APIs used for setup:
`engine.New`, `engine.Open(dir, engine.Options{Hook: …})`, `Engine.Execute`,
`Engine.Stopped`, `Engine.Close`, `Result.Plan`, `cli.Run`, `wal.Committed(path)`.

File: `cmd/lusql-mcp/main_test.go` (package `main_test`).

## How outcomes are checked

- Every stdout line goes through `parseResponse`: exactly one JSON object per
  line, members only jsonrpc/id/result/error, jsonrpc "2.0", an id, exactly one
  of result/error (acceptance 8). The checks run on every line in every session.
- Tool results: resultType complete, one text item whose text is the
  structuredContent JSON, isError present. Exact results are compared as decoded JSON.
- Log lines (acceptance 8; format unspecified beyond tool, outcome, ms): a line
  matches if its word tokens include the tool name and the outcome (`ok` or the
  class) and it holds a digit. In clean sessions stderr must hold exactly one
  line per call that reached a tool. The timeout call must log `timeout` and the
  cancelled call `cancelled` (the Phase 8 rule: decided by errors.Is on the
  call's context error before the D-46 kind).
- Usage text is unspecified: only "stderr not empty", exit 2, stdout empty.

## Tests → acceptance lines

| Test | Acceptance |
|---|---|
| TestClientsBothVersions (modern 2026-07-28 / legacy 2025-11-25 subtests) | 1: dir written by `lusql -data`; discover or initialize; tools/list has exactly the 3 tools (readOnlyHint); exact list_tables, describe_table, two queries (point, ORDER BY), `.plan` (against a reference engine.New), describe of a missing table → bind; exit 0 within 1 s after stdin closes; 8: one log line per call |
| TestEOFAtStartExitsZero | 1 (EOF → exit 0, nothing on stdout, no log lines) |
| TestUsageErrors | 2: no args, missing -data, `-data` with no value, unknown flags, -timeout 50ms/99ms/60001ms/61s/0/-1s/junk, -max-rows 0/100001/-1/x, -max-bytes 1023/16777217/0, extra args → exit 2, usage on stderr, stdout empty even though a request was piped in; -data not created |
| TestFlagsAccepted | 2: -timeout 100ms and 60s, -max-rows 1 and 100000, -max-bytes 1024 and 16777216, all combined → serves (one discover response), exit 0; notes: -data not checked or created at start |
| TestRowLimitFlags | 2 and notes: -max-rows reaches the query tool; default 1000 (1001 rows → 1000, truncated), 1, 1000, 1001, 100000 |
| TestByteLimitFlags | 2 and notes: -max-bytes reaches the tool; 1024, 1207/1208 (2 × 604-byte rows), default 1048576 (523 of 600 × 2004-byte rows), 16777216 |
| TestDefaultTimeout | notes: the default -timeout is 5 s (the cross join times out at ≥4.9 s); log line says timeout |
| TestLockOnlyDuringCall | 3: after calls, every file of DIR is byte-identical and no file was added; `lusql -data DIR` opens it and answers while the binary runs; later calls leave DIR untouched |
| TestLockedWhileLusqlRuns | 4: `lusql -data DIR -i` answers one statement; query, list_tables and describe_table → class locked; after lusql exits the same query succeeds exactly |
| TestNeedsRecovery | 5: an engine.Open whose Hook stops at dml-committed leaves wal with 1 committed statement (checked with wal.Committed); calls → needs_recovery; DIR byte-identical; after `lusql -data DIR` the query returns the replayed row |
| TestDataCreatedLater | notes ("the directory may be created later"): missing dir → needs_recovery and it stays missing; after lusql creates it, list_tables is exact |
| TestHostileSession | 6: in one session with -timeout 200ms: invalid JSON → -32700 id null; 2 MiB line → -32600 id null; batch → -32600 id null; unknown method → -32601; unknown tool → -32602; `SELECT * FROM t; DROP TABLE t` → not_allowed; `{"sql": 5}` → invalid_arguments; cross join → timeout; a ping after each line-level error; final list_tables equals the first; t's rows unchanged; DIR byte-identical; 8: log lines for every call that reached a tool |
| TestCancelledCall | 7: cross join cancelled by notifications/cancelled 100 ms in; the next call is answered within 1 s with its own id; no response ever comes for the cancelled id (checked through EOF); 8: log lines (cancelled, ok, ok) |

Error paths: TestUsageErrors, TestHostileSession, TestLockedWhileLusqlRuns,
TestNeedsRecovery, TestDataCreatedLater.

## Notes

- All tests were checked against a rough throwaway reference implementation
  (all pass, about 8 s total with -race). The reference copy is still in
  `.work/step-76/scratch/`: the sandbox refused the `rm -r` that would have
  deleted it. It is gitignored and nothing builds from it.
- Without ORDER BY, a query returns at most one row or only its row count is checked (D-45).
- The cross join (3 × 300 rows, `WHERE a.x = -1`) runs past 5 s, so the
  timeout and cancel tests can't finish by accident.
