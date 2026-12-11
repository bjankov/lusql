package mcp

import (
	"context"
	"encoding/json"
	"errors"
)

// Tool is one tool the server offers. Call gets a context carrying the
// call's timeout and the call's arguments (`{}` if the client sent none).
// It returns a value, marshalled as the result's structuredContent, or an
// error: a *ToolError names its class; any other error has class internal.
type Tool struct {
	Name, Title, Description  string
	InputSchema, OutputSchema json.RawMessage
	Call                      func(ctx context.Context, args json.RawMessage) (any, error)
}

// ToolError is a tool failure with an error class (the Phase 8 classes, such
// as parse, bind or not_allowed). It becomes a result with isError true.
type ToolError struct {
	Class, Message string
}

// Error returns the class and the message.
func (e *ToolError) Error() string {
	return e.Class + ": " + e.Message
}

// Error classes the server itself gives a failed call.
const (
	classInternal = "internal"
	classTimeout  = "timeout"
	classBusy     = "busy"
)

// toolErrorBody is a failed call's structuredContent.
type toolErrorBody struct {
	Error toolErrorDetail `json:"error"`
}

type toolErrorDetail struct {
	Class   string `json:"class"`
	Message string `json:"message"`
}

// callResult builds the tools/call result for what a tool's Call returned.
// An error wins over a value returned with it.
func callResult(v any, err error) callResultBody {
	if err != nil {
		var te *ToolError
		if errors.As(err, &te) {
			return failure(te.Class, te.Message)
		}
		return failure(classInternal, err.Error())
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return failure(classInternal, "result cannot be encoded as JSON: "+err.Error())
	}
	return newCallResult(raw, false)
}

// failure builds a tools/call result with isError true.
func failure(class, message string) callResultBody {
	// A struct of two strings always marshals.
	raw, _ := json.Marshal(toolErrorBody{Error: toolErrorDetail{Class: class, Message: message}})
	return newCallResult(raw, true)
}

// newCallResult gives structured content both as structuredContent and as
// the text of the one content item.
func newCallResult(structured json.RawMessage, isError bool) callResultBody {
	return callResultBody{
		ResultType:        resultComplete,
		Content:           []textContent{{Type: "text", Text: string(structured)}},
		StructuredContent: structured,
		IsError:           isError,
	}
}
