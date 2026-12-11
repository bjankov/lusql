package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"lusql/internal/mcp"
)

const (
	modern  = "2026-07-28"
	legacy  = "2025-11-25"
	metaKey = "io.modelcontextprotocol/protocolVersion"
	wait    = 3 * time.Second
)

// sink is the server's out: it splits what is written into lines.
type sink struct {
	mu    sync.Mutex
	buf   []byte
	all   [][]byte
	lines chan []byte
}

func newSink() *sink { return &sink{lines: make(chan []byte, 4096)} }

func (s *sink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf = append(s.buf, p...)
	for {
		i := bytes.IndexByte(s.buf, '\n')
		if i < 0 {
			break
		}
		line := append([]byte(nil), s.buf[:i]...)
		s.buf = append([]byte(nil), s.buf[i+1:]...)
		s.all = append(s.all, line)
		s.lines <- line
	}
	return len(p), nil
}

// snapshot returns every complete line written so far and any bytes after
// the last newline.
func (s *sink) snapshot() ([][]byte, []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := append([][]byte(nil), s.all...)
	return all, append([]byte(nil), s.buf...)
}

type session struct {
	t        *testing.T
	in       *io.PipeWriter
	out      *sink
	done     chan error
	cancel   context.CancelFunc
	returned bool
	err      error
}

func start(t *testing.T, cfg mcp.Config) *session {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	s := &session{t: t, in: pw, out: newSink(), done: make(chan error, 1), cancel: cancel}
	go func() { s.done <- mcp.Serve(ctx, pr, s.out, cfg) }()
	t.Cleanup(func() {
		pw.Close()
		if !s.returned {
			select {
			case s.err = <-s.done:
				s.returned = true
			case <-time.After(5 * time.Second):
				t.Errorf("Serve did not return within 5s of EOF")
			}
		}
		cancel()
		pr.Close()
	})
	return s
}

// write sends raw bytes to the server, failing if it stops reading.
func (s *session) write(b []byte) {
	s.t.Helper()
	errc := make(chan error, 1)
	go func() { _, err := s.in.Write(b); errc <- err }()
	select {
	case err := <-errc:
		if err != nil {
			s.t.Fatalf("write to server: %v", err)
		}
	case <-time.After(wait):
		s.t.Fatalf("server did not read %d bytes of input within %v", len(b), wait)
	}
}

// send writes each line followed by "\n", all in one Write.
func (s *session) send(lines ...string) {
	s.t.Helper()
	var b []byte
	for _, l := range lines {
		b = append(b, l...)
		b = append(b, '\n')
	}
	s.write(b)
}

// eof closes the input and waits for Serve to return.
func (s *session) eof(d time.Duration) error {
	s.t.Helper()
	s.in.Close()
	return s.waitServe(d)
}

func (s *session) waitServe(d time.Duration) error {
	s.t.Helper()
	if s.returned {
		return s.err
	}
	select {
	case s.err = <-s.done:
		s.returned = true
		return s.err
	case <-time.After(d):
		s.t.Fatalf("Serve did not return within %v", d)
	}
	return nil
}

// next waits for the next output line and parses it as a response.
func (s *session) next() reply {
	s.t.Helper()
	select {
	case l := <-s.out.lines:
		return parseReply(s.t, l)
	case <-time.After(wait):
		s.t.Fatalf("no response within %v", wait)
	}
	return reply{}
}

// none fails if any line is written within d.
func (s *session) none(d time.Duration) {
	s.t.Helper()
	select {
	case l := <-s.out.lines:
		s.t.Fatalf("expected no output, got line %q", l)
	case <-time.After(d):
	}
}

// roundTrip sends one line and returns the next response.
func (s *session) roundTrip(line string) reply {
	s.t.Helper()
	s.send(line)
	return s.next()
}

type reply struct {
	raw    []byte
	fields map[string]json.RawMessage
}

// parseReply checks that line is one JSON-RPC 2.0 response object.
func parseReply(t *testing.T, line []byte) reply {
	t.Helper()
	if !utf8.Valid(line) {
		t.Fatalf("output line is not valid UTF-8: %q", line)
	}
	if !json.Valid(line) {
		t.Fatalf("output line is not valid JSON: %q", line)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil || fields == nil {
		t.Fatalf("output line is not a JSON object: %q (%v)", line, err)
	}
	var ver string
	if err := json.Unmarshal(fields["jsonrpc"], &ver); err != nil || ver != "2.0" {
		t.Fatalf("response jsonrpc field is not \"2.0\": %q", line)
	}
	if _, ok := fields["id"]; !ok {
		t.Fatalf("response has no id: %q", line)
	}
	_, hasRes := fields["result"]
	_, hasErr := fields["error"]
	if hasRes == hasErr {
		t.Fatalf("response must have exactly one of result and error: %q", line)
	}
	for k := range fields {
		switch k {
		case "jsonrpc", "id", "result", "error":
		default:
			t.Fatalf("response has unexpected member %q: %q", k, line)
		}
	}
	return reply{raw: line, fields: fields}
}

func (r reply) idKey() string { return compact(r.fields["id"]) }

func (r reply) isError() bool { _, ok := r.fields["error"]; return ok }

func compact(raw json.RawMessage) string {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return string(raw)
	}
	return b.String()
}

func idKeyOf(id any) string {
	b, _ := json.Marshal(id)
	return string(b)
}

// expectID checks the response's id equals id.
func expectID(t *testing.T, r reply, id any) {
	t.Helper()
	jsonEq(t, "id", r.fields["id"], id)
}

// expectResult checks r is a result equal (as JSON) to want, with id.
func expectResult(t *testing.T, r reply, id any, want any) {
	t.Helper()
	expectID(t, r, id)
	res, ok := r.fields["result"]
	if !ok {
		t.Fatalf("want a result, got %s", r.raw)
	}
	jsonEq(t, "result", res, want)
}

// expectRPCError checks r is a JSON-RPC error with that code and id, and
// returns its data member (nil if absent).
func expectRPCError(t *testing.T, r reply, id any, code int) json.RawMessage {
	t.Helper()
	expectID(t, r, id)
	raw, ok := r.fields["error"]
	if !ok {
		t.Fatalf("want error %d, got %s", code, r.raw)
	}
	var e struct {
		Code    *int            `json:"code"`
		Message *string         `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatalf("error member is not an object: %s", r.raw)
	}
	if e.Code == nil || *e.Code != code {
		t.Fatalf("want error code %d, got %s", code, r.raw)
	}
	if e.Message == nil {
		t.Fatalf("error has no string message: %s", r.raw)
	}
	return e.Data
}

// jsonEq compares got with want after both are decoded as generic JSON.
func jsonEq(t *testing.T, what string, got json.RawMessage, want any) {
	t.Helper()
	wb, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal want: %v", err)
	}
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("%s: not JSON: %q", what, got)
	}
	if err := json.Unmarshal(wb, &w); err != nil {
		t.Fatalf("%s: want not JSON: %v", what, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("%s:\n got  %s\n want %s", what, got, wb)
	}
}

func decode(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("not JSON: %q", raw)
	}
	return v
}

// toolResult checks r is a tools/call result of the exact shape in the step
// and returns its isError and decoded structuredContent.
func toolResult(t *testing.T, r reply, id any) (bool, any) {
	t.Helper()
	expectID(t, r, id)
	raw, ok := r.fields["result"]
	if !ok {
		t.Fatalf("want a tools/call result, got %s", r.raw)
	}
	var res map[string]json.RawMessage
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("result is not an object: %s", r.raw)
	}
	var keys []string
	for k := range res {
		keys = append(keys, k)
	}
	sort.Strings(keys) // key names only, to report a mismatch deterministically
	if strings.Join(keys, ",") != "content,isError,resultType,structuredContent" {
		t.Fatalf("tools/call result members are %v, want content,isError,resultType,structuredContent: %s", keys, r.raw)
	}
	jsonEq(t, "resultType", res["resultType"], "complete")
	var content []map[string]json.RawMessage
	if err := json.Unmarshal(res["content"], &content); err != nil || len(content) != 1 {
		t.Fatalf("content is not a one-element array: %s", r.raw)
	}
	if len(content[0]) != 2 {
		t.Fatalf("content[0] must have exactly type and text: %s", r.raw)
	}
	jsonEq(t, "content[0].type", content[0]["type"], "text")
	var text string
	if err := json.Unmarshal(content[0]["text"], &text); err != nil {
		t.Fatalf("content[0].text is not a string: %s", r.raw)
	}
	structured := decode(t, res["structuredContent"])
	var fromText any
	if err := json.Unmarshal([]byte(text), &fromText); err != nil {
		t.Fatalf("content[0].text is not JSON: %q", text)
	}
	if !reflect.DeepEqual(fromText, structured) {
		t.Fatalf("content[0].text %q is not the JSON of structuredContent %s", text, res["structuredContent"])
	}
	var isErr bool
	if err := json.Unmarshal(res["isError"], &isErr); err != nil {
		t.Fatalf("isError is not a bool: %s", r.raw)
	}
	return isErr, structured
}

// toolValue checks r is a successful tools/call result and returns its
// structuredContent.
func toolValue(t *testing.T, r reply, id any) any {
	t.Helper()
	isErr, v := toolResult(t, r, id)
	if isErr {
		t.Fatalf("want isError false, got %s", r.raw)
	}
	return v
}

// toolFailure checks r is a failed tools/call result and returns its class
// and message.
func toolFailure(t *testing.T, r reply, id any) (string, string) {
	t.Helper()
	isErr, v := toolResult(t, r, id)
	if !isErr {
		t.Fatalf("want isError true, got %s", r.raw)
	}
	top, ok := v.(map[string]any)
	if !ok || len(top) != 1 {
		t.Fatalf("structuredContent must be {\"error\":{...}}: %s", r.raw)
	}
	e, ok := top["error"].(map[string]any)
	if !ok || len(e) != 2 {
		t.Fatalf("structuredContent.error must have exactly class and message: %s", r.raw)
	}
	class, ok1 := e["class"].(string)
	msg, ok2 := e["message"].(string)
	if !ok1 || !ok2 {
		t.Fatalf("class and message must be strings: %s", r.raw)
	}
	return class, msg
}

// Request builders.

func rpc(id any, method string, params any) string {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != nil {
		m["id"] = id
	}
	if params != nil {
		m["params"] = params
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func withMeta(version string, params map[string]any) map[string]any {
	p := map[string]any{}
	for k, v := range params {
		p[k] = v
	}
	p["_meta"] = map[string]any{metaKey: version}
	return p
}

// callReq is a tools/call naming the 2026-07-28 version; args nil omits
// arguments.
func callReq(id any, name string, args any) string {
	p := map[string]any{"name": name}
	if args != nil {
		p["arguments"] = args
	}
	return rpc(id, "tools/call", withMeta(modern, p))
}

func cancelNote(id any) string {
	return rpc(nil, "notifications/cancelled", withMeta(modern, map[string]any{"requestId": id, "reason": "test"}))
}

func ping(id any) string { return rpc(id, "ping", withMeta(modern, nil)) }

// Tools.

var (
	inSchema  = json.RawMessage(`{"type":"object","properties":{"k":{"type":"string"}},"additionalProperties":false}`)
	outSchema = json.RawMessage(`{"type":"object"}`)
)

func tool(name string, call func(ctx context.Context, args json.RawMessage) (any, error)) mcp.Tool {
	return mcp.Tool{
		Name:         name,
		Title:        "Title of " + name,
		Description:  "Description of " + name,
		InputSchema:  inSchema,
		OutputSchema: outSchema,
		Call:         call,
	}
}

// echo returns its arguments.
func echo() mcp.Tool {
	return tool("echo", func(ctx context.Context, args json.RawMessage) (any, error) {
		var v any
		if err := json.Unmarshal(args, &v); err != nil {
			return nil, err
		}
		return v, nil
	})
}

// gate is a tool that reports when each call starts and returns only when
// released (by its "k" argument) or when its context is done.
type gate struct {
	started chan string
	ctxErr  chan string // "k:err" when a call sees its context done
	mu      sync.Mutex
	release map[string]chan struct{}
}

func newGate() *gate {
	return &gate{started: make(chan string, 1024), ctxErr: make(chan string, 1024), release: map[string]chan struct{}{}}
}

func (g *gate) ch(k string) chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	c, ok := g.release[k]
	if !ok {
		c = make(chan struct{})
		g.release[k] = c
	}
	return c
}

func (g *gate) open(k string) { close(g.ch(k)) }

func (g *gate) tool() mcp.Tool {
	return tool("block", func(ctx context.Context, args json.RawMessage) (any, error) {
		var a struct {
			K string `json:"k"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, err
		}
		g.started <- a.K
		select {
		case <-g.ch(a.K):
			return map[string]any{"k": a.K}, nil
		case <-ctx.Done():
			g.ctxErr <- a.K + ":" + ctx.Err().Error()
			return nil, ctx.Err()
		}
	})
}

func (g *gate) waitStarted(t *testing.T, k string) {
	t.Helper()
	select {
	case got := <-g.started:
		if got != k {
			t.Fatalf("call %q started, want %q", got, k)
		}
	case <-time.After(wait):
		t.Fatalf("call %q did not start within %v", k, wait)
	}
}

func (g *gate) waitCtxErr(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-g.ctxErr:
		if got != want {
			t.Fatalf("context done: got %q, want %q", got, want)
		}
	case <-time.After(wait):
		t.Fatalf("no call saw its context done within %v (want %q)", wait, want)
	}
}
