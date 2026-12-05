//go:build linux

package proc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// ownUnitFakePidfds stands in for pidfd_open with pipes: a process polls as
// live while the write end of its pipe is open and as exited once exit closes
// it. No real process is opened or signaled.
type ownUnitFakePidfds struct {
	writers map[int][]int
	exited  map[int]bool
}

func stubOwnUnitPidfds(t *testing.T) *ownUnitFakePidfds {
	t.Helper()
	f := &ownUnitFakePidfds{writers: map[int][]int{}, exited: map[int]bool{}}
	old := openProcessPidfd
	openProcessPidfd = func(pid, _ int) (int, error) {
		fds := []int{0, 0}
		if err := unix.Pipe2(fds, unix.O_CLOEXEC); err != nil {
			return -1, err
		}
		if f.exited[pid] {
			_ = unix.Close(fds[1])
		} else {
			f.writers[pid] = append(f.writers[pid], fds[1])
		}
		return fds[0], nil
	}
	t.Cleanup(func() {
		openProcessPidfd = old
		for pid := range f.writers {
			f.exit(pid)
		}
	})
	return f
}

// exit makes every handle opened for pid poll as exited, and later opens too.
func (f *ownUnitFakePidfds) exit(pid int) {
	for _, fd := range f.writers[pid] {
		_ = unix.Close(fd)
	}
	delete(f.writers, pid)
	f.exited[pid] = true
}

type ownUnitSentSignal struct {
	pid   int
	start string
	sig   unix.Signal
}

// recordOwnUnitSignals replaces the signal call: it records each signal with
// the start time of the pinned process and runs onSignal, which plays the
// process's reaction in the fake /proc.
func recordOwnUnitSignals(t *testing.T, onSignal func(pid int, sig unix.Signal)) *[]ownUnitSentSignal {
	t.Helper()
	old := signalProcess
	var sent []ownUnitSentSignal
	signalProcess = func(pid int, p *trackedProcess, sig unix.Signal) error {
		sent = append(sent, ownUnitSentSignal{pid: pid, start: p.start, sig: sig})
		if onSignal != nil {
			onSignal(pid, sig)
		}
		return nil
	}
	t.Cleanup(func() { signalProcess = old })
	return &sent
}

func ownUnitSignalsOf(sent []ownUnitSentSignal, sig unix.Signal) []ownUnitSentSignal {
	var out []ownUnitSentSignal
	for _, s := range sent {
		if s.sig == sig {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b ownUnitSentSignal) int { return a.pid - b.pid })
	return out
}

func addOwnUnitTestProcess(t *testing.T, procRoot string, pid, ppid, uid int, cg, start string) {
	t.Helper()
	fakeStatStart(t, procRoot, pid, ppid, "sleep", start)
	writeTestFile(t, filepath.Join(procRoot, strconv.Itoa(pid), "status"), fmt.Sprintf("Name:\tsleep\nTgid:\t%d\nUid:\t%d\t%d\t%d\t%d\n", pid, uid, uid, uid, uid))
	writeTestFile(t, filepath.Join(procRoot, strconv.Itoa(pid), "cgroup"), "0::"+cg+"\n")
}

// The fixture for target 500: 501 is its child, 502 a sibling outside its
// tree, 503 its child under another uid; caller 600 under manager 3431.
const ownUnitTestCG = "/user.slice/user-1000.slice/user@1000.service/agents.slice/agent-demo-99.scope"

func TestStopOwnUnitFinalKillRechecksPinnedMember(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, procRoot string)
	}{
		{name: "left the unit cgroup", change: func(t *testing.T, procRoot string) {
			writeTestFile(t, filepath.Join(procRoot, "501", "cgroup"), "0::/user.slice/user-1000.slice/user@1000.service/app.slice/other.scope\n")
		}},
		{name: "changed uid", change: func(t *testing.T, procRoot string) {
			writeTestFile(t, filepath.Join(procRoot, "501", "status"), "Name:\tsleep\nTgid:\t501\nUid:\t2000\t2000\t2000\t2000\n")
		}},
		{name: "PID reused", change: func(t *testing.T, procRoot string) {
			fakeStatStart(t, procRoot, 501, 3431, "reused", "999")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			procRoot, cgRoot := ownUnitFixture(t, "agent-demo-99.scope", "", 500, 600, 3431, 1000)
			pidfds := stubOwnUnitPidfds(t)
			sent := recordOwnUnitSignals(t, func(pid int, sig unix.Signal) {
				switch {
				case sig != unix.SIGTERM:
				case pid == 500:
					pidfds.exit(500)
				case pid == 501:
					tc.change(t, procRoot)
				}
			})
			result, err := stopOwnUnit(procRoot, cgRoot, 600, 500, 1000, 30*time.Millisecond, syscall.SIGTERM)
			if err != nil || result.Signaled != 2 || result.Killed != 0 {
				t.Fatalf("stopOwnUnit = (%+v, %v); want 2 signaled, none killed, no error", result, err)
			}
			if kills := ownUnitSignalsOf(*sent, unix.SIGKILL); len(kills) != 0 {
				t.Fatalf("final SIGKILL sent to %+v; want none to a pinned process that no longer passes the member check", kills)
			}
		})
	}
}

func TestStopOwnUnitEndsEarlyWhenPinnedProcessesExit(t *testing.T) {
	procRoot, cgRoot := ownUnitFixture(t, "agent-demo-99.scope", "", 500, 600, 3431, 1000)
	pidfds := stubOwnUnitPidfds(t)
	// The processes exit on SIGTERM; their /proc entries stay, as for zombies
	// not yet reaped by the manager.
	sent := recordOwnUnitSignals(t, func(pid int, sig unix.Signal) {
		if sig == unix.SIGTERM {
			pidfds.exit(pid)
		}
	})
	grace := 3 * time.Second
	started := time.Now()
	result, err := stopOwnUnit(procRoot, cgRoot, 600, 500, 1000, grace, syscall.SIGTERM)
	elapsed := time.Since(started)
	if err != nil || result.Signaled != 2 || result.Killed != 0 {
		t.Fatalf("stopOwnUnit = (%+v, %v); want 2 signaled, none killed, no error", result, err)
	}
	if kills := ownUnitSignalsOf(*sent, unix.SIGKILL); len(kills) != 0 {
		t.Fatalf("final SIGKILL sent to %+v; want none to exited processes", kills)
	}
	if elapsed >= grace {
		t.Fatalf("stopOwnUnit took %s; want return before the %s grace once every pinned process exited", elapsed, grace)
	}
}

func TestStopOwnUnitFinalKillReachesPinnedChildAfterTargetExits(t *testing.T) {
	procRoot, cgRoot := ownUnitFixture(t, "agent-demo-99.scope", "", 500, 600, 3431, 1000)
	pidfds := stubOwnUnitPidfds(t)
	// The target exits on SIGTERM and is reaped; its child ignores SIGTERM and
	// is adopted by the manager, so a new scan no longer finds it under the
	// target. Only the pinned handle still reaches it.
	sent := recordOwnUnitSignals(t, func(pid int, sig unix.Signal) {
		if sig != unix.SIGTERM || pid != 500 {
			return
		}
		pidfds.exit(500)
		if err := os.RemoveAll(filepath.Join(procRoot, "500")); err != nil {
			t.Error(err)
		}
		fakeStatStart(t, procRoot, 501, 3431, "sleep", "42")
	})
	result, err := stopOwnUnit(procRoot, cgRoot, 600, 500, 1000, 30*time.Millisecond, syscall.SIGTERM)
	if err != nil || result.Signaled != 2 || result.Killed != 1 {
		t.Fatalf("stopOwnUnit = (%+v, %v); want 2 signaled, 1 killed, no error", result, err)
	}
	want := []ownUnitSentSignal{{pid: 501, start: "42", sig: unix.SIGKILL}}
	if kills := ownUnitSignalsOf(*sent, unix.SIGKILL); !slices.Equal(kills, want) {
		t.Fatalf("final SIGKILL sent to %+v; want %+v", kills, want)
	}
}

func TestStopOwnUnitIgnoresProcessReusingTargetPID(t *testing.T) {
	procRoot, cgRoot := ownUnitFixture(t, "agent-demo-99.scope", "", 500, 600, 3431, 1000)
	// The child's start differs from the target's, so a check of the wrong end
	// of the ancestry chain does not pass by coincidence.
	fakeStatStart(t, procRoot, 501, 500, "sleep", "43")
	pidfds := stubOwnUnitPidfds(t)
	// The target exits on SIGTERM and its PID goes to a new process under the
	// same manager, in the same cgroup and uid, with a child of its own. The
	// original child ignores SIGTERM, so the stop keeps rescanning during grace
	// and then kills it through its pinned handle.
	sent := recordOwnUnitSignals(t, func(pid int, sig unix.Signal) {
		if sig != unix.SIGTERM || pid != 500 {
			return
		}
		pidfds.exit(500)
		delete(pidfds.exited, 500)
		fakeStatStart(t, procRoot, 500, 3431, "sleep", "999")
		addOwnUnitTestProcess(t, procRoot, 504, 500, 1000, ownUnitTestCG, "1000")
		writeTestFile(t, filepath.Join(cgRoot, ownUnitTestCG[1:], "cgroup.procs"), "500\n501\n502\n503\n504\n")
	})
	result, err := stopOwnUnit(procRoot, cgRoot, 600, 500, 1000, 300*time.Millisecond, syscall.SIGTERM)
	if err != nil || result.Signaled != 2 || result.Killed != 1 {
		t.Fatalf("stopOwnUnit = (%+v, %v); want 2 signaled, 1 killed, no error", result, err)
	}
	want := []ownUnitSentSignal{
		{pid: 500, start: "42", sig: unix.SIGTERM},
		{pid: 501, start: "43", sig: unix.SIGTERM},
		{pid: 501, start: "43", sig: unix.SIGKILL},
	}
	if !slices.Equal(*sent, want) {
		t.Fatalf("signals = %+v; want only the original target and its child %+v", *sent, want)
	}
}

func TestOwnUnitScanAndOpenRequireRecordedTargetStart(t *testing.T) {
	procRoot, cgRoot := ownUnitFixture(t, "agent-demo-99.scope", "", 500, 600, 3431, 1000)
	fakeStatStart(t, procRoot, 501, 500, "sleep", "43")
	stubOwnUnitPidfds(t)
	pids, err := ownUnitDescendantPIDs(procRoot, cgRoot, 600, 500, "42", ownUnitTestCG, 0, 1000)
	if err != nil || !slices.Equal(pids, []int{500, 501}) {
		t.Fatalf("scan with the recorded target start = (%v, %v); want [500 501]", pids, err)
	}
	pids, err = ownUnitDescendantPIDs(procRoot, cgRoot, 600, 500, "41", ownUnitTestCG, 0, 1000)
	if err != nil || len(pids) != 0 {
		t.Fatalf("scan with another target start = (%v, %v); want no processes", pids, err)
	}
	for _, pid := range []int{500, 501} {
		entry, err := ownUnitDescendantTarget(procRoot, 600, 500, "41", pid, ownUnitTestCG, 0, 1000)
		if entry != nil {
			_ = unix.Close(entry.tracked.fd)
		}
		if !errors.Is(err, errStopTargetChanged) {
			t.Fatalf("open PID %d with another target start error = %v; want errStopTargetChanged", pid, err)
		}
	}
}
