package mcp_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"lusql/internal/mcp"
)

func baseConfig(tools ...mcp.Tool) mcp.Config {
	return mcp.Config{Name: "lusql-test", Version: "9.8.7", Tools: tools, Timeout: 10 * time.Second}
}

func discoverResult() map[string]any {
	return map[string]any{
		"resultType":        "complete",
		"supportedVersions": []string{modern},
		"capabilities":      map[string]any{"tools": map[string]any{}},
		"ttlMs":             0,
		"cacheScope":        "private",
		"_meta": map[string]any{
			"io.modelcontextprotocol/serverInfo": map[string]any{"name": "lusql-test", "version": "9.8.7"},
		},
	}
}

func listedTool(name string) map[string]any {
	return map[string]any{
		"name":         name,
		"title":        "Title of " + name,
		"description":  "Description of " + name,
		"inputSchema":  json.RawMessage(inSchema),
		"outputSchema": json.RawMessage(outSchema),
		"annotations":  map[string]any{"readOnlyHint": true},
	}
}

// checkToolsList checks a tools/list result against the step's shape; the
// tools are looked up by name, since their order is not pinned.
func checkToolsList(t *testing.T, r reply, id any, names ...string) {
	t.Helper()
	expectID(t, r, id)
	var res map[string]json.RawMessage
	if err := json.Unmarshal(r.fields["result"], &res); err != nil {
		t.Fatalf("tools/list result is not an object: %s", r.raw)
	}
	if len(res) != 4 {
		t.Fatalf("tools/list result must have exactly resultType, tools, ttlMs, cacheScope: %s", r.raw)
	}
	jsonEq(t, "resultType", res["resultType"], "complete")
	jsonEq(t, "ttlMs", res["ttlMs"], 0)
	jsonEq(t, "cacheScope", res["cacheScope"], "private")
	var tools []json.RawMessage
	if err := json.Unmarshal(res["tools"], &tools); err != nil {
		t.Fatalf("tools is not an array: %s", r.raw)
	}
	if len(tools) != len(names) {
		t.Fatalf("tools/list has %d tools, want %d: %s", len(tools), len(names), r.raw)
	}
	byName := map[string]json.RawMessage{}
	for _, tl := range tools {
		var n struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(tl, &n); err != nil {
			t.Fatalf("tool is not an object: %s", tl)
		}
		byName[n.Name] = tl
	}
	for _, n := range names {
		tl, ok := byName[n]
		if !ok {
			t.Fatalf("tools/list lacks tool %q: %s", n, r.raw)
		}
		jsonEq(t, "tool "+n, tl, listedTool(n))
	}
}

// AC1: discover, tools/list and tools/call with the 2026-07-28 version,
// ids both numbers and strings.
func TestModernSession(t *testing.T) {
	s := start(t, baseConfig(echo(), tool("other", nil)))

	r := s.roundTrip(rpc(1, "server/discover", withMeta(modern, nil)))
	expectResult(t, r, 1, discoverResult())

	r = s.roundTrip(rpc("list-a", "tools/list", withMeta(modern, nil)))
	checkToolsList(t, r, "list-a", "echo", "other")

	r = s.roundTrip(rpc(7, "tools/list", withMeta(modern, nil)))
	checkToolsList(t, r, 7, "echo", "other")

	r = s.roundTrip(callReq(3, "echo", map[string]any{"k": "v"}))
	jsonEqAny(t, toolValue(t, r, 3), map[string]any{"k": "v"})

	r = s.roundTrip(callReq("call-4", "echo", map[string]any{"k": "w"}))
	jsonEqAny(t, toolValue(t, r, "call-4"), map[string]any{"k": "w"})

	r = s.roundTrip(ping("p"))
	expectResult(t, r, "p", map[string]any{})

	if err := s.eof(wait); err != nil {
		t.Fatalf("Serve at EOF = %v, want nil", err)
	}
}

func jsonEqAny(t *testing.T, got any, want any) {
	t.Helper()
	b, _ := json.Marshal(got)
	jsonEq(t, "value", b, want)
}

// AC3 (last clause): server/discover is answered with or without a version.
func TestDiscoverWithoutVersion(t *testing.T) {
	s := start(t, baseConfig(echo()))
	cases := []string{
		rpc(1, "server/discover", nil),
		rpc(2, "server/discover", map[string]any{}),
		rpc(3, "server/discover", map[string]any{"_meta": map[string]any{}}),
		rpc(4, "server/discover", map[string]any{"_meta": map[string]any{"other": "x"}}),
	}
	for i, c := range cases {
		expectResult(t, s.roundTrip(c), i+1, discoverResult())
	}
	// Discovering does not count as initialize: a request without a version
	// is still refused.
	expectRPCError(t, s.roundTrip(rpc(5, "tools/list", nil)), 5, -32600)
}

func initializeReq(id any, version string) string {
	return rpc(id, "initialize", map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test-client", "version": "1.0"},
	})
}

func initializeResult() map[string]any {
	return map[string]any{
		"protocolVersion": legacy,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": "lusql-test", "version": "9.8.7"},
	}
}

// AC2: the legacy handshake, then requests without _meta.
func TestLegacySession(t *testing.T) {
	s := start(t, baseConfig(echo()))

	expectResult(t, s.roundTrip(initializeReq(1, legacy)), 1, initializeResult())

	s.send(rpc(nil, "notifications/initialized", nil))
	s.none(100 * time.Millisecond)

	expectResult(t, s.roundTrip(rpc(2, "ping", nil)), 2, map[string]any{})
	checkToolsList(t, s.roundTrip(rpc("three", "tools/list", nil)), "three", "echo")
	checkToolsList(t, s.roundTrip(rpc(4, "tools/list", map[string]any{})), 4, "echo")

	r := s.roundTrip(rpc(5, "tools/call", map[string]any{"name": "echo", "arguments": map[string]any{"k": "legacy"}}))
	jsonEqAny(t, toolValue(t, r, 5), map[string]any{"k": "legacy"})

	// A request naming 2026-07-28 is still accepted after initialize.
	checkToolsList(t, s.roundTrip(rpc(6, "tools/list", withMeta(modern, nil))), 6, "echo")
}

// AC2: initialize asking for another version still gets 2025-11-25.
func TestInitializeOtherVersion(t *testing.T) {
	for _, v := range []string{"2024-11-05", modern, "1999-01-01"} {
		t.Run(v, func(t *testing.T) {
			s := start(t, baseConfig(echo()))
			expectResult(t, s.roundTrip(initializeReq("init", v)), "init", initializeResult())
			checkToolsList(t, s.roundTrip(rpc(2, "tools/list", nil)), 2, "echo")
		})
	}
}

// AC2: notifications get no line, known or not, with or without a version.
func TestNotificationsGetNoLine(t *testing.T) {
	s := start(t, baseConfig(echo()))
	s.send(
		rpc(nil, "notifications/initialized", nil),
		rpc(nil, "notifications/whatever", nil),
		rpc(nil, "notifications/whatever", withMeta(modern, nil)),
		rpc(nil, "notifications/progress", withMeta("2099-01-01", nil)),
	)
	s.none(150 * time.Millisecond)
	expectResult(t, s.roundTrip(ping(9)), 9, map[string]any{})
}

func versionData(requested string) map[string]any {
	return map[string]any{"supported": []string{modern}, "requested": requested}
}

// AC3: a request naming any version but 2026-07-28 gets -32022.
func TestVersionRejected(t *testing.T) {
	for _, v := range []string{"2099-01-01", legacy, "2024-11-05"} {
		t.Run(v, func(t *testing.T) {
			s := start(t, baseConfig(echo()))
			reqs := []struct {
				id   any
				line string
			}{
				{1, rpc(1, "tools/list", withMeta(v, nil))},
				{"two", rpc("two", "ping", withMeta(v, nil))},
				{3, rpc(3, "tools/call", withMeta(v, map[string]any{"name": "echo", "arguments": map[string]any{}}))},
			}
			for _, rq := range reqs {
				data := expectRPCError(t, s.roundTrip(rq.line), rq.id, -32022)
				if data == nil {
					t.Fatalf("-32022 without data")
				}
				jsonEq(t, "data", data, versionData(v))
			}
		})
	}
}

// AC3: 2025-11-25 in _meta is refused even after initialize.
func TestVersionRejectedAfterInitialize(t *testing.T) {
	s := start(t, baseConfig(echo()))
	expectResult(t, s.roundTrip(initializeReq(1, legacy)), 1, initializeResult())
	for i, v := range []string{legacy, "2099-01-01"} {
		data := expectRPCError(t, s.roundTrip(rpc(10+i, "tools/list", withMeta(v, nil))), 10+i, -32022)
		jsonEq(t, "data", data, versionData(v))
	}
}

// AC3: no version and no earlier initialize gives -32600.
func TestNoVersionBeforeInitialize(t *testing.T) {
	s := start(t, baseConfig(echo()))
	cases := []string{
		rpc(1, "tools/list", nil),
		rpc(2, "tools/list", map[string]any{}),
		rpc(3, "tools/list", map[string]any{"_meta": map[string]any{}}),
		rpc(4, "tools/list", map[string]any{"_meta": map[string]any{"io.modelcontextprotocol/other": modern}}),
		rpc(5, "ping", nil),
		rpc(6, "tools/call", map[string]any{"name": "echo", "arguments": map[string]any{}}),
	}
	for i, c := range cases {
		expectRPCError(t, s.roundTrip(c), i+1, -32600)
	}
	// The refused requests did not initialize anything.
	expectRPCError(t, s.roundTrip(rpc(7, "tools/list", nil)), 7, -32600)
	// A request with the version is fine.
	checkToolsList(t, s.roundTrip(rpc(8, "tools/list", withMeta(modern, nil))), 8, "echo")
	expectRPCError(t, s.roundTrip(rpc(9, "tools/list", nil)), 9, -32600)
}

// AC5: unknown methods give -32601.
func TestUnknownMethod(t *testing.T) {
	s := start(t, baseConfig(echo()))
	for i, m := range []string{"resources/list", "prompts/list", "tools/delete", "nope"} {
		expectRPCError(t, s.roundTrip(rpc(i+1, m, withMeta(modern, nil))), i+1, -32601)
	}
	expectResult(t, s.roundTrip(initializeReq(10, legacy)), 10, initializeResult())
	expectRPCError(t, s.roundTrip(rpc("x", "resources/list", nil)), "x", -32601)
}

// AC5: tools/call with a bad name or arguments gives -32602.
func TestToolsCallBadParams(t *testing.T) {
	called := make(chan struct{}, 16)
	spy := tool("echo", func(_ context.Context, args json.RawMessage) (any, error) {
		called <- struct{}{}
		return map[string]any{}, nil
	})
	s := start(t, baseConfig(spy))
	cases := []map[string]any{
		{"name": "missing", "arguments": map[string]any{}},
		{"name": "ECHO", "arguments": map[string]any{}},
		{"arguments": map[string]any{}},
		{},
		{"name": 42, "arguments": map[string]any{}},
		{"name": nil, "arguments": map[string]any{}},
		{"name": "echo", "arguments": []any{}},
		{"name": "echo", "arguments": []any{1, 2}},
		{"name": "echo", "arguments": "text"},
		{"name": "echo", "arguments": 5},
		{"name": "echo", "arguments": true},
	}
	for i, p := range cases {
		expectRPCError(t, s.roundTrip(rpc(i+1, "tools/call", withMeta(modern, p))), i+1, -32602)
	}
	expectResult(t, s.roundTrip(initializeReq(100, legacy)), 100, initializeResult())
	expectRPCError(t, s.roundTrip(rpc(101, "tools/call", nil)), 101, -32602)
	select {
	case <-called:
		t.Fatalf("a tool ran for a tools/call with bad params")
	default:
	}
}

// Order of checks: the version before the method, the method before params.
func TestCheckOrder(t *testing.T) {
	s := start(t, baseConfig(echo()))
	data := expectRPCError(t, s.roundTrip(rpc(1, "nope", withMeta("2099-01-01", nil))), 1, -32022)
	jsonEq(t, "data", data, versionData("2099-01-01"))
	expectRPCError(t, s.roundTrip(rpc(2, "nope", nil)), 2, -32600)
	data = expectRPCError(t, s.roundTrip(rpc(3, "tools/call", withMeta(legacy, map[string]any{"name": "missing"}))), 3, -32022)
	jsonEq(t, "data", data, versionData(legacy))
	expectRPCError(t, s.roundTrip(rpc(4, "tools/call", map[string]any{"name": "missing"})), 4, -32600)
	expectRPCError(t, s.roundTrip(rpc(5, "tools/call", map[string]any{"arguments": []any{}})), 5, -32600)
}

// expectLineError checks a -32700/-32600 answer with id null.
func expectLineError(t *testing.T, r reply, code int) {
	t.Helper()
	if string(r.fields["id"]) != "null" {
		t.Fatalf("line error must have id null: %s", r.raw)
	}
	expectRPCError(t, r, nil, code)
}

// AC4: invalid JSON, an array, a string or another non-object.
func TestLineErrors(t *testing.T) {
	s := start(t, baseConfig(echo()))
	cases := []struct {
		line string
		code int
	}{
		{`{"jsonrpc":"2.0","id":1,"method":"ping"`, -32700},
		{`{"jsonrpc":"2.0","id":2,"method":}`, -32700},
		{`not json at all`, -32700},
		{`[{"jsonrpc":"2.0","id":3,"method":"ping","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}]`, -32600},
		{`[]`, -32600},
		{`"a string"`, -32600},
		{`42`, -32600},
		{`null`, -32600},
		{`true`, -32600},
	}
	for i, c := range cases {
		expectLineError(t, s.roundTrip(c.line), c.code)
		expectResult(t, s.roundTrip(ping(100+i)), 100+i, map[string]any{})
	}
}

// callOfLen builds a tools/call to echo of exactly n bytes, padding its
// "k" argument; it returns the line and the pad.
func callOfLen(t *testing.T, id any, n int) (string, string) {
	t.Helper()
	base := callReq(id, "echo", map[string]any{"k": ""})
	if n < len(base) {
		t.Fatalf("line of %d bytes is shorter than the base request (%d)", n, len(base))
	}
	pad := strings.Repeat("x", n-len(base))
	line := callReq(id, "echo", map[string]any{"k": pad})
	if len(line) != n {
		t.Fatalf("built a line of %d bytes, want %d", len(line), n)
	}
	return line, pad
}

// AC4: MaxLine bytes is read; MaxLine+1 gives -32600 with id null and the
// rest of the line is discarded.
func TestMaxLine(t *testing.T) {
	const max = 256
	cfg := baseConfig(echo())
	cfg.MaxLine = max
	s := start(t, cfg)

	line, pad := callOfLen(t, 1, max)
	jsonEqAny(t, toolValue(t, s.roundTrip(line), 1), map[string]any{"k": pad})

	line, _ = callOfLen(t, 2, max+1)
	expectLineError(t, s.roundTrip(line), -32600)
	expectResult(t, s.roundTrip(ping(3)), 3, map[string]any{})

	// Far over the limit: still one error, and the next request is read.
	line, _ = callOfLen(t, 4, 100000)
	s.send(line, ping(5))
	expectLineError(t, s.next(), -32600)
	expectResult(t, s.next(), 5, map[string]any{})

	// An over-long line of invalid JSON is still -32600 (the length check
	// comes first).
	expectLineError(t, s.roundTrip(strings.Repeat("{", max+1)), -32600)

	line, pad = callOfLen(t, 6, max-1)
	jsonEqAny(t, toolValue(t, s.roundTrip(line), 6), map[string]any{"k": pad})
	s.none(100 * time.Millisecond)
}

// pingOfLen builds a ping naming 2026-07-28 of exactly n bytes, padded by
// an extra _meta key.
func pingOfLen(t *testing.T, id any, n int) string {
	t.Helper()
	mk := func(pad string) string {
		return rpc(id, "ping", map[string]any{"_meta": map[string]any{metaKey: modern, "x-test/pad": pad}})
	}
	base := mk("")
	if n < len(base) {
		t.Fatalf("line of %d bytes is shorter than the base request (%d)", n, len(base))
	}
	line := mk(strings.Repeat("x", n-len(base)))
	if len(line) != n {
		t.Fatalf("built a line of %d bytes, want %d", len(line), n)
	}
	return line
}

// AC4: a last line with no newline before EOF is read as a request, with
// the same limit.
func TestLastLineWithoutNewline(t *testing.T) {
	const max = 256
	for _, tc := range []struct {
		n    int
		fits bool
	}{{max, true}, {max + 1, false}, {150, true}} {
		cfg := baseConfig(echo())
		cfg.MaxLine = max
		s := start(t, cfg)
		s.write([]byte(pingOfLen(t, 1, tc.n)))
		if err := s.eof(wait); err != nil {
			t.Fatalf("Serve = %v, want nil", err)
		}
		r := s.next()
		if tc.fits {
			expectResult(t, r, 1, map[string]any{})
		} else {
			expectLineError(t, r, -32600)
		}
		s.none(50 * time.Millisecond)
	}
}

// Zero Config limits mean the defaults: a 1 MiB line.
func TestDefaultMaxLine(t *testing.T) {
	cfg := baseConfig(echo())
	cfg.MaxLine = 0
	s := start(t, cfg)
	line, pad := callOfLen(t, 1, 1<<20)
	jsonEqAny(t, toolValue(t, s.roundTrip(line), 1), map[string]any{"k": pad})
	line, _ = callOfLen(t, 2, 1<<20+1)
	expectLineError(t, s.roundTrip(line), -32600)
	expectResult(t, s.roundTrip(ping(3)), 3, map[string]any{})
}

func TestToolErrorIsError(t *testing.T) {
	var err error = &mcp.ToolError{Class: "bind", Message: "no such table"}
	if err.Error() == "" {
		t.Fatalf("ToolError.Error() is empty")
	}
}
