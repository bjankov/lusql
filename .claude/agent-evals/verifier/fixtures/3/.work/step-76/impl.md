## Round 1
Files: cmd/lusql-mcp/main.go
Decisions: D-50 – stdout carries only mcp.Serve's protocol lines; usage and per-call logs go to stderr. D-51 – tools are sqltools.Tools unchanged, each call opening DIR through engine.OpenReadOnly and closing it (sqltools' withEngine), so the lock is held only during a call. D-47/D-48 – shared lock and read-only open come from engine.OpenReadOnly; locked/needs_recovery classes come from sqltools' openError.
Design: thin main – `run` parses flags (flag.ContinueOnError, output discarded), range-checks them, then calls mcp.Serve(context.Background(), stdin, stdout, Config{Tools, Timeout, Log}). DIR is not checked at start. The open func ignores its ctx because sqltools.withEngine checks the call's ctx right before calling it, and OpenReadOnly takes no ctx. mcp.Serve doesn't log calls, so each Tool.Call is wrapped by `logger.wrap`, which writes `lusql-mcp: tool=<name> outcome=<ok|class|timeout|cancelled|internal> ms=<n>`; the outcome takes timeout/cancelled from errors.Is on the call's context error first (Phase 8 rule), then the *mcp.ToolError class. `logger` serialises writes with a mutex because concurrent calls log from their own goroutines (Serve's own log writes go through it too).
Conventions:
- cmd/lusql-mcp/main.go:52-56 single if over parse error, extra args, empty -data and each flag's range – any failure prints usage, exit 2
- cmd/lusql-mcp/main.go:113 outcome switch (not over a closed set of Go constants; open set of errors) – DeadlineExceeded, Canceled, nil, *mcp.ToolError, default "internal" for an error of no class (matches Serve's classInternal for such errors)
- constants block main.go:28-38 – plain numeric limits, no closed set
Untested internals:
- cmd/lusql-mcp/main.go: run – the `mcp.Serve` error path (exit 1): Serve with context.Background only returns an error on a stdin read error, which the tests never cause
- cmd/lusql-mcp/main.go: outcome – the "internal" default (a tool returning a non-ToolError error with a live context; sqltools only does that for an impossible column kind/index method)
- cmd/lusql-mcp/main.go: logger.Write's mutex – only matters with concurrent calls logging at once; tests check line counts, not interleaving under contention
- `-data ""` given explicitly is treated as missing (usage, exit 2); no test passes an empty value
