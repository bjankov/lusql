package value_test

import (
	"errors"
	"strings"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/value"
)

func TestParseTypeCanonicalNames(t *testing.T) {
	cases := []struct {
		name string
		want value.Kind
	}{
		{"INTEGER", value.KindInt},
		{"BIGINT", value.KindInt},
		{"TEXT", value.KindText},
		{"VARCHAR", value.KindText},
		{"BOOLEAN", value.KindBool},
	}
	for _, c := range cases {
		got, err := value.ParseType(c.name)
		if err != nil {
			t.Errorf("ParseType(%q): unexpected error %v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("ParseType(%q) = %d, want %d", c.name, int(got), int(c.want))
		}
	}
}

func TestParseTypeCaseInsensitive(t *testing.T) {
	cases := []struct {
		name string
		want value.Kind
	}{
		{"integer", value.KindInt},
		{"Integer", value.KindInt},
		{"bigint", value.KindInt},
		{"BigInt", value.KindInt},
		{"text", value.KindText},
		{"TeXt", value.KindText},
		{"varchar", value.KindText},
		{"Varchar", value.KindText},
		{"boolean", value.KindBool},
		{"bOOLEAN", value.KindBool},
	}
	for _, c := range cases {
		got, err := value.ParseType(c.name)
		if err != nil {
			t.Errorf("ParseType(%q): unexpected error %v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("ParseType(%q) = %d, want %d", c.name, int(got), int(c.want))
		}
	}
}

// assertTypeError checks that ParseType rejects name with a *dberr.TypeError
// whose message contains name.
func assertTypeError(t *testing.T, name string) {
	t.Helper()
	_, err := value.ParseType(name)
	if err == nil {
		t.Errorf("ParseType(%q): expected error, got nil", name)
		return
	}
	var te *dberr.TypeError
	if !errors.As(err, &te) {
		t.Errorf("ParseType(%q): error %v (%T) is not a *dberr.TypeError", name, err, err)
		return
	}
	if !strings.Contains(err.Error(), name) {
		t.Errorf("ParseType(%q): error message %q does not contain the name", name, err.Error())
	}
}

func TestParseTypeRejectsListedNames(t *testing.T) {
	for _, name := range []string{"INT", "BOOL", "NULL", "", " INTEGER", "VARCHAR(10)"} {
		assertTypeError(t, name)
	}
}

// Other names outside the D-04 set (including near misses of accepted names)
// are unknown types too.
func TestParseTypeRejectsUnknownNames(t *testing.T) {
	for _, name := range []string{"INTEGER ", "FLOAT", "TEXTS", "BOOLEANS", "VARCHA", "big int"} {
		assertTypeError(t, name)
	}
}

func TestKindString(t *testing.T) {
	cases := []struct {
		k    value.Kind
		want string
	}{
		{value.KindNull, "NULL"},
		{value.KindInt, "INTEGER"},
		{value.KindText, "TEXT"},
		{value.KindBool, "BOOLEAN"},
		{value.Kind(99), "Kind(99)"},
	}
	for _, c := range cases {
		if got := c.k.String(); got != c.want {
			t.Errorf("Kind(%d).String() = %q, want %q", int(c.k), got, c.want)
		}
	}
}

// Kind(4) is the first value past the defined constants: it must fall into
// the same Kind(n) form as Kind(99), not borrow a defined kind's name.
func TestKindStringJustPastDefined(t *testing.T) {
	if got := value.Kind(4).String(); got != "Kind(4)" {
		t.Errorf("Kind(4).String() = %q, want %q", got, "Kind(4)")
	}
}

// String and ParseType agree: every defined non-NULL kind's name parses back
// to that kind.
func TestKindStringRoundTrip(t *testing.T) {
	for _, k := range []value.Kind{value.KindInt, value.KindText, value.KindBool} {
		got, err := value.ParseType(k.String())
		if err != nil {
			t.Errorf("ParseType(%q): unexpected error %v", k.String(), err)
			continue
		}
		if got != k {
			t.Errorf("ParseType(%q) = %d, want %d", k.String(), int(got), int(k))
		}
	}
}
