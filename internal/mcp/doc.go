// Package mcp serves the Model Context Protocol over newline-delimited
// JSON-RPC 2.0 (D-50): protocol 2026-07-28 (server/discover and the version
// in each request's _meta) plus the legacy 2025-11-25 initialize handshake.
//
// The package knows nothing about lusql: the tools it serves are values of
// type Tool. Tool calls run concurrently under a timeout, can be cancelled
// by the client, and are limited in number; request lines are limited in
// size. Only protocol messages go to out; log text goes only to Config.Log.
package mcp
