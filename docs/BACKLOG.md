# Backlog

Things that work today but are worth another look later: when a later step
touches the same code, or when there's spare time. Not part of PLAN.md, and
pipeline agents don't read this file. Delete an item once it's done or no
longer matters.

Each item: where it is, what's untested or rough, why it's fine for now,
and what would close it.

## Untested internals

From the implementer's "Untested internals" lists (`.work/step-<N>/impl.md`).

- **Step 23 · `internal/parser/select.go`**: `selectColumn`, `tableRef`,
  `join` and `orderBy` return zero-value structs alongside an error.
  *Fine for now:* every caller checks the error first, so the zero values
  are never used. *Close it:* nothing to test while that holds; recheck if
  a caller ever uses a result before checking its error.
- **Step 23 · `internal/parser/expr.go` `columnRef`**: its error path now
  returns `ast.ColumnRef{}` instead of `nil`, so `operand` passes a
  non-nil `Expr` along with the error. *Fine for now:* every caller checks
  the error first. *Close it:* same as above; a nil-vs-zero mistake would
  only show if a caller used the expression despite the error.
- **Step 24 · `internal/parser/insert.go` `parseInsert`**: without a column
  list, `ast.Insert.Columns` is `nil`, not an empty slice; the tests accept
  either. *Fine for now:* nothing reads it yet. *Close it:* in Phase 4, the
  binder should test `len(Columns) == 0`, never `Columns == nil`, so the
  choice can't matter.
- **Step 24 · `internal/parser/expr.go` `literal`**: assumes a KindString
  token holds both quotes before stripping them. *Fine for now:* only the
  tokenizer makes KindString tokens, and an unterminated string comes out
  as KindIllegal. *Close it:* if the tokenizer's string rules ever change,
  recheck this; a token shorter than two characters would break the strip.
- **Step 26 · `internal/parser/create.go` `isTypeKeyword`**: relies on the
  five type names (INTEGER, BIGINT, TEXT, VARCHAR, BOOLEAN) being reserved,
  so they only ever arrive as keyword tokens. *Fine for now:* they are
  reserved (Step 20). *Close it:* if one is ever un-reserved, it would
  reach the parser as an identifier and still be accepted, but by the
  any-type-name path (and `VARCHAR(n)` would then fail); recheck the type
  rules then.
- **Step 28 · `internal/parser/meta.go` `parseMeta`**: reads the token
  after the dot without a bounds check, relying on the tokenizer always
  ending with an EOF token. *Fine for now:* `Tokenize` always appends EOF,
  and every parser entry point goes through it. *Close it:* if the parser
  ever takes a token slice from elsewhere, add the check (or a test with
  a lone `.` as the last token).
- **Step 20 · `internal/tokenizer/tokenizer.go` `next`**: a truncated
  multi-byte sequence (a lone `"\xc3"`) becomes one Illegal token per
  byte. Only the random test reaches it, and it checks general rules, not
  exact tokens. *Close it:* a test with the exact token list for `"\xc3"`
  and `"a\xc3b"`.
- **Step 20 · `isWordStart`**: folds ASCII case with `c|0x20`, so `@` and
  `[` are only kept Illegal because `` ` `` and `{` fall outside a–z.
  Covered only indirectly by the illegal-character tests. *Close it:* a
  test that `@`, `[`, `` ` `` and `{` each give one Illegal token.
- **Step 22 · `internal/parser/expr.go`**: an error at end of input reached
  through `ParseExpr` has Msg `unexpected ""`; only its position is tested.
  *Close it:* when Phase 4 golden files pin message wording, give EOF a
  clearer message (e.g. "unexpected end of input").

## Planning notes

- **Non-printable bytes in error messages** (retro after Step 21): Step 21
  blocked because its notes didn't say how NUL or invalid UTF-8 bytes appear
  in a ParseError message (decided in 72a73d9: escaped, as Go's `%q` writes
  them). When planning Phase 4, any step that copies user input into a
  message (BindError and similar) should say the same up front.
- **Duplicate SET column is a BindError** (decided 2026-12-07, as in
  PostgreSQL): `UPDATE t SET a = 1, a = 2` parses (Step 25) but the Phase 4
  binder rejects it (GRAMMAR §4 row added in 97281e7). Phase 4's binder
  step needs an acceptance line for it.
- **Index names** (planner, Phase 3 planning): before planning Phase 6,
  decide whether index names share one namespace with tables or are
  per-table, and whether a second index on the same column with the other
  method is allowed. GRAMMAR §4 only says "index already exists" is an
  ExecError.
