package value_test

import (
	"errors"
	"fmt"
	"math"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/value"
)

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

func show(v value.Value) string {
	return fmt.Sprintf("{Kind:%d I:%d S:%q B:%t}", int(v.Kind), v.I, v.S, v.B)
}

// mustCompare calls Compare and fails the test on error.
func mustCompare(t *testing.T, a, b value.Value) int {
	t.Helper()
	got, err := value.Compare(a, b)
	if err != nil {
		t.Fatalf("Compare(%s, %s): unexpected error %v", show(a), show(b), err)
	}
	return got
}

// --- Acceptance 1: constructors ---------------------------------------------

func TestKindConstantsAreDistinctAndNullIsZero(t *testing.T) {
	if value.KindNull != 0 {
		t.Fatalf("KindNull = %d, want 0 (iota start)", value.KindNull)
	}
	kinds := []value.Kind{value.KindNull, value.KindInt, value.KindText, value.KindBool}
	seen := map[value.Kind]bool{}
	for _, k := range kinds {
		if seen[k] {
			t.Fatalf("duplicate Kind constant %d", k)
		}
		seen[k] = true
	}
}

func TestNullConstructor(t *testing.T) {
	v := value.Null()
	if v.Kind != value.KindNull {
		t.Fatalf("Null().Kind = %d, want KindNull", v.Kind)
	}
	if v != (value.Value{}) {
		t.Fatalf("Null() = %s, want zero Value{}", show(v))
	}
}

func TestIntConstructor(t *testing.T) {
	for _, i := range []int64{5, 0, -7, math.MinInt64, math.MaxInt64} {
		v := value.Int(i)
		want := value.Value{Kind: value.KindInt, I: i}
		if v != want {
			t.Errorf("Int(%d) = %s, want %s", i, show(v), show(want))
		}
	}
}

func TestTextConstructor(t *testing.T) {
	for _, s := range []string{"a", "", "héllo"} {
		v := value.Text(s)
		want := value.Value{Kind: value.KindText, S: s}
		if v != want {
			t.Errorf("Text(%q) = %s, want %s", s, show(v), show(want))
		}
	}
}

func TestBoolConstructor(t *testing.T) {
	for _, b := range []bool{true, false} {
		v := value.Bool(b)
		want := value.Value{Kind: value.KindBool, B: b}
		if v != want {
			t.Errorf("Bool(%t) = %s, want %s", b, show(v), show(want))
		}
	}
}

// --- Acceptance 2: INTEGER ordering -----------------------------------------

func TestCompareIntExact(t *testing.T) {
	cases := []struct {
		a, b int64
		want int
	}{
		{1, 2, -1},
		{2, 1, 1},
		{5, 5, 0},
		{0, 0, 0},
		{-1, 0, -1},
		{0, -1, 1},
		{-5, -3, -1},
		{-3, -5, 1},
		{100, 1, 1}, // magnitude >1 must still give exactly 1
		{1, 100, -1},
		{math.MinInt64, math.MaxInt64, -1},
		{math.MaxInt64, math.MinInt64, 1},
		{math.MinInt64, math.MinInt64, 0},
		{math.MaxInt64, math.MaxInt64, 0},
		{math.MinInt64, 1, -1},
		{1, math.MinInt64, 1},
		{math.MaxInt64, -1, 1},
		{-1, math.MaxInt64, -1},
	}
	for _, c := range cases {
		got := mustCompare(t, value.Int(c.a), value.Int(c.b))
		if got != c.want {
			t.Errorf("Compare(Int(%d), Int(%d)) = %d, want exactly %d", c.a, c.b, got, c.want)
		}
	}
}

// --- Acceptance 3: TEXT ordering --------------------------------------------

func TestCompareTextByteOrder(t *testing.T) {
	// Each pair is strictly less-than: lo < hi.
	cases := []struct{ lo, hi string }{
		{"", "a"},
		{"a", "ab"},
		{"", "ab"},
		{"B", "a"}, // uppercase bytes sort before lowercase
		{"Z", "a"}, // not case-insensitive
		{"a", "b"},
		{"ab", "b"}, // byte order, not length order
		{"a", "a\x00"},
		{"z", "é"},            // 'z'=0x7A < 0xC3 0xA9; a locale collation would put é first
		{"é", "€"},            // 0xC3.. < 0xE2..
		{"€", "\xff"},         // raw high byte sorts after any valid lead byte < 0xFF
		{"e\u0301", "\u00e9"}, // no Unicode normalization: 'e'(0x65) < 0xC3
	}
	for _, c := range cases {
		if got := sign(mustCompare(t, value.Text(c.lo), value.Text(c.hi))); got != -1 {
			t.Errorf("Compare(Text(%q), Text(%q)) sign = %d, want -1", c.lo, c.hi, got)
		}
		if got := sign(mustCompare(t, value.Text(c.hi), value.Text(c.lo))); got != 1 {
			t.Errorf("Compare(Text(%q), Text(%q)) sign = %d, want 1", c.hi, c.lo, got)
		}
	}
}

func TestCompareTextEqual(t *testing.T) {
	for _, s := range []string{"", "a", "ab", "é€", "a\x00b"} {
		if got := mustCompare(t, value.Text(s), value.Text(s)); got != 0 {
			t.Errorf("Compare(Text(%q), Text(%q)) = %d, want 0", s, s, got)
		}
	}
}

// --- Acceptance 4: BOOLEAN ordering -----------------------------------------

func TestCompareBool(t *testing.T) {
	f, tr := value.Bool(false), value.Bool(true)
	if got := sign(mustCompare(t, f, tr)); got != -1 {
		t.Errorf("Compare(false, true) sign = %d, want -1", got)
	}
	if got := sign(mustCompare(t, tr, f)); got != 1 {
		t.Errorf("Compare(true, false) sign = %d, want 1", got)
	}
	if got := mustCompare(t, f, f); got != 0 {
		t.Errorf("Compare(false, false) = %d, want 0", got)
	}
	if got := mustCompare(t, tr, tr); got != 0 {
		t.Errorf("Compare(true, true) = %d, want 0", got)
	}
}

// --- Acceptance 5: NULL ordering (NULLs last) -------------------------------

func TestCompareNullNull(t *testing.T) {
	if got := mustCompare(t, value.Null(), value.Null()); got != 0 {
		t.Errorf("Compare(Null, Null) = %d, want 0", got)
	}
}

func TestCompareNullSortsLast(t *testing.T) {
	others := []value.Value{
		value.Int(0), value.Int(math.MaxInt64), value.Int(math.MinInt64),
		value.Text(""), value.Text("zzz"),
		value.Bool(false), value.Bool(true),
	}
	for _, o := range others {
		got, err := value.Compare(value.Null(), o)
		if err != nil {
			t.Errorf("Compare(Null, %s): unexpected error %v", show(o), err)
		} else if got != 1 {
			t.Errorf("Compare(Null, %s) = %d, want exactly 1", show(o), got)
		}
		got, err = value.Compare(o, value.Null())
		if err != nil {
			t.Errorf("Compare(%s, Null): unexpected error %v", show(o), err)
		} else if got != -1 {
			t.Errorf("Compare(%s, Null) = %d, want exactly -1", show(o), got)
		}
	}
}

// --- Acceptance 6: unused fields are ignored --------------------------------

func TestCompareIgnoresUnusedFields(t *testing.T) {
	cases := []struct{ a, b value.Value }{
		{value.Value{Kind: value.KindInt, I: 1, S: "x"}, value.Int(1)},
		{value.Value{Kind: value.KindInt, I: 1, S: "a", B: false}, value.Value{Kind: value.KindInt, I: 1, S: "b", B: true}},
		{value.Value{Kind: value.KindNull, I: 5}, value.Null()},
		{value.Value{Kind: value.KindNull, I: 5, S: "x", B: true}, value.Value{Kind: value.KindNull, I: 6, S: "y"}},
		{value.Value{Kind: value.KindText, S: "a", I: 1}, value.Value{Kind: value.KindText, S: "a", I: 2}},
		{value.Value{Kind: value.KindText, S: "a", B: true}, value.Text("a")},
		{value.Value{Kind: value.KindBool, B: true, I: 1}, value.Value{Kind: value.KindBool, B: true, I: 2}},
		{value.Value{Kind: value.KindBool, B: false, S: "x"}, value.Bool(false)},
	}
	for _, c := range cases {
		if got := mustCompare(t, c.a, c.b); got != 0 {
			t.Errorf("Compare(%s, %s) = %d, want 0", show(c.a), show(c.b), got)
		}
		if got := mustCompare(t, c.b, c.a); got != 0 {
			t.Errorf("Compare(%s, %s) = %d, want 0", show(c.b), show(c.a), got)
		}
	}
}

// Stray fields must not decide the order either: the used field does.
func TestCompareOrdersByUsedFieldOnly(t *testing.T) {
	cases := []struct {
		lo, hi value.Value
	}{
		// Int: I decides even though S/B say otherwise.
		{value.Value{Kind: value.KindInt, I: 1, S: "z", B: true}, value.Value{Kind: value.KindInt, I: 2, S: "a"}},
		// Text: S decides even though I says otherwise.
		{value.Value{Kind: value.KindText, S: "a", I: 9}, value.Value{Kind: value.KindText, S: "b", I: 1}},
		// Bool: B decides even though I says otherwise.
		{value.Value{Kind: value.KindBool, B: false, I: 9}, value.Value{Kind: value.KindBool, B: true, I: 1}},
	}
	for _, c := range cases {
		if got := sign(mustCompare(t, c.lo, c.hi)); got != -1 {
			t.Errorf("Compare(%s, %s) sign = %d, want -1", show(c.lo), show(c.hi), got)
		}
		if got := sign(mustCompare(t, c.hi, c.lo)); got != 1 {
			t.Errorf("Compare(%s, %s) sign = %d, want 1", show(c.hi), show(c.lo), got)
		}
	}
}

// --- Acceptance 7: different non-NULL kinds -> *dberr.TypeError -------------

func TestCompareMixedKindsTypeError(t *testing.T) {
	vals := map[string]value.Value{
		"Int(1)":      value.Int(1),
		"Int(0)":      value.Int(0),
		"Text(\"1\")": value.Text("1"),
		"Text(\"\")":  value.Text(""),
		"Bool(false)": value.Bool(false),
		"Bool(true)":  value.Bool(true),
	}
	for an, a := range vals {
		for bn, b := range vals {
			if a.Kind == b.Kind {
				continue
			}
			_, err := value.Compare(a, b)
			var te *dberr.TypeError
			if !errors.As(err, &te) {
				t.Errorf("Compare(%s, %s) error = %v (%T), want *dberr.TypeError", an, bn, err, err)
			}
		}
	}
}

// Mixed kinds whose payload fields happen to agree still error: no coercion (D-04).
func TestCompareMixedKindsNoCoercion(t *testing.T) {
	cases := []struct{ a, b value.Value }{
		{value.Int(0), value.Bool(false)},
		{value.Bool(false), value.Int(0)},
		{value.Value{Kind: value.KindInt, I: 1, S: "1"}, value.Text("1")},
		{value.Value{Kind: value.KindText, S: "x", I: 1}, value.Int(1)},
		{value.Value{Kind: value.KindBool, B: true, I: 1}, value.Value{Kind: value.KindInt, I: 1, B: true}},
	}
	for _, c := range cases {
		_, err := value.Compare(c.a, c.b)
		var te *dberr.TypeError
		if !errors.As(err, &te) {
			t.Errorf("Compare(%s, %s) error = %v, want *dberr.TypeError", show(c.a), show(c.b), err)
		}
	}
}

// --- Acceptance 8: unknown Kind -> error, no panic --------------------------

func TestCompareUnknownKindErrorsWithoutPanic(t *testing.T) {
	bad := []value.Value{
		{Kind: value.Kind(99)},
		{Kind: value.Kind(99), I: 1, S: "a", B: true},
		{Kind: value.Kind(-1)},
		{Kind: value.KindBool + 1},
	}
	good := []value.Value{
		value.Null(), value.Int(1), value.Text("a"), value.Bool(true),
	}
	try := func(a, b value.Value) {
		t.Helper()
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("Compare(%s, %s) panicked: %v", show(a), show(b), r)
			}
		}()
		if _, err := value.Compare(a, b); err == nil {
			t.Errorf("Compare(%s, %s) error = nil, want non-nil", show(a), show(b))
		}
	}
	for _, x := range bad {
		try(x, x)
		for _, y := range bad {
			try(x, y)
		}
		for _, g := range good {
			try(x, g)
			try(g, x)
		}
	}
}
