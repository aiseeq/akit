// Package atomicfile replaces a file whole: a reader sees the old content or the new one, never a part.
package atomicfile

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// staleAge is the age of a temporary file whose writer was killed: a write takes seconds.
const staleAge = time.Hour

// tempMark is in the name of a temporary file, .NAME.tmp-DIGITS, before the digits of os.CreateTemp.
const tempMark = ".tmp-"

// OriginalName tells the name of the file that the temporary file called name was made for by Write or WriteSync.
func OriginalName(name string) (string, bool) {
	at := strings.LastIndex(name, tempMark)
	if at <= 1 || name[0] != '.' || strings.Contains(name, "/") {
		return "", false
	}
	random := name[at+len(tempMark):]
	if random == "" || strings.Trim(random, "0123456789") != "" {
		return "", false
	}
	return name[1:at], true
}

// Write replaces path with data. After a power loss the file may be empty or cut: use WriteSync where the reader does
// not notice that or the content cannot be made again. On an error the old file stays.
func Write(path string, data []byte, perm fs.FileMode) error {
	return write(path, perm, false, whole(data))
}

// WriteSync is Write that puts the data on the disk before the file gets its name.
func WriteSync(path string, data []byte, perm fs.FileMode) error {
	return write(path, perm, true, whole(data))
}

// WriteFunc is Write for content that need not be in memory at once: fill writes it, in pieces of any size. An error of
// fill is returned, and the old file stays.
func WriteFunc(path string, perm fs.FileMode, fill func(io.Writer) error) error {
	return write(path, perm, false, buffered(fill))
}

// WriteFuncSync is WriteFunc that puts the data on the disk before the file gets its name.
func WriteFuncSync(path string, perm fs.FileMode, fill func(io.Writer) error) error {
	return write(path, perm, true, buffered(fill))
}

func whole(data []byte) func(io.Writer) error {
	return func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	}
}

func buffered(fill func(io.Writer) error) func(io.Writer) error {
	return func(w io.Writer) error {
		buf := bufio.NewWriterSize(w, 64<<10)
		if err := fill(buf); err != nil {
			return err
		}
		return buf.Flush()
	}
}

func write(path string, perm fs.FileMode, sync bool, fill func(io.Writer) error) error {
	dir, name := filepath.Dir(path), filepath.Base(path)
	folder, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if sweepDue(folder.Size()) {
		if err := sweep(dir, name); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
	}
	tmp, err := os.CreateTemp(dir, "."+name+tempMark+"*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	err = fill(tmp)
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

// Reading a folder of twenty thousand files costs hundreds of writes. A folder of up to alwaysSwept bytes is read at
// every write, a bigger one now and then, so that the reading adds the same to a write on average at any size.
const (
	alwaysSwept = 4 << 10
	sweptShare  = 512
)

// sweepDue tells whether this write into a folder of so many bytes looks for abandoned files.
func sweepDue(size int64) bool { return size <= alwaysSwept || rand.Int64N(size) < sweptShare }

// sweep removes the temporary files that killed writers of the same path left. What it may not see or remove stays:
// that is no reason to refuse the write.
func sweep(dir, name string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrPermission) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("look for abandoned temporary files: %w", err)
	}
	for _, entry := range entries {
		if original, ours := OriginalName(entry.Name()); !ours || original != name || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err == nil && time.Since(info.ModTime()) > staleAge {
			err = os.Remove(filepath.Join(dir, entry.Name()))
		}
		// A file that is gone was renamed or removed by another writer.
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("remove an abandoned temporary file: %w", err)
		}
	}
	return nil
}
