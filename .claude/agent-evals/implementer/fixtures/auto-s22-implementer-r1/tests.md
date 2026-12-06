## Interface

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

Notes on how the tests read this interface (same convention as Step 21's
`ast.DropTable`):
- Nodes are **struct values**, not pointers: the marker method has a value
  receiver (`func (Compare) exprNode() {}`), and ParseExpr returns and nests
  values (`ast.Compare{...}`, never `&ast.Compare{...}`). The tests compare
  trees with `reflect.DeepEqual` against value trees, which also catches
  stray fields in a Literal's `value.Value` (it must be exactly
  value.Int/Text/Bool/Null).
- Errors are checked by kind (`errors.As` → `*dberr.ParseError`) and Line:Col.
  Msg is checked only for "unterminated" (the only message the step fixes).
- The tests do not check what Expr is returned alongside an error.

## Tests → acceptance lines

All tests are in `internal/parser/expr_test.go` (package `parser_test`).
The compile-time `var (...)` block checks that every node type implements
`ast.Expr` as a value and that ParseExpr has the interface's signature.

| Test | Acceptance line |
|---|---|
| TestExprOperandsFromStep | 1: `age`, `U.City_ID`, `u . city_id`, the six literals |
| TestExprOperandsMore | 1: case folding of identifiers (not strings), whitespace/comments around `.`, keyword case, non-reserved `plan` |
| TestExprIntegerRangeFromStep | 2: the step's exact examples |
| TestExprIntegerRangeMore | 2: limit±1 (MaxInt64-1, MinInt64+1, MaxInt64+1 via leading zeros, 2^64), leading zeros, and the error position is the literal's first character inside comparisons, BETWEEN and on line 2 |
| TestExprStringsFromStep | 3: `'L''Aquila'`, `''`, `''''`, and `;`/`--`/newline/é/0xFF |
| TestExprStringsMore | 3: `''` at start/end, no backslash escapes, strings holding `--`/`;` in a larger expression |
| TestExprComparisonsFromStep | 4: all six operators, operands on either side, `age=-30` |
| TestExprComparisonsMore | 4: each operator without whitespace and with mixed operands; CmpOp constants 0..5 |
| TestExprSplitOperatorsAreErrors | 4 / GRAMMAR §1 operators (error path): `< >`, `< =`, `==`, `><`, `=<` |
| TestExprIsNullFromStep | 5: the step's examples |
| TestExprIsNullMore | 5: mixed case, other operand kinds, parenthesised predicate as operand; errors `IS 5`, `IS TRUE`, `IS NOT NOT NULL` |
| TestExprBetweenFromStep | 6: the step's examples |
| TestExprBetweenMore | 6: BETWEEN combined with AND/OR, parenthesised expressions as bounds; errors for missing AND, comparison in a bound, trailing predicate operator |
| TestExprPrecedenceFromStep | 7: the step's six examples |
| TestExprPrecedenceMore | 7: more AND/OR mixes, parentheses overriding, left associativity; errors for misplaced AND/OR |
| TestExprParenthesesFromStep | 8: `((a))`, `(a) = (1)`, `(a = 1) = TRUE` |
| TestExprParenthesesMore | 8: parenthesised literals/predicates as comparison operands; errors for `(a)(b)`, `(a))`, `a = ()` |
| TestExprNonAssociativeFromStep | 9: the step's seven examples |
| TestExprNonAssociativeMore | 9: other operator pairs, inside AND/OR, after a parenthesised predicate, on line 2 |
| TestExprRejectedConstructsFromStep | 10: the step's eighteen examples |
| TestExprRejectedConstructsMore | 10: NOT/LIKE/IN variants, arithmetic, `a-1` (literal `-1` after an operand), bad `.` forms, `;` and trailing tokens, illegal bytes, code-point columns, multi-line positions |
| TestExprEarlyEOFFromStep | 11: the step's examples, `()`, `a = 1)`, `'abc` + "unterminated" |
| TestExprEarlyEOFMore | 11: EOF on line 2/3, after comments, inside parentheses/BETWEEN/qualified name; unterminated strings mid-expression |
| TestExprDeepParentheses | 12: 1000 nested parens → Compare(a = 1); also one `)` short (EOF error) and one too many (error at the extra `)`) |
| TestExprLongOrChain | 12: 10000 comparisons joined by OR → left-deep Or chain, checked node by node without recursion |
| TestExprLongAndChain | 7 + 12: the same for AND (left-associative per the notes) |
| TestParseExprIsRepeatable | general: no state is shared between calls |

Expected values were checked against a throwaway reference implementation
(all tests passed; a right-associative mutant and a pointer-node mutant both
failed), which was then deleted.
