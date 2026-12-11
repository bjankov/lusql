package sqltools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"lusql/internal/catalog"
	"lusql/internal/dberr"
	"lusql/internal/engine"
	"lusql/internal/mcp"
	"lusql/internal/value"
)

// Limits caps a query result: at most MaxRows rows and at most MaxBytes of
// encoded rows, whichever comes first truncates it.
type Limits struct {
	MaxRows, MaxBytes int
}

// opener opens the database for one call.
type opener = func(ctx context.Context) (*engine.Engine, error)

// Argument size limits, in bytes (Phase 8 conventions).
const (
	maxTableName = 255
	maxSQL       = 65536
)

// Error classes this package gives (the Phase 8 classes).
const (
	classParse            = "parse"
	classBind             = "bind"
	classType             = "type"
	classExec             = "exec"
	classLocked           = "locked"
	classNeedsRecovery    = "needs_recovery"
	classNotAllowed       = "not_allowed"
	classInvalidArguments = "invalid_arguments"
)

// Tools returns list_tables, describe_table and query. Each call opens the
// database with open, and Closes the engine before it returns.
func Tools(open func(ctx context.Context) (*engine.Engine, error), lim Limits) []mcp.Tool {
	return []mcp.Tool{
		{
			Name:         "list_tables",
			Title:        "List tables",
			Description:  "Lists every table in the database, sorted by name, with its column names and row count.",
			InputSchema:  listTablesInput,
			OutputSchema: listTablesOutput,
			Call: func(ctx context.Context, args json.RawMessage) (any, error) {
				return listTables(ctx, open, args)
			},
		},
		{
			Name:         "describe_table",
			Title:        "Describe a table",
			Description:  "Describes one table: its columns and their types (INT, TEXT, BOOL), its indexes (hash or btree) and its row count.",
			InputSchema:  describeTableInput,
			OutputSchema: describeTableOutput,
			Call: func(ctx context.Context, args json.RawMessage) (any, error) {
				return describeTable(ctx, open, args)
			},
		},
		{
			Name:  "query",
			Title: "Run a read-only query",
			Description: "Runs exactly one SELECT statement, or `.plan SELECT …` to show its plan; the trailing `;` is optional. " +
				"Results are capped in rows and bytes; truncated is true when rows were dropped. Nothing else runs.",
			InputSchema:  queryInput,
			OutputSchema: queryOutput,
			Call: func(ctx context.Context, args json.RawMessage) (any, error) {
				return query(ctx, open, lim, args)
			},
		},
	}
}

// toolError returns a *mcp.ToolError of the given class.
func toolError(class, message string) error {
	return &mcp.ToolError{Class: class, Message: message}
}

// decodeArgs decodes a call's arguments strictly into dst: unknown fields
// and wrong types are invalid_arguments.
func decodeArgs(args json.RawMessage, dst any) error {
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return toolError(classInvalidArguments, err.Error())
	}
	return nil
}

// requiredString checks a decoded string argument: present (not missing,
// not null) and 1 to max bytes long.
func requiredString(field string, p *string, max int) (string, error) {
	if p == nil {
		return "", toolError(classInvalidArguments, fmt.Sprintf("missing required field %q", field))
	}
	if len(*p) < 1 || len(*p) > max {
		return "", toolError(classInvalidArguments, fmt.Sprintf("%q must be 1 to %d bytes, got %d", field, max, len(*p)))
	}
	return *p, nil
}

// withEngine checks ctx, opens the database, runs fn on it and Closes it.
func withEngine(ctx context.Context, open opener, fn func(e *engine.Engine) (any, error)) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e, err := open(ctx)
	if err != nil {
		return nil, openError(err)
	}
	defer e.Close()
	return fn(e)
}

// openError maps an error from open: OpenReadOnly's refusals become locked
// and needs_recovery, anything else goes by its D-46 kind.
func openError(err error) error {
	var ee *dberr.ExecError
	if errors.As(err, &ee) {
		if strings.HasPrefix(ee.Msg, "database is locked") {
			return toolError(classLocked, err.Error())
		}
		if strings.HasPrefix(ee.Msg, "needs recovery") {
			return toolError(classNeedsRecovery, err.Error())
		}
	}
	return classify(err)
}

// classify maps an engine error to its D-46 class. An error of no D-46 kind
// is returned as it is, and the server gives it class internal.
func classify(err error) error {
	var (
		pe *dberr.ParseError
		be *dberr.BindError
		te *dberr.TypeError
		ee *dberr.ExecError
	)
	switch {
	case errors.As(err, &pe):
		return toolError(classParse, err.Error())
	case errors.As(err, &be):
		return toolError(classBind, err.Error())
	case errors.As(err, &te):
		return toolError(classType, err.Error())
	case errors.As(err, &ee):
		return toolError(classExec, err.Error())
	default:
		return err
	}
}

type listTablesResult struct {
	Tables []tableSummary `json:"tables"`
}

type tableSummary struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
	Rows    int      `json:"rows"`
}

// listTables is list_tables: every table in Tables order.
func listTables(ctx context.Context, open opener, args json.RawMessage) (any, error) {
	var in struct{}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	return withEngine(ctx, open, func(e *engine.Engine) (any, error) {
		tables, err := e.Tables()
		if err != nil {
			return nil, classify(err)
		}
		out := listTablesResult{Tables: make([]tableSummary, 0, len(tables))}
		for _, t := range tables {
			n, err := e.RowCount(t.Name)
			if err != nil {
				return nil, classify(err)
			}
			cols := make([]string, len(t.Columns))
			for i, c := range t.Columns {
				cols[i] = c.Name
			}
			out.Tables = append(out.Tables, tableSummary{Name: t.Name, Columns: cols, Rows: n})
		}
		return out, nil
	})
}

type describeResult struct {
	Name    string       `json:"name"`
	Columns []columnInfo `json:"columns"`
	Indexes []indexInfo  `json:"indexes"`
	Rows    int          `json:"rows"`
}

type columnInfo struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type indexInfo struct {
	Name   string `json:"name"`
	Column string `json:"column"`
	Method string `json:"method"`
}

// describeTable is describe_table: one table's columns, indexes and rows.
func describeTable(ctx context.Context, open opener, args json.RawMessage) (any, error) {
	var in struct {
		Table *string `json:"table"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	name, err := requiredString("table", in.Table, maxTableName)
	if err != nil {
		return nil, err
	}
	return withEngine(ctx, open, func(e *engine.Engine) (any, error) {
		t, err := e.Table(name)
		if err != nil {
			return nil, classify(err)
		}
		ixs, err := e.Indexes(name)
		if err != nil {
			return nil, classify(err)
		}
		n, err := e.RowCount(name)
		if err != nil {
			return nil, classify(err)
		}
		out := describeResult{
			Name:    t.Name,
			Columns: make([]columnInfo, len(t.Columns)),
			Indexes: make([]indexInfo, len(ixs)),
			Rows:    n,
		}
		for i, c := range t.Columns {
			typ, err := typeName(c.Type)
			if err != nil {
				return nil, err
			}
			out.Columns[i] = columnInfo{Name: c.Name, Type: typ}
		}
		for i, ix := range ixs {
			m, err := methodName(ix.Method)
			if err != nil {
				return nil, err
			}
			out.Indexes[i] = indexInfo{Name: ix.Name, Column: ix.Column, Method: m}
		}
		return out, nil
	})
}

// typeName is a column type's name in describe_table.
func typeName(k value.Kind) (string, error) {
	switch k {
	case value.KindInt:
		return "INT", nil
	case value.KindText:
		return "TEXT", nil
	case value.KindBool:
		return "BOOL", nil
	case value.KindNull:
		return "", fmt.Errorf("describe_table: a column cannot have kind NULL")
	default:
		return "", fmt.Errorf("describe_table: unhandled column kind %v", k)
	}
}

// methodName is an index method's name in describe_table.
func methodName(m catalog.IndexMethod) (string, error) {
	switch m {
	case catalog.IndexHash:
		return "hash", nil
	case catalog.IndexBTree:
		return "btree", nil
	default:
		return "", fmt.Errorf("describe_table: unhandled index method %v", m)
	}
}
