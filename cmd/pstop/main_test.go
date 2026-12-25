package main

import (
	"bytes"
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/proc"
	"golang.org/x/sys/unix"
)

func TestRunOwnUnitFlagRoutesToOwnUnitAction(t *testing.T) {
	oldOwn, oldShell := stopOwnUnitAction, stopFromShellAction
	defer func() { stopOwnUnitAction, stopFromShellAction = oldOwn, oldShell }()
	calls := 0
	stopOwnUnitAction = func(pid int, grace time.Duration, sig syscall.Signal) (proc.StopResult, error) {
		calls++
		if pid != 77 || grace != 1500*time.Millisecond || sig != syscall.SIGKILL {
			t.Fatalf("own-unit args = (%d, %s, %s)", pid, grace, unix.SignalName(unix.Signal(sig)))
		}
		return proc.StopResult{AlreadyExited: true}, nil
	}
	stopFromShellAction = func(int, time.Duration, unix.Signal) (proc.StopResult, error) {
		t.Fatal("--own-unit routed through StopFromShell")
		return proc.StopResult{}, nil
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"--own-unit", "--grace", "1500ms", "--signal", "KILL", "77"}, &stdout, &stderr)
	if code != 0 || calls != 1 || stdout.String() != "pstop: 77 already exited\n" || stderr.Len() != 0 {
		t.Fatalf("run = code %d, calls %d, stdout %q, stderr %q", code, calls, stdout.String(), stderr.String())
	}
}

// A call that names no process stops none, and its exit code says that nothing was stopped.
func TestRunRefusesBadArguments(t *testing.T) {
	oldShell := stopFromShellAction
	defer func() { stopFromShellAction = oldShell }()
	stopFromShellAction = func(pid int, _ time.Duration, _ unix.Signal) (proc.StopResult, error) {
		t.Errorf("stopped %d", pid)
		return proc.StopResult{}, nil
	}
	for _, args := range [][]string{{}, {"77", "78"}, {"name"}, {"--signal", "NOTASIGNAL", "77"}, {"--unknown", "77"}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code == 0 || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Errorf("%q: code %d, stdout %q, stderr %q", args, code, stdout.String(), stderr.String())
		}
	}
}

// The report and the exit code say what became of the tree: a kill, a stop that may have left descendants, a failure
// halfway through.
func TestRunReportsTheStop(t *testing.T) {
	oldShell := stopFromShellAction
	defer func() { stopFromShellAction = oldShell }()
	for name, tc := range map[string]struct {
		result         proc.StopResult
		err            error
		code           int
		stdout, stderr string
	}{
		"exited":           {stdout: "pstop: 77 exited after SIGTERM in "},
		"already exited":   {result: proc.StopResult{AlreadyExited: true}, stdout: "pstop: 77 already exited\n"},
		"killed":           {result: proc.StopResult{Killed: 2}, stdout: "pstop: 77 killed 2 processes after 2s grace\n"},
		"degraded":         {result: proc.StopResult{Degraded: true}, stdout: "pstop: 77 exited", stderr: "pstop: degraded stop; descendants may remain\n"},
		"failed":           {err: errors.New("no access"), code: 1, stderr: "pstop: no access\n"},
		"failed on a kill": {result: proc.StopResult{Killed: 1}, err: errors.New("one is left"), code: 1, stdout: "pstop: 77 killed 1 process after 2s grace\n", stderr: "pstop: one is left\n"},
	} {
		t.Run(name, func(t *testing.T) {
			stopFromShellAction = func(pid int, grace time.Duration, sig unix.Signal) (proc.StopResult, error) {
				if pid != 77 || grace != 2*time.Second || sig != unix.SIGTERM {
					t.Errorf("stop of (%d, %s, %s), want 77 with the defaults", pid, grace, unix.SignalName(sig))
				}
				return tc.result, tc.err
			}
			var stdout, stderr bytes.Buffer
			code := run([]string{"77"}, &stdout, &stderr)
			if code != tc.code || !strings.HasPrefix(stdout.String(), tc.stdout) || (tc.stdout == "") != (stdout.Len() == 0) || stderr.String() != tc.stderr {
				t.Errorf("code %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestParseSignal(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  unix.Signal
	}{{"TERM", unix.SIGTERM}, {"sigterm", unix.SIGTERM}, {"9", unix.SIGKILL}} {
		got, err := parseSignal(tc.input)
		if err != nil || got != tc.want {
			t.Errorf("%s: %v %v", tc.input, got, err)
		}
	}
	for _, s := range []string{"0", "-1", "65", "NOTASIGNAL"} {
		if _, err := parseSignal(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestKilledLine(t *testing.T) {
	for killed, want := range map[int]string{
		1: "pstop: 7 killed 1 process after 2s grace",
		3: "pstop: 7 killed 3 processes after 2s grace",
	} {
		if got := killedLine(7, killed, 2*time.Second); got != want {
			t.Errorf("killed %d: %q, want %q", killed, got, want)
		}
	}
}
