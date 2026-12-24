//go:build linux

package proc

import (
	"os"
	"os/exec"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDrainScansTheGroupAfterALeaderSlowToEnd(t *testing.T) {
	start := func(pgid int) *exec.Cmd {
		cmd := exec.Command("sleep", "30")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: pgid}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := StopChild(cmd.Process.Pid, 0, nil); err != nil {
				t.Errorf("stop the test process: %v", err)
			}
			_ = cmd.Wait()
		})
		return cmd
	}
	leader := start(0).Process.Pid
	straggler := start(leader).Process.Pid
	// The mark alone, without the signal: the leader outlasts the wait for it.
	var failures stopFailures
	drainCommandTargets("/proc", os.Getpid(), leader, map[int]signalMark{leader: {sig: unix.SIGKILL}}, &failures)
	if err := failures.err(); err != nil {
		t.Error(err)
	}
	waitForGoneOrZombie(t, straggler)
}
