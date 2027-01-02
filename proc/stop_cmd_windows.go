//go:build windows

package proc

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// StopCmd ends cmd's direct process. On Linux it first signals the whole group and walks the descendants; on Windows
// there is no group and no descendant tree to inspect, so the direct child is killed and the result says so. A process
// that has exited already is reported through os.ErrProcessDone, as on Linux.
func StopCmd(cmd *exec.Cmd, grace time.Duration, sig syscall.Signal) (StopResult, error) {
	if grace < 0 || grace > 24*time.Hour {
		return StopResult{}, errors.New("grace must be between 0 and 24h")
	}
	return killValidatedCmd(cmd, syscall.SIGKILL)
}
