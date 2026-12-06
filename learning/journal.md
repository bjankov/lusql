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
