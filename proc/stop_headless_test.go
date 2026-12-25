//go:build linux

package proc_test

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/internal/headlesstest"
	"github.com/aiseeq/akit/v2/proc"
)

// headlessFamily starts a process without its main thread and a child of it
// that ignores SIGTERM.
func headlessFamily(t *testing.T) (stop func() (proc.StopResult, error), parent, child int, wait func()) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pid")
	cmd := headlesstest.Start(t, "sh", "-c", `trap '' TERM; echo $$ > "$1.new"; mv "$1.new" "$1"; for i in $(seq 300); do sleep 0.1; done`, "sh", path)
	deadline := time.Now().Add(10 * time.Second)
	for child == 0 {
		if data, err := os.ReadFile(path); err == nil {
			if child, err = strconv.Atoi(strings.TrimSpace(string(data))); err != nil {
				t.Fatal(err)
			}
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop = func() (proc.StopResult, error) {
		return proc.StopChildGroup(cmd, 100*time.Millisecond, syscall.SIGTERM)
	}
	return stop, cmd.Process.Pid, child, func() { _ = cmd.Wait() }
}

func ended(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		stat, err := proc.ReadStat("/proc", pid)
		if proc.Gone(err) || err == nil && stat.Ended() {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d outlived SIGKILL: %+v", pid, stat)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSignalDescendantReachesAProcessWithoutItsMainThreadAndItsChild(t *testing.T) {
	_, parent, child, wait := headlessFamily(t)
	if err := proc.SignalChild(parent, syscall.SIGCONT); err != nil {
		t.Errorf("signal to the child itself: %v", err)
	}
	// The child first: it is the parent that stands between it and the caller.
	for _, pid := range []int{child, parent} {
		if err := proc.SignalDescendant(pid, syscall.SIGKILL); err != nil {
			t.Fatalf("signal %d: %v", pid, err)
		}
		ended(t, pid)
	}
	if err := proc.SignalDescendant(parent, syscall.SIGKILL); !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("signal to a zombie that lost all its threads: %v, want os.ErrProcessDone", err)
	}
	wait()
}

func TestStopChildGroupEndsAProcessWithoutItsMainThreadAndItsChild(t *testing.T) {
	stop, parent, child, wait := headlessFamily(t)
	if _, err := stop(); err != nil {
		t.Error(err)
	}
	ended(t, child)
	ended(t, parent)
	wait()
}

func TestEnded(t *testing.T) {
	for _, c := range []struct {
		state   string
		threads string
		want    bool
	}{
		{"Z", "1", true}, {"Z", "0", true}, {"Z", "2", false},
		{"X", "0", true}, {"X", "2", true}, {"S", "1", false}, {"R", "0", false},
	} {
		st, err := proc.ParseStat("7 (go) " + c.state + " 45 7 7 0 -1 4194560 1 0 0 0 0 0 0 0 20 0 " + c.threads + " 0 26733327 1000 10\n")
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Ended(); got != c.want {
			t.Errorf("state %s with %s threads: ended %v, want %v", c.state, c.threads, got, c.want)
		}
	}
	if _, err := proc.ParseStat("7 (go) S 45 7 7 0 -1 4194560 1 0 0 0 0 0 0 0 20 0 many 0 26733327 1000 10\n"); err == nil {
		t.Error("a number of threads that is no number is parsed")
	}
}
