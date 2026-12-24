//go:build linux

package main

import (
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/internal/headlesstest"
	"github.com/aiseeq/akit/v2/proc"
)

func TestExitWaitsForAProcessWithoutItsMainThread(t *testing.T) {
	cmd := headlesstest.Start(t)
	pid := strconv.Itoa(cmd.Process.Pid)
	if code, out, _ := wfor(t, "exit", pid, "--timeout", "300ms"); code != exitTimeout || !strings.Contains(out, "running: "+pid) {
		t.Fatalf("code %d while other threads run: %s", code, out)
	}
	later(t, 100*time.Millisecond, func() error { return proc.SignalChild(cmd.Process.Pid, syscall.SIGKILL) })
	if code, out, _ := wfor(t, "exit", pid, "--timeout", "20s"); code != 0 {
		t.Errorf("code %d after the process was killed and before it is reaped: %s", code, out)
	}
}
