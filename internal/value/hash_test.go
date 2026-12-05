package value_test

import (
	"math"
	"testing"

	"lusql/internal/value"
)

// mustHash calls Hash and fails the test on error.
func mustHash(t *testing.T, v value.Value) uint64 {
	t.Helper()
	h, err := value.Hash(v)
	if err != nil {
		t.Fatalf("Hash(%s): unexpected error %v", show(v), err)
	}
	return h
}

// --- Acceptance 1: Compare(a, b) == 0 => Hash(a) == Hash(b) -----------------

func TestHashEqualForCompareEqualValues(t *testing.T) {
	cases := []struct{ a, b value.Value }{
		// Same constructor calls.
		{value.Null(), value.Null()},
		{value.Int(0), value.Int(0)},
		{value.Int(-1), value.Int(-1)},
		{value.Int(math.MinInt64), value.Int(math.MinInt64)},
		{value.Int(math.MaxInt64), value.Int(math.MaxInt64)},
		{value.Text(""), value.Text("")},
		{value.Text("héllo"), value.Text("hé" + "llo")},
		{value.Bool(false), value.Bool(false)},
		{value.Bool(true), value.Bool(true)},
		// Unused fields differ: Int.
		{value.Value{Kind: value.KindInt, I: 1, S: "x"}, value.Int(1)},
		{value.Value{Kind: value.KindInt, I: 1, B: true}, value.Int(1)},
		{value.Value{Kind: value.KindInt, I: 1, S: "a", B: false}, value.Value{Kind: value.KindInt, I: 1, S: "b", B: true}},
		// Unused fields differ: Text.
		{value.Value{Kind: value.KindText, S: "a", I: 1}, value.Text("a")},
		{value.Value{Kind: value.KindText, S: "a", B: true}, value.Text("a")},
		{value.Value{Kind: value.KindText, S: "", I: 7, B: true}, value.Text("")},
		// Unused fields differ: Bool.
		{value.Value{Kind: value.KindBool, B: true, I: 1}, value.Bool(true)},
		{value.Value{Kind: value.KindBool, B: false, S: "x"}, value.Bool(false)},
		{value.Value{Kind: value.KindBool, B: false, I: 3, S: "y"}, value.Value{Kind: value.KindBool, B: false, I: 4, S: "z"}},
		// NULLs with stray fields.
		{value.Value{Kind: value.KindNull, I: 5}, value.Null()},
		{value.Value{Kind: value.KindNull, S: "x"}, value.Null()},
		{value.Value{Kind: value.KindNull, B: true}, value.Null()},
		{value.Value{Kind: value.KindNull, I: 5, S: "x", B: true}, value.Value{Kind: value.KindNull, I: 6, S: "y"}},
	}
	for _, c := range cases {
		// Precondition from the spec: these pairs are Compare-equal.
		if got := mustCompare(t, c.a, c.b); got != 0 {
			t.Fatalf("precondition: Compare(%s, %s) = %d, want 0", show(c.a), show(c.b), got)
		}
		ha, hb := mustHash(t, c.a), mustHash(t, c.b)
		if ha != hb {
			t.Errorf("Hash(%s) = %#x, Hash(%s) = %#x; want equal (Compare = 0)", show(c.a), ha, show(c.b), hb)
		}
	}
}

// Exhaustive cross-check over a pool: every Compare-equal pair hashes equal.
func TestHashAgreesWithCompareOverPool(t *testing.T) {
	pool := []value.Value{
		value.Null(),
		{Kind: value.KindNull, I: 1, S: "a", B: true},
		value.Int(0), value.Int(1), value.Int(-1),
		{Kind: value.KindInt, I: 1, S: "1", B: true},
		{Kind: value.KindInt, I: 0, S: "", B: true},
		value.Text(""), value.Text("a"),
		{Kind: value.KindText, S: "a", I: 97, B: true},
		{Kind: value.KindText, S: "", I: 1},
		value.Bool(false), value.Bool(true),
		{Kind: value.KindBool, B: true, I: 1, S: "true"},
		{Kind: value.KindBool, B: false, I: 1, S: "x"},
	}
	for _, a := range pool {
		for _, b := range pool {
			cmp, err := value.Compare(a, b)
			if err != nil || cmp != 0 {
				continue
			}
			ha, hb := mustHash(t, a), mustHash(t, b)
			if ha != hb {
				t.Errorf("Hash(%s) = %#x, Hash(%s) = %#x; want equal (Compare = 0)", show(a), ha, show(b), hb)
			}
		}
	}
}

// --- Acceptance 2: deterministic within a process ---------------------------

func TestHashDeterministic(t *testing.T) {
	vals := []value.Value{
		value.Null(),
		{Kind: value.KindNull, I: 9, S: "z", B: true},
		value.Int(0), value.Int(42), value.Int(math.MinInt64), value.Int(math.MaxInt64),
		value.Text(""), value.Text("abc"), value.Text("é€"),
		value.Bool(false), value.Bool(true),
	}
	for _, v := range vals {
		first := mustHash(t, v)
		for i := 0; i < 5; i++ {
			if again := mustHash(t, v); again != first {
				t.Errorf("Hash(%s) call %d = %#x, first call = %#x; want same", show(v), i+2, again, first)
			}
		}
	}
}

// --- Acceptance 3: zero-ish values of each kind all differ ------------------

func TestHashZeroValuesOfEachKindDiffer(t *testing.T) {
	named := []struct {
		name string
		v    value.Value
	}{
		{"Int(0)", value.Int(0)},
		{"Bool(false)", value.Bool(false)},
		{"Text(\"\")", value.Text("")},
		{"Null()", value.Null()},
	}
	assertAllDistinct(t, named)
}

// --- Acceptance 4: listed distinct values all differ ------------------------

func TestHashListedDistinctValuesDiffer(t *testing.T) {
	named := []struct {
		name string
		v    value.Value
	}{
		{"Int(0)", value.Int(0)},
		{"Int(1)", value.Int(1)},
		{"Int(-1)", value.Int(-1)},
		{"Int(MinInt64)", value.Int(math.MinInt64)},
		{"Int(MaxInt64)", value.Int(math.MaxInt64)},
		{"Text(\"\")", value.Text("")},
		{"Text(\"a\")", value.Text("a")},
		{"Text(\"ab\")", value.Text("ab")},
		{"Text(\"ba\")", value.Text("ba")},
		{"Bool(false)", value.Bool(false)},
		{"Bool(true)", value.Bool(true)},
	}
	assertAllDistinct(t, named)
}

func assertAllDistinct(t *testing.T, named []struct {
	name string
	v    value.Value
}) {
	t.Helper()
	seen := map[uint64]string{}
	for _, n := range named {
		h := mustHash(t, n.v)
		if prev, ok := seen[h]; ok {
			t.Errorf("Hash(%s) == Hash(%s) == %#x; want distinct", n.name, prev, h)
			continue
		}
		seen[h] = n.name
	}
}

// --- Acceptance 5: unknown Kind -> error, no panic --------------------------

func TestHashUnknownKindErrorsWithoutPanic(t *testing.T) {
	bad := []value.Value{
		{Kind: value.Kind(99)},
		{Kind: value.Kind(99), I: 1, S: "a", B: true},
		{Kind: value.Kind(-1)},
		{Kind: value.KindBool + 1},
		{Kind: value.Kind(math.MaxInt32)},
	}
	for _, v := range bad {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("Hash(%s) panicked: %v", show(v), r)
				}
			}()
			if _, err := value.Hash(v); err == nil {
				t.Errorf("Hash(%s) error = nil, want non-nil", show(v))
			}
		}()
	}
}

// The four valid kinds must not error (guards against an over-eager kind check).
func TestHashValidKindsNoError(t *testing.T) {
	for _, v := range []value.Value{value.Null(), value.Int(0), value.Text(""), value.Bool(false), value.Bool(true)} {
		if _, err := value.Hash(v); err != nil {
			t.Errorf("Hash(%s): unexpected error %v", show(v), err)
		}
	}
}
