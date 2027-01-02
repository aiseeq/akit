package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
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

func TestMain(m *testing.M) {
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
	c.attach(ctx, nil)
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

// The wait is for all the processes: one of them has ended before it.
func TestExitOfOneOfTwo(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	c, err := newExitCond([]int{cmd.Process.Pid, os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := c.check(t.Context()); ok || err != nil {
		t.Errorf("%t, %v: %s", ok, err, c.state())
	}
}

func TestTimeoutReportSkipsMetLines(t *testing.T) {
	conds := []cond{&lineCond{path: "a", skipped: true}, &fileCond{path: "b"}}
	if msg := timeoutReport(conds, []bool{true, false}, time.Now()); strings.Contains(msg, "--after") {
		t.Errorf("advice to go on from a line of a met condition: %s", msg)
	}
}

func TestMetConditionStaysMet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := appendFile(path, "x"); err != nil {
		t.Fatal(err)
	}
	conds, met := []cond{&fileCond{path: path}}, make([]bool, 1)
	for range 2 {
		if err := checkConditions(t.Context(), conds, met, false); err != nil || !met[0] {
			t.Fatalf("met %t, %v", met[0], err)
		}
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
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

// The process of a shell that execs a program goes on under the name of the program.
func TestExitNamesTheProgramThatRunsNow(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("sh", "-c", "read -r _; exec sleep 30")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = proc.SignalChild(pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	c, err := newExitCond([]int{pid})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(stdin, "\n"); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("running: %d (sleep)", pid)
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		if done, err := c.check(t.Context()); done || err != nil {
			t.Fatalf("check: %t, %v", done, err)
		}
		if c.state() == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("state %q, want %q", c.state(), want)
		}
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
	if err := os.WriteFile(graft, []byte("#!/bin/sh\necho queue is broken\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	opts := options{conds: []cond{&idleCond{graft: graft}}, every: time.Second, timeout: 20 * time.Second}
	var errOut bytes.Buffer
	if code := run(t.Context(), opts, io.Discard, &errOut); code != exitUsage || !strings.Contains(errOut.String(), "queue is broken") {
		t.Errorf("code %d: %s", code, errOut.String())
	}
}

// At the deadline the answer says what graft waits for, not what it says when it is stopped, and a graft that does not
// stop at once does not hold the answer: neither is it late, nor does what comes meanwhile count.
func TestIdleAtTheDeadline(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	graft, log := filepath.Join(dir, "graft"), filepath.Join(dir, "log")
	for name, script := range map[string]string{
		"leaves":  `trap 'kill $p; echo context canceled; echo DONE >>` + log + `; exit 1' TERM; echo waiting: load 9; sleep 60 & p=$!; wait`,
		"ignores": `trap 'echo DONE >>` + log + `' TERM; echo waiting: load 9; while :; do sleep 0.05; done`,
	} {
		syscall.ForkLock.RLock() // a command that a parallel test starts meanwhile would hold the script open for writing
		err := errors.Join(os.WriteFile(log, []byte("start\n"), 0o600), os.WriteFile(graft, []byte("#!/bin/sh\n"+script+"\n"), 0o755))
		syscall.ForkLock.RUnlock()
		if err != nil {
			t.Fatal(err)
		}
		line, err := newLineCond("DONE", log, false, 0)
		if err != nil {
			t.Fatal(err)
		}
		opts := options{conds: []cond{&idleCond{graft: graft}, line}, any: true, every: 50 * time.Millisecond, timeout: time.Second}
		var out bytes.Buffer
		start := time.Now()
		code := run(t.Context(), opts, &out, io.Discard)
		if took := time.Since(start); code != exitTimeout || !strings.Contains(out.String(), "idle (graft queue: waiting: load 9)") || took > 1900*time.Millisecond {
			t.Errorf("graft %s: code %d after %s: %s", name, code, took, out.String())
		}
	}
}

// lateCommand has a result only when its command is waited for, and writes to a log while it is.
type lateCommand struct {
	log      string
	commands context.Context
	ended    bool
}

func (c *lateCommand) attach(commands context.Context, _ chan<- struct{}) { c.commands = commands }
func (c *lateCommand) check(context.Context) (bool, error)                { return c.ended, nil }
func (*lateCommand) String() string                                       { return "late" }
func (*lateCommand) state() string                                        { return "command" }
func (c *lateCommand) settle() {
	c.ended = c.commands.Err() != nil && appendFile(c.log, "DONE\n") == nil
}

// At the deadline a command that has ended counts though its result is still on the way; what the others see after the
// deadline does not.
func TestTheDeadlineWaitsForCommands(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	for _, any := range []bool{true, false} {
		if err := os.WriteFile(log, []byte("start\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		line, err := newLineCond("DONE", log, false, 0)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		opts := options{conds: []cond{&lateCommand{log: log}, line}, any: any, every: time.Hour, timeout: 50 * time.Millisecond}
		code := run(t.Context(), opts, &out, io.Discard)
		if any && (code != 0 || !strings.Contains(out.String(), ": late (command)\n")) || !any && code != exitTimeout {
			t.Errorf("--any=%t: code %d: %s", any, code, out.String())
		}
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

// An unfinished line counts, be it read together with whole lines or in two pieces.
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
		{"03.01 09:00", time.Date(2027, 1, 2, 10, 18, 0, 0, time.Local), time.Date(2027, 1, 3, 9, 0, 0, 0, time.Local)},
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
	if _, err := c.checkContent(); err != nil {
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

// Of a log too long to compare whole its start and end are compared: each of them alone tells a rewritten one.
func TestLineLongLogReplaced(t *testing.T) {
	block := strings.Repeat("x", markLen) + "\n"
	log := strings.Repeat(block, verifyLen/len(block)+2)
	path := filepath.Join(t.TempDir(), "log")
	for _, first := range []string{log, block} { // read past verifyLen at once and in two pieces
		for name, text := range map[string]string{"start": "DONE" + log[4:], "end": log[:len(log)-5] + "DONE\n"} {
			c, err := newLineCond("DONE", path, false, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, next := range []struct {
				text string
				want bool
			}{{first, false}, {log, false}, {text, true}} {
				if err := os.WriteFile(path, []byte(next.text), 0o600); err != nil {
					t.Fatal(err)
				}
				if ok, err := c.check(t.Context()); ok != next.want || err != nil {
					t.Errorf("%s: %d bytes: %t, %v; want %t", name, len(next.text), ok, err, next.want)
				}
			}
		}
	}
}

// A big log is read piece by piece, also when a line is longer than a piece.
func TestLineBigLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	text := strings.Repeat("a line of the log\n", 3*readLen/18) + strings.Repeat("y", 3*readLen) + "\nDONE\ntail"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	lines := strings.Count(text, "\n")
	c, err := newLineCond("^DONE", path, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := c.check(t.Context()); !ok || err != nil || c.hitLine != lines {
		t.Errorf("%t, %v, line %d; want line %d", ok, err, c.hitLine, lines)
	}
	if c, err = newLineCond("^DONE", path, true, 0); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.check(t.Context()); ok || err != nil || c.resume() != lines+1 {
		t.Errorf("--new: %t, %v, go on after %d; want %d", ok, err, c.resume(), lines+1)
	}
}

// Lines of before the start that an edit in place leaves where they were are not new; a line it changes is, and so is
// what is appended later, whatever stood there before.
func TestNewAfterAnEditInPlace(t *testing.T) {
	const before = "task1 DONE\ntask2 running\ntask3 DONE\ntask4 DO"
	for _, flags := range []struct {
		all   bool
		after int
	}{{all: true}, {after: 4}} {
		for _, tc := range []struct {
			text string
			want int // the line that counts
		}{
			{"task1 DONE\ntask2 success\ntask3 DONE\ntask4 DO", 0},
			{"task1 DONE\ntask2 success\ntask3 DONE\ntask4 DONE\n", 0},
			{"task1 DONE\ntask2 success\ntask3 DONE\ntask4 DONE\ntask5 DONE\n", 5},
			{"task1 DONE\ntask2 success\ntask3 DONE\nanother task4 DONE\n", 4},
			{"task1 DONE\ntask2 is DONE\ntask3 DONE\ntask4 DO", 2},
			{"another task1 DONE\ntask2 running\ntask3 DONE\n", 1},
			{"task1 DONE\ntask2 success, task3 waiting, DO", 0},
			{"task1 DONE\ntask2 success, task3 waiting, DONE", 2},
		} {
			path := filepath.Join(t.TempDir(), "state")
			if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
				t.Fatal(err)
			}
			c, err := newLineCond("DONE", path, flags.all, flags.after)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := c.check(t.Context()); ok || err != nil {
				t.Fatalf("before: %t, %v", ok, err)
			}
			if err := os.WriteFile(path, []byte(tc.text), 0o600); err != nil {
				t.Fatal(err)
			}
			for range 2 { // the second look sees the same file
				if ok, err := c.check(t.Context()); ok != (tc.want > 0) || err != nil || c.hitLine != tc.want {
					t.Errorf("%+v, %q: %t, %v, line %d; want line %d", flags, tc.text, ok, err, c.hitLine, tc.want)
				}
				if tc.want > 0 {
					break
				}
			}
		}
	}
}

// The line begun before the start is cut off, and another one is written in its place.
func TestNewAfterTheTailIsCut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(path, []byte("build\nold"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := newLineCond("DONE", path, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, int64(len("build\n"))); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.check(t.Context()); ok || err != nil {
		t.Fatalf("cut: %t, %v", ok, err)
	}
	if err := appendFile(path, "DONE\n"); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.check(t.Context()); !ok || err != nil || c.hitLine != 2 {
		t.Errorf("%t, %v, line %d; want line 2", ok, err, c.hitLine)
	}
}

// A wait for a line of the null device is a pause.
func TestLineOfTheNullDevice(t *testing.T) {
	for _, args := range [][]string{{"--new"}, {"--after", "3"}, nil} {
		args = append(args, "line", "x", os.DevNull, "--every", "10ms", "--timeout", "100ms")
		if code, out, errOut := wfor(t, args...); code != exitTimeout || !strings.Contains(out, "(0 lines, last: )") {
			t.Errorf("%q: code %d: %s%s", args, code, out, errOut)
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
		if became, err := c.compare(f, st); became != another || err != nil {
			t.Errorf("%d blocks: %d, %v; want another file", blocks, became, err)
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
	for _, after := range []string{"3", "9"} {
		if code, out, _ := wfor(t, "line", "^DONE", path, "--after", after, "--every", "10ms", "--timeout", "100ms"); code != 0 || !strings.Contains(out, "(line 2: DONE)") {
			t.Errorf("a file of 2 lines after %s: code %d: %s", after, code, out)
		}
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
