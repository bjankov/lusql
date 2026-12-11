## Round 1
Files: internal/wal/log.go
Decisions: D-46 – refusals stay *dberr.ExecError with stable messages; D-28 – the statement log's states and allowed calls are unchanged.
Design: state gets a String method (idle, open, committed; any other value → `unknown state N`). refuse formats the state with %v, so it prints the name; the `unhandled state %v` defaults in Append, Commit, Discard, Committed and Truncate now also print names. No call's allowed states changed.
Conventions:
- internal/wal/log.go:38 String switch over state – cases stateIdle, stateOpen, stateCommitted each return their name; default returns `unknown state N` (the step's unspecified fallback for values outside the set; String cannot return an error)
- internal/wal/log.go:150 Append switch over state – cases stateIdle+stateOpen, stateCommitted; default returns error naming the state
- internal/wal/log.go:173 Commit switch over state – cases stateIdle+stateOpen, stateCommitted; default returns error
- internal/wal/log.go:194 Discard switch over state – cases stateIdle+stateOpen, stateCommitted; default returns error
- internal/wal/log.go:212 Committed switch over state – cases stateCommitted, stateIdle+stateOpen; default returns error
- internal/wal/log.go:228 Truncate switch over state – cases stateCommitted+stateIdle, stateOpen; default returns error
Untested internals:
- internal/wal/log.go: state.String – default branch (`unknown state N`) for values outside the three states; no test reaches it (unspecified by the step)
- internal/wal/log.go: Append/Commit/Discard/Committed/Truncate – `unhandled state` default branches; unreachable through the exported API
