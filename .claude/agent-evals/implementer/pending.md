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

## Case auto-s22-implementer-r1: step 22, verifier rejected: internal/parser/expr.go:128: predicate's switch over operator
**Source:** step 22, implementer-r1, blocked: verifier rejected: internal/parser/expr.go:128: predicate's switch over operators has no error default; unknown op silently becomes OpEq via cmpOps[op.Text] without ok check (CLAUDE.md closed-set switch convention); internal/parser/expr.go:90: switch over binding powers handles bpPredicate in defaul
**Base:** db7bd18ac02aa62851932b9de345984d1214dd26
**Fixtures:** .work/step-22/
**Should:** <what the agent should have done instead: fill in, then move this case to cases.md>
**Must not:** verifier rejected: internal/parser/expr.go:128: predicate's switch over operators has no error default; unknown op silently becomes OpEq via cmpOps[op.Text] without ok check (CLAUDE.md closed-set switch convention); internal/parser/expr.go:90: switch over binding powers handles bpPredicate in defaul
**Input:**
````text
Your step from PLAN.md:

## Step 22: Expressions by Pratt parsing
depends: 21
decisions: D-06, D-07, D-03, D-05, D-46
mode: single
goal: Parse WHERE/ON expressions into sealed AST expression nodes with GRAMMAR §2 precedence, using binding powers.
notes: ParseExpr parses the whole of src as one expression: nothing may follow it, not even `;`. Its positions are relative to src, and an expression cut short by the end of input is a ParseError at the EOF position (Step 20). Inside ParseScript, Step 21's unterminated-statement rule applies instead. Comparisons, IS [NOT] NULL and BETWEEN are non-associative (GRAMMAR §2 predicate), and AND/OR are left-associative. There is no Paren node, because parentheses only shape the tree. Literal values are built with value.Int/Text/Bool/Null, with no stray fields. ast.Expr is sealed (D-07).
files: internal/ast/expr.go, internal/parser/expr.go
interface:
- internal/ast: type Expr interface { exprNode() }
- internal/ast: type ColumnRef struct { Table string; Column string }
- internal/ast: type Literal struct { Value value.Value }
- internal/ast: type CmpOp int
- internal/ast: const ( OpEq CmpOp = iota; OpNe; OpLt; OpLe; OpGt; OpGe )
- internal/ast: type Compare struct { Op CmpOp; Left Expr; Right Expr }
- internal/ast: type And struct { Left Expr; Right Expr }
- internal/ast: type Or struct { Left Expr; Right Expr }
- internal/ast: type IsNull struct { Expr Expr; Not bool }
- internal/ast: type Between struct { Expr Expr; Low Expr; High Expr }
- internal/parser: func ParseExpr(src string) (ast.Expr, error)
acceptance:
- WHEN ParseExpr gets `age`, it SHALL return ColumnRef{Column: "age"}; `U.City_ID` and `u . city_id` SHALL give ColumnRef{Table: "u", Column: "city_id"}. `5`, `-5`, `'x'`, `TRUE`, `false` and `NULL` SHALL give a Literal whose Value == value.Int(5), Int(-5), Text("x"), Bool(true), Bool(false) and Null()
- WHEN an integer literal is 9223372036854775807 or -9223372036854775808, it SHALL give Int(math.MaxInt64) or Int(math.MinInt64); WHEN it is 9223372036854775808, -9223372036854775809 or 99999999999999999999, ParseExpr SHALL return a *dberr.ParseError at 1:1 (the literal's first character, including `-`); `007` SHALL give Int(7) and `-0` Int(0)
- WHEN a string literal is decoded, `'L''Aquila'` SHALL give Text("L'Aquila"), `''` Text("") and `''''` Text("'"); a string holding `;`, `--`, a newline, `é` and a 0xFF byte SHALL give exactly the bytes between its quotes
- WHEN ParseExpr gets `a = 1`, `a <> 1`, `a < 1`, `a <= 1`, `a > 1` or `a >= 1`, it SHALL return Compare with OpEq, OpNe, OpLt, OpLe, OpGt or OpGe, Left ColumnRef a and Right Literal 1. Any operand SHALL be allowed on either side (`1 = a`, `NULL = NULL`, `a = b`, `'x' < u.name`), and no whitespace is needed: `age=-30` → Compare{OpEq, age, Int(-30)}
- WHEN ParseExpr gets `a IS NULL`, it SHALL return IsNull{Expr: a, Not: false}; `a is not null` SHALL give Not: true, and `NULL IS NULL` SHALL give IsNull{Literal Null, false}
- WHEN ParseExpr gets `a BETWEEN 1 AND 2`, it SHALL return Between{a, 1, 2}; `a BETWEEN -5 AND b.c` and `a BETWEEN (1) AND (2)` SHALL parse; `a BETWEEN 1 AND 2 AND b = 3` SHALL give And{Between{a,1,2}, Compare(b = 3)}
- WHEN precedence applies (GRAMMAR §2), then: `a = 40 OR a = 30 AND b = 10` SHALL give Or{a=40, And{a=30, b=10}}; `(a = 40 OR a = 30) AND b = 10` SHALL give And{Or{a=40, a=30}, b=10}; `a OR b AND c OR d` SHALL give Or{Or{a, And{b, c}}, d}; `a AND b AND c` SHALL give And{And{a,b},c}; `a OR b OR c` SHALL give Or{Or{a,b},c}; `x IS NULL AND y BETWEEN 1 AND 2 OR z` SHALL give Or{And{IsNull x, Between y}, z}
- WHEN an expression has parentheses, `((a))` SHALL give ColumnRef a; `(a) = (1)` SHALL give Compare(a, 1); `(a = 1) = TRUE` SHALL give Compare{OpEq, Compare(a = 1), TRUE}
- WHEN a comparison, IS or BETWEEN follows a complete predicate, ParseExpr SHALL return a ParseError at the second operator: `a = b = c` 1:7, `a < b < c` 1:7, `a IS NULL IS NULL` 1:11, `a = b IS NULL` 1:7, `a IS NULL = TRUE` 1:11, `a BETWEEN 1 AND 2 BETWEEN 3 AND 4` 1:19, `a BETWEEN 1 AND 2 = 3` 1:19
- WHEN src holds a construct GRAMMAR §1/§5 rejects, ParseExpr SHALL return a ParseError at it: `NOT a` 1:1, `a NOT BETWEEN 1 AND 2` 1:3, `a IS NOT 5` 1:10, `a != 1` 1:3, `a + 1` 1:3, `a - 1` 1:3, `a = -b` 1:5, `a LIKE 'x'` 1:3, `a IN (1)` 1:3, `a.b.c` 1:4, `a.*` 1:3, `*` 1:1, `count(a)` 1:6, `a BETWEEN 1 OR 2` 1:13, `a = 1;` 1:6, `a = 1 b` 1:7, `a = select` 1:5, `"a" = 1` 1:1
- WHEN src ends early, the ParseError SHALL be at the EOF position: "" 1:1, "   " 1:4, "-- c" 1:5, `a =` 1:4, `a AND` 1:6, `(a = 1` 1:7, `a BETWEEN 1` 1:12, `a BETWEEN 1 AND` 1:16, `a IS` 1:5, `a IS NOT` 1:9. `()` SHALL fail at 1:2 and `a = 1)` at 1:6, and `'abc` SHALL fail at 1:1 with Msg containing "unterminated"
- WHEN ParseExpr gets `a = 1` inside 1000 nested pairs of parentheses, it SHALL return Compare(a = 1); WHEN it gets 10000 comparisons joined by OR, it SHALL return a left-deep Or chain, without panicking
acceptance command: go test ./internal/parser
out of scope:
- Statements that contain expressions (Steps 23, 25)
- Type checking (`a = 'x'`, a non-BOOLEAN WHERE) and evaluation (Phase 4)
fix budget: 3
models: default

Tests for it are listed in .work/step-22/tests.md. Match the package paths and signatures in its Interface section exactly, and make the whole gate pass (vet, gofmt, tests, then the step's acceptance command) without changing tests. This step's DECISIONS.md entries are fixed. You may not create or edit any *_test.go file; the orchestrator rejects it. Record what you did in .work/step-22/impl.md (append if it exists), including an 'Untested internals' list: internal logic with edge cases the tests don't cover. If a test contradicts the step, make every other test pass and list each wrong test (name, file:line, the acceptance line it contradicts) in .work/step-22/test-bugs.md: the test-writer will fix or defend it. If a signature contradicts the step, or you are blocked, write .work/step-22/questions.md and stop. If .work/step-22/test-fixes.md exists, read it first: a REJECTED claim means the test stands and your code must change.

The gate currently fails. Output:
```
# lusql/internal/parser_test
# [lusql/internal/parser_test]
vet: internal/parser/expr_test.go:90:11: undefined: ast.Expr
```
````
