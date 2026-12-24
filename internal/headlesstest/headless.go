//go:build linux

// Package headlesstest gives tests a process whose main thread has exited while
// its other threads run on: the kernel shows such a process as a zombie.
package headlesstest

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/aiseeq/akit/v2/proc"
)

const env = "AKIT_TEST_HEADLESS"

// lifetime ends a process that its test has left behind.
const lifetime = 30 * time.Second

// Only init is sure to run on the main thread.
func init() {
	if os.Getenv(env) == "" {
		return
	}
	if err := os.Unsetenv(env); err != nil {
		panic(err)
	}
	if len(os.Args) > 2 { // the first one is -test.run
		if err := exec.Command(os.Args[2], os.Args[3:]...).Start(); err != nil {
			panic(err)
		}
	}
	go func() {
		time.Sleep(lifetime)
		os.Exit(1)
	}()
	// Not RawSyscall: that one would keep the only P of GOMAXPROCS=1, and the
	// lifetime would never end.
	_, _, err := unix.Syscall(unix.SYS_EXIT, 0, 0, 0)
	panic(err)
}

// Start runs the test binary as a process without its main thread, the parent
// of the command args if there are any, and returns once the kernel shows it so.
// The test's end stops the process with its child.
func Start(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$") // no tests over again, should it ever get past init
	cmd.Args = append(cmd.Args, args...)
	cmd.Env = append(os.Environ(), env+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState != nil {
			return
		}
		if _, err := proc.StopChildGroup(cmd, 0, syscall.SIGKILL); err != nil {
			t.Errorf("stop the process without its main thread: %v", err)
		}
		var exit *exec.ExitError
		if err := cmd.Wait(); err != nil && !errors.As(err, &exit) {
			t.Error(err)
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		stat, err := proc.ReadStat("/proc", cmd.Process.Pid)
		if err != nil {
			t.Fatal(err)
		}
		if stat.State == "Z" && stat.Threads > 1 {
			return cmd
		}
		if time.Now().After(deadline) {
			t.Fatalf("the process keeps its main thread: %+v", stat)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
