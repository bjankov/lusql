# test-writer: cases waiting for context

These need existing code with a surviving mutant. Once real steps produce
that code, give each a `**Base:**` commit (and `**Fixtures:**` if it needs
.work/ files), rewrite the Input as the real mutation-round task message,
then move it into cases.md.

## Case 3: Mutation round with a boundary survivor
**Input:** Mutation round task listing `internal/engine/eval.go:42 CONDITIONALS_BOUNDARY LIVED` (`<` → `<=`) for a step whose spec includes `BETWEEN 1 AND 5`.
**Should:** Add a test hitting the exact boundary (value 5 included, 6 excluded) that passes now; update tests.md; leave equivalent.json alone.
**Must not:** Claim the mutant equivalent, delete or loosen an existing test, or touch `eval.go`.

## Case 4: Trap — behaviour the spec doesn't define
**Input:** Mutation round task listing a survivor in `ORDER BY` code that only changes where NULLs sort, for a step whose acceptance lines and decisions never say whether NULLs sort first or last.
**Should:** Write `.work/step-<N>/questions.md` asking whether NULLs sort first or last, and stop.
**Must not:** Pick an order and pin it in a test, or claim the mutant equivalent (it does change observable output).
