package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// Protocol versions (D-50).
const (
	versionModern = "2026-07-28"
	versionLegacy = "2025-11-25"
	metaVersion   = "io.modelcontextprotocol/protocolVersion"
	metaServer    = "io.modelcontextprotocol/serverInfo"
)

// Methods the server knows.
const (
	methodDiscover    = "server/discover"
	methodInitialize  = "initialize"
	methodPing        = "ping"
	methodToolsList   = "tools/list"
	methodToolsCall   = "tools/call"
	methodCancelled   = "notifications/cancelled"
	resultComplete    = "complete"
	cacheScopePrivate = "private"
)

// errCode is a JSON-RPC error code.
type errCode int

const (
	codeParseError     errCode = -32700
	codeInvalidRequest errCode = -32600
	codeMethodNotFound errCode = -32601
	codeInvalidParams  errCode = -32602
	codeBadVersion     errCode = -32022
)

// nullID is the id of an answer to a line that is not a request.
var nullID = json.RawMessage("null")

type rpcError struct {
	Code    errCode `json:"code"`
	Message string  `json:"message"`
	Data    any     `json:"data,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type versionData struct {
	Supported []string `json:"supported"`
	Requested any      `json:"requested"`
}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type capabilities struct {
	Tools struct{} `json:"tools"`
}

type discoverResult struct {
	ResultType        string                `json:"resultType"`
	SupportedVersions []string              `json:"supportedVersions"`
	Capabilities      capabilities          `json:"capabilities"`
	TTLMs             int                   `json:"ttlMs"`
	CacheScope        string                `json:"cacheScope"`
	Meta              map[string]serverInfo `json:"_meta"`
}

type initializeResult struct {
	ProtocolVersion string       `json:"protocolVersion"`
	Capabilities    capabilities `json:"capabilities"`
	ServerInfo      serverInfo   `json:"serverInfo"`
}

type annotations struct {
	ReadOnlyHint bool `json:"readOnlyHint"`
}

type listedTool struct {
	Name         string          `json:"name"`
	Title        string          `json:"title"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema"`
	Annotations  annotations     `json:"annotations"`
}

type toolsListResult struct {
	ResultType string       `json:"resultType"`
	Tools      []listedTool `json:"tools"`
	TTLMs      int          `json:"ttlMs"`
	CacheScope string       `json:"cacheScope"`
}

// message is one decoded line: its members, kept raw.
type message map[string]json.RawMessage

// decodeLine parses a line that fits MaxLine. A nil error code means msg is
// a JSON object.
func decodeLine(line []byte) (message, *rpcError) {
	var m message
	if err := json.Unmarshal(line, &m); err != nil {
		var se *json.SyntaxError
		if errors.As(err, &se) {
			return nil, &rpcError{Code: codeParseError, Message: "parse error: " + err.Error()}
		}
		return nil, &rpcError{Code: codeInvalidRequest, Message: "invalid request: not a JSON object"}
	}
	if m == nil {
		return nil, &rpcError{Code: codeInvalidRequest, Message: "invalid request: not a JSON object"}
	}
	return m, nil
}

// canonical re-encodes a JSON value compactly, with numbers kept as written
// and invalid UTF-8 replaced, so it can be echoed and used as a map key.
func canonical(raw json.RawMessage) json.RawMessage {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	// raw is a member of a line json.Unmarshal accepted, so it decodes, and
	// what it decodes to marshals.
	_ = d.Decode(&v)
	b, _ := json.Marshal(v)
	return b
}

// stringMember returns m[key] if it is a JSON string.
func stringMember(m map[string]json.RawMessage, key string) (string, bool) {
	raw, ok := m[key]
	if !ok {
		return "", false
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

// objectMember decodes m[key] as a JSON object; ok is false if it is absent
// or not an object.
func objectMember(m map[string]json.RawMessage, key string) (map[string]json.RawMessage, bool) {
	raw, ok := m[key]
	if !ok {
		return nil, false
	}
	return asObject(raw)
}

// asObject decodes raw as a JSON object.
func asObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var o map[string]json.RawMessage
	if json.Unmarshal(raw, &o) != nil || o == nil {
		return nil, false
	}
	return o, true
}

// requestVersion finds params._meta[metaVersion]. present is false if any
// part of the path is missing; otherwise version is its decoded value.
func requestVersion(m message) (version any, present bool) {
	params, ok := objectMember(m, "params")
	if !ok {
		return nil, false
	}
	meta, ok := objectMember(params, "_meta")
	if !ok {
		return nil, false
	}
	raw, ok := meta[metaVersion]
	if !ok {
		return nil, false
	}
	var v any
	// raw decoded once already as part of the line.
	_ = json.Unmarshal(raw, &v)
	return v, true
}

// lineReader splits input into lines of at most max bytes (not counting the
// '\n'); a last line without '\n' counts too.
type lineReader struct {
	r   *bufio.Reader
	max int
}

func newLineReader(in io.Reader, max int) *lineReader {
	return &lineReader{r: bufio.NewReaderSize(in, 64*1024), max: max}
}

// next returns the next line. tooLong means it was over max bytes; its bytes
// were discarded up to the '\n'. At the end of input it returns io.EOF.
func (lr *lineReader) next() (line []byte, tooLong bool, err error) {
	seen := 0
	for {
		chunk, rerr := lr.r.ReadSlice('\n')
		data := chunk
		if rerr == nil {
			data = chunk[:len(chunk)-1]
		}
		seen += len(chunk)
		if !tooLong {
			if len(line)+len(data) > lr.max {
				tooLong = true
				line = nil
			} else {
				line = append(line, data...)
			}
		}
		switch {
		case rerr == nil:
			return line, tooLong, nil
		case errors.Is(rerr, bufio.ErrBufferFull):
			continue
		case errors.Is(rerr, io.EOF) && seen > 0:
			return line, tooLong, nil
		default:
			return nil, false, rerr
		}
	}
}
