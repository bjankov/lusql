## Interface

- internal/wal: unchanged (NewMem, Open, and the Log methods as today)

## Tests

File: `internal/wal/state_names_test.go` (package `wal_test`). Every test runs
twice through `flBoth`: subtest `mem` (wal.NewMem) and subtest `file`
(wal.Open on a fresh temp path). So every test also covers **acceptance 4**
(file log messages equal memory log messages).

The step fixes the message text, so `snRefused` checks `errors.As` to
`*dberr.ExecError` and then compares `e.Msg` exactly (without the
`exec error: ` prefix that `Error()` adds).

| Test | Acceptance line |
|---|---|
| TestStateNameAppendOnCommitted | 1: Append on committed → `wal: Append not allowed in state committed` |
| TestStateNameCommitOnCommitted | 1: Commit on committed → `wal: Commit not allowed in state committed` |
| TestStateNameDiscardOnCommitted | 1: Discard on committed → `wal: Discard not allowed in state committed` |
| TestStateNameCommittedOnNewIdle | 2: Committed on a new (idle) log → `... in state idle` |
| TestStateNameCommittedOnIdleAfterTruncate | 2: Committed on idle after Truncate → `... in state idle` |
| TestStateNameCommittedOnOpen | 2: Committed on open → `... in state open` |
| TestStateNameTruncateOnOpen | 3: Truncate on open → `wal: Truncate not allowed in state open` |
| TestStateNameRefusalsKeepCommitted | 5: after each refused Append/Commit/Discard the log is still committed (records read back, next refusal still names `committed`); Truncate then succeeds and the log is idle |
| TestStateNameTruncateAfterRefusedAppend | 5: Truncate after a refused Append on a committed log succeeds |
| TestStateNameCommitAfterRefusedTruncate | 5: Commit after a refused Truncate (and refused Committed) on an open log succeeds, with exactly the appended records; a second Truncate still names `open` |
| TestStateNameRefusedCommittedKeepsIdle | 5: a refused Committed on idle leaves it idle (same refusal again; Append+Commit then work) |

Every test is an error-path test. Not tested: String for values outside the
three states (`unspecified:`), `closedErr` and `unhandled state` defaults
(unreachable through the exported API).

## Verification

- On HEAD: all 11 new tests fail (messages say `state 2` etc.); other packages pass.
- On a throwaway reference (String method + `%v` in refuse):
  `go test -race -count=1 ./internal/wal` passes; scratch removed.
