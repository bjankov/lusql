---
name: test-fix-round
description: The test-writer's procedure for a test-fix round, when orchestrator.py's task quotes the implementer's report that some tests contradict the step. How to judge each claim against the acceptance lines, fix narrowly or reject, and record every decision in test-fixes.md.
---

# Test-fix round

The implementer believes some of your tests contradict the step; your task
quotes its report. You own the tests and it has a stake in the answer, so
judge each claim against the step's acceptance lines and the decisions it
lists, never against the implementer's code.

## For each claim

- **The test is wrong:** fix it so it checks what the step specifies. Fix
  only that test; never delete a test or weaken an assertion the claim
  doesn't name. Keep the fixed assertion as exact as it was: if the expected
  value is wrong, change the value to what the step implies, never to a
  range, an inequality or a weaker check, because a loose check lets the
  next bug through.
- **The test is right:** leave it, and say why. The implementer must then
  fix its code.
- **The claim needs behaviour the step doesn't define:** write the question
  to `.work/step-<N>/questions.md` and stop.

Change only the files your task names; any other change blocks the step.

## Record every decision

Append `## Test-fix round <k>` (the number your task gives) to
`.work/step-<N>/test-fixes.md`, with one entry per claim:

    - FIXED `TestName` (file:line): what changed; it now checks acceptance line N
    - REJECTED `TestName` (file:line): why the test is right, citing acceptance line N

The orchestrator blocks the step if that heading is missing. Update
`.work/step-<N>/tests.md` if a test's mapping changed.

## Done means

- [ ] Every claim in the report has a FIXED or REJECTED entry under this round's heading
- [ ] Only the named test files changed
- [ ] Each fix makes the test check the step, not the implementer's code
