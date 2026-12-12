package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// runInTmpdir runs page-shot on a small page with TMPDIR set to a fresh folder whose path is n bytes long and
// returns what is left in that folder after the run.
func runInTmpdir(t *testing.T, n int) []string {
	t.Helper()
	page := filepath.Join(t.TempDir(), "p.html")
	if err := os.WriteFile(page, []byte("<!doctype html><p>x</p>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	base, err := os.MkdirTemp("/tmp", "pt") // short, so that n bytes are reachable whatever TMPDIR is
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	if len(base)+2 > n {
		t.Fatalf("temp root %s is longer than %d bytes", base, n)
	}
	tmp := base + "/" + strings.Repeat("d", n-len(base)-1)
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	os.Args = []string{"page-shot", "--element", "p", "--out", out, page}
	if err := run(); err != nil {
		t.Fatalf("TMPDIR of %d bytes: %v", n, err)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	return left
}

// Chrome and its crash handler write com.google.Chrome.* folders to TMPDIR; page-shot gives Chrome a folder of
// its own and removes it.
func TestRunLeavesTmpdirEmpty(t *testing.T) {
	if left := runInTmpdir(t, 45); len(left) != 0 {
		t.Fatalf("left in TMPDIR: %v", left)
	}
}

// Under a TMPDIR too long for one more level (the singleton socket path of Chrome would exceed 107 bytes) Chrome
// still starts, and nothing is left in TMPDIR.
func TestRunWithLongTmpdir(t *testing.T) {
	short, err := os.MkdirTemp("/tmp", "ps")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	old := shortTmpRoot
	shortTmpRoot = short
	t.Cleanup(func() { shortTmpRoot = old })
	if left := runInTmpdir(t, 60); len(left) != 0 {
		t.Fatalf("left in TMPDIR: %v", left)
	}
	if left, err := os.ReadDir(short); err != nil || len(left) != 0 {
		t.Fatalf("left in the short temp root: %v %v", left, err)
	}
}

func TestRunRemovesStaleChromeTmpDirs(t *testing.T) {
	tmpRoot := t.TempDir()
	shortRoot := t.TempDir()
	oldShortRoot := shortTmpRoot
	shortTmpRoot = shortRoot
	t.Cleanup(func() { shortTmpRoot = oldShortRoot })
	t.Setenv("TMPDIR", tmpRoot)

	oldDirs := []string{
		filepath.Join(tmpRoot, "pshot-old"),
		filepath.Join(shortRoot, "pshot-old"),
	}
	freshDirs := []string{
		filepath.Join(tmpRoot, "pshot-fresh"),
		filepath.Join(shortRoot, "pshot-fresh"),
	}
	for _, dir := range append(oldDirs, freshDirs...) {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-2 * 24 * time.Hour)
	for _, dir := range oldDirs {
		if err := os.Chtimes(dir, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}

	args := os.Args
	t.Cleanup(func() { os.Args = args })
	os.Args = []string{"page-shot", "--help"}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range oldDirs {
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("stale directory %s still exists (stat error: %v)", dir, err)
		}
	}
	for _, dir := range freshDirs {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("fresh directory %s was removed: %v", dir, err)
		}
	}
}

func TestKilledPageShotDoesNotLeaveChromedpRunnerDir(t *testing.T) {
	tmp := t.TempDir()
	shortRoot, err := os.MkdirTemp("/tmp", "ps")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortRoot) })
	oldShortRoot := shortTmpRoot
	shortTmpRoot = shortRoot
	t.Cleanup(func() { shortTmpRoot = oldShortRoot })
	page := filepath.Join(t.TempDir(), "hang.html")
	if err := os.WriteFile(page, []byte(hangPage), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestPageShotHelperProcess$")
	cmd.Env = envWithout(envWithout(os.Environ(), "TMPDIR"), "PAGE_SHOT_HELPER_ARGS")
	cmd.Env = append(cmd.Env,
		"TMPDIR="+tmp,
		"PAGE_SHOT_TEST_SHORT_TMP_ROOT="+shortRoot,
		"PAGE_SHOT_HELPER_ARGS="+strings.Join([]string{"--at", "0s", "--timeout", "1m", "--out", out, page}, "\n"),
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	profileSeen := false
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		matches, err := filepath.Glob(filepath.Join(shortRoot, "pshot*", "SingletonLock"))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) != 0 {
			profileSeen = true
			break
		}
		if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
			t.Fatalf("page-shot exited before creating its profile: %v", err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !profileSeen {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		t.Fatal("page-shot did not start Chrome with a private profile")
	}
	// Let navigation enter the deliberately blocking page before killing the process tree.
	time.Sleep(300 * time.Millisecond)
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("page-shot exited successfully instead of being killed")
	}

	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "chromedp-runner") {
			t.Fatalf("SIGKILL left chromedp allocator directory %s", entry.Name())
		}
	}
}

func envWithout(env []string, key string) []string {
	prefix := key + "="
	filtered := make([]string, 0, len(env))
	for _, value := range env {
		if !strings.HasPrefix(value, prefix) {
			filtered = append(filtered, value)
		}
	}
	return filtered
}
