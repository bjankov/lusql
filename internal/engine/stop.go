package engine

import (
	"fmt"

	"lusql/internal/dberr"
)

// Crash points: the named places of the DML and DDL protocols where the
// engine calls its hook (Phase 7 crash testing). catalog.Save calls
// `catalog-written` and `catalog-renamed` itself.
const (
	pointAppended      = "dml-appended"
	pointCommitted     = "dml-committed"
	pointApplied       = "dml-applied"
	pointFlushed       = "dml-flushed"
	pointTruncated     = "dml-truncated"
	pointFileCreated   = "ddl-file-created"
	pointCatalogSynced = "catalog-synced"
	pointFileDropped   = "file-dropped"
)

// errStopped is what every call on a stopped engine returns.
func errStopped() error {
	return &dberr.ExecError{Msg: "engine stopped: an earlier write failed"}
}

// available returns the error a call on e must return: the closed error once
// Close has run, else the stopped error once a write has failed, else nil.
// The caller holds the lock.
func (e *Engine) available() error {
	if e.closed {
		return errClosed()
	}
	if e.stopErr != nil {
		return errStopped()
	}
	return nil
}

// point calls the hook, if set, at the named crash point and returns its
// error.
func (e *Engine) point(name string) error {
	if e.hook == nil {
		return nil
	}
	if err := e.hook(name); err != nil {
		return fmt.Errorf("hook at %s: %w", name, err)
	}
	return nil
}

// stop stops the engine because of cause, an error from the protocol's
// first file change on (D-29), and returns the statement's error: a
// *dberr.ExecError wrapping cause. It releases the directory lock at once,
// since a stopped engine writes nothing more (D-47); an error closing it is
// dropped, as the stop is already the statement's error. The caller holds
// the write lock.
func (e *Engine) stop(cause error) error {
	_ = e.unlock()
	e.stopErr = fmt.Errorf("%w: %w", &dberr.ExecError{Msg: "engine stopped"}, cause)
	return e.stopErr
}

// Stopped returns the error that stopped the engine, or nil while it runs.
func (e *Engine) Stopped() error {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.stopErr
}
