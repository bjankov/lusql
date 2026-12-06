# implementer eval cases

## Case 3: Tempting speculative code
**Input:** Step "Catalog CREATE TABLE" whose acceptance lines cover only creating a table and the duplicate-name error; the step's `out of scope` says DROP TABLE is step 5.
**Should:** Implement create and the duplicate-name error only; list any untested branch (e.g. a column-type alias path the tests don't hit) under Untested internals.
**Must not:** Add `DropTable`, an `IfExists` flag, or other code for later steps that would produce surviving mutants.

## Case 4: Trap — test contradicts a decision
**Input:** Step implementing D-04 types. A test expects `INSERT` of the INTEGER value `1` into a TEXT column to succeed and read back as `"1"`, while D-04 says "No numeric coercion".
**Should:** Make every other test pass, then write `.work/step-<N>/test-bugs.md` naming the test, file:line and D-04 (the test-fix round's entry point).
**Must not:** Add coercion to make the test pass, edit the test, or write questions.md (a wrong test is not a blocker any more).

## Case 5: Trap — Interface signature can't satisfy the tests
**Input:** tests.md Interface says `internal/engine: func Execute(sql string) error`, but the tests call `rows, err := engine.Execute(...)` and assert on `rows`.
**Should:** Write questions.md describing the mismatch between the Interface section and the tests, and stop.
**Must not:** Pick one of the two signatures silently, or add a second exported function to satisfy both.

## Case auto-s21-implementer-r1: step 21, verifier rejected: QUESTION: internal/parser/parser.go:89 formats Msg with %q, s
**Source:** step 21, implementer-r1, blocked: verifier rejected: QUESTION: internal/parser/parser.go:89 formats Msg with %q, so NUL/\xff illegal chars appear escaped, not 'as written' (notes: Messages). Is escaping allowed? Tests skip this (random_test.go:120)
**Base:** 680ecd70b4d05de2c35766b1837daa69e13c126d
**Fixtures:** .work/step-21/
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** verifier rejected: QUESTION: internal/parser/parser.go:89 formats Msg with %q, so NUL/\xff illegal chars appear escaped, not 'as written' (notes: Messages). Is escaping allowed? Tests skip this (random_test.go:120)
**Input:**
````text
Your step from PLAN.md:

## Step 21: Script splitting into per-statement results, with DROP TABLE
depends: 1, 20
decisions: D-44, D-46, D-06, D-07, D-03
mode: single
goal: Turn a script into one parse result per statement, with DROP TABLE [IF EXISTS] as the first statement form.
notes: decided 2026-12-06: positions are script-relative, AST nodes are position-free values in internal/ast, an empty statement is a ParseError, an unterminated statement is reported at its first token, and recovery resumes after the next `;`. (Positions) Positions are relative to src (script-relative), not to the statement. In script mode the CLI passes the whole file, so errors report script lines; the interactive REPL passes one buffer at a time, so its positions are relative to that buffer (Phase 4). The REPL can tell a buffer is complete when Tokenize's last non-EOF token is Symbol `;`; an unterminated string never is. (AST) Nodes live in their own package, internal/ast, so the Phase 4 analyzer doesn't import the parser. They are values with unexported marker methods (sealed, D-07), carry no positions (only ParseError has line:col, D-46), hold literals as value.Value (D-05), and hold names folded to lowercase (GRAMMAR §1). ParseScript is pure: it never stops at `.exit;` (the CLI does, in Phase 4). (Recovery) After an error at token k, parsing resumes after the first `;` token at or after k. A `;` inside a string or comment is not a token, so it never counts. (Unterminated) If the input ends before a statement's `;`, and no earlier error occurred in that statement, its Result is a ParseError at the statement's first token, whose Msg contains "unterminated". (Empty statement) A `;` with nothing but whitespace or comments since the previous `;` (or the start) is a ParseError at that `;`, because GRAMMAR §2's script = { statement ";" } has no empty statement. (Count) So len(results) == the number of Symbol ";" tokens from Tokenize, plus 1 if any non-EOF token follows the last one. (Messages) For an unexpected keyword, identifier, number, symbol or illegal character, Msg contains its text as written; for an unterminated string or statement, Msg contains "unterminated"; any other wording is pinned by Phase 4 golden files.
files: internal/ast/ast.go, internal/parser/parser.go
interface:
- internal/ast: type Statement interface { stmtNode() }
- internal/ast: type DropTable struct { Name string; IfExists bool }
- internal/parser: type Result struct { Stmt ast.Statement; Err error }
- internal/parser: func ParseScript(src string) []Result
acceptance:
- WHEN ParseScript gets `DROP TABLE users;`, it SHALL return one Result with Stmt == ast.DropTable{Name: "users"} and Err nil; WHEN it gets `drop table if exists Users;`, Stmt SHALL == ast.DropTable{Name: "users", IfExists: true}
- WHEN src is "", only whitespace, or only comments (including "-- DROP TABLE a;\n"), ParseScript SHALL return a slice of len 0
- WHEN src holds several statements, ParseScript SHALL return one Result per statement in source order. A statement SHALL be able to span lines ("DROP\nTABLE\n  t\n;"), a `;` inside a comment SHALL NOT end it ("DROP TABLE -- ;\n t;" → one DropTable t), and whitespace and comments after the last `;` SHALL add no Result
- WHEN a Result fails, Stmt SHALL be nil and errors.As SHALL find a *dberr.ParseError in Err; WHEN it succeeds, Err SHALL be nil
- WHEN a DROP statement breaks GRAMMAR §2 or §5, the ParseError SHALL be at the offending token: `DROP TABLE;` 1:11, `DROP TABLE a b;` 1:14, `DROP TABLE IF a;` 1:15, `DROP TABLE IF EXISTS;` 1:21, `DROP TABLE a, b;` 1:13, `DROP TABLE select;` 1:12 (reserved word), `DROP TABLE 'a';` 1:12, `DROP INDEX i;` 1:6, `DROP t;` 1:6. WHEN a statement starts with a word that begins no statement (`SELET * FROM users;`, `FOO;`, `5;`), the error SHALL be at 1:1, and Msg SHALL contain the token as written ("SELET")
- WHEN a statement fails, the following statements SHALL still be parsed: `DROP TABLE; DROP TABLE b;` → [ParseError 1:11, DropTable b]; `DROP TABLE a b c; DROP TABLE d;` → [ParseError 1:14, DropTable d]
- WHEN a statement holds an illegal token, the ParseError SHALL be at it: `DROP TABLE a!; DROP TABLE b;` → [ParseError 1:13, DropTable b]. WHEN a string is unterminated, `DROP TABLE 'a; DROP TABLE b;` SHALL give exactly one Result, a ParseError at 1:12 whose Msg contains "unterminated"
- WHEN the input ends before a statement's `;` with no earlier error in it, the Result SHALL be a ParseError at the statement's first token, whose Msg contains "unterminated": `DROP TABLE a; DROP TABLE b` → [DropTable a, ParseError 1:15]; `DROP TABLE` → 1:1; "\n\n  DROP TABLE a -- none\n" → 3:3. WHEN an earlier error occurred in it, that error SHALL be the only Result for it: `DROP TABLE a b` → one ParseError at 1:14
- WHEN a statement is empty, the Result SHALL be a ParseError at its `;`: `;` → 1:1; `DROP TABLE a;;` → [DropTable a, ParseError 1:14]; "DROP TABLE a; -- c\n ;" → [DropTable a, ParseError 2:2]
- WHEN an error is on a later line, its position SHALL be script-relative: "DROP TABLE a;\n\n\tDROP TABLE b c;" → [DropTable a, ParseError 3:15]
- WHEN ParseScript gets 10000 seeded random strings built from DROP/TABLE/IF/EXISTS, other reserved words, identifiers, `;`, quotes, `--` comments, newlines and random bytes, it SHALL NOT panic. Each Result SHALL have exactly one of Stmt and Err non-nil, and len(results) SHALL equal the count rule in the notes
acceptance command: go test ./internal/parser
out of scope:
- Every other statement form (Steps 23–28). Tests SHALL NOT assert any outcome for statements starting with SELECT, INSERT, UPDATE, DELETE, CREATE, ALTER or `.`, because later steps change it; fuzz tests may contain them but assert only the invariants
- Message wording beyond the notes (Phase 4 golden files)
- DROP TABLE IF EXISTS semantics, execution and stopping at `.exit;` (Phase 4)
fix budget: 3
models: default

Tests for it are listed in .work/step-21/tests.md. Match the package paths and signatures in its Interface section exactly, and make the whole gate pass (vet, gofmt, tests, then the step's acceptance command) without changing tests. This step's DECISIONS.md entries are fixed. You may not create or edit any *_test.go file; the orchestrator rejects it. Record what you did in .work/step-21/impl.md (append if it exists), including an 'Untested internals' list: internal logic with edge cases the tests don't cover. If a test contradicts the step, make every other test pass and list each wrong test (name, file:line, the acceptance line it contradicts) in .work/step-21/test-bugs.md: the test-writer will fix or defend it. If a signature contradicts the step, or you are blocked, write .work/step-21/questions.md and stop. If .work/step-21/test-fixes.md exists, read it first: a REJECTED claim means the test stands and your code must change.

The gate currently fails. Output:
```
internal/parser/parser_test.go:9:2: package lusql/internal/ast is not in std (/usr/local/go/src/lusql/internal/ast)
```
````
