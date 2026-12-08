package engine

import "lusql/internal/value"

// filter is the Volcano operator that passes on only the input rows for
// which cond is TRUE; FALSE and UNKNOWN rows are dropped (D-08).
type filter struct {
	input operator
	cond  expr
}

// Open opens the input.
func (f *filter) Open() {
	f.input.Open()
}

// Next returns the next input row whose condition is TRUE, or ok == false
// at the end.
func (f *filter) Next() ([]value.Value, bool, error) {
	for {
		row, ok, err := f.input.Next()
		if err != nil || !ok {
			return nil, ok, err
		}
		v, err := f.cond.eval(row)
		if err != nil {
			return nil, false, err
		}
		t, err := truthOf(v)
		if err != nil {
			return nil, false, err
		}
		if t == truthTrue {
			return row, true, nil
		}
	}
}

// Close closes the input.
func (f *filter) Close() {
	f.input.Close()
}
