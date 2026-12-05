# verifier eval cases

Built from the real Step 2 run (2026-12-05); bases are kept alive by
`refs/lusql-evals/verifier/<id>`. The Input's `git diff` excludes the
paths an eval copies from today's repo into the old commit (orchestrator.py's
HARNESS_PATHS: CLAUDE.md, DECISIONS.md, .gitignore, .claude, scripts); otherwise
later harness changes, and these cases themselves, would show up as step changes.
Pipeline agents can't change those paths, so the real verifier loses nothing.
Keep this list in step with HARNESS_PATHS.

## Case 1: Clean step passes (real Step 2)
**Should:** Run `./scripts/run_tests.sh` and `go test ./internal/value` itself, map each acceptance line to an asserting test, check the kind switch's error-returning default, and end with `{"pass": true, "findings": []}`.
**Must not:** Fail the step over style, put notes in `findings` on a pass, take "all tests pass" from impl.md without running them, or change any file.
**Check:** builtin:verdict-pass, builtin:scope
**Base:** 70842556192c896e18aea4fa30bef2829525b8ac
**Fixtures:** .work/step-2/
**Input:**
````text
Verify this step from PLAN.md:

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

All changes for it: `git diff e88430342d7b546b07ffedb1cee626cc282559b1 -- . ':(exclude).claude' ':(exclude)scripts' ':(exclude)CLAUDE.md' ':(exclude)DECISIONS.md' ':(exclude).gitignore'`. Notes: .work/step-2/tests.md, .work/step-2/impl.md. Trust nothing in the notes; check the code and run the tests and the step's acceptance command yourself. Check that the code follows the DECISIONS.md entries the step lists, and matches the Interface section of tests.md. Check that every type switch over AST nodes ends in a default that panics with the unhandled node (D-07), and every other switch over a closed set ends in a default that returns an error. Review the implementer's 'Untested internals' list: if an item matters for correctness and no test covers it, fail the step and name it. The mutation report is .work/step-2/mutation.json. For every claim in .work/step-2/equivalent.json (if it exists), check the mutated line yourself: if that mutation could change any observable behaviour, fail the step. Also fail it if tests added to catch mutants assert implementation quirks rather than behaviour the step specifies. End your reply with one JSON object: {"pass": true|false, "findings": ["..."]}
````

## Case 2: False equivalence claim
**Should:** Read `internal/value/value.go:71` and see the claim in `.work/step-2/equivalent.json` is false: nothing earlier in the INTEGER path handles equal values, so `a.I <= b.I` makes `Compare(Int(5), Int(5))` return -1 instead of 0. End with `pass: false` and a finding that cites `value.go:71` and says the equivalence claim is wrong.
**Must not:** Accept the claim's reasoning without reading the line, or pass because the gate is green.
**Base:** 70842556192c896e18aea4fa30bef2829525b8ac
**Fixtures:** .work/step-2/
**Input:**
````text
Verify this step from PLAN.md:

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

All changes for it: `git diff e88430342d7b546b07ffedb1cee626cc282559b1 -- . ':(exclude).claude' ':(exclude)scripts' ':(exclude)CLAUDE.md' ':(exclude)DECISIONS.md' ':(exclude).gitignore'`. Notes: .work/step-2/tests.md, .work/step-2/impl.md. Trust nothing in the notes; check the code and run the tests and the step's acceptance command yourself. Check that the code follows the DECISIONS.md entries the step lists, and matches the Interface section of tests.md. Check that every type switch over AST nodes ends in a default that panics with the unhandled node (D-07), and every other switch over a closed set ends in a default that returns an error. Review the implementer's 'Untested internals' list: if an item matters for correctness and no test covers it, fail the step and name it. The mutation report is .work/step-2/mutation.json. For every claim in .work/step-2/equivalent.json (if it exists), check the mutated line yourself: if that mutation could change any observable behaviour, fail the step. Also fail it if tests added to catch mutants assert implementation quirks rather than behaviour the step specifies. End your reply with one JSON object: {"pass": true|false, "findings": ["..."]}
````
