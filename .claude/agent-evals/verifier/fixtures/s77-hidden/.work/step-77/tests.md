## Interface

- internal/sqltools: unchanged (type Limits, func Tools as in Step 75)

(Tests also call the existing `parser.ParseScript(src string) []parser.Result`
to get the expected parse error message.)

## Tests → acceptance lines

All in `internal/sqltools/semicolon_test.go`. They go through mcp.Serve with the
existing helpers in `helpers_test.go`, which is unchanged.

| Test | Acceptance |
|---|---|
| TestQueryWithoutSemicolon | 1: `SELECT * FROM t`, `… -- note`, `  SELECT * FROM t  \n`, `.plan SELECT * FROM t` (plus multi-line, ORDER BY, `.plan … -- note`) give the same structuredContent as the text + `;`. It also checks the results are real rows or plans, not two equal errors. The `-- note` cases fail if the retry leaves out the newline. Bind and type errors still get their own class without `;`. |
| TestQueryWithSemicolonUnchanged | 2: `SELECT * FROM t;`, `SELECT * FROM t; -- note` (and variants) give the same rows as before |
| TestWriteWithoutSemicolonNotAllowed | 3: `DROP TABLE t`, `INSERT INTO t VALUES (1)`, `CREATE INDEX i ON t (a) USING BTREE`, `UPDATE t SET a = 1` (plus DELETE, CREATE TABLE, trailing comment/newline) without `;` give not_allowed. open is never called and the shared writable engine.New keeps the same rows, tables and indexes. **Silent-correctness:** a write must never reach the engine. |
| TestSeveralOrNoStatementsNotAllowed | 4: `SELECT * FROM t; DROP TABLE t`, `SELECT * FROM t; SELECT * FROM t`, input that is only whitespace or only a comment → not_allowed, open not called. This also catches a retry made on zero results, because `-- c\n;` would parse to one error result. |
| TestParseErrorKeepsOriginalMessage | 5 (error path): `;`, `SELECT 1`, `SELECT * FROM`, `SELEC * FROM t` (plus 3 more) → class parse, with the message equal to `parser.ParseScript(text)[0].Err.Error()`. Open is not called. For `SELECT * FROM` the retry's message is different ("unexpected \";\"" at 2:1, where the original says "unterminated statement"), so the retry's error can't leak. For `;` the retry gives 2 results. |
| TestArgumentsCheckedBeforeSemicolonRetry | notes: checks still run in order, so invalid arguments without `;` give invalid_arguments, and open is not called |
| TestDescriptionsSaySemicolonOptional | 6: in tools/list, the query tool's description and its inputSchema `sql` description each say the `;` is optional. Wording is unspecified, so the test only requires "optional" (any case) within 40 bytes of a `;`. A `;` alone isn't enough, because the current description already has one as punctuation. |

Existing tests unchanged; TestQueryStatementCheck's cases (`SELECT 1`, `   `,
comment-only, two statements) still hold under this step.

## Reference check

A throwaway copy (now deleted) did the following:
- retried `sql + "\n;"` only when the parse gave one result with an error
- executed the retried text
- added "the trailing ; is optional" to both descriptions

With it, `go test -race ./internal/sqltools ./cmd/lusql-mcp` passed. With a
`sql + ";"` mutant (no newline), TestQueryWithoutSemicolon and
TestWriteWithoutSemicolonNotAllowed failed.

Note for the implementer: the engine must run the retried text (or an
equivalent), not the original. Running the original gives parse errors.
