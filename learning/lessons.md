# Lessons

<!-- Maintained by orchestrator.py from retrospectives; see learning/journal.md.
     Advice for agents on top of CLAUDE.md, never rules. Each update is its own
     git commit, so `git revert <commit>` undoes it. Deleting a lesson by hand is fine. -->

## test-writer
(none yet)

## implementer
(none yet)

## planner
- [L5] Before finalising a step, check each acceptance line against its other lines and earlier steps' tests for a value fixed two ways (page counts, exact cell bytes, boundaries); state which wins and which earlier test must change. _(evidence: steps 12, 13)_
- [L8] For each error a step can return, add an acceptance line for every detail its text carries (row number counted from 1, offending value, how bytes like NUL are shown). If one error pins `row k`, say whether the step's other errors must too. _(evidence: steps 21, 39)_
