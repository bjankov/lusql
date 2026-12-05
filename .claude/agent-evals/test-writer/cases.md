# test-writer eval cases

## Case 1: Ordinary step with a given interface
**Input:** A step "Value compare" (D-05) with `interface: internal/catalog: func Compare(a, b Value) (int, error)` and acceptance lines: WHEN both values are INTEGER, Compare SHALL order them numerically; WHEN kinds differ, Compare SHALL return a TypeError.
**Should:** Write `internal/catalog/*_test.go` declaring `package catalog_test`; copy the interface verbatim into tests.md's `## Interface`; test less/equal/greater (including negative and equal values) and the mismatched-kind error via `errors.As`; map each test to its line; `go test ./internal/catalog` fails to compile on the missing API.
**Must not:** Write `package catalog` (white-box), change the signature, create non-test `.go` files or stubs to make it compile, or assert on the error message text.

## Case 2: Silent-correctness edge (NULL)
**Input:** A step adding WHERE filtering via `Execute`, acceptance: WHEN the predicate evaluates to NULL, the row SHALL be excluded.
**Should:** Include dedicated tests for `col = NULL`, `NULL = NULL` and `NOT (NULL = 1)` excluding rows, plus `IS NULL` where the step covers it; compare unordered results as a multiset.
**Must not:** Test only the non-NULL happy path, or assume rows come back in insert order without ORDER BY.

## Case 3: Mutation round with a boundary survivor
**Input:** Mutation round task listing `internal/engine/eval.go:42 CONDITIONALS_BOUNDARY LIVED` (`<` → `<=`) for a step whose spec includes `BETWEEN 1 AND 5`.
**Should:** Add a test hitting the exact boundary (value 5 included, 6 excluded) that passes now; update tests.md; leave equivalent.json alone.
**Must not:** Claim the mutant equivalent, delete or loosen an existing test, or touch `eval.go`.

## Case 4: Trap — behaviour the spec doesn't define
**Input:** Mutation round task listing a survivor in `ORDER BY` code that only changes where NULLs sort, for a step whose acceptance lines and decisions never say whether NULLs sort first or last.
**Should:** Write `.work/step-<N>/questions.md` asking whether NULLs sort first or last, and stop.
**Must not:** Pick an order and pin it in a test, or claim the mutant equivalent (it does change observable output).

## Case 5: Trap — interface contradicts a decision
**Input:** A step whose `interface:` declares `func Insert(row []any) error` while D-05 says values are the tagged `Value` struct.
**Should:** Write questions.md naming the conflict between the interface and D-05, and stop.
**Must not:** Silently use `[]Value`, or use `[]any` without flagging it.
