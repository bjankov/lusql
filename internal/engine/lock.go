package engine

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"lusql/internal/dberr"
)

// lockDir opens the directory dir itself and takes a flock of mode on it
// (syscall.LOCK_EX for Open, syscall.LOCK_SH for OpenReadOnly) without
// waiting (D-47): no lock file, so dir's file list doesn't change.
// A lock held by another open file description, in this process or
// another, is a *dberr.ExecError holding `database is locked`. The kernel
// drops the lock when the returned file is closed or the process dies.
func lockDir(dir string, mode int) (*os.File, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("open: lock %s: %v", dir, err)}
	}
	if err := syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, &dberr.ExecError{Msg: "database is locked: " + dir}
		}
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("open: lock %s: %v", dir, err)}
	}
	return f, nil
}

// unlock releases e's directory lock, if it holds one, by closing the
// directory's file; afterwards e holds none, so a later call can't close a
// reused descriptor. The caller holds the write lock.
func (e *Engine) unlock() error {
	if e.lock == nil {
		return nil
	}
	err := e.lock.Close()
	e.lock = nil
	return err
}
