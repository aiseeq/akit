package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/proc"
	"golang.org/x/sys/unix"
)

const (
	mineSession  = "11111111-0000-4000-8000-000000000001"
	otherSession = "22222222-0000-4000-8000-000000000002"
)

// fakeProc lays out a /proc tree: an agent (10) under a service manager (5) and processes given by the test.
func fakeProc(t *testing.T, procs ...fakeProcess) string {
	t.Helper()
	root := t.TempDir()
	for _, p := range append([]fakeProcess{{1, 0, "systemd", ""}, {5, 1, "systemd", ""}, {10, 5, "agent", "/dev/pts/1"}}, procs...) {
		dir := filepath.Join(root, strconv.Itoa(p.pid))
		if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		stat := fmt.Sprintf("%d (%s) S %d %d %d %s\n", p.pid, p.comm, p.ppid, p.pid, p.pid, strings.Repeat("0 ", 45))
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
		if p.out != "" {
			if err := os.Symlink(p.out, filepath.Join(dir, "fd", "1")); err != nil {
				t.Fatal(err)
			}
		}
	}
	return root
}

type fakeProcess struct {
	pid, ppid int
	comm, out string
}

func outputOf(session, task string) string {
	return "/tmp/agent/project/" + session + "/tasks/" + task + ".output"
}

func TestTaskAdvice(t *testing.T) {
	for _, tc := range []struct {
		name    string
		procs   []fakeProcess
		session string
		want    []string // "" alone: no advice
		not     []string
	}{
		{"own task", []fakeProcess{{20, 10, "bash", outputOf(mineSession, "b1")}, {77, 20, "sleep", outputOf(mineSession, "b1")}}, mineSession,
			[]string{"task b1 of this session", "TaskStop", "task_id b1", "the whole task", "if you started it", "without TaskStop gives the task_id to the agent that launched it"}, []string{"--own-unit"}},
		{"redirected output", []fakeProcess{{20, 10, "bash", outputOf(mineSession, "b1")}, {77, 20, "sleep", "/tmp/log"}}, mineSession,
			[]string{"task_id b1"}, nil},
		{"deleted output file", []fakeProcess{{20, 10, "bash", outputOf(mineSession, "b1") + " (deleted)"}, {77, 20, "sleep", "/tmp/log"}}, mineSession,
			[]string{"task_id b1"}, nil},
		{"another session", []fakeProcess{{20, 10, "bash", outputOf(otherSession, "b2")}, {77, 20, "sleep", outputOf(otherSession, "b2")}}, mineSession,
			[]string{"task b2", "another session, " + otherSession, "leave it"}, []string{"TaskStop", "--own-unit"}},
		{"orphan of another session", []fakeProcess{{77, 5, "sleep", outputOf(otherSession, "b2")}}, mineSession,
			[]string{"another session, " + otherSession}, []string{"TaskStop", "--own-unit"}},
		{"unknown caller", []fakeProcess{{20, 10, "bash", outputOf(otherSession, "b2")}, {77, 20, "sleep", "/tmp/log"}}, "",
			[]string{"task b2 of session " + otherSession}, []string{"TaskStop", "--own-unit", "this session"}},
		{"own orphan", []fakeProcess{{77, 5, "sleep", outputOf(mineSession, "b1")}}, mineSession,
			[]string{"task b1 of this session", "parent has exited", "if you started it", "pstop --own-unit 77"}, []string{"TaskStop"}},
		{"nested agent", []fakeProcess{{20, 10, "bash", outputOf(mineSession, "b1")}, {30, 20, "agent", outputOf(mineSession, "b1")},
			{40, 30, "bash", outputOf(otherSession, "b2")}, {77, 40, "sleep", "/tmp/log"}}, mineSession,
			[]string{"task b2", "another session"}, []string{"TaskStop"}},
		{"deep below the shell", []fakeProcess{{20, 10, "bash", outputOf(mineSession, "b1")}, {30, 20, "make", "/tmp/log"}, {40, 30, "sh", "/tmp/log"},
			{77, 40, "sleep", "/tmp/log"}}, mineSession, []string{"task_id b1"}, nil},
		{"child of an own orphan", []fakeProcess{{30, 5, "bash", outputOf(mineSession, "b1")}, {77, 30, "sleep", outputOf(mineSession, "b1")}}, mineSession,
			[]string{"parent has exited", "pstop --own-unit 77"}, []string{"TaskStop"}},
		{"closed output", []fakeProcess{{20, 10, "bash", "/dev/pts/1"}, {77, 20, "sleep", ""}}, mineSession, []string{""}, nil},
		{"output of another program", []fakeProcess{{20, 10, "bash", "/srv/" + mineSession + "/logs/b1.output"},
			{77, 20, "sleep", "/srv/" + mineSession + "/tasks/.output"}}, mineSession, []string{""}, nil},
		{"no task", []fakeProcess{{20, 10, "bash", "/dev/pts/1"}, {77, 20, "sleep", "/var/tasks/x.log"}}, mineSession, []string{""}, nil},
		{"gone", nil, mineSession, []string{""}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := taskAdvice(fakeProc(t, tc.procs...), 77, tc.session, false)
			if tc.want[0] == "" && got != "" {
				t.Errorf("advice without a task: %q", got)
			}
			for _, s := range tc.want {
				if !strings.Contains(got, s) {
					t.Errorf("no %q in %q", s, got)
				}
			}
			for _, s := range tc.not {
				if strings.Contains(got, s) {
					t.Errorf("%q in %q", s, got)
				}
			}
		})
	}
}

// The rule decides alone: the refusal only gets longer, and --own-unit is never tried without its flag.
func TestRefusalNamesTheTask(t *testing.T) {
	oldOwn, oldShell, oldRoot := stopOwnUnitAction, stopFromShellAction, procRoot
	defer func() { stopOwnUnitAction, stopFromShellAction, procRoot = oldOwn, oldShell, oldRoot }()
	procRoot = fakeProc(t, fakeProcess{20, 10, "bash", outputOf(otherSession, "b2")}, fakeProcess{77, 20, "sleep", "/tmp/log"})
	t.Setenv("CLAUDE_CODE_SESSION_ID", mineSession)
	stopOwnUnitAction = func(int, time.Duration, unix.Signal) (proc.StopResult, error) {
		t.Error("--own-unit tried without the flag")
		return proc.StopResult{}, nil
	}
	notDescendant := fmt.Errorf("PID 77 %w", proc.ErrNotDescendant)
	for _, tc := range []struct {
		err  error
		want string
	}{
		{notDescendant, "pstop: PID 77 is not a permitted descendant; it belongs to background task b2 of another session, " + otherSession + ": leave it to that session\n"},
		{fmt.Errorf("signal 77: %w", unix.EPERM), "pstop: signal 77: operation not permitted\n"},
	} {
		stopFromShellAction = func(int, time.Duration, unix.Signal) (proc.StopResult, error) { return proc.StopResult{}, tc.err }
		var stdout, stderr bytes.Buffer
		if code := run([]string{"77"}, &stdout, &stderr); code != 1 || stdout.Len() != 0 || stderr.String() != tc.want {
			t.Errorf("run = %d, stdout %q, stderr %q, want %q", code, stdout.String(), stderr.String(), tc.want)
		}
	}
}

// A process that cannot be asked is not passed off as one without a task; the task told by another one stands.
func TestTaskAdviceSaysWhenItCannotTell(t *testing.T) {
	task := outputOf(mineSession, "b1")
	for _, tc := range []struct {
		name               string
		shellOut, ownOut   string
		unreadable, broken string // the process whose output, or whose stat, cannot be read
		want               string
	}{
		{"own output", "/dev/pts/1", "", "77", "", "unknown: output of PID 77: "},
		{"own output below a task", task, "", "77", "", "task_id b1"},
		{"output above a task", "", task, "20", "", "task_id b1"},
		{"stat above", "", "/dev/pts/1", "", "20", "unknown: "},
		{"stat above a task", "", task, "", "20", "task_id b1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := fakeProc(t, fakeProcess{20, 10, "bash", tc.shellOut}, fakeProcess{77, 20, "sleep", tc.ownOut})
			bad := filepath.Join(root, tc.broken, "stat")
			if tc.unreadable != "" {
				bad = filepath.Join(root, tc.unreadable, "fd", "1") // not a link: readlink fails
			}
			if err := os.WriteFile(bad, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if got := taskAdvice(root, 77, mineSession, false); !strings.Contains(got, tc.want) {
				t.Errorf("advice = %q, want %q in it", got, tc.want)
			}
		})
	}
}

func TestRefusalWithoutOwnSession(t *testing.T) {
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	root := fakeProc(t, fakeProcess{20, 10, "bash", outputOf(otherSession, "b2")}, fakeProcess{77, 20, "sleep", ""})
	if got := refusal(root, 77, proc.ErrNotDescendant); !errors.Is(got, proc.ErrNotDescendant) ||
		!strings.Contains(got.Error(), "of session "+otherSession) || strings.Contains(got.Error(), "TaskStop") {
		t.Errorf("unknown caller: %v", got)
	}
}

// --own-unit refuses a process whose shell still runs: the answer names the task that TaskStop stops. After its own
// refusal --own-unit is not the advice again.
func TestOwnUnitRefusalNamesTheTask(t *testing.T) {
	oldOwn, oldRoot := stopOwnUnitAction, procRoot
	defer func() { stopOwnUnitAction, procRoot = oldOwn, oldRoot }()
	t.Setenv("CLAUDE_CODE_SESSION_ID", mineSession)
	stopOwnUnitAction = func(int, time.Duration, unix.Signal) (proc.StopResult, error) {
		return proc.StopResult{}, fmt.Errorf("%w: reason", proc.ErrOwnUnitIneligible)
	}
	stderrOf := func(procs ...fakeProcess) string {
		procRoot = fakeProc(t, procs...)
		var stdout, stderr bytes.Buffer
		if code := run([]string{"--own-unit", "77"}, &stdout, &stderr); code != 1 || stdout.Len() != 0 {
			t.Errorf("run = %d, stdout %q", code, stdout.String())
		}
		return stderr.String()
	}
	got := stderrOf(fakeProcess{20, 10, "bash", outputOf(mineSession, "b1")}, fakeProcess{77, 20, "sleep", "/tmp/log"})
	if !strings.Contains(got, "reason; it belongs to background task b1") || !strings.Contains(got, "TaskStop") {
		t.Errorf("a process of a running task: %q", got)
	}
	oldSelf := self
	defer func() { self = oldSelf }()
	self = 90
	call := []fakeProcess{{20, 10, "bash", outputOf(mineSession, "b1")}, {90, 20, "pstop", "/tmp/log"}}
	got = stderrOf(append(call, fakeProcess{77, 20, "sleep", "/tmp/log"})...)
	if !strings.Contains(got, "pstop 77, without --own-unit") || strings.Contains(got, "TaskStop") {
		t.Errorf("a process of the same call: %q", got)
	}
	got = stderrOf(fakeProcess{77, 10, "bash", outputOf(mineSession, "b1")}, fakeProcess{90, 77, "pstop", "/tmp/log"})
	if want := "pstop: process is not eligible for own-unit stop: reason\n"; got != want {
		t.Errorf("an ancestor: %q, want %q", got, want)
	}
	got = stderrOf(fakeProcess{77, 5, "sleep", outputOf(mineSession, "b1")})
	if want := "pstop: process is not eligible for own-unit stop: reason\n"; got != want {
		t.Errorf("a process without a parent: %q, want %q", got, want)
	}
}
