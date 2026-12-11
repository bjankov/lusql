package mcp

import "encoding/json"

// Protocol versions and names.
const (
	versionModern = "2026-07-28" // named in each request's _meta
	versionLegacy = "2025-11-25" // reached only through initialize

	metaVersionKey    = "io.modelcontextprotocol/protocolVersion"
	metaServerInfoKey = "io.modelcontextprotocol/serverInfo"

	resultComplete = "complete"
	cachePrivate   = "private"
)

// Methods the server knows.
const (
	methodDiscover   = "server/discover"
	methodInitialize = "initialize"
	methodPing       = "ping"
	methodToolsList  = "tools/list"
	methodToolsCall  = "tools/call"
	methodCancelled  = "notifications/cancelled"
)

const (
	jsonrpcVersion = "2.0"
	nullID         = "null" // the id of an answer to a line that isn't a request
	emptyArguments = "{}"   // a tools/call's arguments when absent
)

// errCode is a JSON-RPC error code.
type errCode int

const (
	codeParseError         errCode = -32700
	codeInvalidRequest     errCode = -32600
	codeMethodNotFound     errCode = -32601
	codeInvalidParams      errCode = -32602
	codeUnsupportedVersion errCode = -32022
)

// request is one JSON-RPC request or notification. ID is nil for a
// notification (no id member) and the raw id otherwise.
type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    errCode `json:"code"`
	Message string  `json:"message"`
	Data    any     `json:"data,omitempty"`
}

// versionErrorData is the data of a -32022 error.
type versionErrorData struct {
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

type toolsListResult struct {
	ResultType string       `json:"resultType"`
	Tools      []listedTool `json:"tools"`
	TTLMs      int          `json:"ttlMs"`
	CacheScope string       `json:"cacheScope"`
}

type listedTool struct {
	Name         string          `json:"name"`
	Title        string          `json:"title"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema"`
	Annotations  toolAnnotations `json:"annotations"`
}

type toolAnnotations struct {
	ReadOnlyHint bool `json:"readOnlyHint"`
}

// callParams are the params of tools/call. Arguments is nil when absent.
type callParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// cancelParams are the params of notifications/cancelled.
type cancelParams struct {
	RequestID json.RawMessage `json:"requestId"`
}

type callResultBody struct {
	ResultType        string          `json:"resultType"`
	Content           []textContent   `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent"`
	IsError           bool            `json:"isError"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// requestedVersion returns the version a request names in
// params._meta["io.modelcontextprotocol/protocolVersion"], and whether it
// names one. Params that aren't an object, or a _meta that isn't one, name
// no version.
func requestedVersion(params json.RawMessage) (any, bool) {
	var p struct {
		Meta map[string]any `json:"_meta"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, false
	}
	v, ok := p.Meta[metaVersionKey]
	return v, ok
}
