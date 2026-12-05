# Lessons

<!-- Maintained by orchestrator.py from retrospectives; see learning/journal.md.
     Advice for agents on top of CLAUDE.md, never rules. Each update is its own
     git commit, so `git revert <commit>` undoes it. Deleting a lesson by hand is fine. -->

## test-writer
- [L1] For every size or capacity check, test the exact limit, limit+1 and limit-1 in round 0, including derived limits (e.g. n == free space + old cell length, bitmap crossing 8→9 columns). _(evidence: steps 7, 8)_
- [L2] For byte-level decode/page code, pass slices with cap == len and Init over buffers pre-filled with non-zero bytes (0x01, 0xFF), so out-of-bounds slicing and stale directory bytes fail instead of reading zeros. _(evidence: steps 7, 8)_
- [L3] In round 0, find what the spec leaves open (outcome at exactly a size limit, 0 columns, whether generated ids count up) and write questions.md then. Never claim a mutant equivalent when it only differs on such undefined behaviour. _(evidence: steps 7, 8, 9, 10)_

## implementer
(none yet)

## planner
- [L4] For every capacity check, state the outcome at exactly the limit, at limit±1 and for degenerate input. For every generated id or counter, state its start value and order (0, 1, 2…). Give each its own acceptance line. _(evidence: steps 7, 8, 9, 10)_
