//go:build windows

package proc

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// fileUID: Windows keeps no owner uid on a file the way /proc keeps it on a process directory; the owner of a process is
// read from its token, and this package does not go there. The caller then leaves the uid of the process unset.
func fileUID(fi os.FileInfo) (int, bool) {
	return -1, false
}

// noSuchProcess is what the Windows API reports of a process that is gone: ERROR_INVALID_PARAMETER from OpenProcess.
func noSuchProcess(err error) bool {
	return errors.Is(err, windows.ERROR_INVALID_PARAMETER) || errors.Is(err, os.ErrProcessDone)
}
