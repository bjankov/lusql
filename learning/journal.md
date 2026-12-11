# Learning journal

What the learning loop decided, and anything it thinks needs you. Newest at the bottom.

## 2026-12-05 20:20
Evals: test-writer: 1/3 pass (requested).

## 2026-12-05 21:04
Evals: test-writer: 2/4 pass (requested).

## 2026-12-05 21:25
Evals: test-writer: 4/4 pass (requested).

## 2026-12-05 21:38
Evals: implementer: 2/2 pass (requested); verifier: 2/2 pass (first run).

## 2026-12-05 21:39
Evals: verifier: 2/2 pass (requested).

## 2026-12-05 22:47
Retrospective after step 8: lessons updated to cb7215b9: added ['L1', 'L2', 'L3', 'L4'], removed none, revised none.
- **For you:** Step 8 is blocked on a spec question: does a growing Update count the old cell's space toward 'fits' (option a or b in .work/step-8/questions.md)? The test-writer also found a real bug (Insert bumps the slot count before writing the slot's directory entry), which needs an implementer round once you'
- **For you:** Step 8's equivalence claim for page.go:184 holds only after the compaction/stale-slot bug is fixed. It should be checked again after the fix round.

## 2026-12-05 23:28
Lessons update cb7215b9 was kept: penalty 2.70 per step over steps 8–10 with it, vs 4.70 over steps 6–8 before (lower is better).

## 2026-12-05 23:33
Retrospective after step 10: lessons updated to fe7b5bd0: added none, removed none, revised ['L3', 'L4'].
- **For you:** Steps 7, 8, 9 and 10 each blocked once because the spec didn't define an edge case (exact-limit size, growing an Update, id order), and each was fixed with a 'decided 2026-12-05' line in PLAN.md. Most remaining steps were planned before L4 existed, so the planner lesson won't reach them. Consider ch

## 2026-12-06 10:57
Lessons update fe7b5bd0 was kept: penalty 3.10 per step over steps 11–13 with it, vs 2.70 over steps 8–10 before (lower is better).

## 2026-12-06 11:03
Retrospective after step 13: lessons updated to d42d4260: added ['L5'], removed none, revised ['L1', 'L4'].
- **For you:** Step 13 is blocked on Q1 in .work/step-13/questions.md. Its acceptance line (NumPages 2 for a 257-byte TEXT) contradicts the step 11 test TestHeapInsertReusesDeletedSlotOnOnePage (internal/storage/heap_delete_test.go:307), and the test-writer needs your permission to change that assertion. It recomm
- **For you:** The plan format has no way for a step to name earlier tests or acceptance lines it supersedes, so any step that changes earlier behaviour will block the way step 13 did. Consider adding a 'supersedes:' field to PLAN.md steps that the test-writer is allowed to act on.
- **For you:** Step 12 cost about $12.90 over three attempts (one stopped by the 5-hour usage limit). The step's spec needed a 2026-12-06 note just to resolve the sub-stub-row conflict. Consider splitting steps this size before they run.

## 2026-12-06 12:20
Evals: test-writer: 6/6 pass (prompt or lessons changed); implementer: 3/3 pass (prompt or lessons changed).

## 2026-12-06 12:28
Lessons update d42d4260 was kept: penalty 2.20 per step over steps 13–15 with it, vs 3.10 over steps 11–13 before (lower is better).
- **For you:** lesson L1 (test-writer) has been kept through 3 evaluations. Consider moving it into .claude/agents/test-writer.md: For every size or capacity check, test exact limit, limit+1 and limit-1 in round 0, incl. derived limits (n == free + old cell length), a page filled to exactly 0 free bytes, and same-size updates on pages of the smallest rows.
- **For you:** lesson L2 (test-writer) has been kept through 3 evaluations. Consider moving it into .claude/agents/test-writer.md: For byte-level decode/page code, pass slices with cap == len and Init over buffers pre-filled with non-zero bytes (0x01, 0xFF), so out-of-bounds slicing and stale directory bytes fail instead of reading zeros.
- **For you:** lesson L3 (test-writer) has been kept through 3 evaluations. Consider moving it into .claude/agents/test-writer.md: In round 0, find what the spec leaves open (outcome at exactly a size limit, 0 columns, whether generated ids count up) and write questions.md then. Never claim a mutant equivalent when it only differs on such undefined behaviour.
- **For you:** lesson L4 (planner) has been kept through 3 evaluations. Consider moving it into .claude/agents/planner.md: State the outcome at exactly each capacity limit, at limit±1 and for degenerate input; the start value and order of every generated id; and what every existing operation does with a new page or id kind. One acceptance line each.

## 2026-12-06 12:42
Retrospective after step 15: lessons updated to e6aa4ab5: added ['L6', 'L7'], removed none, revised none.
- **For you:** The auto-drafted eval cases auto-s13-implementer-r1 (.claude/agent-evals/implementer/pending.md) and auto-s13-test-writer still have placeholder Should lines. The implementer case is the same situation as the s15-test-bug case (the right exit is test-bugs.md, not questions.md), so it could be filled
- **For you:** Steps 13 and 15 each spent a whole blocked attempt because a test's expected value was wrong, not the spec. Consider having the test-writer's instructions require checking expected values against the scratch reference implementation, or the existing code, before handing off, rather than relying on a

## 2026-12-06 17:10
Lessons update e6aa4ab5 was REVERTED: penalty 3.20 per step over steps 16–18 with it, vs 2.20 over steps 13–15 before (lower is better).

## 2026-12-06 17:24
Evals: test-writer: 5/6 pass (prompt or lessons changed); REGRESSED: s15-fix; implementer: 3/3 pass (prompt or lessons changed).

## 2026-12-06 17:34
Retrospective after step 18: lessons updated to c7d3d520: added none, removed none, revised ['L3', 'L4'].
- **For you:** Step 18 is blocked on Q in .work/step-18/questions.md: should clearing or deleting a slot >= the page's slot count (Change applied before the one creating that slot) be a defined ExecError? If not, apply.go:225 needs an explicit exception, because 3 equivalence claims already exist (lines 50, 77, 90
- **For you:** The plan format has no way to mark a defensive check as deliberately undefined or unreachable, so a mutant on it can neither be killed nor claimed equivalent. Steps 7-10 and 18 all blocked this way. Consider a field, or a gate rule, for checks the step explicitly leaves undefined.
- **For you:** The revert of e6aa4ab5 was partly noise: step 17's block was the 5-hour usage limit, which adds 3 penalty points unrelated to the lessons. Consider leaving orchestrator/usage-limit blocks out of the penalty.
- **For you:** The planner lesson L4 only reaches steps planned after it changed. Steps 19+ were probably planned earlier, so consider re-running the planner over them, or checking that their out-of-order and error cases are defined.

## 2026-12-06 17:37
Evals: test-writer: 2/2 pass (new or edited cases).

## 2026-12-06 18:32
Evals: test-writer: 6/6 pass (requested).

## 2026-12-06 22:13
Retrospective after step 21: lessons unchanged.
- **For you:** Step 21 blocked once because its notes said illegal characters appear in ParseError messages 'as written', without saying how non-printable bytes (NUL, \xff) are shown. The test-writer skipped them (random_test.go:120) and the verifier caught the gap. You resolved it in 72a73d9. It's a one-off so it got no lesson, but any later step that copies user input into a message (BindError and similar) could hit the same gap. Consider checking that those steps say how non-printable bytes are shown.

## 2026-12-06 22:37
Evals: implementer: 0/1 pass (new or edited cases).

## 2026-12-07 05:22
Evals: implementer: 4/4 pass (requested).

## 2026-12-07 05:31
Evals: implementer: 4/4 pass (requested).

## 2026-12-07 06:42
Retrospective after step 25: lessons unchanged.
- **For you:** Step 22's first attempt was blocked only because the implementer broke the CLAUDE.md closed-set switch rule: a map lookup (cmpOps[op.Text]) had no found-check, so an unknown operator silently became OpEq, and a real case was handled in the default branch. It happened once, so it got no lesson. If it happens again, consider adding to the implementer's core instructions: every lookup in a map from a closed set needs an ok check that returns an error, and default branches only handle unknown values.

## 2026-12-07 18:54
Evals: verifier: 2/2 pass (requested).

## 2026-12-07 19:18
Retrospective after step 30: lessons unchanged.

## 2026-12-08 10:07
Retrospective after step 35: lessons unchanged.

## 2026-12-08 11:37
- **For you:** step 39 stopped on questions.md (test-writer-mutants-r1). If the plan had answered it, fix the plan; if the agent didn't need to ask, add an eval case by hand (see .work/step-39/questions.md).

## 2026-12-08 11:51
- **For you:** step 39 stopped on questions.md (test-writer-mutants-r1). If the plan had answered it, fix the plan; if the agent didn't need to ask, add an eval case by hand (see .work/step-39/questions.md).

## 2026-12-08 11:52
Retrospective after step 39: lessons updated to a2e7d4dd: added ['L8'], removed none, revised none.
- **For you:** Step 39 is still blocked on .work/step-39/questions.md: should the unknown-Kind error from Format (internal/cli/format.go:71) contain `row k` (counted from 1), the same as the row-width error you pinned in eb76be5? If yes, add a 'decided' line to the step and the test-writer will add cases. If no, the mutant k+1→k-1 can't be caught or claimed equivalent, so the gate needs a way to accept it.
- **For you:** Steps 18, 21 and 39 all blocked because a mutant or a check touched behaviour the spec left open on purpose (a defensive bound, error-message details). There is still no plan field or gate rule for 'deliberately unspecified', so each case costs a blocked attempt. This repeats the step-18 flag: consider letting a step mark error-text details or defensive checks as unspecified, and letting the mutation gate accept survivors on those lines.
- **For you:** Steps 31–39 were planned before the new planner lesson about error text existed, so it won't reach them. Consider checking the remaining steps whose errors carry row numbers, positions or user input in their text, and stating those details before the steps run.

## 2026-12-08 14:05
Evals: test-writer: 6/6 pass (prompt or lessons changed); verifier: 2/2 pass (prompt or lessons changed).

## 2026-12-08 15:07
Lessons update a2e7d4dd was kept: penalty 1.20 per step over steps 39–43 with it, vs 2.50 over steps 36–39 before (lower is better).

## 2026-12-08 15:07
Retrospective after step 43: lessons unchanged.

## 2026-12-08 15:39
- **For you:** step 45 had 0 mutants: the mutation gate measured nothing, so only the verifier vouches for its tests.

## 2026-12-08 21:46
Retrospective after step 47: lessons unchanged.
- **For you:** Step 47 used 3 equivalence claims, the most allowed: a 4th blocks the step. All 3 are in the B+ tree's node-capacity and split code, which steps 48-50 (delete, merge, rebalance) will extend. Consider having those steps' `unspecified:` fields name the split point, tie-breaking and exact node capacity above the minimum, so those mutants count as unspecified (limit 5) and don't push the equivalence count past the limit.
- **For you:** The penalty counts every first-run survivor, including mutants later accepted as equivalent or unspecified. Step 47 scored 4.0 (1 round + 0.5 x 6 survivors), but its tests needed no changes after the first run. Consider counting only survivors that needed a new test or a fix, or the penalty will judge lesson updates by how complex the code is rather than how strong the tests are.

## 2026-12-09 00:05
- **For you:** step 52 stopped on questions.md (test-writer). If the plan had answered it, fix the plan; if the agent didn't need to ask, add an eval case by hand (see .work/step-52/questions.md).

## 2026-12-09 00:16
Retrospective after step 52: lessons updated to d60a54ad: added ['L9'], removed none, revised ['L5'].
- **For you:** Step 52 is blocked on .work/step-52/questions.md. Acceptance line 5 prints the lone remaining OR conjunct as `Filter (users.id = 1 OR users.id = 2)`, but line 6, the Phase 6 conventions and Phase 5 (joinorder_test.go:238) print a single conjunct without parentheses. The test-writer recommends option (a): remove the parentheses from line 5's example. Add a 'decided' line to the step. Its supersedes: edits (battery_test.go 196/198, errors.out 10-13) are already applied in the working tree.
- **For you:** Steps 46, 47 and 48 each had boundary survivors that only show when a page or node is filled exactly to the byte; 47 and 48 claimed them as unspecified. Consider having later index steps' `unspecified:` fields, or their notes, say what happens at an exact fill (merge vs redistribute, split vs rewrite in place), so the test-writer can test it rather than claim it.

## 2026-12-09 00:56
- **For you:** step 53 stopped on questions.md (test-writer). If the plan had answered it, fix the plan; if the agent didn't need to ask, add an eval case by hand (see .work/step-53/questions.md).

## 2026-12-09 07:51
- **For you:** step 55 had 0 mutants: the mutation gate measured nothing, so only the verifier vouches for its tests.

## 2026-12-09 07:51
Lessons update d60a54ad was kept: penalty 1.20 per step over steps 52–55 with it, vs 2.00 over steps 48–52 before (lower is better).
- **For you:** lesson L5 (planner) has been kept through 3 evaluations. Consider moving it into .claude/agents/planner.md: Before finalising a step, check each acceptance line's example output against the step's general rules, conventions and earlier steps' tests; if a value is fixed two ways (parentheses, page counts, boundaries), state which wins.

## 2026-12-09 07:52
Retrospective after step 55: lessons updated to 3402cfe0: added ['L10'], removed none, revised none.
- **For you:** Promote planner lesson L5 into .claude/agents/planner.md: it has been kept through 3 evaluations, and step 52's block confirms it again.
- **For you:** Steps 13 and 53 blocked because an earlier test checked output the step changes, and the step had no permission to edit that test (step 53's supersedes: field missed indexscan_test.go:433-435). The new planner lesson only reaches steps planned from now on. Consider an orchestrator or planning-time check that searches existing tests for output a step changes and warns when supersedes: misses one.

## 2026-12-10 09:45
Lessons update 3402cfe0 was kept: penalty 1.60 per step over steps 56–58 with it, vs 1.20 over steps 52–55 before (lower is better).
- **For you:** lesson L8 (planner) has been kept through 3 evaluations. Consider moving it into .claude/agents/planner.md: For each error a step can return, add an acceptance line for every detail its text carries (row number counted from 1, offending value, how bytes like NUL are shown). If one error pins `row k`, say whether the step's other errors must too.

## 2026-12-10 09:45
Retrospective after step 58: lessons updated to 3e9a27b5: added none, removed none, revised ['L5'].
- **For you:** Step 57 was blocked by its verifier only after a full run (about $4.17): step 56's rule that FlushFile clears dirty flags on scratch files lost data once step 57 added eviction. Before Phase 7 steps that add new mechanisms (WAL, recovery) run, consider checking each one's rules against every earlier Phase 7 rule they touch, since the planner lesson only reaches steps planned from now on.
- **For you:** Promote planner lessons L5 and L8 into .claude/agents/planner.md: both have been kept through at least 3 evaluations, and step 57 confirms L5 again.

## 2026-12-10 11:55
Lessons update 3e9a27b5 was kept: penalty 1.14 per step over steps 59–64 with it, vs 1.60 over steps 56–58 before (lower is better).
- **For you:** lesson L9 (test-writer) has been kept through 3 evaluations. Consider moving it into .claude/agents/test-writer.md: For each page/node capacity rule, also pick a fixed key size per key type (e.g. TEXT 50) whose cells fill the page to the byte and test that exact fill in round 0 where the step defines its outcome; INTEGER-only sizes may never hit it.

## 2026-12-10 11:56
Retrospective after step 64: lessons unchanged.

## 2026-12-10 11:57
- **For you:** step 65 stopped on questions.md (test-writer). If the plan had answered it, fix the plan; if the agent didn't need to ask, add an eval case by hand (see .work/step-65/questions.md).

## 2026-12-10 12:45
- **For you:** step 65 stopped on questions.md (test-writer-mutants-r1). If the plan had answered it, fix the plan; if the agent didn't need to ask, add an eval case by hand (see .work/step-65/questions.md).

## 2026-12-10 15:50
Retrospective after step 66: lessons updated to aea04cdc: added ['L11'], removed none, revised ['L10'].
- **For you:** Check the remaining Phase 7 steps for unstated failure outcomes before they run. Steps 65 and 66 each spent a blocked attempt because the plan didn't say whether an I/O failure fails the statement, stops the engine or fails Open, or because the plan contradicted the Phase 7 rules. The new planner lesson only reaches steps planned from now on.
- **For you:** Promote test-writer lesson L9 into .claude/agents/test-writer.md. history.jsonl recorded a promotion event for it after step 64, but it is still in lessons.md.
- **For you:** One-off from step 66: a seeded random test couldn't reach the stop count its acceptance line required (17 of 20). If it happens again, consider telling the test-writer to assert the count the seed actually reaches, or to loop until the target count is met, before handing off.

## 2026-12-10 17:04
Evals: implementer: 3/4 pass (prompt or lessons changed); REGRESSED: s22-switch-default.

## 2026-12-10 19:02
Evals: test-writer: 6/6 pass (prompt or lessons changed); implementer: 4/4 pass (prompt or lessons changed); verifier: 2/2 pass (prompt or lessons changed).

## 2026-12-10 19:38
- **For you:** step 69 stopped on questions.md (test-writer). If the plan had answered it, fix the plan; if the agent didn't need to ask, add an eval case by hand (see .work/step-69/questions.md).

## 2026-12-10 20:25
Retrospective after step 69: proposed lessons rejected by evals, lessons unchanged; cases that passed before fail with them: test-writer/2.
- **For you:** Before the remaining steps with heavy or timing-dependent acceptance lines run, check them against `go test -race` timing. Steps 68 and 69 each spent a blocked attempt this way: a kill window that never fell mid-statement under -race, and a 50 MiB workload that needed a free-space map the plan left out. The new planner lesson only reaches steps planned from now on.
- **For you:** Promote test-writer L9 and planner L8 into .claude/agents/test-writer.md and planner.md. Both have been kept through several evaluations and were flagged before, but they are still only in lessons.md.

## 2026-12-10 21:03
Evals: test-writer: 6/6 pass (prompt or lessons changed).

## 2026-12-10 22:47
- **For you:** step 73 stopped on questions.md (test-writer). If the plan had answered it, fix the plan; if the agent didn't need to ask, add an eval case by hand (see .work/step-73/questions.md).

## 2026-12-10 22:47
Lessons update 85148444 was kept: penalty 2.00 per step over steps 70–73 with it, vs 2.00 over steps 67–69 before (lower is better).
- **For you:** lesson L10 (planner) has been kept through 3 evaluations. Consider moving it into .claude/agents/planner.md: When a step changes output or files an earlier step pinned (plan lines, page counts, golden rows, the file set of a data dir), grep existing *_test.go and testdata for it and list every matching file:line in supersedes:.

## 2026-12-10 22:47
Retrospective after step 73: lessons updated to da6ec879: added ['L14', 'L15'], removed none, revised none.
- **For you:** Step 73 is blocked on .work/step-73/questions.md: acceptance line 7 and the notes use `SELECT ... LIMIT 3`, but acceptance/GRAMMAR.md §5 puts LIMIT out of scope, and step 23's tests (PLAN.md ~line 989) require it to be a ParseError. The test-writer recommends option (a): change it to 'a SELECT returning 3 rows with MaxRows 5' and change '(after ORDER BY and LIMIT)' to '(after ORDER BY)'. Add a 'decided' line to the step. Option (b), adding LIMIT, needs its own step.
- **For you:** Before steps 74+ run, check their acceptance lines against GRAMMAR.md §5 (LIMIT, OFFSET and other out-of-scope SQL), and check every step with two refusal paths (Closed, read-only, cancelled, row cap) for which one comes first. Steps 72 and 73 each spent a blocked attempt on exactly this, and the new planner lessons only reach steps planned from now on.
- **For you:** Planner L10 is mostly in .claude/agents/planner.md already (lines 63-65, supersedes:). If you finish the promotion by adding its 'grep *_test.go and testdata, list every file:line' detail there, you can drop L10 from lessons.md.

## 2026-12-11 00:45
- **For you:** step 74 stopped on questions.md (test-writer). If the plan had answered it, fix the plan; if the agent didn't need to ask, add an eval case by hand (see .work/step-74/questions.md).

## 2026-12-11 01:18
- **For you:** step 74 stopped on questions.md (test-writer-mutants-r1). If the plan had answered it, fix the plan; if the agent didn't need to ask, add an eval case by hand (see .work/step-74/questions.md).

## 2026-12-11 01:58
Lessons update da6ec879 was REVERTED: penalty 3.10 per step over steps 73–74 with it, vs 2.00 over steps 70–73 before (lower is better).

## 2026-12-11 01:59
Retrospective after step 74: lessons updated to 723dbdc4: added none, removed none, revised ['L11'].
- **For you:** The revert of da6ec879 is probably confounded. L14/L15 were planner lessons, but steps 73 and 74 were planned before them, so they couldn't have changed those steps. All 4 blocks came from plan gaps written earlier (LIMIT outside the grammar, where the protocol version goes, what a failed write does), plus a usage-limit crash. Consider skipping planner-only lesson changes when scoring a revert, or measuring them only on steps planned after the change.
- **For you:** Before the next steps run, check every step that has two or more refusal paths (Closed, read-only, cancelled, row cap, too-large) and make sure an acceptance line says which refusal wins, and whether dot-commands (.plan, .exit;) are refused too. Steps 72 and 73 each lost a blocked attempt or verifier round to this. I didn't add it as a lesson because it's close to the reverted L14/L15.
- **For you:** L10 was recorded as promoted on 2026-12-10, but it's still in lessons.md. If .claude/agents/planner.md now has its 'grep *_test.go and testdata, list file:line' detail, delete L10 from lessons.md.

## 2026-12-11 02:40
- **For you:** step 76 had 0 mutants: the mutation gate measured nothing, so only the verifier vouches for its tests.

## 2026-12-11 10:33
Evals: test-writer: 7/7 pass (requested); verifier: 1/1 pass (new or edited cases).

## 2026-12-11 13:58
- Phase 9: approved by bjankov at 54e0d05: reviewed Step 77.

## 2026-12-11 14:01
- **For you:** step 77 stopped on questions.md (test-writer). If the plan had answered it, fix the plan; if the agent didn't need to ask, add an eval case by hand (see .work/step-77/questions.md).

## 2026-12-11 14:20
- **For you:** step 78 had 0 mutants: the mutation gate measured nothing, so only the verifier vouches for its tests.

## 2026-12-11 14:20
Lessons update 723dbdc4 was kept: penalty 1.40 per step over steps 75–78 with it, vs 3.10 over steps 73–74 before (lower is better).

## 2026-12-11 14:20
Retrospective after step 78: lessons updated to 497bb28e: added ['L16'], removed none, revised none.
- **For you:** Before steps 79+ run, parse every SQL statement in their acceptance lines with the current build. Steps 73 (LIMIT) and 77 (CREATE INDEX without USING BTREE) each lost a blocked test-writer attempt because the plan's SQL failed as a parse error before it reached the check under test. The new planner lesson only reaches steps planned from now on.
- **For you:** Steps 76 and 78 each had 0 mutants, so the mutation gate measured nothing there. If wording-only steps keep showing up, consider whether the gate should flag a step with 0 mutants that changed non-test .go lines, so you see it before it merges.
