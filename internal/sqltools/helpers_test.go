package sqltools_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/mcp"
	"lusql/internal/sqltools"
)

const (
	protoVersion = "2026-07-28"
	metaKey      = "io.modelcontextprotocol/protocolVersion"
	replyWait    = 20 * time.Second
)

// defaultLimits are the Phase 8 defaults.
var defaultLimits = sqltools.Limits{MaxRows: 1000, MaxBytes: 1 << 20}

// opener is the test's open function: it counts calls and remembers every
// engine it handed out, so a test can check that each one was Closed.
type opener struct {
	t  *testing.T
	fn func() (*engine.Engine, error)

	mu      sync.Mutex
	calls   int
	engines []*engine.Engine
}

func (o *opener) open(ctx context.Context) (*engine.Engine, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls++
	e, err := o.fn()
	if e != nil {
		o.engines = append(o.engines, e)
	}
	return e, err
}

func (o *opener) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.calls
}

func (o *opener) opened() []*engine.Engine {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]*engine.Engine(nil), o.engines...)
}

// mustRun runs a setup script on e and fails the test on any error.
func mustRun(t *testing.T, e *engine.Engine, script string) {
	t.Helper()
	for i, r := range e.Execute(script) {
		if r.Err != nil {
			t.Fatalf("setup statement %d: %v", i, r.Err)
		}
	}
}

// newMemOpener returns an opener whose every call builds a fresh engine.New
// and runs setup on it.
func newMemOpener(t *testing.T, setup string) *opener {
	t.Helper()
	probe := engine.New()
	mustRun(t, probe, setup)
	probe.Close()
	o := &opener{t: t}
	o.fn = func() (*engine.Engine, error) {
		e := engine.New()
		for _, r := range e.Execute(setup) {
			if r.Err != nil {
				t.Errorf("setup inside open: %v", r.Err)
			}
		}
		return e, nil
	}
	return o
}

// errOpener returns an opener whose every call fails with err.
func errOpener(t *testing.T, err error) *opener {
	return &opener{t: t, fn: func() (*engine.Engine, error) { return nil, err }}
}

// isClosed reports whether e answers as a Closed engine does.
func isClosed(e *engine.Engine) bool {
	_, err := e.Tables()
	var ee *dberr.ExecError
	return err != nil && errors.As(err, &ee) && err.Error() == "exec error: engine closed"
}

// wantAllClosed waits up to 5 s for every engine o handed out to be Closed.
func wantAllClosed(t *testing.T, o *opener) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for i, e := range o.opened() {
		for !isClosed(e) {
			if time.Now().After(deadline) {
				t.Errorf("engine %d returned by open was not Closed", i)
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// findTool returns the tool with the given name.
func findTool(t *testing.T, tools []mcp.Tool, name string) mcp.Tool {
	t.Helper()
	for _, tl := range tools {
		if tl.Name == name {
			return tl
		}
	}
	t.Fatalf("no tool named %q", name)
	return mcp.Tool{}
}

// server is one mcp.Serve session over pipes.
type server struct {
	t      *testing.T
	in     *io.PipeWriter
	lines  chan []byte
	nextID int
	tools  []mcp.Tool
}

// serve starts mcp.Serve with the given tools; Timeout 0 is the default.
func serve(t *testing.T, tools []mcp.Tool, timeout time.Duration) *server {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		err := mcp.Serve(ctx, inR, outW, mcp.Config{
			Name: "lusql-test", Version: "0", Tools: tools, Timeout: timeout,
		})
		outW.Close()
		done <- err
	}()
	s := &server{t: t, in: inW, lines: make(chan []byte, 1024), tools: tools}
	go func() {
		r := bufio.NewReader(outR)
		for {
			b, err := r.ReadBytes('\n')
			if len(b) > 0 {
				s.lines <- b
			}
			if err != nil {
				close(s.lines)
				return
			}
		}
	}()
	t.Cleanup(func() {
		inW.Close()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Errorf("Serve did not return after EOF")
		}
		cancel()
		inR.Close()
		outR.Close()
	})
	return s
}

// reply is one tools/call result.
type reply struct {
	IsError bool
	SC      json.RawMessage // structuredContent
	Line    []byte
}

// call sends one tools/call with raw JSON arguments and returns its result.
// It checks that the response is one line holding one valid JSON object
// with the request's id.
func (s *server) call(name, args string) reply {
	s.t.Helper()
	s.nextID++
	id := s.nextID
	nameJSON, _ := json.Marshal(name)
	req := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%s,"arguments":%s,"_meta":{%q:%q}}}`+"\n",
		id, nameJSON, args, metaKey, protoVersion)
	if !json.Valid([]byte(strings.TrimSpace(req))) {
		s.t.Fatalf("test bug: request is not JSON: %s", req)
	}
	errc := make(chan error, 1)
	go func() { _, err := io.WriteString(s.in, req); errc <- err }()
	select {
	case err := <-errc:
		if err != nil {
			s.t.Fatalf("write request: %v", err)
		}
	case <-time.After(replyWait):
		s.t.Fatalf("server did not read the request within %v", replyWait)
	}
	var line []byte
	select {
	case l, ok := <-s.lines:
		if !ok {
			s.t.Fatalf("server closed its output without answering %s(%s)", name, short(args))
		}
		line = l
	case <-time.After(replyWait):
		s.t.Fatalf("no response to %s(%s) within %v", name, short(args), replyWait)
	}
	if !bytes.HasSuffix(line, []byte("\n")) {
		s.t.Fatalf("response is not newline-terminated: %q", short(string(line)))
	}
	body := bytes.TrimSuffix(line, []byte("\n"))
	if bytes.ContainsAny(body, "\n\r") || len(body) == 0 || body[0] != '{' || !json.Valid(body) {
		s.t.Fatalf("response line is not one JSON object: %q", short(string(body)))
	}
	var resp struct {
		ID     json.Number `json:"id"`
		Result *struct {
			StructuredContent json.RawMessage `json:"structuredContent"`
			IsError           bool            `json:"isError"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if err := d.Decode(&resp); err != nil {
		s.t.Fatalf("decode response: %v", err)
	}
	if resp.ID.String() != fmt.Sprint(id) {
		s.t.Fatalf("response id %s, want %d", resp.ID, id)
	}
	if resp.Result == nil {
		s.t.Fatalf("%s(%s): JSON-RPC error instead of a result: %s", name, short(args), resp.Error)
	}
	r := reply{IsError: resp.Result.IsError, SC: resp.Result.StructuredContent, Line: body}
	if !r.IsError {
		// Every successful result must match the tool's outputSchema.
		tl := findTool(s.t, s.tools, name)
		if err := validate(decode(s.t, tl.OutputSchema), decode(s.t, r.SC)); err != nil {
			s.t.Errorf("%s(%s): structuredContent does not match outputSchema: %v\n%s", name, short(args), err, short(string(r.SC)))
		}
	}
	return r
}

// noMoreLines checks that the server wrote nothing beyond the answers read.
func (s *server) noMoreLines() {
	s.t.Helper()
	select {
	case l, ok := <-s.lines:
		if ok {
			s.t.Errorf("unexpected extra output line: %q", short(string(l)))
		}
	default:
	}
}

func short(s string) string {
	if len(s) > 200 {
		return s[:200] + fmt.Sprintf("…(%d bytes)", len(s))
	}
	return s
}

func decode(t *testing.T, raw []byte) any {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		t.Fatalf("decode %q: %v", short(string(raw)), err)
	}
	return v
}

// wantClass checks that r failed with the given class.
func wantClass(t *testing.T, label string, r reply, class string) {
	t.Helper()
	if !r.IsError {
		t.Errorf("%s: isError false, want class %q; got %s", label, class, short(string(r.SC)))
		return
	}
	var body struct {
		Error struct {
			Class   string `json:"class"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(r.SC, &body); err != nil {
		t.Errorf("%s: decode error body: %v", label, err)
		return
	}
	if body.Error.Class != class {
		t.Errorf("%s: class %q (message %q), want %q", label, body.Error.Class, body.Error.Message, class)
	}
}

// wantOK checks that r succeeded and returns its decoded structuredContent.
func wantOK(t *testing.T, label string, r reply) map[string]any {
	t.Helper()
	if r.IsError {
		t.Fatalf("%s: isError true: %s", label, short(string(r.SC)))
	}
	m, ok := decode(t, r.SC).(map[string]any)
	if !ok {
		t.Fatalf("%s: structuredContent is not an object: %s", label, short(string(r.SC)))
	}
	return m
}

// wantJSON checks that r succeeded with structuredContent equal to want
// (compared as decoded JSON, so field order doesn't matter).
func wantJSON(t *testing.T, label string, r reply, want string) {
	t.Helper()
	if r.IsError {
		t.Errorf("%s: isError true: %s", label, short(string(r.SC)))
		return
	}
	got := decode(t, r.SC)
	w := decode(t, []byte(want))
	if !reflect.DeepEqual(got, w) {
		t.Errorf("%s:\n got %s\nwant %s", label, short(string(r.SC)), short(want))
	}
}

// rowsResult checks a query result's kind, row_count == len(rows) and
// truncated, and returns its rows.
func rowsResult(t *testing.T, label string, r reply, wantTruncated bool) []any {
	t.Helper()
	m := wantOK(t, label, r)
	if m["kind"] != "rows" {
		t.Errorf("%s: kind %v, want rows", label, m["kind"])
	}
	rows, ok := m["rows"].([]any)
	if !ok {
		t.Fatalf("%s: rows is not an array: %#v", label, m["rows"])
	}
	if n, ok := m["row_count"].(json.Number); !ok || n.String() != fmt.Sprint(len(rows)) {
		t.Errorf("%s: row_count %v, want %d (the rows returned)", label, m["row_count"], len(rows))
	}
	if tr, ok := m["truncated"].(bool); !ok || tr != wantTruncated {
		t.Errorf("%s: truncated %v, want %v", label, m["truncated"], wantTruncated)
	}
	return rows
}

// argsJSON builds a one-field arguments object.
func argsJSON(field, val string) string {
	b, _ := json.Marshal(map[string]string{field: val})
	return string(b)
}

// validate checks v against a JSON Schema subset: type, properties,
// required, additionalProperties, items, enum, const, anyOf, oneOf, allOf
// and local $ref. Unknown keywords are ignored.
func validate(schema, v any) error {
	return validateAt(schema, schema, v, "$")
}

func validateAt(root, schema, v any, path string) error {
	sch, ok := schema.(map[string]any)
	if !ok {
		if b, ok := schema.(bool); ok {
			if !b {
				return fmt.Errorf("%s: schema false", path)
			}
			return nil
		}
		return fmt.Errorf("%s: schema is not an object", path)
	}
	if ref, ok := sch["$ref"].(string); ok {
		target, err := resolveRef(root, ref)
		if err != nil {
			return fmt.Errorf("%s: %v", path, err)
		}
		if err := validateAt(root, target, v, path); err != nil {
			return err
		}
	}
	if typ, ok := sch["type"]; ok {
		var names []string
		switch tt := typ.(type) {
		case string:
			names = []string{tt}
		case []any:
			for _, x := range tt {
				if s, ok := x.(string); ok {
					names = append(names, s)
				}
			}
		}
		match := false
		for _, n := range names {
			if typeMatches(n, v) {
				match = true
			}
		}
		if !match {
			return fmt.Errorf("%s: %s is not of type %v", path, kindOf(v), typ)
		}
	}
	if c, ok := sch["const"]; ok && !reflect.DeepEqual(c, v) {
		return fmt.Errorf("%s: %v is not const %v", path, v, c)
	}
	if e, ok := sch["enum"].([]any); ok {
		found := false
		for _, x := range e {
			if reflect.DeepEqual(x, v) {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("%s: %v not in enum %v", path, v, e)
		}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if alts, ok := sch[key].([]any); ok {
			var errs []string
			for _, a := range alts {
				if err := validateAt(root, a, v, path); err == nil {
					errs = nil
					break
				} else {
					errs = append(errs, err.Error())
				}
			}
			if errs != nil {
				return fmt.Errorf("%s: no %s alternative matches: %s", path, key, strings.Join(errs, "; "))
			}
		}
	}
	if all, ok := sch["allOf"].([]any); ok {
		for _, a := range all {
			if err := validateAt(root, a, v, path); err != nil {
				return err
			}
		}
	}
	if obj, ok := v.(map[string]any); ok {
		props, _ := sch["properties"].(map[string]any)
		if req, ok := sch["required"].([]any); ok {
			for _, r := range req {
				if name, ok := r.(string); ok {
					if _, ok := obj[name]; !ok {
						return fmt.Errorf("%s: required %q missing", path, name)
					}
				}
			}
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if ps, ok := props[k]; ok {
				if err := validateAt(root, ps, obj[k], path+"."+k); err != nil {
					return err
				}
				continue
			}
			switch ap := sch["additionalProperties"].(type) {
			case bool:
				if !ap {
					return fmt.Errorf("%s: property %q not allowed", path, k)
				}
			case map[string]any:
				if err := validateAt(root, ap, obj[k], path+"."+k); err != nil {
					return err
				}
			}
		}
	}
	if arr, ok := v.([]any); ok {
		if items, ok := sch["items"]; ok {
			for i, x := range arr {
				if err := validateAt(root, items, x, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func resolveRef(root any, ref string) (any, error) {
	if !strings.HasPrefix(ref, "#") {
		return nil, fmt.Errorf("unsupported $ref %q", ref)
	}
	cur := root
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#"), "/") {
		if part == "" {
			continue
		}
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("bad $ref %q", ref)
		}
		cur, ok = m[part]
		if !ok {
			return nil, fmt.Errorf("bad $ref %q", ref)
		}
	}
	return cur, nil
}

func typeMatches(name string, v any) bool {
	switch name {
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "null":
		return v == nil
	case "number":
		_, ok := v.(json.Number)
		return ok
	case "integer":
		n, ok := v.(json.Number)
		return ok && !strings.ContainsAny(n.String(), ".eE")
	}
	return false
}

func kindOf(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case bool:
		return "boolean"
	case json.Number:
		return "number"
	}
	return fmt.Sprintf("%T", v)
}
