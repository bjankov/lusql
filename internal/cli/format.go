// Package cli formats engine Results as text and (later) runs scripts and
// the REPL. It depends on internal/engine; the engine never imports it.
package cli

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"lusql/internal/engine"
	"lusql/internal/value"
)

// Format returns the text of one Result in the output format of the Phase 4
// conventions: every line ends in "\n", and `.exit;` gives "". A Result with
// Err prints err.Error() whatever its Tag. A Tag or value Kind outside the
// constants, or a row whose width differs from Columns, is an error.
func Format(r engine.Result) (string, error) {
	if r.Err != nil {
		return r.Err.Error() + "\n", nil
	}
	switch r.Tag {
	case engine.TagCreateTable:
		return "CREATE TABLE\n", nil
	case engine.TagDropTable:
		return "DROP TABLE\n", nil
	case engine.TagAlterTable:
		return "ALTER TABLE\n", nil
	case engine.TagCreateIndex:
		return "CREATE INDEX\n", nil
	case engine.TagInsert:
		return fmt.Sprintf("INSERT %d\n", r.Count), nil
	case engine.TagUpdate:
		return fmt.Sprintf("UPDATE %d\n", r.Count), nil
	case engine.TagDelete:
		return fmt.Sprintf("DELETE %d\n", r.Count), nil
	case engine.TagSelect:
		return formatTable(r.Columns, r.Rows)
	case engine.TagPlan:
		var b strings.Builder
		for _, line := range r.Plan {
			b.WriteString(line)
			b.WriteString("\n")
		}
		return b.String(), nil
	case engine.TagExit:
		return "", nil
	case engine.TagNone:
		return "", fmt.Errorf("format: tag %d without an error", r.Tag)
	default:
		return "", fmt.Errorf("format: unhandled tag %d", r.Tag)
	}
}

// formatTable prints a header, a separator, the rows and the count line.
func formatTable(columns []string, rows [][]value.Value) (string, error) {
	widths := make([]int, len(columns))
	for i, c := range columns {
		widths[i] = utf8.RuneCountInString(c)
	}
	cells := make([][]string, len(rows))
	for k, row := range rows {
		if len(row) != len(columns) {
			return "", fmt.Errorf("format: row %d has %d values, want %d", k+1, len(row), len(columns))
		}
		cells[k] = make([]string, len(row))
		for i, v := range row {
			s, err := formatValue(v)
			if err != nil {
				return "", fmt.Errorf("format: row %d: %w", k+1, err)
			}
			cells[k][i] = s
			if n := utf8.RuneCountInString(s); n > widths[i] {
				widths[i] = n
			}
		}
	}

	var b strings.Builder
	writeLine(&b, columns, widths)
	dashes := make([]string, len(widths))
	for i, w := range widths {
		dashes[i] = strings.Repeat("-", w)
	}
	b.WriteString(strings.Join(dashes, "-+-"))
	b.WriteString("\n")
	for _, line := range cells {
		writeLine(&b, line, widths)
	}
	if len(rows) == 1 {
		b.WriteString("(1 row)\n")
	} else {
		fmt.Fprintf(&b, "(%d rows)\n", len(rows))
	}
	return b.String(), nil
}

// writeLine writes cells joined by " | ", each padded on the right to its
// column's width except the last.
func writeLine(b *strings.Builder, cells []string, widths []int) {
	for i, c := range cells {
		if i > 0 {
			b.WriteString(" | ")
		}
		b.WriteString(c)
		if i < len(cells)-1 {
			b.WriteString(strings.Repeat(" ", widths[i]-utf8.RuneCountInString(c)))
		}
	}
	b.WriteString("\n")
}

// formatValue prints one value: NULL, an integer, TEXT exactly as stored, or
// true/false.
func formatValue(v value.Value) (string, error) {
	switch v.Kind {
	case value.KindNull:
		return "NULL", nil
	case value.KindInt:
		return strconv.FormatInt(v.I, 10), nil
	case value.KindText:
		return v.S, nil
	case value.KindBool:
		return strconv.FormatBool(v.B), nil
	default:
		return "", fmt.Errorf("unhandled kind %d", v.Kind)
	}
}
