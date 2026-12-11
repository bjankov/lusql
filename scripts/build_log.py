"""Compile LOG.md for Steps 0-76 from the records the orchestrator wrote during the build.

Run once, on 2026-12-11. Until then orchestrator.py kept a run log per step attempt
(.work/step-N[.time]/run.log.md), every agent transcript, learning/history.jsonl and
a git commit per outcome, but no LOG.md. This script reads those records without
changing them and writes one entry per attempt with orchestrator.log_entry(), the
same function the orchestrator now calls when a step merges or blocks. Nothing in
an entry comes from anywhere else.

    uv run python scripts/build_log.py   # refuses if LOG.md exists
"""
import collections
import re
import subprocess
import sys
from datetime import datetime
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))
import orchestrator as o  # noqa: E402


def git(*args):
    return subprocess.run(["git", *args], cwd=o.ROOT, capture_output=True, text=True, check=True).stdout


def step_commits():
    """{n: [(sha, subject, time, kind)]} for 'Step N: ...' and 'Step N blocked: ...' commits."""
    out = collections.defaultdict(list)
    for line in git("log", "--reverse", "--format=%h%x09%at%x09%s").splitlines():
        sha, at, subj = line.split("\t", 2)
        m = re.match(r"Step (\d+)( blocked)?: ", subj)
        if m:
            out[int(m[1])].append((sha, subj, datetime.fromtimestamp(int(at)),
                                   "blocked" if m[2] else "done"))
    return out


def main():
    if o.LOG_MD.exists():
        sys.exit("LOG.md exists; it is append-only, so this script won't rewrite it.")
    records = collections.defaultdict(list)
    for r in o.load_history():
        if "event" not in r and "step" in r:
            records[r["step"]].append(r)
    commits = step_commits()
    dirs = collections.defaultdict(list)
    for d in o.WORK.iterdir():
        m = re.fullmatch(r"step-(\d+)(?:\.(\d{8}-\d{6}))?", d.name)
        if m and d.is_dir():
            dirs[int(m[1])].append((m[2] or "99999999-999999", d))
    entries = []
    for n in sorted(dirs):
        attempts = [d for _, d in sorted(dirs[n])]
        recs = {"done": [r for r in records[n] if r["outcome"] == "done"],
                "blocked": [r for r in records[n] if r["outcome"] != "done"]}
        for k, d in enumerate(attempts, 1):
            log = (d / "run.log.md").read_text(encoding="utf-8", errors="replace") \
                if (d / "run.log.md").exists() else ""
            kind = "done" if " DONE: " in log else "blocked" if " BLOCKED: " in log else None
            mtime = datetime.fromtimestamp((d / "run.log.md").stat().st_mtime) if log else None
            # Its history record: the next one of the same outcome, unless none was
            # written (an attempt whose process died before record_history).
            commit = next((c for c in commits[n] if c[3] == kind and mtime
                           and abs((c[2] - mtime).total_seconds()) < 180), None)
            record = recs[kind].pop(0) if kind and recs[kind] and commit else None
            files = [f for f in git("show", "--name-only", "--format=", commit[0]).splitlines()
                     if f] if commit and kind == "done" else []
            plan = git("show", f"{commit[0]}:PLAN.md") if commit else o.PLAN.read_text(encoding="utf-8")
            step = o.parse_plan(plan)[0].get(n)
            title = step.title if step else re.search(r"Step \d+: (.*?) \(branch", log).group(1)
            entry = o.log_entry(n, title, d, record, files=files, commit=commit[:2] if commit else None,
                                accept_cmd=step.accept_cmd if step else "",
                                attempt=k, attempts=len(attempts))
            start = re.search(r"\*\*When:\*\* (\S+ \S+)", entry).group(1)
            entries.append((start, n, k, entry))
        left = sum(len(v) for v in recs.values())
        if left:
            print(f"warning: step {n}: {left} history record(s) matched no attempt folder")
    entries.sort()
    step0 = git("log", "--format=%h%x09%ad%x09%s", "--date=format:%Y-%m-%d %H:%M",
                "--grep", "^Step 0: ").strip().split("\t")
    head = f"""# LOG.md: the build log

Append-only: one entry per step attempt, oldest first. New entries are added at the
end by `orchestrator.py` as each step merges or blocks; earlier entries are never
rewritten.

## Provenance (read this first)

- **Steps 1-76 ran from 2026-12-05 to 2026-12-11** under `orchestrator.py`. During
  every attempt it wrote, as it went: a timestamped run log
  (`.work/step-N/run.log.md`; earlier attempts of the same step under
  `.work/step-N.<time>/`), the full transcript of every agent
  (`.work/step-N/transcripts/`), a record in `learning/history.jsonl`, and a git
  commit for the outcome (`Step N: ...` or `Step N blocked: ...`).
- **Until 2026-12-11 it did not also write this file.** On 2026-12-11 the entries
  below were compiled from those records by `scripts/build_log.py`, which reads
  them without changing them. Each entry quotes its attempt's run log verbatim and
  adds only facts read from the same attempt's transcripts (models), history
  record (rounds, cost) and commit (files, PLAN.md's acceptance command). Nothing
  was written from memory, and no record was edited.
- **Steps 1-40 ran on a laptop and Steps 41-76 on a desktop PC.** Their `.work/`
  folders were merged on 2026-12-11 (files copied with their timestamps and checked
  by SHA-256; 870 macOS `._*` metadata files from the copy were left out).
- **Three attempts have no history record:** Step 1's first attempt stopped at once
  on a missing Python module (its run log says so, but no record was written), and
  two Step 46 attempts end right after the gate passed, during the mutation run,
  with no outcome: the process was killed then, when mutation runs were using
  enough memory for the OS to kill processes (the incident behind the 12 GB cap).
  Their entries say what the run log shows instead of guessing an outcome.
- **The records themselves are in `evidence/work-20261211.tar.zst`** (`.work/` is
  gitignored): every run log, transcript, note and mutation report, with the
  files' original timestamps; the gremlins `scratch/` copies and the demo
  database are left out. SHA-256
  `2796324c69e0be09d30209612bc66100c063d624f2a623cb70ccf906eec3b54f`. Unpack with
  `zstd -dc evidence/work-20261211.tar.zst | tar -xf -` (it creates `.work/`).
- **Step 0** (Go module, baseline test, the harness itself) was done by hand in an
  interactive session, not by the orchestrator: commit `{step0[0]}` on {step0[1]}.
- What the learning loop decided (retros, lesson evaluations, eval runs) is in
  `learning/journal.md` and `learning/history.jsonl`, not here.

"""
    with open(o.LOG_MD, "w", encoding="utf-8") as f:
        f.write(head)
        for _, _, _, e in entries:
            f.write(e)
    print(f"wrote {o.LOG_MD.name}: {len(entries)} entries")


if __name__ == "__main__":
    main()
