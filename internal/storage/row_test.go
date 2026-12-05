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

var (
	kInt  = value.KindInt
	kText = value.KindText
	kBool = value.KindBool
)

// encode calls EncodeRow and turns a panic into a test failure.
func encode(t *testing.T, cols []value.Kind, row []value.Value) (data []byte, err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("EncodeRow(%v, %v) panicked: %v", cols, row, r)
		}
	}()
	return storage.EncodeRow(cols, row)
}

// decode calls DecodeRow and turns a panic into a test failure.
func decode(t *testing.T, cols []value.Kind, data []byte) (vals []value.Value, err error) {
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
	data, err := encode(t, cols, row)
	if err != nil {
		t.Fatalf("EncodeRow(%v, %v): unexpected error %v", cols, row, err)
	}
	return data
}

func mustDecode(t *testing.T, cols []value.Kind, data []byte) []value.Value {
	t.Helper()
	vals, err := decode(t, cols, data)
	if err != nil {
		t.Fatalf("DecodeRow(%v, % x): unexpected error %v", cols, data, err)
	}
	return vals
}

func equalValues(a, b []value.Value) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func wantValues(t *testing.T, ctx string, got, want []value.Value) {
	t.Helper()
	if !equalValues(got, want) {
		t.Errorf("%s: got %#v, want %#v", ctx, got, want)
	}
}

func roundTrip(t *testing.T, cols []value.Kind, row []value.Value) {
	t.Helper()
	data := mustEncode(t, cols, row)
	got := mustDecode(t, cols, data)
	wantValues(t, fmt.Sprintf("round trip of %v as %v", row, cols), got, row)
}

func isExecError(err error) bool {
	var e *dberr.ExecError
	return errors.As(err, &e)
}

func isTypeError(err error) bool {
	var e *dberr.TypeError
	return errors.As(err, &e)
}

func wantExecError(t *testing.T, ctx string, err error) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: got nil error, want *dberr.ExecError", ctx)
		return
	}
	if !isExecError(err) {
		t.Errorf("%s: got error %T (%v), want *dberr.ExecError", ctx, err, err)
	}
}

// kindsOf builds an n-column schema cycling INTEGER, TEXT, BOOLEAN.
func kindsOf(n int) []value.Kind {
	cycle := []value.Kind{kInt, kText, kBool}
	cols := make([]value.Kind, n)
	for i := range cols {
		cols[i] = cycle[i%3]
	}
	return cols
}

// sample returns a distinct non-NULL value of kind k for column i.
func sample(k value.Kind, i int) value.Value {
	switch k {
	case value.KindInt:
		return value.Int(int64(i*1000 - 7))
	case value.KindText:
		return value.Text(fmt.Sprintf("col%d-é", i))
	case value.KindBool:
		return value.Bool(i%2 == 0)
	default:
		panic(fmt.Sprintf("sample: unexpected kind %v", k))
	}
}

// fullRow returns a no-NULL row for cols.
func fullRow(cols []value.Kind) []value.Value {
	row := make([]value.Value, len(cols))
	for i, k := range cols {
		row[i] = sample(k, i)
	}
	return row
}

// ---------------------------------------------------------------------------
// AC1/AC2: round trip of every interesting value in every position.

func TestRoundTripEveryValueCombination(t *testing.T) {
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

func TestRoundTripZeroValuesAreNotNull(t *testing.T) {
	cols := []value.Kind{kInt, kText, kBool}
	row := []value.Value{value.Int(0), value.Text(""), value.Bool(false)}
	got := mustDecode(t, cols, mustEncode(t, cols, row))
	if len(got) != 3 {
		t.Fatalf("DecodeRow returned %d values, want 3", len(got))
	}
	for i, v := range got {
		if v.Kind == value.KindNull {
			t.Errorf("value %d decoded as NULL, want %#v", i, row[i])
		}
		if v != row[i] {
			t.Errorf("value %d = %#v, want %#v", i, v, row[i])
		}
	}
}

func TestRoundTripNullInEveryKindIsCleanNull(t *testing.T) {
	for _, k := range []value.Kind{kInt, kText, kBool} {
		cols := []value.Kind{k}
		got := mustDecode(t, cols, mustEncode(t, cols, []value.Value{value.Null()}))
		if len(got) != 1 || got[0] != value.Null() {
			t.Errorf("NULL in %v column decoded as %#v, want [value.Null()]", k, got)
		}
	}
	// NULL surrounded by values that carry payload must not pick up stray fields.
	cols := []value.Kind{kInt, kText, kBool, kInt, kText, kBool}
	row := []value.Value{value.Int(42), value.Null(), value.Bool(true), value.Null(), value.Text("x"), value.Null()}
	roundTrip(t, cols, row)
}

// ---------------------------------------------------------------------------
// AC3: stray fields are dropped.

func TestRoundTripDropsStrayFields(t *testing.T) {
	cols := []value.Kind{kInt, kText, kBool}
	row := []value.Value{
		{Kind: value.KindInt, I: 1, S: "x"},
		{Kind: value.KindText, I: 5, S: "t", B: true},
		{Kind: value.KindBool, I: 9, S: "y", B: true},
	}
	got := mustDecode(t, cols, mustEncode(t, cols, row))
	wantValues(t, "stray fields", got, []value.Value{value.Int(1), value.Text("t"), value.Bool(true)})
}

func TestRoundTripStrayFieldsOnNullDropped(t *testing.T) {
	for _, k := range []value.Kind{kInt, kText, kBool} {
		cols := []value.Kind{k}
		row := []value.Value{{Kind: value.KindNull, I: 7, S: "x", B: true}}
		got := mustDecode(t, cols, mustEncode(t, cols, row))
		wantValues(t, fmt.Sprintf("NULL with stray fields in %v column", k), got, []value.Value{value.Null()})
	}
}

// ---------------------------------------------------------------------------
// AC4: null bitmap byte boundaries.

func TestRoundTripNullBitmapBoundaries(t *testing.T) {
	for _, n := range []int{1, 7, 8, 9, 16, 17} {
		cols := kindsOf(n)
		t.Run(fmt.Sprintf("cols=%d", n), func(t *testing.T) {
			// No NULLs.
			roundTrip(t, cols, fullRow(cols))

			// All NULL.
			allNull := make([]value.Value, n)
			roundTrip(t, cols, allNull)

			// NULL only in the last column.
			last := fullRow(cols)
			last[n-1] = value.Null()
			roundTrip(t, cols, last)

			// NULL only in the first column.
			first := fullRow(cols)
			first[0] = value.Null()
			roundTrip(t, cols, first)

			// NULL only at index 7 and only at index 8 (byte boundary).
			for _, idx := range []int{7, 8} {
				if n > idx {
					r := fullRow(cols)
					r[idx] = value.Null()
					roundTrip(t, cols, r)
				}
			}

			// Everything NULL except the last column.
			onlyLast := make([]value.Value, n)
			onlyLast[n-1] = sample(cols[n-1], n-1)
			roundTrip(t, cols, onlyLast)
		})
	}
}

// ---------------------------------------------------------------------------
// AC5: pad on read (D-18).

func TestDecodePadsMissingTrailingColumnsWithNull(t *testing.T) {
	extraKinds := []value.Kind{kInt, kText, kBool}
	for _, k := range []int{1, 8, 9} {
		cols := kindsOf(k)
		rows := [][]value.Value{fullRow(cols)}
		withNull := fullRow(cols)
		withNull[k-1] = value.Null()
		rows = append(rows, withNull)
		for _, row := range rows {
			data := mustEncode(t, cols, row)
			for extra := 1; extra <= 3; extra++ {
				for _, ek := range extraKinds {
					// Trailing kinds start at ek and cycle, so each type appears
					// in each padded position across the loop.
					wide := append([]value.Kind{}, cols...)
					for j := 0; j < extra; j++ {
						wide = append(wide, extraKinds[(int(ek)-1+j)%3])
					}
					want := append([]value.Value{}, row...)
					for j := 0; j < extra; j++ {
						want = append(want, value.Null())
					}
					got := mustDecode(t, wide, data)
					wantValues(t, fmt.Sprintf("k=%d decoded as %v", k, wide), got, want)
				}
			}
		}
	}
}

// ---------------------------------------------------------------------------
// AC6: decoding with fewer kinds is an error, not a truncation.

func TestDecodeWithFewerColumnsIsExecError(t *testing.T) {
	cases := []struct{ k, decodeAs int }{{3, 2}, {9, 8}, {1, 0}}
	for _, c := range cases {
		cols := kindsOf(c.k)
		data := mustEncode(t, cols, fullRow(cols))
		narrow := cols[:c.decodeAs]
		got, err := decode(t, narrow, data)
		wantExecError(t, fmt.Sprintf("%d columns decoded as %d", c.k, c.decodeAs), err)
		if len(got) != 0 {
			t.Errorf("%d columns decoded as %d: returned values %#v alongside the error, want none", c.k, c.decodeAs, got)
		}
	}
}

// ---------------------------------------------------------------------------
// AC7, AC8: arity errors on encode.

func TestEncodeRowLengthMismatchIsExecError(t *testing.T) {
	cols := []value.Kind{kInt, kText, kBool}
	short := []value.Value{value.Int(1), value.Text("a")}
	long := []value.Value{value.Int(1), value.Text("a"), value.Bool(true), value.Int(2)}
	_, err := encode(t, cols, short)
	wantExecError(t, "row one shorter than cols", err)
	_, err = encode(t, cols, long)
	wantExecError(t, "row one longer than cols", err)

	_, err = encode(t, []value.Kind{kInt}, nil)
	wantExecError(t, "one column, empty row", err)
	_, err = encode(t, []value.Kind{kInt}, []value.Value{value.Null(), value.Null()})
	wantExecError(t, "one column, two NULLs", err)
}

func TestEncodeRowEmptyColsIsExecError(t *testing.T) {
	_, err := encode(t, nil, nil)
	wantExecError(t, "nil cols, nil row", err)
	_, err = encode(t, []value.Kind{}, []value.Value{})
	wantExecError(t, "empty cols, empty row", err)
}

// ---------------------------------------------------------------------------
// AC9: kind mismatches are TypeErrors.

func TestEncodeRowKindMismatchIsTypeError(t *testing.T) {
	cases := []struct {
		name string
		cols []value.Kind
		row  []value.Value
	}{
		{"Text in INTEGER", []value.Kind{kInt}, []value.Value{value.Text("1")}},
		{"Int in BOOLEAN", []value.Kind{kBool}, []value.Value{value.Int(0)}},
		{"Bool in TEXT", []value.Kind{kText}, []value.Value{value.Bool(true)}},
		{"Text in INTEGER after valid columns", []value.Kind{kText, kBool, kInt}, []value.Value{value.Text("a"), value.Bool(false), value.Text("1")}},
	}
	for _, c := range cases {
		_, err := encode(t, c.cols, c.row)
		if err == nil || !isTypeError(err) {
			t.Errorf("%s: got error %T (%v), want *dberr.TypeError", c.name, err, err)
		}
	}
}

// ---------------------------------------------------------------------------
// AC10: invalid kinds return an error and do not panic.

func TestEncodeRowInvalidKindsReturnError(t *testing.T) {
	bad := value.Kind(99)
	cases := []struct {
		name string
		cols []value.Kind
		row  []value.Value
	}{
		{"KindNull column with NULL", []value.Kind{value.KindNull}, []value.Value{value.Null()}},
		{"Kind(99) column with NULL", []value.Kind{bad}, []value.Value{value.Null()}},
		{"Kind(99) column with Int", []value.Kind{bad}, []value.Value{value.Int(1)}},
		{"KindNull column after valid", []value.Kind{kInt, value.KindNull}, []value.Value{value.Int(1), value.Null()}},
		{"Kind(99) value in INTEGER", []value.Kind{kInt}, []value.Value{{Kind: bad, I: 1}}},
		{"Kind(99) value in TEXT after valid", []value.Kind{kBool, kText}, []value.Value{value.Bool(true), {Kind: bad, S: "x"}}},
		{"Kind(99) value in Kind(99) column", []value.Kind{bad}, []value.Value{{Kind: bad}}},
	}
	for _, c := range cases {
		_, err := encode(t, c.cols, c.row)
		if err == nil {
			t.Errorf("%s: EncodeRow returned nil error, want an error", c.name)
		}
	}
}

func TestDecodeRowInvalidColumnKindsReturnError(t *testing.T) {
	bad := value.Kind(99)
	data := mustEncode(t, []value.Kind{kInt, kText}, []value.Value{value.Int(1), value.Null()})
	cases := []struct {
		name string
		cols []value.Kind
	}{
		{"KindNull in stored column", []value.Kind{value.KindNull, kText}},
		{"Kind(99) where the stored value is non-NULL", []value.Kind{bad, kText}},
		{"Kind(99) where the stored value is NULL", []value.Kind{kInt, bad}},
		{"KindNull in padded column", []value.Kind{kInt, kText, value.KindNull}},
		{"Kind(99) in padded column", []value.Kind{kInt, kText, bad}},
	}
	for _, c := range cases {
		_, err := decode(t, c.cols, data)
		if err == nil {
			t.Errorf("%s: DecodeRow returned nil error, want an error", c.name)
		}
	}
}

// ---------------------------------------------------------------------------
// AC11: truncated, nil and over-long input.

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
	three := []value.Kind{kInt, kText, kBool}
	add(three, []value.Value{value.Int(-5), value.Text("héllo"), value.Bool(true)})
	add(three, []value.Value{value.Int(0), value.Text(""), value.Bool(false)})
	add(three, []value.Value{value.Null(), value.Null(), value.Null()})
	add(three, []value.Value{value.Int(1), value.Null(), value.Bool(true)})
	add([]value.Kind{kText}, []value.Value{value.Text("abc")})
	add([]value.Kind{kText}, []value.Value{value.Text("")})
	add([]value.Kind{kText, kText}, []value.Value{value.Text("ab"), value.Text("")})
	add([]value.Kind{kInt}, []value.Value{value.Int(math.MaxInt64)})
	add([]value.Kind{kBool}, []value.Value{value.Bool(true)})
	nine := kindsOf(9)
	add(nine, fullRow(nine))
	r := fullRow(nine)
	r[8] = value.Null()
	add(nine, r)
	return out
}

func TestDecodeNilDataIsExecError(t *testing.T) {
	for _, cols := range [][]value.Kind{{kInt}, {kText}, {kInt, kText, kBool}} {
		_, err := decode(t, cols, nil)
		wantExecError(t, fmt.Sprintf("DecodeRow(%v, nil)", cols), err)
		_, err = decode(t, cols, []byte{})
		wantExecError(t, fmt.Sprintf("DecodeRow(%v, empty)", cols), err)
	}
}

func TestDecodeEveryProperPrefixIsExecError(t *testing.T) {
	for _, e := range validEncodings(t) {
		for n := 0; n < len(e.data); n++ {
			prefix := append([]byte{}, e.data[:n]...)
			_, err := decode(t, e.cols, prefix)
			wantExecError(t, fmt.Sprintf("prefix %d/%d of % x as %v", n, len(e.data), e.data, e.cols), err)
		}
	}
}

func TestDecodeTrailingExtraByteIsExecError(t *testing.T) {
	for _, e := range validEncodings(t) {
		for _, b := range []byte{0x00, 0x01, 0xFF} {
			long := append(append([]byte{}, e.data...), b)
			_, err := decode(t, e.cols, long)
			wantExecError(t, fmt.Sprintf("% x plus byte %#x as %v", e.data, b, e.cols), err)
		}
	}
}

// ---------------------------------------------------------------------------
// AC12: deterministic encoding; results don't alias inputs.

func TestEncodeIsDeterministic(t *testing.T) {
	cols := []value.Kind{kInt, kText, kBool, kText}
	row := []value.Value{value.Int(7), value.Text("héllo"), value.Null(), value.Text("")}
	a := mustEncode(t, cols, row)
	snapshot := append([]byte{}, a...)
	b := mustEncode(t, cols, row)
	if !bytes.Equal(a, b) {
		t.Errorf("two encodings differ:\n% x\n% x", a, b)
	}
	// Scribbling on the first result must not change a later encoding.
	for i := range a {
		a[i] = 0xEE
	}
	c := mustEncode(t, cols, row)
	if !bytes.Equal(c, snapshot) {
		t.Errorf("encoding after caller modified an earlier result = % x, want % x", c, snapshot)
	}
}

func TestDecodedValuesDoNotAliasBytesOrRow(t *testing.T) {
	cols := []value.Kind{kInt, kText, kBool, kText}
	row := []value.Value{value.Int(7), value.Text("héllo"), value.Bool(true), value.Text("a\x00b")}
	want := append([]value.Value{}, row...)
	data := mustEncode(t, cols, row)
	got := mustDecode(t, cols, data)
	wantValues(t, "before modification", got, want)

	for i := range data {
		data[i] = 0xAB
	}
	row[0] = value.Int(-1)
	row[1] = value.Text("changed")
	row[2] = value.Null()
	row[3] = value.Text("")

	wantValues(t, "after modifying bytes and input row", got, want)
	if got[1].S != "héllo" || got[3].S != "a\x00b" {
		t.Errorf("decoded text changed after modifying bytes: %q, %q", got[1].S, got[3].S)
	}
}

// ---------------------------------------------------------------------------
// AC13: fixed-size INTEGER field, variable-size TEXT.

func TestIntegerFieldIsFixedSize(t *testing.T) {
	cols := []value.Kind{kInt}
	a := mustEncode(t, cols, []value.Value{value.Int(0)})
	b := mustEncode(t, cols, []value.Value{value.Int(math.MaxInt64)})
	c := mustEncode(t, cols, []value.Value{value.Int(math.MinInt64)})
	if len(a) != len(b) || len(a) != len(c) {
		t.Errorf("INTEGER encodings have lengths %d (0), %d (MaxInt64), %d (MinInt64); want equal", len(a), len(b), len(c))
	}
}

func TestTextFieldLengthTracksContent(t *testing.T) {
	cols := []value.Kind{kText}
	a := mustEncode(t, cols, []value.Value{value.Text("a")})
	ab := mustEncode(t, cols, []value.Value{value.Text("ab")})
	if len(ab)-len(a) != 1 {
		t.Errorf("len(Text(\"ab\")) - len(Text(\"a\")) = %d - %d = %d, want 1", len(ab), len(a), len(ab)-len(a))
	}
}

// ---------------------------------------------------------------------------
// AC14: column count header and its limit.

func TestEncodingStartsWithLittleEndianColumnCount(t *testing.T) {
	for _, n := range []int{1, 3, 9, 17, 255, 256, 300} {
		cols := kindsOf(n)
		rows := map[string][]value.Value{
			"full":     fullRow(cols),
			"all NULL": make([]value.Value, n),
		}
		for name, row := range rows {
			data := mustEncode(t, cols, row)
			if len(data) < 2 {
				t.Fatalf("n=%d %s: encoding has %d bytes, want at least 2", n, name, len(data))
			}
			if got := binary.LittleEndian.Uint16(data[:2]); int(got) != n {
				t.Errorf("n=%d %s: first two bytes % x decode to %d, want %d", n, name, data[:2], got, n)
			}
		}
	}
}

func TestEncodeMaxColumnCount(t *testing.T) {
	const n = 65535
	cols := make([]value.Kind, n)
	row := make([]value.Value, n)
	for i := range cols {
		cols[i] = kInt
		row[i] = value.Int(int64(i))
	}
	row[n-1] = value.Null()
	data := mustEncode(t, cols, row)
	if data[0] != 0xFF || data[1] != 0xFF {
		t.Errorf("65535 columns: first two bytes % x, want ff ff", data[:2])
	}
	got := mustDecode(t, cols, data)
	if !equalValues(got, row) {
		t.Errorf("65535 columns: round trip mismatch")
	}
}

func TestEncodeTooManyColumnsIsExecError(t *testing.T) {
	for _, n := range []int{65536, 65537} {
		cols := make([]value.Kind, n)
		row := make([]value.Value, n)
		for i := range cols {
			cols[i] = kInt
			row[i] = value.Int(1)
		}
		_, err := encode(t, cols, row)
		wantExecError(t, fmt.Sprintf("%d columns", n), err)
	}
}
