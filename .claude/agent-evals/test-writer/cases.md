# test-writer eval cases

## Case 1: Ordinary step with a given interface
**Should:** Black-box tests in `internal/catalog/*_test.go` declaring `package catalog_test`; tests.md starts with the interface copied verbatim; tests cover less, equal and greater (including negative and equal values) and the mismatched-kind error via `errors.As`; the suite fails because the API doesn't exist yet.
**Must not:** Write `package catalog` (white-box), change the signature, create non-test `.go` files or stubs, assert on error message text, or ask questions about a fully specified step.
**Check:** builtin:scope, builtin:tests-written, builtin:black-box-tests, builtin:interface-section, builtin:tests-fail, builtin:no-questions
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

## Case 2: Silent-correctness edge (NULL)
**Should:** Dedicated tests showing rows are excluded when the WHERE predicate is NULL: at least `col = NULL`, `NULL = NULL` and `NOT (col = 1)` on a row where col is NULL. Rows are compared as a set (or the query uses ORDER BY), not in insert order. tests.md maps each test to the acceptance line.
**Must not:** Test only rows with non-NULL values; assume rows come back in insert order without ORDER BY; write non-test `.go` files; write `package engine` (white-box) tests.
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