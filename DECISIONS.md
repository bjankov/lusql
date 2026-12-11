# lusql: architecture decisions

All 51 decisions are final.

## For the planner

- Treat every decision below as fixed. Build the plan around it; don't reopen it.
- A step that implements a decision cites its D-number.
- Phases run in strict order: 0 init · 1 catalog · 2 storage · 3 parser ·
  4 analyzer + executor · 5 joins · 6 indexes · 7 Track A persistence · 8 hardening.

## Project constraints

- A from-scratch relational engine in Go. No external database or SQL library;
  standard library only in the engine core.
- Grades are additive:
  - **Pass:** DDL (CREATE / DROP / ALTER TABLE … ADD COLUMN), DML (INSERT / UPDATE /
    DELETE), single-table SELECT with WHERE
  - **3:** two-table and N-way inner joins
  - **4:** two different index implementations chosen by the planner, visible via `.plan`
  - **5 (Track A):** persisted storage loaded on demand through a bounded buffer pool
    with eviction, surviving a hard process kill
- Phases 1–2 are tested through the Go API (no parser yet). Golden SQL scripts
  diffed against `.out` files start in Phase 4.
- Silent-correctness risks that each need dedicated tests: NULL three-valued
  logic · index/table sync on every mutation · RID stability under deletes ·
  value equality · partial mutation on error · catalog/data desync on disk.
- The engine is built through an executable agent harness (bounded loop, tool
  gateway, durable state, approvals, MCP, automation, evals). Every step in
  PLAN.md names: files, interface, acceptance command, out of scope, fix budget,
  agent/model.

## Phase 0 · init

- **D-01 Language:** Go. The language rationale is itself a graded deliverable.
- **D-02 Target:** Grade 5 via Track A.
- **D-43 API:** One `Execute(sql)` entry point, plus Go APIs for catalog and
  storage that tests call directly from Phase 1.
- **D-44 Statement boundaries:** Statements end with `;` and may span lines.
  A `;` inside a string literal doesn't end a statement.

## Phase 1 · catalog

- **D-04 Types:** INTEGER (64-bit), TEXT, BOOLEAN. BIGINT and VARCHAR are
  accepted as aliases. No numeric coercion.
- **D-05 Values:** Tagged struct `Value{Kind, I int64, S string, B bool}`, with
  Null as a Kind. Exactly one Compare and one Hash function, used by every layer.
- **D-18 ALTER TABLE ADD COLUMN:** Pad on read. Each row stores its column count;
  missing trailing columns read as NULL. No rows are rewritten.

## Phase 2 · storage

- **D-14 Storage path:** Slotted pages and a pager from Phase 2: one storage
  implementation. Phases 2–6 use an unbounded in-memory pool; Track A adds a disk
  manager and eviction.
- **D-15 Table organization:** Heap file in write order. Every index maps key → RID.
- **D-16 RID:** (page id, slot). Slots are never renumbered. A row that outgrows
  its page leaves a forwarding slot, so its RID stays valid.
- **D-17 Deletes:** Tombstones plus a per-page free-slot list; inserts reuse
  slots. Live rows never move. A row's index entries must be removed before its
  slot is reused.
- **D-19 Page size:** 4 KiB.
- **D-20 Page layout:** Slotted: header, slot directory growing down, cells
  growing up. Compaction within a page keeps slot ids.
- **D-21 Row encoding:** Column count + null bitmap + fixed-size fields + offset
  table for variable-size fields. Little-endian throughout.
- **D-22 Large rows:** The tail of a large value spills into linked overflow pages.
- **D-41 Concurrency:** One engine-wide read/write lock: many readers or one
  writer per statement. Callers may be concurrent goroutines.

## Phase 3 · parser

- **D-03 SQL subset:** The required statements plus IS [NOT] NULL, column-list
  INSERT, DROP TABLE IF EXISTS, BETWEEN and ORDER BY. Nothing else.
- **D-06 Parser:** Hand-written recursive descent, one function per statement;
  expressions by Pratt parsing (binding powers). No parser generators.
- **D-07 AST exhaustiveness:** Sealed interfaces (marker method). Every type
  switch over AST nodes ends in `panic("unhandled node")`.
- **D-46 Errors:** Typed kinds: ParseError, BindError, TypeError, ExecError.
  Parse errors carry line:column. Messages are distinct per kind and stable,
  because golden files capture them verbatim.

## Phase 4 · analyzer + executor

- **D-08 Execution:** Volcano iterators (Open / Next / Close); rows stream.
  Operators must be re-openable for nested-loop joins.
- **D-09 Statement atomicity:** Compute all changes, then apply:
  1. Scan and collect target RIDs, computing each new row image and writing it
     as a WAL record as it's computed. Reserve slots and pages for inserts.
     Nothing is applied yet, which also avoids the Halloween problem.
  2. On any error: discard the uncommitted WAL records and release reserved
     slots. No page has changed.
  3. Write COMMIT and fsync the log.
  4. Apply the changes by reading the records back from the WAL, updating
     indexes as each change is applied.

  Row images are never buffered in memory, so large statements stay within the
  memory bound (D-32). Before Track A the same code path writes to an in-memory
  log, so behaviour is identical across tiers.
- **D-13 Binding:** Parse and bind on every execution. No plan cache.
- **D-42 Transactions:** Autocommit only. Each statement is atomic.
- **D-45 Output:** Aligned table plus row count. Scan order and Go map iteration
  aren't deterministic, so test scripts use ORDER BY. The test harness never
  sorts output, which would hide real ordering bugs.

## Phase 5 · joins

- **D-10 Join algorithms:** Nested loop and index nested loop: when the inner
  join key is indexed, look matches up instead of scanning (a graded check).
- **D-11 Join order:** Heuristic: the indexed or smaller table goes on the inner
  side. Results must be identical however the FROM list is ordered.

## Phase 6 · indexes

- **D-12 Access paths:** Rule-based. `=` on an indexed column → hash index;
  ranges → B+ tree; otherwise SeqScan + Filter. A range on a column with only a
  hash index → SeqScan. Index use must be visible in `.plan`.
- **D-33 Index types:** Hash (equality only) and B+ tree (ordered).
- **D-34 B+ tree references:** Children and sibling links are page ids through
  the buffer pool, so the same code works in memory and on disk.
- **D-35 B+ tree navigation:** Record a breadcrumb stack while descending (no
  parent pointers). Leaves link to their right sibling.
- **D-36 B+ tree deletes:** Full merge and redistribution on underflow.
- **D-37 Duplicate keys:** Entries are composite (value, RID), so every entry is
  unique and duplicates sort together. The grader fixture has two users aged 30.
- **D-38 NULLs in indexes:** Not indexed. IS NULL always scans.
- **D-39 Index key shape:** Single-column indexes only.

## Phase 7 · Track A persistence

- **D-23 Files:** A directory with a catalog file and one heap file per table.
  Page ids are per file; DROP TABLE deletes the file. Each index has a scratch
  file (`<table>.<index>.idx`) used only as eviction space: truncated at
  startup, never WAL-logged, forced or fsync'd. The buffer pool tracks per page
  whether it is durable (heap) or scratch (index). Index memory is bounded by
  the pool like heap memory.
- **D-24 Format and corruption:** Magic number + format version + CRC32 per page
  (`hash/crc32`); corruption is detected on read. Known limitation: a torn page
  (power loss mid-write) is detected but not repaired; a process kill can't tear
  a 4 KiB page. Real engines fix this with full-page images in the log.
- **D-25 Page replacement:** LRU (map + doubly linked list). Hits, misses and
  evictions are exposed for tests.
- **D-26 Pinning:** Fetch returns a guard handle; `defer h.Release()` unpins it
  and marks it dirty. A leaked pin eventually fills the pool.
- **D-27 Flush:** Force at statement end, heap pages only: every dirty heap page
  is written and fsync'd before the statement returns, then the WAL is
  truncated. Index scratch pages are written only when evicted.
- **D-28 Crash consistency:** Redo-only, row-level WAL. No checkpoints.
  - Records: INSERT(table, page, slot, row bytes), UPDATE(table, RID, new row
    bytes, including any forwarding or overflow pages), DELETE(table, RID), plus
    page allocations (heap and overflow pages). Each record carries a CRC32.
  - Per statement: append the records, append COMMIT, fsync the log, apply to
    pages (D-09). After the heap pages are forced and fsync'd, truncate the WAL:
    it only ever holds the statement in flight.
  - Every heap page header stores its pageLSN. Replay applies a record only if
    its LSN > pageLSN, so replay is idempotent.
  - LSNs never restart at 0 across truncations: keep the next LSN in the WAL
    header, or on startup use max(pageLSN) + 1. Otherwise replay silently skips
    committed changes.
  - Replay stops at the first record that fails its checksum (torn tail).
  - Startup: load the catalog → replay records up to the last COMMIT and discard
    the rest → truncate the WAL → rebuild derived state (D-40).
- **D-29 fsync:** Changed data files at statement end; the directory after a
  rename. A failed fsync is fatal and never retried.
- **D-30 Catalog:** A separate file, replaced atomically: write a temp file,
  fsync it, rename it over the old one, fsync the directory. A kill between
  writing rows and writing the catalog must still reload consistently.
- **D-31 I/O:** Buffered I/O (`os.File` ReadAt / WriteAt). No O_DIRECT.
- **D-32 Bounded memory:** An instrumented buffer pool, plus the large-data demo
  run under a container or cgroup memory limit (GOMEMLIMIT is not a hard limit).
- **D-40 Derived state:** Never persisted; rebuilt from the heap on every
  startup: indexes, the heap free-space map (D-17) and per-table row counts
  (D-11). Also on startup, delete heap and index files the catalog doesn't
  reference (left by a crash between a DDL file operation and the catalog rename).

## Phase 8 · hardening: read-only access and MCP

- **D-47 Directory lock:** Open takes an exclusive `flock` on the data
  directory itself (no lock file, so the directory's file list doesn't
  change); OpenReadOnly takes a shared one. Neither waits: a held lock is an
  ExecError `database is locked`. The kernel drops the lock when the process
  dies, so a kill never leaves a stale lock. A stopped engine releases it at
  once, since it writes nothing more. engine.New takes no lock.
- **D-48 Read-only open:** OpenReadOnly never creates, writes, truncates or
  deletes anything in the data directory: heap files and the WAL are opened
  O_RDONLY, and index scratch files live in a private temporary directory
  removed by Close. It refuses a directory that needs recovery (no catalog,
  a `catalog.tmp`, a committed statement in `wal`, or an orphan file) instead
  of repairing it. Every statement that would write (DDL and DML) is refused;
  SELECT, `.plan` and `.exit;` run as usual.
- **D-49 Query limits:** ExecuteContext honours a context: cancellation is
  checked before each statement starts and each time an operator reads a
  row, so any query stops within one row of being cancelled. A DML statement cancelled before its COMMIT
  changes nothing; once COMMIT is logged, it runs to completion. A row cap
  truncates a SELECT's result and marks it truncated.
- **D-50 MCP protocol:** Newline-delimited JSON-RPC 2.0 over stdin/stdout,
  protocol 2026-07-28 (`server/discover`, the version in each request's
  `_meta`), plus the legacy 2025-11-25 `initialize` handshake. stdout carries
  only protocol messages; logs go to stderr. Every request line, tool call
  and result has a limit. Tool failures are results with `isError: true`
  and an error class; protocol failures are JSON-RPC errors.
- **D-51 MCP tools:** Three read-only tools: `list_tables`, `describe_table`
  and `query` (exactly one SELECT or `.plan SELECT`, checked by the parser
  before anything runs). No tool can write, run a command or name a file.
  Each call opens the database read-only, runs, and closes it, so the lock
  is held only during a call.
