
## Round 1
Files: internal/sqltools/query.go, internal/sqltools/tools.go, internal/sqltools/schema.go
Decisions: D-51 – checkStatement retries with sql+"\n;" only when the first parse is exactly one result with an error; D-50 – unchanged
Design: statement check in one place (checkStatement); it returns the sql to execute, which query passes to the engine. Before the retry it drops a trailing `--` comment, so the added ";" can never land inside a comment.
Conventions:
- internal/sqltools/query.go checkStatement type switch – unchanged; default panics
Untested internals: none
