package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aiseeq/akit/v2/proc"
	"golang.org/x/sys/unix"
)

func TestOKCondWarnsWhenCancelStopDegrades(t *testing.T) {
	oldCancel, oldStderr := cancelByStopWithObserver, os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	cancelByStopWithObserver = func(cmd *exec.Cmd, _ time.Duration, _ syscall.Signal, observer func(bool, error)) error {
		observer(true, nil)
		return nil
	}
	t.Cleanup(func() {
		cancelByStopWithObserver, os.Stderr = oldCancel, oldStderr
		_ = r.Close()
		_ = w.Close()
	})
	cond := &okCond{cmd: "true", every: time.Second, now: time.Now}
	ok, checkErr := checkToEnd(context.Background(), cond)
	_ = w.Close()
	os.Stderr = oldStderr
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || checkErr != nil || !strings.Contains(string(got), "остановлен только прямой потомок: pidfd недоступен") {
		t.Fatalf("check=(%v,%v), stderr=%q", ok, checkErr, got)
	}
}

// Only the tests that spend seconds in waiting run in parallel. The ones that measure this process (its CPU, descriptors
// and inotify watches) stay in sequence: the parallel ones start after them.
func TestMain(m *testing.M) {
	if watched := os.Getenv(waitHelperEnv); watched != "" {
		os.Exit(waitAsHelper(watched))
	}
	if err := proc.BecomeChildSubreaper(); err != nil {
		panic(err)
	}
	if okPID := os.Getenv(signalHelperEnv); okPID != "" {
		os.Exit(waitForSignal(okPID))
	}
	os.Exit(m.Run())
}

// checkToEnd checks a condition whose command goes on in the background, and waits for the end of that command.
func checkToEnd(ctx context.Context, c *okCond) (bool, error) {
	if ok, err := c.check(ctx); ok || err != nil {
		return ok, fmt.Errorf("the check that starts the command = %t: %w", ok, err)
	}
	c.settle()
	return c.check(ctx)
}

func wfor(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	opts, err := parseArgs(args, time.Now)
	if err != nil {
		t.Fatalf("parseArgs %q: %v", args, err)
	}
	var out, errOut bytes.Buffer
	code := run(context.Background(), opts, &out, &errOut)
	return code, out.String(), errOut.String()
}

func later(t *testing.T, d time.Duration, fn func() error) {
	t.Helper()
	errs := make(chan error, 1)
	go func() {
		time.Sleep(d)
		errs <- fn()
	}()
	t.Cleanup(func() {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	})
}

const fakeTimeEnv = "WFOR_TEST_FAKE_TIME"

// inFakeTime runs f in a synctest bubble: a cooldown of the watcher passes at once when nobody has anything else to do.
// A watcher that waits for the kernel holds that time still, so the time limits of f do not end a wait for an event that
// never comes; the guard, on real time, does. Nothing but a panic ends such a bubble, so the test runs in a process of
// its own, and the other tests of the package go on.
func inFakeTime(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	if os.Getenv(fakeTimeEnv) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), fakeTimeEnv+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("in fake time: %v\n%s", err, out)
		}
		return
	}
	guard := time.AfterFunc(30*time.Second, func() { panic(t.Name() + ": the watcher waits for an event that does not come") })
	defer guard.Stop()
	synctest.Test(t, f)
}

func appendFile(path, text string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("append %s: %w", path, err)
	}
	if _, err := f.WriteString(text); err != nil {
		return errors.Join(fmt.Errorf("append %s: %w", path, err), f.Close())
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("append %s: %w", path, err)
	}
	return nil
}

func TestParseArgsErrors(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.Local)
	past := now.Add(-time.Hour).Format("15:04")
	for _, args := range [][]string{
		{}, {"--any"}, {"wait", "x"}, {"exit"}, {"exit", "abc"}, {"exit", "0"}, {"line", "x"}, {"line", "(", "f"},
		{"file", "x", "--timeout", "soon"}, {"file", "x", "--every", "-1s"}, {"time", "yesterday"},
		{"time", "2026-01-01T00:00:00Z"}, {"file"}, {"--timeout"}, {"line", "x", "f", "--new", "--after", "3"},
		{"line", "x", "f", "--after", "-1"},
	} {
		if _, err := parseArgs(args, time.Now); err == nil {
			t.Errorf("%q accepted", args)
		}
	}
	if _, err := parseArgs([]string{"time", past}, func() time.Time { return now }); err == nil {
		t.Errorf("past %s accepted", past)
	}
	if _, err := parseArgs([]string{"time", now.Format(time.RFC3339)}, func() time.Time { return now }); err == nil {
		t.Error("the present moment accepted")
	}
}

func TestParseArgs(t *testing.T) {
	opts, err := parseArgs([]string{"exit", "1", "2", "file", "x", "ok", "true", "--every", "50ms", "--any"}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.conds) != 3 || opts.conds[0].String() != "exit 1 2" || !opts.any || opts.timeout != defaultTimeout {
		t.Fatalf("%+v", opts)
	}
	// --every после ok всё равно задаёт ему интервал
	if ok := opts.conds[2].(*okCond); ok.every != 50*time.Millisecond {
		t.Errorf("ok every %s", ok.every)
	}
	opts, err = parseArgs([]string{"ok", "true"}, time.Now)
	if err != nil || opts.conds[0].(*okCond).every != defaultOkEvery {
		t.Errorf("default ok every: %v", err)
	}
	if _, err := parseArgs([]string{"line", "-v", "f"}, time.Now); err != nil {
		t.Errorf("regexp starting with a dash: %v", err)
	}
}

func TestFileAppears(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out")
	if err := appendFile(path+".empty", ""); err != nil {
		t.Fatal(err)
	}
	empty := &fileCond{path: path + ".empty"}
	if ok, err := empty.check(t.Context()); ok || err != nil || empty.state() != "0 bytes" {
		t.Errorf("empty file: %t, %v, %s", ok, err, empty.state())
	}
	later(t, 50*time.Millisecond, func() error { return appendFile(path, "x") })
	code, out, _ := wfor(t, "file", path, "--every", "10ms", "--timeout", "5s")
	if code != 0 || !strings.Contains(out, "wfor: done in") || !strings.Contains(out, "(1 bytes)") {
		t.Errorf("code %d: %s", code, out)
	}
}

func TestKernelWakeFileConditions(t *testing.T) {
	t.Run("file creation", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "target")
		assertWake(t, []string{"file", path, "--every", "10s", "--timeout", "3s"}, func() error {
			return os.WriteFile(path, []byte("ready"), 0o644)
		})
	})
	t.Run("line append", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "log")
		if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		assertWake(t, []string{"line", "^READY$", path, "--new", "--every", "10s", "--timeout", "3s"}, func() error {
			return appendFile(path, "READY\n")
		})
	})
	t.Run("line replacement", func(t *testing.T) {
		dir := t.TempDir()
		path, replacement := filepath.Join(dir, "log"), filepath.Join(dir, "new")
		if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		assertWake(t, []string{"line", "^READY$", path, "--every", "10s", "--timeout", "3s"}, func() error {
			if err := os.WriteFile(replacement, []byte("READY\n"), 0o644); err != nil {
				return err
			}
			return os.Rename(replacement, path)
		})
	})
	t.Run("line appears", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "log")
		assertWake(t, []string{"line", "^READY$", path, "--every", "10s", "--timeout", "3s"}, func() error {
			return os.WriteFile(path, []byte("READY\n"), 0o644)
		})
	})
	t.Run("unrelated write", func(t *testing.T) {
		dir := t.TempDir()
		opts, err := parseArgs([]string{"file", filepath.Join(dir, "watched"), "--every", "1h", "--timeout", "1m"}, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		written := make(chan error, 1)
		go func() {
			defer cancel()
			if err := waitForInotifyFD(os.Getpid(), 20*time.Second); err != nil {
				written <- err
				return
			}
			written <- os.WriteFile(filepath.Join(dir, "other"), []byte("x"), 0o644)
			time.Sleep(4 * inotifyCheckInterval) // an event reaches the condition after one such interval
		}()
		var out, errOut bytes.Buffer
		if code := run(ctx, opts, &out, &errOut); code != exitTimeout {
			t.Errorf("unrelated event woke condition: code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
		}
		if err := <-written; err != nil {
			t.Errorf("unrelated write: %v", err)
		}
	})
}

func TestLineWatcherWakesWhileWriterKeepsFileOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "held-open.log")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	line, err := newLineCond("DONE", path, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	events, cleanup, err := watchFiles(ctx, []cond{line})
	if err != nil {
		t.Fatal(err)
	}
	if events == nil {
		t.Fatal("file watcher unavailable")
	}
	defer func() {
		cancel()
		cleanup()
	}()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("DONE\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-events:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("IN_MODIFY did not wake the line watcher while the writer held the file open")
	}
	matched, err := line.checkEvent()
	if err != nil || !matched {
		t.Fatalf("line check while writer held file: matched=%v err=%v", matched, err)
	}
}

func TestFileWatcherWakesWhileWriterKeepsFileOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "held-open.file")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	file := &fileCond{path: path}
	ctx, cancel := context.WithCancel(context.Background())
	events, cleanup, err := watchFiles(ctx, []cond{file})
	if err != nil {
		t.Fatal(err)
	}
	if events == nil {
		cancel()
		cleanup()
		t.Fatal("file watcher unavailable")
	}
	defer func() { cancel(); cleanup() }()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("ready"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-events:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("IN_MODIFY did not wake the file condition while the writer held the file open")
	}
	matched, err := file.check(context.Background())
	if err != nil || !matched {
		t.Fatalf("file check while writer held file: matched=%v err=%v", matched, err)
	}
}

func TestLineWatcherCoalescesWritesToWatchedFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "watched.log")
	ticks, switches := waitCostOfWrites(t, path, path)
	if ticks > 4 {
		t.Errorf("%d writes to the watched file used %d CPU ticks, want at most 4", writesToWaiter, ticks)
	}
	if switches > writesToWaiter/3 {
		t.Errorf("%d writes to the watched file caused %d context switches, want at most a third", writesToWaiter, switches)
	}
}

// writesToWaiter is how many times waitCostOfWrites writes, a millisecond apart. A waiter that a cooldown holds switches
// context some ten times meanwhile, one that wakes every 5 ms several hundred times.
const writesToWaiter = 500

const waitHelperEnv = "AKIT_WFOR_WAIT_HELPER"

// waitAsHelper is the process that waitCostOfWrites measures: it waits for a line in watched that never comes until its
// stdin closes, and gives its exit code.
func waitAsHelper(watched string) int {
	opts, err := parseArgs([]string{"line", "NEVER", watched, "--timeout", "1m", "--every", "1h"}, time.Now)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitUsage
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	if code := run(ctx, opts, os.Stderr, os.Stderr); code != exitTimeout {
		fmt.Fprintf(os.Stderr, "run code=%d, want timeout\n", code)
		return exitUsage
	}
	return 0
}

// waitCostOfWrites starts waitAsHelper in a process of its own and gives what the writes to written cost it once its
// watcher has started: a watcher begins with a cooldown, after the kernel's word that the folder is no longer watched,
// and during it no write wakes it whatever the cooldowns after writes are.
func waitCostOfWrites(t *testing.T, watched, written string) (ticks, switches int) {
	t.Helper()
	if err := os.WriteFile(watched, []byte("initial\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(os.Args[0])
	helper.Env = append(os.Environ(), waitHelperEnv+"="+watched)
	var output bytes.Buffer
	helper.Stdout, helper.Stderr = &output, &output
	stdin, err := helper.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	pid := helper.Process.Pid
	ended := false
	t.Cleanup(func() {
		if !ended {
			_, _ = proc.StopChild(pid, 0, nil)
			_ = helper.Wait()
		}
	})
	if err := waitForInotifyFD(pid, 20*time.Second); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(written, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	time.Sleep(inotifyNoiseCooldown + 100*time.Millisecond)
	ticks, switches = processCPUTicksForPID(t, pid), processContextSwitchesForPID(t, pid)
	for range writesToWaiter {
		if _, err := f.WriteString("other\n"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	ticks, switches = processCPUTicksForPID(t, pid)-ticks, processContextSwitchesForPID(t, pid)-switches
	t.Logf("%d CPU ticks, %d context switches", ticks, switches)
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	ended = true
	if err := helper.Wait(); err != nil {
		t.Fatalf("waiting helper: %v\n%s", err, output.String())
	}
	return ticks, switches
}

func processCPUTicksForPID(t *testing.T, pid int) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(data))
	if len(fields) < 16 {
		t.Fatalf("process %d stat has %d fields", pid, len(fields))
	}
	user, err := strconv.Atoi(fields[13])
	if err != nil {
		t.Fatal(err)
	}
	system, err := strconv.Atoi(fields[14])
	if err != nil {
		t.Fatal(err)
	}
	return user + system
}

func TestFileConditionsShareInotifyFDAndCloseAfterWatcherStops(t *testing.T) {
	dir := t.TempDir()
	conds := make([]cond, 27)
	for i := range conds {
		conds[i] = &lineCond{path: filepath.Join(dir, fmt.Sprintf("log-%d", i))}
	}
	ctx, cancel := context.WithCancel(context.Background())
	events, cleanup, err := watchFiles(ctx, conds)
	if err != nil {
		t.Fatal(err)
	}
	if events == nil {
		t.Fatal("file watcher unavailable")
	}
	if got := countInotifyFDs(t); got != 1 {
		t.Fatalf("inotify descriptors = %d, want one shared descriptor", got)
	}
	cancel()
	cleanup()
	if got := countInotifyFDs(t); got != 0 {
		t.Fatalf("inotify descriptors after cleanup = %d, want zero", got)
	}
}

func TestFileWatcherIgnoresWritesToUnrelatedFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, switches := waitCostOfWrites(t, filepath.Join(dir, "watched"), filepath.Join(dir, "other")); switches > writesToWaiter/3 {
		t.Errorf("%d writes to another file caused %d context switches, want at most a third", writesToWaiter, switches)
	}
}

func waitForInotifyFD(pid int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
		if err != nil {
			return fmt.Errorf("read helper descriptors: %w", err)
		}
		for _, entry := range entries {
			target, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "fd", entry.Name()))
			if err == nil && strings.HasPrefix(target, "anon_inode:inotify") {
				return nil
			}
		}
		timer := time.NewTimer(5 * time.Millisecond)
		<-timer.C
	}
	return fmt.Errorf("helper %d did not start its inotify watcher within %s", pid, timeout)
}

func TestDirectoryWatchMaskOnlyTracksNames(t *testing.T) {
	if directoryWatchMask&(unix.IN_MODIFY|unix.IN_CLOSE_WRITE|unix.IN_ATTRIB) != 0 {
		t.Fatalf("directory watch mask includes content/metadata events: %#x", directoryWatchMask)
	}
	want := unix.IN_CREATE | unix.IN_MOVED_TO
	if directoryWatchMask&want != want {
		t.Fatalf("directory watch mask misses create/move-in events: %#x", directoryWatchMask)
	}
	if directoryWatchMask&(unix.IN_DELETE|unix.IN_MOVED_FROM) != 0 {
		t.Fatalf("directory watch mask tracks irrelevant removals: %#x", directoryWatchMask)
	}
}

func TestUnrelatedInotifyNameUsesAllocationFreeFastPath(t *testing.T) {
	const wd = 7
	name := []byte("noise\x00")
	eventLen := (len(name) + 3) &^ 3
	event := make([]byte, unix.SizeofInotifyEvent+eventLen)
	binary.LittleEndian.PutUint32(event[0:4], wd)
	binary.LittleEndian.PutUint32(event[4:8], unix.IN_CREATE)
	binary.LittleEndian.PutUint32(event[12:16], uint32(eventLen))
	copy(event[unix.SizeofInotifyEvent:], name)
	singleNames := make([]string, wd+1)
	singleNames[wd] = "log"
	for _, test := range []struct {
		name        string
		singleNames []string
		names       map[int]map[string]struct{}
	}{
		{name: "single", singleNames: singleNames, names: map[int]map[string]struct{}{wd: {"log": {}}}},
		{name: "multiple", names: map[int]map[string]struct{}{wd: {"log": {}, "other": {}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fastName := singleInotifyNamePattern(test.singleNames)
			allocs := testing.AllocsPerRun(1000, func() {
				relevant, writeOnly, overflow := emitInotifyEventsForFiles(-1, event, false, fastName, nil, test.singleNames, test.names, nil, nil, nil, nil, nil)
				if relevant || writeOnly || overflow {
					panic("unrelated name was reported as relevant")
				}
			})
			if allocs != 0 {
				t.Fatalf("unrelated inotify name allocated %.2f times per event, want zero", allocs)
			}
		})
	}
}

func TestInotifyNameFilterComparesFirstByteAndFullName(t *testing.T) {
	if inotifyEventNameMatches([]byte("noise\x00"), 0, len("noise\x00"), "log") {
		t.Fatal("foreign name matched expected filename")
	}
	if !inotifyEventNameMatches([]byte("log\x00"), 0, len("log\x00"), "log") {
		t.Fatal("expected filename was filtered")
	}
}

func TestInotifyReaderUses64KiBBuffer(t *testing.T) {
	state := newInotifyWatchState(nil, nil, nil, nil, nil)
	if got := len(state.buf); got != 64*1024 {
		t.Fatalf("inotify read buffer = %d bytes, want 64 KiB", got)
	}
}

func TestInotifyPacketPrefilterRetainsExpectedNameAndOverflow(t *testing.T) {
	namePattern := []byte("log\x00")
	foreign := make([]byte, 2*(unix.SizeofInotifyEvent+8))
	for i, name := range []string{"noise-1", "noise-2"} {
		off := i * (unix.SizeofInotifyEvent + 8)
		binary.NativeEndian.PutUint32(foreign[off:off+4], 9)
		binary.NativeEndian.PutUint32(foreign[off+4:off+8], unix.IN_CREATE)
		binary.NativeEndian.PutUint32(foreign[off+12:off+16], 8)
		copy(foreign[off+unix.SizeofInotifyEvent:off+unix.SizeofInotifyEvent+8], name)
	}
	if inotifyPacketMayMatch(foreign, namePattern, nil, false) {
		t.Fatal("foreign-only packet passed the filename prefilter")
	}
	if !inotifyPacketMayMatch([]byte("noise-1\x00log\x00noise-2\x00"), namePattern, nil, false) {
		t.Fatal("packet with expected filename was filtered")
	}
	if inotifyPacketMayMatch(inotifyOverflowSignature, namePattern, nil, false) {
		t.Fatal("overflow event passed the prefilter without an overflow check")
	}
	if !inotifyPacketMayMatch(inotifyOverflowSignature, namePattern, nil, true) {
		t.Fatal("overflow packet was filtered")
	}
	if !inotifyPacketMayMatch(foreign, nil, nil, false) {
		t.Fatal("packet filtering must be disabled when no singleton name is available")
	}
	var watchedWD [4]byte
	binary.NativeEndian.PutUint32(watchedWD[:], 9)
	if !inotifyPacketMayMatch(watchedWD[:], nil, watchedWD[:], false) {
		t.Fatal("file-watch event without a name was filtered")
	}
	if got := singleInotifyNamePattern([]string{"log", ""}); got != nil {
		t.Fatalf("incomplete singleton filename set produced a filter pattern: %q", got)
	}
	ignored := make([]byte, unix.SizeofInotifyEvent)
	binary.NativeEndian.PutUint32(ignored[0:4], 9)
	binary.NativeEndian.PutUint32(ignored[4:8], unix.IN_IGNORED)
	if !inotifyPacketMayMatch(ignored, namePattern, nil, false) {
		t.Fatal("IN_IGNORED event was filtered")
	}
}

func TestInotifyOverflowScanWaitsForLargeBacklog(t *testing.T) {
	const bufferSize = 64 * 1024
	if shouldCheckInotifyOverflow(0, bufferSize/2, bufferSize) {
		t.Fatal("short noise packet triggered an overflow signature scan")
	}
	if !shouldCheckInotifyOverflow(0, bufferSize, bufferSize) {
		t.Fatal("full buffer did not trigger an overflow signature scan")
	}
	if !shouldCheckInotifyOverflow(bufferSize, 64, bufferSize) {
		t.Fatal("later packet in a large drain did not trigger an overflow signature scan")
	}
}

func TestDirectoryWatchTracksReplacementWhileOldFileIsOpen(t *testing.T) {
	inFakeTime(t, func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "log")
		if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		old, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer old.Close()

		line, err := newLineCond("DONE", path, false, 0)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		events, cleanup, err := watchFiles(ctx, []cond{line})
		if err != nil || events == nil {
			t.Fatalf("watchFiles: events=%v err=%v", events, err)
		}
		defer func() { cancel(); cleanup() }()

		replacement := filepath.Join(dir, "replacement")
		if err := os.WriteFile(replacement, []byte("new\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, path); err != nil {
			t.Fatal(err)
		}
		select {
		case <-events:
		case <-time.After(time.Second):
			t.Fatal("directory watch did not report replacement")
		}
		if err := appendFile(path, "DONE\n"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-events:
		case <-time.After(2 * time.Second):
			t.Fatal("watcher did not follow replacement while old file remained open")
		}
	})
}

func TestRegularFileWatchPrunesDirectoryWatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	line, err := newLineCond("DONE", path, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, cleanup, err := watchFiles(ctx, []cond{line})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); cleanup() }()
	if got := countInotifyWatches(t); got != 1 {
		t.Fatalf("inotify watches for a regular file = %d, want the file watch only", got)
	}
}

func TestDirectoryWatchRemainsForMissingExpectedSibling(t *testing.T) {
	dir := t.TempDir()
	existingPath := filepath.Join(dir, "a")
	missingPath := filepath.Join(dir, "b")
	if err := os.WriteFile(existingPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	line, err := newLineCond("X", existingPath, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	events, cleanup, err := watchFiles(ctx, []cond{line, &fileCond{path: missingPath}})
	if err != nil || events == nil {
		t.Fatalf("watchFiles: events=%v err=%v", events, err)
	}
	defer func() { cancel(); cleanup() }()
	if got := countInotifyWatches(t); got != 2 {
		t.Fatalf("inotify watches with a missing expected sibling = %d, want directory and existing file", got)
	}
	if err := os.WriteFile(missingPath, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-events:
		if _, ok := event.paths[missingPath]; !ok {
			t.Fatalf("event paths = %v, want %q", event.paths, missingPath)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("directory watch missed creation of the missing expected sibling")
	}
}

func TestPacketPrefilterKeepsNamesFromMultiNameDirectory(t *testing.T) {
	for _, logExists := range []bool{false, true} {
		name := "log-absent"
		if logExists {
			name = "log-present"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			logDir := filepath.Join(root, "d")
			otherDir := filepath.Join(root, "e")
			if err := os.Mkdir(logDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(otherDir, 0o700); err != nil {
				t.Fatal(err)
			}
			logPath := filepath.Join(logDir, "log")
			var logCond cond = &fileCond{path: logPath}
			if logExists {
				if err := os.WriteFile(logPath, []byte("before\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				line, err := newLineCond("X", logPath, false, 0)
				if err != nil {
					t.Fatal(err)
				}
				logCond = line
			}
			xPath := filepath.Join(otherDir, "x")
			yPath := filepath.Join(otherDir, "y")
			ctx, cancel := context.WithCancel(context.Background())
			events, cleanup, err := watchFiles(ctx, []cond{logCond, &fileCond{path: xPath}, &fileCond{path: yPath}})
			if err != nil || events == nil {
				t.Fatalf("watchFiles: events=%v err=%v", events, err)
			}
			defer func() { cancel(); cleanup() }()
			if err := os.WriteFile(xPath, []byte("created"), 0o600); err != nil {
				t.Fatal(err)
			}
			select {
			case event := <-events:
				if _, ok := event.paths[xPath]; !ok {
					t.Fatalf("event paths = %v, want %q", event.paths, xPath)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("packet prefilter missed a name in a directory with multiple expected paths")
			}
		})
	}
}

func TestSymlinkKeepsDirectoryWatch(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	path := filepath.Join(dir, "log")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	line, err := newLineCond("DONE", path, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, cleanup, err := watchFiles(ctx, []cond{line})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); cleanup() }()
	if got := countInotifyWatches(t); got != 2 {
		t.Fatalf("inotify watches for a symlink = %d, want directory and target file", got)
	}
}

func TestInotifyCooldownRespondsToCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	done := make(chan bool, 1)
	go func() { done <- waitContextTimer(ctx, timer, time.Second) }()
	cancel()
	select {
	case completed := <-done:
		if completed {
			t.Fatal("cooldown returned as elapsed after context cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("cooldown did not respond to context cancellation")
	}
}

func TestInotifyOverflowSkipsCooldown(t *testing.T) {
	if got := inotifyEventCooldown(true, true, true); got != 0 {
		t.Fatalf("overflow cooldown = %s, want immediate drain", got)
	}
	if got := inotifyEventCooldown(true, false, false); got != inotifyReadCooldown {
		t.Fatalf("relevant event cooldown = %s, want %s", got, inotifyReadCooldown)
	}
	if got := inotifyEventCooldown(false, true, false); got != inotifyWriteCooldown {
		t.Fatalf("write cooldown = %s, want %s", got, inotifyWriteCooldown)
	}
}

type retryFDCheck struct {
	t     *testing.T
	err   error
	calls int
}

func (c *retryFDCheck) check(context.Context) (bool, error) {
	c.calls++
	if c.calls == 1 {
		return false, c.err
	}
	if got := countInotifyFDs(c.t); got != 0 {
		return false, fmt.Errorf("inotify descriptors after EMFILE retry = %d", got)
	}
	return true, nil
}

func (*retryFDCheck) String() string { return "retry-fd-check" }
func (*retryFDCheck) state() string  { return "waiting" }

func TestRunRetriesEMFILEWithoutWatchers(t *testing.T) {
	dir := t.TempDir()
	graft := filepath.Join(dir, "graft")
	if err := os.WriteFile(graft, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	base, err := parseArgs([]string{"idle", "--timeout", "1s"}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	idle := base.conds[0].(*idleCond)
	idle.graft = filepath.Join(dir, "missing")
	if _, err := idle.check(context.Background()); err == nil || idle.done != nil {
		t.Fatalf("failed graft start must leave idle retryable: err=%v done=%v", err, idle.done)
	}
	idle.graft = graft
	if _, err := idle.check(context.Background()); err != nil {
		t.Fatalf("idle retry after failed start: %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		ok, err := idle.check(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("idle graft retry did not finish")
		}
		time.Sleep(time.Millisecond)
	}
	path := filepath.Join(dir, "log")
	base, err = parseArgs([]string{"line", "NEVER", path, "--timeout", "1s"}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	base.any = true
	never := base.conds
	for _, lack := range []error{unix.EMFILE, unix.ENFILE} {
		check := &retryFDCheck{t: t, err: lack}
		base.conds = append([]cond{&idleCond{graft: graft}, check}, never...)
		if code := run(context.Background(), base, io.Discard, io.Discard); code != 0 {
			t.Fatalf("run after a retry on %v = %d, want 0", lack, code)
		}
		if check.calls != 2 {
			t.Fatalf("%v: condition checks = %d, want retry once", lack, check.calls)
		}
	}
}

func TestGoneIsAboutThePathNotItsTarget(t *testing.T) {
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink("missing", link); err != nil {
		t.Fatal(err)
	}
	c := &goneCond{path: link}
	if ok, err := c.check(t.Context()); ok || err != nil {
		t.Errorf("a dangling link: %t, %v", ok, err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.check(t.Context()); !ok || err != nil {
		t.Errorf("removed: %t, %v", ok, err)
	}
}

// Another process that got the PID later is not the one waited for.
func TestExitOfAReusedPID(t *testing.T) {
	c, err := newExitCond([]int{os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := c.check(t.Context()); ok || err != nil {
		t.Errorf("running: %t, %v", ok, err)
	}
	c.start[os.Getpid()] = "earlier"
	if ok, err := c.check(t.Context()); !ok || err != nil {
		t.Errorf("the PID of another process: %t, %v", ok, err)
	}
}

func TestTimeoutReportSkipsMetLines(t *testing.T) {
	conds := []cond{&lineCond{path: "a", skipped: true}, &fileCond{path: "b"}}
	if msg := timeoutReport(conds, []bool{true, false}, time.Now()); strings.Contains(msg, "--after") {
		t.Errorf("advice to go on from a line of a met condition: %s", msg)
	}
}

// writingCheck writes to a watched file while it is checked first, and is met by the check after that.
type writingCheck struct {
	path   string
	checks int
}

func (c *writingCheck) check(context.Context) (bool, error) {
	if c.checks++; c.checks > 1 {
		return true, nil
	}
	return false, appendFile(c.path, "event\n")
}

func (*writingCheck) String() string { return "writing-check" }
func (*writingCheck) state() string  { return "waiting" }

// A file event brings a check of that file alone; the next tick checks the other conditions again.
func TestTickAfterAnEventChecksEverything(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := appendFile(path, "start\n"); err != nil {
		t.Fatal(err)
	}
	line, err := newLineCond("NEVER", path, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	// the tick comes after the event and its debounce
	opts := options{conds: []cond{line, &writingCheck{path: path}}, any: true, every: 3 * inotifyCheckInterval, timeout: 20 * inotifyCheckInterval}
	var out bytes.Buffer
	if code := run(t.Context(), opts, &out, io.Discard); code != 0 {
		t.Errorf("code %d: %s", code, out.String())
	}
}

func TestMetConditionStaysMet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := appendFile(path, "x"); err != nil {
		t.Fatal(err)
	}
	conds, met := []cond{&fileCond{path: path}}, make([]bool, 1)
	for range 2 {
		if _, err := checkConditions(t.Context(), conds, met, false, nil, false); err != nil || !met[0] {
			t.Fatalf("met %t, %v", met[0], err)
		}
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEventChecksOnlyChangedLineCondition(t *testing.T) {
	dir := t.TempDir()
	conds := make([]cond, 300)
	met := make([]bool, len(conds))
	for i := range conds {
		path := filepath.Join(dir, fmt.Sprintf("log-%d", i))
		if err := os.WriteFile(path, []byte("initial\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		line, err := newLineCond("NEVER", path, false, 0)
		if err != nil {
			t.Fatal(err)
		}
		conds[i] = line
	}
	if _, err := checkConditions(context.Background(), conds, met, false, nil, false); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(conds); i++ {
		if err := os.Remove(conds[i].(*lineCond).path); err != nil {
			t.Fatal(err)
		}
	}
	path := conds[0].(*lineCond).path
	if err := appendFile(path, "changed\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := checkConditions(context.Background(), conds, met, true, map[string]struct{}{path: {}}, false); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(conds); i++ {
		if conds[i].(*lineCond).absent {
			t.Fatalf("unrelated line condition %d was checked on the file event", i)
		}
	}
}

func TestWatcherFDsCloseOnlyAfterReaderStops(t *testing.T) {
	done := make(chan struct{})
	closed := make(chan struct{})
	go closeAfterWatcher(done, func() { close(closed) })
	select {
	case <-closed:
		t.Fatal("descriptor closed before watcher stopped")
	case <-time.After(20 * time.Millisecond):
	}
	close(done)
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("descriptor was not closed after watcher stopped")
	}
}

func TestFileWatcherIdleDoesNotPoll(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quiet")
	line, err := newLineCond("NEVER", path, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	events, cleanup, err := watchFiles(ctx, []cond{line})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); cleanup() }()
	if events == nil {
		t.Fatal("file watcher unavailable")
	}
	deadline := time.Now().Add(time.Second)
	for countInotifyFDs(t) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if countInotifyFDs(t) == 0 {
		t.Fatal("inotify watcher did not start")
	}
	select {
	case event := <-events:
		t.Fatalf("quiet file produced an event: %#v", event)
	case <-time.After(250 * time.Millisecond):
	}
}

func processContextSwitchesForPID(t *testing.T, pid int) int {
	t.Helper()
	tasks, err := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, task := range tasks {
		data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "task", task.Name(), "status"))
		if err != nil {
			t.Fatalf("read context switches for task %s: %v", task.Name(), err)
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			if strings.HasPrefix(line, "voluntary_ctxt_switches:") || strings.HasPrefix(line, "nonvoluntary_ctxt_switches:") {
				fields := strings.Fields(line)
				if len(fields) == 2 {
					count, parseErr := strconv.Atoi(fields[1])
					if parseErr == nil {
						total += count
					}
				}
			}
		}
	}
	return total
}

func countInotifyFDs(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if err == nil && strings.HasPrefix(target, "anon_inode:inotify") {
			count++
		}
	}
	return count
}

func countInotifyWatches(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		fdPath := filepath.Join("/proc/self/fd", entry.Name())
		target, err := os.Readlink(fdPath)
		if err != nil || !strings.HasPrefix(target, "anon_inode:inotify") {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc/self/fdinfo", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			if strings.HasPrefix(line, "inotify wd:") {
				count++
			}
		}
	}
	return count
}

func TestLineEventDoesNotMatchIncompleteLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	opts, err := parseArgs([]string{"line", "^READY$", path, "--every", "2s", "--timeout", "600ms"}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	done := make(chan int, 1)
	writes := make(chan error, 2)
	go func() { done <- run(context.Background(), opts, &out, &errOut) }()
	writerDone := make(chan time.Time, 1)
	go func() {
		time.Sleep(100 * time.Millisecond)
		writes <- appendFile(path, "READY")
		time.Sleep(100 * time.Millisecond)
		writes <- appendFile(path, "-not-ready\n")
		writerDone <- time.Now()
	}()
	started := time.Now()
	var code int
	select {
	case code = <-done:
	case <-time.After(time.Second):
		t.Fatal("wfor did not return at its timeout")
	}
	for range 2 {
		if err := <-writes; err != nil {
			t.Fatal(err)
		}
	}
	if writtenAt := <-writerDone; writtenAt.After(started.Add(600 * time.Millisecond)) {
		t.Fatalf("writes happened after the test wait ended: %s", writtenAt.Sub(started))
	}
	if code != exitTimeout || !strings.Contains(out.String(), "still waiting: line") {
		t.Fatalf("incomplete line counted: code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestLineTickMatchesIncompleteLiteralAfterEventScan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial.log")
	if err := os.WriteFile(path, []byte("prefixREADYtail"), 0o600); err != nil {
		t.Fatal(err)
	}
	line, err := newLineCond("READY", path, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if matched, err := checkCondition(t.Context(), line, true); err != nil || matched {
		t.Fatalf("event check matched incomplete line: matched=%v err=%v", matched, err)
	}
	if matched, err := line.check(context.Background()); err != nil || !matched {
		t.Fatalf("tick missed incomplete literal line: matched=%v err=%v", matched, err)
	}
}

func TestLineLiteralFindsSameInodePartialRewrite(t *testing.T) {
	for _, tc := range []struct {
		name, before, after, expr, want string
	}{
		{"same-length", "WAIT", "DONE", "DONE", "DONE"},
		{"longer", "RUNNING", "DONE_OK!", "DONE", "DONE_OK!"},
		{"later-line", "x\nWAIT", "x\nDONE", "DONE", "DONE"},
		{"literal-prefix-regexp", "WAIT", "DONE", "DON[E]", "DONE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "log")
			if err := os.WriteFile(path, []byte(tc.before), 0o600); err != nil {
				t.Fatal(err)
			}
			line, err := newLineCond(tc.expr, path, false, 0)
			if err != nil {
				t.Fatal(err)
			}
			if matched, err := line.check(context.Background()); err != nil || matched {
				t.Fatalf("before rewrite: matched=%v err=%v", matched, err)
			}
			if err := os.WriteFile(path, []byte(tc.after), 0o600); err != nil {
				t.Fatal(err)
			}
			if matched, err := line.check(context.Background()); err != nil || !matched || line.hit != tc.want {
				t.Fatalf("after rewrite: matched=%v hit=%q err=%v", matched, line.hit, err)
			}
		})
	}
}

func TestLineTruncateResetsConsumedOffset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(path, []byte("long old line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	line, err := newLineCond("DONE", path, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if matched, err := line.check(context.Background()); err != nil || matched {
		t.Fatalf("initial check: matched=%v err=%v", matched, err)
	}
	if err := os.WriteFile(path, []byte("DONE"), 0o600); err != nil {
		t.Fatal(err)
	}
	if matched, err := line.check(context.Background()); err != nil || !matched {
		t.Fatalf("after truncate: matched=%v err=%v", matched, err)
	}
}

// An event reads an unfinished line without judging it; then a shorter one takes its place.
func TestLineShorterTailAfterAnEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(path, []byte("DONE old\nold partial line"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := newLineCond("^DONE", path, false, 1)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := c.checkEvent(); ok || err != nil {
		t.Fatalf("event: %t, %v", ok, err)
	}
	if err := os.WriteFile(path, []byte("DONE old\nshort"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.check(t.Context()); ok || err != nil || c.state() != "1 lines, last: short" {
		t.Errorf("a shorter tail: %t, %v, %s; want no line from before the start", ok, err, c.state())
	}
	if err := os.WriteFile(path, []byte("DONE old\nDONE\nshort"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.check(t.Context()); !ok || err != nil || c.state() != "line 2: DONE" {
		t.Errorf("a whole line in place of the tail: %t, %v, %s", ok, err, c.state())
	}
}

func TestLineWatcherResubscribesAfterRename(t *testing.T) {
	inFakeTime(t, func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "log")
		if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		line, err := newLineCond("DONE", path, false, 0)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		events, cleanup, err := watchFiles(ctx, []cond{line})
		if err != nil || events == nil {
			t.Fatalf("watchFiles: events=%v err=%v", events, err)
		}
		defer func() { cancel(); cleanup() }()
		tmp := filepath.Join(dir, "new")
		if err := os.WriteFile(tmp, []byte("pending\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		select {
		case <-events:
		case <-time.After(time.Second):
			t.Fatal("rename did not wake watcher")
		}
		if err := appendFile(path, "DONE\n"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-events:
		case <-time.After(time.Second):
			t.Fatal("watcher did not resubscribe to renamed file")
		}
	})
}

func TestInotifyOverflowRebuildsSubscriptions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	dirs := map[string]map[string]uint32{dir: {"log": unix.IN_MODIFY | unix.IN_ATTRIB}}
	byWD, fileMasks, filePaths, paths, dirWDs := addInotifyWatches(fd, dirs)
	var event [unix.SizeofInotifyEvent]byte
	binary.LittleEndian.PutUint32(event[0:4], ^uint32(0))
	binary.LittleEndian.PutUint32(event[4:8], unix.IN_Q_OVERFLOW)
	out := make(chan fileEvent, 1)
	_, _, overflow := emitInotifyEventsForFiles(fd, event[:], true, nil, nil, nil, byWD, fileMasks, filePaths, paths, dirWDs, out)
	if !overflow {
		t.Fatal("IN_Q_OVERFLOW was not reported")
	}
	select {
	case got := <-out:
		if _, ok := got.paths[path]; !ok {
			t.Fatalf("overflow check paths = %v, missing %s", got.paths, path)
		}
	default:
		t.Fatal("overflow did not request condition check")
	}
	byWD, fileMasks, filePaths, paths, dirWDs = rebuildInotifyWatches(fd, paths)
	if err := appendFile(path, "changed"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4096)
	n, err := unix.Read(fd, buf)
	if err != nil {
		t.Fatal(err)
	}
	if relevant, _, _ := emitInotifyEventsForFiles(fd, buf[:n], false, nil, nil, nil, byWD, fileMasks, filePaths, paths, dirWDs, out); !relevant {
		t.Fatal("rebuilt subscription missed write")
	}
}

func TestInotifyOverflowRebuildsWatchForRenamedFile(t *testing.T) {
	inFakeTime(t, func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "log")
		target := filepath.Join(dir, "original")
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		keep := filepath.Join(dir, "keep")
		if err := os.Link(target, keep); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cooldownStarted := make(chan struct{}, 1)
		events, cleanup, err := watchFilesWithCooldownSignal(ctx, []cond{&lineCond{path: path}}, cooldownStarted)
		if err != nil || events == nil {
			t.Fatalf("watchFiles: events=%v err=%v", events, err)
		}
		defer func() { cancel(); cleanup() }()

		// A write starts the 10-second cooldown. Its time stands still while this test
		// overflows the kernel queue and so loses the subsequent rename event.
		if err := appendFile(path, "first"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-events:
		case <-time.After(time.Second):
			t.Fatal("initial write did not wake watcher")
		}
		select {
		case <-cooldownStarted:
		case <-time.After(time.Second):
			t.Fatal("watcher did not start write cooldown")
		}
		maxQueuedEventsData, err := os.ReadFile("/proc/sys/fs/inotify/max_queued_events")
		if err != nil {
			t.Fatal(err)
		}
		maxQueuedEvents, err := strconv.Atoi(strings.TrimSpace(string(maxQueuedEventsData)))
		if err != nil {
			t.Fatal(err)
		}
		from, to := filepath.Join(dir, "unrelated-1"), filepath.Join(dir, "unrelated-2")
		if err := os.WriteFile(from, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		for range maxQueuedEvents + 1 { // an event each: the kernel merges only equal ones in a row, and the names differ
			if err := unix.Rename(from, to); err != nil {
				t.Fatal(err)
			}
			from, to = to, from
		}
		replacement := filepath.Join(dir, "replacement")
		if err := os.WriteFile(replacement, []byte("replacement\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, path); err != nil {
			t.Fatal(err)
		}
		select {
		case <-cooldownStarted:
		case <-time.After(inotifyWriteCooldown + 2*time.Second):
			t.Fatal("watcher did not drain the overflowed queue")
		}
		if got := countInotifyWatches(t); got != 1 {
			t.Fatalf("inotify watches after overflow rebuild = %d, want current file only", got)
		}
		for {
			select {
			case <-events:
			default:
				goto drained
			}
		}
	drained:
		if err := appendFile(path, "after-overflow"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-events:
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("write to renamed file did not wake watcher after overflow rebuild")
		}
	})
}

func TestExitedPIDWatcherDoesNotBurnCPU(t *testing.T) {
	child := exec.Command("bash", "-c", "sleep 0.12")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Wait()
	opts, err := parseArgs([]string{"exit", strconv.Itoa(child.Process.Pid), "file", filepath.Join(t.TempDir(), "missing"), "--timeout", "400ms"}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	before := processCPU(t)
	code := run(context.Background(), opts, io.Discard, io.Discard)
	after := processCPU(t)
	if code != exitTimeout {
		t.Fatalf("run code=%d, want timeout", code)
	}
	if used := after - before; used >= 100*time.Millisecond {
		t.Fatalf("process CPU during wait = %s, want < 100ms", used)
	}
}

func TestExitWatcherCancellationWithManyPIDs(t *testing.T) {
	args := []string{"exit"}
	children := make([]*exec.Cmd, 0, 6)
	for range 6 {
		child := exec.Command("sleep", "30")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		children = append(children, child)
		args = append(args, strconv.Itoa(child.Process.Pid))
	}
	defer func() {
		for _, child := range children {
			_ = proc.SignalChild(child.Process.Pid, syscall.SIGKILL)
			_ = child.Wait()
		}
	}()
	args = append(args, "file", filepath.Join(t.TempDir(), "missing"), "--timeout", "100ms")
	opts, err := parseArgs(args, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	code := run(context.Background(), opts, io.Discard, io.Discard)
	if elapsed := time.Since(started); code != exitTimeout || elapsed > 15*time.Second {
		t.Fatalf("run code=%d after %s, want timeout while the processes still run", code, elapsed)
	}
}

func TestExitWatcherRLimit(t *testing.T) {
	t.Parallel()
	const helperEnv = "AKIT_WFOR_RLIMIT_HELPER"
	if os.Getenv(helperEnv) == "1" {
		var limit unix.Rlimit
		if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
			t.Fatal(err)
		}
		if limit.Cur > 32 {
			limit.Cur = 32
			if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
				t.Fatal(err)
			}
		}
		child := exec.Command("sleep", "30")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = proc.SignalChild(child.Process.Pid, syscall.SIGKILL)
			_ = child.Wait()
		}()
		args := []string{"exit"}
		for range 40 {
			args = append(args, strconv.Itoa(child.Process.Pid))
		}
		args = append(args, "--timeout", "150ms", "--every", "1s")
		opts, err := parseArgs(args, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		if code := run(context.Background(), opts, io.Discard, io.Discard); code != exitTimeout {
			t.Fatalf("run code=%d, want timeout with pidfd as an optional watcher", code)
		}

		// A pidfd opens for the main thread, whose id is that of the process: the failure needs another one, alive to the end.
		tids, stop := make(chan int), make(chan struct{})
		defer close(stop)
		tid := os.Getpid()
		for tid == os.Getpid() {
			go func() {
				runtime.LockOSThread()
				tids <- unix.Gettid()
				<-stop
			}()
			tid = <-tids
		}
		if fd, err := unix.PidfdOpen(tid, 0); err == nil {
			_ = unix.Close(fd)
			t.Fatalf("a pidfd opened for the thread %d: the test needs one that does not", tid)
		}
		quick := exec.Command("bash", "-c", "sleep 0.15")
		if err := quick.Start(); err != nil {
			t.Fatal(err)
		}
		defer quick.Wait()
		args = []string{"exit", strconv.Itoa(tid), "exit", strconv.Itoa(quick.Process.Pid), "--any", "--timeout", "20s", "--every", "1h"}
		opts, err = parseArgs(args, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		if code := run(context.Background(), opts, io.Discard, io.Discard); code != 0 {
			t.Fatalf("run code=%d after one pidfd open failure, want remaining pidfd to wake run", code)
		}
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestExitWatcherRLimit$")
	cmd.Env = append(os.Environ(), helperEnv+"=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("RLIMIT helper: %v\n%s", err, output)
	}
}

// A process of many conditions takes only the descriptors that are free.
func TestExitPidfdsLeaveRoom(t *testing.T) {
	free, err := availableFDs()
	if err != nil {
		t.Fatal(err)
	}
	pids := slices.Repeat([]int{os.Getpid()}, 20)
	for _, tc := range []struct{ reserved, most int }{{free, 0}, {free - 15, 15}} {
		fds, err := openExitPidfds(pids, tc.reserved)
		closeFDs(fds)
		if err != nil || len(fds) > tc.most || tc.most > 0 && len(fds) == 0 {
			t.Errorf("%d of %d descriptors reserved: %d opened, %v", tc.reserved, free, len(fds), err)
		}
	}
}

func processCPU(t *testing.T) time.Duration {
	t.Helper()
	var usage unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_SELF, &usage); err != nil {
		t.Fatal(err)
	}
	return time.Duration(usage.Utime.Sec+usage.Stime.Sec)*time.Second + time.Duration(usage.Utime.Usec+usage.Stime.Usec)*time.Microsecond
}

func TestKernelWakeExit(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run(strconv.Itoa(count)+" process(es)", func(t *testing.T) {
			args := []string{"exit"}
			var children []*exec.Cmd
			for range count {
				cmd := exec.Command("bash", "-c", "sleep 0.2")
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				children = append(children, cmd)
				args = append(args, strconv.Itoa(cmd.Process.Pid))
			}
			defer func() {
				for _, cmd := range children {
					_ = cmd.Wait()
				}
			}()
			args = append(args, "--every", "10s", "--timeout", "3s")
			assertWake(t, args, func() error { return nil })
		})
	}
}

func assertWake(t *testing.T, args []string, change func() error) {
	t.Helper()
	opts, err := parseArgs(args, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- run(context.Background(), opts, &out, &errOut) }()
	started := time.Now()
	if err := change(); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("wake after %s, code=%d stdout=%q stderr=%q", time.Since(started), code, out.String(), errOut.String())
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("condition did not wake promptly")
	}
}

func TestTimeoutSaysWhatIsMissing(t *testing.T) {
	dir := t.TempDir()
	have := filepath.Join(dir, "have")
	if err := appendFile(have, "x"); err != nil {
		t.Fatal(err)
	}
	code, out, _ := wfor(t, "file", filepath.Join(dir, "none"), "file", have, "--every", "10ms", "--timeout", "100ms")
	if code != 1 || !strings.Contains(out, "still waiting: file "+dir+"/none (absent); met: file "+have) ||
		!strings.HasSuffix(out, "; to keep waiting run the same wfor again"+inBackgroundWords+"\n") {
		t.Errorf("code %d: %s", code, out)
	}
	code, out, _ = wfor(t, "file", filepath.Join(dir, "none"), "file", have, "--any", "--timeout", "100ms")
	if code != 0 || !strings.Contains(out, "done in 0s: file "+have) {
		t.Errorf("--any: code %d: %s", code, out)
	}
}

func TestLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := appendFile(path, "PASS old\n"); err != nil {
		t.Fatal(err)
	}
	code, out, _ := wfor(t, "line", "^PASS", path, "--timeout", "1s")
	if code != 0 || !strings.Contains(out, "(line 1: PASS old)") {
		t.Errorf("code %d: %s", code, out)
	}
	// --new: старое не в счёт; недописанная строка тоже находится
	later(t, 50*time.Millisecond, func() error { return appendFile(path, "build\nPASS new") })
	code, out, _ = wfor(t, "line", "^PASS", path, "--new", "--every", "10ms", "--timeout", "5s")
	if code != 0 || !strings.Contains(out, "(line 3: PASS new)") {
		t.Errorf("--new: code %d: %s", code, out)
	}
	code, out, _ = wfor(t, "line", "FAIL", path, "--every", "10ms", "--timeout", "50ms")
	if code != exitTimeout || !strings.Contains(out, "2 lines, last: PASS new") {
		t.Errorf("timeout: code %d: %s", code, out)
	}
}

func TestLineFileRewritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := appendFile(path, "a long first line\nanother line\n"); err != nil {
		t.Fatal(err)
	}
	opts, err := parseArgs([]string{"line", "^ok", path}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	c := opts.conds[0]
	if ok, err := c.check(context.Background()); ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if err := os.WriteFile(path, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.check(context.Background()); !ok || err != nil || c.state() != "line 1: ok" {
		t.Errorf("rewritten file: %v %v %s", ok, err, c.state())
	}
}

func TestCheckErrorStops(t *testing.T) {
	code, _, errOut := wfor(t, "line", "x", t.TempDir(), "--timeout", "1s")
	if code != exitUsage || !strings.Contains(errOut, "is a directory") {
		t.Errorf("code %d: %s", code, errOut)
	}
}

func TestExit(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	// родитель не прибирает процесс: он станет зомби, а это тоже конец
	t.Cleanup(func() {
		_ = proc.SignalChild(pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	code, out, _ := wfor(t, "exit", itoa(pid), "--every", "10ms", "--timeout", "100ms")
	if code != exitTimeout || !strings.Contains(out, "running: "+itoa(pid)+" (sleep)") {
		t.Errorf("code %d: %s", code, out)
	}
	later(t, 50*time.Millisecond, func() error { return proc.SignalChild(pid, syscall.SIGKILL) })
	code, out, _ = wfor(t, "exit", itoa(pid), "--every", "10ms", "--timeout", "20s")
	if code != 0 || !strings.Contains(out, "(exited)") {
		t.Errorf("code %d: %s", code, out)
	}
	for name, ended := range map[string]int{"zombie": pid, "no such process": 1<<22 + 1} { // the kernel gives no PID above 1<<22
		code, out, _ = wfor(t, "exit", itoa(ended), "--timeout", "1s")
		if code != 0 || !strings.Contains(out, "not running at start: "+itoa(ended)) {
			t.Errorf("%s at start: code %d: %s", name, code, out)
		}
	}
}

func TestOk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flag")
	later(t, 50*time.Millisecond, func() error { return appendFile(path, "x") })
	code, out, _ := wfor(t, "ok", "test -e "+path, "--every", "10ms", "--timeout", "5s")
	if code != 0 || !strings.Contains(out, "last exit 0") {
		t.Errorf("code %d: %s", code, out)
	}
	now := time.Now()
	failed := &okCond{cmd: "echo not yet; exit 3", every: time.Second, now: func() time.Time { return now }}
	for range 2 { // the second check is before the next run
		ok, err := checkToEnd(context.Background(), failed)
		if ok || err != nil || failed.state() != "1 run(s), last exit 3, output: not yet" {
			t.Fatalf("failed command state: ok=%v err=%v state=%q", ok, err, failed.state())
		}
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	cut := &okCond{cmd: "true", every: time.Second, now: time.Now}
	if ok, err := checkToEnd(ended, cut); ok || err != nil || cut.state() != "no run finished yet" {
		t.Errorf("a run cut by the end of the wait: ok=%v err=%v state=%q", ok, err, cut.state())
	}
	failed.next = time.Now().Add(time.Hour)
	opts := options{conds: []cond{failed}, timeout: time.Millisecond, every: time.Hour}
	var outBuf, errBuf bytes.Buffer
	code = run(context.Background(), opts, &outBuf, &errBuf)
	out = outBuf.String()
	if code != exitTimeout || !strings.Contains(out, "last exit 3, output: not yet") {
		t.Errorf("code %d: %s", code, out)
	}
}

func TestOkTimeoutKillsProcessGroup(t *testing.T) {
	t.Parallel()
	pidPath := filepath.Join(t.TempDir(), "pid")
	var data []byte
	// A busy machine may not start the command in a short time: then the wait repeats with a longer one.
	for timeout := 250 * time.Millisecond; len(data) == 0; timeout *= 4 {
		if timeout > 20*time.Second {
			t.Fatal("the command did not start before the timeout")
		}
		start := time.Now()
		code, out, _ := wfor(t, "ok", "sleep 60 & echo $! >"+pidPath+"; wait", "--timeout", timeout.String())
		if elapsed := time.Since(start); elapsed > timeout+10*time.Second || code != exitTimeout {
			t.Fatalf("the timeout of %s returned after %s with code %d: %s", timeout, elapsed, code, out)
		}
		var err error
		if data, err = os.ReadFile(pidPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	if stat, err := proc.ReadStat("/proc", pid); err == nil && stat.State != "Z" && stat.State != "X" {
		t.Fatalf("timed out child %d is still alive: %+v", pid, stat)
	}
}

func TestOkKillsLeftoverProcesses(t *testing.T) {
	pidPath := filepath.Join(t.TempDir(), "pid")
	cond := &okCond{cmd: "sleep 2 & echo $! >" + pidPath + "; exit 0", every: time.Second, now: time.Now}
	ok, err := checkToEnd(context.Background(), cond)
	if !ok || err != nil {
		t.Fatalf("successful command returned ok=%v err=%v", ok, err)
	}
	t.Cleanup(func() {
		if _, err := proc.StopChildGroup(cond.lastCommand, 0, syscall.SIGKILL); err != nil {
			t.Errorf("stop test command group: %v", err)
		}
	})
	data, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	if stat, err := proc.ReadStat("/proc", pid); err == nil && stat.State != "Z" && stat.State != "X" {
		t.Fatalf("background process %d is still alive: %+v", pid, stat)
	}
}

func TestRepeatedOkChecksReapOrphans(t *testing.T) {
	if os.Getenv("WFOR_ORPHAN_REAPER_HELPER") == "1" {
		groups := make(map[int]bool)
		for range 8 {
			cond := &okCond{cmd: "sleep 0.01 & exit 1", every: time.Hour, now: time.Now}
			if ok, err := checkToEnd(context.Background(), cond); ok || err != nil {
				os.Exit(70)
			}
			groups[cond.lastCommand.Process.Pid] = true
		}
		entries, err := os.ReadDir("/proc")
		if err != nil {
			os.Exit(71)
		}
		var zombies []string
		for _, entry := range entries {
			pid, err := strconv.Atoi(entry.Name())
			if err != nil || pid <= 1 {
				continue
			}
			stat, err := proc.ReadStat("/proc", pid)
			if err == nil && stat.Ppid == os.Getpid() && stat.State == "Z" && groups[stat.Pgid] {
				zombies = append(zombies, strconv.Itoa(pid))
			}
		}
		if len(zombies) > 0 {
			_ = os.WriteFile(os.Getenv("WFOR_ORPHAN_REAPER_ZOMBIES"), []byte(strings.Join(zombies, "\n")), 0o600)
			os.Exit(72)
		}
		os.Exit(0)
	}
	zombies := filepath.Join(t.TempDir(), "zombies")
	helper := exec.Command(os.Args[0], "-test.run=^TestRepeatedOkChecksReapOrphans$")
	helper.Env = append(os.Environ(), "WFOR_ORPHAN_REAPER_HELPER=1", "WFOR_ORPHAN_REAPER_ZOMBIES="+zombies)
	if output, err := helper.CombinedOutput(); err != nil {
		if data, readErr := os.ReadFile(zombies); readErr == nil {
			for field := range strings.FieldsSeq(string(data)) {
				pid, parseErr := strconv.Atoi(field)
				if parseErr == nil {
					var status syscall.WaitStatus
					_, _ = syscall.Wait4(pid, &status, syscall.WNOHANG, nil)
				}
			}
		}
		t.Fatalf("repeated orphan checks left a zombie or failed: %v; output=%s", err, output)
	}
}

// The end of graft is the end of the wait only when graft says the machine is calm. The end of the wait asks graft to
// leave its queue and is no failure of graft.
func TestIdleEndOfGraft(t *testing.T) {
	graft := filepath.Join(t.TempDir(), "graft")
	if err := unix.Mkfifo(graft+".ready", 0o600); err != nil {
		t.Fatal(err)
	}
	start := func(ctx context.Context, script string) *idleCond {
		t.Helper()
		if err := os.WriteFile(graft, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		c := &idleCond{graft: graft}
		if ok, err := c.check(ctx); ok || err != nil {
			t.Fatalf("at the start: %t, %v", ok, err)
		}
		return c
	}
	atEnd := func(ctx context.Context, c *idleCond) (bool, error) {
		select {
		case err := <-c.done: // graft has exited: the check sees that
			c.done <- err
		case <-time.After(20 * time.Second):
			t.Fatal("graft did not exit")
		}
		return c.check(ctx)
	}
	if ok, err := atEnd(t.Context(), start(t.Context(), "echo queue is broken; exit 3")); ok || err == nil || !strings.Contains(err.Error(), "queue is broken") {
		t.Errorf("graft failed: %t, %v", ok, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	c := start(ctx, `sleep 30 & trap 'kill $!; echo left the queue; exit 1' TERM; echo > "$0.ready"; wait`)
	if _, err := os.ReadFile(graft + ".ready"); err != nil {
		t.Fatal(err)
	}
	cancel()
	if ok, err := atEnd(ctx, c); ok || err != nil || c.state() != "graft queue: left the queue" {
		t.Errorf("the wait ended: %t, %v, %s", ok, err, c.state())
	}
}

func TestTime(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	const left = 100 * time.Millisecond
	var begun time.Time
	// The clock runs from its first reading, by parseArgs: a delay before that does not make the time a past one.
	clock := func() time.Time {
		if begun.IsZero() {
			begun = time.Now()
		}
		return at.Add(time.Since(begun) - left)
	}
	opts, err := parseArgs([]string{"time", at.Format(time.RFC3339), "--every", "10ms", "--timeout", "20s"}, clock)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code := run(context.Background(), opts, &out, io.Discard)
	if code != 0 || !strings.Contains(out.String(), "(reached)") || time.Since(begun) < left {
		t.Errorf("code %d after %s: %s", code, time.Since(begun), out.String())
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// Файл заменяют целиком: mv нового поверх (другой inode) или перезапись на месте более длинным текстом. Обе замены
// читаются сначала, а не с прежнего смещения (было: ждали до таймаута при готовой версии).
func TestLineFileReplaced(t *testing.T) {
	for name, replace := range map[string]func(path, text string) error{
		"mv": func(path, text string) error {
			if err := os.WriteFile(path+".tmp", []byte(text), 0o644); err != nil {
				return fmt.Errorf("write tmp: %w", err)
			}
			return os.Rename(path+".tmp", path)
		},
		"in place": func(path, text string) error { return os.WriteFile(path, []byte(text), 0o644) },
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state")
			if err := os.WriteFile(path, []byte("pending\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"line", "^ready v", path}, {"line", "^ready v", path, "--new"}} {
				opts, err := parseArgs(args, time.Now)
				if err != nil {
					t.Fatal(err)
				}
				c := opts.conds[0]
				if ok, err := c.check(context.Background()); ok || err != nil {
					t.Fatalf("%q before: %v %v", args, ok, err)
				}
				if err := replace(path, "ready v1.23.110\n"); err != nil {
					t.Fatal(err)
				}
				if ok, err := c.check(context.Background()); !ok || err != nil || c.state() != "line 1: ready v1.23.110" {
					t.Errorf("%q: %v %v %s", args, ok, err, c.state())
				}
				if err := os.WriteFile(path, []byte("pending\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// A replacement is told by the inode or by the start and the end of what was read, whatever its size and time.
func TestLineReplacementOfTheSameSize(t *testing.T) {
	block := func(first string) string { return first + strings.Repeat(".", markLen-len(first)) + "\n" }
	const other, ready = "other", "ready"
	at := time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		name     string
		content  string
		newInode bool
		sameTime bool
	}{
		{"start rewritten", block(ready) + block(other) + block(other), false, false},
		{"end rewritten", block(other) + block(other) + block(ready), false, false},
		{"another file with the same ends", block(other) + block(ready) + block(other), true, false},
		{"another file of the same time", block(other) + block(ready) + block(other), true, true},
	} {
		path := filepath.Join(t.TempDir(), "log")
		write := func(path, text string, at time.Time) {
			t.Helper()
			if err := errors.Join(os.WriteFile(path, []byte(text), 0o600), os.Chtimes(path, at, at)); err != nil {
				t.Fatal(err)
			}
		}
		write(path, strings.Repeat(block(other), 3), at)
		c, err := newLineCond("^ready", path, false, 0)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := c.check(t.Context()); ok || err != nil {
			t.Fatalf("%s: before: %t, %v", tc.name, ok, err)
		}
		changed := at
		if !tc.sameTime {
			changed = at.Add(time.Minute)
		}
		if tc.newInode {
			write(path+".new", tc.content, changed)
			if err := os.Rename(path+".new", path); err != nil {
				t.Fatal(err)
			}
		} else {
			write(path, tc.content, changed)
		}
		if ok, err := c.check(t.Context()); !ok || err != nil {
			t.Errorf("%s: %t, %v", tc.name, ok, err)
		}
	}
}

// An unfinished line counts at a tick, be it read together with whole lines or in two pieces.
func TestLineUnfinished(t *testing.T) {
	for _, expr := range []string{"READY", "READ[XY]"} {
		for _, pieces := range [][]string{{"build\nREADY"}, {"build\nREA", "DY"}, {"REA", "DY"}} {
			path := filepath.Join(t.TempDir(), "log")
			c, err := newLineCond(expr, path, false, 0)
			if err != nil {
				t.Fatal(err)
			}
			for i, piece := range pieces {
				if err := appendFile(path, piece); err != nil {
					t.Fatal(err)
				}
				if ok, err := c.check(t.Context()); ok != (i == len(pieces)-1) || err != nil {
					t.Errorf("%s: %q after piece %d: %t, %v", expr, pieces, i, ok, err)
				}
			}
		}
	}
}

// Дописывание в тот же файл не сбивает смещение: старые строки не читаются второй раз.
func TestLineAppendKeepsOffset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := appendFile(path, "one\n"); err != nil {
		t.Fatal(err)
	}
	opts, err := parseArgs([]string{"line", "^three", path}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	c := opts.conds[0]
	for _, more := range []string{"two\n", "three\n"} {
		if _, err := c.check(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := appendFile(path, more); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := c.check(context.Background()); !ok || err != nil || c.state() != "line 3: three" {
		t.Errorf("%v %v %s", ok, err, c.state())
	}
}

// Срок по умолчанию — для ожидания в фоне: длиннее обычного прогона, короче часа жизни кэша промптов; справка
// называет его и не советует повторять вызов на переднем плане.
func TestDefaultTimeoutIsForBackgroundWait(t *testing.T) {
	opts, err := parseArgs([]string{"exit", "1"}, time.Now)
	if err != nil || opts.timeout != 30*time.Minute {
		t.Errorf("default timeout %s, %v; want 30m", opts.timeout, err)
	}
	_, entry, _ := strings.Cut(usage, "\n  --timeout D ")
	entry, _, _ = strings.Cut(entry, "\n  --every ")
	entry = strings.Join(strings.Fields(entry), " ")
	if !strings.Contains(entry, "(default 30m)") || !strings.Contains(entry, inBackgroundWords) {
		t.Errorf("--timeout in the help: %q", entry)
	}
}

const inBackgroundWords = "; if the end of a background task wakes you, run it as one (not with &) and end your turn"

// Повтор с --after продолжает с места прошлого вызова и не теряет строки, дописанные между вызовами.
func TestRerunContinues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := appendFile(path, "PASS old\nbuild\n"); err != nil {
		t.Fatal(err)
	}
	code, out, _ := wfor(t, "line", "^PASS", path, "--new", "--every", "10ms", "--timeout", "50ms")
	if code != exitTimeout || !strings.Contains(out, "run it again with --after 2 in place of --new/--after"+inBackgroundWords) ||
		!strings.Contains(out, "(2 lines, last: build)") {
		t.Fatalf("code %d: %s", code, out)
	}
	// между вызовами дописали итог: --new его бы пропустил, --after 2 — находит
	if err := appendFile(path, "PASS new\n"); err != nil {
		t.Fatal(err)
	}
	code, out, _ = wfor(t, "line", "^PASS", path, "--after", "2", "--timeout", "1s")
	if code != 0 || !strings.Contains(out, "(line 3: PASS new)") {
		t.Errorf("--after: code %d: %s", code, out)
	}
	code, out, _ = wfor(t, "line", "^PASS", path, "line", "^FAIL", path, "--new", "--every", "10ms", "--timeout", "50ms")
	if code != exitTimeout || !strings.Contains(out, "own --after (lines read: "+path+" 3, "+path+" 3)"+inBackgroundWords) {
		t.Errorf("two line conditions: code %d: %s", code, out)
	}
}

// Неполная последняя строка, бывшая в файле до старта, с --new не в счёт ни сразу, ни дописанная.
func TestNewSkipsPartialLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := appendFile(path, "build\nold DONE"); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := wfor(t, "line", "DONE", path, "--new", "--every", "10ms", "--timeout", "50ms"); code != exitTimeout ||
		!strings.Contains(out, "--after 2 in place of") || !strings.Contains(out, "(1 lines and one begun before the start, last: build)") {
		t.Errorf("прежняя неполная строка засчитана сразу или не в подсказке --after: code %d: %s", code, out)
	}
	// повтор по подсказке, пока строка не дописана, тоже её не засчитывает
	if code, out, _ := wfor(t, "line", "DONE", path, "--after", "2", "--every", "10ms", "--timeout", "50ms"); code != exitTimeout {
		t.Errorf("--after 2 засчитал прежнюю неполную строку: code %d: %s", code, out)
	}
	c, err := newLineCond("DONE", path, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := appendFile(path, " tail"); err != nil {
		t.Fatal(err)
	}
	if hit, err := c.check(t.Context()); hit || err != nil {
		t.Fatalf("недописанная прежняя строка: hit %v %v", hit, err)
	}
	if err := appendFile(path, "\nDONE new\n"); err != nil {
		t.Fatal(err)
	}
	if hit, err := c.check(t.Context()); !hit || err != nil || c.hitLine != 3 || c.hit != "DONE new" {
		t.Errorf("hit %v %v: line %d %q", hit, err, c.hitLine, c.hit)
	}
}

// Файл заменён (новый inode), пока ждали конца прежней неполной строки: новое содержимое — не прежнее, его первая
// строка в счёт.
func TestNewPartialLineThenReplaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log")
	if err := appendFile(path, "a\nold DONE"); err != nil {
		t.Fatal(err)
	}
	c, err := newLineCond("DONE", path, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if hit, err := c.check(t.Context()); hit || err != nil {
		t.Fatalf("прежняя неполная строка: hit %v %v", hit, err)
	}
	if err := appendFile(filepath.Join(dir, "new"), "DONE"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "new"), path); err != nil {
		t.Fatal(err)
	}
	if hit, err := c.check(t.Context()); !hit || err != nil || c.hitLine != 1 {
		t.Errorf("новый файл: hit %v %v, line %d", hit, err, c.hitLine)
	}
}

func TestWaitUntilClockTimeNearest(t *testing.T) {
	at := func(d, h, m int) time.Time { return time.Date(2026, 11, d, h, m, 0, 0, time.Local) }
	for _, c := range []struct {
		arg  string
		now  time.Time
		want time.Time
	}{
		{"00:03", at(2, 23, 56), at(3, 0, 3)},
		{"00:03:30", at(2, 23, 56), time.Date(2026, 11, 3, 0, 3, 30, 0, time.Local)},
		{"14:00", at(2, 12, 0), at(2, 14, 0)},
		{"21:00", at(2, 8, 0), at(2, 21, 0)},
		{"23:59", at(3, 0, 1), at(3, 23, 59)},
		{"07:00", at(2, 20, 0), at(3, 7, 0)},
		{"03.11 00:03", at(2, 23, 56), at(3, 0, 3)},
		{"00:03:00.5", at(2, 23, 56), time.Date(2026, 11, 3, 0, 3, 0, 5e8, time.Local)},
		{" 7:05 ", at(2, 6, 0), at(2, 7, 5)},
	} {
		got, err := waitUntil(c.arg, c.now)
		if err != nil || !got.Equal(c.want) {
			t.Errorf("waitUntil(%q, %s) = %s, %v; want %s", c.arg, c.now, got, err, c.want)
		}
	}
	for _, c := range []struct {
		arg  string
		now  time.Time
		want string
	}{
		{"12:00", at(2, 12, 5), "already past"},
		{"07:00", at(2, 8, 0), "already past"},
		{"02.11 00:03", at(2, 23, 56), "already past"},
		{"5m", at(2, 23, 56), "ago"},
		{"6mo", at(2, 23, 56), "ago"},
		{"200000d", at(2, 23, 56), "ago"},
		{"25:00", at(2, 23, 56), "25:00"},
	} {
		if got, err := waitUntil(c.arg, c.now); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("waitUntil(%q, %s) = %s, %v; want an error with %q", c.arg, c.now, got, err, c.want)
		}
	}
}

func TestWaitUntilAcrossDaylightSaving(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal("zone data:", err)
	}
	// The clocks go back at 03:00 on 2026-10-25, between today's 00:30 and tomorrow's:
	// tomorrow's 00:30 is 25 hours on, and a plain 24 hours would give 23:30, already past.
	now := time.Date(2026, 10, 25, 23, 50, 0, 0, loc)
	got, err := waitUntil("00:30", now)
	if want := time.Date(2026, 10, 26, 0, 30, 0, 0, loc); err != nil || !got.Equal(want) {
		t.Fatalf("waitUntil = %s, %v; want %s", got, err, want)
	}
	// The clocks go forward at 02:00 on 2026-03-29: today's 02:30 does not exist,
	// and tomorrow's 02:30 must stay 02:30.
	got, err = waitUntil("02:30", time.Date(2026, 3, 29, 23, 50, 0, 0, loc))
	if want := time.Date(2026, 3, 30, 2, 30, 0, 0, loc); err != nil || !got.Equal(want) {
		t.Fatalf("waitUntil after the clocks go forward = %s, %v; want %s", got, err, want)
	}
}

func TestWaitUntilParseErrorNamesOnlyMoments(t *testing.T) {
	_, err := waitUntil("tomorrow", time.Date(2026, 11, 2, 12, 0, 0, 0, time.Local))
	if err == nil || strings.Contains(err.Error(), "30m") || !strings.Contains(err.Error(), "14:45") {
		t.Fatalf("parse error = %v; want the moment forms without ago forms", err)
	}
}

// A directory counts by its entries: its own size is not zero on most file systems even when it holds nothing.
func TestFileDirectoryIsEmptyWithoutEntries(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	c := &fileCond{path: dir}
	if ok, err := c.check(context.Background()); ok || err != nil || c.state() != "empty directory" {
		t.Errorf("empty directory: %v %v %s", ok, err, c.state())
	}
	if err := os.WriteFile(filepath.Join(dir, "entry"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.check(context.Background()); !ok || err != nil || c.state() != "directory with entries" {
		t.Errorf("directory with an entry: %v %v %s", ok, err, c.state())
	}
}

// A time given in another zone is printed in the zone of the clock, as the rest of the output is.
func TestTimeIsPrintedInTheZoneOfTheClock(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 3, 10, 0, 0, 0, time.FixedZone("X", 3600))
	at, err := waitUntil("2026-11-03T09:30:00Z", now)
	if err != nil {
		t.Fatal(err)
	}
	if got := (&timeCond{at: at}).String(); got != "time 03.11 10:30:00" {
		t.Errorf("got %q", got)
	}
	if _, err := waitUntil("2026-11-03T08:30:00Z", now); err == nil || !strings.Contains(err.Error(), "already past (03.11 09:30:00)") {
		t.Errorf("past time: %v", err)
	}
}

// A tail appended between the stat and the read of one check and cut off with the same mtime: the file is read again.
func TestLineCondReadsAgainAfterCutTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(path, []byte("DONE old\nab\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := newLineCond("DON[E]$", path, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := appendFile(path, "tail5"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.checkContent(true); err != nil {
		t.Fatal(err)
	}
	c.file = before
	if err := errors.Join(os.Truncate(path, before.Size()), os.Chtimes(path, before.ModTime(), before.ModTime())); err != nil {
		t.Fatal(err)
	}
	if _, err := c.check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := appendFile(path, "DONE\n"); err != nil {
		t.Fatal(err)
	}
	if done, err := c.check(t.Context()); err != nil || !done {
		t.Errorf("done = %v, %v, want the line written over the cut tail", done, err)
	}
}

// A command that goes on does not hold back the other conditions, and does not outlive the answer.
func TestALongCommandDoesNotHideTheOthers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path, pidPath := filepath.Join(dir, "result"), filepath.Join(dir, "pid")
	later(t, 300*time.Millisecond, func() error { return appendFile(path, "x") })
	start := time.Now()
	code, out, errOut := wfor(t, "ok", "echo $$ >"+pidPath+"; sleep 60", "file", path, "--any", "--timeout", "20s")
	if code != 0 || !strings.Contains(out, "file "+path) || time.Since(start) > 10*time.Second {
		t.Errorf("code %d after %s: %s%s", code, time.Since(start), out, errOut)
	}
	assertEnded(t, pidPath)
}

// assertEnded checks that the process whose PID is in the file, if it got as far as writing it, runs no more.
func assertEnded(t *testing.T, pidPath string) {
	t.Helper()
	data, err := os.ReadFile(pidPath)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	if stat, err := proc.ReadStat("/proc", pid); err == nil && !stat.Ended() {
		t.Errorf("process %d still runs: %+v", pid, stat)
	}
}

// What has come since the last check counts at the deadline: a check interval may be longer than the wait.
func TestTheDeadlineSeesWhatHasCome(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lock, log := filepath.Join(dir, "lock"), filepath.Join(dir, "log")
	for _, path := range []string{lock, log} {
		if err := appendFile(path, "x\n"); err != nil {
			t.Fatal(err)
		}
	}
	later(t, 200*time.Millisecond, func() error { return errors.Join(os.Remove(lock), appendFile(log, "DONE")) })
	code, out, _ := wfor(t, "gone", lock, "line", "DONE", log, "--every", "1h", "--timeout", "2s")
	if code != 0 || !strings.Contains(out, "gone "+lock+" (removed)") || !strings.Contains(out, "(line 2: DONE)") {
		t.Errorf("code %d: %s", code, out)
	}
}

// A run is due an interval after the run before, not at the first tick after that.
func TestOkRunsAtItsInterval(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "runs")
	const every = 400 * time.Millisecond
	if code, out, _ := wfor(t, "ok", "date +%s%N >>"+path+"; exit 1", "--every", every.String(), "--timeout", "4s"); code != exitTimeout {
		t.Fatalf("code %d: %s", code, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var runs []int
	for s := range strings.FieldsSeq(string(data)) {
		at, err := strconv.Atoi(s)
		if err != nil {
			t.Fatal(err)
		}
		runs = append(runs, at)
	}
	var gaps []time.Duration
	for i := 1; i < len(runs); i++ {
		gaps = append(gaps, time.Duration(runs[i]-runs[i-1]))
	}
	slices.Sort(gaps)
	if len(gaps) < 2 || gaps[len(gaps)-2] > every*3/2 { // one late run is a busy machine
		t.Errorf("gaps between runs %s, want about %s", gaps, every)
	}
}

func TestOkKeepsOnlyTheEndOfTheOutput(t *testing.T) {
	var out outputEnd
	for i := range 100_000 {
		if _, err := fmt.Fprintf(&out, "line %d\n", i); err != nil {
			t.Fatal(err)
		}
	}
	if len(out) > 2*outputEndLen || lastLine(out) != "line 99999" {
		t.Errorf("%d bytes kept, last line %q", len(out), lastLine(out))
	}
}

// A state file rewritten in place with the same length, start and end is another content.
func TestLineStateFileRewrittenInTheMiddle(t *testing.T) {
	state := func(s string) []byte {
		return []byte(strings.Repeat("h", 2*markLen) + "\n" + s + "\n" + strings.Repeat("t", 2*markLen) + "\n")
	}
	path := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(path, state("running"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := newLineCond("^success$", path, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := c.check(t.Context()); ok || err != nil {
		t.Fatalf("before: %t, %v", ok, err)
	}
	if err := os.WriteFile(path, state("success"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.check(t.Context()); !ok || err != nil || c.state() != "line 2: success" {
		t.Errorf("rewritten: %t, %v, %s", ok, err, c.state())
	}
}

// Of a log too long to compare whole its start and end are compared.
func TestLineLongLogReplaced(t *testing.T) {
	block := strings.Repeat("x", markLen) + "\n"
	log := strings.Repeat(block, verifyLen/len(block)+2)
	path := filepath.Join(t.TempDir(), "log")
	for _, text := range []string{"DONE" + log[4:], log[:len(log)-5] + "DONE\n"} {
		if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := newLineCond("DONE", path, false, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, next := range []struct {
			text string
			want bool
		}{{log, false}, {log + block, false}, {text, true}} {
			if err := os.WriteFile(path, []byte(next.text), 0o600); err != nil {
				t.Fatal(err)
			}
			if ok, err := c.check(t.Context()); ok != next.want || err != nil {
				t.Errorf("%d bytes: %t, %v; want %t", len(next.text), ok, err, next.want)
			}
		}
	}
}

// A file cut between the stat and the read is a replaced one, not a failed check.
func TestLineFileCutDuringTheCheck(t *testing.T) {
	block := strings.Repeat("x", markLen) + "\n"
	for _, blocks := range []int{3, verifyLen/len(block) + 2} {
		path := filepath.Join(t.TempDir(), "log")
		if err := os.WriteFile(path, []byte(strings.Repeat(block, blocks)), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := newLineCond("DONE", path, true, 0)
		if err != nil {
			t.Fatal(err)
		}
		f, st, err := c.open()
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := os.Truncate(path, 0); err != nil {
			t.Fatal(err)
		}
		if replaced, err := c.replaced(f, st); !replaced || err != nil {
			t.Errorf("%d blocks: replaced %t, %v", blocks, replaced, err)
		}
	}
}

// A quiet file is not read again, with an unfinished last line too; a file written a moment ago is, because the next
// write may leave it the same time.
func TestLineQuietFileIsNotReadAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(path, []byte("one\ntail"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := newLineCond("DONE", path, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, age := range []time.Duration{0, time.Hour} {
		at := time.Now().Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		if ok, err := c.check(t.Context()); ok || err != nil {
			t.Fatalf("%t, %v", ok, err)
		}
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if quiet := c.unchanged(st); quiet != (age > 0) {
			t.Errorf("written %s ago: not read again = %t", age, quiet)
		}
	}
}

// Between the calls of one wait the log was replaced by a shorter one, or was away at the end of the first call.
func TestAfterOnAnotherFileCountsItWhole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(path, []byte("start\nDONE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := wfor(t, "line", "^DONE", path, "--after", "9", "--every", "10ms", "--timeout", "100ms"); code != 0 || !strings.Contains(out, "(line 2: DONE)") {
		t.Errorf("a file of 2 lines after 9: code %d: %s", code, out)
	}
	if code, out, _ := wfor(t, "line", "^DONE", path, "--after", "2", "--every", "10ms", "--timeout", "100ms"); code != exitTimeout {
		t.Errorf("the same file: code %d: %s", code, out)
	}
	c, err := newLineCond("^DONE", path, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.check(t.Context()); ok || err != nil || c.resume() != 0 {
		t.Errorf("the file is away: %t, %v, go on after %d; want 0, a new file counts whole", ok, err, c.resume())
	}
}

func TestLineRefusesAPipe(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "pipe")
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		code, _, errOut := wfor(t, "line", "x", path, "--timeout", "100ms")
		if code != exitUsage || !strings.Contains(errOut, "not a regular file") {
			t.Errorf("code %d: %s", code, errOut)
		}
	}()
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Fatal("the wait for a writer of the pipe has no deadline")
	}
}

func TestAnEmptyLineIsNamedInTheAnswer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := appendFile(path, "one\n\n"); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := wfor(t, "line", "^$", path, "--timeout", "1s"); code != 0 || !strings.Contains(out, "(line 2: )") {
		t.Errorf("code %d: %s", code, out)
	}
}

func TestGoneUnderAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := appendFile(path, "x"); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := wfor(t, "gone", filepath.Join(path, "x"), "--timeout", "1s"); code != 0 {
		t.Errorf("code %d: %s%s", code, out, errOut)
	}
}

// With --any a condition that is met is the answer, whatever the check of another one gives.
func TestAnyIsNotStoppedByAnotherError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	if err := appendFile(path, "x"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"line", "x", dir, "file", path}, {"file", path, "line", "x", dir}} {
		if code, out, errOut := wfor(t, append(args, "--any", "--timeout", "1s")...); code != 0 {
			t.Errorf("%q: code %d: %s%s", args, code, out, errOut)
		}
	}
}

// SIGTERM ends the commands of the conditions, then wfor itself, by that signal.
func TestSignalEndsTheCommands(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	graftPID, okPID := filepath.Join(dir, "graft.pid"), filepath.Join(dir, "ok.pid")
	if err := os.WriteFile(filepath.Join(dir, "graft"), []byte("#!/bin/sh\necho $$ >"+graftPID+"\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), signalHelperEnv+"="+okPID, "PATH="+dir+":"+os.Getenv("PATH"))
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{graftPID, okPID} {
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if data, err := os.ReadFile(path); err == nil && bytes.HasSuffix(data, []byte("\n")) {
				break
			}
			if time.Now().After(deadline) {
				t.Error("the commands did not start")
				break
			}
		}
	}
	if err := proc.SignalCmd(cmd, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if status := cmd.ProcessState.Sys().(syscall.WaitStatus); !status.Signaled() || status.Signal() != syscall.SIGTERM || out.Len() > 0 {
		t.Errorf("ended by %s: %s", cmd.ProcessState, out.String())
	}
	assertEnded(t, graftPID)
	assertEnded(t, okPID)
}

const signalHelperEnv = "AKIT_WFOR_SIGNAL_HELPER"

func waitForSignal(okPID string) int {
	opts, err := parseArgs([]string{"ok", "echo $$ >" + okPID + "; sleep 60", "idle", "--timeout", "1m"}, time.Now)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitUsage
	}
	return runUntilSignal(opts, os.Stdout, os.Stderr)
}

// The end of the wait takes graft out of its queue before the answer is over.
func TestIdleGraftDoesNotOutliveTheWait(t *testing.T) {
	dir := t.TempDir()
	graft, pidPath, have := filepath.Join(dir, "graft"), filepath.Join(dir, "pid"), filepath.Join(dir, "have")
	if err := errors.Join(appendFile(have, "x"), os.WriteFile(graft, []byte("#!/bin/sh\ntrap 'kill $p; sleep 0.3; exit 1' TERM\nsleep 60 & p=$!\necho $$ >"+pidPath+"\nwait\n"), 0o755)); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{have, have + ".none"} {
		opts := options{conds: []cond{&idleCond{graft: graft}, &fileCond{path: file}}, any: true, every: time.Second, timeout: 300 * time.Millisecond}
		run(t.Context(), opts, io.Discard, io.Discard)
		assertEnded(t, pidPath)
	}
}
