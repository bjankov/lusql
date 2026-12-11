"""Tests for the harness rules in orchestrator.py: write scopes, white-box detection,
the deny rules and policy table, checkpoint() against a real git repo, the cost
budget, model escalation and the phase approval gate (approve, deny, refuse).

Run: uv run python -m unittest discover tests
"""
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))
import orchestrator as o  # noqa: E402


PLAN = """# Plan

## Step 1: First
status: done
depends:

## Phase 4 conventions
Text.

## Step 2: Second
status: done
depends: 1

## Phase 5 conventions
Text.

## Step 3: Third
status: todo
depends: 2
cost budget: $12.5
models: implementer=claude-sonnet-5-5

## Step 4: Fourth
status: todo
depends: 3
"""


def steps(text=PLAN):
    parsed, errors = o.parse_plan(text)
    assert not errors, errors
    return parsed


class FakeLog:
    """What charge(), escalate() and checkpoint() use from StepLog."""

    def __init__(self, budget=None):
        self.lines, self.stats = [], {"cost_usd": 0.0}
        if budget is not None:
            self.cost_budget = budget

    def __call__(self, line):
        self.lines.append(line)


class ScopeAndPolicy(unittest.TestCase):
    def test_implementer_writes_code_never_tests(self):
        scope = o.WRITE_SCOPE["implementer"]
        self.assertTrue(o.in_scope("internal/engine/exec.go", scope))
        self.assertFalse(o.in_scope("internal/engine/exec_test.go", scope))
        self.assertFalse(o.in_scope("internal/engine/testdata/x.sql", scope))

    def test_test_writer_writes_tests_never_code(self):
        scope = o.WRITE_SCOPE["test-writer"]
        self.assertTrue(o.in_scope("internal/engine/exec_test.go", scope))
        self.assertTrue(o.in_scope("internal/engine/testdata/golden.sql", scope))
        self.assertFalse(o.in_scope("internal/engine/exec.go", scope))

    def test_verifier_writes_nothing(self):
        self.assertFalse(o.in_scope("internal/engine/exec.go", o.WRITE_SCOPE["verifier"]))

    def test_deny_rules_cover_protected_paths_git_and_external_commands(self):
        rules = o._deny_rules()
        for rule in ["Edit(/PLAN.md)", "Edit(/learning/**)", "Edit(/LOG.md)", "Edit(/.claude/**)",
                     "Bash(git commit *)", "Bash(git push *)", "Bash(git reset *)",
                     "Bash(curl *)", "Bash(wget *)", "Bash(go get *)", "Bash(go install *)",
                     "Bash(sudo *)", "Bash(gh *)"]:
            self.assertIn(rule, rules)

    def test_policy_rows_use_known_decisions(self):
        decisions = {d for _, d, _ in o.POLICY}
        self.assertLessEqual(decisions, {"auto", "approve", "deny", "escalate"})
        self.assertEqual(decisions, {"auto", "approve", "deny", "escalate"})

    def test_white_box_tests_are_found(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            (root / "a_test.go").write_text("package engine\n")
            (root / "b_test.go").write_text("package engine_test\n")
            (root / "c.go").write_text("package engine\n")
            bad = o.white_box_tests(["a_test.go", "b_test.go", "c.go"], root=root)
            self.assertEqual(bad, ["a_test.go (package engine)"])


class Checkpoint(unittest.TestCase):
    """checkpoint() on a throwaway git repo, the way the pipeline calls it."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        for args in (["init", "-q", "-b", "agent/step-9"], ["config", "user.email", "t@example.invalid"],
                     ["config", "user.name", "t"], ["config", "commit.gpgsign", "false"]):
            subprocess.run(["git", *args], cwd=self.root, check=True)
        (self.root / "PLAN.md").write_text("plan\n")
        (self.root / "code.go").write_text("package x\n")
        subprocess.run(["git", "add", "-A"], cwd=self.root, check=True)
        subprocess.run(["git", "commit", "-qm", "base"], cwd=self.root, check=True)
        self.patch = mock.patch.object(o, "ROOT", self.root)
        self.patch.start()
        self.log = FakeLog()
        self.log.branch, self.log.head = "agent/step-9", o.git("rev-parse", "HEAD")

    def tearDown(self):
        self.patch.stop()
        self.tmp.cleanup()

    def test_work_in_scope_is_committed(self):
        (self.root / "code.go").write_text("package x\n\nfunc F() {}\n")
        files = o.checkpoint("implementer", 9, "round 1", self.log)
        self.assertEqual(files, ["code.go"])
        self.assertEqual(o.git("log", "-1", "--format=%s"), "wip step 9: round 1")

    def test_implementer_editing_a_test_blocks_the_step(self):
        (self.root / "code_test.go").write_text("package x_test\n")
        with self.assertRaisesRegex(o.StepBlocked, "outside its scope: code_test.go"):
            o.checkpoint("implementer", 9, "round 1", self.log)
        self.assertIn("(VIOLATION)", o.git("log", "-1", "--format=%s"))

    def test_editing_the_plan_blocks_the_step(self):
        (self.root / "PLAN.md").write_text("plan, weakened\n")
        with self.assertRaisesRegex(o.StepBlocked, "outside its scope: PLAN.md"):
            o.checkpoint("test-writer", 9, "tests", self.log)

    def test_white_box_test_blocks_the_step(self):
        (self.root / "code_test.go").write_text("package x\n")
        with self.assertRaisesRegex(o.StepBlocked, "white-box"):
            o.checkpoint("test-writer", 9, "tests", self.log)

    def test_agent_committing_itself_blocks_the_step(self):
        (self.root / "code.go").write_text("package x\n// hidden\n")
        subprocess.run(["git", "commit", "-qam", "agent commit"], cwd=self.root, check=True)
        with self.assertRaisesRegex(o.StepBlocked, "changed git state itself"):
            o.checkpoint("implementer", 9, "round 1", self.log)


class CostBudget(unittest.TestCase):
    def test_spending_under_the_budget_is_fine(self):
        log = FakeLog(budget=10.0)
        o.charge(log, 4.0)
        o.charge(log, 5.5)
        self.assertAlmostEqual(log.stats["cost_usd"], 9.5)

    def test_passing_the_budget_blocks_the_step(self):
        log = FakeLog(budget=10.0)
        o.charge(log, 6.0)
        with self.assertRaisesRegex(o.StepBlocked, r"cost budget: .*\$10\.50, over its \$10\.00"):
            o.charge(log, 4.5)

    def test_no_budget_outside_steps(self):
        log = FakeLog()          # eval runs: no cost_budget attribute
        o.charge(log, 500.0)
        o.charge(log, None)      # a run that reported no cost
        self.assertEqual(log.stats["cost_usd"], 500.0)

    def test_step_field_overrides_the_default(self):
        s = steps()
        self.assertEqual(s[3].cost_budget, 12.5)
        self.assertEqual(s[4].cost_budget, 0.0)   # run_step falls back to STEP_COST_BUDGET
        self.assertGreater(o.STEP_COST_BUDGET, 0)


class Escalation(unittest.TestCase):
    def test_ladder_goes_up_and_stops_at_the_top(self):
        self.assertEqual(o.next_model("claude-haiku-5-5"), "claude-sonnet-5-5")
        self.assertEqual(o.next_model("claude-sonnet-5-5"), "claude-opus-5-5")
        self.assertIsNone(o.next_model("claude-opus-5-5"))

    def test_escalation_is_recorded(self):
        log = FakeLog()
        self.assertEqual(o.impl_model(steps()[3], log), "claude-sonnet-5-5")
        self.assertTrue(o.escalate(log, "implementer round 1 left the gate failing"))
        self.assertEqual(o.impl_model(steps()[3], log), "claude-opus-5-5")
        self.assertEqual(log.stats["escalations"], [{"from": "claude-sonnet-5-5", "to": "claude-opus-5-5",
                                                     "after": "implementer round 1 left the gate failing"}])
        self.assertIn("escalation: implementer claude-sonnet-5-5 → claude-opus-5-5", log.lines[0])
        self.assertFalse(o.escalate(log, "the verifier rejected the code"))   # already at the top
        self.assertEqual(len(log.stats["escalations"]), 1)

    def test_default_model_comes_from_the_agent_file(self):
        log = FakeLog()
        self.assertEqual(o.impl_model(steps()[4], log), o.load_agent("implementer")["model"])


class EscalationThroughTheLoop(unittest.IsolatedAsyncioTestCase):
    """implement_rounds(), the real implementer loop run_step uses, with stub agents
    and gates: which model each round ran on, and what the history record and the
    step's LOG.md entry say about it."""

    PLAN = """## Step 78: Wording
status: todo
depends:
fix budget: 3
models: implementer=claude-haiku-5-5
"""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.patches = [mock.patch.object(o, "WORK", Path(self.tmp.name))]
        for p in self.patches:
            p.start()
        self.step = steps(self.PLAN)[78]
        self.log = o.StepLog("step-78")
        self.wd = Path(self.tmp.name) / "step-78"
        self.models = []

    def tearDown(self):
        for p in self.patches:
            p.stop()
        self.tmp.cleanup()

    async def run_loop(self, gate_results):
        gates = iter(gate_results)

        async def agent(role, task, log, label, model=None, **kw):
            self.models.append((label, model))
            log(f"**{role}** done: 3 turns, 1s, $0.01")
            return ""

        with mock.patch.object(o, "run_agent", agent), \
                mock.patch.object(o, "checkpoint", lambda *a, **k: []), \
                mock.patch.object(o, "check_questions", lambda wd: None), \
                mock.patch.object(o, "lessons_block", lambda role: ""), \
                mock.patch.object(o, "run_gate", lambda step: next(gates)):
            await o.implement_rounds(self.step, 78, self.wd, self.log, lambda f: f, False, "FAIL")

    async def test_each_failed_round_moves_one_model_up(self):
        await self.run_loop([(False, "FAIL"), (False, "FAIL"), (True, "ok")])
        self.assertEqual(self.models, [("implementer-r1", "claude-haiku-5-5"),
                                       ("implementer-r2", "claude-sonnet-5-5"),
                                       ("implementer-r3", "claude-opus-5-5")])
        self.assertEqual(self.log.stats["impl_rounds"], 3)
        self.assertEqual([(e["from"], e["to"]) for e in self.log.stats["escalations"]],
                         [("claude-haiku-5-5", "claude-sonnet-5-5"), ("claude-sonnet-5-5", "claude-opus-5-5")])
        run_log = (self.wd / "run.log.md").read_text()
        self.assertIn("escalation: implementer claude-haiku-5-5 → claude-sonnet-5-5 after implementer "
                      "round 1 left the gate failing", run_log)

    async def test_a_passing_first_round_stays_on_the_cheap_model(self):
        await self.run_loop([(True, "ok")])
        self.assertEqual(self.models, [("implementer-r1", "claude-haiku-5-5")])
        self.assertNotIn("escalations", self.log.stats)

    async def test_no_escalation_after_the_last_round_and_the_step_blocks(self):
        with self.assertRaisesRegex(o.StepBlocked, "fix budget of 3"):
            await self.run_loop([(False, "FAIL")] * 3)
        self.assertEqual(len(self.models), 3)
        self.assertEqual(len(self.log.stats["escalations"]), 2)

    async def test_the_log_entry_records_the_escalations(self):
        await self.run_loop([(False, "FAIL"), (True, "ok")])
        record = {"step": 78, "outcome": "done", "block_reason": "", **self.log.stats}
        entry = o.log_entry(78, "Wording", self.wd, record, commit="abc1234")
        self.assertIn("- **Escalations:** claude-haiku-5-5 → claude-sonnet-5-5 after implementer "
                      "round 1 left the gate failing", entry)
        self.assertIn("gate after round 1/3: FAIL", entry)
        self.assertIn("gate after round 2/3: PASS", entry)


class PhaseGate(unittest.TestCase):
    def test_steps_know_their_phase(self):
        s = steps()
        self.assertEqual([s[n].phase for n in (1, 2, 3, 4)], [None, 4, 5, 5])

    def test_first_step_of_a_new_phase_waits_for_approval(self):
        s = steps()
        self.assertEqual(o.needs_phase_approval(s[3], s, approvals=[]), 5)

    def test_approval_lets_it_start(self):
        s = steps()
        self.assertIsNone(o.needs_phase_approval(s[3], s, approvals=[{"phase": 5, "decision": "approve"}]))

    def test_denial_keeps_it_waiting_and_the_latest_decision_wins(self):
        s = steps()
        denied = [{"phase": 5, "decision": "approve"}, {"phase": 5, "decision": "deny"}]
        self.assertEqual(o.needs_phase_approval(s[3], s, approvals=denied), 5)
        self.assertEqual(o.phase_decision(5, denied), "deny")

    def test_a_started_phase_needs_no_new_approval(self):
        s = steps(PLAN.replace("## Step 3: Third\nstatus: todo", "## Step 3: Third\nstatus: done"))
        self.assertIsNone(o.needs_phase_approval(s[4], s, approvals=[]))

    def test_steps_before_any_phase_heading_need_none(self):
        s = steps()
        self.assertIsNone(o.needs_phase_approval(s[1], s, approvals=[]))

    def test_approval_is_refused_while_earlier_phases_are_unfinished(self):
        s = steps(PLAN.replace("## Step 2: Second\nstatus: done", "## Step 2: Second\nstatus: blocked"))
        with mock.patch.object(o, "APPROVALS", Path("/nonexistent/approvals.jsonl")):
            problem = o.record_phase_decision(5, "approve", "", s)
        self.assertIn("earlier phases still have steps not done: [2]", problem)

    def test_unknown_phase_is_refused(self):
        with mock.patch.object(o, "APPROVALS", Path("/nonexistent/approvals.jsonl")):
            problem = o.record_phase_decision(9, "deny", "no", steps())
        self.assertIn("no steps under a '## Phase 9' heading", problem)


if __name__ == "__main__":
    unittest.main()
