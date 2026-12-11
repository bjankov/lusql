## Interface

- internal/mcp: type Tool struct { Name, Title, Description string; InputSchema, OutputSchema json.RawMessage; Call func(ctx context.Context, args json.RawMessage) (any, error) }
- internal/mcp: type ToolError struct { Class, Message string }
- internal/mcp: func (e *ToolError) Error() string
- internal/mcp: type Config struct { Name, Version string; Tools []Tool; Timeout time.Duration; MaxLine, MaxInFlight int; Log io.Writer }
- internal/mcp: func Serve(ctx context.Context, in io.Reader, out io.Writer, cfg Config) error

## Files

- internal/mcp/helpers_test.go: harness (io.Pipe in, a line-splitting out sink, strict JSON-RPC response parser, result-shape checkers, a `gate` tool that blocks until released or its ctx is done)
- internal/mcp/protocol_test.go: methods, versions, line and param errors
- internal/mcp/calls_test.go: tool outcomes, timeout, cancellation, busy, hygiene, EOF, concurrency

Every response line is checked to be valid UTF-8, one JSON object with `jsonrpc:"2.0"`, an `id`, and exactly one of result/error. Result shapes are compared exactly (decoded JSON). Tools in tools/list are matched by name (order not pinned). Responses to concurrent calls are matched by id (order unspecified).

## Tests → acceptance lines

AC1 (discover, tools/list, tools/call with 2026-07-28; number and string ids; one line each)
- TestModernSession

AC2 (initialize, notifications/initialized, ping, tools/list without _meta; initialize 2024-11-05 → 2025-11-25)
- TestLegacySession, TestInitializeOtherVersion, TestNotificationsGetNoLine

AC3 (-32022 for 2099-01-01 / 2025-11-25 with data; -32600 with no version before initialize; discover without version)
- TestVersionRejected, TestVersionRejectedAfterInitialize, TestNoVersionBeforeInitialize, TestDiscoverWithoutVersion
- TestCheckOrder (notes: version before method before params)

AC4 (invalid JSON -32700; array, string, other non-object, MaxLine+1 → -32600 with id null; recovery; exactly MaxLine read)
- TestLineErrors, TestMaxLine (MaxLine-1, MaxLine, MaxLine+1, 100000 bytes), TestLastLineWithoutNewline (no-`\n` last line at MaxLine / MaxLine+1), TestDefaultMaxLine (zero config: 1 MiB and 1 MiB+1)

AC5 (unknown method -32601; tools/call unknown tool, no name, array arguments → -32602)
- TestUnknownMethod, TestToolsCallBadParams (also non-string name, non-object arguments, no params after initialize; the tool must not run)

AC6 (*ToolError / plain error / value)
- TestToolOutcomes, TestToolArguments (arguments `{}` if absent, passed through otherwise), TestToolErrorIsError

AC7 (timeout: ignoring ctx → class timeout; honouring ctx → within Timeout+200ms)
- TestTimeoutToolIgnoresContext (also no second response), TestTimeoutValueAfterDeadline, TestTimeoutToolHonoursContext (ctx carries the deadline), TestDefaultTimeout (zero config: ~5 s deadline)

AC8 (notifications/cancelled: ctx cancelled, no response, others answered; unknown/finished id → nothing)
- TestCancelInFlight (number and string id), TestCancelledToolIgnoringContext, TestCancelRightBehindCall (notes: registered before the next line is read), TestCancelUnknownOrFinished (includes "7" vs 7: different JSON-RPC ids)

AC9 (busy at MaxInFlight; after one finishes a new call runs)
- TestBusy (also -32602 before busy; ping still answered), TestBusySlotFreedByFailure, TestDefaultMaxInFlight (zero config: 4)

AC10 (newlines, quotes, control chars, invalid UTF-8 → only valid JSON lines; logs only to Config.Log)
- TestOutputHygiene (os.Stdout/os.Stderr swapped for pipes during the session; both must stay empty; invalid UTF-8 expected as U+FFFD)

AC11 (EOF with two calls in flight → cancel, results or nothing, nil; ctx cancelled → Serve returns)
- TestEOFCancelsInFlight, TestEOFWaitsForCalls (notes: waits for calls), TestContextCancelReturns

AC12 (50 concurrent calls, MaxInFlight 50, race detector, each answered once with its own id)
- TestFiftyConcurrentCalls (tool blocks until all 50 are running, proving concurrency)

## Error path coverage

AC3, AC4, AC5, AC9 are all error paths. Checked against a throwaway reference implementation (passes with -race -count=5; hand mutants of the busy bound, line bound, cancellation suppression, EOF wait, discover exception, default limits and last-line handling were each caught), then deleted.
