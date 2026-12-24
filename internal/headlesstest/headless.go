//go:build linux

// Package headlesstest gives tests a process whose main thread has exited while
// its other threads run on: the kernel shows such a process as a zombie.
package headlesstest

import (
	"os"
	"os/exec"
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
	if len(os.Args) > 1 {
		if err := exec.Command(os.Args[1], os.Args[2:]...).Start(); err != nil {
			panic(err)
		}
	}
	go func() {
		time.Sleep(lifetime)
		os.Exit(1)
	}()
	_, _, err := unix.RawSyscall(unix.SYS_EXIT, 0, 0, 0)
	panic(err)
}

// Start runs the test binary as a process without its main thread, the parent
// of the command args if there are any, and returns once the kernel shows it so.
// The test's end kills the process, not its child.
func Start(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), env+"=1")
	cmd.SysProcAttr = &unix.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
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
