package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lusql/internal/mcp"
)

// AC6: a *ToolError, a plain error, or a value.
func TestToolOutcomes(t *testing.T) {
	value := map[string]any{
		"a": 1,
		"b": "x",
		"c": []any{true, nil, 2.5},
		"d": map[string]any{"e": []any{}},
	}
	s := start(t, baseConfig(
		tool("value", func(context.Context, json.RawMessage) (any, error) { return value, nil }),
		tool("struct", func(context.Context, json.RawMessage) (any, error) {
			return struct {
				Rows  [][]any `json:"rows"`
				Count int     `json:"row_count"`
			}{Rows: [][]any{{1, "a"}, {nil, false}}, Count: 2}, nil
		}),
		tool("toolerr", func(context.Context, json.RawMessage) (any, error) {
			return nil, &mcp.ToolError{Class: "bind", Message: "no such table: t"}
		}),
		tool("toolerr-with-value", func(context.Context, json.RawMessage) (any, error) {
			return map[string]any{"ignored": true}, &mcp.ToolError{Class: "not_allowed", Message: "only SELECT"}
		}),
		tool("plain", func(context.Context, json.RawMessage) (any, error) {
			return nil, errors.New("disk on fire")
		}),
	))

	got := toolValue(t, s.roundTrip(callReq(1, "value", map[string]any{})), 1)
	jsonEqAny(t, got, value)

	got = toolValue(t, s.roundTrip(callReq(2, "struct", map[string]any{})), 2)
	jsonEqAny(t, got, map[string]any{"rows": []any{[]any{1, "a"}, []any{nil, false}}, "row_count": 2})

	class, msg := toolFailure(t, s.roundTrip(callReq(3, "toolerr", map[string]any{})), 3)
	if class != "bind" || msg != "no such table: t" {
		t.Fatalf("ToolError result: class %q message %q", class, msg)
	}

	class, msg = toolFailure(t, s.roundTrip(callReq(4, "toolerr-with-value", nil)), 4)
	if class != "not_allowed" || msg != "only SELECT" {
		t.Fatalf("ToolError result: class %q message %q", class, msg)
	}

	class, _ = toolFailure(t, s.roundTrip(callReq(5, "plain", map[string]any{})), 5)
	if class != "internal" {
		t.Fatalf("plain error: class %q, want internal", class)
	}
}

// Notes: a Call gets the arguments, `{}` if absent.
func TestToolArguments(t *testing.T) {
	got := make(chan json.RawMessage, 4)
	s := start(t, baseConfig(tool("args", func(_ context.Context, args json.RawMessage) (any, error) {
		got <- append(json.RawMessage(nil), args...)
		return map[string]any{}, nil
	})))
	toolValue(t, s.roundTrip(callReq(1, "args", nil)), 1)
	a := <-got
	v, ok := decode(t, a).(map[string]any)
	if !ok || len(v) != 0 {
		t.Fatalf("absent arguments: tool got %q, want {}", a)
	}
	want := map[string]any{"sql": "SELECT a FROM t", "n": 3, "nested": map[string]any{"x": []any{1, "two"}}}
	toolValue(t, s.roundTrip(callReq(2, "args", want)), 2)
	jsonEq(t, "arguments", <-got, want)
}

// AC7: a tool that ignores its context and sleeps past Timeout gets class
// timeout, and no second response.
func TestTimeoutToolIgnoresContext(t *testing.T) {
	cfg := baseConfig(tool("sleepy", func(context.Context, json.RawMessage) (any, error) {
		time.Sleep(400 * time.Millisecond)
		return map[string]any{"late": true}, nil
	}))
	cfg.Timeout = 100 * time.Millisecond
	s := start(t, cfg)
	s.send(callReq(1, "sleepy", nil))
	class, _ := toolFailure(t, s.next(), 1)
	if class != "timeout" {
		t.Fatalf("class %q, want timeout", class)
	}
	s.none(600 * time.Millisecond)
	expectResult(t, s.roundTrip(ping(2)), 2, map[string]any{})
}

// AC7: a tool that returns a value just after its deadline is still a
// timeout.
func TestTimeoutValueAfterDeadline(t *testing.T) {
	cfg := baseConfig(tool("late", func(ctx context.Context, _ json.RawMessage) (any, error) {
		<-ctx.Done()
		return map[string]any{"late": true}, nil
	}))
	cfg.Timeout = 100 * time.Millisecond
	s := start(t, cfg)
	class, _ := toolFailure(t, s.roundTrip(callReq(1, "late", nil)), 1)
	if class != "timeout" {
		t.Fatalf("class %q, want timeout", class)
	}
}

// AC7: a tool that honours its context is answered within Timeout + 200 ms,
// and its context carries the deadline.
func TestTimeoutToolHonoursContext(t *testing.T) {
	const timeout = 300 * time.Millisecond
	deadline := make(chan time.Duration, 1)
	cfg := baseConfig(tool("waits", func(ctx context.Context, _ json.RawMessage) (any, error) {
		d, ok := ctx.Deadline()
		if !ok {
			deadline <- -1
		} else {
			deadline <- time.Until(d)
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}))
	cfg.Timeout = timeout
	s := start(t, cfg)
	begin := time.Now()
	s.send(callReq(1, "waits", nil))
	r := s.next()
	elapsed := time.Since(begin)
	class, _ := toolFailure(t, r, 1)
	if class != "timeout" {
		t.Fatalf("class %q, want timeout", class)
	}
	if elapsed > timeout+200*time.Millisecond {
		t.Fatalf("answered after %v, want within %v", elapsed, timeout+200*time.Millisecond)
	}
	if elapsed < timeout-50*time.Millisecond {
		t.Fatalf("answered after %v, before the %v timeout", elapsed, timeout)
	}
	if d := <-deadline; d <= 0 || d > timeout {
		t.Fatalf("tool's context deadline in %v, want within (0, %v]", d, timeout)
	}
}

// Zero Config limits mean the defaults: a 5 s timeout.
func TestDefaultTimeout(t *testing.T) {
	deadline := make(chan time.Duration, 1)
	cfg := baseConfig(tool("dl", func(ctx context.Context, _ json.RawMessage) (any, error) {
		d, ok := ctx.Deadline()
		if !ok {
			deadline <- -1
		} else {
			deadline <- time.Until(d)
		}
		return map[string]any{}, nil
	}))
	cfg.Timeout = 0
	s := start(t, cfg)
	toolValue(t, s.roundTrip(callReq(1, "dl", nil)), 1)
	if d := <-deadline; d < 4*time.Second || d > 5*time.Second {
		t.Fatalf("default timeout: deadline in %v, want about 5s", d)
	}
}

// AC8: notifications/cancelled for an in-flight call cancels its context
// and suppresses its response; other calls are answered.
func TestCancelInFlight(t *testing.T) {
	for _, id := range []any{1, "req-1"} {
		t.Run(fmt.Sprint(id), func(t *testing.T) {
			g := newGate()
			s := start(t, baseConfig(g.tool(), echo()))
			s.send(callReq(id, "block", map[string]any{"k": "a"}))
			g.waitStarted(t, "a")
			s.send(cancelNote(id))
			g.waitCtxErr(t, "a:"+context.Canceled.Error())

			jsonEqAny(t, toolValue(t, s.roundTrip(callReq(2, "echo", map[string]any{"k": "b"})), 2), map[string]any{"k": "b"})
			s.none(300 * time.Millisecond)
			if err := s.eof(wait); err != nil {
				t.Fatalf("Serve = %v, want nil", err)
			}
			s.none(50 * time.Millisecond)
		})
	}
}

// AC8: a cancelled call that ignores its context and returns a value later
// still gets no response.
func TestCancelledToolIgnoringContext(t *testing.T) {
	started := make(chan struct{}, 1)
	s := start(t, baseConfig(tool("stubborn", func(context.Context, json.RawMessage) (any, error) {
		started <- struct{}{}
		time.Sleep(200 * time.Millisecond)
		return map[string]any{"done": true}, nil
	})))
	s.send(callReq(1, "stubborn", nil))
	<-started
	s.send(cancelNote(1))
	s.none(600 * time.Millisecond)
	expectResult(t, s.roundTrip(ping(2)), 2, map[string]any{})
}

// Notes: the reader registers each tools/call before reading the next line,
// so a cancel right behind its call always finds it.
func TestCancelRightBehindCall(t *testing.T) {
	g := newGate()
	cfg := baseConfig(g.tool())
	cfg.MaxInFlight = 100
	s := start(t, cfg)
	for i := 0; i < 20; i++ {
		k := fmt.Sprintf("c%d", i)
		s.send(callReq(i, "block", map[string]any{"k": k}), cancelNote(i))
		g.waitCtxErr(t, k+":"+context.Canceled.Error())
	}
	expectResult(t, s.roundTrip(ping("after")), "after", map[string]any{})
	s.none(200 * time.Millisecond)
}

// AC8: cancelling an unknown or finished id does nothing.
func TestCancelUnknownOrFinished(t *testing.T) {
	g := newGate()
	s := start(t, baseConfig(g.tool(), echo()))
	toolValue(t, s.roundTrip(callReq(5, "echo", map[string]any{})), 5)

	s.send(callReq(7, "block", map[string]any{"k": "live"}))
	g.waitStarted(t, "live")

	s.send(cancelNote(5), cancelNote(99), cancelNote("7"), cancelNote("nope"))
	s.none(200 * time.Millisecond)
	select {
	case e := <-g.ctxErr:
		t.Fatalf("an unrelated cancel reached the live call: %s", e)
	default:
	}
	g.open("live")
	jsonEqAny(t, toolValue(t, s.next(), 7), map[string]any{"k": "live"})
	expectResult(t, s.roundTrip(ping(8)), 8, map[string]any{})
}

// AC9: with MaxInFlight calls running, one more is busy at once; after one
// finishes, a new call runs.
func TestBusy(t *testing.T) {
	g := newGate()
	cfg := baseConfig(g.tool(), echo())
	cfg.MaxInFlight = 2
	s := start(t, cfg)

	s.send(callReq(1, "block", map[string]any{"k": "a"}))
	g.waitStarted(t, "a")
	s.send(callReq(2, "block", map[string]any{"k": "b"}))
	g.waitStarted(t, "b")

	begin := time.Now()
	s.send(callReq(3, "block", map[string]any{"k": "c"}))
	class, _ := toolFailure(t, s.next(), 3)
	if class != "busy" {
		t.Fatalf("class %q, want busy", class)
	}
	if d := time.Since(begin); d > time.Second {
		t.Fatalf("busy answered after %v, want at once", d)
	}
	class, _ = toolFailure(t, s.roundTrip(callReq(4, "echo", map[string]any{})), 4)
	if class != "busy" {
		t.Fatalf("class %q, want busy", class)
	}
	// Params are checked before busy.
	expectRPCError(t, s.roundTrip(callReq(5, "missing", nil)), 5, -32602)
	// Other requests are still answered.
	expectResult(t, s.roundTrip(ping(6)), 6, map[string]any{})
	select {
	case k := <-g.started:
		t.Fatalf("a busy call ran: %q", k)
	default:
	}

	g.open("a")
	jsonEqAny(t, toolValue(t, s.next(), 1), map[string]any{"k": "a"})
	time.Sleep(50 * time.Millisecond)

	s.send(callReq(7, "block", map[string]any{"k": "d"}))
	g.waitStarted(t, "d")
	class, _ = toolFailure(t, s.roundTrip(callReq(8, "echo", map[string]any{})), 8)
	if class != "busy" {
		t.Fatalf("class %q, want busy", class)
	}
	g.open("b")
	g.open("d")
	got := map[string]bool{}
	for i := 0; i < 2; i++ {
		got[s.next().idKey()] = true
	}
	if !got["2"] || !got["7"] {
		t.Fatalf("want answers to 2 and 7, got %v", got)
	}
}

// A call that ended in an error also frees its slot.
func TestBusySlotFreedByFailure(t *testing.T) {
	cfg := baseConfig(tool("fail", func(context.Context, json.RawMessage) (any, error) {
		return nil, errors.New("boom")
	}), echo())
	cfg.MaxInFlight = 1
	s := start(t, cfg)
	for i := 0; i < 3; i++ {
		class, _ := toolFailure(t, s.roundTrip(callReq(i, "fail", nil)), i)
		if class != "internal" {
			t.Fatalf("class %q, want internal", class)
		}
		time.Sleep(50 * time.Millisecond)
	}
	toolValue(t, s.roundTrip(callReq(10, "echo", map[string]any{})), 10)
}

// Zero Config limits mean the defaults: 4 calls in flight.
func TestDefaultMaxInFlight(t *testing.T) {
	g := newGate()
	cfg := baseConfig(g.tool())
	cfg.MaxInFlight = 0
	s := start(t, cfg)
	for i := 0; i < 4; i++ {
		k := fmt.Sprintf("k%d", i)
		s.send(callReq(i, "block", map[string]any{"k": k}))
		g.waitStarted(t, k)
	}
	class, _ := toolFailure(t, s.roundTrip(callReq(4, "block", map[string]any{"k": "k4"})), 4)
	if class != "busy" {
		t.Fatalf("class %q, want busy", class)
	}
	for i := 0; i < 4; i++ {
		g.open(fmt.Sprintf("k%d", i))
	}
	got := map[string]bool{}
	for i := 0; i < 4; i++ {
		got[s.next().idKey()] = true
	}
	if len(got) != 4 {
		t.Fatalf("want 4 distinct answers, got %v", got)
	}
}

// swapStd replaces os.Stdout and os.Stderr with pipes and returns a function
// that restores them and returns what was written to each.
func swapStd(t *testing.T) func() (string, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	ro, wo, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	re, we, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var bo, be bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); io.Copy(&bo, ro) }()
	go func() { defer wg.Done(); io.Copy(&be, re) }()
	os.Stdout, os.Stderr = wo, we
	return func() (string, string) {
		os.Stdout, os.Stderr = oldOut, oldErr
		wo.Close()
		we.Close()
		wg.Wait()
		return bo.String(), be.String()
	}
}

// AC10: hostile text in results and errors still gives one valid JSON object
// per line and nothing else; logs go only to Config.Log.
func TestOutputHygiene(t *testing.T) {
	nasty := "line1\nline2\r\n\"quoted\" \\ back\ttab \x00\x01\x1f\x7f bad:\xff\xfe\xc3 end  "
	g := newGate()
	var logBuf syncBuffer
	cfg := baseConfig(
		tool("nasty-value", func(context.Context, json.RawMessage) (any, error) {
			return map[string]any{"text": nasty, nasty: []any{nasty}}, nil
		}),
		tool("nasty-toolerr", func(context.Context, json.RawMessage) (any, error) {
			return nil, &mcp.ToolError{Class: "exec", Message: nasty}
		}),
		tool("nasty-plain", func(context.Context, json.RawMessage) (any, error) {
			return nil, errors.New(nasty)
		}),
		g.tool(),
		echo(),
	)
	cfg.Log = &logBuf
	cfg.MaxLine = 4096
	restore := swapStd(t)
	s := start(t, cfg)

	s.send(
		callReq(1, "nasty-value", nil),
		callReq(2, "nasty-toolerr", nil),
		callReq(3, "nasty-plain", nil),
		callReq(4, nasty, nil),
		rpc(5, nasty, withMeta(modern, nil)),
		rpc(6, "tools/list", withMeta(nasty, nil)),
		"{\"bad",
		strings.ReplaceAll(nasty, "\n", ""),
		callReq(7, "echo", map[string]any{"k": nasty}),
	)
	// A call cancelled and one timed out, which a server may log.
	s.send(callReq(8, "block", map[string]any{"k": "x"}))
	g.waitStarted(t, "x")
	s.send(cancelNote(8))
	g.waitCtxErr(t, "x:"+context.Canceled.Error())
	s.send(ping(9))
	time.Sleep(200 * time.Millisecond)
	err := s.eof(wait)
	stdout, stderr := restore()
	if err != nil {
		t.Fatalf("Serve = %v, want nil", err)
	}

	lines, rest := s.out.snapshot()
	if len(rest) != 0 {
		t.Fatalf("output ends with bytes that are not a full line: %q", rest)
	}
	byID := map[string]reply{}
	for _, l := range lines {
		r := parseReply(t, l) // one valid JSON-RPC object, valid UTF-8
		byID[r.idKey()] = r
	}
	// Lines: 1-7, 9 and two line errors (id null). 8 was cancelled.
	if len(lines) != 10 {
		t.Fatalf("got %d output lines, want 10:\n%s", len(lines), bytes.Join(lines, []byte("\n")))
	}
	if _, ok := byID["8"]; ok {
		t.Fatalf("cancelled call 8 got a response")
	}

	v := toolValue(t, byID["1"], 1).(map[string]any)
	if text, _ := v["text"].(string); text != toValidUTF8(nasty) {
		t.Fatalf("value text %q, want %q", text, toValidUTF8(nasty))
	}
	if _, msg := toolFailure(t, byID["2"], 2); msg != toValidUTF8(nasty) {
		t.Fatalf("ToolError message %q, want %q", msg, toValidUTF8(nasty))
	}
	if class, _ := toolFailure(t, byID["3"], 3); class != "internal" {
		t.Fatalf("class %q, want internal", class)
	}
	expectRPCError(t, byID["4"], 4, -32602)
	expectRPCError(t, byID["5"], 5, -32601)
	expectRPCError(t, byID["6"], 6, -32022)
	jsonEqAny(t, toolValue(t, byID["7"], 7), map[string]any{"k": toValidUTF8(nasty)})
	expectResult(t, byID["9"], 9, map[string]any{})

	if stdout != "" || stderr != "" {
		t.Fatalf("Serve wrote outside out and Config.Log:\nstdout %q\nstderr %q", stdout, stderr)
	}
}

// toValidUTF8 is what encoding/json makes of a string: each invalid byte
// becomes U+FFFD.
func toValidUTF8(s string) string {
	b, _ := json.Marshal(s)
	var out string
	json.Unmarshal(b, &out)
	return out
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// AC11: EOF with two calls in flight: Serve cancels them, writes their
// results or nothing, and returns nil.
func TestEOFCancelsInFlight(t *testing.T) {
	g := newGate()
	s := start(t, baseConfig(g.tool()))
	s.send(callReq(1, "block", map[string]any{"k": "a"}))
	s.send(callReq("two", "block", map[string]any{"k": "b"}))
	// Calls run concurrently, so either may start first (unspecified:
	// order of concurrent calls); require only that both started.
	started := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case k := <-g.started:
			started[k] = true
		case <-time.After(wait):
			t.Fatalf("only %v started within %v, want a and b", started, wait)
		}
	}
	if !started["a"] || !started["b"] {
		t.Fatalf("started %v, want a and b", started)
	}
	if err := s.eof(wait); err != nil {
		t.Fatalf("Serve = %v, want nil", err)
	}
	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case e := <-g.ctxErr:
			seen[e] = true
		default:
			t.Fatalf("Serve returned before call %d saw its context cancelled", i)
		}
	}
	if !seen["a:"+context.Canceled.Error()] || !seen["b:"+context.Canceled.Error()] {
		t.Fatalf("contexts at EOF: %v, want both cancelled", seen)
	}
	lines, rest := s.out.snapshot()
	if len(rest) != 0 {
		t.Fatalf("partial line at EOF: %q", rest)
	}
	count := map[string]int{}
	for _, l := range lines {
		r := parseReply(t, l)
		count[r.idKey()]++
		switch r.idKey() {
		case "1":
			toolResult(t, r, 1)
		case `"two"`:
			toolResult(t, r, "two")
		default:
			t.Fatalf("unexpected line: %s", l)
		}
	}
	for id, n := range count {
		if n > 1 {
			t.Fatalf("id %s answered %d times", id, n)
		}
	}
}

// Notes: at EOF Serve waits for in-flight calls before returning.
func TestEOFWaitsForCalls(t *testing.T) {
	var finished atomic.Int32
	started := make(chan struct{}, 2)
	s := start(t, baseConfig(tool("slow", func(context.Context, json.RawMessage) (any, error) {
		started <- struct{}{}
		time.Sleep(300 * time.Millisecond)
		finished.Add(1)
		return map[string]any{}, nil
	})))
	s.send(callReq(1, "slow", nil), callReq(2, "slow", nil))
	<-started
	<-started
	if err := s.eof(wait); err != nil {
		t.Fatalf("Serve = %v, want nil", err)
	}
	if n := finished.Load(); n != 2 {
		t.Fatalf("Serve returned with %d of 2 calls finished", n)
	}
}

// AC11: cancelling ctx makes Serve return even though in never ends.
func TestContextCancelReturns(t *testing.T) {
	s := start(t, baseConfig(echo()))
	expectResult(t, s.roundTrip(ping(1)), 1, map[string]any{})
	s.cancel()
	s.waitServe(2 * time.Second)
}

// AC12: 50 concurrent calls, each answered once with its own id.
func TestFiftyConcurrentCalls(t *testing.T) {
	const n = 50
	var running atomic.Int32
	all := make(chan struct{})
	var once sync.Once
	cfg := baseConfig(tool("count", func(ctx context.Context, args json.RawMessage) (any, error) {
		if running.Add(1) == n {
			once.Do(func() { close(all) })
		}
		select {
		case <-all:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		var a map[string]any
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, err
		}
		return a, nil
	}))
	cfg.MaxInFlight = n
	s := start(t, cfg)

	var lines []string
	for i := 0; i < n; i++ {
		var id any = i
		if i%2 == 1 {
			id = fmt.Sprintf("id-%d", i)
		}
		lines = append(lines, callReq(id, "count", map[string]any{"id": id}))
	}
	s.send(lines...)

	seen := map[string]int{}
	for i := 0; i < n; i++ {
		r := s.next()
		key := r.idKey()
		seen[key]++
		v := toolValue(t, r, decode(t, r.fields["id"]))
		got, _ := json.Marshal(v.(map[string]any)["id"])
		if string(got) != key {
			t.Fatalf("response with id %s carries the result of %s", key, got)
		}
	}
	if len(seen) != n {
		t.Fatalf("got %d distinct ids, want %d: %v", len(seen), n, seen)
	}
	for k, c := range seen {
		if c != 1 {
			t.Fatalf("id %s answered %d times", k, c)
		}
	}
	s.none(100 * time.Millisecond)
}

// failingOut fails every Write while fail is set, and otherwise passes lines
// on to a sink. Each failed Write is reported on failed.
type failingOut struct {
	fail   atomic.Bool
	failed chan struct{}
	sink   *sink
}

func (f *failingOut) Write(p []byte) (int, error) {
	if f.fail.Load() {
		f.failed <- struct{}{}
		return 0, errors.New("out is broken")
	}
	return f.sink.Write(p)
}

// waitLogLine waits until Config.Log holds at least n complete, non-empty
// lines.
func waitLogLine(t *testing.T, log *syncBuffer, n int) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for {
		log.mu.Lock()
		text := log.b.String()
		log.mu.Unlock()
		parts := bytes.Split([]byte(text), []byte("\n"))
		count := 0
		for _, l := range parts[:len(parts)-1] {
			if len(bytes.TrimSpace(l)) > 0 {
				count++
			}
		}
		if count >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("Config.Log holds %d lines, want at least %d: %q", count, n, text)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// AC10: when writing a response to out fails, Serve writes a line to
// Config.Log and goes on reading requests.
func TestFailedWriteIsLogged(t *testing.T) {
	var logBuf syncBuffer
	out := &failingOut{failed: make(chan struct{}, 16), sink: newSink()}
	out.fail.Store(true)
	cfg := baseConfig(echo())
	cfg.Log = &logBuf

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw := io.Pipe()
	defer pr.Close()
	done := make(chan error, 1)
	go func() { done <- mcp.Serve(ctx, pr, out, cfg) }()
	send := func(line string) {
		t.Helper()
		errc := make(chan error, 1)
		go func() { _, err := pw.Write([]byte(line + "\n")); errc <- err }()
		select {
		case err := <-errc:
			if err != nil {
				t.Fatalf("write to server: %v", err)
			}
		case <-time.After(wait):
			t.Fatalf("server stopped reading input")
		}
	}
	waitFailed := func() {
		t.Helper()
		select {
		case <-out.failed:
		case <-time.After(wait):
			t.Fatalf("Serve did not try to write a response")
		}
	}

	// A response from the reader (ping), then one from a tool call.
	send(ping(1))
	waitFailed()
	waitLogLine(t, &logBuf, 1)
	send(callReq(2, "echo", map[string]any{"k": "v"}))
	waitFailed()
	waitLogLine(t, &logBuf, 2)

	// out works again: Serve is still reading and answers normally.
	out.fail.Store(false)
	send(ping(3))
	select {
	case l := <-out.sink.lines:
		expectResult(t, parseReply(t, l), 3, map[string]any{})
	case <-time.After(wait):
		t.Fatalf("no response after out recovered")
	}
	send(callReq(4, "echo", map[string]any{"k": "w"}))
	select {
	case l := <-out.sink.lines:
		jsonEqAny(t, toolValue(t, parseReply(t, l), 4), map[string]any{"k": "w"})
	case <-time.After(wait):
		t.Fatalf("no tool response after out recovered")
	}

	pw.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve = %v, want nil", err)
		}
	case <-time.After(wait):
		t.Fatalf("Serve did not return at EOF")
	}
}
