// Package atomicfile replaces a file whole: a reader sees the old content or the new one, never a part.
package atomicfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// staleAge is the age of a temporary file whose writer was killed: a write takes seconds.
const staleAge = time.Hour

// Write replaces path with data. After a power loss the file may be empty or cut: use WriteSync where the reader does
// not notice that or the content cannot be made again. On an error the old file stays.
func Write(path string, data []byte, perm fs.FileMode) error { return write(path, data, perm, false) }

// WriteSync is Write that puts the data on the disk before the file gets its name.
func WriteSync(path string, data []byte, perm fs.FileMode) error {
	return write(path, data, perm, true)
}

func write(path string, data []byte, perm fs.FileMode, sync bool) error {
	dir, prefix := filepath.Dir(path), "."+filepath.Base(path)+".tmp-"
	if err := sweep(dir, prefix); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	tmp, err := os.CreateTemp(dir, prefix+"*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(perm)
	}
	if err == nil && sync {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", path, errors.Join(err, os.Remove(tmp.Name())))
	}
	return nil
}

// sweep removes the temporary files that killed writers of the same path left.
func sweep(dir, prefix string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("look for abandoned temporary files: %w", err)
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		info, err := entry.Info()
		if err == nil && time.Since(info.ModTime()) > staleAge {
			err = os.Remove(filepath.Join(dir, entry.Name()))
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) { // another writer has renamed or removed it
			return fmt.Errorf("remove an abandoned temporary file: %w", err)
		}
	}
	return nil
}
