# verifier eval cases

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
