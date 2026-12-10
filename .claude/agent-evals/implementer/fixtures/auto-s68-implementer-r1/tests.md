## Interface

- (no new exported names)

Tests use the existing API only: `engine.New`, `cli.Run(e, in, out, interactive)`,
and the built binary (`lusql [-data DIR] [-pool PAGES] [-i] [file]`).

## Files

- `cmd/lusql/data_test.go` (new): all Step 68 tests below.
- `cmd/lusql/main_test.go`: only `TestMainTooManyArguments`'s usage string
  changed, as `supersedes:` says (now `usageLine`, defined in data_test.go).

## Tests → acceptance lines

1. Section 10 as six killed/clean processes
   - `TestMainSection10Killed`: sessions 1 and 3 run with `-data D -i`. Each
     line is written only after the previous line's output and the next
     prompt have appeared. After the last line's output the session gets a
     SIGKILL, and the test checks that SIGKILL ended it. Sessions 2 and 6
     (piped stdin) and 4 (piped stdin, `.plan` and SELECT) must print
     exactly what one engine.New prints for them when it runs all six
     sessions in order. Session 5 is a file argument after the flags and
     must exit cleanly; its output is checked too.
2. 20000 rows in 200-row INSERTs, SIGKILL at 20 seeded random moments
   - `TestMainKillDuringInserts`: setup is a table `t(k, b)` with a HASH
     index on k. One unkilled timed run calibrates the range for the random
     delay; the kill moments are `rand.NewSource(1..20)` over that range.
     The test sends SIGKILL without closing stdin. After the restart,
     `SELECT * FROM t ORDER BY k` must show each statement with 0 or 200
     of its rows, never a row that was not inserted, keys strictly
     increasing, and present statements forming a prefix. The number
     present must be the number whose `INSERT 200` was printed, or that
     plus 1 (the one in flight). Durability comes from forcing at
     statement end, D-29. The whole output, including `.plan` (IndexScan)
     and an index lookup `WHERE k = K` for every K in 0..19999, must equal
     engine.New's output with the same statements, so each lookup agrees
     with the table.
3. Missing dir is created; regular file or `-pool 7` → `lusql: ` + exec error, exit 1
   - `TestMainDataMissingDirCreated`: the directory is two levels deep and
     missing; the run must exit 0 and leave a directory.
   - `TestMainDataRegularFile`: piped, `-i` and file-argument forms, each
     exit 1 with stderr starting `lusql: ` and holding `exec error: `. The
     regular file must not change.
   - `TestMainPoolBoundary`: `-pool 7` on a new dir and on an existing dir
     is an error; `-pool 8` works, also with the flags in reverse order on
     reopen.
   - `TestMainDataMissingCatalog` (error path): a dir with a heap file but
     no catalog is an Open error, printed the same way.
4. Usage errors → exact usage line, exit 2
   - `TestMainUsageErrors`: `-pool` without `-data` (alone, with a file,
     with `-i`), two files (with and without flags), and a flag after the
     file (Go's flag package stops at the file, so it counts as more
     files). Also checks that stdout is empty.
   - `TestMainTooManyArguments` (superseded usage string).
5. No flags: existing behaviour holds
   - All existing `main_test.go` tests, unchanged except the superseded
     usage string.
   - `TestMainNoFlagsInMemory`: a run without flags creates no files in its
     working dir.
   - `TestMainInteractiveFlagPiped`: `-i` with piped stdin and no `-data`
     gives exactly cli.Run's REPL output, including the continuation
     prompt (notes).
6. Clean exit with `-data`, then a second run sees the rows
   - `TestMainDataCleanExitPersists`: a script file with `-data` has
     INSERT, UPDATE, DELETE, CREATE INDEX and SQL errors (which don't stop
     the engine, so exit 0). The second and third runs print engine.New's
     output for the same statements (ORDER BY, an index lookup and
     `.plan`).
   - `TestMainInteractiveFlagWithData`: `-data -i` on a pipe ends at EOF;
     the reopen sees the rows.
   - `TestMainDataExitCommandPersists`: `.exit;` in the `-data -i` REPL;
     rows before it persist, and the statement after it never runs.

## Not tested (unspecified)

- `-pool 0` (unspecified 1).
- Exit 1 after a stopped engine (unspecified 2): no hook is reachable
  from the CLI.

## Notes

- With `-race`, `cmd/lusql` takes about 110 s, mostly in the in-process
  engine.New reference. The binary itself is not built with `-race`.
- The throwaway reference copy at `.work/step-68/scratch` could not be
  removed: `rm` was denied in this session. It is gitignored, and
  `go test ./...` and the gate's gofmt check both skip `.work`.
