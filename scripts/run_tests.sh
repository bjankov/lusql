#!/bin/sh
# Gate for orchestrator.py: exit 0 only if everything is formatted, passes
# vet, compiles, and every test passes. Runs the same way every time.
set -e
cd "$(dirname "$0")/.."

# 1. Formatting, for non-test files only: the implementer can't edit
#    *_test.go files, so it must never be failed for their formatting.
unformatted=$(find . -name '*.go' ! -name '*_test.go' ! -path './.work/*' -print0 \
    | xargs -0 -r gofmt -l)
if [ -n "$unformatted" ]; then
    echo "gofmt needed on:"
    echo "$unformatted"
    exit 1
fi

# 2. Static checks (also catches compile errors, with file:line positions).
go vet ./...

# 3. Optional exhaustiveness linters: they make a forgotten case in a switch
#    fail the gate, like a compile error. They change go.mod, so adding them
#    is your call. Install once with:
#        go get -tool github.com/nishanths/exhaustive/cmd/exhaustive
#        go get -tool github.com/BurntSushi/go-sumtype
#    then uncomment:
# go tool exhaustive -default-signifies-exhaustive=false ./...
# go tool go-sumtype ./...

# 4. All tests. -count=1 bypasses the test cache, so every run does real work.
exec go test -count=1 ./...