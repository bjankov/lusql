# Step 74: test bugs (round 2)

## TestEOFCancelsInFlight – internal/mcp/calls_test.go:491-494

The test sends two `tools/call` lines (ids 1 and "two") back to back, then
calls `g.waitStarted(t, "a")` followed by `g.waitStarted(t, "b")`.
`waitStarted` (helpers_test.go:499-508) fails if the *first* key on the
shared `g.started` channel isn't the one it expects. So the test only passes
if tool call "a" reaches `g.started <- a.K` before call "b" does.

Nothing in the step guarantees that. The goal and notes say "Calls run
concurrently, at most MaxInFlight". Each call runs in its own goroutine,
and which of two runnable goroutines reaches its first statement first is up
to the Go scheduler. The `unspecified:` field also leaves "the order of
responses to concurrent calls" open. The server registers both calls in
order (handleCall, server.go:257-274, under `mu`, before the next line is
read), as the notes require. But it can't control when each `Tool.Call` body
starts running unless it runs tool calls one at a time, which would break
the "calls run concurrently" requirement and the AC9 and AC12 tests.

Observed: the orchestrator's gate run failed with
`calls_test.go:493: call "b" started, want "a"`. Locally it fails about 1 in
200 runs (`go test -count=200 -run TestEOFCancelsInFlight ./internal/mcp`).
The other tests that use `waitStarted` (TestBusy, TestDefaultMaxInFlight,
...) wait for each call to start before sending the next, so they don't
have this problem.

Contradicts: AC11 ("WHEN in reaches EOF with two calls in flight, Serve SHALL
cancel them…") doesn't pin start order, and the notes say calls run
concurrently.

Suggested fix: call `g.waitStarted(t, "a")` right after sending call 1,
before sending call "two" (as TestBusy does). Or collect both started keys
in either order and check the set is {a, b}.
