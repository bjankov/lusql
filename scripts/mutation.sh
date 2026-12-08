#!/bin/sh
# Mutation gate for orchestrator.py.
#
# Mutates only the lines changed since <base-commit> and writes Gremlins'
# JSON report to <report.json>. Exits 0 whenever the run completes:
# orchestrator.py reads the report and decides pass or fail itself, so it
# doesn't depend on Gremlins' own threshold flags.
#
# Usage: scripts/mutation.sh <base-commit> <report.json>
# Try it by hand: scripts/mutation.sh main /tmp/report.json
#
#   --diff         only mutate lines changed since the base commit (this step)
#   --integration  run the whole test suite for each mutant, so a mutant in
#                  internal/parser can be caught by SQL-level tests in
#                  internal/engine, not only by internal/parser's own tests.
#                  Slower, but with --diff the number of mutants stays small.
set -e
cd "$(dirname "$0")/.."    # module root, so diff paths match Gremlins' file names

base="$1"
report="$2"
if [ -z "$base" ] || [ -z "$report" ]; then
    echo "usage: $0 <base-commit> <report.json>" >&2
    exit 2
fi

# A mutant can turn a bounded loop into an unbounded allocation (Step 46: a
# mutated hash-directory split grew index.test to 20 GB; the kernel's OOM
# killer then took down the whole terminal). Cap each process's address
# space, so a runaway test binary fails on its own ("fatal error: out of
# memory"), the mutant counts as killed, and parallel workers testing other
# mutants are untouched. 4 GiB is far above what the real suite needs.
ulimit -v 4194304
exec gremlins unleash --diff "$base" --integration --output "$report"