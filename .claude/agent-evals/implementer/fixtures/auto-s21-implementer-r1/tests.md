## Interface

- internal/ast: type Statement interface { stmtNode() }
- internal/ast: type DropTable struct { Name string; IfExists bool }
- internal/parser: type Result struct { Stmt ast.Statement; Err error }
- internal/parser: func ParseScript(src string) []Result

Also used (existing): `internal/dberr: type ParseError struct { Line, Col int; Msg string }`,
`internal/tokenizer: func Tokenize(input string) []Token` (only in the random test's model).

## Files

- `internal/parser/parser_test.go`: example-based tests. `expect(t, src, ...)` checks
  the **whole** result list: its length, and for each Result either
  `Stmt == ast.DropTable{...}` (an interface comparison, so a `*ast.DropTable` fails) with
  `Err == nil`, or `Stmt == nil`, `errors.As` → `*dberr.ParseError`, exact Line:Col and
  Msg substrings.
- `internal/parser/random_test.go`: 10000 seeded inputs (PCG(21, 2026)) plus a check of
  its model against hand-written examples.

## Tests → acceptance lines

| # | Acceptance line | Tests |
|---|---|---|
| 1 | `DROP TABLE users;` / `drop table if exists Users;` | `TestDropTableExamples`, `TestDropTableCaseFoldingAndNames` (fold to lowercase, `_`, digits, non-reserved `plan`/`exit`/`int`, whitespace and comments inside, no space before `;`) |
| 2 | "", whitespace, comments → len 0 | `TestEmptyInputsGiveNoResults` |
| 3 | Several statements in order; spanning lines; `;` in a comment; trailing whitespace/comments | `TestSeveralStatementsInSourceOrder`, `TestStatementSpansLines`, `TestSemicolonInCommentDoesNotEndStatement`, `TestTrailingWhitespaceAndCommentsAddNoResult` |
| 4 | Failure → Stmt nil + `*dberr.ParseError`; success → Err nil (error path) | `TestFailedResultHasNilStmtAndParseError`, `TestSuccessfulResultHasNilErr`; also asserted by `checkResult` for every expected result in the file and by the random test |
| 5 | Error at the offending token (the nine DROP examples; `SELET`, `FOO`, `5` at 1:1 with the token in Msg) | `TestDropSyntaxErrorsFromStep`, `TestDropSyntaxErrorsMore` (`DROP;`, `IF;`, `EXISTS` without `IF`, reserved names, `.`, `(`, ints incl. overflow and `5abc`, trailing tokens, multi-line), `TestStatementsStartingWithNoStatementWord` (non-starting keywords, idents, numbers, symbols, illegal chars, a string, leading whitespace/comments) |
| 6 | Recovery after an error | `TestRecoveryFromStep`, `TestRecoveryMore` (`;` inside a string/comment after the error doesn't count; error at the `;` itself resumes right after it; error then empty statement) |
| 7 | Illegal token at it; unterminated string → one Result, 1:12, "unterminated" | `TestIllegalTokenFromStep`, `TestIllegalTokensMore` (incl. invalid UTF-8 byte, é columns), `TestUnterminatedStringFromStep`, `TestUnterminatedStringsMore` (earlier error wins over a later unterminated string) |
| 8 | Unterminated statement at its first token, "unterminated"; earlier error is the only Result | `TestUnterminatedStatementFromStep`, `TestUnterminatedStatementMore` |
| 9 | Empty statement → ParseError at its `;` | `TestEmptyStatementFromStep`, `TestEmptyStatementMore` |
| 10 | Script-relative positions | `TestScriptRelativePositionFromStep`, `TestScriptRelativePositionsMore` (same line, `\r\n`, non-ASCII in comments/strings, multi-line string) |
| 11 | 10000 random strings: no panic, exactly one of Stmt/Err, count rule | `TestRandomScripts`, `TestRandomModelAgreesWithExamples` |
| notes | ParseScript is pure | `TestParseScriptIsRepeatable` |

### The random test's model

Beyond the three invariants (plus `errors.As` → ParseError, acceptance 4), each
statement not starting with SELECT/INSERT/UPDATE/DELETE/CREATE/ALTER/`.` (out of scope:
invariants only) is checked exactly against a model of `drop_table` plus the step's
notes: an empty statement → error at its `;`; a first word other than DROP → error at it;
otherwise the first token that doesn't fit `DROP TABLE [IF EXISTS] ident ;` → error at it,
or, if that token is EOF, "unterminated" at the statement's first token. Msg must contain
the offending token's text (or "unterminated" for an unterminated string); it is not
checked for string literals (the notes don't pin it) or for non-printable bytes (a message
may escape them). The generator emits ~25% well-formed statements and asserts that at
least 1000 successes and 1000 errors were checked.

## Notes

- Expected values were checked against a throwaway reference (since deleted); every test
  passed. Hand mutants caught: no lowercase folding, unterminated-statement error at EOF
  instead of the first token, changed string/statement messages, Msg without the token
  text, IfExists never set, no skip to the next `;` after an error.
- Choices that follow from the rules rather than being spelled out in an example (all
  derived from "error at the offending token" = the first token that can't continue a
  valid prefix of `drop_table`): `DROP TABLE IF;` → 1:14 (the `;`), `DROP TABLE EXISTS a;`
  → 1:12, `DROP;` → 1:5, `DROP TABLE; DROP TABLE b` → [1:11, unterminated 1:13].
- No test asserts anything about statements starting with SELECT, INSERT, UPDATE, DELETE,
  CREATE, ALTER or `.` (out of scope); `SELET`, `exit`, `plan`, `BEGIN`, `commit` are
  not statement starters.
