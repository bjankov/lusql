package engine

import (
	"sort"

	"lusql/internal/value"
)

// operator is a Volcano iterator (D-08). Open may be called again after
// Close.
type operator interface {
	Open()
	Next() ([]value.Value, bool, error)
	Close()
}

// sortKey is one bound ORDER BY key: a position in the input's rows and its
// direction.
type sortKey struct {
	pos  int
	desc bool
}

// sortOp is the Volcano Sort operator: on its first Next it reads every
// input row into memory and orders them by keys, using value.Compare as the
// only ordering (D-05). Compare puts NULL last, and DESC negates it, so NULLs
// come last in ASC and first in DESC. Later keys only break ties of earlier
// ones.
type sortOp struct {
	input  operator
	keys   []sortKey
	rows   [][]value.Value
	next   int
	sorted bool
}

// Open opens the input and forgets any rows of an earlier run.
func (s *sortOp) Open() {
	s.input.Open()
	s.rows = nil
	s.next = 0
	s.sorted = false
}

// Next returns the next row in sorted order, or ok == false at the end.
func (s *sortOp) Next() ([]value.Value, bool, error) {
	if !s.sorted {
		if err := s.fill(); err != nil {
			return nil, false, err
		}
		s.sorted = true
	}
	if s.next == len(s.rows) {
		return nil, false, nil
	}
	row := s.rows[s.next]
	s.next++
	return row, true, nil
}

// fill drains the input and sorts its rows, returning a comparison error if
// any occurred.
func (s *sortOp) fill() error {
	for {
		row, ok, err := s.input.Next()
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		s.rows = append(s.rows, row)
	}
	var cmpErr error
	sort.SliceStable(s.rows, func(i, j int) bool {
		c, err := s.compare(s.rows[i], s.rows[j])
		if err != nil {
			cmpErr = err
		}
		return c < 0
	})
	return cmpErr
}

// compare orders rows a and b by every key in turn, returning the first
// non-zero result.
func (s *sortOp) compare(a, b []value.Value) (int, error) {
	for _, k := range s.keys {
		c, err := value.Compare(a[k.pos], b[k.pos])
		if err != nil {
			return 0, err
		}
		if c != 0 {
			if k.desc {
				return -c, nil
			}
			return c, nil
		}
	}
	return 0, nil
}

// Close closes the input and releases the buffered rows.
func (s *sortOp) Close() {
	s.input.Close()
	s.rows = nil
}
