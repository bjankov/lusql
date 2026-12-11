// Package mcp serves the Model Context Protocol (D-50) over
// newline-delimited JSON-RPC 2.0: protocol 2026-07-28, where each request
// names its version in _meta, plus the legacy 2025-11-25 initialize
// handshake. It knows nothing about lusql; the tools it offers are values of
// type Tool, run under a timeout, cancellable, and limited in number.
package mcp
