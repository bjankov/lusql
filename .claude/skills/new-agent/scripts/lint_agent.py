#!/usr/bin/env python3
"""Lint a subagent definition file (.claude/agents/<name>.md).

Usage:
    python3 lint_agent.py <agent.md> [<agent.md> ...] [--work-dir .work/]

--work-dir: also warn if an agent never mentions this folder.

Exit code 0 if no errors (warnings allowed), 1 otherwise.
Standard library only.
"""
import re
import sys
from pathlib import Path

WARN_WORDS = 400
MAX_WORDS = 700

REQUIRED_SECTIONS = {
    "inputs": r"^##\s+inputs?\b",
    "process": r"^##\s+(process|steps|workflow)\b",
    "rules": r"^##\s+(rules|constraints)\b",
    "stuck path": r"^##\s+.*\bstuck\b",
    "done checklist": r"^##\s+.*\bdone\b",
}

FILLER = [
    "best practices", "be thorough", "high quality", "high-quality",
    "world-class", "world class", "10x", "you are an expert",
    "as an expert", "seasoned", "ensure quality", "top-notch",
    "cutting-edge", "make sure to always", "do your best",
]

READ_ONLY_HINTS = ("verifier", "reviewer", "auditor", "judge", "critic")
WRITE_TOOLS = {"edit", "write", "multiedit", "notebookedit"}
REASON_MARKERS = re.compile(
    r"\b(so|because|since|otherwise|to avoid|to keep|to prevent|which|"
    r"that way|or else)\b|—",
    re.IGNORECASE,
)


def parse_frontmatter(text):
    m = re.match(r"^---\s*\n(.*?)\n---\s*\n?(.*)$", text, re.DOTALL)
    if not m:
        return None, text
    fm = {}
    for line in m.group(1).splitlines():
        if ":" in line and not line.startswith((" ", "\t", "#")):
            k, v = line.split(":", 1)
            fm[k.strip()] = v.strip().strip("\"'")
    return fm, m.group(2)


def section(body, pattern):
    """Return text of the first ## section whose heading matches pattern."""
    lines = body.splitlines()
    out, inside = [], False
    for line in lines:
        if line.startswith("## "):
            if inside:
                break
            inside = re.match(pattern, line, re.IGNORECASE) is not None
            continue
        if inside:
            out.append(line)
    return "\n".join(out) if inside or out else None


def strip_code(text):
    """Remove fenced code blocks and 4-space-indented blocks.

    Agents often show an output format with intentional <placeholders>;
    those are examples for the agent, not unfilled template slots.
    """
    text = re.sub(r"```.*?```", "", text, flags=re.DOTALL)
    return "\n".join(l for l in text.splitlines() if not re.match(r"^( {4,}|\t)", l))


def rule_bullets(section_text):
    """Return bullets with wrapped continuation lines joined on."""
    bullets = []
    for line in section_text.splitlines():
        s = line.strip()
        if s.startswith(("- ", "* ")):
            bullets.append(s[2:])
        elif s and bullets and line[:1].isspace():
            bullets[-1] += " " + s
    return bullets


PATH_RE = re.compile(r"[\w.<>-]+/[\w.<>/-]+|\b[\w<>-]+\.(md|json|jsonl|txt|py|yaml|yml)\b")


def lint(path, work_dir):
    errors, warnings = [], []
    text = Path(path).read_text(encoding="utf-8")
    fm, body = parse_frontmatter(text)

    # Frontmatter
    if fm is None:
        return ["missing YAML frontmatter (--- ... ---)"], warnings
    for key in ("name", "description"):
        if not fm.get(key):
            errors.append(f"frontmatter: missing '{key}'")
    name = fm.get("name", "")
    if name:
        if not re.fullmatch(r"[a-z0-9]+(-[a-z0-9]+)*", name):
            errors.append(f"name '{name}' is not kebab-case")
        if Path(path).stem != name:
            warnings.append(f"file name '{Path(path).stem}' differs from name '{name}'")
    desc = fm.get("description", "")
    if desc and len(desc) < 30:
        warnings.append("description is very short; say what it does AND when to use it")
    if len(desc) > 300:
        warnings.append("description over 300 chars; move detail into the body")
    if "tools" not in fm:
        warnings.append("no 'tools' field: agent inherits ALL tools; list the minimum")
    tools = {t.strip().lower() for t in fm.get("tools", "").split(",") if t.strip()}
    if any(h in name for h in READ_ONLY_HINTS) and tools & WRITE_TOOLS:
        warnings.append(
            f"'{name}' looks like a checking role but has write tools "
            f"({', '.join(sorted(tools & WRITE_TOOLS))}); it could 'fix' what it should report"
        )

    # Template placeholders left behind
    # A placeholder is <...> containing a space, or the template's role slot.
    # Short tokens like <N> or <name> inside paths are legitimate, and so is
    # anything inside a code block (an output format the agent should follow).
    leftovers = [
        m for m in re.findall(r"<[^<>\n]+>", strip_code(text))
        if " " in m or m == "<kebab-case-role>"
    ]
    if leftovers:
        errors.append(f"unfilled template placeholders: {', '.join(leftovers[:3])}")

    # Sections
    for label, pat in REQUIRED_SECTIONS.items():
        if not re.search(pat, body, re.IGNORECASE | re.MULTILINE):
            errors.append(f"missing section: {label}")

    # Length
    words = len(re.findall(r"\b\w+\b", body))
    if words > MAX_WORDS:
        errors.append(f"body is {words} words (max {MAX_WORDS}); cut or move shared rules to CLAUDE.md")
    elif words > WARN_WORDS:
        warnings.append(f"body is {words} words (aim for under {WARN_WORDS})")

    # Filler
    low = strip_code(body).lower()
    found = [f for f in FILLER if f in low]
    if found:
        warnings.append(f"filler phrases (replace with specifics): {', '.join(found)}")

    # Rules should carry reasons
    rules = section(body, REQUIRED_SECTIONS["rules"])
    if rules:
        bullets = rule_bullets(rules)
        bare = [b for b in bullets if not REASON_MARKERS.search(b)]
        if bare:
            warnings.append(
                f"{len(bare)} rule(s) without a stated reason, e.g. '{bare[0][:60]}'"
            )

    # Done checklist should be checkboxes
    done = section(body, REQUIRED_SECTIONS["done checklist"])
    if done is not None and "- [ ]" not in done:
        warnings.append("done section has no '- [ ]' checklist items")

    # Output location: the agent should name at least one concrete file path.
    if not PATH_RE.search(body):
        warnings.append("body names no file path; state exactly where output goes")
    elif work_dir and work_dir not in body:
        warnings.append(f"body never mentions '{work_dir}'; is that intended?")

    return errors, warnings


def main(argv):
    work_dir = None  # optional: --work-dir .work/ to require a working-notes path
    paths = []
    it = iter(argv)
    for a in it:
        if a == "--work-dir":
            work_dir = next(it, "")
        else:
            paths.append(a)
    if not paths:
        print(__doc__)
        return 2

    failed = False
    for p in paths:
        errors, warnings = lint(p, work_dir)
        status = "FAIL" if errors else "OK"
        print(f"{status}  {p}")
        for e in errors:
            print(f"  ERROR    {e}")
        for w in warnings:
            print(f"  WARNING  {w}")
        failed |= bool(errors)
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
