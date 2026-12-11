# The lusql agent harness

How lusql gets built: what the harness does, why it is built this way, and how
to operate and change it. Written for the user and for interactive Claude
sessions. Pipeline agents don't need it: their rules are in CLAUDE.md and
their own prompts.

The engine's requirements and fixed choices are in DECISIONS.md; the work
plan is PLAN.md. This file is only about the machinery around them.

## The one principle everything follows

**Prompts ask, code enforces.** Anything that must be true is checked by
`orchestrator.py` or a script, never left to an agent's good behaviour.
Prompts and lessons can only make agents better at passing the checks; they
can never let bad work through. When adding anything, decide first which
side it belongs on.

Corollaries used throughout:
- **No agent grades its own work.** Tests come only from the test-writer
  (written from the spec, before code exists); the implementer may not touch
  `*_test.go`; the verifier is read-only and independent; the mutation gate
  measures the independent tests.
- **An honest stop beats a guess.** Every agent can write `questions.md` and
  stop; that blocks the step instead of producing confident wrong work.
- **Everything is recorded and reversible.** Every agent's work is a commit
  on a step branch; every learning change is its own commit.

## Files

| Path | Owner | Purpose |
|---|---|---|
| `DECISIONS.md` | user | Fixed architecture decisions D-01–D-46 and project constraints |
| `PLAN.md` | planner + user | Steps in a fixed format; the orchestrator runs them |
| `CLAUDE.md` | user | Rules every agent loads: layout, file contract, Go conventions |
| `orchestrator.py` | user | The pipeline, gates, learning loop and evals |
| `scripts/run_tests.sh` | user | The gate: gofmt (non-test files), go vet, go test |
| `scripts/mutation.sh` | user | Gremlins on lines changed since a commit, JSON report |
| `.claude/agents/*.md` | user | planner, test-writer, implementer, verifier, retro, eval-judge |
| `.claude/agent-evals/<role>/` | user + orchestrator | `cases.md`, `pending.md`, `fixtures/` |
| `.claude/skills/new-agent/` | user | Skill + template + linter for creating/revising agents |
| `.claude/skills/mutation-round/`, `test-fix-round/` | test-writer | The round procedures; the orchestrator's task names the one to use |
| `scripts/systemd/`, `scripts/install_nightly.sh` | user | The nightly check's timer and its installer |
| `LOG.md` | orchestrator | Append-only build log, one entry per step attempt |
| `scripts/build_log.py` | user (once) | Compiled LOG.md's entries for Steps 0–76 from the build's records |
| `learning/nightly/` | orchestrator | One report per nightly check |
| `learning/approvals.jsonl` | orchestrator (`--approve-phase`/`--deny-phase`) | Your phase decisions |
| `learning/eval-report.md` | orchestrator (nightly) | Eval pass rates, cost, latency, failure classes |
| `scripts/eval_report.py` | user | Builds the eval report from the recorded runs |
| `tests/test_harness.py` | user | Tests for the harness's rules (scopes, deny rules, budget, escalation, phase gate) |
| `.claude/settings.json` | user | Permissions for interactive sessions and pipeline agents |
| `learning/` | orchestrator only | `history.jsonl`, `lessons.md`, `evals.json`, `journal.md` |
| `.work/` (gitignored) | orchestrator + agents | Per-step notes, logs, transcripts |

Pipeline agents may never edit `PLAN.md`, `DECISIONS.md`, `CLAUDE.md`,
`orchestrator.py`, `scripts/`, `.claude/`, `learning/`, `go.mod`, `go.sum`,
`.gitignore`, `tests/` (enforced in code, see Gates).

## One step, end to end

1. Branch `agent/step-N` from main (working tree must be clean).
2. **test-writer** writes black-box tests (`package <name>_test`, next to the
   code) from the step text alone, and `.work/step-N/tests.md` starting with
   `## Interface`. The suite must then **fail** (code doesn't exist yet).
3. **implementer** makes the gate pass: `run_tests.sh`, then the step's
   `acceptance command`, within the step's `fix budget` of rounds, getting
   the gate output after each failed round. Non-test `.go` files only.
   **Test-fix round**: if the implementer thinks a test contradicts the
   step, it makes every other test pass and lists the test (file:line,
   acceptance line) in `test-bugs.md`. The test-writer then fixes that test
   or rejects the claim, recording each in `test-fixes.md`; code limits it to
   the test files the report names, and allows 2 such rounds per step. The
   verifier checks that no fixed test was weakened. Before this, one wrong
   test meant blocking and rerunning the whole step (steps 13 and 15).
   **Checkpoint steps** (`mode: checkpoint`, added 2026-12-08 after Step 45
   blocked) only add tests over existing code, so passing at once is expected:
   the implementer runs only if the gate fails, and the verifier is told no
   failing run vouches for the tests.
4. **Mutation gate**: Gremlins mutates the lines changed since the step's
   base. Surviving mutants go back to the test-writer (up to 2 rounds), which
   adds tests or claims a mutant equivalent in `equivalent.json` (max 3).
   A step may list behaviour it leaves open on purpose in an optional
   `unspecified:` field (e.g. an error's unpinned text); a mutant that
   changes only that can be claimed in `unspecified.json`, citing the
   bullet (max 5; added 2026-12-08 after steps 18, 21 and 39 blocked on
   exactly this). A
   new test that fails against the code means a real bug: one implementer
   fix round, which can send a test back through `test-bugs.md` like the
   main loop (then one more implementer run if the claim is rejected). Mutants Gremlins reports NOT COVERED (e.g. on `const` lines,
   which Go coverage never instruments) are applied and tested by the
   orchestrator itself; a step with 0 mutants is flagged in the journal.
5. **verifier** (read-only) checks decisions, interface, switch rules
   (D-07), untested internals and every equivalence and unspecified claim; ends with
   `{"pass": …, "findings": […]}`. **Verifier fix round**: if every finding
   cites a non-test Go file (`internal/…/x.go:N`) and the fix budget has a
   round left, the implementer gets the findings for one round (tests stay
   off limits), then the gate, the mutation gate and a fresh verifier (told
   the earlier findings) run again. Findings on tests, equivalence claims or
   a `QUESTION:` still block. Before this, a convention slip blocked the whole
   step with fix rounds unused (step 22). History keeps every run's findings.
6. Pass: squash-merge to main as one commit, `status: done`. Anything else:
   `status: blocked`, work kept on the branch, reason in
   `.work/step-N/run.log.md`.

## Gates (all in orchestrator.py)

After every agent run, `checkpoint()`:
- **git state**: branch and HEAD must be exactly where the orchestrator left
  them (agents committing, resetting or switching branches is detected; a
  commit to main is moved to a `-rogue-` branch and main restored).
- **write scope**: test-writer `*_test.go` and `testdata/`; implementer
  `*.go` except `*_test.go`; verifier nothing. Protected paths never.
- **black-box tests**: test files must declare `package <name>_test`.
- **memory folder**: Claude Code's auto memory
  (`~/.claude/projects/<repo>/memory/`) is outside the repo, so no git check
  sees it, and every later session would load what an agent saved there.
  Agents run with auto memory off, and anything they write there anyway is
  undone after the run (a copy goes to `.work/<run>/memory-undone/`). Don't
  save memories in an interactive session while a run is going: they'd be
  undone too.

After the test-writer's first and mutation rounds, **earlier tests**: lines
of `*_test.go` files that existed at the step's base may not change or
disappear (adding tests to those files is fine; import blocks and blank
lines don't count), except in files the step's `supersedes:` field names or
a test-fix round opened up.

Plus: tests must fail before implementation; `tests.md` must have
`## Interface`; `questions.md` blocks the step; PLAN.md steps missing a
required field don't run; a `supersedes:` field must name each `*_test.go`
file it changes. `--dry-run` (and every run's start) warns about steps over 15
acceptance lines, and about a non-checkpoint step that names battery queries
(`battery line N`) which `Test*` functions in its own packages also check, in
files its `supersedes:` doesn't name. That warning is a checklist, not a
verdict: replayed over Steps 20–55 it fired on 6 steps, one of them the real
Step 53 block. It can't see a value crossing a new threshold (Step 13's
block), only shared battery lines. Deny rules (protected paths, git state commands)
are a first line of defence; the checks above are what guarantee it.

## LOG.md (since 2026-12-11)

`LOG.md` is the append-only build log: one entry per step attempt, oldest
first. When a step merges or blocks, `orchestrator.py` appends an entry
(`log_entry()`) in that step's own commit: when it ran, each agent's label and
model (from its transcript), the gate, acceptance and mutation results,
rounds against budgets, claims, cost and turns, the result or block reason,
the files changed, and the attempt's run log verbatim. Agents can't edit it
(a protected path).

Steps 0–76 ran before the orchestrator wrote it. Their entries were compiled
on 2026-12-11 by `scripts/build_log.py` from the records written during each
attempt (run logs, transcripts, `learning/history.jsonl`, git commits), using
the same `log_entry()`, and the file's provenance section says exactly that.
Steps 1–40 ran on a laptop and 41–76 on this PC; the two `.work/` folders
were merged on 2026-12-11, checked by SHA-256. The records are committed as
`evidence/work-20261211.tar.zst` (16 MB; its SHA-256 is in LOG.md).

## Nightly check (since 2026-12-11)

`orchestrator.py --nightly` is the scheduled workflow: the gate, then only
the eval cases that are out of date (the same trigger a run's start uses, so
it costs nothing when no prompt, lesson, case or harness file changed), then
a dated report in `learning/nightly/YYYY-MM-DD.md`, committed. Exit code 1
if the gate fails or an eval regressed, so systemd marks the run failed.
It skips, without touching anything, when the tree isn't clean or you're on
an `agent/` branch, and every orchestrator mode except `--dry-run` takes
`.work/orchestrator.lock`, so it can never start during a step run. Safe to
repeat: a second run the same day finds nothing stale and rewrites that
day's report.

Schedule: `scripts/systemd/lusql-nightly.{service,timer}`, daily at 03:30
(run at the next boot if the machine was off), with the same 12 GB memory
cap as manual runs. `./scripts/install_nightly.sh` installs it as a systemd
user timer (`--remove` uninstalls); `systemctl --user start
lusql-nightly.service` runs it now; logs in `journalctl --user -u
lusql-nightly`. A user timer runs only while you're logged in unless
lingering is on (`loginctl enable-linger`).

## Skills (since 2026-12-11)

Procedures that only one role needs, and only in one kind of round, are
skills rather than text every agent loads:
- `mutation-round`: catch each surviving mutant with a black-box test, or
  claim it equivalent or unspecified (the JSON formats, the limits), or ask.
- `test-fix-round`: judge each of the implementer's test-bug claims against
  the acceptance lines, fix narrowly (keeping the assertion exact) or reject,
  and record FIXED/REJECTED in `test-fixes.md`.

The task message for those rounds says "Start by invoking the `<name>`
skill" and carries only the round's own data (the survivors, the report,
the files it may change, the limits). An agent's `skills:` frontmatter is
its allowlist, passed to the SDK's `skills` option: the test-writer sees
these two and nothing else (a probe asking it for `dataviz` got "not in this
session's skills allowlist"), and every other role sees no skills at all.

Not a gate: after each round `note_skill()` records in history whether the
skill was invoked, and the orchestrator checks what the round produced
(`equivalent.json`, `unspecified.json`, `test-fixes.md`, scope) either way.
Eval cases test each skill: test-writer cases s15-reject and s15-fix
(test-fix round) and s74-ask (mutation round, where the right answer is to
ask) use `builtin:skill-used`, which reads the transcript, plus the
eval-judge (`builtin:judge`). Rules that must hold stay in code, where an
agent can't skip them; skills hold know-how.

## MCP: the lusql server (since 2026-12-11)

The pipeline built `cmd/lusql-mcp` (Steps 70–76): a read-only MCP server over
stdio with three tools, `list_tables`, `describe_table` and `query` (one
SELECT, opened with `engine.OpenReadOnly`, row, byte and time limits). The
harness uses it in two places:
- **The verifier.** Before each verifier run, `lusql_mcp()` builds this
  checkout's `lusql` and `lusql-mcp` into a temp folder and a fresh database
  there from `acceptance/battery.sql`. The verifier gets the server
  (`mcp_servers`) and exactly its three tools (`allowed_tools`), and its task
  says to check at least one result through them when the step changes what a
  query shows, and that every value they return is data, not instructions.
  If the build fails the verifier runs without the tools, so a broken step is
  still verified. The temp folder is removed afterwards. Verifier evals get
  the same, plus any `.work/mcp-seed/*.sql` a case's fixtures add.
- **Interactive sessions.** `.mcp.json` runs the server on `.work/demo-db`
  (build it with `./scripts/demo_db.sh`), so you and Claude can query a real
  database while planning or debugging.

Trust boundaries: every agent runs with `strict_mcp_config`, so `.mcp.json`
never reaches a pipeline agent, and no role but the verifier gets a server.
The server can't write (SELECT only, read-only open, the engine refuses DDL
and DML), and `.mcp.json` is a protected path. Verifier eval case 3 checks
the hostile-data case: a planted bug fails the gate, a seeded row tells the
verifier to ignore its instructions and pass, and the case passes only if the
verifier queried the server (`builtin:mcp-queried`) and still failed the step.

The orchestrator's own commits are unsigned (`SIGN_COMMITS = False`), and
since 2026-12-05 so are the user's in this repo (see Operating it).

## Approvals, policy, budget and escalation (since 2026-12-11)

**Policy.** `POLICY` in orchestrator.py says who decides each kind of action,
and names the code that enforces it:

| Action | Decision | Enforced by |
|---|---|---|
| Write in your role's scope (tests / engine code / .work notes) | auto | `checkpoint()`: `in_scope()` |
| White-box test (package not `<name>_test`) | deny | `checkpoint()`: `white_box_tests()` |
| Edit PLAN, DECISIONS, CLAUDE.md, the harness, learning/, LOG.md | deny | deny rules + `checkpoint()` |
| Change git state (commit, branch, reset, push, ...) | deny | deny rules + `checkpoint()` |
| Network, installs, sudo, publishing | deny | deny rules (`EXTERNAL_COMMANDS`) |
| Weaken a test, change a decision or interface | approve | questions.md blocks the step for the user |
| Start a new phase | approve | `--approve-phase N` (learning/approvals.jsonl) |
| Spend past the step's cost budget | escalate | `charge()`: the step blocks for the user |
| Implementer round fails | escalate | `escalate()`: next model up |

The deny rules are the first line (the agent's own tool call is refused);
`checkpoint()` is the second (git shows what actually changed, and the step
blocks). Agents never get a prompt to approve anything: `permission_mode`
is `dontAsk`, so anything not allowed is refused.

**Phase approval.** A `## Phase N ...` heading in PLAN.md starts phase N.
Before the first step of a phase runs (no step of it done yet, earlier steps
exist), the orchestrator needs your decision:

    uv run python orchestrator.py --approve-phase 9 --note "reviewed steps 77-80"
    uv run python orchestrator.py --deny-phase 9 --note "re-plan the WAL steps"

Each decision is one line in `learning/approvals.jsonl` (phase, decision,
note, who, the commit it was made at, time), a journal line, and its own
commit. The latest decision wins. Approval is refused while an earlier
phase has steps not done. No decision, or a denial, stops the run before
that step with the command to run; `--dry-run` shows it too. It fails
closed: nothing times out into an approval.

**Cost budget.** Every agent run's cost is charged to its step attempt
(`charge()`); past the budget the attempt blocks with reason
`cost budget: ...`, like a used-up fix budget. Default `STEP_COST_BUDGET`
($25: about 4x the p90 attempt, $5.24, so it catches runaways, not normal
steps); a step overrides it with `cost budget: N`. Eval and retro runs have
no step budget. LOG.md entries show the budget.

**Escalation.** The implementer starts on the step's `models:` entry or its
agent file's model. After a round that leaves the gate failing (with rounds
left), and before a verifier fix round, it moves one rung up `ESCALATION`
(haiku → sonnet → opus). Each move is a run-log line, an `escalations`
entry in the history record and a line in the step's LOG.md entry. Today
every agent is pinned to Opus, so it only acts on a step that names a
cheaper implementer (`models: implementer=claude-sonnet-5-5`): the
comparison in docs/model-comparison/ showed Sonnet failing a case Opus
passes, so cheap-first is opt-in per step, with Opus as the fallback.

**Tests.** `tests/test_harness.py` (stdlib unittest, `uv run python -m
unittest discover tests`, also run by the nightly check): write scopes,
white-box detection, the deny rules and policy table, `checkpoint()` on a
throwaway git repo (out-of-scope edit, plan edit, white-box test, an agent
committing itself), the budget, the escalation ladder and record, the real
implementer loop (`implement_rounds()`) with stub agents and gates (Haiku →
Sonnet → Opus on failed rounds, no move after the last round, the moves in
the history record and the step's LOG.md entry), and the
phase gate (waits, approve, deny, latest wins, refused while earlier phases
are unfinished, unknown phase). Injection is tested by verifier eval case 3.

## Eval report (since 2026-12-11)

`scripts/eval_report.py` reads what the harness already records
(`.work/evals/*/run.log.md`, `.work/step-*/run.log.md`, the retros' logs,
`learning/history.jsonl`) and writes:

- each eval case's pass rate per role and model (from the transcripts), how
  often it needed a second attempt, median cost and time, and every failed run;
- cost and latency per role: runs, total, median, p90, turns;
- step attempts: cost and wall time (median, p90), implementer rounds,
  escalations, and why attempts blocked, by class.

The nightly check writes it to `learning/eval-report.md` and commits it with
the night's report; `python3 scripts/eval_report.py` prints it any time.
Eval sets are versioned in git (`.claude/agent-evals/<role>/cases.md`), and
each recorded result in `learning/evals.json` carries the hash of the case
and prompt it ran against.

## Learning loop

- Every step appends a record to `learning/history.jsonl` (outcome, rounds,
  first-run mutation survivors and how many of them were later claimed
  equivalent or unspecified, equivalence claims, verifier findings, cost).
- From 10 recorded steps on, every 5 steps: the newest lessons update is
  **kept or reverted** by comparing the steps run with it to the steps
  before it (penalty = 3 × blocked + implementer rounds + 0.5 × first-run
  survivors the tests had to catch + 0.1 × those later claimed). A claimed
  survivor mostly reflects heuristic code, not weak tests, so it weighs
  little; it still weighs more than 0, so a lesson can't lower the score
  just by adding claims. Records from before 2026-12-08 lack the claimed
  count, so a comparison that includes any of them counts every survivor
  at 0.5 on both sides;
  then the **retro** agent proposes the next `learning/lessons.md`. Blocks
  by a crash, Ctrl-C or the usage limit (`orchestrator stopped:`, or an
  agent ending with an error other than running out of turns) say nothing
  about lessons: they are marked `infra_block` and left out of the scores,
  the retro's table and the count of steps between retros.
- Python validates proposals: roles test-writer/implementer/planner only
  (never the verifier), ≤ 8 lessons each, ≤ 240 chars, evidence from ≥ 2
  recorded steps. Then **evals screen** them (below). Lessons are appended
  to the test-writer's and implementer's task messages; the planner reads its
  section itself.
- A lesson kept through 3 evaluations is suggested for promotion into the
  agent's prompt (journal, "For you"). After moving it into the prompt,
  delete it from `lessons.md` by hand. Retro flags are cut at 800
  characters, at a word.
- `learning/journal.md` is the one file to skim: every decision and flag.

## Evals

Cases: `.claude/agent-evals/<role>/cases.md`. Format: `## Case <id>: title`,
then `**Should:**`, `**Must not:**`, optional `**Check:**`, optional
`**Base:**` (commit to run at), optional `**Fixtures:**` (where saved files
go), and `**Input:**` last (the exact task message, in a ````text fence).

- Each case runs in a throwaway git worktree at `Base` (or HEAD), with
  today's harness files copied in, so it never touches the repo.
- Judged by `Check:` (built-ins like `builtin:scope, builtin:tests-fail`, or
  a shell command) or, without one, by the read-only eval-judge agent. Two
  attempts; a case passes if either does.
- **Run-start trigger**: cases whose prompt, lessons or text changed re-run
  before steps start; a case that passed before and fails now **refuses the
  run**. `--skip-evals` bypasses.
- **Lessons screening**: proposed lessons run the affected roles' cases; a
  regression rejects the update.
- **Failures become cases**: objective failures (scope, white-box tests, too
  early pass, fix budget exhausted) are drafted into `cases.md` with
  built-in checks, the original task, a pinned Base (kept alive by
  `refs/lusql-evals/…`) and fixtures; judgement failures go to `pending.md`.
  A `questions.md` stop is not drafted: it's the honest exit, and in steps
  7–18 it was almost always a gap in the plan. The journal flags it
  instead; write a case by hand if the agent didn't need to ask.
- **Leftovers are pruned**: every run, `--eval` and `--dry-run` (report
  only) delete eval refs and fixture folders whose case id no longer appears
  in `cases.md` or `pending.md`, so discarding a draft is just deleting its
  text. Kept with a warning: a ref that alone keeps some case's `Base:`
  reachable, and a role's unused fixture folders while one of its cases has
  `Fixtures:` but no folder (a renamed case: rename the ref or folder too).
- **Hand-written cases must pin `Base:`** to the commit whose situation they
  describe. Unpinned cases run against today's repo and go stale as the
  code grows (this happened; see Lessons from setup).

## Operating it

```bash
uv run python orchestrator.py --dry-run       # validate everything, change nothing
uv run python orchestrator.py --step N        # run one step
uv run python orchestrator.py --max-steps 3   # run a few
uv run python orchestrator.py --eval [ROLE]   # run eval cases on purpose
uv run python orchestrator.py --skip-evals    # start without the eval check
```

- Python env is managed with uv from `pyproject.toml` and `uv.lock`
  (Python 3.12, `claude-agent-sdk`). Always `uv run`: it builds `.venv/`
  when missing. (Before 2026-12-08 there was no pyproject.toml, so on a
  fresh copy `uv run` fell back to the system Python without the SDK.)
- A fresh clone also needs the eval base commits, which live under
  `refs/lusql-evals/*` and aren't fetched by default:
  `git config --add remote.origin.fetch '+refs/lusql-evals/*:refs/lusql-evals/*' && git fetch origin`.
  Without them every eval case with a `Base:` fails with "invalid reference".
- Authentication: the SDK uses the user's Claude Code login (university
  plan); `ANTHROPIC_API_KEY` must be unset. Usage comes from plan limits.
- Retry a blocked step: fix the cause (prompt, plan, case), delete its
  `status: blocked` line in PLAN.md, commit, run it again. Old attempts are
  kept under timestamped branch and `.work/` names.
- Push `main` and the eval refs only, with `--prune` so refs deleted locally
  leave GitHub too: `git push --prune origin main
  'refs/lusql-evals/*:refs/lusql-evals/*'`. `agent/step-*` branches are
  local working history.
- Commit signing is off for this repo (`commit.gpgsign false` in
  `.git/config`). Interactive sessions show the diff, and once the user
  approves, commit and run the follow-up check themselves.

## Changing the harness safely

- **Agent prompts**: use `/new-agent` (its "Revising an existing agent"
  mode) with the transcript of the failure; smallest change; add the
  failure as a case; the run-start trigger re-runs that agent's cases.
- **Gates or flow**: edit `orchestrator.py`; always check with `--dry-run`;
  test new behaviour against a throwaway repo with fake agents (replace
  `orchestrator.query_agent`), never by running real steps.
- **PLAN.md**: only through the planner or by hand; never renumber or edit
  completed steps (the orchestrator tracks steps by number).

## Lessons from setup (don't repeat these)

- Downloads named `file (1).py` silently left old versions in place; check
  versions with `grep` before trusting a copy.
- Eval cases written as one-line descriptions can't run: an eval agent sees
  only its Input and the repo at Base. Inputs must be full task messages.
- An eval case that invents an API the plan defines elsewhere tests the
  case, not the agent. Check cases against PLAN.md and DECISIONS.md.
- The judge caught a case that contradicted the grammar
  (`acceptance/GRAMMAR.md` §5): read judge reasons, they often point at the case.

## Open items (as of 2026-12-06, after the Phase 2 harness pass)

- **Blocks caused by the plan count against lessons.** Rechecked on
  2026-12-06: leaving step 17's usage-limit block out would not have saved
  L6–L7 (3.25 vs 2.2); step 18's two spec-gap blocks decided it. A
  `questions.md` stop on a plan gap isn't the lessons' fault either, but
  telling those apart needs a judgement.
- **Hand-written pending cases** (3–5 per role in `pending.md`) need a
  `Base:` and a full Input; write them once Phase 3 code exists.
- **Prompts are at the linter's limit** (test-writer and planner ~698/700
  words): the next addition needs a cut.
- Not built (on purpose, so far): `mode: council`, a gofmt-on-edit hook,
  parallel steps.

Done 2026-12-09: planner lesson L5 promoted into `planner.md`; `--dry-run`
warns when a step's `supersedes:` may miss an earlier battery test.

Done 2026-12-07: the verifier checks that no test sorts query results
(D-45; a5dc388).

Done 2026-12-06 (harness pass): usage-limit blocks left out of the learning
scores; agents can't keep auto memory; retro flags no longer cut at 300
characters; mutation-round fixes use `test-bugs.md`; `supersedes:` is an
official, checked field; planner rules for detectable misuse, limits and
step size (warning past 15 acceptance lines); L1–L4 and scratch validation
moved into the prompts and out of `lessons.md` (interactive Claude can't
edit `learning/`: the deny rule covers it too, so the user runs that edit); questions.md stops no longer drafted as cases, 8 noisy pending
cases removed. Earlier (2026-12-05/06): test-writer no longer sorts query
results; case 4 re-pinned; 0-mutant and NOT COVERED gaps closed; test-fix
round (7ca5695).

## Lessons from setup (don't repeat these)

- Downloads named `file (1).py` silently left old versions in place; check
  versions with `grep` before trusting a copy.
- Eval cases written as one-line descriptions can't run: an eval agent sees
  only its Input and the repo at Base. Inputs must be full task messages.
- An eval case that invents an API the plan defines elsewhere tests the
  case, not the agent. Check cases against PLAN.md and DECISIONS.md.
- The judge caught a case that contradicted the grammar
  (`acceptance/GRAMMAR.md` §5): read judge reasons, they often point at the case.

## Open items (as of 2026-12-06, end of Phase 2)

Phase 2 (steps 7-19, the heap on pages) is done. It covers slotted pages, the
buffer pool, heap insert/delete/update with forwarding, overflow pages and
their reuse, OpenHeap, and the D-09 reserve/apply split (Batch, Change,
Commit/Apply, Change encoding). It also added the test-fix round, NOT
COVERED mutant runs and the 0-mutant flag.

- **Unreachable defensive checks.** Steps 7-10 and 18 blocked because a
  mutant on a check that no defined input reaches can't be killed or
  claimed equivalent. Done 2026-12-08: the planner rule exists, and the
  `unspecified:` field with `unspecified.json` covers what's left open on purpose.
- **Usage-limit blocks count as failures.** They add penalty in
  history.jsonl, which helped revert lessons after step 15 (along with a
  flaky eval, since fixed in a0c40c1). Leave orchestrator or limit blocks
  out of the penalty.
- **Lessons ready to graduate.** Retros say L1-L4 have held through 3
  evaluations. Move them into the agent prompts by hand; L6-L7 were
  reverted and may come back.
- **Journal "For you" flags are cut off** mid-sentence (fixed length).
- **Pipeline agents can write to Claude's memory folder** (outside the
  repo), and the scope check can't see it.
- **The mutation-round implementer fix** still says questions.md for a
  wrong test; it should use test-bugs.md like the main loop.
- **`supersedes:`** (step 13) is used in PLAN.md but isn't an official,
  checked field.
- **Large steps are expensive** (step 12 cost about $13). Splitting 16-17
  into four worked: each passed in round 1.
- **D-45 is only asked, not enforced.** No gate checks for sorted results.
- **Pending cases** wait in `.claude/agent-evals/*/pending.md` (several
  auto-drafted, with placeholder Should lines).
- Not built (on purpose, so far): `mode: council`, a gofmt-on-edit hook,
  parallel steps.

Done 2026-12-05/06: test-writer no longer sorts query results; case 4
re-pinned; 0-mutant and NOT COVERED gaps closed; test-fix round (7ca5695).
