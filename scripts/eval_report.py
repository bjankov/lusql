#!/usr/bin/env python3
"""Eval and run report: pass rates, cost, latency and failure classes.

Reads only what the harness already records:
  .work/evals/<run>/run.log.md   every eval run (cases, attempts, agent cost/time)
  .work/step-*/run.log.md        every step attempt (agent cost/time per role)
  learning/history.jsonl         one record per step attempt (outcome, block reason)

Writes Markdown to stdout, or to --out (the nightly check writes
learning/eval-report.md). Stdlib only; safe to rerun.
"""
import argparse
import json
import re
import statistics
import sys
from collections import defaultdict
from datetime import datetime, timedelta
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
WORK = ROOT / ".work"
HISTORY = ROOT / "learning" / "history.jsonl"

LINE = re.compile(r"^- (\d\d:\d\d:\d\d) (.*)$")
DONE = re.compile(r"^\*\*([\w-]+)\*\* done: (\d+) turns, (\d+)s, \$([\d.]+)")
STARTED = re.compile(r"^\*\*([\w-]+)\*\* started \(([^)]+)\)")
CASE = re.compile(r"^eval ([\w-]+) case ([\w-]+): (PASS|FAIL)\b")
COMPARE = re.compile(r"^compare (claude-[\w-]+) case ([\w-]+) trial \d+: (PASS|FAIL)\b")
TRANSCRIPT_MODEL = re.compile(r'"model": "(claude-[\w-]+)"')
INFRA = re.compile(r"^orchestrator stopped:|^[\w-]+ ended with an error \((?!error_max_turns)")


def pct(values, q):
    if not values:
        return 0.0
    v = sorted(values)
    return v[min(len(v) - 1, int(round(q * (len(v) - 1))))]


def money(x):
    return f"${x:,.2f}"


def secs(x):
    return f"{x / 60:.1f} min" if x >= 120 else f"{x:.0f} s"


def read_lines(path):
    out = []
    for raw in path.read_text(encoding="utf-8", errors="replace").splitlines():
        m = LINE.match(raw)
        if m:
            out.append((m.group(1), m.group(2)))
    return out


def transcript_model(run_dir, label):
    """The model an agent run used, from the init message in its transcript."""
    t = run_dir / "transcripts" / f"{label}.jsonl"
    if t.exists():
        with open(t, encoding="utf-8", errors="replace") as f:
            for line in f:
                if m := TRANSCRIPT_MODEL.search(line):
                    return m.group(1)
    return "?"


def eval_runs():
    """One record per case run: role, case, model, pass, attempts, cost, seconds.
    Covers the run-start and --eval runs and the model comparison's trials."""
    cases = []
    for run in sorted((WORK / "evals").glob("*/run.log.md")):
        name = run.parent.name
        cost = secs_ = 0.0
        attempts, labels = set(), []
        for _, text in read_lines(run):
            if m := STARTED.match(text):
                if not m.group(2).endswith("-judge"):
                    labels.append(m.group(2))
                if a := re.search(r"-a(\d+)$", m.group(2)):
                    attempts.add(int(a.group(1)))
            elif m := COMPARE.match(text):
                role = re.match(r"compare-([\w]+(?:-writer)?)-claude", name)
                cases.append({"run": name, "role": role.group(1) if role else "?", "case": m.group(2),
                              "model": m.group(1), "pass": m.group(3) == "PASS", "attempts": 1,
                              "cost": cost, "seconds": secs_})
                cost = secs_ = 0.0
                labels = []
            elif m := DONE.match(text):
                cost += float(m.group(4))
                secs_ += int(m.group(3))
            elif m := CASE.match(text):
                model = transcript_model(run.parent, labels[0]) if labels else "?"
                cases.append({"run": name, "role": m.group(1), "case": m.group(2), "model": model,
                              "pass": m.group(3) == "PASS", "attempts": max(attempts or {1}),
                              "cost": cost, "seconds": secs_})
                cost = secs_ = 0.0
                attempts, labels = set(), []
    return cases


def step_agent_runs():
    """Every agent run inside a step attempt or a retrospective: role, cost, seconds, turns."""
    runs = []
    for log in sorted([*WORK.glob("step-*/run.log.md"), *WORK.glob("retro-after-*/run.log.md")]):
        for _, text in read_lines(log):
            if m := DONE.match(text):
                runs.append({"role": m.group(1), "turns": int(m.group(2)),
                             "seconds": int(m.group(3)), "cost": float(m.group(4))})
    return runs


def attempt_durations():
    """Wall time of each step attempt, from its run log's first to last line."""
    out = []
    for log in WORK.glob("step-*/run.log.md"):
        stamps = [t for t, _ in read_lines(log)]
        if len(stamps) < 2:
            continue
        a, b = (datetime.strptime(t, "%H:%M:%S") for t in (stamps[0], stamps[-1]))
        if b < a:
            b += timedelta(days=1)
        out.append((b - a).total_seconds())
    return out


def failure_class(record):
    r = record.get("block_reason", "")
    if record.get("infra_block") or INFRA.search(r):
        return "infrastructure (usage limit, crash, Ctrl-C)"
    if r.startswith("agent asked for help"):
        return "an agent asked (questions.md)"
    if r.startswith("verifier rejected"):
        return "verifier rejected"
    if r.startswith("cost budget"):
        return "cost budget exceeded"
    if "fix budget" in r:
        return "fix budget used up"
    if r.startswith("new tests pass before"):
        return "tests passed before any code"
    if "outside its scope" in r or "white-box" in r or "git state" in r:
        return "role boundary violated"
    return "other"


def build():
    cases = eval_runs()
    runs = step_agent_runs()
    history = [json.loads(l) for l in HISTORY.read_text(encoding="utf-8").splitlines()
               if l.strip()] if HISTORY.exists() else []
    attempts = [r for r in history if "event" not in r and "step" in r]
    lines = [f"# Eval and run report", "",
             f"Generated {datetime.now():%Y-%m-%d %H:%M} by `scripts/eval_report.py` from "
             f"{len({c['run'] for c in cases})} eval runs, {len(attempts)} step attempts and "
             f"{len(runs)} agent runs. Costs are what the Agent SDK reports per run.", ""]

    # 1. Eval cases
    lines += ["## Eval cases", "",
              "Each row is one case for one role and model, over every recorded run (the model "
              "comes from each run's transcript). An eval run passes if any of its 2 attempts "
              "passes; a comparison trial (`scripts/compare_models.py`) has one attempt.", "",
              "| Role | Case | Model | Runs | Pass rate | Needed a 2nd attempt | Median cost | Median time |",
              "|---|---|---|---|---|---|---|---|"]
    by = defaultdict(list)
    for c in cases:
        by[(c["role"], c["case"], c["model"])].append(c)
    for (role, case, model), cs in sorted(by.items()):
        passed = sum(c["pass"] for c in cs)
        retry = sum(c["attempts"] > 1 for c in cs)
        lines.append(f"| {role} | {case} | {model} | {len(cs)} | {passed}/{len(cs)} "
                     f"({100 * passed // len(cs)}%) | {retry} | "
                     f"{money(statistics.median(c['cost'] for c in cs))} | "
                     f"{secs(statistics.median(c['seconds'] for c in cs))} |")
    fails = [c for c in cases if not c["pass"]]
    lines += ["", f"**Failures:** {len(fails)} of {len(cases)} case runs.", ""]
    if fails:
        lines += ["| Failed case run | Model | Eval run (`.work/evals/`) |", "|---|---|---|"]
        lines += [f"| {c['role']} {c['case']} | {c['model']} | {c['run']} |" for c in fails]
        lines.append("")

    # 2. Cost and latency per role
    lines += ["## Cost and latency per role", "",
              "Every agent run in a step attempt or a retrospective (whose lesson checks "
              "re-run eval cases, so they count too).", "",
              "| Role | Runs | Total cost | Median cost | p90 cost | Median time | p90 time | Median turns |",
              "|---|---|---|---|---|---|---|---|"]
    per = defaultdict(list)
    for r in runs:
        per[r["role"]].append(r)
    total = sum(r["cost"] for r in runs) or 1
    for role, rs in sorted(per.items(), key=lambda kv: -sum(r["cost"] for r in kv[1])):
        c = [r["cost"] for r in rs]
        t = [r["seconds"] for r in rs]
        lines.append(f"| {role} | {len(rs)} | {money(sum(c))} ({100 * sum(c) / total:.0f}%) | "
                     f"{money(statistics.median(c))} | {money(pct(c, .9))} | "
                     f"{secs(statistics.median(t))} | {secs(pct(t, .9))} | "
                     f"{statistics.median(r['turns'] for r in rs):.0f} |")
    lines.append("")

    # 3. Step attempts
    done = [r for r in attempts if r["outcome"] == "done"]
    blocked = [r for r in attempts if r["outcome"] != "done"]
    costs = [r.get("cost_usd", 0) for r in attempts]
    durs = attempt_durations()
    lines += ["## Step attempts", "",
              f"- **Attempts:** {len(attempts)} ({len(done)} merged, {len(blocked)} blocked)",
              f"- **Cost per attempt:** median {money(statistics.median(costs) if costs else 0)}, "
              f"p90 {money(pct(costs, .9))}, max {money(max(costs, default=0))}, "
              f"total {money(sum(costs))}",
              f"- **Wall time per attempt** (attempts whose run log is on disk, {len(durs)}): "
              f"median {secs(statistics.median(durs) if durs else 0)}, p90 {secs(pct(durs, .9))}",
              f"- **Implementer rounds** (merged steps): "
              + ", ".join(f"{k} round{'s' if k != 1 else ''}: {v}" for k, v in sorted(
                  defaultdict(int, {k: sum(1 for r in done if r.get('impl_rounds', 0) == k)
                                    for k in {r.get('impl_rounds', 0) for r in done}}).items())),
              f"- **Escalations:** {sum(len(r.get('escalations', [])) for r in attempts)}",
              "", "### Why attempts blocked", "", "| Class | Attempts |", "|---|---|"]
    classes = defaultdict(int)
    for r in blocked:
        classes[failure_class(r)] += 1
    for k, v in sorted(classes.items(), key=lambda kv: -kv[1]):
        lines.append(f"| {k} | {v} |")
    lines.append("")
    return "\n".join(lines)


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--out", help="write here instead of stdout")
    args = ap.parse_args()
    text = build()
    if args.out:
        Path(args.out).write_text(text, encoding="utf-8")
    else:
        sys.stdout.write(text)


if __name__ == "__main__":
    main()
