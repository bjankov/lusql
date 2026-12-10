package wal

import (
	"errors"
	"io/fs"
	"os"
)

// Committed reports how many committed statements the log file at path
// holds: 1 if its records end in an intact COMMIT, else 0 (D-28). It opens
// the file O_RDONLY and decodes it as Open does, so it never creates or
// changes anything (D-48). A missing or empty file is 0; a non-empty file
// without a valid header is the *dberr.ExecError Open returns.
func Committed(path string) (int, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fileErr("open", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, fileErr("stat", path, err)
	}
	if info.Size() == 0 {
		return 0, nil
	}
	s := &fileStore{f: f, path: path, end: headerSize}
	committed, err := s.decode(info.Size())
	if err != nil {
		return 0, err
	}
	if committed {
		return 1, nil
	}
	return 0, nil
}
