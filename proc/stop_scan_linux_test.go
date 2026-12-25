//go:build linux

package proc

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"

	"golang.org/x/sys/unix"
)

// scanTree is a fake /proc of a caller (10) and the session of its child 20, whose main thread has exited while another
// one runs on. The session holds the usual worker, a process without its main thread, a service manager and a zombie, and
// a chain of descendants long enough that one walk over them in random order does not find them all.
func scanTree(t *testing.T) (root string, live []int) {
	t.Helper()
	root = t.TempDir()
	fakeStat(t, root, 1, 0, "init", "S")
	fakeStat(t, root, 10, 1, "caller", "S")
	member := func(pid, parent, threads int, name, state string) {
		fakeStat(t, root, pid, parent, name, state)
		writeTestFile(t, filepath.Join(root, strconv.Itoa(pid), "stat"),
			fmt.Sprintf("%d (%s) %s %d 20 20 0 0 0 0 0 0 0 0 0 0 0 0 0 %d 0 42\n", pid, name, state, parent, threads))
		writeTestFile(t, filepath.Join(root, strconv.Itoa(pid), "cgroup"), "0::/system.slice/worker.service\n")
	}
	member(20, 10, 2, "leader", "Z")
	member(21, 20, 1, "worker", "S")
	member(22, 20, 1, "systemd", "S")
	member(23, 20, 1, "gone", "Z")
	member(24, 20, 2, "headless", "Z")
	live = []int{20, 21, 24}
	for pid := 30; pid < 40; pid++ {
		parent := pid - 1
		if pid == 30 {
			parent = 21
		}
		member(pid, parent, 1, "worker", "S")
		live = append(live, pid)
	}
	return root, live
}

// ownPidfds opens the test's own pidfd for every PID: each fake process is alive.
func ownPidfds(t *testing.T) {
	t.Helper()
	old := openProcessPidfd
	openProcessPidfd = func(int, int) (int, error) { return unix.PidfdOpen(os.Getpid(), 0) }
	t.Cleanup(func() { openProcessPidfd = old })
}

func ownPidfd(t *testing.T) *trackedProcess {
	t.Helper()
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		t.Fatal(err)
	}
	return &trackedProcess{fd: fd, start: "42"}
}

// Every way to find the processes to stop leaves out a service manager and the dead, and takes a process that only lost
// its main thread.
func TestScansTakeTheLiveAndLeaveTheServiceManager(t *testing.T) {
	root, live := scanTree(t)
	ownPidfds(t)
	for name, scan := range map[string]func() ([]int, error){
		"command group": func() ([]int, error) { return discoverCommandTargets(root, 10, 20) },
		"descendants":   func() ([]int, error) { return descendantPIDs(root, 10) },
		"session":       func() ([]int, error) { return sessionPIDs(root, 10, 20, 0) },
		"child tree": func() ([]int, error) {
			tree := processTree{20: ownPidfd(t)}
			defer tree.close()
			var failures stopFailures
			if err := captureDescendants(root, tree, &failures); err != nil {
				return nil, err
			}
			return slices.Collect(maps.Keys(tree)), failures.err()
		},
	} {
		got, err := scan()
		slices.Sort(got)
		if err != nil || !slices.Equal(got, live) {
			t.Errorf("%s: %v, %v; want %v", name, got, err, live)
		}
	}
}

// The same holds for a process checked by itself, before it is pinned and again before the signal.
func TestChecksRefuseTheServiceManagerAndTheDead(t *testing.T) {
	root, _ := scanTree(t)
	ownPidfds(t)
	opened := func(target *trackedOwnedProcess, err error) error {
		if err == nil {
			_ = unix.Close(target.tracked.fd)
		}
		return err
	}
	for _, tc := range []struct {
		pid  int
		live bool
	}{{20, true}, {21, true}, {24, true}, {22, false}, {23, false}} {
		for name, err := range map[string]error{
			"open descendant":  opened(ownedDescendantTarget(root, 10, tc.pid)),
			"check descendant": revalidateDescendant(root, 10, tc.pid, "42"),
			"open member":      opened(ownedSessionTarget(root, 20, 0, tc.pid)),
			"check member":     revalidateSessionMember(root, 20, 0, tc.pid, "42"),
		} {
			if (err == nil) != tc.live {
				t.Errorf("%s %d: %v, want accepted %t", name, tc.pid, err, tc.live)
			}
		}
	}
	if err := validateSessionTarget(root, 10, SessionRecord{Pid: 20}, 42); err != nil {
		t.Errorf("a session leader without its main thread: %v", err)
	}
	tree, exited, err := openStopTarget(root, 10, 20, 0)
	if err != nil || exited {
		t.Errorf("a child without its main thread: exited %t, %v", exited, err)
	}
	tree.close()
}

// Between the walk and the pidfd the parent may exit and its PID go to another process: the child is not of the tree.
func TestCaptureRechecksTheParent(t *testing.T) {
	root, _ := scanTree(t)
	ownPidfds(t)
	open := openProcessPidfd
	openProcessPidfd = func(pid, flags int) (int, error) {
		if pid == 21 {
			fakeStat(t, root, pid, 1, "worker", "S")
		}
		return open(pid, flags)
	}
	tree := processTree{20: ownPidfd(t)}
	defer tree.close()
	var failures stopFailures
	if err := captureDescendants(root, tree, &failures); err != nil || failures.err() != nil {
		t.Fatal(err, failures.err())
	}
	if got := slices.Sorted(maps.Keys(tree)); !slices.Equal(got, []int{20, 24}) {
		t.Errorf("captured %v, want 20 and 24", got)
	}
}

// A scan can show a tracked process that has exited since: its PID may be another's by now, and so are the children.
func TestCaptureLeavesChildrenOfAnExitedParent(t *testing.T) {
	root, _ := scanTree(t)
	ownPidfds(t)
	child := exec.Command("true")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.PidfdOpen(child.Process.Pid, 0)
	if err := errors.Join(err, child.Wait()); err != nil {
		t.Fatal(err)
	}
	tree := processTree{20: {fd: fd, start: "42"}}
	defer tree.close()
	var failures stopFailures
	if err := captureDescendants(root, tree, &failures); err != nil || failures.err() != nil {
		t.Fatal(err, failures.err())
	}
	if len(tree) != 1 {
		t.Errorf("captured %v, want 20 alone", slices.Sorted(maps.Keys(tree)))
	}
}

func TestValidateStopEndsOnAParentLoop(t *testing.T) {
	root := t.TempDir()
	fakeStat(t, root, 1, 0, "init", "S")
	fakeStat(t, root, 10, 1, "caller", "S")
	fakeStat(t, root, 50, 51, "worker", "S")
	fakeStat(t, root, 51, 50, "worker", "S")
	if _, err := validateStop(root, 10, 50, false); err == nil {
		t.Error("accepted a process that is its own ancestor")
	}
}

// A process that could not be stopped is named in the error, one that exited by itself is not.
func TestStopFailuresNameTheProcess(t *testing.T) {
	old := signalProcess
	t.Cleanup(func() { signalProcess = old })
	signalErr := error(nil)
	signalProcess = func(int, *trackedProcess, unix.Signal) error { return signalErr }

	tree := processTree{20: ownPidfd(t)}
	defer tree.close()
	synctest.Test(t, func(t *testing.T) {
		var failures stopFailures
		result := killTree(tree, &failures)
		if err := failures.err(); result.Killed != 1 || err == nil || !strings.Contains(err.Error(), "PID 20: SIGKILL: did not exit") {
			t.Errorf("a process that outlives SIGKILL: %+v, %v", result, err)
		}
	})
	signalErr = unix.ESRCH
	var failures stopFailures
	if requestTree(tree, 20, unix.SIGTERM, &failures); failures.err() != nil {
		t.Errorf("exited before the request: %v", failures.err())
	}

	root, _ := scanTree(t)
	oldOpen := openProcessPidfd
	t.Cleanup(func() { openProcessPidfd = oldOpen })
	for err, reported := range map[error]bool{unix.EMFILE: true, unix.ESRCH: false} {
		openProcessPidfd = func(int, int) (int, error) { return -1, err }
		var failures stopFailures
		if sent := requestOwnedTargets(root, 10, 20, []int{21}, unix.SIGKILL, map[int]signalMark{}, &failures); sent != 0 || (failures.err() != nil) != reported {
			t.Errorf("pidfd_open gives %v: %d signals, error %v, want one: %t", err, sent, failures.err(), reported)
		}
	}
}

func TestStopOwnedProcessesFindsNobody(t *testing.T) {
	result, err := stopOwnedProcesses(0, syscall.SIGKILL, ownedStopOps{scan: func() ([]int, error) { return nil, nil }})
	if err != nil || !result.AlreadyExited {
		t.Errorf("%+v, %v; want already exited", result, err)
	}
}

func TestSignalOwnUnitCountsAndNamesFailures(t *testing.T) {
	const cg = "/system.slice/worker.service"
	root, _ := scanTree(t)
	fakeStat(t, root, 2, 1, "systemd", "S")
	fakeStat(t, root, 10, 2, "worker", "S")
	writeTestFile(t, filepath.Join(root, "self", "cgroup"), "0::"+cg+"\n")
	cgRoot := t.TempDir()
	writeTestFile(t, filepath.Join(cgRoot, cg, "cgroup.procs"), "10\n20\n21\n23\n24\n")
	ownPidfds(t)
	oldEnv, oldMainPID, oldSignal := ownUnitEnv, ownUnitMainPID, ownUnitSignal
	t.Cleanup(func() { ownUnitEnv, ownUnitMainPID, ownUnitSignal = oldEnv, oldMainPID, oldSignal })
	ownUnitEnv = func(string) string { return "invocation" }
	ownUnitMainPID = func(context.Context, bool, string) (int, error) { return 10, nil }
	ownUnitSignal = func(pid int, _ *trackedProcess, _ unix.Signal) error {
		if pid == 21 {
			return unix.EPERM
		}
		return nil
	}
	// 20 and 24 lost only their main threads, 23 is dead
	count, err := signalOwnUnit(t.Context(), root, cgRoot, 10, 2, syscall.SIGTERM)
	if count != 2 || !errors.Is(err, unix.EPERM) || !strings.Contains(err.Error(), "PID 21") {
		t.Errorf("signaled %d, %v; want 2 and the failure of 21", count, err)
	}
}
