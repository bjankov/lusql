// Package value defines the tagged Value used by every engine layer and the
// single total-order Compare over it (D-05). There is no coercion between
// kinds (D-04).
package value

import (
	"fmt"
	"strings"

	"lusql/internal/dberr"
)

// Kind is the type tag of a Value.
type Kind int

// The closed set of value kinds. KindNull is the zero Kind, so the zero
// Value is NULL.
const (
	KindNull Kind = iota
	KindInt
	KindText
	KindBool
)

// Value is a tagged SQL value. Only the field matching Kind is meaningful:
// I for KindInt, S for KindText, B for KindBool; KindNull uses none.
type Value struct {
	Kind Kind
	I    int64
	S    string
	B    bool
}

// Null returns the NULL value (equal to the zero Value).
func Null() Value { return Value{} }

// Int returns an INTEGER value.
func Int(i int64) Value { return Value{Kind: KindInt, I: i} }

// Text returns a TEXT value.
func Text(s string) Value { return Value{Kind: KindText, S: s} }

// Bool returns a BOOLEAN value.
func Bool(b bool) Value { return Value{Kind: KindBool, B: b} }

// Compare orders a and b, returning -1, 0 or 1. Values of the same kind
// compare by their payload (integers numerically, text byte by byte, false
// before true). NULL equals NULL and sorts after every non-NULL value.
// Non-NULL values of different kinds yield a *dberr.TypeError; a Kind outside
// the defined constants yields an error.
func Compare(a, b Value) (int, error) {
	if a.Kind != b.Kind {
		if err := checkKind(a.Kind); err != nil {
			return 0, err
		}
		if err := checkKind(b.Kind); err != nil {
			return 0, err
		}
		if a.Kind == KindNull {
			return 1, nil
		}
		if b.Kind == KindNull {
			return -1, nil
		}
		return 0, &dberr.TypeError{Msg: fmt.Sprintf("cannot compare kind %d with kind %d", a.Kind, b.Kind)}
	}
	switch a.Kind {
	case KindNull:
		return 0, nil
	case KindInt:
		if uint64(a.I) < uint64(b.I) {
			return -1, nil
		}
		if uint64(a.I) > uint64(b.I) {
			return 1, nil
		}
		return 0, nil
	case KindText:
		return strings.Compare(a.S, b.S), nil
	case KindBool:
		if a.B == b.B {
			return 0, nil
		}
		if b.B {
			return -1, nil
		}
		return 1, nil
	default:
		return 0, fmt.Errorf("compare: unhandled kind %d", a.Kind)
	}
}

// checkKind reports an error if k is not one of the defined Kind constants.
func checkKind(k Kind) error {
	if k < KindNull || k > KindBool {
		return fmt.Errorf("compare: unhandled kind %d", k)
	}
	return nil
}
