## Test-fix round 1

### TestEOFCancelsInFlight (internal/mcp/calls_test.go): FIXED
Claim: the test required call "a" to start before call "b", though both are sent
back to back and run concurrently. Accepted: AC11 ("WHEN in reaches EOF with two
calls in flight, Serve SHALL cancel them, write their results or nothing, and
return nil") doesn't pin start order, the notes say "Calls run concurrently", and
`unspecified:` item 2 leaves the order of concurrent calls open.
Change: the two sequential `g.waitStarted` calls are replaced by collecting two
keys from `g.started` (with the same `wait` timeout) and requiring the set to be
{a, b}. Both calls are still sent back to back, so two calls are really in flight
at EOF. Every other assertion (Serve returns nil, both contexts cancelled
before Serve returns, no partial line, each id answered at most once with a
valid tool result) is unchanged. The test still checks AC11. Passed 300 runs
under -race. No other test sends concurrent calls before `waitStarted`
(TestBusy etc. wait for each call to start first), so nothing else changed.
