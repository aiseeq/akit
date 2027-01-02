//go:build windows

package proc

import (
	"errors"
	"io/fs"
)

// ErrUnsupported is the answer of everything here that reads /proc: Windows has no procfs, and a process list is read
// through the toolhelp snapshot, which this package does not do. The callers treat it as "no process found".
var ErrUnsupported = errors.New("proc: /proc is not available on this platform")

// readStatFile: there is no /proc/<pid>/stat on Windows.
func readStatFile(path string) ([]byte, error) {
	return nil, &fs.PathError{Op: "open", Path: path, Err: ErrUnsupported}
}

func retryInterrupted(call func() (int, error)) (int, error) {
	return call()
}
