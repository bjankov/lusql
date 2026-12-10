# Lessons

<!-- Maintained by orchestrator.py from retrospectives; see learning/journal.md.
     Advice for agents on top of CLAUDE.md, never rules. Each update is its own
     git commit, so `git revert <commit>` undoes it. Deleting a lesson by hand is fine. -->

## test-writer
(none yet)

## implementer
(none yet)

## planner
- [L10] When a step changes output or files an earlier step pinned (plan lines, page counts, golden rows, the file set of a data dir), grep existing *_test.go and testdata for it and list every matching file:line in supersedes:. _(evidence: steps 13, 53, 57, 65)_
- [L11] For each new write/sync/rename/apply a step adds, state in an acceptance line what its failure does (fails only the statement, stops the engine, or fails Open); if a Phase rule says otherwise, say which wins. _(evidence: steps 65, 66)_
- [L14] Check each acceptance line can run as a test today: its SQL parses under acceptance/GRAMMAR.md (e.g. no LIMIT, which §5 rejects), and its workload or kill window finishes inside the acceptance command under go test -race. _(evidence: steps 68, 69, 73)_
- [L15] Where two checks can refuse one call (Closed vs read-only, a step rule vs a Phase rule), add an acceptance line saying which applies first; make goal, notes and acceptance name the same set of statements each rule covers. _(evidence: steps 66, 72)_
