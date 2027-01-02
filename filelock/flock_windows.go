//go:build windows

package filelock

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// LockFileEx tells shared from exclusive, and whether to wait, in the flags of its overlapped struct; the range is
// the whole file whatever its size is, as flock locks the whole file too.
const (
	modeShared    = 1 // LOCKFILE_FAIL_IMMEDIATELY is not a mode, so the values are the package's own
	modeExclusive = 2

	lockfileFailImmediately = 0x00000001
	lockfileExclusiveFlag   = 0x00000002
)

// sysLockFileEx is the system call; tests replace it to see the calls and fail them.
var sysLockFileEx = windows.LockFileEx

var sysUnlockFileEx = windows.UnlockFileEx

// errLockNotLocked is what UnlockFileEx reports of a file that holds no lock: ERROR_NOT_LOCKED (158).
var errLockNotLocked = windows.ERROR_NOT_LOCKED

// lockFD takes the lock of the open file, without waiting when try is set; a held lock is then an error wrapping ErrBusy.
// A blocking LockFileEx returns ERROR_IO_PENDING at once and is waited for here, so the caller sees one call.
func lockFD(f *os.File, mode Mode, try bool) error {
	var flags uint32 = lockfileExclusiveFlag
	if mode == modeShared {
		flags = 0
	}
	if try {
		flags |= lockfileFailImmediately
	}
	var ol windows.Overlapped
	for {
		err := sysLockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &ol)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, windows.ERROR_IO_PENDING):
			// A blocking call on a synchronous handle: the wait is over when the call returns, so this is a miss of the
			// lock and not a pending one. It is reported as busy for the caller to try again through LockFile.
			return fmt.Errorf("lock %s: %w", f.Name(), ErrBusy)
		case errors.Is(err, windows.ERROR_LOCK_VIOLATION):
			return fmt.Errorf("lock %s: %w", f.Name(), ErrBusy)
		default:
			return fmt.Errorf("lock %s: %w", f.Name(), err)
		}
	}
}

// unlockFD frees the lock of the open file. A held lock is always freed, so the error is dropped: whoever needs to know
// of a failed write learns of it from Sync before Unlock.
func unlockFD(f *os.File) {
	var ol windows.Overlapped
	_ = sysUnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ol)
}
