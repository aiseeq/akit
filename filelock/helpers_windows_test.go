//go:build windows

package filelock

import "os"

// openForTest opens the file the way lockPath does, without taking the lock, for tests of LockFile on an open file.
func openForTest(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR, 0o600)
}
