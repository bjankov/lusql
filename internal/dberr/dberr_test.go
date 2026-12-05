package dberr_test

import (
	"errors"
	"fmt"
	"testing"

	"lusql/internal/dberr"
)

// Each pointer type must satisfy error (interface: pointer receivers).
var (
	_ error = (*dberr.ParseError)(nil)
	_ error = (*dberr.BindError)(nil)
	_ error = (*dberr.TypeError)(nil)
	_ error = (*dberr.ExecError)(nil)
)

func TestParseErrorMessage(t *testing.T) {
	cases := []struct {
		err  *dberr.ParseError
		want string
	}{
		{&dberr.ParseError{Line: 3, Col: 7, Msg: "unexpected token"}, "parse error at 3:7: unexpected token"},
		// Line and column must come from the fields, in that order.
		{&dberr.ParseError{Line: 7, Col: 3, Msg: "unexpected token"}, "parse error at 7:3: unexpected token"},
		{&dberr.ParseError{Line: 1, Col: 1, Msg: "x"}, "parse error at 1:1: x"},
		{&dberr.ParseError{Line: 12, Col: 140, Msg: "expected FROM"}, "parse error at 12:140: expected FROM"},
	}
	for _, c := range cases {
		if got := c.err.Error(); got != c.want {
			t.Errorf("(%+v).Error() = %q, want %q", *c.err, got, c.want)
		}
	}
}

func TestOtherKindMessages(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"bind", &dberr.BindError{Msg: "x"}, "bind error: x"},
		{"type", &dberr.TypeError{Msg: "x"}, "type error: x"},
		{"exec", &dberr.ExecError{Msg: "x"}, "exec error: x"},
		// The Msg field must be used, not a fixed string.
		{"bind other msg", &dberr.BindError{Msg: "no such table t"}, "bind error: no such table t"},
		{"type other msg", &dberr.TypeError{Msg: "cannot compare INT and TEXT"}, "type error: cannot compare INT and TEXT"},
		{"exec other msg", &dberr.ExecError{Msg: "division by zero"}, "exec error: division by zero"},
	}
	for _, c := range cases {
		if got := c.err.Error(); got != c.want {
			t.Errorf("%s: Error() = %q, want %q", c.name, got, c.want)
		}
	}
}

// D-46: messages are distinct per kind, so the same Msg yields four different texts.
func TestKindMessagesDistinct(t *testing.T) {
	errs := []error{
		&dberr.ParseError{Line: 1, Col: 1, Msg: "x"},
		&dberr.BindError{Msg: "x"},
		&dberr.TypeError{Msg: "x"},
		&dberr.ExecError{Msg: "x"},
	}
	seen := map[string]bool{}
	for _, e := range errs {
		s := e.Error()
		if seen[s] {
			t.Errorf("duplicate message %q across kinds", s)
		}
		seen[s] = true
	}
}

type kind int

const (
	kParse kind = iota
	kBind
	kType
	kExec
)

func (k kind) String() string {
	return [...]string{"ParseError", "BindError", "TypeError", "ExecError"}[k]
}

func newErr(k kind) error {
	switch k {
	case kParse:
		return &dberr.ParseError{Line: 3, Col: 7, Msg: "unexpected token"}
	case kBind:
		return &dberr.BindError{Msg: "x"}
	case kType:
		return &dberr.TypeError{Msg: "x"}
	case kExec:
		return &dberr.ExecError{Msg: "x"}
	}
	panic("unreachable")
}

// as reports whether errors.As finds a target of kind k in err, and checks
// that the found pointer is the original error value.
func as(t *testing.T, err error, k kind, orig error) bool {
	t.Helper()
	switch k {
	case kParse:
		var target *dberr.ParseError
		ok := errors.As(err, &target)
		if ok && error(target) != orig {
			t.Errorf("errors.As(%v) found a different *ParseError", err)
		}
		return ok
	case kBind:
		var target *dberr.BindError
		ok := errors.As(err, &target)
		if ok && error(target) != orig {
			t.Errorf("errors.As(%v) found a different *BindError", err)
		}
		return ok
	case kType:
		var target *dberr.TypeError
		ok := errors.As(err, &target)
		if ok && error(target) != orig {
			t.Errorf("errors.As(%v) found a different *TypeError", err)
		}
		return ok
	case kExec:
		var target *dberr.ExecError
		ok := errors.As(err, &target)
		if ok && error(target) != orig {
			t.Errorf("errors.As(%v) found a different *ExecError", err)
		}
		return ok
	}
	panic("unreachable")
}

func TestErrorsAsThroughWrap(t *testing.T) {
	kinds := []kind{kParse, kBind, kType, kExec}
	for _, k := range kinds {
		orig := newErr(k)
		wrapped := fmt.Errorf("ctx: %w", orig)
		for _, target := range kinds {
			got := as(t, wrapped, target, orig)
			want := k == target
			if got != want {
				t.Errorf("wrapped %v: errors.As(target *%v) = %v, want %v", k, target, got, want)
			}
		}
	}
}

func TestErrorsAsThroughDoubleWrap(t *testing.T) {
	kinds := []kind{kParse, kBind, kType, kExec}
	for _, k := range kinds {
		orig := newErr(k)
		wrapped := fmt.Errorf("outer: %w", fmt.Errorf("ctx: %w", orig))
		for _, target := range kinds {
			got := as(t, wrapped, target, orig)
			want := k == target
			if got != want {
				t.Errorf("double-wrapped %v: errors.As(target *%v) = %v, want %v", k, target, got, want)
			}
		}
	}
}

func TestWrappedBindErrorText(t *testing.T) {
	err := fmt.Errorf("ctx: %w", &dberr.BindError{Msg: "x"})
	if got, want := err.Error(), "ctx: bind error: x"; got != want {
		t.Errorf("wrapped text = %q, want %q", got, want)
	}
}

func TestWrappedOtherKindsText(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{&dberr.ParseError{Line: 3, Col: 7, Msg: "unexpected token"}, "ctx: parse error at 3:7: unexpected token"},
		{&dberr.TypeError{Msg: "x"}, "ctx: type error: x"},
		{&dberr.ExecError{Msg: "x"}, "ctx: exec error: x"},
	}
	for _, c := range cases {
		if got := fmt.Errorf("ctx: %w", c.err).Error(); got != c.want {
			t.Errorf("wrapped text = %q, want %q", got, c.want)
		}
	}
}
