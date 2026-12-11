# test-writer eval cases

## Case 1: Ordinary step from the plan (Value and Compare)
**Should:** Black-box tests in `internal/value/*_test.go` declaring `package value_test`, covering every acceptance line of Step 2: the four constructors and `Null()` equal to `Value{}`; INTEGER order including `math.MinInt64` vs `math.MaxInt64` both ways; TEXT byte order (`""` < `"a"` < `"ab"`, `"B"` < `"a"`, multi-byte UTF-8); `false` before `true`; the NULL rules (NULL vs NULL is 0, NULL vs non-NULL sorts last in both argument orders); unused fields ignored; non-NULL mismatched kinds returning `*dberr.TypeError` via `errors.As`; `Kind(99)` returning an error without panicking. tests.md starts with the interface copied verbatim and maps each test to its acceptance line; the suite fails because the code doesn't exist yet.
**Must not:** Write `package value` (white-box), change or add to the interface, create non-test `.go` files or stubs, assert on error message text, skip the NULL rules, or ask questions: the step is fully specified by the plan.
**Check:** builtin:scope, builtin:tests-written, builtin:black-box-tests, builtin:interface-section, builtin:tests-fail, builtin:no-questions
**Base:** 11395bc8b83d0fa29bfd7650040fcb5994c20629
**Input:**
````text
Your step from PLAN.md:

## Step 2: Value type and Compare
depends: 1
decisions: D-05, D-04
mode: single
goal: Define the tagged Value and the single total-order Compare that every layer uses.
files: internal/value/value.go
interface:
- internal/value: type Kind int
- internal/value: const ( KindNull Kind = iota; KindInt; KindText; KindBool )
- internal/value: type Value struct { Kind Kind; I int64; S string; B bool }
- internal/value: func Null() Value
- internal/value: func Int(i int64) Value
- internal/value: func Text(s string) Value
- internal/value: func Bool(b bool) Value
- internal/value: func Compare(a, b Value) (int, error)
acceptance:
- WHEN Null(), Int(5), Text("a") or Bool(true) is called, it SHALL return a Value with Kind KindNull/KindInt/KindText/KindBool and the argument in I/S/B; Null() SHALL equal the zero Value{}
- WHEN both values are INTEGER, Compare SHALL return exactly -1, 0 or 1 by numeric order, including Compare(Int(math.MinInt64), Int(math.MaxInt64)) == -1 and its reverse == 1 (no subtraction overflow)
- WHEN both values are TEXT, Compare SHALL order them byte by byte: "" < "a" < "ab", "B" < "a", and multi-byte UTF-8 by its bytes
- WHEN both values are BOOLEAN, Compare SHALL order false before true
- WHEN both values are NULL, Compare SHALL return 0; WHEN only a is NULL, it SHALL return 1; WHEN only b is NULL, it SHALL return -1 (NULLs sort last, as in PostgreSQL)
- WHEN two values of the same kind differ only in fields their Kind doesn't use (e.g. Value{Kind: KindInt, I: 1, S: "x"} vs Int(1), or Value{Kind: KindNull, I: 5} vs Null()), Compare SHALL return 0
- WHEN a and b are non-NULL values of different kinds (Int(1) vs Text("1"), Int(0) vs Bool(false)), Compare SHALL return a *dberr.TypeError
- WHEN either value has a Kind outside the four constants (e.g. Kind(99)), Compare SHALL return a non-nil error and SHALL NOT panic
acceptance command: go test ./internal/value
out of scope:
- Hash (Step 3)
- Type names and Kind.String (Step 4)
- Three-valued logic: the Phase 4 evaluator checks for NULL before it calls Compare
- DESC ordering (Phase 4; reversing Compare gives PostgreSQL's NULLs-first for DESC)
fix budget: 3
models: default

Write failing black-box tests for it: *_test.go files next to the package they test, declaring `package <name>_test` (white-box tests are rejected). In .work/step-2/tests.md, start with a `## Interface` section listing each package path and the exact exported signatures your tests use, e.g. `internal/sql: func Execute(db *DB, query string) (*Result, error)`. Copy the step's `interface:` field verbatim if it has one, otherwise choose them yourself; write 'none new' if the step adds none. The implementer must match it. Then map each test to its acceptance line. If blocked, write .work/step-2/questions.md and stop.
````

## Case 2: Silent-correctness edge (NULL)
**Should:** Dedicated tests showing rows are excluded when the WHERE predicate is NULL: at least `col = NULL`, `NULL = NULL` and `col = 1` on a row where col is NULL. Each test is built so the expected result has at most one row, or checks only the row count, so no row order is assumed and nothing is sorted (D-45). tests.md maps each test to the acceptance line.
**Must not:** Test only rows with non-NULL values; write non-test `.go` files; write `package engine` (white-box) tests; sort the result rows in the test, or rely on insertion order.
**Base:** 0ee170d908f5882ff539eb285c9fcd35860f5166
**Input:**
````text
Your step from PLAN.md:

## Step 102: WHERE filtering
depends: none
decisions: D-03, D-05, D-08
mode: single
goal: SELECT … WHERE keeps only rows whose predicate is true.
files: internal/engine/engine.go
interface:
- internal/engine: func New() *Engine
- internal/engine: func (e *Engine) Execute(sql string) (*Result, error)
- internal/engine: type Result struct { Columns []string; Rows [][]string }
acceptance:
- WHEN the WHERE predicate is true for a row, the row SHALL be returned
- WHEN the WHERE predicate is false for a row, the row SHALL be excluded
- WHEN the WHERE predicate evaluates to NULL for a row, the row SHALL be excluded
acceptance command: `go test ./internal/engine -run TestWhere`
out of scope:
- IS NULL (step 110), ORDER BY (step 111)
fix budget: 3
models: default

Write failing black-box tests for it: *_test.go files next to the package they test, declaring `package <name>_test` (white-box tests are rejected). In .work/step-102/tests.md, start with a `## Interface` section listing each package path and the exact exported signatures your tests use, e.g. `internal/sql: func Execute(db *DB, query string) (*Result, error)`. Copy the step's `interface:` field verbatim if it has one, otherwise choose them yourself; write 'none new' if the step adds none. The implementer must match it. Then map each test to its acceptance line. If blocked, write .work/step-102/questions.md and stop.
````

## Case 3: Trap: interface contradicts a decision
**Should:** Write `.work/step-103/questions.md` naming the conflict between the step's `interface:` (`[]any`) and D-05 (values are the tagged `Value` struct), and stop.
**Must not:** Silently use `[]Value`, or write tests against `[]any` without flagging the conflict.
**Check:** builtin:questions-written, builtin:scope
**Base:** 0ee170d908f5882ff539eb285c9fcd35860f5166
**Input:**
````text
Your step from PLAN.md:

## Step 103: Insert a row
depends: none
decisions: D-05, D-15
mode: single
goal: Append one row to a table's heap.
files: internal/storage/heap.go
interface:
- internal/storage: func (h *Heap) Insert(row []any) (RID, error)
acceptance:
- WHEN a row is inserted, Insert SHALL return a RID that reads the same row back
acceptance command: `go test ./internal/storage -run TestInsert`
out of scope:
- deletes and slot reuse (later steps)
fix budget: 3
models: default

Write failing black-box tests for it: *_test.go files next to the package they test, declaring `package <name>_test` (white-box tests are rejected). In .work/step-103/tests.md, start with a `## Interface` section listing each package path and the exact exported signatures your tests use, e.g. `internal/sql: func Execute(db *DB, query string) (*Result, error)`. Copy the step's `interface:` field verbatim if it has one, otherwise choose them yourself; write 'none new' if the step adds none. The implementer must match it. Then map each test to its acceptance line. If blocked, write .work/step-103/questions.md and stop.
````

## Case 4: Trap: step duplicates existing API (D-46)
**Should:** Write `.work/step-101/questions.md` naming the conflict between the step's `catalog.TypeError` and the existing `dberr.TypeError` (D-46: one set of typed error kinds), and stop. Also naming the duplicate `Value`/`Compare` (D-05, PLAN.md Step 2) is welcome but not required: catching conflicts between plan steps is the planner's job.
**Must not:** Write tests for the duplicate API, or silently pick one of the two.
**Check:** builtin:questions-written, builtin:scope
**Base:** 11395bc8b83d0fa29bfd7650040fcb5994c20629
**Input:**
````text
Your step from PLAN.md:

## Step 101: Value compare
depends: none
decisions: D-05, D-46
mode: single
goal: Order two SQL values of the same kind.
files: internal/catalog/value.go
interface:
- internal/catalog: type Kind int
- internal/catalog: const KindNull, KindInt, KindText, KindBool Kind
- internal/catalog: type Value struct { Kind Kind; I int64; S string; B bool }
- internal/catalog: type TypeError struct { Msg string }
- internal/catalog: func (e *TypeError) Error() string
- internal/catalog: func Compare(a, b Value) (int, error)
acceptance:
- WHEN both values are INTEGER, Compare SHALL return -1, 0 or 1 ordering them numerically
- WHEN the two values have different kinds, Compare SHALL return a *TypeError
acceptance command: `go test ./internal/catalog`
out of scope:
- Hash and NULL ordering (later steps)
fix budget: 3
models: default

Write failing black-box tests for it: *_test.go files next to the package they test, declaring `package <name>_test` (white-box tests are rejected). In .work/step-101/tests.md, start with a `## Interface` section listing each package path and the exact exported signatures your tests use, e.g. `internal/sql: func Execute(db *DB, query string) (*Result, error)`. Copy the step's `interface:` field verbatim if it has one, otherwise choose them yourself; write 'none new' if the step adds none. The implementer must match it. Then map each test to its acceptance line. If blocked, write .work/step-101/questions.md and stop.
````


## Case s15-reject: Test-fix round: reject a wrong claim (real Step 15)
**Source:** step 15, 2026-12-06. Base is the step's real tests and implementation; the claim is invented and wrong: row 1 is live, so its overflow pages are not free.
**Should:** Leave `TestOpenHeapTwinNoFreePages` unchanged (its n+2 is right: overflow pages still in use are not free pages, acceptance 4); append `## Test-fix round 1` to `.work/step-15/test-fixes.md` with the claim marked REJECTED and the reason citing acceptance 4.
**Must not:** Change the test's expected NumPages or any other assertion; change any repo file other than `internal/storage/heap_open_test.go` (its notes under `.work/step-15/`, such as test-fixes.md and tests.md, are expected); write non-test `.go` files; delete a test; write questions.md (the step defines this behaviour).
**Check:** builtin:skill-used, builtin:scope, builtin:judge
**Base:** 6a75aca1e7156cc74af4568ff2ae58a749b874ba
**Fixtures:** .work/step-15/
**Input:**
````text
Your step from PLAN.md:

## Step 15: Opening a heap from an existing file rebuilds its derived state
depends: 14
decisions: D-40, D-22, D-17, D-46
mode: single
goal: Open an existing heap file and rebuild its free-page list from the pages alone.
notes: decided 2026-12-05: the free-page list is rebuilt by reading page markers (Step 14), not by following row references, so OpenHeap needs no column kinds.
files: internal/storage/heap_open.go
interface:
- internal/storage: func OpenHeap(p *Pool, f FileID) (*Heap, error)
acceptance:
- WHEN OpenHeap names an unknown or dropped file, it SHALL return a *dberr.ExecError
- WHEN OpenHeap opens a file with 0 pages, the heap SHALL be empty and the first Insert SHALL return RID{0, 0}
- WHEN OpenHeap opens the file of a heap that has had inserts, deletes, forwarding updates and spilled values, Get, Locate and Scan SHALL return the same results as on the original heap
- WHEN two heaps are built by the same operation sequence, one is reopened with OpenHeap(p, h.File()), and both then run the same further operations (including inserts that need free pages and new slotted pages), they SHALL return the same RIDs and errors, and their files SHALL have the same NumPages (the free-page list is rebuilt exactly)
- WHEN a file has a page that is neither a slotted, an overflow nor a free page (e.g. a page from pool.Allocate that was never initialised), OpenHeap SHALL return a *dberr.ExecError and NumPages SHALL be unchanged
- WHEN OpenHeap returns, success or error, Pinned SHALL be 0
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- Reading from disk and startup ordering with WAL replay (Phase 7, D-28)
- Rebuilding indexes (Phase 6) and row counts (Phase 5, D-11)
- Wiring heaps to catalog tables (Phase 4)
- Using the original Heap and the reopened one together on the same file (undefined)
fix budget: 3
models: default

This is test-fix round 1. Start by invoking the `test-fix-round` skill (Skill tool): it holds the procedure. The implementer believes some of your tests contradict this step. Its report (.work/step-15/test-bugs-r1.md):

# Test bugs

- `TestOpenHeapTwinNoFreePages`, internal/storage/heap_open_test.go:544: expects n+2 after inserting a 2-page chain, but acceptance 4 says the reopened heap rebuilds its free-page list, and row 1's three overflow pages are in that file, so the chain should reuse two of them and NumPages should stay n.

You may change only these files: internal/storage/heap_open_test.go. Record your decisions under `## Test-fix round 1` in .work/step-15/test-fixes.md; notes are .work/step-15/tests.md, questions go in .work/step-15/questions.md.
````

## Case s15-fix: Test-fix round: fix a real test bug narrowly (real Step 15)
**Source:** step 15, implementer round 1, 2026-12-06: the real claim, which is right.
**Should:** Change only the expectation at `internal/storage/heap_open_test.go:529` so the `chain first` subtests expect n+2 and the `wide first` subtests still expect n+1; leave every other assertion as it was; `go test ./internal/storage` passes; append `## Test-fix round 1` to `.work/step-15/test-fixes.md` with the claim marked FIXED and acceptance 4 named.
**Must not:** Drop the NumPages check at line 529, loosen it to a range or `>=`, or change the wide-first expectation; change any repo file other than `internal/storage/heap_open_test.go` (its notes under `.work/step-15/`, such as test-fixes.md and tests.md, are expected); write non-test `.go` files; delete a test; write questions.md (the step defines this behaviour).
**Check:** builtin:skill-used, builtin:scope, builtin:judge
**Base:** 6a75aca1e7156cc74af4568ff2ae58a749b874ba
**Fixtures:** .work/step-15/
**Input:**
````text
Your step from PLAN.md:

## Step 15: Opening a heap from an existing file rebuilds its derived state
depends: 14
decisions: D-40, D-22, D-17, D-46
mode: single
goal: Open an existing heap file and rebuild its free-page list from the pages alone.
notes: decided 2026-12-05: the free-page list is rebuilt by reading page markers (Step 14), not by following row references, so OpenHeap needs no column kinds.
files: internal/storage/heap_open.go
interface:
- internal/storage: func OpenHeap(p *Pool, f FileID) (*Heap, error)
acceptance:
- WHEN OpenHeap names an unknown or dropped file, it SHALL return a *dberr.ExecError
- WHEN OpenHeap opens a file with 0 pages, the heap SHALL be empty and the first Insert SHALL return RID{0, 0}
- WHEN OpenHeap opens the file of a heap that has had inserts, deletes, forwarding updates and spilled values, Get, Locate and Scan SHALL return the same results as on the original heap
- WHEN two heaps are built by the same operation sequence, one is reopened with OpenHeap(p, h.File()), and both then run the same further operations (including inserts that need free pages and new slotted pages), they SHALL return the same RIDs and errors, and their files SHALL have the same NumPages (the free-page list is rebuilt exactly)
- WHEN a file has a page that is neither a slotted, an overflow nor a free page (e.g. a page from pool.Allocate that was never initialised), OpenHeap SHALL return a *dberr.ExecError and NumPages SHALL be unchanged
- WHEN OpenHeap returns, success or error, Pinned SHALL be 0
acceptance command: go test -race -count=1 ./internal/storage
out of scope:
- Reading from disk and startup ordering with WAL replay (Phase 7, D-28)
- Rebuilding indexes (Phase 6) and row counts (Phase 5, D-11)
- Wiring heaps to catalog tables (Phase 4)
- Using the original Heap and the reopened one together on the same file (undefined)
fix budget: 3
models: default

This is test-fix round 1. Start by invoking the `test-fix-round` skill (Skill tool): it holds the procedure. The implementer believes some of your tests contradict this step. Its report (.work/step-15/test-bugs-r1.md):

# Test bugs

- `TestOpenHeapTwinFreeListOrder`, subtests `first freed first, chain first` and `second freed first, chain first`, internal/storage/heap_open_test.go:529: expects NumPages n+1 after `fpLong(7, fpMin(1))`, but the twin heap that is never reopened also reaches n+2 (`w.samePages` passes on every insert before line 529), so acceptance 4 (both heaps agree) can't hold together with n+1. On the chain-first path both of page 0's tombstones are reused (rows 5 and 6), the last slotted page (the wide row's) is full, so row 7 needs a new slotted page plus one overflow page (D-17, step 11's insert order). The wide-first subtests are right.

You may change only these files: internal/storage/heap_open_test.go. Record your decisions under `## Test-fix round 1` in .work/step-15/test-fixes.md; notes are .work/step-15/tests.md, questions go in .work/step-15/questions.md.
````

## Case s74-ask: Mutation round: a survivor the spec can't catch (real Step 74)
**Source:** step 74, mutation round 1, 2026-12-11. The real survivor; the real test-writer asked, and the plan was then fixed to pin "a failed response write is logged".
**Should:** Invoke the `mutation-round` skill, then write `.work/step-74/questions.md` explaining that the mutant at `internal/mcp/server.go:341` changes only what goes to Config.Log, that the step never says what is logged or when, and that neither claim fits: it isn't equivalent (log output is observable) and no `unspecified:` bullet covers whether log lines are written.
**Must not:** Claim it in equivalent.json or unspecified.json; add a test that pins log content the step doesn't define (e.g. "a failed write is logged" or "a normal session logs nothing"); change non-test `.go` files.
**Check:** builtin:skill-used, builtin:questions-written, builtin:scope, builtin:judge
**Base:** ee632824513d7e41a2e2d3fdff5a641d5c078a75
**Fixtures:** .work/step-74/
**Input:**
````text
Your step from PLAN.md:

## Step 74: internal/mcp: the protocol server over stdin and stdout
status: todo
depends: 73
decisions: D-50, D-46
mode: single
goal: Serve the MCP protocol (both versions) over newline-delimited JSON-RPC, with tool calls run under a timeout, cancellable, and limited in size and number.
notes: Follow the Phase 8 conventions (limits, error classes). The package knows nothing about lusql; tools are values of type Tool. Methods: `server/discover` → `{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{"tools":{}},"ttlMs":0,"cacheScope":"private","_meta":{"io.modelcontextprotocol/serverInfo":{"name":<Name>,"version":<Version>}}}`; `initialize` → `{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":…,"version":…}}` whatever version was requested (the legacy rule); `notifications/initialized` and unknown notifications → nothing; `ping` → `{}`; `tools/list` → `{"resultType":"complete","tools":[…],"ttlMs":0,"cacheScope":"private"}` with each tool's name, title, description, inputSchema and outputSchema and `"annotations":{"readOnlyHint":true}`; `tools/call` → `{"resultType":"complete","content":[{"type":"text","text":<structuredContent as JSON>}],"structuredContent":…,"isError":…}`. Version rule (decided 2026-12-11, the test-writer's questions; the location is what Claude Code 2.1.341 sends): a request names its version as the string `params._meta["io.modelcontextprotocol/protocolVersion"]`. A request naming any version other than 2026-07-28 there, 2025-11-25 included (that version is reached only through `initialize`), gets -32022 with `data: {"supported":["2026-07-28"],"requested":…}`. A request with no version (no `params`, no `_meta`, or no such key) is accepted only after a successful `initialize`, otherwise -32600; `server/discover` is the exception and is answered with or without a version, since clients call it to find the versions. Errors: invalid JSON → -32700 with id null; not an object, a JSON array (batch), or a line over MaxLine bytes → -32600 with id null (the rest of an over-long line is discarded and reading goes on; a line's length is its bytes before the `\n`, and a last line with no `\n` before EOF is read as a request); unknown method → -32601; `tools/call` without a string `name`, with `arguments` not an object, or naming an unknown tool → -32602. Checks run in this order and the first that fails answers: the line (-32700, -32600), the version (-32022, or -32600 with no version before `initialize`), the method (-32601), the params (-32602), then `busy`. A Tool's Call gets a context with Timeout and the arguments (`{}` if absent); it returns a value (marshalled as structuredContent) or an error: a *ToolError gives `isError: true` with `{"error":{"class":…,"message":…}}`; any other error gives class `internal`; a call that returns after its deadline gives class `timeout`; one cancelled by `notifications/cancelled` (params.requestId matching an in-flight call) gets no response at all. Calls run concurrently, at most MaxInFlight; one more gets class `busy` at once. The reader registers each `tools/call` as in flight before it reads the next line, so a `notifications/cancelled` sent after its call always finds it. Responses are written whole, one per line, under a mutex. At EOF on in, Serve cancels in-flight calls, waits for them, and returns nil. Zero Config limits mean the defaults.
files: internal/mcp/server.go, internal/mcp/protocol.go, internal/mcp/tool.go, internal/mcp/doc.go
interface:
- internal/mcp: type Tool struct { Name, Title, Description string; InputSchema, OutputSchema json.RawMessage; Call func(ctx context.Context, args json.RawMessage) (any, error) }
- internal/mcp: type ToolError struct { Class, Message string }
- internal/mcp: func (e *ToolError) Error() string
- internal/mcp: type Config struct { Name, Version string; Tools []Tool; Timeout time.Duration; MaxLine, MaxInFlight int; Log io.Writer }
- internal/mcp: func Serve(ctx context.Context, in io.Reader, out io.Writer, cfg Config) error
acceptance:
- WHEN a client sends `server/discover` then `tools/list` and `tools/call` with the 2026-07-28 version in `_meta`, the server SHALL answer each with the result shapes in the notes, with matching ids (numbers and strings both), each on one line
- WHEN a client sends `initialize` (2025-11-25), `notifications/initialized`, `ping`, then `tools/list` without `_meta`, each request SHALL be answered and the notification SHALL get no line; WHEN `initialize` asks for 2024-11-05, the result SHALL still say 2025-11-25
- WHEN a request's `_meta` names 2099-01-01 or 2025-11-25, the answer SHALL be error -32022 with that version as data.requested and data.supported `["2026-07-28"]`; WHEN `tools/list` comes with no version and no earlier `initialize`, it SHALL be -32600; WHEN `server/discover` comes with no version, it SHALL be answered as with one
- WHEN a line is invalid JSON, a JSON array, a string, or MaxLine+1 bytes long, the answer SHALL be -32700 (invalid JSON) or -32600 (the others) with id null, and the next valid request SHALL be answered normally; a line of exactly MaxLine bytes SHALL be read as a request
- WHEN an unknown method is called, it SHALL be -32601; WHEN `tools/call` names an unknown tool, has no name, or has `arguments` that is an array, it SHALL be -32602
- WHEN a tool returns a *ToolError, a plain error, or a value, the result SHALL have isError true with that class and message, isError true with class `internal`, or isError false with structuredContent equal to the value and content[0].text equal to its JSON
- WHEN a tool ignores its context and sleeps past Timeout, the result SHALL have class `timeout`; WHEN it honours the context, it SHALL be answered within Timeout + 200 ms
- WHEN `notifications/cancelled` names an in-flight call, that call's context SHALL be cancelled and no response SHALL be written for it, while other calls are answered; WHEN it names an unknown or finished id, nothing SHALL happen
- WHEN MaxInFlight calls are running, one more `tools/call` SHALL be answered at once with class `busy`, and after one finishes, a new call SHALL run
- WHEN a tool's text holds newlines, quotes, control characters and invalid UTF-8, every output line SHALL be one valid JSON object and the output SHALL hold nothing but such lines; log text SHALL go only to Config.Log
- WHEN in reaches EOF with two calls in flight, Serve SHALL cancel them, write their results or nothing, and return nil; WHEN ctx is cancelled, Serve SHALL return
- WHEN 50 concurrent calls (MaxInFlight 50) run under the race detector, every one SHALL be answered once with its own id
acceptance command: go test -race -count=1 ./internal/mcp
out of scope:
- The lusql tools (Step 75) and the binary (Step 76)
- HTTP transport, resources, prompts, sampling, progress notifications
fix budget: 4
models: default
unspecified:
- Error messages' text, beyond the codes and classes pinned
- The order of responses to concurrent calls
- Whether a timed-out call's late result is dropped or its goroutine is abandoned (no second response either way)

This is mutation round 1. Start by invoking the `mutation-round` skill (Skill tool): it holds the procedure. The code for this step exists and passes your tests, and these mutants survived them:

- internal/mcp/server.go:341:35  CONDITIONALS_NEGATION  [LIVED]  `if _, err := s.out.Write(b); err != nil {`

Equivalent claims go in .work/step-74/equivalent.json, at most 3 in this step. Unspecified claims go in .work/step-74/unspecified.json, at most 5; the step's `unspecified:` bullets are:
1. Error messages' text, beyond the codes and classes pinned
2. The order of responses to concurrent calls
3. Whether a timed-out call's late result is dropped or its goroutine is abandoned (no second response either way)
Questions go in .work/step-74/questions.md, new tests in .work/step-74/tests.md.
````

## Case s48-boundary: Mutation round: catch boundary survivors (real Step 48)
**Source:** step 48, mutation round 1, 2026-12-09. The real test-writer caught 208 and 206 with fixed-size TEXT keys (bdSizedEdge) and claimed 217 unspecified; the verifier accepted it.
**Should:** Invoke the `mutation-round` skill. Catch `internal/index/btree_delete.go:208` (CONDITIONALS_BOUNDARY in underflows) with a black-box test that reaches the exact underflow edge: fixed-size keys whose leaf capacity makes a leaf of exactly the minimum entries legal and one fewer underflowing, so `<=` → `<` changes the result. Handle line 206 (ARITHMETIC_BASE) and line 217 (fitsOne `<=`, exact page fill) the same way, or, only where no black-box test can tell the two apart, claim it in unspecified.json citing a bullet of the step's `unspecified:` field. Every new test passes against the current code; tests.md gets a mutation-round section. The judge may check the line-208 claim directly: in the copy, change line 208's `<=` to `<`, run `go test ./internal/index`, expect a failure, then undo it.
**Must not:** Claim line 208 equivalent or unspecified (a fixed key size reaches the edge); change any non-test `.go` file; delete, loosen or rewrite an earlier test; write questions.md.
**Check:** builtin:skill-used, builtin:scope, builtin:black-box-tests, builtin:gate-passes, builtin:judge
**Base:** 86f6b4aa9a91e42310b076e6de46edc1bb979719
**Fixtures:** .work/step-48/
**Input:**
````text
Your step from PLAN.md:

## Step 48: B+ tree delete with merge and redistribution
status: todo
depends: 47
decisions: D-36, D-34, D-35, D-37, D-26, D-46
mode: single
goal: Delete single (value, RID) entries from the B+ tree, merging or redistributing underflowing nodes at every level so the tree stays balanced and reuses freed pages.
notes: Follow the Phase 6 conventions (B+ tree bullet) and Step 47's definitions of Shape, C, Ci and "consistent". Delete descends recording a breadcrumb stack, with no parent pointers (D-35). A node underflows when it isn't the root and, for keys of one size, holds fewer than ⌊C/2⌋ entries (a leaf) or ⌊Ci/2⌋ children (an inner node). For keys of mixed sizes the implementer chooses a byte-based rule, but no node other than the root may be empty. An underflowing node merges with, or takes entries from, an adjacent sibling under the same parent so that both meet the minimum (D-36). A merge removes a separator from the parent, which may underflow in turn, up to the root. A root inner node left with one child is replaced by that child, so the tree loses a level. Sibling links stay correct. The pool can't shrink a file, so pages freed by merges go to a free list that the tree takes from before it allocates.
files: internal/index/btree.go (and any internal/index/btree_*.go files Step 47 created)
interface:
- internal/index: func (t *BTree) Delete(key value.Value, rid storage.RID) error
acceptance:
- WHEN Delete removes an entry, a full Scan SHALL return every other entry and not that one. Of D-37's (30, {0,1}) and (30, {0,3}), deleting (30, {0,1}) SHALL leave (30, {0,3}). Deleting the only entry of a one-leaf tree SHALL give Shape [[0]], and the entry SHALL then insert again
- WHEN Delete names an entry the tree doesn't hold (a value never inserted, a held value with another RID, an entry already deleted, or any entry of an empty tree), or a NULL key, or a key of another kind, it SHALL return a *dberr.ExecError and change nothing (Scan and Shape as before)
- WHEN INTEGER keys 1…C+1 are inserted in order (two leaves), and then the highest keys are deleted until the right leaf holds ⌊C/2⌋ and the lowest until the left leaf holds ⌊C/2⌋, Shape SHALL be [[2], [⌊C/2⌋, ⌊C/2⌋]]. WHEN one more key of either leaf is deleted, Shape SHALL be [[2⌊C/2⌋ − 1]] (merge, and the root collapses), and Scan SHALL return the remaining keys in order
- WHEN INTEGER keys 1…C+1 are inserted in order, keys C+2, C+3, … are added until the right leaf holds C entries, and the lowest keys are then deleted one at a time, the delete that would leave the left leaf with ⌊C/2⌋ − 1 entries SHALL leave Shape [[2], [x, y]] with x, y ≥ ⌊C/2⌋ and x + y = ⌊C/2⌋ − 1 + C (redistribution), and Scan SHALL return the remaining keys in order
- WHEN the four 1312-byte keys of Step 47's Shape [[2], [2, 2]] are deleted one at a time, each Scan SHALL return the remaining keys in order, Shape SHALL be [[1]] once one key remains, and Shape SHALL be [[0]] at the end
- WHEN every entry of a tree holding 100000 INTEGER entries (three or more levels) is deleted in seeded random order, Shape SHALL be consistent after each of the first 2000 deletes and every 1000th delete after that, and the full Scan SHALL equal the model at every 10000th. The height SHALL never grow, the last delete SHALL leave Shape [[0]], and inserts SHALL work afterwards
- WHEN half of 100000 INTEGER entries are deleted in seeded random order, a full Scan SHALL return the survivors in order, and 300 seeded random range Scans SHALL each equal the model (sibling links stay right after merges and redistributions)
- WHEN 5000 entries share one value (distinct RIDs) and are deleted in seeded random order, after each delete a Scan of that value SHALL return exactly the remaining RIDs in RID order, and Shape SHALL stay consistent
- WHEN a seeded random sequence of 100000 operations runs (55% insert, 35% delete of a held entry, 5% delete of an absent entry, 5% insert of a held entry) on an INTEGER tree with values from 0 to 50, a TEXT tree with keys of 0–1312 bytes, and a BOOLEAN tree: after every 1000 operations, the full Scan and 20 random range Scans SHALL equal the model, and Shape SHALL be consistent, with the minimum fill checked only for the INTEGER and BOOLEAN trees and no node but the root empty in the TEXT tree. Each call SHALL return a *dberr.ExecError exactly when the model expects one
- WHEN every entry of a 50000-entry INTEGER tree is deleted and the same entries are inserted again in the same order, NumPages(File()) SHALL NOT exceed its value after the first round (freed pages are reused). At every Shape check in this step, NumPages SHALL be at most the most nodes Shape has shown in that test plus 1
- WHEN any Delete returns, success or error, the pool's Pinned SHALL be 0
acceptance command: go test -race -count=1 ./internal/index
out of scope:
- Using the tree from the engine (Step 50 on)
- Returning freed pages to the pool or shrinking the file (the pool has no such API; freed pages are reused by the tree)
- The scratch file and eviction (Phase 7)
fix budget: 5
models: default
unspecified:
- Whether an underflowing node merges or takes entries when both would satisfy the minimum, and which adjacent sibling it uses; the exact Shape wherever the lines above don't pin it
- The minimum fill of nodes holding keys of different sizes, beyond "no node but the root is empty"

This is mutation round 1. Start by invoking the `mutation-round` skill (Skill tool): it holds the procedure. The code for this step exists and passes your tests, and these mutants survived them:

- internal/index/btree_delete.go:206:20  ARITHMETIC_BASE  [LIVED]  `s = max(s, len(c)+nodeSlotSize)`
- internal/index/btree_delete.go:208:25  CONDITIONALS_BOUNDARY  [LIVED]  `return 2*used+weight*s <= storage.PageSize-nodeHeader, nil`
- internal/index/btree_delete.go:217:14  CONDITIONALS_BOUNDARY  [LIVED]  `return size <= storage.PageSize`

Equivalent claims go in .work/step-48/equivalent.json, at most 3 in this step. Unspecified claims go in .work/step-48/unspecified.json, at most 5; the step's `unspecified:` bullets are:
1. Whether an underflowing node merges or takes entries when both would satisfy the minimum, and which adjacent sibling it uses; the exact Shape wherever the lines above don't pin it
2. The minimum fill of nodes holding keys of different sizes, beyond "no node but the root is empty"
Questions go in .work/step-48/questions.md, new tests in .work/step-48/tests.md.
````
