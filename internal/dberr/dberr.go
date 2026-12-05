// Package dberr defines the typed error kinds returned by every engine layer
// (D-46). Each kind has its own fixed message prefix so messages stay
// distinct per kind and stable for golden files.
package dberr

import "fmt"

// ParseError reports a syntax error at a line:column position.
type ParseError struct {
	Line int
	Col  int
	Msg  string
}

// Error returns "parse error at <line>:<col>: <msg>".
func (e *ParseError) Error() string {
	return fmt.Sprintf("parse error at %d:%d: %s", e.Line, e.Col, e.Msg)
}

// BindError reports a name-resolution error (unknown table, column, ...).
type BindError struct {
	Msg string
}

// Error returns "bind error: <msg>".
func (e *BindError) Error() string {
	return "bind error: " + e.Msg
}

// TypeError reports a type mismatch.
type TypeError struct {
	Msg string
}

// Error returns "type error: <msg>".
func (e *TypeError) Error() string {
	return "type error: " + e.Msg
}

// ExecError reports a failure while executing a statement.
type ExecError struct {
	Msg string
}

// Error returns "exec error: <msg>".
func (e *ExecError) Error() string {
	return "exec error: " + e.Msg
}
