// Package sqltools gives the MCP server lusql's three read-only tools
// (D-51): list_tables, describe_table and query. Each call checks its
// arguments strictly, opens the database through the open function it was
// given, runs, and Closes the engine before it returns, so the database is
// held only during a call.
//
// The query tool is the first of the two read-only layers (Phase 8): it
// accepts exactly one SELECT or `.plan SELECT`, checked with the parser
// before open is called. Its rows are capped by Limits.
package sqltools
