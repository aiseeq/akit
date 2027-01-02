//go:build windows

package proc

import (
	"os"
	"syscall"
)

// exitSignalCode ends the process; tests replace it.
var exitSignalCode = os.Exit

// exitWithSignal: Windows has no POSIX signals to send to itself, so the process ends with the code the parent expects
// of a child that died from sig — 128+sig — as the package documents for every platform outside Linux.
func exitWithSignal(sig syscall.Signal) {
	exitSignalCode(128 + int(sig))
}
