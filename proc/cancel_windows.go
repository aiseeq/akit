//go:build windows

package proc

import (
	"os/exec"
	"syscall"
	"time"
)

// CancelByStop installs StopCmd as cmd's cancellation handler; call it before Start. On Windows StopCmd ends the direct
// child only: there are no process groups to walk and no signal to send first. Grace is checked the same way as on Linux,
// and a zero grace ends the process at once.
func CancelByStop(cmd *exec.Cmd, grace time.Duration, sig syscall.Signal) error {
	return installCancelByStop(cmd, grace, sig, StopCmd)
}

// CancelByStopWithObserver is CancelByStop that reports the degradation flag and the error when the cancellation runs.
// The flag is always false here: the direct child is the only target, so there is no fallback to degrade to.
func CancelByStopWithObserver(cmd *exec.Cmd, grace time.Duration, sig syscall.Signal, observer func(bool, error)) error {
	return installCancelByStopWithObserver(cmd, grace, sig, StopCmd, observer)
}
