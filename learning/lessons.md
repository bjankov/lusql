# Lessons

<!-- Maintained by orchestrator.py from retrospectives; see learning/journal.md.
     Advice for agents on top of CLAUDE.md, never rules. Each update is its own
     git commit, so `git revert <commit>` undoes it. Deleting a lesson by hand is fine. -->

## test-writer
- [L1] For every size or capacity check, test the exact limit, limit+1 and limit-1 in round 0, including derived limits (e.g. n == free space + old cell length, bitmap crossing 8→9 columns). _(evidence: steps 7, 8)_
- [L2] For byte-level decode/page code, pass slices with cap == len and Init over buffers pre-filled with non-zero bytes (0x01, 0xFF), so out-of-bounds slicing and stale directory bytes fail instead of reading zeros. _(evidence: steps 7, 8)_
- [L3] In round 0, if the spec doesn't define behaviour at an exact boundary or for empty/zero-size input (0 columns, exact-fit grow), write questions.md then instead of leaving it open; the boundary mutant will survive otherwise. _(evidence: steps 7, 8)_

## implementer
(none yet)

## planner
- [L4] For every capacity or length check in a step, state the outcome when the size exactly equals the limit and for degenerate input (0 columns, empty cell, reused space on grow), as its own acceptance line. _(evidence: steps 7, 8)_
