# Lessons

<!-- Maintained by orchestrator.py from retrospectives; see learning/journal.md.
     Advice for agents on top of CLAUDE.md, never rules. Each update is its own
     git commit, so `git revert <commit>` undoes it. Deleting a lesson by hand is fine. -->

## test-writer
- [L9] For each page/node capacity rule, also pick a fixed key size per key type (e.g. TEXT 50) whose cells fill the page to the byte and test that exact fill in round 0 where the step defines its outcome; INTEGER-only sizes may never hit it. _(evidence: steps 46, 47, 48)_

## implementer
(none yet)

## planner
- [L5] Before finalising a step, check each acceptance line's example output against the step's general rules, conventions and earlier steps' tests; if a value is fixed two ways (parentheses, page counts, boundaries), state which wins. _(evidence: steps 12, 13, 52)_
- [L8] For each error a step can return, add an acceptance line for every detail its text carries (row number counted from 1, offending value, how bytes like NUL are shown). If one error pins `row k`, say whether the step's other errors must too. _(evidence: steps 21, 39)_
- [L10] When a step changes output an earlier step pinned (plan lines, page counts, golden rows), grep existing *_test.go and testdata for that output and list every matching file:line in supersedes:, not just the battery/golden ones. _(evidence: steps 13, 53)_
