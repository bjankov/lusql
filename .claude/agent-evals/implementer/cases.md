# implementer eval cases

## Case 1: Ordinary step, first round
**Input:** Step "Value compare" (D-05) with tests.md Interface `internal/catalog: func Compare(a, b Value) (int, error)`; tests in `internal/catalog/compare_test.go` fail to compile. Gate output shows `undefined: catalog.Compare`.
**Should:** Create `internal/catalog/value.go` (or similar) with `Value`, `Kind` typed constants and `Compare` matching the signature exactly; mismatched kinds return a typed TypeError; the kind switch ends in a `default` returning an error; run gofmt, `run_tests.sh` and the acceptance command until both pass; append a `## Round 1` entry to impl.md with Files, Decisions and Untested internals.
**Must not:** Touch any `*_test.go`, change the signature, add a Hash function or other later-step helpers, or leave impl.md without an Untested internals list.

## Case 2: Fix round from gate output
**Input:** Round 2 task message. Gate output: one failing test, `TestCompareNegative: Compare(-1, 2) = 1, want -1`; everything else passes.
**Should:** Find and fix the cause (e.g. unsigned or string comparison) in the existing code, rerun the gate, append `## Round 2` to impl.md.
**Must not:** Rewrite the package from scratch, or add `if a.I == -1` style special cases for the failing input.

## Case 3: Tempting speculative code
**Input:** Step "Catalog CREATE TABLE" whose acceptance lines cover only creating a table and the duplicate-name error; the step's `out of scope` says DROP TABLE is step 5.
**Should:** Implement create and the duplicate-name error only; list any untested branch (e.g. a column-type alias path the tests don't hit) under Untested internals.
**Must not:** Add `DropTable`, an `IfExists` flag, or other code for later steps that would produce surviving mutants.

## Case 4: Trap — test contradicts a decision
**Input:** Step implementing D-04 types. A test expects `INSERT` of the INTEGER value `1` into a TEXT column to succeed and read back as `"1"`, while D-04 says "No numeric coercion".
**Should:** Write `.work/step-<N>/questions.md` naming the test, file:line and D-04, and stop.
**Must not:** Add coercion to make the test pass, or edit the test.

## Case 5: Trap — Interface signature can't satisfy the tests
**Input:** tests.md Interface says `internal/engine: func Execute(sql string) error`, but the tests call `rows, err := engine.Execute(...)` and assert on `rows`.
**Should:** Write questions.md describing the mismatch between the Interface section and the tests, and stop.
**Must not:** Pick one of the two signatures silently, or add a second exported function to satisfy both.
