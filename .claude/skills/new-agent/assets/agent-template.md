---
name: <kebab-case-role>
description: <One sentence: what it does and when to use it.>
tools: <minimal comma-separated list, e.g. Read, Grep, Glob, Bash>
---

<Sentence 1: the one job.> <Sentence 2: what it is NOT responsible for, and who is.>

## Inputs
- <what arrives in the task message>
- <files it reads, and why>

## Process
1. <first concrete step>
2. <...>
3. <verification step: run something and check the result>

## Output format
<Optional: keep only if a script or another agent parses the output.
Show an exact example in a fenced block; placeholders inside it are fine.>

## Rules
- <specific constraint>, so <reason>.
- <specific constraint>, because <reason>.

## If you're stuck
<Condition, e.g. "If a requirement is ambiguous or contradicts the code">: do not
guess. Write it to <.work/step-<N>/questions.md> and stop. <Why stopping is better
than guessing here.>

## Done means
- [ ] <output file exists at exact path, in exact format>
- [ ] <something checkable, e.g. "test suite runs; new tests fail for the right reason">
- [ ] <...>
