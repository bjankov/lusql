## Interface

- internal/value: type Kind int
- internal/value: const ( KindNull Kind = iota; KindInt; KindText; KindBool )
- internal/value: type Value struct { Kind Kind; I int64; S string; B bool }
- internal/value: func Null() Value
- internal/value: func Int(i int64) Value
- internal/value: func Text(s string) Value
- internal/value: func Bool(b bool) Value
- internal/value: func Compare(a, b Value) (int, error)

Also used (existing): internal/dberr: type TypeError struct { Msg string }

## Tests → acceptance lines

File: `internal/value/value_test.go` (package `value_test`)

| Test | Acceptance line |
|---|---|
| TestKindConstantsAreDistinctAndNullIsZero | 1: constructors / Kind constants (KindNull is the iota zero, so Null() == Value{}) |
| TestNullConstructor | 1: Null() has KindNull and equals zero Value{} |
| TestIntConstructor | 1: Int(i) → {KindInt, I: i}, other fields zero (incl. Min/MaxInt64) |
| TestTextConstructor | 1: Text(s) → {KindText, S: s} |
| TestBoolConstructor | 1: Bool(b) → {KindBool, B: b}, both true and false |
| TestCompareIntExact | 2: exact -1/0/1, both sides of each boundary, magnitude >1 difference, MinInt64 vs MaxInt64 both ways (overflow) |
| TestCompareTextByteOrder | 3: "" < "a" < "ab", "B" < "a", byte (not length/case/locale/normalized) order, multi-byte UTF-8 by bytes; checked in both directions (sign only — step only fixes exact values for INTEGER and NULL) |
| TestCompareTextEqual | 3: equal strings → 0 |
| TestCompareBool | 4: false < true, both directions, equal → 0 |
| TestCompareNullNull | 5: NULL vs NULL → 0 |
| TestCompareNullSortsLast | 5: only a NULL → exactly 1, only b NULL → exactly -1, against every non-NULL kind; no error |
| TestCompareIgnoresUnusedFields | 6: same-kind values differing only in unused fields → 0, both directions, every kind |
| TestCompareOrdersByUsedFieldOnly | 6 (other side): stray fields don't override the used field's order |
| TestCompareMixedKindsTypeError | 7 (error path): every ordered pair of distinct non-NULL kinds → *dberr.TypeError via errors.As |
| TestCompareMixedKindsNoCoercion | 7 (error path): Int(0) vs Bool(false), Int(1) vs Text("1") with agreeing payloads still error (D-04 no coercion) |
| TestCompareUnknownKindErrorsWithoutPanic | 8 (error path): Kind(99), Kind(-1), KindBool+1 vs themselves, each other, and every valid kind incl. NULL (either side) → non-nil error, no panic (error kind not pinned: step doesn't fix it) |

## Notes for the implementer

- Unknown Kind must be rejected even when the other side is NULL (the line says "either value"), so check validity before the NULL rules.
- Not run against an implementation: the package has no non-test files yet, so `go test ./internal/value` fails to build (expected first-round failure). Other packages pass.
