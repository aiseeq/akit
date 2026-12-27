// Package filelock keeps processes out of each other's way with flock on a file or a folder.
//
// The lock belongs to the open file, not to the process: a second open file of the same path waits for the first even
// inside one process, and a child process that got a copy of the descriptor holds the lock together with its parent.
// So there are two ways to end a lock, and they differ:
//   - Unlock frees it at once, whatever copies of the descriptor a child process has inherited by accident;
//   - Close of the file alone hands it over: a child started with the file in ExtraFiles holds the lock until it ends.
//
// A lock also ends when the last process that has the file open dies.
package filelock

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"time"

	"github.com/aiseeq/akit/v2/pause"
)

// Mode is how a lock is shared.
type Mode int

const (
	// Shared lets in any number of holders, none of them exclusive.
	Shared Mode = syscall.LOCK_SH
	// Exclusive has one holder.
	Exclusive Mode = syscall.LOCK_EX
)

// ErrBusy — somebody else holds the lock.
var ErrBusy = errors.New("the lock is held")

// The pause between two looks at a held lock doubles from the first to the longest: most locks are held for moments.
const (
	firstPause = time.Millisecond
	maxPause   = 16 * time.Millisecond
)

var sysFlock = syscall.Flock // tests see the calls and fail them

// Lock opens the file at path, making it with mode 0600 where it is missing, and waits for its lock until ctx is over;
// the error is then that of ctx. The folder of the file has to be there. The locked file is the one at path: when
// another process has removed or replaced it during the wait, Lock starts again with the new one — after the old one is
// free: the wait itself is for the file opened first.
func Lock(ctx context.Context, path string, mode Mode) (*os.File, error) {
	return lockPath(path, os.O_CREATE, func(f *os.File) error { return LockFile(ctx, f, mode) })
}

// TryLock is Lock that does not wait: a held lock is ErrBusy.
func TryLock(path string, mode Mode) (*os.File, error) {
	return lockPath(path, os.O_CREATE, func(f *os.File) error { return TryLockFile(f, mode) })
}

// TryLockExisting is TryLock that makes no file: where there is none, the error is fs.ErrNotExist.
func TryLockExisting(path string, mode Mode) (*os.File, error) {
	return lockPath(path, 0, func(f *os.File) error { return TryLockFile(f, mode) })
}

func lockPath(path string, flag int, lock func(*os.File) error) (*os.File, error) {
	for {
		f, err := os.OpenFile(path, os.O_RDWR|flag, 0o600)
		if err != nil {
			return nil, fmt.Errorf("lock file: %w", err)
		}
		if err := lock(f); err != nil {
			return nil, errors.Join(err, f.Close())
		}
		same, err := SamePath(f, path)
		if same {
			return f, nil
		}
		Unlock(f)
		if err != nil {
			return nil, err
		}
	}
}

// LockFile waits for the lock of a file or folder that is open already, until ctx is over; the error is then that of
// ctx. A free lock is taken even when ctx is over. The caller checks with SamePath, where it matters, that the path
// still leads to this file. On an error the file stays open.
func LockFile(ctx context.Context, f *os.File, mode Mode) error {
	if ctx.Done() == nil {
		return flock(f, int(mode)) // nothing ends the wait: the kernel wakes it at once
	}
	for wait := firstPause; ; wait = min(2*wait, maxPause) {
		err := TryLockFile(f, mode)
		if !errors.Is(err, ErrBusy) {
			return err
		}
		if err := pause.For(ctx, wait); err != nil {
			return fmt.Errorf("wait for the lock of %s: %w", f.Name(), err)
		}
	}
}

// TryLockFile is LockFile that does not wait: a held lock is ErrBusy.
func TryLockFile(f *os.File, mode Mode) error { return flock(f, int(mode)|syscall.LOCK_NB) }

// Unlock frees the lock and closes the file. It returns no error, so that nobody has to drop one: a held lock is always
// freed, unless f is closed already, and by then the work under the lock is done. Whoever writes into the locked file
// itself learns of a failed write from f.Sync before Unlock.
func Unlock(f *os.File) {
	defer f.Close()
	for {
		if err := sysFlock(int(f.Fd()), syscall.LOCK_UN); !errors.Is(err, syscall.EINTR) {
			return
		}
	}
}

// SamePath reports whether path still leads to the open file f: false when it was removed or replaced.
func SamePath(f *os.File, path string) (bool, error) {
	opened, err := f.Stat()
	if err != nil {
		return false, fmt.Errorf("stat the open file: %w", err)
	}
	there, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat the path of the open file: %w", err)
	}
	return os.SameFile(opened, there), nil
}

func flock(f *os.File, how int) error {
	for {
		err := sysFlock(int(f.Fd()), how)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, syscall.EINTR): // a signal has cut the wait
		case errors.Is(err, syscall.EWOULDBLOCK):
			return fmt.Errorf("lock %s: %w", f.Name(), ErrBusy)
		default:
			return fmt.Errorf("lock %s: %w", f.Name(), err)
		}
	}
}
