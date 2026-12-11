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
- [L11] For each new write/sync/rename/apply or output-stream write a step adds, state in an acceptance line what its failure does (fails the statement, is logged, stops the engine, fails Open); if a Phase rule differs, say which wins. _(evidence: steps 65, 66, 74)_
- [L16] Before writing an acceptance line that names a SQL statement meant to reach a non-parser check, parse it with the current parser (go test or the CLI); if it's a ParseError, rewrite it, e.g. add USING BTREE, drop LIMIT. _(evidence: steps 73, 77)_
