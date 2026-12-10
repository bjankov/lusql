package engine

import (
	"context"
	"fmt"

	"lusql/internal/dberr"
	"lusql/internal/parser"
)

// Limits bounds what one ExecuteContext call returns (D-49). MaxRows > 0
// keeps a SELECT's first MaxRows rows and marks the Result Truncated when
// more existed; 0 means no cap; a negative value is refused.
type Limits struct {
	MaxRows int
}

// ExecuteContext runs sql as Execute does, honouring ctx and lim (D-49).
// Every statement that would run checks ctx once before it starts, each
// leaf operator before it returns a row, and a DML statement once more
// after its records are appended and before its COMMIT is logged. A done
// ctx gives the statement, and every later one that would run, the
// cancelled error; a statement's own refusals come first. `.plan` and
// `.exit;` ignore ctx. A negative lim.MaxRows gives one Result with a
// *dberr.ExecError and runs nothing.
func (e *Engine) ExecuteContext(ctx context.Context, sql string, lim Limits) []Result {
	if lim.MaxRows < 0 {
		return []Result{{Err: &dberr.ExecError{Msg: fmt.Sprintf("max rows %d is negative", lim.MaxRows)}}}
	}
	var results []Result
	for _, pr := range parser.ParseScript(sql) {
		if pr.Err != nil {
			results = append(results, Result{Err: pr.Err})
			continue
		}
		r := e.run(ctx, pr.Stmt, lim)
		results = append(results, r)
		if r.Tag == TagExit {
			break
		}
	}
	return results
}

// cancelError is the error of a statement stopped by its context: its text
// is the ExecError's, `exec error: cancelled`, and it unwraps to both the
// ExecError and the context's error, so errors.As finds the one and
// errors.Is finds context.Canceled or context.DeadlineExceeded.
type cancelError struct {
	exec  *dberr.ExecError
	cause error
}

func (c *cancelError) Error() string { return c.exec.Error() }

func (c *cancelError) Unwrap() []error { return []error{c.exec, c.cause} }

// cancelled returns nil while ctx is live, else the cancelled error
// wrapping ctx.Err().
func cancelled(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return &cancelError{exec: &dberr.ExecError{Msg: "cancelled"}, cause: err}
	}
	return nil
}
