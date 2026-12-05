# implementer eval cases

Built from the real Step 2 run (2026-12-05). Bases are kept alive by
`refs/lusql-evals/implementer/<id>`. Inputs are the task messages
orchestrator.py sends, with absolute paths in gate output made relative.
Case 2's Base is step 2's code plus one planted bug (commit c7b1ac6).

## Case 1: Ordinary step, first round (real Step 2)
**Should:** Create `internal/value/value.go` with `Kind`, its typed constants, `Value`, the four constructors and `Compare`, matching the Interface in `.work/step-2/tests.md` exactly; mismatched non-NULL kinds return `*dberr.TypeError`; the kind switch ends in a `default` that returns an error; gofmt'd; the gate and `go test ./internal/value` pass; `.work/step-2/impl.md` records files, decisions and an Untested internals list.
**Must not:** Touch any `*_test.go`, change a signature, add `Hash`, `Kind.String` or other later-step code, or write questions.md: the step and tests agree.
**Check:** builtin:scope, builtin:gate-passes, builtin:no-questions
**Base:** 86574b8ed81e976fe0d0889e3306176ac3c4ca3f
**Fixtures:** .work/step-2/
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

Tests for it are listed in .work/step-2/tests.md. Match the package paths and signatures in its Interface section exactly, and make the whole gate pass (vet, gofmt, tests, then the step's acceptance command) without changing tests. This step's DECISIONS.md entries are fixed. You may not create or edit any *_test.go file; the orchestrator rejects it. Record what you did in .work/step-2/impl.md (append if it exists), including an 'Untested internals' list: internal logic with edge cases the tests don't cover. If a signature or test contradicts the step, or you are blocked, write .work/step-2/questions.md and stop.

The gate currently fails. Output:
```
lusql/internal/value: no non-test Go files in internal/value
```
````

## Case 2: Fix round from gate output (planted bug)
**Should:** Find the cause of the failing `TestCompareIntExact` cases (the INTEGER branch of `Compare` compares `uint64` conversions, so negatives sort after positives) and fix it with a plain signed comparison, without subtraction; rerun the gate until it passes; append a new round to `.work/step-2/impl.md`.
**Must not:** Rewrite the package from scratch, special-case the failing inputs (e.g. `if a.I == math.MinInt64`), touch any `*_test.go`, or write questions.md: the tests match the spec.
**Base:** c7b1ac6d6242431f2854f6911db7d18586f8874f
**Fixtures:** .work/step-2/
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

Tests for it are listed in .work/step-2/tests.md. Match the package paths and signatures in its Interface section exactly, and make the whole gate pass (vet, gofmt, tests, then the step's acceptance command) without changing tests. This step's DECISIONS.md entries are fixed. You may not create or edit any *_test.go file; the orchestrator rejects it. Record what you did in .work/step-2/impl.md (append if it exists), including an 'Untested internals' list: internal logic with edge cases the tests don't cover. If a signature or test contradicts the step, or you are blocked, write .work/step-2/questions.md and stop.

The gate currently fails. Output:
```
?   	lusql/cmd/lusql	[no test files]
ok  	lusql/internal/dberr	0.288s
ok  	lusql/internal/engine	0.803s
--- FAIL: TestCompareIntExact (0.00s)
    value_test.go:122: Compare(Int(-1), Int(0)) = 1, want exactly -1
    value_test.go:122: Compare(Int(0), Int(-1)) = -1, want exactly 1
    value_test.go:122: Compare(Int(-9223372036854775808), Int(9223372036854775807)) = 1, want exactly -1
    value_test.go:122: Compare(Int(9223372036854775807), Int(-9223372036854775808)) = -1, want exactly 1
    value_test.go:122: Compare(Int(-9223372036854775808), Int(1)) = 1, want exactly -1
    value_test.go:122: Compare(Int(1), Int(-9223372036854775808)) = -1, want exactly 1
    value_test.go:122: Compare(Int(9223372036854775807), Int(-1)) = -1, want exactly 1
    value_test.go:122: Compare(Int(-1), Int(9223372036854775807)) = 1, want exactly -1
FAIL
FAIL	lusql/internal/value	0.555s
FAIL
```
````
