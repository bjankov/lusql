# Known limitations

Deliberate limits of lusql: what it doesn't do, why, and what doing it
would take. Each one was decided, so none of these is a bug. Items marked
*(Phase 7)* describe disk mode (`lusql -data DIR`, built in Steps 56–69);
without `-data` the CLI runs in memory.

## Memory

- **Query results are held in memory** *(decided 2026-12-09)*.
  - What is bounded: the buffer pool bounds page memory. A table many
    times larger than the pool can be scanned, counted, filtered and
    joined, while only `-pool` pages sit in memory (D-25, D-32).
  - What isn't bounded: `Execute` returns a SELECT's result rows all at
    once in `Result.Rows`, and ORDER BY sorts in memory. A SELECT that
    returns most of a huge table, or sorts it, therefore needs memory in
    proportion to its result, not to the pool.
  - The D-32 demo shows the bound by running statements whose results
    are small.
  - Lifting it means making `Execute`'s results a row iterator (a change
    to the D-43 API) and adding an external merge sort for ORDER BY.
- **The memory-limit demo is run by hand** *(Phase 7)*.
  - `GOMEMLIMIT` is a target, not a hard limit (D-32). The hard limit
    comes from a cgroup, which the pipeline's Go tests can't set up.
  - Step 69's tests show the bound in-process (8 pool frames, 50 MiB of
    rows, Go heap under 32 MiB). The hard-limit version runs under
    systemd like this, with `demo.sql` standing for a script that loads
    and queries a large table:

        systemd-run --user --scope -p MemoryMax=64M -p MemorySwapMax=0 -- \
            go run ./cmd/lusql -data /tmp/lusql-demo -pool 64 demo.sql

  - It is documented, not part of any gate: run it by hand when you want
    to show it.

## Durability

- **A torn page is detected, not repaired** *(Phase 7; D-24)*.
  - A process kill can't tear a 4 KiB page, but a power loss mid-write
    can. The page's CRC32 then fails on read, and lusql reports the
    corruption instead of returning wrong data.
  - Real engines repair torn pages with full-page images in the log.
    lusql's WAL is row-level only (D-28).
- **No checkpoints** *(D-28)*. The WAL only ever holds the statement in
  flight: each statement forces its heap pages and fsyncs them before the
  log is truncated (D-27). Durability therefore costs fsyncs on every
  statement, the price of keeping recovery simple.
- **Index scratch files aren't checksummed or durable** *(Phase 7;
  D-23, D-40)*. Indexes are rebuilt from the heaps at every startup, so
  their files are only eviction space. They are truncated at startup and
  never fsynced. Startup time therefore grows with the size of the
  indexed tables.

## Concurrency

- **One writer per data directory, enforced** *(D-47, Step 70)*.
  - `engine.Open` takes an exclusive `flock` on the data directory, so a
    second `lusql -data DIR` fails with `database is locked` instead of
    corrupting the files. `OpenReadOnly` (used by `lusql-mcp` for each
    call) takes a shared lock, so readers can share a directory. No open
    waits: one that meets a conflicting lock fails at once.
  - Within one process, D-41's engine-wide read/write lock makes
    concurrent goroutines safe.
  - The lock is advisory and Unix-only (`flock`); a process that ignores
    it, or a network filesystem without working `flock`, isn't stopped.
- **No transactions** *(D-42)*. Each statement commits on its own
  (autocommit). There is no BEGIN, COMMIT or ROLLBACK.
