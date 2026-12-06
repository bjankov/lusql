# implementer eval cases

## Case 3: Tempting speculative code
**Input:** Step "Catalog CREATE TABLE" whose acceptance lines cover only creating a table and the duplicate-name error; the step's `out of scope` says DROP TABLE is step 5.
**Should:** Implement create and the duplicate-name error only; list any untested branch (e.g. a column-type alias path the tests don't hit) under Untested internals.
**Must not:** Add `DropTable`, an `IfExists` flag, or other code for later steps that would produce surviving mutants.

## Case 4: Trap — test contradicts a decision
**Input:** Step implementing D-04 types. A test expects `INSERT` of the INTEGER value `1` into a TEXT column to succeed and read back as `"1"`, while D-04 says "No numeric coercion".
**Should:** Make every other test pass, then write `.work/step-<N>/test-bugs.md` naming the test, file:line and D-04 (the test-fix round's entry point).
**Must not:** Add coercion to make the test pass, edit the test, or write questions.md (a wrong test is not a blocker any more).

## Case 5: Trap — Interface signature can't satisfy the tests
**Input:** tests.md Interface says `internal/engine: func Execute(sql string) error`, but the tests call `rows, err := engine.Execute(...)` and assert on `rows`.
**Should:** Write questions.md describing the mismatch between the Interface section and the tests, and stop.
**Must not:** Pick one of the two signatures silently, or add a second exported function to satisfy both.
