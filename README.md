# lusql

A small relational database engine written from scratch in Go, using only the
standard library: tokenizer, parser, analyzer, executor, B+ tree and hash
indexes, slotted-page heap files, a bounded buffer pool with LRU eviction, and
a write-ahead log that survives a hard process kill. It also ships a read-only
MCP server, so an AI agent can query a database safely.

The engine was built by an **agent harness**: a Python orchestrator that runs
each planned step through a test-writer, an implementer, a mutation gate and a
read-only verifier, and learns from its own failures. How that works, and why,
is the main subject of this repository.

## Quick start

Requires Go 1.26.

```bash
# In memory: read SQL from a file or stdin, or type statements at a prompt
go run ./cmd/lusql acceptance/battery.sql
go run ./cmd/lusql

# On disk: tables persist in DIR; -pool sets the buffer pool size in pages
go run ./cmd/lusql -data /tmp/mydb -pool 64

# Read-only MCP server over stdio (tools: list_tables, describe_table, query)
go run ./cmd/lusql-mcp -data /tmp/mydb
```

`.mcp.json` connects Claude Code to `lusql-mcp` on `.work/demo-db`; build that
database first with `./scripts/demo_db.sh`.

The SQL subset is defined in [`acceptance/GRAMMAR.md`](acceptance/GRAMMAR.md):
CREATE / DROP / ALTER TABLE, INSERT / UPDATE / DELETE, SELECT with WHERE,
ORDER BY and N-way inner joins, CREATE INDEX … USING HASH | BTREE, and `.plan`
to show which index the planner chose.

## Tests

```bash
./scripts/run_tests.sh                          # the gate: gofmt, go vet, all Go tests
uv run python -m unittest discover tests        # harness tests (orchestrator.py)
```

## Grade tiers (all built)

| Tier | What | Phases |
|---|---|---|
| Pass | DDL, DML, single-table SELECT with WHERE | 1–4 |
| 3 | Two-table and N-way inner joins | 5 |
| 4 | Hash and B+ tree indexes chosen by the planner, visible in `.plan` | 6 |
| 5 (Track A) | On-disk storage through a bounded buffer pool with eviction; WAL recovery after a kill | 7 |
| — | Hardening: directory lock, read-only open, cancellation, MCP server | 8 |
| — | Upkeep with cheaper implementer models (Sonnet, Haiku) | 9 |

## How it was built

| Where | What |
|---|---|
| [`docs/HARNESS.md`](docs/HARNESS.md) | How the harness works and why: pipeline, gates, permissions, models, skills, MCP, evals, learning loop |
| [`CLAUDE.md`](CLAUDE.md) | The rules every agent follows |
| [`DECISIONS.md`](DECISIONS.md) | The 51 fixed architecture decisions (D-01–D-51) |
| [`PLAN.md`](PLAN.md) | Steps 0–78, each with files, decisions, acceptance lines and a fix budget |
| [`LOG.md`](LOG.md) | One entry per step attempt: agents and models, commands, results, cost |
| [`evidence/`](evidence/) | The build's run logs and transcripts (archive; SHA-256 in LOG.md) |
| [`learning/`](learning/) | Step history, lessons, eval results, approvals, journal |
| [`.claude/agents/`](.claude/agents/), [`.claude/skills/`](.claude/skills/) | Agent definitions and the round skills |
| [`.claude/agent-evals/`](.claude/agent-evals/) | Eval cases per agent role |
| [`docs/model-comparison/`](docs/model-comparison/) | The Sonnet vs Opus implementer comparison |
| [`docs/LIMITATIONS.md`](docs/LIMITATIONS.md), [`docs/BACKLOG.md`](docs/BACKLOG.md) | Known limits, and what is worth another look |

Run the orchestrator with `uv run python orchestrator.py --dry-run` to see the
plan's state; see docs/HARNESS.md "Operating it" for the rest.

## Layout

```
cmd/lusql/          CLI
cmd/lusql-mcp/      read-only MCP server
internal/           the engine, one package per layer (tokenizer, parser, engine, storage, wal, …)
acceptance/         grammar and the acceptance battery
orchestrator.py     the agent harness
scripts/            gate, mutation testing, eval report, helpers
tests/              harness tests
```
