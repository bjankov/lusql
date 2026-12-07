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

// Record is one planned change: the heap file it belongs to and its bytes
// (storage.Change.Encode).
type Record struct {
	File storage.FileID
	Data []byte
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

// Log is the statement log. It holds only the statement in flight (D-28).
// It isn't safe for concurrent use; the engine's write lock serialises it
// (D-41).
type Log struct {
	state   state
	records []Record
	// gen counts Truncates, so cursors from before one can tell they are stale.
	gen uint64
}

// NewMem returns an empty, idle in-memory log.
func NewMem() *Log {
	return &Log{state: stateIdle}
}

func refuse(call string, s state) error {
	return &dberr.ExecError{Msg: fmt.Sprintf("wal: %s not allowed in state %d", call, s)}
}

// Append adds a copy of r to the uncommitted records and makes the log open.
// It is allowed when the log is idle or open, and r.Data must not be empty.
func (l *Log) Append(r Record) error {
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
	l.records = append(l.records, Record{File: r.File, Data: bytes.Clone(r.Data)})
	l.state = stateOpen
	return nil
}

// Commit marks the appended records committed. Committing nothing is allowed.
func (l *Log) Commit() error {
	switch l.state {
	case stateIdle, stateOpen:
		l.state = stateCommitted
		return nil
	case stateCommitted:
		return refuse("Commit", l.state)
	default:
		return fmt.Errorf("wal: unhandled state %v", l.state)
	}
}

// Discard drops the uncommitted records and makes the log idle (D-09 step 2).
func (l *Log) Discard() error {
	switch l.state {
	case stateIdle, stateOpen:
		l.records = nil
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
	switch l.state {
	case stateCommitted:
		return &Cursor{log: l, gen: l.gen}, nil
	case stateIdle, stateOpen:
		return nil, refuse("Committed", l.state)
	default:
		return nil, fmt.Errorf("wal: unhandled state %v", l.state)
	}
}

// Truncate drops the committed records, makes the log idle and invalidates
// every cursor taken before it.
func (l *Log) Truncate() error {
	switch l.state {
	case stateCommitted, stateIdle:
		l.records = nil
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
// have been read. After a Truncate it returns a *dberr.ExecError.
func (c *Cursor) Next() (Record, bool, error) {
	if c.gen != c.log.gen {
		return Record{}, false, &dberr.ExecError{Msg: "wal: cursor used after Truncate"}
	}
	if c.next >= len(c.log.records) {
		return Record{}, false, nil
	}
	r := c.log.records[c.next]
	c.next++
	return Record{File: r.File, Data: bytes.Clone(r.Data)}, true, nil
}
