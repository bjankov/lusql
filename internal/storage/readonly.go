package storage

import (
	"fmt"
	"os"

	"lusql/internal/dberr"
)

// OpenPoolReadOnly returns a disk pool that never creates, writes, truncates
// or deletes anything in dir (D-48). dir and scratchDir must be existing
// directories; neither is created. Durable files are opened O_RDONLY, and
// creating one, allocating a page of one, writing one of its pages (FlushFile,
// or evicting a changed page) or dropping one is a *dberr.ExecError holding
// `read-only`. Scratch files live in scratchDir and behave as on OpenPool.
// Fewer than 8 frames is an error.
func OpenPoolReadOnly(dir, scratchDir string, frames int) (*Pool, error) {
	if frames < minFrames {
		return nil, &dberr.ExecError{Msg: fmt.Sprintf("pool: open %s: %d frames, want at least %d", dir, frames, minFrames)}
	}
	for _, d := range []string{dir, scratchDir} {
		if err := checkDir(d); err != nil {
			return nil, err
		}
	}
	p := NewMemPool()
	p.dir = dir
	p.scratchDir = scratchDir
	p.readOnly = true
	p.disk = true
	p.frames = frames
	return p, nil
}

// checkDir returns an error unless dir is an existing directory.
func checkDir(dir string) error {
	st, err := os.Stat(dir)
	if err != nil {
		return osErr("open", dir, err)
	}
	if !st.IsDir() {
		return &dberr.ExecError{Msg: fmt.Sprintf("pool: open %s: not a directory", dir)}
	}
	return nil
}

// readOnlyErr is the error for a durable write on a read-only pool.
func readOnlyErr(op string) error {
	return &dberr.ExecError{Msg: fmt.Sprintf("pool: %s: the pool is read-only", op)}
}

// refuseDurable returns readOnlyErr if p is read-only and pf is a durable
// file on disk, which op would change. The caller holds p.mu.
func (p *Pool) refuseDurable(op string, pf *poolFile) error {
	if p.readOnly && pf.osf != nil && pf.kind == Durable {
		return readOnlyErr(op)
	}
	return nil
}
