package wal_test

import (
	"errors"
	"testing"

	"lusql/internal/dberr"
	"lusql/internal/wal"
)

// Step 78: wrong-state errors name the state (idle, open, committed) instead
// of a number (D-46, D-28). The step fixes the exact message text, so these
// tests compare the *dberr.ExecError's Msg field exactly. Every test runs on a
// memory log and on a file log (flBoth), whose messages must be the same.

// snRefused checks that err is a *dberr.ExecError whose Msg is exactly want.
func snRefused(t *testing.T, what string, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: got nil error, want *dberr.ExecError %q", what, want)
	}
	var e *dberr.ExecError
	if !errors.As(err, &e) {
		t.Fatalf("%s: got %T (%v), want *dberr.ExecError", what, err, err)
	}
	if e.Msg != want {
		t.Fatalf("%s: message %q, want exactly %q", what, e.Msg, want)
	}
}

// snCommittedLog returns a fresh log moved to the committed state by an
// Append then a Commit, and the records it holds.
func snCommittedLog(t *testing.T, newLog func() *wal.Log) (*wal.Log, []wal.Record) {
	t.Helper()
	l := newLog()
	rs := wlRecs(2, 78)
	wlAppendAll(t, l, wlClone(rs))
	wlOK(t, "Commit", l.Commit())
	return l, rs
}

// snOpenLog returns a fresh log moved to the open state by an Append, and the
// records it holds.
func snOpenLog(t *testing.T, newLog func() *wal.Log) (*wal.Log, []wal.Record) {
	t.Helper()
	l := newLog()
	rs := wlRecs(2, 87)
	wlAppendAll(t, l, wlClone(rs))
	return l, rs
}

// --- acceptance 1 (and 4): Append, Commit, Discard on a committed log -------

func TestStateNameAppendOnCommitted(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l, _ := snCommittedLog(t, newLog)
		snRefused(t, "Append on committed", l.Append(wlRec(1, wlData(5, 8))),
			"wal: Append not allowed in state committed")
	})
}

func TestStateNameCommitOnCommitted(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l, _ := snCommittedLog(t, newLog)
		snRefused(t, "Commit on committed", l.Commit(),
			"wal: Commit not allowed in state committed")
	})
}

func TestStateNameDiscardOnCommitted(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l, _ := snCommittedLog(t, newLog)
		snRefused(t, "Discard on committed", l.Discard(),
			"wal: Discard not allowed in state committed")
	})
}

// --- acceptance 2 (and 4): Committed on an idle or open log -----------------

func TestStateNameCommittedOnNewIdle(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l := newLog()
		_, err := l.Committed()
		snRefused(t, "Committed on new log", err,
			"wal: Committed not allowed in state idle")
	})
}

func TestStateNameCommittedOnIdleAfterTruncate(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l, _ := snCommittedLog(t, newLog)
		wlOK(t, "Truncate", l.Truncate())
		_, err := l.Committed()
		snRefused(t, "Committed after Truncate", err,
			"wal: Committed not allowed in state idle")
	})
}

func TestStateNameCommittedOnOpen(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l, _ := snOpenLog(t, newLog)
		_, err := l.Committed()
		snRefused(t, "Committed on open", err,
			"wal: Committed not allowed in state open")
	})
}

// --- acceptance 3 (and 4): Truncate on an open log --------------------------

func TestStateNameTruncateOnOpen(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l, _ := snOpenLog(t, newLog)
		snRefused(t, "Truncate on open", l.Truncate(),
			"wal: Truncate not allowed in state open")
	})
}

// --- acceptance 5: a refused call leaves the state as it was ----------------

// After each refusal on a committed log the log is still committed: its
// records read back, the next refusal still names "committed", and Truncate
// (the call allowed there next) succeeds and makes it idle.
func TestStateNameRefusalsKeepCommitted(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l, rs := snCommittedLog(t, newLog)
		snRefused(t, "Append on committed", l.Append(wlRec(1, wlData(6, 8))),
			"wal: Append not allowed in state committed")
		flCommitted(t, l, "after refused Append", rs)
		snRefused(t, "Commit on committed", l.Commit(),
			"wal: Commit not allowed in state committed")
		flCommitted(t, l, "after refused Commit", rs)
		snRefused(t, "Discard on committed", l.Discard(),
			"wal: Discard not allowed in state committed")
		flCommitted(t, l, "after refused Discard", rs)
		wlOK(t, "Truncate after refusals", l.Truncate())
		_, err := l.Committed()
		snRefused(t, "Committed after Truncate", err,
			"wal: Committed not allowed in state idle")
	})
}

func TestStateNameTruncateAfterRefusedAppend(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l, _ := snCommittedLog(t, newLog)
		snRefused(t, "Append on committed", l.Append(wlRec(1, wlData(7, 8))),
			"wal: Append not allowed in state committed")
		wlOK(t, "Truncate after refused Append", l.Truncate())
	})
}

// After a refused Truncate (and a refused Committed) on an open log, the log
// is still open: a second Truncate is still refused naming "open", and Commit
// succeeds with exactly the records appended before.
func TestStateNameCommitAfterRefusedTruncate(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l, rs := snOpenLog(t, newLog)
		snRefused(t, "Truncate on open", l.Truncate(),
			"wal: Truncate not allowed in state open")
		_, err := l.Committed()
		snRefused(t, "Committed on open", err,
			"wal: Committed not allowed in state open")
		snRefused(t, "second Truncate on open", l.Truncate(),
			"wal: Truncate not allowed in state open")
		wlOK(t, "Commit after refused Truncate", l.Commit())
		flCommitted(t, l, "after Commit", rs)
	})
}

// A refused Committed on an idle log leaves it idle: the next Committed is
// refused the same way, and Append then Commit still work from there.
func TestStateNameRefusedCommittedKeepsIdle(t *testing.T) {
	flBoth(t, func(t *testing.T, newLog func() *wal.Log) {
		l := newLog()
		_, err := l.Committed()
		snRefused(t, "Committed on idle", err, "wal: Committed not allowed in state idle")
		_, err = l.Committed()
		snRefused(t, "second Committed on idle", err, "wal: Committed not allowed in state idle")
		rs := wlRecs(1, 3)
		wlAppendAll(t, l, wlClone(rs))
		wlOK(t, "Commit", l.Commit())
		flCommitted(t, l, "after Commit", rs)
	})
}
