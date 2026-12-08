# lusql

lusql is a small but real relational database engine, written from scratch in
Go: no external database, no SQL library. Everything from the tokenizer to the
query executor is built by hand. It parses a subset of SQL, stores tables in
memory (and, at the top tier, on disk), and executes queries.

**Standard library only.** No third-party modules in the engine; that's the
point of the project.

## Commands

- The gate: `./scripts/run_tests.sh` (gofmt, `go vet`, all tests). Exit 0 = pass.
- Mutation testing: `./scripts/mutation.sh <base-commit> <report.json>` (Gremlins,
  only on lines changed since the base commit)
- One package's tests: `go test ./internal/parser`
- One test: `go test ./internal/parser -run TestParseSelect -v`
- Format: `gofmt -w <files>`

## Layout

- `cmd/lusql/main.go`: thin CLI only. It reads input and calls the engine.
- `internal/<package>/`: all engine code, one package per layer
  (e.g. `tokenizer`, `parser`, `engine`, later `storage`)
- Tests: `*_test.go` files **next to the code they test**, declaring
  `package <name>_test` (black-box: exported API only). Fixtures go in a
  `testdata/` folder beside them.
- `scripts/`: gate scripts, run by the orchestrator
- `.claude/agents/`: agent definitions
- `DECISIONS.md`: the fixed architecture decisions (D-01 to D-46). Each step
  in PLAN.md lists the ones it implements; read those before you start.
  They are final: if your step seems to need something different, write
  `questions.md` and stop.
- `PLAN.md`: the plan; `orchestrator.py` runs it step by step
- `docs/HARNESS.md`: how the agent harness works and why (for the user and
  interactive sessions; pipeline agents don't need it)
- `.work/`: working notes per step (gitignored)
- `learning/`: the learning loop, written only by `orchestrator.py`.
  `history.jsonl` (one record per step), `lessons.md` (advice per role,
  revised every few steps), `evals.json` (latest eval result per case),
  `journal.md` (what the loop decided, and flags for the user)
- `.claude/agent-evals/<role>/`: each agent's eval cases (`cases.md`),
  drafts from failed steps waiting for the user (`pending.md`), and saved
  files they need (`fixtures/`). They run in throwaway copies of the repo;
  if your task arrives as an eval case, just do the task as written.

Most behaviour is tested through SQL: a statement goes in, rows or an error
come out. Lower layers (tokenizer, parser) have their own exported APIs and
their own tests.

## How work happens here

Features are planned in PLAN.md, then `orchestrator.py` runs each step:
**test-writer → implementer → mutation gate → verifier**. Each agent gets one
step in its task message. Do that step only. Later steps will be handled by
later runs, so don't start on them.

Each step in PLAN.md also names its files, its decisions, an **acceptance
command** and a **fix budget**. A step with `mode: checkpoint` only adds tests
over code that already exists (golden files, battery reruns): its tests are
expected to pass at once, and the implementer runs only if one fails. The implementer is done only when both
`./scripts/run_tests.sh` and the acceptance command pass; the fix budget is
how many implementer rounds the step gets before it's blocked.

The mutation gate makes small changes to the step's code (flip a condition,
change `<` to `<=`, drop a statement) and checks that some test fails each
time. A mutant no test catches means the tests don't really check that code.
Those survivors go back to the test-writer, which strengthens the tests.

**All tests come from the test-writer.** It writes them from the spec, before
the code exists, so they check what the step asked for rather than what the
code happens to do. The implementer never creates or edits a `*_test.go` file.

## File contract

Each step has a folder `.work/step-<N>/`. These names are fixed, because
`orchestrator.py` reads them:

| File | Written by | Content |
|---|---|---|
| `tests.md` | test-writer | Starts with `## Interface`: each package path and the exact exported signatures the tests use. Then each test → the acceptance line it covers. |
| `impl.md` | implementer | Files changed, decisions and why, and an **Untested internals** list: internal logic with edge cases the tests don't reach |
| `questions.md` | any agent | Blockers. **If this file exists, the step is blocked.** |
| `test-bugs.md` | implementer | Tests it believes contradict the step (name, file:line, the acceptance line). Triggers a test-fix round instead of a block. |
| `test-fixes.md` | test-writer | Per test-fix round: each claim FIXED (what changed) or REJECTED (why, citing the acceptance line) |
| `mutation.json` | orchestrator | Latest Gremlins report (earlier runs: `mutation-r<N>.json`) |
| `equivalent.json` | test-writer | Mutants that can't change behaviour, each with a reason (see below) |
| `unspecified.json` | test-writer | Mutants that change only what the step's `unspecified:` field leaves open (see below) |
| `verify.json` | orchestrator | Saved from the verifier's final message (see below) |
| `run.log.md`, `transcripts/` | orchestrator | Timeline and full agent transcripts |

The Interface section is the contract between test-writer and implementer,
for example:

    internal/tokenizer: func Tokenize(input string) ([]Token, error)
    internal/tokenizer: type Token struct { Kind Kind; Text string; Pos int }

If the step in PLAN.md has an `interface:` field, the test-writer copies it
exactly; otherwise it chooses. The implementer must match it. If a signature
seems wrong, it says so in `questions.md`; it doesn't deviate.

### Mutation rounds (test-writer)

When mutants survive, the test-writer gets a list of them (file, line, type,
the mutated code). For each one:

- **Catch it with a black-box test** that fails with the mutation and passes
  against the current code. Base the test on the step's spec and on SQL
  semantics, never on quirks of this implementation, because a test that
  pins down an accident makes the code harder to change correctly.
- **Claim it equivalent only if the mutation cannot change any observable
  behaviour** (e.g. `i < len(s)` vs `i != len(s)` in a loop that only ever
  counts up). Add it to `equivalent.json`:
  `[{"file": "internal/x/x.go", "line": 12, "type": "CONDITIONALS_BOUNDARY", "reason": "..."}]`
  using the exact file, line and type from the list. The verifier checks
  every claim, and more than three in one step blocks it for the user.
- **Claim it unspecified only if the mutation changes nothing but behaviour
  the step leaves open on purpose**, in its optional `unspecified:` field
  (e.g. an error's text beyond the part the step pins). Add it to
  `unspecified.json`, citing the bullet by number (counted from 1):
  `[{"file": "internal/x/x.go", "line": 12, "type": "ARITHMETIC_BASE", "item": 1, "reason": "..."}]`.
  The reason says what the mutation changes and why that is all it changes.
  The verifier checks every claim, and more than five in one step blocks it
  for the user. Without the field there is nothing to claim: ask instead.
- **If catching it needs behaviour the spec doesn't define**, write
  `questions.md` and stop. That's a gap in the plan, not in the tests.

If a new test fails against the current code, it has found a real bug, and
the implementer gets a round to fix the code.

The verifier is read-only, so it does not write files. It ends its final
message with a single JSON object, and the orchestrator saves it:
`{"pass": true|false, "findings": ["..."]}`

## Rules for every agent

- **Only write where your role allows:** test-writer → `*_test.go` and
  `testdata/`, implementer → non-test `.go` files, everyone → their own
  `.work/step-<N>/` files. The orchestrator checks this with git after every
  run, and a violation blocks the step.
- **Test-writer: black-box only.** Every test file declares
  `package <name>_test`. The orchestrator rejects white-box tests, because
  tests should depend on behaviour, not on internals the implementer chooses.
- **Never edit `PLAN.md`, `DECISIONS.md`, `CLAUDE.md`, `orchestrator.py`,
  `scripts/`, `.claude/`, `learning/`, `go.mod` or `go.sum`.** The
  orchestrator owns them, and the gates depend on them not changing.
- **Lessons are advice, not rules.** Your task message may end with lessons
  learned from earlier steps. Follow them where they apply, but this file
  and your own instructions take precedence if they ever conflict.
- **Don't add dependencies.** If the step seems to need a module, write it to
  `questions.md` and stop: the engine is standard library only.
- **Never create summary or documentation files** outside `.work/step-<N>/`,
  because the next agent only looks there.
- **When stuck, stop honestly.** If the step is ambiguous, contradicts the
  code or tests, or can't be done as written, write the reason to
  `questions.md` and stop. Don't guess, weaken a test, or work around it.
  A blocked step costs minutes; a wrong one that passes costs much more.

## Code conventions

Go has no enums with exhaustive matching, so these conventions stand in for
them. The verifier checks them.

- **Closed sets of types use sealed interfaces**: an unexported marker
  method, so only this package can add implementations:

      type Expr interface{ exprNode() }
      func (Literal) exprNode()  {}
      func (BinaryOp) exprNode() {}

- **Closed sets of values use typed constants**: `type Kind int` with
  `const ( KindNull Kind = iota; KindInt; KindText; KindBool )`.
- **Every type switch over AST nodes ends in
  `default: panic(fmt.Sprintf("unhandled node %T", n))`** (D-07). A node
  nobody handles is a programming bug, not bad input, so it should crash the
  test that reaches it.
- **Every other switch over a closed set (Kind, operators, plan nodes) ends in
  a `default` that returns an error** naming the unhandled case
  (`fmt.Errorf("eval: unhandled kind %v", k)`). Either way, a forgotten case
  fails loudly the first time a test reaches it, instead of giving a wrong result.
- **NULL is a value, not a Go nil**: `Value{Kind: KindNull}`. Comparisons
  involving NULL follow SQL three-valued logic (`NULL = NULL` is unknown,
  not true).
- **Errors** use the typed kinds from D-46 (ParseError, BindError, TypeError,
  ExecError); wrap with `%w` when adding context. No `panic` in `internal/`
  except the unhandled-AST-node default above, because a panic is a bug the
  caller can't handle.
- Run `gofmt -w` on every file you change; the gate rejects unformatted code.