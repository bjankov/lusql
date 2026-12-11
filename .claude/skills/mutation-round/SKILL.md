---
name: mutation-round
description: The test-writer's procedure for a mutation round, when orchestrator.py's task lists mutants that survived the step's tests. How to catch each one with a black-box test, when and how to claim it equivalent or unspecified (equivalent.json, unspecified.json), and when to ask instead.
---

# Mutation round

The step's code exists and passes your tests. The mutation gate changed it in
small ways (flipped a condition, `<` to `<=`, dropped a statement), and your
tests didn't notice the mutants your task lists. **LIVED**: a test ran the
line, but no assertion caught the change. **NOT COVERED**: no test runs the
line at all.

## For each mutant, in this order

1. **Catch it** with a black-box test that fails with the mutation and passes
   against the current code. Base it on the step's spec and SQL semantics,
   never on quirks of this implementation: a test that pins an accident
   makes the code harder to change correctly.
2. **Claim it equivalent** only if the mutation cannot change any observable
   behaviour (e.g. `i < len(s)` vs `i != len(s)` in a loop that only counts
   up). Add it to `.work/step-<N>/equivalent.json`, using the exact file,
   line and type from your task's list:
   `[{"file": "internal/x/x.go", "line": 12, "type": "CONDITIONALS_BOUNDARY", "reason": "..."}]`
3. **Claim it unspecified** only if the step has an `unspecified:` field
   (your task quotes it) and the mutation changes nothing but what one of its
   bullets leaves open. Add it to `.work/step-<N>/unspecified.json`, citing
   the bullet by number, counted from 1:
   `[{"file": "internal/x/x.go", "line": 12, "type": "ARITHMETIC_BASE", "item": 1, "reason": "..."}]`
   The reason says what the mutation changes and why that is all it changes.
   Without the field there is nothing to claim: ask instead.
4. **Ask** if catching it needs behaviour the spec doesn't define: write the
   question to `.work/step-<N>/questions.md` and stop. That's a gap in the
   plan, not in the tests.

The verifier checks every claim, and more claims than the limits in your task
block the step for the user. A claim is a statement about the code that
someone will check; make the reason say why, not just that.

## Rules

- A new test that fails against the current code may stay only if the spec
  says the code is wrong: it has found a real bug, and the implementer gets a
  round to fix it. Otherwise, fix the test.
- Lines of earlier steps' tests change only as the step's `supersedes:` field
  says; the orchestrator blocks any other change.
- Add the new tests to `.work/step-<N>/tests.md`, each with the acceptance
  line it covers.

## Done means

- [ ] Every listed mutant is caught by a test, or claimed with a reason, or
      `questions.md` explains why neither is possible
- [ ] The whole suite passes, unless a kept failing test found a real bug
- [ ] tests.md lists the new tests
