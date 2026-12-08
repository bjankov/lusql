package engine

import "lusql/internal/value"

// nestedLoopJoin is the Volcano NestedLoopJoin operator (D-08, D-10): for
// each outer row it re-opens inner and reads it whole, never buffering its
// rows, and returns each outer row followed by an inner row for which on is
// TRUE; FALSE and UNKNOWN pairs are dropped.
type nestedLoopJoin struct {
	outer, inner operator
	on           expr
	row          []value.Value // the outer row being paired
	innerOpen    bool
}

// Open opens the outer input; the inner one is opened per outer row.
func (j *nestedLoopJoin) Open() {
	j.outer.Open()
	j.innerOpen = false
}

// Next returns the next combined row whose ON is TRUE, or ok == false once
// every outer row has been paired with every inner row.
func (j *nestedLoopJoin) Next() ([]value.Value, bool, error) {
	for {
		if !j.innerOpen {
			row, ok, err := j.outer.Next()
			if err != nil || !ok {
				return nil, ok, err
			}
			j.row = row
			j.inner.Open()
			j.innerOpen = true
		}
		in, ok, err := j.inner.Next()
		if err != nil {
			return nil, false, err
		}
		if !ok {
			j.inner.Close()
			j.innerOpen = false
			continue
		}
		combined := make([]value.Value, 0, len(j.row)+len(in))
		combined = append(append(combined, j.row...), in...)
		match, err := matches(j.on, combined)
		if err != nil {
			return nil, false, err
		}
		if match {
			return combined, true, nil
		}
	}
}

// Close closes the inner input if it is open, then the outer one.
func (j *nestedLoopJoin) Close() {
	if j.innerOpen {
		j.inner.Close()
	}
	j.outer.Close()
}
