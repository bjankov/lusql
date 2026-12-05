---
name: new-agent
description: Create a new subagent definition in .claude/agents/ through a short interview, a fixed template, a lint check, and starter test cases. Use when the user asks to create, design, or scaffold an agent or subagent.
---

# New agent

Turn a rough idea for an agent into a focused, testable `.claude/agents/<name>.md`
file. The output is three things: the agent file, a lint pass, and a handful of
test cases the user can rerun whenever the prompt changes.

A good agent prompt is short, specific, and explains its rules. Most of an agent's
quality comes later, from reading its transcripts and tightening one line at a
time, so the goal here is a clean, minimal first version, not an exhaustive one.

## Step 1: Gather context (silently)

Before asking anything, read:
- `CLAUDE.md`: project-wide rules. Never restate these in the agent; it already loads them.
- Existing files in `.claude/agents/`: match their structure and naming, and check
  the new agent doesn't overlap an existing one's responsibility.
- **Whatever consumes this agent's output**: the orchestrator script, the plan
  file, the agents that run after it. Many of the best rules come from here,
  e.g. "never renumber steps, because the orchestrator tracks them by number".
  An agent written without knowing its consumers produces output nobody can use.
- `assets/agent-template.md` in this skill folder.

## Step 2: Interview

Ask only what the user's request and the repo don't already answer. Ask in one
batch, not one question per turn.

1. **The one job.** One sentence. If it needs "and", it is probably two agents. Say so.
   **Who runs it?** Called by a script, unattended, or a conversation with the
   user? Interactive agents (planners, designers) take input from the
   conversation, ask questions instead of stopping, and must get approval
   before writing anything final.
2. **Not responsible for.** Which adjacent work belongs to another agent or to code?
3. **Inputs.** What arrives in the task message? Which files does it read?
4. **Output.** Exact file path(s) and format. Who reads it next: another agent, or
   the orchestrator script? If code parses it, use JSON with a fixed schema.
5. **Tools.** The minimum set. Can it write? Where? Reviewers and verifiers should
   not have Edit/Write.
6. **Failure modes.** "What would a lazy or overeager version of this agent do?"
   (skip edge cases, delete a failing test, edit files it doesn't own, guess at
   ambiguity). Each answer becomes a rule.
7. **Craft knowledge.** "What does someone who does this job well know that a
   newcomer doesn't?" (e.g. for a planner: detail only the next few steps,
   always include an error case). This question produces the rules that make
   an agent good rather than merely well-formatted, so push for specifics.
   If the conversation so far already contains this knowledge, extract it
   yourself and confirm it instead of asking.
8. **When stuck.** Unattended: where does it write a blocker, and does it stop
   or continue? Interactive: what does it ask the user, and where does it
   record what stays unresolved?

If the user wants you to decide, propose answers and ask for a yes/adjust.

## Step 3: Draft from the template

Fill `assets/agent-template.md`. Writing rules:

- **Name**: kebab-case role noun or noun-verb (`test-writer`, `step-verifier`).
  No persona names, no titles like "senior expert".
- **Description**: one sentence saying what it does and when to use it. Claude
  reads this to decide delegation, so be concrete.
- **Opening**: two sentences: the job, and what it is *not* responsible for.
- **Every rule is specific and says why.** "Only write under tests/ so the
  implementer owns src/" beats "stay in scope". The reason lets the agent
  handle cases the rule didn't foresee.
- **No filler.** Drop "be thorough", "follow best practices", "high quality",
  "expert", "world-class". They change nothing; specifics do.
- **Always include an honest exit.** Without a "when stuck" path, agents
  improvise: delete tests, mock the problem away, guess.
- **Output format**: if another agent or a script parses the output, include
  the `## Output format` section with an exact example in an indented or
  fenced block. Placeholders inside it are fine; the linter ignores them.
- **Done checklist** is concrete and checkable (files exist, tests run), not
  "work is complete".
- **Short.** Aim for under 400 words of body. Prefer one precise line over three
  general ones.

## Step 4: Lint

Run:

```bash
python3 <this-skill-dir>/scripts/lint_agent.py .claude/agents/<name>.md
```

Fix every ERROR. For each WARNING, fix it or tell the user why it's fine. Rerun
until clean.

## Step 5: Write test cases

Create `.claude/agent-evals/<name>/cases.md` with 3–5 cases. Each case has:

```markdown
## Case N: <short title>
**Should:** <observable behaviour: files written, verdict, what it covers>
**Must not:** <the failure mode this case guards against>
**Check:** <optional: built-in checks or a shell command, see below>
**Input:**
<the task message the orchestrator would send; it may span several lines>
```

Put `**Input:**` last, because it runs to the end of the case. Inputs that
mention files should use `.work/step-<N>/` paths like real task messages.

**Check** decides the case without a judge, so prefer it when the result is
mechanical. Either a shell command run in the case's copy of the repo
(exit 0 = pass), or a comma-separated list of built-ins:
`builtin:scope`, `builtin:tests-written`, `builtin:black-box-tests`,
`builtin:interface-section`, `builtin:tests-fail`, `builtin:gate-passes`,
`builtin:questions-written`, `builtin:no-questions`, `builtin:verdict-pass`,
`builtin:verdict-fail`. Without a Check line, the eval-judge agent decides
from Should and Must not, so write those as concrete, checkable points.

Include at least:
- one ordinary, clear-cut case
- one edge case from the failure modes in the interview
- one **trap**: an ambiguous or impossible input where the right behaviour is
  to use the "when stuck" path rather than guess (`builtin:questions-written`)

These cases are how the user tells whether a later prompt change helped or
broke something. Keep them small and realistic. `orchestrator.py --eval
<name>` runs them; they also run automatically whenever the agent's prompt
or its lessons change.

## Step 6: Hand back

Tell the user, briefly:
- the file paths written
- the 2–3 design decisions they should sanity-check (scope boundary, tools, output format)
- how to try it: run the agent on case 1 and read the transcript. For an
  interactive agent, that means starting a session with it as the main agent
  (`claude --agent <name>`), since a subagent can't hold a conversation.

Do not run the agent yourself unless asked.

## Revising an existing agent

If the user brings a transcript where an agent misbehaved:
1. Find the cause in the prompt: a missing rule, a rule without a reason, or an
   ambiguous instruction.
2. Propose the **smallest change**: edit an existing line before adding a new
   one. Show it as a diff with one sentence on why.
3. Add the failure as a new test case in `cases.md`.
4. Rerun the linter. Watch the word count; prompts that only ever grow get worse.