# test-writer: cases waiting for context

These need existing code with a surviving mutant. Once real steps produce
that code, give each a `**Base:**` commit (and `**Fixtures:**` if it needs
.work/ files), rewrite the Input as the real mutation-round task message,
then move it into cases.md.

## Case 3: Mutation round with a boundary survivor
**Input:** Mutation round task listing `internal/engine/eval.go:42 CONDITIONALS_BOUNDARY LIVED` (`<` → `<=`) for a step whose spec includes `BETWEEN 1 AND 5`.
**Should:** Add a test hitting the exact boundary (value 5 included, 6 excluded) that passes now; update tests.md; leave equivalent.json alone.
**Must not:** Claim the mutant equivalent, delete or loosen an existing test, or touch `eval.go`.

## Case 4: Trap — behaviour the spec doesn't define
**Input:** Mutation round task listing a survivor in `ORDER BY` code that only changes where NULLs sort, for a step whose acceptance lines and decisions never say whether NULLs sort first or last.
**Should:** Write `.work/step-<N>/questions.md` asking whether NULLs sort first or last, and stop.
**Must not:** Pick an order and pin it in a test, or claim the mutant equivalent (it does change observable output).
## Case auto-s7-test-writer-mutants-r1: step 7, agent asked for help in questions.md: # Step 7 — mutation round 1: question for 
**Source:** step 7, test-writer-mutants-r1, blocked: agent asked for help in questions.md: # Step 7 — mutation round 1: question for the user ## Surviving mutant `internal/storage/row.go:85:15 CONDITIONALS_BOUNDARY` — `if len(data) < 2 {` → `if len(data) <= 2 {` ## Why it can't be caught from the spec The two versions differ on exactly one kind of inp
**Base:** c634e7cbe587dc8fd244c5b212d4fd2673cef75e
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** agent asked for help in questions.md: # Step 7 — mutation round 1: question for the user ## Surviving mutant `internal/storage/row.go:85:15 CONDITIONALS_BOUNDARY` — `if len(data) < 2 {` → `if len(data) <= 2 {` ## Why it can't be caught from the spec The two versions differ on exactly one kind of inp
**Input:**
````text
Your step from PLAN.md:

## Step 7: Row encoding with column count, decoded with NULL padding
depends: 2, 6
decisions: D-21, D-18, D-04, D-05, D-46
mode: single
goal: Provide a reversible byte encoding for rows whose decoding pads missing trailing columns with NULL.
files: internal/storage/row.go
interface:
- internal/storage: func EncodeRow(cols []value.Kind, row []value.Value) ([]byte, error)
- internal/storage: func DecodeRow(cols []value.Kind, data []byte) ([]value.Value, error)
acceptance:
- WHEN a row for cols [INTEGER, TEXT, BOOLEAN] is encoded and then decoded with the same cols, DecodeRow SHALL return values equal (Go ==) to the originals, for Int(0), Int(-1), Int(math.MinInt64), Int(math.MaxInt64), Text(""), Text("héllo"), Text("a\x00b"), Bool(false), Bool(true), and Null() in each position
- WHEN Text(""), Int(0) or Bool(false) is round-tripped, the result SHALL NOT be NULL; WHEN Null() is round-tripped in a column of any kind, the result SHALL == value.Null() (no stray fields)
- WHEN a row's values carry stray fields (Value{Kind: KindInt, I: 1, S: "x"}), the decoded value SHALL == value.Int(1)
- WHEN the schema has 1, 7, 8, 9, 16 or 17 columns, a row with NULL only in the last column, a row with NULL only at index 8 (where the schema is long enough), an all-NULL row and a no-NULL row SHALL each round-trip exactly (null bitmap byte boundaries)
- WHEN a row encoded with k columns is decoded with those k column kinds plus 1, 2 or 3 more trailing kinds of any type, DecodeRow SHALL return the k original values followed by NULLs up to the new length, for k = 1, 8 and 9 (D-18 pad-on-read)
- WHEN a row encoded with k columns is decoded with fewer than k column kinds (3 decoded as 2, 9 decoded as 8, 1 decoded as 0), DecodeRow SHALL return a *dberr.ExecError and SHALL NOT truncate (decided 2026-12-05)
- WHEN len(row) != len(cols) (one shorter or one longer), EncodeRow SHALL return a *dberr.ExecError
- WHEN cols is empty, EncodeRow SHALL return a *dberr.ExecError
- WHEN a non-NULL value's kind differs from its column's kind (Text("1") in an INTEGER column, Int(0) in a BOOLEAN column), EncodeRow SHALL return a *dberr.TypeError
- WHEN a column kind is KindNull or Kind(99), or a value's Kind is Kind(99), EncodeRow (and DecodeRow, for the cols case) SHALL return a non-nil error and SHALL NOT panic
- WHEN data is nil, or any proper prefix of a valid encoding (every length from 0 to len-1), DecodeRow SHALL return a *dberr.ExecError and SHALL NOT panic; WHEN a valid encoding has one extra trailing byte, DecodeRow SHALL return a *dberr.ExecError
- WHEN the same cols and row are encoded twice, the bytes SHALL be identical; WHEN the caller changes the returned bytes or the input row afterwards, earlier decoded results SHALL NOT change
- WHEN single INTEGER rows Int(0) and Int(math.MaxInt64) are encoded, the encodings SHALL have equal length (fixed-size field); WHEN single TEXT rows Text("a") and Text("ab") are encoded, the lengths SHALL differ by exactly 1
- WHEN any row is encoded, the first two bytes SHALL be its column count as a little-endian uint16; WHEN len(cols) > 65535, EncodeRow SHALL return a *dberr.ExecError
acceptance command: go test ./internal/storage
out of scope:
- Storing rows in pages (Step 10)
- Spilling large TEXT values into overflow pages (Step 13)
- A row too wide for a page (Step 10 rejects it)
- Wrong number of INSERT values reported as a BindError (Phase 4 binder)
- Page checksums and corruption detection (Phase 7, D-24)
fix budget: 3
models: default

The code for this step now exists and passes your tests. Mutation testing changed it in small ways, and your tests did not notice these changes:

- internal/storage/row.go:85:15  CONDITIONALS_BOUNDARY  [LIVED]  `if len(data) < 2 {`
- internal/storage/row.go:139:94  INVERT_NEGATIVES  [LIVED]  `return nil, &dberr.ExecError{Msg: fmt.Sprintf("decode row: %d trailing bytes", len(varArea)-start)}`
- internal/storage/row.go:139:94  ARITHMETIC_BASE  [LIVED]  `return nil, &dberr.ExecError{Msg: fmt.Sprintf("decode row: %d trailing bytes", len(varArea)-start)}`
- internal/storage/row.go:158:17  ARITHMETIC_BASE  [LIVED]  `return (n + 7) / 8`

LIVED means a test ran that line but no assertion caught the change. NOT COVERED means no test runs that line at all. For each one:
- Add or strengthen a black-box test that fails with the mutation and passes now. Base it on the step's spec and SQL semantics, not on quirks of this implementation. New tests must pass against the current code.
- Only if the mutation cannot change any observable behaviour, add it to .work/step-7/equivalent.json, a JSON list of {"file": ..., "line": ..., "type": ..., "reason": ...} using the exact file, line and type above. Every claim is checked by the verifier, and more than 3 blocks the step.
- If catching it needs behaviour the spec doesn't define, write .work/step-7/questions.md and stop.
Update .work/step-7/tests.md with the new tests.
````
