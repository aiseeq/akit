//go:build linux

package proc

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// fakeChildren writes the kernel's list of children of one thread; tid equal to pid is the main thread.
func fakeChildren(t *testing.T, root string, pid, tid int, children ...int) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid), "task", strconv.Itoa(tid))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var list strings.Builder
	for _, child := range children {
		fmt.Fprintf(&list, "%d ", child)
	}
	writeTestFile(t, filepath.Join(dir, "children"), list.String())
}

// listChildren gives every process of a fake /proc the list of children that agrees with the stat files.
func listChildren(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	children := map[int][]int{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		stat, err := ReadStat(root, pid)
		if err != nil {
			t.Fatal(err)
		}
		children[stat.Ppid] = append(children[stat.Ppid], pid)
	}
	for _, entry := range entries {
		pid, _ := strconv.Atoi(entry.Name())
		fakeChildren(t, root, pid, pid, children[pid]...)
	}
}

// statReads records whose stat the capture reads.
func statReads(t *testing.T) map[int]int {
	t.Helper()
	reads := map[int]int{}
	readTreeStat = func(root string, pid int) (Stat, error) {
		reads[pid]++
		return ReadStat(root, pid)
	}
	t.Cleanup(func() { readTreeStat = ReadStat })
	return reads
}

// capture starts from the leader 20 alone and returns what is tracked in the end.
func capture(t *testing.T, root string) []int {
	t.Helper()
	tree := processTree{20: ownPidfd(t)}
	defer tree.close()
	var failures stopFailures
	if err := captureDescendants(root, tree, &failures); err != nil || failures.err() != nil {
		t.Fatal(err, failures.err())
	}
	return slices.Sorted(maps.Keys(tree))
}

func onChildrenRead(t *testing.T, hook func(tid int)) {
	t.Helper()
	afterChildrenRead = hook
	t.Cleanup(func() { afterChildrenRead = func(int) {} })
}

func TestStopChildReadsOnlyItsTree(t *testing.T) {
	reads := statReads(t)
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	result, err := StopChild(cmd.Process.Pid, 0, nil)
	_ = cmd.Wait()
	if err != nil || result.Killed != 1 {
		t.Errorf("%+v, %v; want one killed", result, err)
	}
	if len(reads) > 1 {
		t.Errorf("read the stat of %d processes to stop one without children", len(reads))
	}
}

func TestCaptureGoesDownTheListsOfChildren(t *testing.T) {
	root, live := scanTree(t)
	ownPidfds(t)
	listChildren(t, root)
	reads := statReads(t)
	if got := capture(t, root); !slices.Equal(got, live) {
		t.Errorf("captured %v, want %v", got, live)
	}
	if reads[10] != 0 || reads[1] != 0 {
		t.Errorf("read processes outside the tree: %v", reads)
	}

	tree := processTree{20: ownPidfd(t), 21: ownPidfd(t), 24: ownPidfd(t)}
	defer tree.close()
	clear(reads)
	var failures stopFailures
	if err := captureDescendants(root, tree, &failures); err != nil || failures.err() != nil {
		t.Fatal(err, failures.err())
	}
	if reads[24] != 0 {
		t.Errorf("read the stat of a tracked process again: %v", reads)
	}
}

func TestCaptureFindsTheChildrenOfEveryThread(t *testing.T) {
	root, _ := scanTree(t)
	ownPidfds(t)
	fakeChildren(t, root, 20, 20, 21)
	fakeChildren(t, root, 20, 25, 24)
	for _, pid := range []int{21, 24} {
		fakeChildren(t, root, pid, pid)
	}
	if got := capture(t, root); !slices.Equal(got, []int{20, 21, 24}) {
		t.Errorf("captured %v, want 20, 21 and 24", got)
	}
}

// When 23 is reaped while the list is read, the kernel skips 24, which follows it. The lists are what each read gives.
func TestCaptureFindsASiblingHiddenByAnExit(t *testing.T) {
	for name, reads := range map[string][][]int{
		"behind others":        {{23, 21}, {24, 21}},
		"behind the only one":  {{23}, {24, 21}},
		"on two reads running": {{26, 21}, {23, 21}, {24, 21}},
	} {
		t.Run(name, func(t *testing.T) {
			root, _ := scanTree(t)
			ownPidfds(t)
			for _, pid := range []int{21, 24} {
				fakeChildren(t, root, pid, pid)
			}
			fakeChildren(t, root, 20, 20, reads[0]...)
			onChildrenRead(t, func(tid int) {
				if tid == 20 && len(reads) > 1 {
					reads = reads[1:]
					fakeChildren(t, root, 20, 20, reads[0]...)
				}
			})
			if got := capture(t, root); !slices.Equal(got, []int{20, 21, 24}) {
				t.Errorf("captured %v, want 20, 21 and 24", got)
			}
		})
	}
}

// The thread 25 exits after the list of the main one was read and hands its child over to it.
func TestCaptureFindsTheChildOfAnExitedThread(t *testing.T) {
	root, _ := scanTree(t)
	ownPidfds(t)
	fakeChildren(t, root, 20, 20)
	fakeChildren(t, root, 20, 25, 21)
	fakeChildren(t, root, 21, 21)
	onChildrenRead(t, func(tid int) {
		if tid == 20 {
			fakeChildren(t, root, 20, 20, 21)
			if err := os.RemoveAll(filepath.Join(root, "20", "task", "25")); err != nil {
				t.Error(err)
			}
		}
	})
	if got := capture(t, root); !slices.Equal(got, []int{20, 21}) {
		t.Errorf("captured %v, want 20 and 21", got)
	}
}

// A list that never settles, or lists that the kernel does not give, leave the whole /proc to read.
func TestCaptureFallsBackToTheWholeProc(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, root string){
		"no lists": func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, "20", "task", "20", "children")); err != nil {
				t.Fatal(err)
			}
		},
		"a list that never settles": func(t *testing.T, root string) {
			next := 1000
			fakeChildren(t, root, 20, 20, next)
			onChildrenRead(t, func(tid int) {
				if tid == 20 {
					next++
					fakeChildren(t, root, 20, 20, next)
				}
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, live := scanTree(t)
			ownPidfds(t)
			listChildren(t, root)
			spoil(t, root)
			if got := capture(t, root); !slices.Equal(got, live) {
				t.Errorf("captured %v, want %v", got, live)
			}
		})
	}
}

// The PID of a tracked process went to another one: its children are not of the tree.
func TestCaptureLeavesTheChildrenOfAReusedPID(t *testing.T) {
	exited := func(t *testing.T) *trackedProcess {
		child := exec.Command("true")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		fd, err := unix.PidfdOpen(child.Process.Pid, 0)
		if err := errors.Join(err, child.Wait()); err != nil {
			t.Fatal(err)
		}
		return &trackedProcess{fd: fd, start: "42"}
	}
	t.Run("before the list is read", func(t *testing.T) {
		root, _ := scanTree(t)
		ownPidfds(t)
		listChildren(t, root)
		tree := processTree{20: exited(t)}
		defer tree.close()
		var failures stopFailures
		if err := captureDescendants(root, tree, &failures); err != nil || failures.err() != nil || len(tree) != 1 {
			t.Errorf("captured %v, %v, %v; want 20 alone", slices.Sorted(maps.Keys(tree)), err, failures.err())
		}
	})
	t.Run("after the list is read", func(t *testing.T) {
		root, _ := scanTree(t)
		ownPidfds(t)
		listChildren(t, root)
		tree := processTree{20: ownPidfd(t)}
		defer tree.close()
		onChildrenRead(t, func(tid int) {
			if tid == 20 {
				_ = unix.Close(tree[20].fd)
				tree[20] = exited(t)
				afterChildrenRead = func(int) {}
			}
		})
		var failures stopFailures
		if err := captureDescendants(root, tree, &failures); err != nil || failures.err() != nil || len(tree) != 1 {
			t.Errorf("captured %v, %v, %v; want 20 alone", slices.Sorted(maps.Keys(tree)), err, failures.err())
		}
	})
}

// 21 exits during the walk; its child 26, seen by nobody yet, goes to 20, which may have been read already. The order of
// the walk is random, hence the repeats.
func TestCaptureFindsAChildAdoptedDuringTheWalk(t *testing.T) {
	for name, c := range map[string]struct {
		after, reads int // the exit comes after that many reads of the list of this process
		seen         bool
	}{
		"its own list was read":           {21, 1, true},
		"it exits before its turn":        {20, 2, true},
		"it does not count as exited yet": {20, 2, false},
	} {
		t.Run(name, func(t *testing.T) {
			ownPidfds(t)
			for range 20 {
				root, _ := scanTree(t)
				fakeStat(t, root, 26, 21, "orphan", "S")
				fakeChildren(t, root, 20, 20, 21)
				fakeChildren(t, root, 21, 21, 26)
				fakeChildren(t, root, 26, 26)
				if c.after == 21 {
					fakeChildren(t, root, 21, 21)
				}
				fd, exit := exitingPidfd(t)
				tree := processTree{20: ownPidfd(t), 21: {fd: fd, start: "42"}}
				reads := 0
				onChildrenRead(t, func(tid int) {
					if tid != c.after {
						return
					}
					if reads++; reads != c.reads {
						return
					}
					fakeStat(t, root, 26, 20, "orphan", "S")
					fakeChildren(t, root, 20, 20, 21, 26)
					fakeChildren(t, root, 21, 21)
					if c.seen {
						exit()
					}
				})
				var failures stopFailures
				if err := captureDescendants(root, tree, &failures); err != nil || failures.err() != nil {
					t.Fatal(err, failures.err())
				}
				if tree[26] == nil {
					t.Fatalf("captured %v, want 26 too", slices.Sorted(maps.Keys(tree)))
				}
				tree.close()
			}
		})
	}
}

// exitingPidfd polls as the pidfd of a live process until exit is called.
func exitingPidfd(t *testing.T) (fd int, exit func()) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	fd, err = unix.Dup(int(reader.Fd()))
	if err := errors.Join(err, reader.Close()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	return fd, func() {
		if _, err := writer.Write([]byte{1}); err != nil {
			t.Error(err)
		}
	}
}

// The only thread 20 gives way to 25 between the reading of the threads and of the list: the list of 20 is empty.
func TestChildrenOfAThreadThatReplacedTheOnlyOne(t *testing.T) {
	root, _ := scanTree(t)
	fakeChildren(t, root, 20, 20)
	onChildrenRead(t, func(int) { fakeChildren(t, root, 20, 25, 21) })
	if got, err := childrenOf(root, 20); err != nil || !slices.Equal(got, []int{21}) {
		t.Errorf("children %v, %v; want 21", got, err)
	}
}

// noScan fails the test when the tree is looked for in the whole /proc.
func noScan(t *testing.T) {
	t.Helper()
	reads := statReads(t)
	t.Cleanup(func() {
		if reads[os.Getpid()] != 0 { // it is above the tree, only a scan comes to it
			t.Errorf("read the stat of %d processes", len(reads))
		}
	})
}

func TestStopChildStopsWhatStartsDuringTheStop(t *testing.T) {
	for name, script := range map[string]string{
		"a child of the target": `trap 'sleep 30 & echo $! > "$1/pid.tmp"; mv "$1/pid.tmp" "$1/pid"; wait' TERM
			echo > "$1/ready"; while :; do sleep .02; done`,
		"a child of a descendant that outlives the target": `mkfifo "$1/gate"
			(trap '' TERM; read x < "$1/gate"; sleep 30 & echo $! > "$1/pid.tmp"; mv "$1/pid.tmp" "$1/pid"; wait) &
			exec 3> "$1/gate"; trap 'exit 0' TERM
			echo > "$1/ready"; while :; do sleep .02 3>&-; done`,
	} {
		t.Run(name, func(t *testing.T) {
			noScan(t)
			dir := t.TempDir()
			cmd := exec.Command("sh", "-c", script, "sh", dir)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waitReady(t, filepath.Join(dir, "ready"))
			_, err := StopChild(cmd.Process.Pid, 500*time.Millisecond, func() error {
				return SignalChild(cmd.Process.Pid, syscall.SIGTERM)
			})
			_ = cmd.Wait()
			if err != nil {
				t.Fatal(err)
			}
			waitForGoneOrZombie(t, readPID(t, filepath.Join(dir, "pid")))
		})
	}
}

func TestStopChildStopsTheChildrenOfEveryThread(t *testing.T) {
	const helper = "PROC_TEST_THREADS_DIR"
	if dir := os.Getenv(helper); dir != "" {
		for i := range 3 {
			go func() {
				runtime.LockOSThread()
				child := exec.Command("sleep", "30")
				if err := child.Start(); err != nil {
					panic(err)
				}
				path := filepath.Join(dir, strconv.Itoa(i))
				if err := os.WriteFile(path+".tmp", []byte(strconv.Itoa(child.Process.Pid)+"\n"), 0o600); err != nil {
					panic(err)
				}
				if err := os.Rename(path+".tmp", path); err != nil {
					panic(err)
				}
				_ = child.Wait()
			}()
		}
		time.Sleep(30 * time.Second)
		return
	}
	noScan(t)
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestStopChildStopsTheChildrenOfEveryThread$")
	cmd.Env = append(os.Environ(), helper+"="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		waitReady(t, filepath.Join(dir, strconv.Itoa(i)))
	}
	result, err := StopChild(cmd.Process.Pid, 0, nil)
	_ = cmd.Wait()
	if err != nil || result.Killed != 4 {
		t.Errorf("%+v, %v; want the process and its three children killed", result, err)
	}
	for i := range 3 {
		waitForGoneOrZombie(t, readPID(t, filepath.Join(dir, strconv.Itoa(i))))
	}
}
