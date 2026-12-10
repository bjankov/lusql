"""Controlled model comparison for one agent role on its eval cases.

Runs every eval case of ROLE TRIALS times on each model, with the same
prompt, lessons, cases and checks, and records every single attempt (no
"pass if any attempt passes"). It changes nothing in the repo: no
learning/evals.json update, no commits. Results go to
docs/model-comparison/<role>-<timestamp>.json and a markdown summary next to it;
transcripts stay in .work/evals/compare-<role>-<model>-<timestamp>/.

    uv run python scripts/compare_models.py implementer 3 claude-sonnet-5-5 claude-opus-5-5
"""
import asyncio
import json
import sys
import time
from datetime import datetime
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT))
import orchestrator as o  # noqa: E402

OUT = ROOT / "docs" / "model-comparison"


async def main(role, trials, models):
    cases = o.parse_cases(role)
    lessons = o.lessons_block(role) if role in o.LESSON_ROLES else ""
    stamp = f"{datetime.now():%Y%m%d-%H%M%S}"
    real_load = o.load_agent
    rows = []
    for model in models:
        # Same prompt and tools; only the model differs.
        o.load_agent = lambda r, m=model: {**real_load(r), "model": m} if r == role else real_load(r)
        log = o.StepLog(f"evals/compare-{role}-{model}-{stamp}")
        for c in cases:
            for t in range(1, trials + 1):
                before = log.stats["cost_usd"]
                start = time.monotonic()
                ok, why = await o._run_case_once(role, c, lessons, log, f"{role}-{c.id}-t{t}")
                rows.append({"model": model, "case": c.id, "trial": t, "pass": ok,
                             "seconds": round(time.monotonic() - start, 1),
                             "cost_usd": round(log.stats["cost_usd"] - before, 4),
                             "reason": why[:600]})
                log(f"compare {model} case {c.id} trial {t}: {'PASS' if ok else 'FAIL'}")
    o.load_agent = real_load

    OUT.mkdir(parents=True, exist_ok=True)
    meta = {"role": role, "trials": trials, "models": models, "time": stamp,
            "prompt_sha": o._fingerprint((o.AGENTS_DIR / f"{role}.md").read_text(encoding="utf-8")),
            "cases": [c.id for c in cases], "attempts": rows}
    (OUT / f"{role}-{stamp}.json").write_text(json.dumps(meta, indent=2) + "\n", encoding="utf-8")

    lines = [f"# {role}: {' vs '.join(models)} ({stamp})", "",
             f"{trials} trials per case and model; every attempt counts. "
             "Cost includes the eval-judge where a case has no built-in check.", "",
             "| Case | " + " | ".join(models) + " |", "|---|" + "---|" * len(models)]
    for c in cases:
        cells = []
        for m in models:
            rs = [r for r in rows if r["model"] == m and r["case"] == c.id]
            cells.append(f"{sum(r['pass'] for r in rs)}/{len(rs)}")
        lines.append(f"| {c.id} | " + " | ".join(cells) + " |")
    tot = []
    for m in models:
        rs = [r for r in rows if r["model"] == m]
        tot.append(f"{sum(r['pass'] for r in rs)}/{len(rs)}, ${sum(r['cost_usd'] for r in rs):.2f}, "
                   f"{sum(r['seconds'] for r in rs) / max(len(rs), 1):.0f}s avg")
    lines += ["| **total (pass, cost, time)** | " + " | ".join(tot) + " |", "", "## Failures", ""]
    lines += [f"- {r['model']} · {r['case']} · trial {r['trial']}: {r['reason']}" for r in rows if not r["pass"]]
    (OUT / f"{role}-{stamp}.md").write_text("\n".join(lines) + "\n", encoding="utf-8")
    print("\n".join(lines))


if __name__ == "__main__":
    if len(sys.argv) < 4:
        sys.exit(__doc__)
    asyncio.run(main(sys.argv[1], int(sys.argv[2]), sys.argv[3:]))
