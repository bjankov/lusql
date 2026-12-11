// Command lusql-mcp serves lusql's read-only tools over MCP on stdio (D-50,
// D-51): `lusql-mcp -data DIR [-timeout D] [-max-rows N] [-max-bytes N]`.
// Each tool call opens DIR read-only with engine.OpenReadOnly and closes it
// before answering, so the lock is held only during a call (D-47, D-48).
// DIR is not checked at start; it may be created later. Logs, one line per
// call, go to stderr; stdout carries only protocol messages.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"lusql/internal/engine"
	"lusql/internal/mcp"
	"lusql/internal/sqltools"
)

const usage = "usage: lusql-mcp -data DIR [-timeout 100ms..60s] [-max-rows 1..100000] [-max-bytes 1024..16777216]"

// Flag ranges and defaults (Phase 8 limits).
const (
	defaultTimeout  = 5 * time.Second
	minTimeout      = 100 * time.Millisecond
	maxTimeout      = 60 * time.Second
	defaultMaxRows  = 100000
	minMaxRows      = 1
	maxMaxRows      = 100000
	defaultMaxBytes = 1 << 20
	minMaxBytes     = 1024
	maxMaxBytes     = 16 << 20
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run parses args, then serves in until EOF, and returns the exit code.
func run(args []string, in io.Reader, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("lusql-mcp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	data := fs.String("data", "", "data directory")
	timeout := fs.Duration("timeout", defaultTimeout, "timeout per tool call")
	maxRows := fs.Int("max-rows", defaultMaxRows, "rows per query result")
	maxBytes := fs.Int("max-bytes", defaultMaxBytes, "bytes of encoded rows per query result")
	if err := fs.Parse(args); err != nil ||
		fs.NArg() != 0 || *data == "" ||
		*timeout < minTimeout || *timeout > maxTimeout ||
		*maxRows < minMaxRows || *maxRows > maxMaxRows ||
		*maxBytes < minMaxBytes || *maxBytes > maxMaxBytes {
		fmt.Fprintln(errOut, usage)
		return 2
	}

	dir := *data
	// sqltools checks the call's context before it calls open.
	open := func(context.Context) (*engine.Engine, error) {
		return engine.OpenReadOnly(dir, engine.Options{})
	}
	log := &logger{w: errOut}
	tools := sqltools.Tools(open, sqltools.Limits{MaxRows: *maxRows, MaxBytes: *maxBytes})
	for i := range tools {
		tools[i].Call = log.wrap(tools[i].Name, tools[i].Call)
	}
	err := mcp.Serve(context.Background(), in, out, mcp.Config{
		Name:    "lusql",
		Version: "1",
		Tools:   tools,
		Timeout: *timeout,
		Log:     log,
	})
	if err != nil {
		fmt.Fprintf(errOut, "lusql-mcp: %v\n", err)
		return 1
	}
	return 0
}

// logger writes whole lines to w, one writer at a time.
type logger struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *logger) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// wrap returns call, logging one line per call: tool, outcome, milliseconds.
func (l *logger) wrap(tool string, call func(context.Context, json.RawMessage) (any, error)) func(context.Context, json.RawMessage) (any, error) {
	return func(ctx context.Context, args json.RawMessage) (any, error) {
		start := time.Now()
		v, err := call(ctx, args)
		fmt.Fprintf(l, "lusql-mcp: tool=%s outcome=%s ms=%d\n", tool, outcome(ctx, err), time.Since(start).Milliseconds())
		return v, err
	}
}

// outcome names a call's result: timeout or cancelled from the call's
// context error first (Phase 8), then ok, the tool error's class, or
// internal.
func outcome(ctx context.Context, err error) string {
	ctxErr := ctx.Err()
	var te *mcp.ToolError
	switch {
	case errors.Is(ctxErr, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(ctxErr, context.Canceled):
		return "cancelled"
	case err == nil:
		return "ok"
	case errors.As(err, &te):
		return te.Class
	default:
		return "internal"
	}
}
