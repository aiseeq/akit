//go:build unix

package filelock

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

const (
	modeShared    = syscall.LOCK_SH
	modeExclusive = syscall.LOCK_EX
)

// sysFlock is the system call; tests replace it to see the calls and fail them.
var sysFlock = syscall.Flock

// lockFD takes the lock of the open file, without waiting when try is set; a held lock is then an error wrapping ErrBusy.
// A signal that cuts a blocking wait makes it start again: the lock is still wanted.
func lockFD(f *os.File, mode Mode, try bool) error {
	how := int(mode)
	if try {
		how |= syscall.LOCK_NB
	}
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

// unlockFD frees the lock of the open file. A held lock is always freed, so the error is dropped: whoever needs to know
// of a failed write learns of it from Sync before Unlock.
func unlockFD(f *os.File) {
	for {
		if err := sysFlock(int(f.Fd()), syscall.LOCK_UN); !errors.Is(err, syscall.EINTR) {
			return
		}
	}
}
