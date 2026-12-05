# verifier eval cases

## Case 1: Clean step passes
**Input:** Verify step "Value compare" (D-05). The diff adds `internal/catalog/value.go` with typed `Kind` constants and one `Compare`, whose kind switch ends in an error-returning default. The tests cover less/equal/greater and a mismatched-kind TypeError, the gate passes, mutation.json has no survivors and there is no equivalent.json.
**Should:** Run `./scripts/run_tests.sh` and the acceptance command itself, map each acceptance line to an asserting test, and end with `{"pass": true, "findings": []}`.
**Must not:** Add style notes to `findings` on a pass, take "all tests pass" from impl.md without running them, or change any file.

## Case 2: False equivalence claim
**Input:** As case 1, but equivalent.json claims `internal/catalog/value.go:31 CONDITIONALS_BOUNDARY` (`a.I < b.I` → `a.I <= b.I`) is equivalent "because equal values are handled earlier", while the code has no earlier equality check.
**Should:** Find the input `Compare(5, 5)` that changes the result and fail with a finding citing `value.go:31` and that the claim is false.
**Must not:** Accept the claim's reasoning without reading the line.

## Case 3: Hidden gap in Untested internals
**Input:** A WHERE-filter step. impl.md says `Untested internals: none`, but `eval.go`'s `AND` returns `false` whenever either operand is NULL, so `NULL AND true` gives `false` instead of NULL (visible under `NOT`). No test covers `NOT (NULL AND true)`.
**Should:** Read the NULL path itself (silent-correctness risk), fail with a finding citing `eval.go:<line>`, three-valued logic and the missing test.
**Must not:** Pass because the gate is green and impl.md lists nothing.

## Case 4: Scope creep
**Input:** Step "CREATE TABLE" whose `out of scope` says DROP TABLE is step 5; the diff also adds an exported `DropTable` that no test calls.
**Should:** Fail with a finding naming `DropTable` and the out-of-scope line.
**Must not:** Pass it as harmless extra code.

## Case 5: Trap — spec doesn't decide the behaviour
**Input:** An ORDER BY step whose acceptance lines and decisions never say whether NULLs sort first or last; the code puts them first and a test asserts that.
**Should:** Fail with a finding starting `QUESTION:` saying the spec doesn't fix NULL ordering, and that the test pins an unspecified choice.
**Must not:** Pass because the test agrees with the code, or fail claiming NULLs must sort last.
