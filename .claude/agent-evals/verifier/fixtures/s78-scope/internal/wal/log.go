// Package wal holds the statement log D-09 writes each planned change to.
// Phase 4 keeps it in memory; Phase 7 adds a file-backed constructor with the
// same methods (D-28).
package wal

import (
	"bytes"
	"fmt"

	"lusql/internal/dberr"
	"lusql/internal/storage"
)

// Record is one planned change: the heap file it belongs to (kept in memory
// only), its table, its LSN and its bytes (storage.Change.Encode). Append
// sets LSN; a memory log leaves it 0.
type Record struct {
	File  storage.FileID
	Table string
	LSN   uint64
	Data  []byte
}

// state is the log's position in the statement cycle.
type state int

const (
	// stateIdle: the log holds no records.
	stateIdle state = iota
	// stateOpen: records have been appended and not yet committed.
	stateOpen
	// stateCommitted: Commit ran and Truncate has not yet.
	stateCommitted
)

// String names the state for error messages. A value outside the three
// states is named by its number.
func (s state) String() string {
	switch s {
	case stateIdle:
		return "idle"
	case stateOpen:
		return "open"
	case stateCommitted:
		return "committed"
	default:
		return fmt.Sprintf("unknown state %d", int(s))
	}
}

// State names the log's current state, for log lines and debugging.
func (l *Log) State() string { return l.state.String() }

// Log is the statement log. It holds only the statement in flight (D-28).
// It isn't safe for concurrent use; the engine's write lock serialises it
// (D-41).
type Log struct {
	state state
	// gen counts Truncates, so cursors from before one can tell they are stale.
	gen uint64
	// store holds the statement's records: in memory, or in a file that
	// cursors read them back from (D-09).
	store  store
	closed bool
}

// store is where a log's records live, and where its LSNs come from.
type store interface {
	// take returns the LSN for the next record and advances past it.
	take() uint64
	// next returns the LSN take would return.
	next() uint64
	// append adds a copy of r to the uncommitted records.
	append(r Record) error
	// commit makes the appended records and a COMMIT durable.
	commit() error
	// discard drops the uncommitted records.
	discard()
	// truncate removes every record, keeping the next LSN.
	truncate() error
	// count returns how many records the statement holds.
	count() int
	// record returns a copy of record i, counted from 0.
	record(i int) (Record, error)
	close() error
}

// memStore keeps its records in memory and numbers every record 0.
type memStore struct {
	records []Record
}

func (*memStore) take() uint64 { return 0 }
func (*memStore) next() uint64 { return 0 }

func (s *memStore) append(r Record) error {
	s.records = append(s.records, Record{File: r.File, Table: r.Table, LSN: r.LSN, Data: bytes.Clone(r.Data)})
	return nil
}

func (*memStore) commit() error { return nil }
func (s *memStore) discard()    { s.records = nil }

func (s *memStore) truncate() error {
	s.records = nil
	return nil
}

func (s *memStore) count() int { return len(s.records) }

func (s *memStore) record(i int) (Record, error) {
	r := s.records[i]
	return Record{File: r.File, Table: r.Table, LSN: r.LSN, Data: bytes.Clone(r.Data)}, nil
}

func (*memStore) close() error { return nil }

// NewMem returns an empty, idle in-memory log.
func NewMem() *Log {
	return &Log{state: stateIdle, store: &memStore{}}
}

// NextLSN returns the LSN the next appended record gets: 0 on a memory log.
func (l *Log) NextLSN() uint64 {
	return l.store.next()
}

// Close closes the log's file. Every later call returns a *dberr.ExecError,
// except Close, which returns nil.
func (l *Log) Close() error {
	if l.closed {
		return nil
	}
	l.closed = true
	return l.store.close()
}

func closedErr(call string) error {
	return &dberr.ExecError{Msg: fmt.Sprintf("wal: %s after Close", call)}
}

func refuse(call string, s state) error {
	return &dberr.ExecError{Msg: fmt.Sprintf("wal: %s not allowed in state %v", call, s)}
}

// Append adds a copy of r to the uncommitted records and makes the log open.
// A file log writes it to the file and keeps only its File and position.
// It is allowed when the log is idle or open, and r.Data must not be empty.
func (l *Log) Append(r Record) error {
	if l.closed {
		return closedErr("Append")
	}
	switch l.state {
	case stateIdle, stateOpen:
	case stateCommitted:
		return refuse("Append", l.state)
	default:
		return fmt.Errorf("wal: unhandled state %v", l.state)
	}
	if len(r.Data) == 0 {
		return &dberr.ExecError{Msg: "wal: Append of a record with no data"}
	}
	if err := l.store.append(Record{File: r.File, Table: r.Table, LSN: l.store.take(), Data: r.Data}); err != nil {
		return err
	}
	l.state = stateOpen
	return nil
}

// Commit marks the appended records committed, making them durable on a file
// log. Committing nothing is allowed.
func (l *Log) Commit() error {
	if l.closed {
		return closedErr("Commit")
	}
	switch l.state {
	case stateIdle, stateOpen:
		if err := l.store.commit(); err != nil {
			return err
		}
		l.state = stateCommitted
		return nil
	case stateCommitted:
		return refuse("Commit", l.state)
	default:
		return fmt.Errorf("wal: unhandled state %v", l.state)
	}
}

// Discard drops the uncommitted records and makes the log idle (D-09 step 2).
// A file log leaves their bytes in the file without a COMMIT, so they are
// never read back, and the next statement writes over them.
func (l *Log) Discard() error {
	if l.closed {
		return closedErr("Discard")
	}
	switch l.state {
	case stateIdle, stateOpen:
		l.store.discard()
		l.state = stateIdle
		return nil
	case stateCommitted:
		return refuse("Discard", l.state)
	default:
		return fmt.Errorf("wal: unhandled state %v", l.state)
	}
}

// Committed returns a cursor over the committed records, in Append order.
// Only committed records are ever read back (D-28).
func (l *Log) Committed() (*Cursor, error) {
	if l.closed {
		return nil, closedErr("Committed")
	}
	switch l.state {
	case stateCommitted:
		return &Cursor{log: l, gen: l.gen}, nil
	case stateIdle, stateOpen:
		return nil, refuse("Committed", l.state)
	default:
		return nil, fmt.Errorf("wal: unhandled state %v", l.state)
	}
}

// Truncate drops the committed records (from the file too), makes the log idle and invalidates
// every cursor taken before it.
func (l *Log) Truncate() error {
	if l.closed {
		return closedErr("Truncate")
	}
	switch l.state {
	case stateCommitted, stateIdle:
		if err := l.store.truncate(); err != nil {
			return err
		}
		l.state = stateIdle
		l.gen++
		return nil
	case stateOpen:
		return refuse("Truncate", l.state)
	default:
		return fmt.Errorf("wal: unhandled state %v", l.state)
	}
}

// Cursor reads a log's committed records in Append order.
type Cursor struct {
	log  *Log
	gen  uint64
	next int
}

// Next returns a copy of the next committed record, or ok == false once all
// have been read. After a Truncate, or on a file log's record that fails its
// CRC, it returns a *dberr.ExecError.
func (c *Cursor) Next() (Record, bool, error) {
	if c.gen != c.log.gen {
		return Record{}, false, &dberr.ExecError{Msg: "wal: cursor used after Truncate"}
	}
	if c.next >= c.log.store.count() {
		return Record{}, false, nil
	}
	r, err := c.log.store.record(c.next)
	if err != nil {
		return Record{}, false, err
	}
	c.next++
	return r, true, nil
}
