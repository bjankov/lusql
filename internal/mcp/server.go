package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// Config configures Serve. Zero limits mean the defaults: Timeout 5 s,
// MaxLine 1 MiB, MaxInFlight 4. Log receives the server's log text; nil
// discards it.
type Config struct {
	Name, Version string
	Tools         []Tool
	Timeout       time.Duration
	MaxLine       int
	MaxInFlight   int
	Log           io.Writer
}

// call is one tools/call in flight.
type call struct {
	cancel context.CancelFunc
	// dropped means no response is written: the client cancelled the call,
	// or Serve is shutting down. Guarded by server.mu.
	dropped bool
}

type server struct {
	cfg         Config
	timeout     time.Duration
	maxLine     int
	maxInFlight int
	tools       map[string]Tool
	list        toolsListResult
	log         io.Writer
	logMu       sync.Mutex

	// base is the parent of every call's context. It is not cancelled by
	// Serve's ctx: shutdown cancels each call itself, after marking it
	// dropped.
	base context.Context

	// initialized is set by a successful initialize; only the reader uses it.
	initialized bool

	mu       sync.Mutex
	closed   bool
	running  int
	inflight map[string]*call
	wg       sync.WaitGroup

	outMu   sync.Mutex
	out     io.Writer
	stopped bool
}

// Serve answers requests read from in, one per line, writing one response
// per line to out, until in ends (it then returns nil) or ctx is cancelled
// (it returns ctx's error). Either way it first cancels the tool calls in
// flight, whose results are then not written, and waits for them.
func Serve(ctx context.Context, in io.Reader, out io.Writer, cfg Config) error {
	s := newServer(ctx, out, cfg)
	done := make(chan error, 1)
	go func() { done <- s.readLoop(ctx, in) }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		err = ctx.Err()
	}
	s.shutdown()
	return err
}

func newServer(ctx context.Context, out io.Writer, cfg Config) *server {
	s := &server{
		cfg:         cfg,
		timeout:     cfg.Timeout,
		maxLine:     cfg.MaxLine,
		maxInFlight: cfg.MaxInFlight,
		tools:       make(map[string]Tool, len(cfg.Tools)),
		log:         cfg.Log,
		base:        context.WithoutCancel(ctx),
		inflight:    map[string]*call{},
		out:         out,
	}
	if s.timeout <= 0 {
		s.timeout = defaultTimeout
	}
	if s.maxLine <= 0 {
		s.maxLine = defaultMaxLine
	}
	if s.maxInFlight <= 0 {
		s.maxInFlight = defaultMaxInFlight
	}
	if s.log == nil {
		s.log = io.Discard
	}
	s.list = toolsListResult{ResultType: resultComplete, Tools: []listedTool{}, CacheScope: cacheScopePrivate}
	for _, t := range cfg.Tools {
		s.tools[t.Name] = t
		s.list.Tools = append(s.list.Tools, listedTool{
			Name:         t.Name,
			Title:        t.Title,
			Description:  t.Description,
			InputSchema:  t.InputSchema,
			OutputSchema: t.OutputSchema,
			Annotations:  annotations{ReadOnlyHint: true},
		})
	}
	return s
}

// readLoop handles each line in turn until in ends or ctx is cancelled.
func (s *server) readLoop(ctx context.Context, in io.Reader) error {
	lr := newLineReader(in, s.maxLine)
	for ctx.Err() == nil {
		line, tooLong, err := lr.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("mcp: read input: %w", err)
		}
		if tooLong {
			s.writeError(nullID, &rpcError{Code: codeInvalidRequest, Message: fmt.Sprintf("invalid request: line over %d bytes", s.maxLine)})
			continue
		}
		s.handleLine(line)
	}
	return nil
}

// shutdown stops all output, cancels every call in flight and waits for
// them to return.
func (s *server) shutdown() {
	s.outMu.Lock()
	s.stopped = true
	s.outMu.Unlock()
	s.mu.Lock()
	s.closed = true
	for _, c := range s.inflight {
		c.dropped = true
		c.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// handleLine answers one line that fits MaxLine. Checks run in the order
// the step gives: the line, the version, the method, the params, busy.
func (s *server) handleLine(line []byte) {
	m, rerr := decodeLine(line)
	if rerr != nil {
		s.writeError(nullID, rerr)
		return
	}
	rawID, isRequest := m["id"]
	if !isRequest {
		s.handleNotification(m)
		return
	}
	id := canonical(rawID)
	method, ok := stringMember(m, "method")
	if !ok {
		s.writeError(id, &rpcError{Code: codeInvalidRequest, Message: "invalid request: method is not a string"})
		return
	}
	if rerr := s.checkVersion(m, method); rerr != nil {
		s.writeError(id, rerr)
		return
	}
	switch method {
	case methodDiscover:
		s.writeResult(id, discoverResult{
			ResultType:        resultComplete,
			SupportedVersions: []string{versionModern},
			CacheScope:        cacheScopePrivate,
			Meta:              map[string]serverInfo{metaServer: {Name: s.cfg.Name, Version: s.cfg.Version}},
		})
	case methodInitialize:
		s.initialized = true
		s.writeResult(id, initializeResult{
			ProtocolVersion: versionLegacy,
			ServerInfo:      serverInfo{Name: s.cfg.Name, Version: s.cfg.Version},
		})
	case methodPing:
		s.writeResult(id, struct{}{})
	case methodToolsList:
		s.writeResult(id, s.list)
	case methodToolsCall:
		s.handleCall(id, m)
	default:
		s.writeError(id, &rpcError{Code: codeMethodNotFound, Message: "method not found: " + method})
	}
}

// checkVersion applies the version rule: a version in _meta must be
// 2026-07-28; without one, a request is accepted only after initialize,
// except server/discover and initialize itself.
func (s *server) checkVersion(m message, method string) *rpcError {
	v, present := requestVersion(m)
	if present {
		if str, ok := v.(string); ok && str == versionModern {
			return nil
		}
		return &rpcError{
			Code:    codeBadVersion,
			Message: "unsupported protocol version",
			Data:    versionData{Supported: []string{versionModern}, Requested: v},
		}
	}
	if s.initialized || method == methodDiscover || method == methodInitialize {
		return nil
	}
	return &rpcError{Code: codeInvalidRequest, Message: "invalid request: no protocol version and no initialize"}
}

// handleNotification acts on notifications/cancelled; every other
// notification is ignored. No notification gets a response.
func (s *server) handleNotification(m message) {
	method, _ := stringMember(m, "method")
	if method != methodCancelled {
		return
	}
	params, ok := objectMember(m, "params")
	if !ok {
		return
	}
	rawID, ok := params["requestId"]
	if !ok {
		return
	}
	key := string(canonical(rawID))
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.inflight[key]; ok {
		c.dropped = true
		c.cancel()
	}
}

// handleCall checks a tools/call's params, then starts the call unless
// MaxInFlight calls are running. The call is registered before the reader
// reads the next line, so a cancel right behind it finds it.
func (s *server) handleCall(id json.RawMessage, m message) {
	tool, args, rerr := s.callParams(m)
	if rerr != nil {
		s.writeError(id, rerr)
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if s.running >= s.maxInFlight {
		s.mu.Unlock()
		s.writeResult(id, s.busyResult())
		return
	}
	ctx, cancel := context.WithTimeout(s.base, s.timeout)
	c := &call{cancel: cancel}
	key := string(id)
	s.inflight[key] = c
	s.running++
	s.wg.Add(1)
	s.mu.Unlock()
	go s.run(ctx, c, key, id, tool, args)
}

// callParams finds the tool and arguments of a tools/call.
func (s *server) callParams(m message) (Tool, json.RawMessage, *rpcError) {
	params, ok := objectMember(m, "params")
	if !ok {
		return Tool{}, nil, &rpcError{Code: codeInvalidParams, Message: "invalid params: params is not an object"}
	}
	name, ok := stringMember(params, "name")
	if !ok {
		return Tool{}, nil, &rpcError{Code: codeInvalidParams, Message: "invalid params: name is not a string"}
	}
	tool, ok := s.tools[name]
	if !ok {
		return Tool{}, nil, &rpcError{Code: codeInvalidParams, Message: "invalid params: unknown tool " + name}
	}
	args, ok := params["arguments"]
	if !ok {
		return tool, json.RawMessage("{}"), nil
	}
	if _, isObj := asObject(args); !isObj {
		return Tool{}, nil, &rpcError{Code: codeInvalidParams, Message: "invalid params: arguments is not an object"}
	}
	return tool, args, nil
}

// run runs one call and writes its result, unless it was dropped.
func (s *server) run(ctx context.Context, c *call, key string, id json.RawMessage, tool Tool, args json.RawMessage) {
	defer s.wg.Done()
	v, err := tool.Call(ctx, args)
	late := timedOut(ctx)
	s.mu.Lock()
	s.running--
	if s.inflight[key] == c {
		delete(s.inflight, key)
	}
	dropped := c.dropped
	s.mu.Unlock()
	c.cancel()
	if dropped {
		return
	}
	s.writeResult(id, s.outcome(tool.Name, v, err, late))
}

func (s *server) writeResult(id json.RawMessage, result any) {
	s.write(response{JSONRPC: "2.0", ID: id, Result: result})
}

func (s *server) writeError(id json.RawMessage, e *rpcError) {
	s.write(response{JSONRPC: "2.0", ID: id, Error: e})
}

// write sends one response as one line, whole, under outMu.
func (s *server) write(r response) {
	b, err := json.Marshal(r)
	if err != nil {
		s.logf("mcp: encode response: %v", err)
		return
	}
	b = append(b, '\n')
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.stopped {
		return
	}
	if _, err := s.out.Write(b); err != nil {
		s.logf("mcp: write response: %v", err)
	}
}

// logf writes one line of log text to Config.Log.
func (s *server) logf(format string, args ...any) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	fmt.Fprintf(s.log, format+"\n", args...)
}
