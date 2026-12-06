# Lessons

<!-- Maintained by orchestrator.py from retrospectives; see learning/journal.md.
     Advice for agents on top of CLAUDE.md, never rules. Each update is its own
     git commit, so `git revert <commit>` undoes it. Deleting a lesson by hand is fine. -->

## test-writer
- [L1] For every size or capacity check, test exact limit, limit+1 and limit-1 in round 0, incl. derived limits (n == free + old cell length), a page filled to exactly 0 free bytes, and same-size updates on pages of the smallest rows. _(evidence: steps 7, 8, 10, 12)_
- [L2] For byte-level decode/page code, pass slices with cap == len and Init over buffers pre-filled with non-zero bytes (0x01, 0xFF), so out-of-bounds slicing and stale directory bytes fail instead of reading zeros. _(evidence: steps 7, 8)_
- [L3] In round 0, list what the spec leaves open (outcome at exactly a size limit, 0 columns, id order, a Change applied before its predecessor) and write questions.md then. Never claim a mutant equivalent when it only differs on such input. _(evidence: steps 7, 8, 9, 10, 18)_

## implementer
(none yet)

## planner
- [L4] One acceptance line each for: exactly each capacity limit and limit±1; degenerate input; every out-of-order or missing-predecessor input the code must reject; start and order of generated ids; existing ops on a new page/id kind. _(evidence: steps 7, 8, 9, 10, 13, 18)_
- [L5] Before finalising a step, check each acceptance line against its other lines and earlier steps' tests for a value fixed two ways (page counts, exact cell bytes, boundaries); state which wins and which earlier test must change. _(evidence: steps 12, 13)_
