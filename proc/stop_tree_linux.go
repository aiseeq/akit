package proc

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// childrenPasses bounds the repeated reads of a list that changes all the time; after them the whole /proc is read.
const childrenPasses = 8

var (
	errChildrenUnsettled = errors.New("the list of children changes on every read")
	readTreeStat         = ReadStat
	afterChildrenRead    = func(int) {}
)

// captureDescendants adds the not yet tracked descendants of tracked processes. It goes down the kernel's own lists of
// children, so its cost follows the size of the tree and not the number of processes on the machine. Where the lists
// cannot be read (a kernel without CONFIG_PROC_CHILDREN) or do not settle, it reads the stat of every process. Only an
// unreadable process list is returned as an error; a failure for a single process is collected and the walk goes on.
func captureDescendants(root string, tree processTree, failures *stopFailures) error {
	listErr := captureByChildren(root, tree, failures)
	if listErr == nil {
		return nil
	}
	if err := captureByScan(root, tree, failures); err != nil {
		return errors.Join(listErr, err)
	}
	return nil
}

// captureByChildren returns an error when the lists of children cannot tell all the descendants.
//
// It goes down the tree at least twice. The children of a process that exits go to an ancestor whose list may have been
// read already, and from outside the exit is not always seen: the process is gone before its turn, or has given its
// children away and does not count as exited yet. The second walk finds them at the ancestor. An exit that was seen
// in it starts one more.
func captureByChildren(root string, tree processTree, failures *stopFailures) error {
	for pass := range childrenPasses {
		exited := false
		queue := slices.Collect(maps.Keys(tree))
		for len(queue) > 0 {
			pid := queue[0]
			queue = queue[1:]
			if alive, err := processAlive(tree[pid]); err != nil {
				return err
			} else if !alive {
				continue // its children have another parent by now
			}
			children, listErr := childrenOf(root, pid)
			for _, child := range children {
				added, err := captureChild(root, tree, pid, child)
				if err != nil {
					failures.add(child, err)
				}
				if added {
					queue = append(queue, child)
				}
			}
			alive, err := processAlive(tree[pid])
			if err != nil {
				return err
			}
			if alive && listErr != nil {
				return fmt.Errorf("PID %d: %w", pid, listErr)
			}
			exited = exited || !alive
		}
		if pass > 0 && !exited {
			return nil
		}
	}
	return errChildrenUnsettled
}

// captureChild tracks child, listed among the children of the tracked parent, unless one of them has exited.
func captureChild(root string, tree processTree, parent, child int) (bool, error) {
	if tree[child] != nil {
		return false, nil
	}
	stats := make(map[int]Stat, 2)
	for _, pid := range []int{parent, child} {
		s, err := readTreeStat(root, pid)
		if Gone(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		stats[pid] = s
	}
	return captureProcess(root, tree, stats, child, stats[child])
}

// childrenOf returns the children of all the threads of pid.
//
// The kernel does not promise a whole list while children exit: it finds the next child by its place when the one it
// has just printed is reaped, and then skips a sibling. A list of threads can end early in the same way, and an exiting
// thread hands its children over to another one, whose list may have been read already. What was listed is
// then gone, or the second read gives the child at its new place, so a list is whole when all of it is still there on
// the next read. Until then the lists are read again.
func childrenOf(root string, pid int) ([]int, error) {
	found := map[int]bool{}
	var before map[int]bool
	for range childrenPasses {
		listed, err := readChildren(root, pid)
		if err != nil {
			return slices.Collect(maps.Keys(found)), err
		}
		for id, child := range listed {
			if child {
				found[id] = true
			}
		}
		if before != nil && containsAll(listed, before) {
			return slices.Collect(maps.Keys(found)), nil
		}
		before = listed
	}
	return slices.Collect(maps.Keys(found)), errChildrenUnsettled
}

func containsAll(set, part map[int]bool) bool {
	for id := range part {
		if _, ok := set[id]; !ok {
			return false
		}
	}
	return true
}

// readChildren reads the lists once: the threads of pid (false) and their children (true).
func readChildren(root string, pid int) (map[int]bool, error) {
	dir := filepath.Join(root, strconv.Itoa(pid), "task")
	threads, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read threads: %w", err)
	}
	listed := make(map[int]bool, len(threads))
	for _, thread := range threads {
		tid, err := strconv.Atoi(thread.Name())
		if err != nil {
			return nil, fmt.Errorf("thread ID: %w", err)
		}
		listed[tid] = false
		children, err := os.ReadFile(filepath.Join(dir, thread.Name(), "children"))
		if err != nil {
			if _, statErr := os.Stat(filepath.Join(dir, thread.Name())); Gone(err) && Gone(statErr) {
				continue // the thread has exited, the next read will not list it
			}
			return nil, fmt.Errorf("read children: %w", err)
		}
		for field := range strings.FieldsSeq(string(children)) {
			child, err := strconv.Atoi(field)
			if err != nil {
				return nil, fmt.Errorf("child PID: %w", err)
			}
			listed[child] = true
		}
		afterChildrenRead(tid)
	}
	return listed, nil
}

// captureByScan reads the stat of every process on the machine.
func captureByScan(root string, tree processTree, failures *stopFailures) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("read process list %s: %w", root, err)
	}
	stats := map[int]Stat{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 {
			continue
		}
		s, err := readTreeStat(root, pid)
		if err == nil {
			stats[pid] = s
		}
	}
	for changed := true; changed; {
		changed = false
		for pid := range stats {
			s := stats[pid]
			added, err := captureProcess(root, tree, stats, pid, s)
			if err != nil {
				failures.add(pid, err)
			}
			changed = added || changed
		}
	}
	return nil
}
