# Lessons

<!-- Maintained by orchestrator.py from retrospectives; see learning/journal.md.
     Advice for agents on top of CLAUDE.md, never rules. Each update is its own
     git commit, so `git revert <commit>` undoes it. Deleting a lesson by hand is fine. -->

## test-writer
- [L1] For every size or capacity check, test exact limit, limit+1 and limit-1 in round 0, incl. derived limits (n == free + old cell length), a page filled to exactly 0 free bytes, and same-size updates on pages of the smallest rows. _(evidence: steps 7, 8, 10, 12)_
- [L2] For byte-level decode/page code, pass slices with cap == len and Init over buffers pre-filled with non-zero bytes (0x01, 0xFF), so out-of-bounds slicing and stale directory bytes fail instead of reading zeros. _(evidence: steps 7, 8)_
- [L3] In round 0, find what the spec leaves open (outcome at exactly a size limit, 0 columns, whether generated ids count up) and write questions.md then. Never claim a mutant equivalent when it only differs on such undefined behaviour. _(evidence: steps 7, 8, 9, 10)_
- [L6] Before handing off, check every expected count (NumPages, RIDs, free-list order) by replaying the setup on the current code for what earlier steps built; a control or twin case must expect the value the existing code gives it. _(evidence: steps 13, 15)_

## implementer
- [L7] When a test contradicts the step or behaviour earlier steps fixed, make every other test pass, then write test-bugs.md (test name, file:line, acceptance line, the arithmetic). Use questions.md only for gaps in the spec. _(evidence: steps 13, 15)_

## planner
- [L4] State the outcome at exactly each capacity limit, at limit±1 and for degenerate input; the start value and order of every generated id; and what every existing operation does with a new page or id kind. One acceptance line each. _(evidence: steps 7, 8, 9, 10, 13)_
- [L5] Before finalising a step, check each acceptance line against its other lines and earlier steps' tests for a value fixed two ways (page counts, exact cell bytes, boundaries); state which wins and which earlier test must change. _(evidence: steps 12, 13)_
