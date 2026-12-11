package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// Config configures Serve. Zero limits mean the defaults: a 5 s Timeout per
// call, MaxLine 1 MiB per request line, MaxInFlight 4 calls. A nil Log
// discards log text.
type Config struct {
	Name, Version string
	Tools         []Tool
	Timeout       time.Duration
	MaxLine       int
	MaxInFlight   int
	Log           io.Writer
}

const (
	defaultTimeout     = 5 * time.Second
	defaultMaxLine     = 1 << 20
	defaultMaxInFlight = 4
	readBufferSize     = 64 << 10
)

// call is one tools/call in flight.
type call struct {
	cancel context.CancelFunc
}

type server struct {
	cfg   Config
	tools map[string]Tool
	out   io.Writer
	log   io.Writer
	base  context.Context // cancelled at EOF or when Serve's ctx is done

	writeMu sync.Mutex // one response (or log line) at a time

	mu     sync.Mutex
	calls  map[string]*call // in flight, by raw request id
	closed bool             // Serve is returning: no new calls
	wg     sync.WaitGroup

	initialized bool // only the reader touches it
}

// Serve reads newline-delimited JSON-RPC requests from in and writes one
// response line per request to out. At EOF on in it cancels the calls in
// flight, waits for them and returns nil. When ctx is done it does the same
// and returns ctx's error, without waiting for in.
func Serve(ctx context.Context, in io.Reader, out io.Writer, cfg Config) error {
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.MaxLine <= 0 {
		cfg.MaxLine = defaultMaxLine
	}
	if cfg.MaxInFlight <= 0 {
		cfg.MaxInFlight = defaultMaxInFlight
	}
	log := cfg.Log
	if log == nil {
		log = io.Discard
	}
	base, cancelAll := context.WithCancel(ctx)
	defer cancelAll()
	s := &server{
		cfg:   cfg,
		tools: make(map[string]Tool, len(cfg.Tools)),
		out:   out,
		log:   log,
		base:  base,
		calls: map[string]*call{},
	}
	for _, t := range cfg.Tools {
		s.tools[t.Name] = t
	}

	// The reader runs on its own, so a done ctx can end Serve while a Read
	// is blocked.
	readDone := make(chan error, 1)
	go func() { readDone <- s.read(in) }()
	var err error
	select {
	case err = <-readDone:
	case <-ctx.Done():
		err = ctx.Err()
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	cancelAll()
	s.wg.Wait()
	return err
}

// read handles each line of in until EOF.
func (s *server) read(in io.Reader) error {
	r := bufio.NewReaderSize(in, readBufferSize)
	for {
		line, tooLong, err := readLine(r, s.cfg.MaxLine)
		if s.base.Err() != nil {
			return nil
		}
		switch {
		case err == nil:
			s.handleLine(line, tooLong)
		case errors.Is(err, io.EOF):
			// A last line with no "\n" is still a request.
			if len(line) > 0 || tooLong {
				s.handleLine(line, tooLong)
			}
			return nil
		default:
			return fmt.Errorf("mcp: reading requests: %w", err)
		}
	}
}

// readLine reads one line without its "\n". A line longer than max bytes is
// read to its end and discarded, and reported as tooLong. err is nil when
// the line ended in "\n".
func readLine(r *bufio.Reader, max int) (line []byte, tooLong bool, err error) {
	for {
		chunk, err := r.ReadSlice('\n')
		n := len(chunk)
		if err == nil {
			n-- // the "\n"
		}
		if !tooLong {
			if len(line)+n > max {
				tooLong = true
				line = nil
			} else {
				line = append(line, chunk[:n]...)
			}
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, tooLong, err
		}
	}
}

// handleLine answers one line. Checks run in order: the line, the version,
// the method, the params, then busy.
func (s *server) handleLine(line []byte, tooLong bool) {
	null := json.RawMessage(nullID)
	if tooLong {
		s.sendError(null, codeInvalidRequest, "request line too long", nil)
		return
	}
	if !json.Valid(line) {
		s.sendError(null, codeParseError, "parse error", nil)
		return
	}
	var req request
	trimmed := bytes.TrimLeft(line, " \t\r\n")
	if trimmed[0] != '{' {
		s.sendError(null, codeInvalidRequest, "invalid request: not a JSON object", nil)
		return
	}
	if err := json.Unmarshal(line, &req); err != nil {
		s.sendError(null, codeInvalidRequest, "invalid request: "+err.Error(), nil)
		return
	}
	if req.ID == nil {
		s.handleNotification(req)
		return
	}
	s.handleRequest(req)
}

// handleNotification acts on a notification; none gets a response.
func (s *server) handleNotification(req request) {
	if req.Method != methodCancelled {
		return
	}
	var p cancelParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.calls[string(p.RequestID)]; ok {
		c.cancel()
	}
}

func (s *server) handleRequest(req request) {
	v, named := requestedVersion(req.Params)
	if named && v != versionModern {
		s.sendError(req.ID, codeUnsupportedVersion, "unsupported protocol version",
			versionErrorData{Supported: []string{versionModern}, Requested: v})
		return
	}
	if !named && !s.initialized && req.Method != methodDiscover && req.Method != methodInitialize {
		s.sendError(req.ID, codeInvalidRequest, "invalid request: no protocol version and no initialize", nil)
		return
	}
	switch req.Method {
	case methodDiscover:
		s.sendResult(req.ID, discoverResult{
			ResultType:        resultComplete,
			SupportedVersions: []string{versionModern},
			TTLMs:             0,
			CacheScope:        cachePrivate,
			Meta:              map[string]serverInfo{metaServerInfoKey: s.info()},
		})
	case methodInitialize:
		s.initialized = true
		s.sendResult(req.ID, initializeResult{ProtocolVersion: versionLegacy, ServerInfo: s.info()})
	case methodPing:
		s.sendResult(req.ID, struct{}{})
	case methodToolsList:
		s.sendResult(req.ID, s.toolsList())
	case methodToolsCall:
		s.startCall(req)
	default:
		s.sendError(req.ID, codeMethodNotFound, "method not found: "+req.Method, nil)
	}
}

func (s *server) info() serverInfo {
	return serverInfo{Name: s.cfg.Name, Version: s.cfg.Version}
}

func (s *server) toolsList() toolsListResult {
	tools := make([]listedTool, 0, len(s.cfg.Tools))
	for _, t := range s.cfg.Tools {
		tools = append(tools, listedTool{
			Name:         t.Name,
			Title:        t.Title,
			Description:  t.Description,
			InputSchema:  t.InputSchema,
			OutputSchema: t.OutputSchema,
			Annotations:  toolAnnotations{ReadOnlyHint: true},
		})
	}
	return toolsListResult{ResultType: resultComplete, Tools: tools, TTLMs: 0, CacheScope: cachePrivate}
}

// startCall checks a tools/call's params, then registers it as in flight
// (or answers busy) before the reader reads the next line, so a
// notifications/cancelled behind it always finds it.
func (s *server) startCall(req request) {
	var p callParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		s.sendError(req.ID, codeInvalidParams, "invalid params: "+err.Error(), nil)
		return
	}
	t, ok := s.tools[p.Name]
	if !ok {
		s.sendError(req.ID, codeInvalidParams, "invalid params: unknown tool "+p.Name, nil)
		return
	}
	args := p.Arguments
	if args == nil {
		args = json.RawMessage(emptyArguments)
	}
	if args[0] != '{' {
		s.sendError(req.ID, codeInvalidParams, "invalid params: arguments is not an object", nil)
		return
	}

	key := string(req.ID)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if len(s.calls) >= s.cfg.MaxInFlight {
		s.mu.Unlock()
		s.sendResult(req.ID, failure(classBusy, fmt.Sprintf("too many calls in flight (at most %d)", s.cfg.MaxInFlight)))
		return
	}
	ctx, cancel := context.WithTimeout(s.base, s.cfg.Timeout)
	c := &call{cancel: cancel}
	s.calls[key] = c
	s.wg.Add(1)
	s.mu.Unlock()
	go s.run(ctx, c, key, req.ID, t, args)
}

// run runs one call and answers it, unless it was cancelled.
func (s *server) run(ctx context.Context, c *call, key string, id json.RawMessage, t Tool, args json.RawMessage) {
	defer s.wg.Done()
	v, err := t.Call(ctx, args)
	s.mu.Lock()
	if s.calls[key] == c {
		delete(s.calls, key)
	}
	s.mu.Unlock()
	ctxErr := ctx.Err()
	c.cancel()
	switch {
	case ctxErr == nil:
		s.sendResult(id, callResult(v, err))
	case errors.Is(ctxErr, context.Canceled):
		// Cancelled by the client, or by Serve at EOF: no response.
	case errors.Is(ctxErr, context.DeadlineExceeded):
		s.sendResult(id, failure(classTimeout, fmt.Sprintf("tool call timed out after %v", s.cfg.Timeout)))
	default:
		s.sendResult(id, failure(classInternal, "unexpected context error: "+ctxErr.Error()))
	}
}

func (s *server) sendResult(id json.RawMessage, result any) {
	s.send(response{JSONRPC: jsonrpcVersion, ID: id, Result: result})
}

func (s *server) sendError(id json.RawMessage, code errCode, message string, data any) {
	s.send(response{JSONRPC: jsonrpcVersion, ID: id, Error: &rpcError{Code: code, Message: message, Data: data}})
}

// send writes one response as one line, whole, under the write mutex. A
// failed write is logged and otherwise ignored.
func (s *server) send(resp response) {
	b, err := json.Marshal(resp)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err != nil {
		fmt.Fprintf(s.log, "mcp: encoding a response: %v\n", err)
		return
	}
	if _, err := s.out.Write(append(b, '\n')); err != nil {
		fmt.Fprintf(s.log, "mcp: writing a response: %v\n", err)
	}
}
