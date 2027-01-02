//go:build linux

package proc

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestReadStatFileIsReadFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, size := range []int{0, 1, 1023, 1024, 1025, 5000} { // around the size of the buffer
		path, want := filepath.Join(dir, "stat"), bytes.Repeat([]byte("7"), size)
		if err := os.WriteFile(path, want, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := readStatFile(path); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%d bytes: read %d, %v", size, len(got), err)
		}
	}
	for _, path := range []string{filepath.Join(dir, "missing"), dir} {
		_, want := os.ReadFile(path)
		_, err := readStatFile(path)
		var pathErr *fs.PathError
		if want == nil || err == nil || err.Error() != want.Error() || !errors.As(err, &pathErr) {
			t.Errorf("error %v, want %v", err, want)
		}
	}
}

// The files are closed: a waiter reads a stat many times a second.
func TestReadStatFileClosesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stat")
	if err := os.WriteFile(path, []byte("7"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		if _, err := readStatFile(path); err != nil {
			t.Fatal(err)
		}
	}
	fds, err := filepath.Glob("/proc/self/fd/*")
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		if to, err := os.Readlink(fd); err == nil && to == path {
			t.Errorf("%s is still open", fd)
		}
	}
}
