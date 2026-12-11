package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Tool is one tool the server offers. Call gets a context carrying the
// call's deadline and the arguments object (`{}` if the client sent none).
// It returns a value, marshalled as the result's structuredContent, or an
// error: a *ToolError names its class, any other error is class internal.
type Tool struct {
	Name, Title, Description  string
	InputSchema, OutputSchema json.RawMessage
	Call                      func(ctx context.Context, args json.RawMessage) (any, error)
}

// ToolError is a tool failure with an error class (Phase 8 conventions),
// reported as a result with isError true.
type ToolError struct {
	Class, Message string
}

func (e *ToolError) Error() string {
	return e.Class + ": " + e.Message
}

// Error classes the server itself assigns.
const (
	classInternal = "internal"
	classTimeout  = "timeout"
	classBusy     = "busy"
)

// textContent is one element of a tools/call result's content.
type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// callResult is a tools/call result: content holds the structuredContent's
// JSON as text.
type callResult struct {
	ResultType        string          `json:"resultType"`
	Content           []textContent   `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent"`
	IsError           bool            `json:"isError"`
}

type toolFailure struct {
	Error failureBody `json:"error"`
}

type failureBody struct {
	Class   string `json:"class"`
	Message string `json:"message"`
}

// newCallResult marshals v as the structured content.
func newCallResult(v any, isError bool) (callResult, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return callResult{}, err
	}
	return callResult{
		ResultType:        resultComplete,
		Content:           []textContent{{Type: "text", Text: string(b)}},
		StructuredContent: b,
		IsError:           isError,
	}, nil
}

// failureResult is a result with isError true and that class and message.
func failureResult(class, message string) callResult {
	// A struct of two strings always marshals.
	r, _ := newCallResult(toolFailure{Error: failureBody{Class: class, Message: message}}, true)
	return r
}

// outcome turns what a Call returned into its result. timedOut means the
// call's deadline had passed when it returned.
func (s *server) outcome(name string, v any, err error, timedOut bool) callResult {
	if timedOut {
		return failureResult(classTimeout, fmt.Sprintf("tool %s: timed out after %v", name, s.timeout))
	}
	if err != nil {
		var te *ToolError
		if errors.As(err, &te) {
			return failureResult(te.Class, te.Message)
		}
		s.logf("tool %s: internal error: %v", name, err)
		return failureResult(classInternal, err.Error())
	}
	r, merr := newCallResult(v, false)
	if merr != nil {
		s.logf("tool %s: result is not JSON: %v", name, merr)
		return failureResult(classInternal, fmt.Sprintf("tool %s: result is not JSON: %v", name, merr))
	}
	return r
}

// busyResult answers a call over the in-flight limit.
func (s *server) busyResult() callResult {
	return failureResult(classBusy, fmt.Sprintf("too many tool calls in flight (at most %d)", s.maxInFlight))
}

// timedOut reports whether ctx ended by its deadline.
func timedOut(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.DeadlineExceeded)
}

// The Phase 8 limits, used for zero Config fields.
const (
	defaultTimeout     = 5 * time.Second
	defaultMaxLine     = 1 << 20
	defaultMaxInFlight = 4
)
