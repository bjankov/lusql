package sqltools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"lusql/internal/ast"
	"lusql/internal/engine"
	"lusql/internal/parser"
	"lusql/internal/value"
)

// rowsResult is a SELECT's result.
type rowsResult struct {
	Kind      string            `json:"kind"`
	Columns   []string          `json:"columns"`
	Rows      []json.RawMessage `json:"rows"`
	RowCount  int               `json:"row_count"`
	Truncated bool              `json:"truncated"`
}

// planResult is a `.plan`'s result.
type planResult struct {
	Kind string   `json:"kind"`
	Plan []string `json:"plan"`
}

// query is the query tool. Its checks run in order: arguments, the
// statement check, then ctx and open; a failed check runs nothing later.
func query(ctx context.Context, open opener, lim Limits, args json.RawMessage) (any, error) {
	var in struct {
		SQL *string `json:"sql"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	sql, err := requiredString("sql", in.SQL, maxSQL)
	if err != nil {
		return nil, err
	}
	sql, isPlan, err := checkStatement(sql)
	if err != nil {
		return nil, err
	}
	return withEngine(ctx, open, func(e *engine.Engine) (any, error) {
		// ParseScript gave exactly one statement, so there is one Result.
		r := e.ExecuteContext(ctx, sql, engine.Limits{MaxRows: lim.MaxRows})[0]
		if r.Err != nil {
			return nil, classify(r.Err)
		}
		if isPlan {
			return planResult{Kind: "plan", Plan: r.Plan}, nil
		}
		return encodeRows(r, lim.MaxBytes)
	})
}

// checkStatement is the query tool's statement check (D-51): sql must parse
// to exactly one statement, a SELECT or a `.plan`. It reports whether that
// statement is a `.plan`. The trailing `;` is optional: when sql alone is a
// single parse error, sql plus "\n;" is tried, and the sql returned is the one
// that parsed.
func checkStatement(sql string) (string, bool, error) {
	results := parser.ParseScript(sql)
	if len(results) == 1 && results[0].Err != nil {
		// Drop a trailing `--` comment first, so the added ";" can't end up
		// inside it.
		if i := strings.Index(sql, "--"); i >= 0 {
			sql = sql[:i]
		}
		terminated := sql + "\n;"
		if retry := parser.ParseScript(terminated); len(retry) == 1 && retry[0].Err == nil {
			sql, results = terminated, retry
		}
	}
	if len(results) != 1 {
		return "", false, toolError(classNotAllowed, fmt.Sprintf("query takes exactly one statement, got %d", len(results)))
	}
	if results[0].Err != nil {
		return "", false, toolError(classParse, results[0].Err.Error())
	}
	switch n := results[0].Stmt.(type) {
	case ast.Select:
		return sql, false, nil
	case ast.Plan:
		return sql, true, nil
	case ast.CreateTable, ast.DropTable, ast.AddColumn, ast.CreateIndex,
		ast.Insert, ast.Update, ast.Delete, ast.Exit:
		return "", false, toolError(classNotAllowed, "query runs only a SELECT or a .plan SELECT")
	default:
		panic(fmt.Sprintf("unhandled node %T", n))
	}
}

// encodeRows builds a SELECT's result. Rows are kept in order while the
// sum of their encoded sizes stays within maxBytes; the first row that would
// pass it, and every later one, is dropped and the result is truncated.
func encodeRows(r engine.Result, maxBytes int) (rowsResult, error) {
	out := rowsResult{
		Kind:      "rows",
		Columns:   append([]string{}, r.Columns...),
		Rows:      []json.RawMessage{},
		Truncated: r.Truncated,
	}
	used := 0
	for _, row := range r.Rows {
		enc, err := encodeRow(row)
		if err != nil {
			return rowsResult{}, err
		}
		if used+len(enc) > maxBytes {
			out.Truncated = true
			break
		}
		used += len(enc)
		out.Rows = append(out.Rows, enc)
	}
	out.RowCount = len(out.Rows)
	return out, nil
}

// encodeRow encodes one row as a JSON array in column order. Invalid UTF-8
// in TEXT becomes U+FFFD (encoding/json does this).
func encodeRow(row []value.Value) (json.RawMessage, error) {
	vals := make([]any, len(row))
	for i, v := range row {
		j, err := jsonValue(v)
		if err != nil {
			return nil, err
		}
		vals[i] = j
	}
	return json.Marshal(vals)
}

// jsonValue is a value as JSON: INT a number, TEXT a string, BOOL a
// boolean, NULL null.
func jsonValue(v value.Value) (any, error) {
	switch v.Kind {
	case value.KindNull:
		return nil, nil
	case value.KindInt:
		return v.I, nil
	case value.KindText:
		return v.S, nil
	case value.KindBool:
		return v.B, nil
	default:
		return nil, fmt.Errorf("query: unhandled kind %v", v.Kind)
	}
}
