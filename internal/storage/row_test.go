package storage_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/storage"
	"lusql/internal/value"
)

// Step 7: row encoding with column count, decoded with NULL padding
// (D-21, D-18, D-04, D-05, D-46).

const (
	kInt  = value.KindInt
	kText = value.KindText
	kBool = value.KindBool
)

// --- helpers ----------------------------------------------------------------

func show(v value.Value) string {
	return fmt.Sprintf("{Kind:%d I:%d S:%q B:%t}", v.Kind, v.I, v.S, v.B)
}

func showRow(r []value.Value) string {
	s := "["
	for i, v := range r {
		if i > 0 {
			s += " "
		}
		s += show(v)
	}
	return s + "]"
}

// encode calls EncodeRow, converting a panic into a test failure.
func encode(t *testing.T, cols []value.Kind, row []value.Value) (out []byte, err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("EncodeRow(%v, %s) panicked: %v", cols, showRow(row), r)
		}
	}()
	return storage.EncodeRow(cols, row)
}

// decode calls DecodeRow, converting a panic into a test failure.
func decode(t *testing.T, cols []value.Kind, data []byte) (out []value.Value, err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("DecodeRow(%v, % x) panicked: %v", cols, data, r)
		}
	}()
	return storage.DecodeRow(cols, data)
}

func mustEncode(t *testing.T, cols []value.Kind, row []value.Value) []byte {
	t.Helper()
	b, err := encode(t, cols, row)
	if err != nil {
		t.Fatalf("EncodeRow(%v, %s): unexpected error %v", cols, showRow(row), err)
	}
	return b
}

func mustDecode(t *testing.T, cols []value.Kind, data []byte) []value.Value {
	t.Helper()
	r, err := decode(t, cols, data)
	if err != nil {
		t.Fatalf("DecodeRow(%v, % x): unexpected error %v", cols, data, err)
	}
	return r
}

func wantRow(t *testing.T, ctx string, got, want []value.Value) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %d values %s, want %d values %s", ctx, len(got), showRow(got), len(want), showRow(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%s: value %d = %s, want %s", ctx, i, show(got[i]), show(want[i]))
		}
	}
}

func roundTrip(t *testing.T, cols []value.Kind, row []value.Value) {
	t.Helper()
	data := mustEncode(t, cols, row)
	got := mustDecode(t, cols, data)
	wantRow(t, fmt.Sprintf("round trip %v %s", cols, showRow(row)), got, row)
}

func wantExecError(t *testing.T, ctx string, err error) {
	t.Helper()
	var e *dberr.ExecError
	if !errors.As(err, &e) {
		t.Errorf("%s: err = %v (%T), want *dberr.ExecError", ctx, err, err)
	}
}

func wantTypeError(t *testing.T, ctx string, err error) {
	t.Helper()
	var e *dberr.TypeError
	if !errors.As(err, &e) {
		t.Errorf("%s: err = %v (%T), want *dberr.TypeError", ctx, err, err)
	}
}

// kindsCycle returns n column kinds cycling INTEGER, TEXT, BOOLEAN from start.
func kindsCycle(n, start int) []value.Kind {
	all := []value.Kind{kInt, kText, kBool}
	out := make([]value.Kind, n)
	for i := range out {
		out[i] = all[(i+start)%3]
	}
	return out
}

// sample returns a distinct non-NULL value of kind k for position i.
func sample(k value.Kind, i int) value.Value {
	switch k {
	case kInt:
		return value.Int(int64(i*1000 - 7))
	case kText:
		return value.Text(fmt.Sprintf("t%d-é", i))
	case kBool:
		return value.Bool(i%2 == 0)
	}
	panic(fmt.Sprintf("sample: bad kind %d", k))
}

func fullRow(cols []value.Kind) []value.Value {
	row := make([]value.Value, len(cols))
	for i, k := range cols {
		row[i] = sample(k, i)
	}
	return row
}

func threeColRow() ([]value.Kind, []value.Value) {
	return []value.Kind{kInt, kText, kBool},
		[]value.Value{value.Int(42), value.Text("héllo"), value.Bool(true)}
}

// --- AC1: round trip of [INTEGER, TEXT, BOOLEAN] ----------------------------

func TestRoundTripThreeColumnsAllValueCombinations(t *testing.T) {
	cols := []value.Kind{kInt, kText, kBool}
	ints := []value.Value{value.Int(0), value.Int(-1), value.Int(math.MinInt64), value.Int(math.MaxInt64), value.Null()}
	texts := []value.Value{value.Text(""), value.Text("héllo"), value.Text("a\x00b"), value.Null()}
	bools := []value.Value{value.Bool(false), value.Bool(true), value.Null()}
	for _, a := range ints {
		for _, b := range texts {
			for _, c := range bools {
				roundTrip(t, cols, []value.Value{a, b, c})
			}
		}
	}
}

func TestRoundTripSingleColumnEachKind(t *testing.T) {
	cases := []struct {
		k value.Kind
		v value.Value
	}{
		{kInt, value.Int(0)}, {kInt, value.Int(-1)}, {kInt, value.Int(math.MinInt64)}, {kInt, value.Int(math.MaxInt64)},
		{kText, value.Text("")}, {kText, value.Text("héllo")}, {kText, value.Text("a\x00b")},
		{kBool, value.Bool(false)}, {kBool, value.Bool(true)},
		{kInt, value.Null()}, {kText, value.Null()}, {kBool, value.Null()},
	}
	for _, c := range cases {
		roundTrip(t, []value.Kind{c.k}, []value.Value{c.v})
	}
}

func TestRoundTripSeveralTextColumns(t *testing.T) {
	// Several variable-size fields, with NULL and empty ones between them.
	cols := []value.Kind{kText, kInt, kText, kText, kBool, kText}
	rows := [][]value.Value{
		{value.Text("first"), value.Int(5), value.Text(""), value.Text("third"), value.Bool(false), value.Text("x\x00y")},
		{value.Text(""), value.Null(), value.Null(), value.Text("only"), value.Null(), value.Text("")},
		{value.Null(), value.Int(1), value.Text("ab"), value.Null(), value.Bool(true), value.Null()},
	}
	for _, r := range rows {
		roundTrip(t, cols, r)
	}
}

// --- AC2: zero values are not NULL; NULL decodes to exactly Null() ----------

func TestZeroValuesAreNotNull(t *testing.T) {
	cases := []struct {
		k value.Kind
		v value.Value
	}{
		{kText, value.Text("")}, {kInt, value.Int(0)}, {kBool, value.Bool(false)},
	}
	for _, c := range cases {
		got := mustDecode(t, []value.Kind{c.k}, mustEncode(t, []value.Kind{c.k}, []value.Value{c.v}))
		if len(got) != 1 {
			t.Fatalf("decoded %d values, want 1", len(got))
		}
		if got[0].Kind == value.KindNull {
			t.Errorf("round trip of %s gave NULL", show(c.v))
		}
		if got[0] != c.v {
			t.Errorf("round trip of %s = %s", show(c.v), show(got[0]))
		}
	}
}

func TestNullDecodesToExactNullInEveryColumnKind(t *testing.T) {
	for _, k := range []value.Kind{kInt, kText, kBool} {
		got := mustDecode(t, []value.Kind{k}, mustEncode(t, []value.Kind{k}, []value.Value{value.Null()}))
		if len(got) != 1 || got[0] != value.Null() {
			t.Errorf("NULL in column kind %d decoded as %s, want Null()", k, showRow(got))
		}
	}
	// Also beside non-NULL neighbours, so stray payload can't leak in.
	cols := []value.Kind{kInt, kText, kBool, kInt, kText, kBool}
	row := []value.Value{value.Int(77), value.Null(), value.Bool(true), value.Null(), value.Text("zz"), value.Null()}
	roundTrip(t, cols, row)
}

// --- AC3: stray fields are dropped ------------------------------------------

func TestStrayFieldsAreDropped(t *testing.T) {
	cases := []struct {
		k    value.Kind
		in   value.Value
		want value.Value
	}{
		{kInt, value.Value{Kind: value.KindInt, I: 1, S: "x"}, value.Int(1)},
		{kInt, value.Value{Kind: value.KindInt, I: 1, B: true}, value.Int(1)},
		{kText, value.Value{Kind: value.KindText, S: "a", I: 9, B: true}, value.Text("a")},
		{kBool, value.Value{Kind: value.KindBool, B: true, I: 3, S: "y"}, value.Bool(true)},
		{kBool, value.Value{Kind: value.KindBool, B: false, I: 3}, value.Bool(false)},
		{kInt, value.Value{Kind: value.KindNull, I: 5, S: "s", B: true}, value.Null()},
		{kText, value.Value{Kind: value.KindNull, S: "s"}, value.Null()},
	}
	for _, c := range cases {
		got := mustDecode(t, []value.Kind{c.k}, mustEncode(t, []value.Kind{c.k}, []value.Value{c.in}))
		if len(got) != 1 || got[0] != c.want {
			t.Errorf("round trip of %s in kind %d = %s, want %s", show(c.in), c.k, showRow(got), show(c.want))
		}
	}
	// In a multi-column row too.
	cols := []value.Kind{kText, kInt, kBool}
	in := []value.Value{
		{Kind: value.KindText, S: "q", I: 1},
		{Kind: value.KindInt, I: 1, S: "x"},
		{Kind: value.KindBool, B: true, S: "z"},
	}
	got := mustDecode(t, cols, mustEncode(t, cols, in))
	wantRow(t, "stray fields, 3 columns", got, []value.Value{value.Text("q"), value.Int(1), value.Bool(true)})
}

// --- AC4: null bitmap byte boundaries ---------------------------------------

func TestNullBitmapBoundaries(t *testing.T) {
	for _, n := range []int{1, 7, 8, 9, 16, 17} {
		for start := 0; start < 3; start++ {
			cols := kindsCycle(n, start)

			noNull := fullRow(cols)
			roundTrip(t, cols, noNull)

			allNull := make([]value.Value, n)
			for i := range allNull {
				allNull[i] = value.Null()
			}
			roundTrip(t, cols, allNull)

			lastNull := fullRow(cols)
			lastNull[n-1] = value.Null()
			roundTrip(t, cols, lastNull)

			if n > 8 {
				at8 := fullRow(cols)
				at8[8] = value.Null()
				roundTrip(t, cols, at8)
			}
		}
	}
}

func TestEachSingleNullPositionRoundTrips(t *testing.T) {
	// Every position, each with only that one NULL (and its complement),
	// so no bit of the bitmap is shared with or shifted onto another.
	n := 17
	cols := kindsCycle(n, 0)
	for p := 0; p < n; p++ {
		row := fullRow(cols)
		row[p] = value.Null()
		roundTrip(t, cols, row)

		inv := make([]value.Value, n)
		for i := range inv {
			inv[i] = value.Null()
		}
		inv[p] = sample(cols[p], p)
		roundTrip(t, cols, inv)
	}
}

// --- AC5: pad-on-read (D-18) ------------------------------------------------

func TestDecodePadsMissingTrailingColumnsWithNull(t *testing.T) {
	for _, k := range []int{1, 8, 9} {
		for extra := 1; extra <= 3; extra++ {
			for start := 0; start < 3; start++ {
				cols := kindsCycle(k, 0)
				row := fullRow(cols)
				data := mustEncode(t, cols, row)

				wider := append(append([]value.Kind{}, cols...), kindsCycle(extra, start)...)
				got := mustDecode(t, wider, data)

				want := append([]value.Value{}, row...)
				for i := 0; i < extra; i++ {
					want = append(want, value.Null())
				}
				wantRow(t, fmt.Sprintf("k=%d decoded with %d more (start %d)", k, extra, start), got, want)
			}
		}
	}
}

func TestDecodePadsRowWithTrailingStoredNull(t *testing.T) {
	// A stored NULL followed by padded NULLs; and a stored text before padding.
	cols := []value.Kind{kInt, kText}
	row := []value.Value{value.Int(3), value.Null()}
	got := mustDecode(t, []value.Kind{kInt, kText, kBool}, mustEncode(t, cols, row))
	wantRow(t, "stored NULL then pad", got, []value.Value{value.Int(3), value.Null(), value.Null()})

	cols = []value.Kind{kText}
	row = []value.Value{value.Text("abc")}
	got = mustDecode(t, []value.Kind{kText, kText}, mustEncode(t, cols, row))
	wantRow(t, "stored text then text pad", got, []value.Value{value.Text("abc"), value.Null()})
}

// --- AC6: decoding with fewer columns than stored ---------------------------

func TestDecodeWithFewerColumnsFails(t *testing.T) {
	cases := []struct{ stored, decodeAs int }{
		{3, 2}, {9, 8}, {1, 0}, {17, 16}, {9, 1},
	}
	for _, c := range cases {
		cols := kindsCycle(c.stored, 0)
		data := mustEncode(t, cols, fullRow(cols))
		_, err := decode(t, cols[:c.decodeAs], data)
		wantExecError(t, fmt.Sprintf("%d columns decoded as %d", c.stored, c.decodeAs), err)
	}
	// nil cols for a 1-column row.
	data := mustEncode(t, []value.Kind{kInt}, []value.Value{value.Int(1)})
	_, err := decode(t, nil, data)
	wantExecError(t, "1 column decoded with nil cols", err)
}

// --- AC7: row length must match cols ----------------------------------------

func TestEncodeRowLengthMismatchFails(t *testing.T) {
	cols := []value.Kind{kInt, kText, kBool}
	shorter := []value.Value{value.Int(1), value.Text("a")}
	longer := []value.Value{value.Int(1), value.Text("a"), value.Bool(true), value.Int(2)}
	for name, row := range map[string][]value.Value{"shorter": shorter, "longer": longer} {
		_, err := encode(t, cols, row)
		wantExecError(t, "row "+name+" than cols", err)
	}
	_, err := encode(t, []value.Kind{kInt}, nil)
	wantExecError(t, "nil row for 1 column", err)
	_, err = encode(t, []value.Kind{kInt}, []value.Value{value.Null(), value.Null()})
	wantExecError(t, "2 NULLs for 1 column", err)
}

// --- AC8: empty cols --------------------------------------------------------

func TestEncodeEmptyColsFails(t *testing.T) {
	_, err := encode(t, nil, nil)
	wantExecError(t, "EncodeRow(nil, nil)", err)
	_, err = encode(t, []value.Kind{}, []value.Value{})
	wantExecError(t, "EncodeRow([], [])", err)
}

// --- AC9: value kind must match column kind (D-04: no coercion) -------------

func TestEncodeKindMismatchIsTypeError(t *testing.T) {
	cases := []struct {
		cols []value.Kind
		row  []value.Value
	}{
		{[]value.Kind{kInt}, []value.Value{value.Text("1")}},
		{[]value.Kind{kBool}, []value.Value{value.Int(0)}},
		{[]value.Kind{kText}, []value.Value{value.Bool(true)}},
		{[]value.Kind{kInt}, []value.Value{value.Bool(false)}},
		// Mismatch in a later column, after valid ones.
		{[]value.Kind{kInt, kText, kBool}, []value.Value{value.Int(1), value.Text("a"), value.Int(1)}},
		{[]value.Kind{kInt, kText, kBool}, []value.Value{value.Null(), value.Int(5), value.Null()}},
	}
	for _, c := range cases {
		_, err := encode(t, c.cols, c.row)
		wantTypeError(t, fmt.Sprintf("EncodeRow(%v, %s)", c.cols, showRow(c.row)), err)
	}
}

func TestEncodeNullFitsEveryColumnKind(t *testing.T) {
	// The boundary of AC9: NULL is not a kind mismatch.
	for _, k := range []value.Kind{kInt, kText, kBool} {
		if _, err := encode(t, []value.Kind{k}, []value.Value{value.Null()}); err != nil {
			t.Errorf("EncodeRow([%d], [Null()]): unexpected error %v", k, err)
		}
	}
}

// --- AC10: invalid kinds are errors, not panics -----------------------------

func TestEncodeInvalidColumnKindFails(t *testing.T) {
	for _, bad := range []value.Kind{value.KindNull, value.Kind(99)} {
		rows := [][]value.Value{
			{value.Null()},
			{value.Int(1)},
		}
		for _, r := range rows {
			if _, err := encode(t, []value.Kind{bad}, r); err == nil {
				t.Errorf("EncodeRow([%d], %s): want error, got nil", bad, showRow(r))
			}
		}
		// Invalid kind after a valid column.
		if _, err := encode(t, []value.Kind{kInt, bad}, []value.Value{value.Int(1), value.Null()}); err == nil {
			t.Errorf("EncodeRow([INT %d], [1 NULL]): want error, got nil", bad)
		}
	}
}

func TestEncodeInvalidValueKindFails(t *testing.T) {
	bad := value.Value{Kind: value.Kind(99), I: 1}
	for _, k := range []value.Kind{kInt, kText, kBool} {
		if _, err := encode(t, []value.Kind{k}, []value.Value{bad}); err == nil {
			t.Errorf("EncodeRow([%d], [Kind(99)]): want error, got nil", k)
		}
	}
	if _, err := encode(t, []value.Kind{kText, kInt}, []value.Value{value.Text("a"), bad}); err == nil {
		t.Errorf("EncodeRow([TEXT INT], [a Kind(99)]): want error, got nil")
	}
}

func TestDecodeInvalidColumnKindFails(t *testing.T) {
	stored := []value.Kind{kInt, kInt}
	data := mustEncode(t, stored, []value.Value{value.Int(1), value.Int(2)})
	for _, bad := range []value.Kind{value.KindNull, value.Kind(99)} {
		if _, err := decode(t, []value.Kind{kInt, bad}, data); err == nil {
			t.Errorf("DecodeRow([INT %d], 2-column row): want error, got nil", bad)
		}
		if _, err := decode(t, []value.Kind{bad, kInt}, data); err == nil {
			t.Errorf("DecodeRow([%d INT], 2-column row): want error, got nil", bad)
		}
		// Invalid kind in a padded position.
		if _, err := decode(t, []value.Kind{kInt, kInt, bad}, data); err == nil {
			t.Errorf("DecodeRow([INT INT %d], 2-column row): want error, got nil", bad)
		}
	}
}

// --- AC11: truncated, nil and over-long data --------------------------------

func validEncodings(t *testing.T) []struct {
	cols []value.Kind
	data []byte
} {
	t.Helper()
	var out []struct {
		cols []value.Kind
		data []byte
	}
	add := func(cols []value.Kind, row []value.Value) {
		out = append(out, struct {
			cols []value.Kind
			data []byte
		}{cols, mustEncode(t, cols, row)})
	}
	c3, r3 := threeColRow()
	add(c3, r3)
	add([]value.Kind{kInt}, []value.Value{value.Int(math.MaxInt64)})
	add([]value.Kind{kText}, []value.Value{value.Text("abcdef")})
	add([]value.Kind{kText}, []value.Value{value.Text("")})
	add([]value.Kind{kBool}, []value.Value{value.Bool(true)})
	add([]value.Kind{kInt}, []value.Value{value.Null()})
	add([]value.Kind{kText, kText}, []value.Value{value.Text("ab"), value.Text("cd")})
	c9 := kindsCycle(9, 0)
	add(c9, fullRow(c9))
	r9 := fullRow(c9)
	r9[8] = value.Null()
	add(c9, r9)
	return out
}

func TestDecodeNilDataFails(t *testing.T) {
	for _, cols := range [][]value.Kind{{kInt}, {kInt, kText, kBool}, nil} {
		_, err := decode(t, cols, nil)
		wantExecError(t, fmt.Sprintf("DecodeRow(%v, nil)", cols), err)
	}
}

func TestDecodeEveryProperPrefixFails(t *testing.T) {
	for _, e := range validEncodings(t) {
		for n := 0; n < len(e.data); n++ {
			prefix := append([]byte{}, e.data[:n]...)
			_, err := decode(t, e.cols, prefix)
			wantExecError(t, fmt.Sprintf("DecodeRow(%v, first %d of %d bytes % x)", e.cols, n, len(e.data), e.data), err)
		}
	}
}

// A truncated row read from a page or file arrives as a slice whose capacity
// ends where its data ends. Every proper prefix must still be rejected with an
// ExecError, without reading past len(data) (which would panic here).
func TestDecodeEveryProperPrefixWithExactCapacityFails(t *testing.T) {
	for _, e := range validEncodings(t) {
		for n := 0; n < len(e.data); n++ {
			prefix := make([]byte, n)
			copy(prefix, e.data[:n])
			prefix = prefix[:n:n]
			_, err := decode(t, e.cols, prefix)
			wantExecError(t, fmt.Sprintf("DecodeRow(%v, exact-cap first %d of %d bytes % x)", e.cols, n, len(e.data), e.data), err)
		}
	}
	// Header promising 9 columns (2 bitmap bytes) but only one bitmap byte
	// present, and header promising 1 column with no bitmap byte at all.
	for _, c := range []struct {
		cols []value.Kind
		data []byte
	}{
		{[]value.Kind{kInt, kInt, kInt, kInt, kInt, kInt, kInt, kInt, kInt}, []byte{0x09, 0x00, 0xFF}},
		{[]value.Kind{kInt}, []byte{0x01, 0x00}},
	} {
		data := append([]byte(nil), c.data...)[:len(c.data):len(c.data)]
		_, err := decode(t, c.cols, data)
		wantExecError(t, fmt.Sprintf("DecodeRow(%v, % x)", c.cols, data), err)
	}
}

func TestDecodeExtraTrailingByteFails(t *testing.T) {
	for _, e := range validEncodings(t) {
		for _, extra := range []byte{0x00, 0xFF} {
			long := append(append([]byte{}, e.data...), extra)
			_, err := decode(t, e.cols, long)
			wantExecError(t, fmt.Sprintf("DecodeRow(%v, % x + %02x)", e.cols, e.data, extra), err)
		}
	}
}

func TestDecodeExactEncodingSucceeds(t *testing.T) {
	// The other side of AC11's boundaries: the full valid encoding decodes.
	for _, e := range validEncodings(t) {
		if _, err := decode(t, e.cols, e.data); err != nil {
			t.Errorf("DecodeRow(%v, % x): unexpected error %v", e.cols, e.data, err)
		}
	}
}

// --- AC12: stored column count 0 is corrupt ---------------------------------

func TestDecodeZeroColumnCountFails(t *testing.T) {
	datas := [][]byte{
		{0x00, 0x00},
		{0x00, 0x00, 0x00},
		{0x00, 0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08},
	}
	colsList := [][]value.Kind{nil, {}, {kInt}, {kText}, {kInt, kText, kBool}}
	for _, d := range datas {
		for _, cols := range colsList {
			got, err := decode(t, cols, d)
			wantExecError(t, fmt.Sprintf("DecodeRow(%v, % x) = %s", cols, d, showRow(got)), err)
		}
	}
}

// --- AC13: determinism and no aliasing --------------------------------------

func TestEncodeIsDeterministic(t *testing.T) {
	c3, r3 := threeColRow()
	c9 := kindsCycle(9, 1)
	r9 := fullRow(c9)
	r9[3] = value.Null()
	for _, c := range []struct {
		cols []value.Kind
		row  []value.Value
	}{{c3, r3}, {c9, r9}} {
		a := mustEncode(t, c.cols, c.row)
		b := mustEncode(t, c.cols, c.row)
		if !bytes.Equal(a, b) {
			t.Errorf("EncodeRow(%v, %s) twice: % x vs % x", c.cols, showRow(c.row), a, b)
		}
	}
}

func TestDecodedRowSurvivesChangesToBytes(t *testing.T) {
	c3, r3 := threeColRow()
	data := mustEncode(t, c3, r3)
	got := mustDecode(t, c3, data)
	for i := range data {
		data[i] = 0xAA
	}
	wantRow(t, "decoded row after overwriting the encoded bytes", got, r3)
}

func TestEncodedBytesSurviveChangesToInputRow(t *testing.T) {
	c3, r3 := threeColRow()
	row := append([]value.Value{}, r3...)
	data := mustEncode(t, c3, row)
	got := mustDecode(t, c3, data)
	row[0] = value.Int(-99)
	row[1] = value.Text("changed")
	row[2] = value.Null()
	wantRow(t, "decoded row after changing the input row", got, r3)
	wantRow(t, "decoding the earlier bytes after changing the input row", mustDecode(t, c3, data), r3)
}

func TestEncodeResultIndependentOfEarlierResult(t *testing.T) {
	c3, r3 := threeColRow()
	first := mustEncode(t, c3, r3)
	for i := range first {
		first[i] = 0x55
	}
	second := mustEncode(t, c3, r3)
	wantRow(t, "second encoding after overwriting the first", mustDecode(t, c3, second), r3)
}

// --- AC14: fixed-size and variable-size fields ------------------------------

func TestIntegerFieldIsFixedSize(t *testing.T) {
	cols := []value.Kind{kInt}
	a := mustEncode(t, cols, []value.Value{value.Int(0)})
	b := mustEncode(t, cols, []value.Value{value.Int(math.MaxInt64)})
	c := mustEncode(t, cols, []value.Value{value.Int(math.MinInt64)})
	if len(a) != len(b) || len(a) != len(c) {
		t.Errorf("INTEGER encodings differ in length: Int(0)=%d, Int(MaxInt64)=%d, Int(MinInt64)=%d", len(a), len(b), len(c))
	}
}

func TestTextLengthGrowsByOneByte(t *testing.T) {
	cols := []value.Kind{kText}
	a := mustEncode(t, cols, []value.Value{value.Text("a")})
	ab := mustEncode(t, cols, []value.Value{value.Text("ab")})
	if len(ab)-len(a) != 1 {
		t.Errorf("len(Text(\"ab\")) - len(Text(\"a\")) = %d - %d = %d, want 1", len(ab), len(a), len(ab)-len(a))
	}
}

// --- AC15: column count header ----------------------------------------------

func TestHeaderIsLittleEndianColumnCount(t *testing.T) {
	for _, n := range []int{1, 2, 3, 8, 9, 17, 255, 256, 300, 1000} {
		cols := kindsCycle(n, 0)
		data := mustEncode(t, cols, fullRow(cols))
		if len(data) < 2 {
			t.Fatalf("%d columns: encoding has %d bytes", n, len(data))
		}
		if got := binary.LittleEndian.Uint16(data[:2]); int(got) != n {
			t.Errorf("%d columns: header = % x (%d), want %d little-endian", n, data[:2], got, n)
		}
	}
	// All-NULL row too.
	cols := kindsCycle(300, 2)
	row := make([]value.Value, 300)
	data := mustEncode(t, cols, row)
	if data[0] != 0x2C || data[1] != 0x01 {
		t.Errorf("300 all-NULL columns: header = % x, want 2c 01", data[:2])
	}
}

func TestMaxColumnCountBoundary(t *testing.T) {
	const max = 65535
	cols := make([]value.Kind, max)
	for i := range cols {
		cols[i] = kInt
	}
	row := make([]value.Value, max)
	row[0] = value.Int(1)
	row[max-1] = value.Int(2)
	data := mustEncode(t, cols, row)
	if data[0] != 0xFF || data[1] != 0xFF {
		t.Errorf("65535 columns: header = % x, want ff ff", data[:2])
	}
	got := mustDecode(t, cols, data)
	wantRow(t, "65535 columns", got, row)

	cols = append(cols, kInt)
	row = append(row, value.Null())
	_, err := encode(t, cols, row)
	wantExecError(t, "65536 columns", err)

	cols = append(cols, kText)
	row = append(row, value.Text("x"))
	_, err = encode(t, cols, row)
	wantExecError(t, "65537 columns", err)
}
