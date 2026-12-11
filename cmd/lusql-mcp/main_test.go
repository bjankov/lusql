package main_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"lusql/internal/cli"
	"lusql/internal/engine"
	"lusql/internal/wal"
)

// Step 76: the lusql-mcp binary, tested as a real process. TestMain builds
// it and the lusql binary once; every test drives them through pipes.

var (
	mcpBin   string // the lusql-mcp executable
	lusqlBin string // the lusql executable, to write and recover data dirs
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "lusql-mcp-bin-")
	if err != nil {
		panic(err)
	}
	mcpBin = filepath.Join(dir, "lusql-mcp")
	lusqlBin = filepath.Join(dir, "lusql")
	for _, b := range []struct{ out, pkg string }{{mcpBin, "."}, {lusqlBin, "../lusql"}} {
		build := exec.Command("go", "build", "-o", b.out, b.pkg)
		build.Stderr = os.Stderr
		if err := build.Run(); err != nil {
			os.RemoveAll(dir)
			fmt.Fprintf(os.Stderr, "building %s: %v\n", b.pkg, err)
			os.Exit(1)
		}
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

const (
	modernVersion = "2026-07-28"
	legacyVersion = "2025-11-25"
	metaKey       = "io.modelcontextprotocol/protocolVersion"
	replyWait     = 30 * time.Second
)

// ---------------------------------------------------------------------------
// Running the binaries

type result struct {
	stdout, stderr string
	code           int
}

func exitCode(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("running binary: %v", err)
	}
	return ee.ExitCode()
}

// runMCP runs lusql-mcp to the end with stdin.
func runMCP(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	cmd := exec.Command(mcpBin, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return result{out.String(), errb.String(), exitCode(t, err)}
	case <-time.After(replyWait):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("lusql-mcp %q did not exit at EOF on stdin", args)
		return result{}
	}
}

// runLusql runs `lusql -data dir` with sql piped on stdin; it must exit 0
// with nothing on stderr. It returns stdout.
func runLusql(t *testing.T, dir, sql string) string {
	t.Helper()
	cmd := exec.Command(lusqlBin, "-data", dir)
	cmd.Stdin = strings.NewReader(sql)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	code := exitCode(t, cmd.Run())
	if code != 0 || errb.Len() != 0 {
		t.Fatalf("lusql -data %s: exit %d, stderr %q", dir, code, errb.String())
	}
	return out.String()
}

// lockedBuffer is a bytes.Buffer safe for the exec copier and the test.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// proc is a running lusql-mcp whose stdin and stdout the test drives.
type proc struct {
	t      *testing.T
	cmd    *exec.Cmd
	in     io.WriteCloser
	lines  chan []byte // stdout lines, closed at EOF
	stderr *lockedBuffer
	seen   [][]byte // every stdout line read so far
	done   bool
}

func startMCP(t *testing.T, args ...string) *proc {
	t.Helper()
	cmd := exec.Command(mcpBin, args...)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	p := &proc{t: t, cmd: cmd, in: in, lines: make(chan []byte, 64), stderr: &lockedBuffer{}}
	cmd.Stderr = p.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		r := bufio.NewReader(out)
		for {
			line, err := r.ReadBytes('\n')
			if len(line) > 0 {
				p.lines <- line
			}
			if err != nil {
				close(p.lines)
				return
			}
		}
	}()
	guard := time.AfterFunc(5*time.Minute, func() { _ = cmd.Process.Kill() })
	t.Cleanup(func() {
		guard.Stop()
		if !p.done {
			_ = cmd.Process.Kill()
			for range p.lines {
			}
			_ = cmd.Wait()
		}
	})
	return p
}

func (p *proc) write(s string) {
	p.t.Helper()
	if _, err := io.WriteString(p.in, s); err != nil {
		p.t.Fatalf("writing to lusql-mcp: %v (stderr %q)", err, p.stderr.String())
	}
}

func (p *proc) send(v any) {
	p.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		p.t.Fatal(err)
	}
	p.write(string(b) + "\n")
}

// response is one parsed response line.
type response struct {
	ID     json.RawMessage
	Result json.RawMessage
	Error  *rpcError
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// parseResponse checks that line is one JSON-RPC 2.0 response object (and
// nothing else) and parses it.
func parseResponse(t *testing.T, line []byte) response {
	t.Helper()
	if !bytes.HasSuffix(line, []byte("\n")) {
		t.Fatalf("stdout line without a newline: %.200q", line)
	}
	d := json.NewDecoder(bytes.NewReader(line))
	var m map[string]json.RawMessage
	if err := d.Decode(&m); err != nil {
		t.Fatalf("stdout line is not one JSON object: %v: %.200q", err, line)
	}
	if rest, _ := io.ReadAll(d.Buffered()); len(bytes.TrimSpace(rest)) != 0 {
		t.Fatalf("stdout line holds more than one JSON value: %.200q", line)
	}
	for k := range m {
		if k != "jsonrpc" && k != "id" && k != "result" && k != "error" {
			t.Errorf("response has member %q: %.200q", k, line)
		}
	}
	if string(m["jsonrpc"]) != `"2.0"` {
		t.Errorf("response jsonrpc %s, want \"2.0\": %.200q", m["jsonrpc"], line)
	}
	id, hasID := m["id"]
	if !hasID {
		t.Errorf("response has no id: %.200q", line)
	}
	res, hasRes := m["result"]
	errRaw, hasErr := m["error"]
	if hasRes == hasErr {
		t.Fatalf("response must have exactly one of result and error: %.200q", line)
	}
	r := response{ID: id, Result: res}
	if hasErr {
		r.Error = &rpcError{}
		if err := json.Unmarshal(errRaw, r.Error); err != nil {
			t.Fatalf("error member: %v: %.200q", err, line)
		}
	}
	return r
}

// next reads the next response line within wait.
func (p *proc) next(wait time.Duration) response {
	p.t.Helper()
	select {
	case line, ok := <-p.lines:
		if !ok {
			p.t.Fatalf("stdout closed while waiting for a response (stderr %q)", p.stderr.String())
		}
		p.seen = append(p.seen, line)
		return parseResponse(p.t, line)
	case <-time.After(wait):
		p.t.Fatalf("no response within %v (stderr %q)", wait, p.stderr.String())
		return response{}
	}
}

// finish closes stdin and checks the process exits 0 within limit. It
// returns the stdout lines that came after the last one read, each a
// valid response, and the whole of stderr.
func (p *proc) finish(limit time.Duration) ([]response, string) {
	p.t.Helper()
	if err := p.in.Close(); err != nil {
		p.t.Fatal(err)
	}
	start := time.Now()
	var rest []response
	deadline := time.After(limit)
	for open := true; open; {
		select {
		case line, ok := <-p.lines:
			if !ok {
				open = false
				break
			}
			p.seen = append(p.seen, line)
			rest = append(rest, parseResponse(p.t, line))
		case <-deadline:
			p.t.Fatalf("stdout not closed within %v of closing stdin", limit)
		}
	}
	waited := make(chan error, 1)
	go func() { waited <- p.cmd.Wait() }()
	select {
	case err := <-waited:
		p.done = true
		if code := exitCode(p.t, err); code != 0 {
			p.t.Errorf("exit code %d after EOF on stdin, want 0 (stderr %q)", code, p.stderr.String())
		}
	case <-time.After(limit - time.Since(start)):
		p.t.Fatalf("lusql-mcp did not exit within %v of closing stdin", limit)
	}
	if el := time.Since(start); el > limit {
		p.t.Errorf("lusql-mcp exited %v after stdin closed, want within %v", el, limit)
	}
	return rest, p.stderr.String()
}

// ---------------------------------------------------------------------------
// MCP clients

// client speaks one protocol version: modern names 2026-07-28 in each
// request's _meta; legacy does the initialize handshake and names none.
type client struct {
	p      *proc
	legacy bool
	id     int
}

func newClient(t *testing.T, p *proc, legacy bool) *client {
	t.Helper()
	c := &client{p: p, legacy: legacy}
	if legacy {
		r := c.request("initialize", map[string]any{
			"protocolVersion": legacyVersion,
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "test", "version": "1"},
		})
		var init struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		mustOK(t, "initialize", r, &init)
		if init.ProtocolVersion != legacyVersion {
			t.Fatalf("initialize protocolVersion %q, want %q", init.ProtocolVersion, legacyVersion)
		}
		p.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	} else {
		r := c.request("server/discover", nil)
		var disc struct {
			SupportedVersions []string `json:"supportedVersions"`
		}
		mustOK(t, "server/discover", r, &disc)
		if !reflect.DeepEqual(disc.SupportedVersions, []string{modernVersion}) {
			t.Fatalf("supportedVersions %v, want [%s]", disc.SupportedVersions, modernVersion)
		}
	}
	return c
}

// params adds the version to params for a modern client.
func (c *client) params(params map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range params {
		out[k] = v
	}
	if !c.legacy {
		out["_meta"] = map[string]any{metaKey: modernVersion}
	}
	return out
}

// sendRequest sends a request and returns its id.
func (c *client) sendRequest(method string, params map[string]any) int {
	c.id++
	c.p.send(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": c.params(params)})
	return c.id
}

// request sends a request and reads its response, which must carry its id.
func (c *client) request(method string, params map[string]any) response {
	c.p.t.Helper()
	id := c.sendRequest(method, params)
	r := c.p.next(replyWait)
	wantID(c.p.t, method, r, fmt.Sprint(id))
	return r
}

func wantID(t *testing.T, what string, r response, id string) {
	t.Helper()
	if string(r.ID) != id {
		t.Fatalf("%s: response id %s, want %s", what, r.ID, id)
	}
}

func mustOK(t *testing.T, what string, r response, into any) {
	t.Helper()
	if r.Error != nil {
		t.Fatalf("%s: JSON-RPC error %d %q", what, r.Error.Code, r.Error.Message)
	}
	if into != nil {
		if err := json.Unmarshal(r.Result, into); err != nil {
			t.Fatalf("%s: result %s: %v", what, r.Result, err)
		}
	}
}

func wantRPCError(t *testing.T, what string, r response, code int) {
	t.Helper()
	if r.Error == nil {
		t.Fatalf("%s: result %.200s, want JSON-RPC error %d", what, r.Result, code)
	}
	if r.Error.Code != code {
		t.Fatalf("%s: error code %d (%q), want %d", what, r.Error.Code, r.Error.Message, code)
	}
}

// toolResult is a tools/call result.
type toolResult struct {
	isError    bool
	structured any
}

// checkCallResult checks a tools/call result's shape: resultType complete,
// one text content item holding structuredContent as JSON.
func checkCallResult(t *testing.T, what string, r response) toolResult {
	t.Helper()
	var body struct {
		ResultType string `json:"resultType"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           *bool           `json:"isError"`
	}
	mustOK(t, what, r, &body)
	if body.ResultType != "complete" {
		t.Errorf("%s: resultType %q, want complete", what, body.ResultType)
	}
	if body.IsError == nil {
		t.Fatalf("%s: result has no isError: %.200s", what, r.Result)
	}
	structured := decode(t, body.StructuredContent)
	if len(body.Content) != 1 || body.Content[0].Type != "text" {
		t.Fatalf("%s: content %+v, want one text item", what, body.Content)
	}
	if text := decode(t, json.RawMessage(body.Content[0].Text)); !reflect.DeepEqual(text, structured) {
		t.Errorf("%s: content text %.200q is not structuredContent %.200s", what, body.Content[0].Text, body.StructuredContent)
	}
	return toolResult{isError: *body.IsError, structured: structured}
}

func (c *client) call(tool, args string) toolResult {
	c.p.t.Helper()
	r := c.request("tools/call", map[string]any{"name": tool, "arguments": json.RawMessage(args)})
	return checkCallResult(c.p.t, tool+" "+args, r)
}

func decode(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decoding %.200s: %v", raw, err)
	}
	return v
}

func sqlArgs(sql string) string {
	b, _ := json.Marshal(map[string]string{"sql": sql})
	return string(b)
}

// wantResult checks a successful call's structuredContent against want.
func wantResult(t *testing.T, what string, r toolResult, want string) {
	t.Helper()
	if r.isError {
		t.Fatalf("%s: isError true: %v", what, r.structured)
	}
	if w := decode(t, json.RawMessage(want)); !reflect.DeepEqual(r.structured, w) {
		got, _ := json.Marshal(r.structured)
		t.Errorf("%s:\n got %s\nwant %s", what, got, want)
	}
}

// wantClass checks a failed call's class.
func wantClass(t *testing.T, what string, r toolResult, class string) {
	t.Helper()
	m, _ := r.structured.(map[string]any)
	e, _ := m["error"].(map[string]any)
	if !r.isError || e == nil {
		t.Fatalf("%s: got %v (isError %v), want class %s", what, r.structured, r.isError, class)
	}
	if e["class"] != class {
		t.Errorf("%s: class %v (%v), want %s", what, e["class"], e["message"], class)
	}
}

// ---------------------------------------------------------------------------
// Log lines on stderr: one per call, naming the tool, the outcome (a class
// or ok) and the milliseconds. Their format beyond that is unspecified, so
// a line is checked by its word tokens and for a digit.

type logWant struct{ tool, outcome string }

var wordRE = regexp.MustCompile(`[A-Za-z_]+`)
var digitRE = regexp.MustCompile(`[0-9]`)

func logLines(stderr string) []string {
	s := strings.TrimRight(stderr, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// matchLog reports whether line names tool and outcome and holds a number.
func matchLog(line string, w logWant) bool {
	words := map[string]bool{}
	for _, tok := range wordRE.FindAllString(line, -1) {
		words[tok] = true
	}
	return words[w.tool] && words[w.outcome] && digitRE.MatchString(line)
}

// checkLogs matches stderr's lines one to one against want, in any order.
// With exact, stderr may hold no other line.
func checkLogs(t *testing.T, stderr string, want []logWant, exact bool) {
	t.Helper()
	lines := logLines(stderr)
	if exact && len(lines) != len(want) {
		t.Errorf("stderr holds %d lines, want one per call (%d):\n%s", len(lines), len(want), stderr)
	}
	used := make([]bool, len(lines))
	for _, w := range want {
		found := false
		for i, l := range lines {
			if !used[i] && matchLog(l, w) {
				used[i], found = true, true
				break
			}
		}
		if !found {
			t.Errorf("stderr has no log line for %s with outcome %s and its milliseconds:\n%s", w.tool, w.outcome, stderr)
		}
	}
}

// ---------------------------------------------------------------------------
// Data directories

// snapshot reads every file and directory under dir.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			out[rel+"/"] = ""
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[rel] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameSnapshot(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	for k, w := range want {
		g, ok := got[k]
		if !ok {
			t.Errorf("%s: %q is gone", what, k)
		} else if g != w {
			t.Errorf("%s: %q changed (%d bytes, was %d)", what, k, len(g), len(w))
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s: %q is new", what, k)
		}
	}
}

// schema is the data of the end-to-end tests: every kind, a NULL in each
// column kind, a hash and a B+ tree index, two tables created out of name
// order.
const schema = `CREATE TABLE zeta (k TEXT, flag BOOLEAN);
CREATE TABLE alpha (id INTEGER, name TEXT, ok BOOLEAN);
INSERT INTO alpha VALUES (1, 'one', TRUE), (2, NULL, FALSE), (3, 'three', NULL);
INSERT INTO zeta VALUES ('z', NULL);
CREATE INDEX alpha_id ON alpha (id) USING HASH;
CREATE INDEX alpha_name ON alpha (name) USING BTREE;
`

const (
	wantList     = `{"tables":[{"name":"alpha","columns":["id","name","ok"],"rows":3},{"name":"zeta","columns":["k","flag"],"rows":1}]}`
	wantDescribe = `{"name":"alpha","columns":[{"name":"id","type":"INT"},{"name":"name","type":"TEXT"},{"name":"ok","type":"BOOL"}],` +
		`"indexes":[{"name":"alpha_id","column":"id","method":"hash"},{"name":"alpha_name","column":"name","method":"btree"}],"rows":3}`
	pointQuery   = "SELECT id, name, ok FROM alpha WHERE id = 2;"
	wantPoint    = `{"kind":"rows","columns":["id","name","ok"],"rows":[[2,null,false]],"row_count":1,"truncated":false}`
	orderedQuery = "SELECT name, id FROM alpha ORDER BY id DESC;"
	wantOrdered  = `{"kind":"rows","columns":["name","id"],"rows":[["three",3],[null,2],["one",1]],"row_count":3,"truncated":false}`
	planQuery    = ".plan SELECT * FROM alpha WHERE id = 2;"
)

// lusqlDir is a data directory written by `lusql -data` with schema.
func lusqlDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	runLusql(t, dir, schema)
	return dir
}

// refEngine is an in-memory engine holding schema.
func refEngine(t *testing.T) *engine.Engine {
	t.Helper()
	e := engine.New()
	mustRun(t, e, schema)
	return e
}

func mustRun(t *testing.T, e *engine.Engine, script string) {
	t.Helper()
	for i, r := range e.Execute(script) {
		if r.Err != nil {
			t.Fatalf("setup statement %d: %v", i, r.Err)
		}
	}
}

// wantPlan is the `.plan` result the reference engine gives.
func wantPlan(t *testing.T) string {
	t.Helper()
	rs := refEngine(t).Execute(planQuery)
	if len(rs) != 1 || rs[0].Err != nil || len(rs[0].Plan) == 0 {
		t.Fatalf("reference .plan: %+v", rs)
	}
	b, _ := json.Marshal(map[string]any{"kind": "plan", "plan": rs[0].Plan})
	return string(b)
}

// engineDir writes a data directory with engine.Open, runs script on it and
// Closes it.
func engineDir(t *testing.T, script string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	e, err := engine.Open(dir, engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	mustRun(t, e, script)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

// values is "(0), (1), …" for n rows.
func values(n int, row func(i int) string) string {
	vals := make([]string, n)
	for i := range vals {
		vals[i] = "(" + row(i) + ")"
	}
	return strings.Join(vals, ", ")
}

// crossSchema holds t and three 300-row tables whose three-way cross join
// reads 27 million rows: far past every timeout the tests use.
func crossSchema() string {
	all := values(300, func(i int) string { return fmt.Sprint(i) })
	return "CREATE TABLE t (id INTEGER, name TEXT); INSERT INTO t VALUES (1, 'a'), (2, 'b');" +
		"CREATE TABLE a (x INTEGER); CREATE TABLE b (x INTEGER); CREATE TABLE c (x INTEGER);" +
		"INSERT INTO a VALUES " + all + "; INSERT INTO b VALUES " + all + "; INSERT INTO c VALUES " + all + ";"
}

// crossJoin returns no row but reads every row of the three-way join.
const crossJoin = "SELECT * FROM a JOIN b ON 1 = 1 JOIN c ON 1 = 1 WHERE a.x = -1;"

// ---------------------------------------------------------------------------
// Acceptance 1: both protocol versions, exact results, exit 0 within 1 s.

func TestClientsBothVersions(t *testing.T) {
	plan := wantPlan(t)
	for _, legacy := range []bool{false, true} {
		name := "modern " + modernVersion
		if legacy {
			name = "legacy " + legacyVersion
		}
		t.Run(name, func(t *testing.T) {
			dir := lusqlDir(t)
			p := startMCP(t, "-data", dir)
			c := newClient(t, p, legacy)

			var list struct {
				Tools []struct {
					Name        string `json:"name"`
					Annotations struct {
						ReadOnlyHint bool `json:"readOnlyHint"`
					} `json:"annotations"`
				} `json:"tools"`
			}
			mustOK(t, "tools/list", c.request("tools/list", nil), &list)
			names := map[string]bool{}
			for _, tl := range list.Tools {
				names[tl.Name] = true
				if !tl.Annotations.ReadOnlyHint {
					t.Errorf("tool %s: readOnlyHint false", tl.Name)
				}
			}
			if len(list.Tools) != 3 || !names["list_tables"] || !names["describe_table"] || !names["query"] {
				t.Errorf("tools/list names %v, want list_tables, describe_table and query", names)
			}

			wantResult(t, "list_tables", c.call("list_tables", `{}`), wantList)
			wantResult(t, "describe_table", c.call("describe_table", `{"table":"alpha"}`), wantDescribe)
			wantResult(t, "point query", c.call("query", sqlArgs(pointQuery)), wantPoint)
			wantResult(t, "ordered query", c.call("query", sqlArgs(orderedQuery)), wantOrdered)
			wantResult(t, ".plan", c.call("query", sqlArgs(planQuery)), plan)
			wantClass(t, "describe missing", c.call("describe_table", `{"table":"nope"}`), "bind")

			rest, stderr := p.finish(time.Second)
			if len(rest) != 0 {
				t.Errorf("%d responses after the last request", len(rest))
			}
			checkLogs(t, stderr, []logWant{
				{"list_tables", "ok"}, {"describe_table", "ok"},
				{"query", "ok"}, {"query", "ok"}, {"query", "ok"},
				{"describe_table", "bind"},
			}, true)
		})
	}
}

// Acceptance 1, EOF: with no request at all, EOF on stdin exits 0 at once
// with nothing on stdout.
func TestEOFAtStartExitsZero(t *testing.T) {
	p := startMCP(t, "-data", lusqlDir(t))
	rest, stderr := p.finish(time.Second)
	if len(rest) != 0 {
		t.Errorf("%d responses with no request", len(rest))
	}
	checkLogs(t, stderr, nil, true)
}

// ---------------------------------------------------------------------------
// Acceptance 2: flags.

const discoverLine = `{"jsonrpc":"2.0","id":1,"method":"server/discover"}` + "\n"

func TestUsageErrors(t *testing.T) {
	d := filepath.Join(t.TempDir(), "data")
	cases := [][]string{
		{},
		{"-timeout", "1s"},
		{"-data"},
		{"-nope"},
		{"-data", d, "-nope"},
		{"-data", d, "-verbose", "1"},
		{"-data", d, "-timeout", "50ms"},
		{"-data", d, "-timeout", "99ms"},
		{"-data", d, "-timeout", "60001ms"},
		{"-data", d, "-timeout", "61s"},
		{"-data", d, "-timeout", "0"},
		{"-data", d, "-timeout", "-1s"},
		{"-data", d, "-timeout", "soon"},
		{"-data", d, "-max-rows", "0"},
		{"-data", d, "-max-rows", "100001"},
		{"-data", d, "-max-rows", "-1"},
		{"-data", d, "-max-rows", "x"},
		{"-data", d, "-max-bytes", "1023"},
		{"-data", d, "-max-bytes", "16777217"},
		{"-data", d, "-max-bytes", "0"},
		{"-data", d, "extra"},
		{"-data", d, "-max-rows", "10", "extra", "more"},
	}
	for _, args := range cases {
		r := runMCP(t, discoverLine, args...)
		if r.code != 2 {
			t.Errorf("args %q: exit %d, want 2 (stderr %q)", args, r.code, r.stderr)
		}
		if strings.TrimSpace(r.stderr) == "" {
			t.Errorf("args %q: stderr empty, want usage", args)
		}
		if r.stdout != "" {
			t.Errorf("args %q: stdout %q, want nothing", args, r.stdout)
		}
	}
	if _, err := os.Stat(d); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a refused start touched -data: stat %v", err)
	}
}

// Values at the limits are accepted: the binary serves and exits 0 at EOF.
// -data names a directory that doesn't exist: it isn't checked at start.
func TestFlagsAccepted(t *testing.T) {
	d := filepath.Join(t.TempDir(), "not-yet")
	cases := [][]string{
		{"-data", d},
		{"-data", d, "-timeout", "100ms"},
		{"-data", d, "-timeout", "60s"},
		{"-data", d, "-max-rows", "1"},
		{"-data", d, "-max-rows", "100000"},
		{"-data", d, "-max-bytes", "1024"},
		{"-data", d, "-max-bytes", "16777216"},
		{"-timeout", "100ms", "-max-rows", "100000", "-max-bytes", "1024", "-data", d},
	}
	for _, args := range cases {
		r := runMCP(t, discoverLine, args...)
		if r.code != 0 {
			t.Errorf("args %q: exit %d, want 0 (stderr %q)", args, r.code, r.stderr)
			continue
		}
		lines := strings.SplitAfter(r.stdout, "\n")
		if len(lines) != 2 || lines[1] != "" {
			t.Errorf("args %q: stdout %q, want one response line", args, r.stdout)
			continue
		}
		resp := parseResponse(t, []byte(lines[0]))
		var disc struct {
			SupportedVersions []string `json:"supportedVersions"`
		}
		mustOK(t, fmt.Sprintf("args %q: discover", args), resp, &disc)
		if !reflect.DeepEqual(disc.SupportedVersions, []string{modernVersion}) {
			t.Errorf("args %q: supportedVersions %v", args, disc.SupportedVersions)
		}
	}
	if _, err := os.Stat(d); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("starting the binary created -data: stat %v", err)
	}
}

// The limit flags reach the tools: -max-rows caps the rows (default 1000),
// -max-bytes the encoded rows (default 1048576).
func TestRowLimitFlags(t *testing.T) {
	dir := engineDir(t, "CREATE TABLE n (x INTEGER); INSERT INTO n VALUES "+
		values(1001, func(i int) string { return fmt.Sprint(i) })+";")
	q := sqlArgs("SELECT x FROM n;")
	for _, c := range []struct {
		args      []string
		rows      int
		truncated bool
	}{
		{nil, 1000, true},
		{[]string{"-max-rows", "1"}, 1, true},
		{[]string{"-max-rows", "1000"}, 1000, true},
		{[]string{"-max-rows", "1001"}, 1001, false},
		{[]string{"-max-rows", "100000"}, 1001, false},
	} {
		p := startMCP(t, append([]string{"-data", dir}, c.args...)...)
		cl := newClient(t, p, false)
		r := cl.call("query", q)
		wantRowCount(t, fmt.Sprintf("args %q", c.args), r, c.rows, c.truncated)
		p.finish(5 * time.Second)
	}
}

func TestByteLimitFlags(t *testing.T) {
	// Each row encodes as ["xxx…"]: its text plus 4 bytes.
	small := engineDir(t, "CREATE TABLE s (v TEXT); INSERT INTO s VALUES "+
		values(2, func(int) string { return "'" + strings.Repeat("x", 600) + "'" })+";")
	big := engineDir(t, "CREATE TABLE s (v TEXT); INSERT INTO s VALUES "+
		values(600, func(int) string { return "'" + strings.Repeat("y", 2000) + "'" })+";")
	q := sqlArgs("SELECT v FROM s;")
	for _, c := range []struct {
		dir       string
		args      []string
		rows      int
		truncated bool
	}{
		{small, nil, 2, false},
		{small, []string{"-max-bytes", "1024"}, 1, true},
		{small, []string{"-max-bytes", "1208"}, 2, false},
		{small, []string{"-max-bytes", "1207"}, 1, true},
		// 523 × 2004 = 1048092 ≤ 1048576 < 524 × 2004.
		{big, nil, 523, true},
		{big, []string{"-max-bytes", "16777216"}, 600, false},
	} {
		p := startMCP(t, append([]string{"-data", c.dir}, c.args...)...)
		cl := newClient(t, p, false)
		r := cl.call("query", q)
		wantRowCount(t, fmt.Sprintf("args %q", c.args), r, c.rows, c.truncated)
		p.finish(5 * time.Second)
	}
}

func wantRowCount(t *testing.T, what string, r toolResult, rows int, truncated bool) {
	t.Helper()
	if r.isError {
		t.Fatalf("%s: isError: %v", what, r.structured)
	}
	m, _ := r.structured.(map[string]any)
	got, _ := m["rows"].([]any)
	if len(got) != rows || m["row_count"] != float64(rows) || m["truncated"] != truncated {
		t.Errorf("%s: %d rows, row_count %v, truncated %v; want %d rows, truncated %v",
			what, len(got), m["row_count"], m["truncated"], rows, truncated)
	}
}

// -timeout's default is 5 s: a call running past it gets class timeout,
// not sooner.
func TestDefaultTimeout(t *testing.T) {
	dir := engineDir(t, crossSchema())
	p := startMCP(t, "-data", dir)
	c := newClient(t, p, false)
	start := time.Now()
	wantClass(t, "cross join", c.call("query", sqlArgs(crossJoin)), "timeout")
	if el := time.Since(start); el < 4900*time.Millisecond || el > 15*time.Second {
		t.Errorf("timeout after %v, want about 5s", el)
	}
	_, stderr := p.finish(5 * time.Second)
	checkLogs(t, stderr, []logWant{{"query", "timeout"}}, true)
}

// ---------------------------------------------------------------------------
// Acceptance 3: the lock is held only during a call; DIR is never written.

func TestLockOnlyDuringCall(t *testing.T) {
	dir := lusqlDir(t)
	before := snapshot(t, dir)
	p := startMCP(t, "-data", dir)
	c := newClient(t, p, false)
	wantResult(t, "list_tables", c.call("list_tables", `{}`), wantList)
	wantResult(t, "query", c.call("query", sqlArgs(pointQuery)), wantPoint)
	sameSnapshot(t, "after two calls", snapshot(t, dir), before)

	// lusql opens DIR while the binary keeps running.
	sel := "SELECT name FROM alpha WHERE id = 1;\n"
	var want strings.Builder
	if err := cli.Run(refEngine(t), strings.NewReader(sel), &want, false); err != nil {
		t.Fatal(err)
	}
	if got := runLusql(t, dir, sel); got != want.String() {
		t.Errorf("lusql -data while lusql-mcp runs: stdout %q, want %q", got, want.String())
	}

	after := snapshot(t, dir)
	wantResult(t, "describe after lusql", c.call("describe_table", `{"table":"alpha"}`), wantDescribe)
	sameSnapshot(t, "after a call following lusql", snapshot(t, dir), after)
	_, stderr := p.finish(time.Second)
	checkLogs(t, stderr, []logWant{{"list_tables", "ok"}, {"query", "ok"}, {"describe_table", "ok"}}, true)
	sameSnapshot(t, "after lusql-mcp exited", snapshot(t, dir), after)
}

// ---------------------------------------------------------------------------
// Acceptance 4: while lusql holds DIR, calls get class locked.

func TestLockedWhileLusqlRuns(t *testing.T) {
	dir := lusqlDir(t)
	p := startMCP(t, "-data", dir)
	c := newClient(t, p, false)

	holder := exec.Command(lusqlBin, "-data", dir, "-i")
	hin, err := holder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	hout, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var herr lockedBuffer
	holder.Stderr = &herr
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	holderDone := false
	t.Cleanup(func() {
		if !holderDone {
			_ = holder.Process.Kill()
			_ = holder.Wait()
		}
	})
	// It answers one statement, so it has opened DIR.
	if _, err := io.WriteString(hin, "SELECT name FROM alpha WHERE id = 1;\n"); err != nil {
		t.Fatal(err)
	}
	readUntil(t, hout, "one", "lusql> ")

	wantClass(t, "query while locked", c.call("query", sqlArgs(pointQuery)), "locked")
	wantClass(t, "list_tables while locked", c.call("list_tables", `{}`), "locked")
	wantClass(t, "describe_table while locked", c.call("describe_table", `{"table":"alpha"}`), "locked")

	if err := hin.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(hout); err != nil {
		t.Fatal(err)
	}
	if code := exitCode(t, holder.Wait()); code != 0 {
		t.Fatalf("lusql exit %d (stderr %q)", code, herr.String())
	}
	holderDone = true

	wantResult(t, "query after lusql exited", c.call("query", sqlArgs(pointQuery)), wantPoint)
	_, stderr := p.finish(time.Second)
	checkLogs(t, stderr, []logWant{
		{"query", "locked"}, {"list_tables", "locked"}, {"describe_table", "locked"}, {"query", "ok"},
	}, true)
}

// readUntil reads r until what it read holds first and then ends in last.
func readUntil(t *testing.T, r io.Reader, first, last string) {
	t.Helper()
	got := make(chan error, 1)
	var b []byte
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			b = append(b, buf[:n]...)
			s := string(b)
			if i := strings.Index(s, first); i >= 0 && strings.HasSuffix(s[i:], last) {
				got <- nil
				return
			}
			if err != nil {
				got <- err
				return
			}
		}
	}()
	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("lusql output %q: %v", b, err)
		}
	case <-time.After(replyWait):
		t.Fatalf("lusql did not answer its first statement")
	}
}

// ---------------------------------------------------------------------------
// Acceptance 5: a committed statement in wal → needs_recovery, DIR untouched.

func TestNeedsRecovery(t *testing.T) {
	dir := engineDir(t, "CREATE TABLE t (id INTEGER); INSERT INTO t VALUES (1);")
	stop := errors.New("stopped at dml-committed")
	e, err := engine.Open(dir, engine.Options{Hook: func(point string) error {
		if point == "dml-committed" {
			return stop
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	e.Execute("INSERT INTO t VALUES (2);")
	if e.Stopped() == nil {
		t.Fatal("the hook did not stop the engine")
	}
	if err := e.Close(); err != nil {
		t.Fatalf("Close after a stop: %v", err)
	}
	if n, err := wal.Committed(filepath.Join(dir, "wal")); err != nil || n != 1 {
		t.Fatalf("wal.Committed = %d, %v; want 1 committed statement", n, err)
	}
	before := snapshot(t, dir)

	p := startMCP(t, "-data", dir)
	c := newClient(t, p, false)
	q := sqlArgs("SELECT id FROM t ORDER BY id;")
	wantClass(t, "query", c.call("query", q), "needs_recovery")
	wantClass(t, "list_tables", c.call("list_tables", `{}`), "needs_recovery")
	sameSnapshot(t, "after refused calls", snapshot(t, dir), before)

	runLusql(t, dir, "")
	wantResult(t, "query after recovery", c.call("query", q),
		`{"kind":"rows","columns":["id"],"rows":[[1],[2]],"row_count":2,"truncated":false}`)
	_, stderr := p.finish(time.Second)
	checkLogs(t, stderr, []logWant{{"query", "needs_recovery"}, {"list_tables", "needs_recovery"}, {"query", "ok"}}, true)
}

// The binary doesn't check -data at start: a missing directory is
// needs_recovery per call (and stays missing), and once lusql has created
// it the same call succeeds.
func TestDataCreatedLater(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "later")
	p := startMCP(t, "-data", dir)
	c := newClient(t, p, false)
	wantClass(t, "list_tables on a missing dir", c.call("list_tables", `{}`), "needs_recovery")
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a call created -data: stat %v", err)
	}
	runLusql(t, dir, schema)
	wantResult(t, "list_tables once created", c.call("list_tables", `{}`), wantList)
	_, stderr := p.finish(time.Second)
	checkLogs(t, stderr, []logWant{{"list_tables", "needs_recovery"}, {"list_tables", "ok"}}, true)
}

// ---------------------------------------------------------------------------
// Acceptance 6 and 8: hostile input in one session.

func TestHostileSession(t *testing.T) {
	dir := engineDir(t, crossSchema())
	before := snapshot(t, dir)
	p := startMCP(t, "-data", dir, "-timeout", "200ms")
	c := newClient(t, p, false)
	ping := func(what string) {
		t.Helper()
		mustOK(t, "ping after "+what, c.request("ping", nil), nil)
	}

	first := c.call("list_tables", `{}`)
	if first.isError {
		t.Fatalf("list_tables: %v", first.structured)
	}

	p.write("{\"jsonrpc\": \"2.0\", \"id\": 900, \"method\": \n")
	r := p.next(replyWait)
	wantRPCError(t, "invalid JSON", r, -32700)
	wantID(t, "invalid JSON", r, "null")
	ping("invalid JSON")

	pad := strings.Repeat("a", 2<<20)
	p.write(`{"jsonrpc":"2.0","id":901,"method":"ping","params":{"_meta":{"` + metaKey + `":"` + modernVersion + `"}},"pad":"` + pad + "\"}\n")
	r = p.next(replyWait)
	wantRPCError(t, "2 MiB line", r, -32600)
	wantID(t, "2 MiB line", r, "null")
	ping("2 MiB line")

	p.write(`[{"jsonrpc":"2.0","id":902,"method":"ping","params":{"_meta":{"` + metaKey + `":"` + modernVersion + `"}}}]` + "\n")
	r = p.next(replyWait)
	wantRPCError(t, "batch", r, -32600)
	wantID(t, "batch", r, "null")
	ping("batch")

	wantRPCError(t, "unknown method", c.request("tables/drop", nil), -32601)
	wantRPCError(t, "unknown tool", c.request("tools/call",
		map[string]any{"name": "drop_table", "arguments": map[string]any{"table": "t"}}), -32602)

	wantClass(t, "two statements", c.call("query", sqlArgs("SELECT * FROM t; DROP TABLE t")), "not_allowed")
	wantClass(t, "sql a number", c.call("query", `{"sql": 5}`), "invalid_arguments")
	start := time.Now()
	wantClass(t, "cross join", c.call("query", sqlArgs(crossJoin)), "timeout")
	if el := time.Since(start); el > 5*time.Second {
		t.Errorf("the timeout came after %v with -timeout 200ms", el)
	}

	last := c.call("list_tables", `{}`)
	if !reflect.DeepEqual(last.structured, first.structured) || last.isError {
		t.Errorf("list_tables at the end %v, want it unchanged %v", last.structured, first.structured)
	}
	wantResult(t, "t unchanged", c.call("query", sqlArgs("SELECT id, name FROM t ORDER BY id;")),
		`{"kind":"rows","columns":["id","name"],"rows":[[1,"a"],[2,"b"]],"row_count":2,"truncated":false}`)
	rest, stderr := p.finish(5 * time.Second)
	if len(rest) != 0 {
		t.Errorf("%d responses after the last request", len(rest))
	}
	sameSnapshot(t, "after the session", snapshot(t, dir), before)
	checkLogs(t, stderr, []logWant{
		{"list_tables", "ok"}, {"query", "not_allowed"}, {"query", "invalid_arguments"},
		{"query", "timeout"}, {"list_tables", "ok"}, {"query", "ok"},
	}, false)
	// Every call that reached a tool has its line; none of the protocol
	// errors names a known tool.
	counts := map[string]int{}
	for _, l := range logLines(stderr) {
		for _, tool := range []string{"list_tables", "describe_table", "query"} {
			if matchLog(l, logWant{tool, tool}) {
				counts[tool]++
			}
		}
	}
	if counts["list_tables"] != 2 || counts["query"] != 4 || counts["describe_table"] != 0 {
		t.Errorf("log lines per tool %v, want list_tables 2, query 4:\n%s", counts, stderr)
	}
}

// ---------------------------------------------------------------------------
// Acceptance 7 and 8: notifications/cancelled.

func TestCancelledCall(t *testing.T) {
	dir := engineDir(t, crossSchema())
	p := startMCP(t, "-data", dir)
	c := newClient(t, p, false)
	id := c.sendRequest("tools/call", map[string]any{"name": "query", "arguments": json.RawMessage(sqlArgs(crossJoin))})
	time.Sleep(100 * time.Millisecond) // the cross join is running
	p.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled",
		"params": map[string]any{"requestId": id, "reason": "test"}})

	start := time.Now()
	next := c.sendRequest("tools/call", map[string]any{"name": "list_tables", "arguments": map[string]any{}})
	r := p.next(time.Second)
	if el := time.Since(start); el > time.Second {
		t.Errorf("the call after the cancel was answered after %v, want within 1s", el)
	}
	wantID(t, "call after the cancel", r, fmt.Sprint(next))
	wantResult(t, "list_tables after the cancel", checkCallResult(t, "list_tables", r),
		`{"tables":[{"name":"a","columns":["x"],"rows":300},{"name":"b","columns":["x"],"rows":300},`+
			`{"name":"c","columns":["x"],"rows":300},{"name":"t","columns":["id","name"],"rows":2}]}`)
	wantResult(t, "query after the cancel", c.call("query", sqlArgs("SELECT name FROM t WHERE id = 2;")),
		`{"kind":"rows","columns":["name"],"rows":[["b"]],"row_count":1,"truncated":false}`)

	rest, stderr := p.finish(time.Second)
	for _, line := range p.seen {
		if parseResponse(t, line).ID != nil && string(parseResponse(t, line).ID) == fmt.Sprint(id) {
			t.Errorf("a response came for the cancelled call: %.200q", line)
		}
	}
	if len(rest) != 0 {
		t.Errorf("%d responses after the last request", len(rest))
	}
	checkLogs(t, stderr, []logWant{{"query", "cancelled"}, {"list_tables", "ok"}, {"query", "ok"}}, true)
}
