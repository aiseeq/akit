//go:build unix

package filelock

import (
	"bufio"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

const holderPath = "FILELOCK_TEST_HOLD"

// TestMain makes the test binary a second process that holds a lock until its input ends.
func TestMain(m *testing.M) {
	path := os.Getenv(holderPath)
	if path == "" {
		os.Exit(m.Run())
	}
	f, err := Lock(context.Background(), path, Exclusive)
	if err == nil {
		_, err = os.Stdout.WriteString("locked\n")
	}
	if err == nil {
		_, err = io.Copy(io.Discard, os.Stdin)
	}
	if err == nil {
		Unlock(f)
	}
	if err != nil {
		os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
}

// start runs a process that lives until end is called; the end of a failed test kills it.
func start(t *testing.T, cmd *exec.Cmd) (end func()) {
	t.Helper()
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := errors.Join(in.Close(), cmd.Wait()); err != nil {
			t.Error(err)
		}
	}
}

func mustLock(t *testing.T, path string, mode Mode) *os.File {
	t.Helper()
	f, err := TryLock(path, mode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() }) // closed already where the test ends the lock itself
	return f
}

func wantBusy(t *testing.T, path string) {
	t.Helper()
	if f, err := TryLock(path, Exclusive); !errors.Is(err, ErrBusy) || f != nil {
		t.Fatalf("a held lock: %v, %v, want ErrBusy", f, err)
	}
}

// watchCalls tells of every flock call before it is made.
func watchCalls(t *testing.T) <-chan int {
	calls := make(chan int, 1000)
	sysFlock = func(fd, how int) error {
		calls <- how
		return syscall.Flock(fd, how)
	}
	t.Cleanup(func() { sysFlock = syscall.Flock })
	return calls
}

func TestTwoProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$") // TestMain answers before any test
	cmd.Env = append(os.Environ(), holderPath+"="+path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	end := start(t, cmd)
	if line, err := bufio.NewReader(out).ReadString('\n'); line != "locked\n" {
		t.Fatalf("the other process said %q, %v", line, err)
	}
	wantBusy(t, path)
	done := make(chan error, 1)
	go func() {
		f, err := Lock(context.Background(), path, Exclusive)
		if err == nil {
			Unlock(f)
		}
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("locked beside another process: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	end()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSharedLocks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	first, second := mustLock(t, path, Shared), mustLock(t, path, Shared)
	wantBusy(t, path)
	for _, f := range []*os.File{first, second} {
		Unlock(f)
	}
	mustLock(t, path, Exclusive)
	if _, err := TryLock(path, Shared); !errors.Is(err, ErrBusy) {
		t.Errorf("a shared lock beside an exclusive one: %v", err)
	}
}

func TestWaitEndsWithTheContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	held := mustLock(t, path, Exclusive)
	short, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if f, err := Lock(short, path, Exclusive); !errors.Is(err, context.DeadlineExceeded) || f != nil {
		t.Errorf("past the deadline: %v, %v", f, err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	calls := watchCalls(t)
	go func() {
		<-calls // it waits by now
		cancel()
	}()
	if f, err := Lock(canceled, path, Exclusive); !errors.Is(err, context.Canceled) || f != nil {
		t.Errorf("canceled: %v, %v", f, err)
	}
	Unlock(held)
	f, err := Lock(canceled, path, Exclusive)
	if err != nil {
		t.Fatalf("a free lock with a context that is over: %v", err)
	}
	Unlock(f)
}

// The file is removed and made again while another waits for its lock: the lock it gets is of the file at the path.
func TestLockIsOfTheFileThere(t *testing.T) {
	timed, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for name, ctx := range map[string]context.Context{"kernel": context.Background(), "polling": timed} {
		path := filepath.Join(t.TempDir(), "lock")
		held := mustLock(t, path, Exclusive)
		calls := watchCalls(t)
		type result struct {
			f   *os.File
			err error
		}
		done := make(chan result, 1)
		go func() {
			f, err := Lock(ctx, path, Exclusive)
			done <- result{f, err}
		}()
		<-calls // it has the old file open
		if err := errors.Join(os.Remove(path), os.WriteFile(path, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		Unlock(held)
		got := <-done
		if got.err != nil {
			t.Fatalf("%s: %v", name, got.err)
		}
		if same, err := SamePath(got.f, path); !same || err != nil {
			t.Errorf("%s: the lock is of the removed file: %v", name, err)
		}
		wantBusy(t, path)
		Unlock(got.f)
	}
}

func TestSamePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	f := mustLock(t, path, Exclusive)
	check := func(when string, want bool) {
		t.Helper()
		if same, err := SamePath(f, path); same != want || err != nil {
			t.Errorf("%s: %v, %v", when, same, err)
		}
	}
	check("in place", true)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("removed", false)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check("replaced", false)
}

// A child has a copy of the descriptor: Unlock frees the lock all the same, Close alone leaves it to the child.
func TestChildWithTheDescriptor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	child := func(f *os.File) (end func()) {
		cmd := exec.CommandContext(t.Context(), "cat")
		cmd.ExtraFiles = []*os.File{f}
		return start(t, cmd)
	}

	inherited := mustLock(t, path, Exclusive)
	end := child(inherited)
	Unlock(inherited)
	handed := mustLock(t, path, Exclusive)
	end()

	end = child(handed)
	if err := handed.Close(); err != nil {
		t.Fatal(err)
	}
	wantBusy(t, path)
	end()
	mustLock(t, path, Exclusive)
}

func TestFolder(t *testing.T) {
	dir := t.TempDir()
	open := func() *os.File {
		f, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	first, second := open(), open()
	if err := LockFile(context.Background(), first, Exclusive); err != nil {
		t.Fatal(err)
	}
	if err := TryLockFile(second, Exclusive); !errors.Is(err, ErrBusy) {
		t.Fatalf("a locked folder: %v", err)
	}
	Unlock(first)
	if err := TryLockFile(second, Exclusive); err != nil {
		t.Errorf("after the unlock: %v", err)
	}
	if entries, err := os.ReadDir(dir); len(entries) != 0 || err != nil {
		t.Errorf("the lock left %v, %v", entries, err)
	}
}

func TestExistingFileOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	if f, err := TryLockExisting(path, Exclusive); !errors.Is(err, fs.ErrNotExist) || f != nil {
		t.Errorf("no file: %v, %v", f, err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the file was made: %v", err)
	}
	held := mustLock(t, path, Exclusive)
	if _, err := TryLockExisting(path, Exclusive); !errors.Is(err, ErrBusy) {
		t.Errorf("held: %v", err)
	}
	Unlock(held)
	f, err := TryLockExisting(path, Exclusive)
	if err != nil {
		t.Fatal(err)
	}
	Unlock(f)
}

func TestSignalDoesNotEndACall(t *testing.T) {
	left := 2
	sysFlock = func(fd, how int) error {
		if left--; left >= 0 {
			return syscall.EINTR
		}
		return syscall.Flock(fd, how)
	}
	t.Cleanup(func() { sysFlock = syscall.Flock })
	path := filepath.Join(t.TempDir(), "lock")
	held := mustLock(t, path, Exclusive)
	wantBusy(t, path)

	inherited, err := syscall.Dup(int(held.Fd())) // the lock does not end with the file
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(inherited)
	left = 2
	Unlock(held)
	mustLock(t, path, Exclusive)
	if err := held.Close(); !errors.Is(err, fs.ErrClosed) {
		t.Errorf("Unlock left the file open: %v", err)
	}
}

func TestErrorOfTheSystemIsReturned(t *testing.T) {
	sysFlock = func(int, int) error { return syscall.ENOLCK }
	t.Cleanup(func() { sysFlock = syscall.Flock })
	for name, ctx := range map[string]context.Context{"kernel": context.Background(), "polling": t.Context()} {
		f, err := Lock(ctx, filepath.Join(t.TempDir(), "lock"), Exclusive)
		if !errors.Is(err, syscall.ENOLCK) || errors.Is(err, ErrBusy) || f != nil {
			t.Errorf("%s: %v, %v", name, f, err)
		}
	}
}
