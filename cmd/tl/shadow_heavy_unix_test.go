//go:build unix

package main

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestStoppedShadowLauncherStopsTheRepeatAndRemovesSpec(t *testing.T) {
	stubShadowReadSize(t, heavyThreshold)
	fakeGraftOnPath(t)
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	stopped := filepath.Join(dir, "stopped")
	old := shadowCommand
	shadowCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		// graft waiting in the queue: it ends on an interrupt; the loop also ends once the test's temp dir is gone
		// or after about a minute, so a failed run leaves no endless process behind
		return exec.CommandContext(ctx, "/bin/sh", "-c", `trap ': > "$2"; exit 130' INT; : > "$1"; i=0; while [ -e "$1" ] && [ "$i" -lt 6000 ]; do sleep 0.01; i=$((i+1)); done`, "sh", started, stopped)
	}
	t.Cleanup(func() { shadowCommand = old })
	specPath, _ := launchSpec(t, filepath.Join(dir, "slots"), "--all")
	done := make(chan error, 1)
	go func() { done <- runShadowLauncher(specPath, slotsLog(specPath), backendDB) }()
	waitFor(t, "repeat start", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("launcher did not stop on SIGTERM")
	}
	if _, err := os.Stat(stopped); err != nil {
		t.Fatalf("the repeat was not interrupted: %v", err)
	}
	if _, err := os.Stat(specPath); !os.IsNotExist(err) {
		t.Fatalf("spec of a stopped repeat left behind: %v", err)
	}
}

func TestStoppedShadowLauncherKillsRepeatThatIgnoresTheStop(t *testing.T) {
	stubShadowReadSize(t, heavyThreshold)
	fakeGraftOnPath(t)
	oldDelay := shadowStopDelay
	shadowStopDelay = 100 * time.Millisecond
	t.Cleanup(func() { shadowStopDelay = oldDelay })
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	old := shadowCommand
	shadowCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		// a repeat deaf to the interrupt
		return exec.CommandContext(ctx, "/bin/sh", "-c", `trap '' INT; : > "$1"; exec sleep 30`, "sh", started)
	}
	t.Cleanup(func() { shadowCommand = old })
	specPath, _ := launchSpec(t, filepath.Join(dir, "slots"), "--all")
	done := make(chan error, 1)
	go func() { done <- runShadowLauncher(specPath, slotsLog(specPath), backendDB) }()
	waitFor(t, "repeat start", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("launcher waits for a repeat that ignores the stop")
	}
	if _, err := os.Stat(specPath); !os.IsNotExist(err) {
		t.Fatalf("spec of a killed repeat left behind: %v", err)
	}
}

func TestLightShadowRepeatsRunOneAtATime(t *testing.T) {
	stubShadowReadSize(t, heavyThreshold-1)
	oldPoll := shadowSlotPoll
	shadowSlotPoll = 10 * time.Millisecond
	t.Cleanup(func() { shadowSlotPoll = oldPoll })
	dir := t.TempDir()
	slots := filepath.Join(dir, "slots")
	if err := os.MkdirAll(slots, 0o700); err != nil {
		t.Fatal(err)
	}
	// another light repeat holds the slot
	release, err := takeSlot(filepath.Join(slots, shadowLightLockName))
	if err != nil || release == nil {
		t.Fatalf("take the light slot: %v", err)
	}
	var mu sync.Mutex
	ran := 0
	old := shadowCommand
	shadowCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		mu.Lock()
		ran++
		mu.Unlock()
		return exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	}
	t.Cleanup(func() { shadowCommand = old })
	specPath, _ := launchSpec(t, slots, "--all", "--grep", "x")
	done := make(chan error, 1)
	go func() { done <- runShadowLauncher(specPath, slotsLog(specPath), backendDB) }()
	select {
	case err := <-done:
		t.Fatalf("light repeat did not wait for the slot: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	mu.Lock()
	early := ran
	mu.Unlock()
	if early != 0 {
		t.Fatalf("light repeat ran while another held the slot")
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("light repeat did not run once the slot was free")
	}
	if ran != 1 {
		t.Fatalf("light repeat ran %d times, want 1", ran)
	}
}

func TestStoppedShadowLauncherLeavesTheLightQueue(t *testing.T) {
	stubShadowReadSize(t, heavyThreshold-1)
	var rec launchRecorder
	rec.install(t)
	dir := t.TempDir()
	slots := filepath.Join(dir, "slots")
	if err := os.MkdirAll(slots, 0o700); err != nil {
		t.Fatal(err)
	}
	release, err := takeSlot(filepath.Join(slots, shadowLightLockName))
	if err != nil || release == nil {
		t.Fatalf("take the light slot: %v", err)
	}
	defer release()
	specPath, _ := launchSpec(t, slots, "--all")
	done := make(chan error, 1)
	go func() { done <- runShadowLauncher(specPath, slotsLog(specPath), backendDB) }()
	// the test keeps SIGTERM for itself too: the launcher may not listen for it yet
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM)
	defer signal.Stop(sigs)
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
stopping:
	for {
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "light slot") {
				t.Fatalf("launcher stopped in the light queue = %v", err)
			}
			break stopping
		case <-tick.C:
			if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
		case <-deadline:
			t.Fatal("launcher waiting for the light slot did not stop on SIGTERM")
		}
	}
	if _, err := os.Stat(specPath); !os.IsNotExist(err) {
		t.Fatalf("spec of a repeat stopped in the light queue left behind: %v", err)
	}
	if got := rec.runs(); len(got) != 0 {
		t.Fatalf("a stopped repeat ran %q", got)
	}
}

// TestHeavyShadowClaimHelper is one process claiming the heavy mark in TL_TEST_CLAIM_DIR.
func TestHeavyShadowClaimHelper(t *testing.T) {
	dir := os.Getenv("TL_TEST_CLAIM_DIR")
	if dir == "" {
		t.Skip("helper of TestHeavyShadowIsClaimedOnceAcrossProcesses")
	}
	due, err := claimHeavyShadow(dir, []string{"--all", "--since", os.Getenv("TL_TEST_CLAIM_SINCE"), "--grep", os.Getenv("TL_TEST_CLAIM_GREP")}, time.Now)
	switch {
	case err != nil:
		os.Stdout.WriteString("ERR " + err.Error() + "\n")
	case due:
		os.Stdout.WriteString("CLAIMED\n")
	default:
		os.Stdout.WriteString("SKIPPED\n")
	}
}

func TestHeavyShadowIsClaimedOnceAcrossProcesses(t *testing.T) {
	for round := range 40 {
		dir := t.TempDir()
		const n = 12
		var wg sync.WaitGroup
		outs := make([]string, n)
		start := make(chan struct{})
		for i := range n {
			wg.Go(func() {
				cmd := exec.Command(os.Args[0], "-test.run=^TestHeavyShadowClaimHelper$", "-test.count=1")
				cmd.Env = append(os.Environ(), "TL_TEST_CLAIM_DIR="+dir,
					"TL_TEST_CLAIM_SINCE="+[]string{"7d", "1h", "2026-12-01"}[i%3], "TL_TEST_CLAIM_GREP="+[]string{"x", "y"}[i%2])
				<-start
				out, err := cmd.Output()
				if err != nil {
					outs[i] = "EXEC " + err.Error()
					return
				}
				outs[i] = string(out)
			})
		}
		close(start)
		wg.Wait()
		claimed := 0
		for _, out := range outs {
			switch {
			case strings.Contains(out, "CLAIMED"):
				claimed++
			case !strings.Contains(out, "SKIPPED"):
				t.Fatalf("round %d: helper said %q", round, out)
			}
		}
		if claimed != 1 {
			t.Fatalf("round %d: %d processes claimed one heavy form, want 1: %q", round, claimed, outs)
		}
		if temps, _ := filepath.Glob(filepath.Join(dir, ".heavy-*")); len(temps) != 0 {
			t.Fatalf("round %d: temp marks left: %q", round, temps)
		}
	}
}

func TestHeavyShadowClaimReadsTheTimeUnderTheLock(t *testing.T) {
	dir := t.TempDir()
	args := []string{"--all", "--grep", "x"}
	start := time.Now()
	var now atomic.Int64
	now.Store(start.UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()) }
	// another claim holds the lock
	release, lockFile, acquired, err := lockShadowResultTimeout(filepath.Join(dir, "heavy.lock"), time.Second)
	if err != nil || !acquired {
		t.Fatalf("take heavy.lock: %v", err)
	}
	contended := make(chan struct{})
	var once sync.Once
	oldContended := shadowLockContended
	shadowLockContended = func() { once.Do(func() { close(contended) }) }
	t.Cleanup(func() { shadowLockContended = oldContended })
	result := make(chan bool, 1)
	go func() {
		due, err := claimHeavyShadow(dir, args, clock)
		if err != nil {
			t.Error(err)
		}
		result <- due
	}()
	select {
	case <-contended:
	case <-time.After(5 * time.Second):
		t.Fatal("the claim did not wait for the lock")
	}
	// the other claim marks the form a second after this one began waiting, and lets go
	if err := os.WriteFile(shadowHeavyMark(dir, args), []byte(start.Add(time.Second).Format(time.RFC3339Nano)), 0o600); err != nil {
		t.Fatal(err)
	}
	now.Store(start.Add(2 * time.Second).UnixNano())
	release()
	lockFile.Close()
	if due := <-result; due {
		t.Fatal("a claim that waited for the lock ran the form marked meanwhile")
	}
}

func TestLightShadowGivesUpTheSlotWaitAfterTheLimit(t *testing.T) {
	stubShadowReadSize(t, heavyThreshold-1)
	oldPoll, oldLimit := shadowSlotPoll, shadowLightLimit
	shadowSlotPoll, shadowLightLimit = 10*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { shadowSlotPoll, shadowLightLimit = oldPoll, oldLimit })
	var rec launchRecorder
	rec.install(t)
	slots := filepath.Join(t.TempDir(), "slots")
	if err := os.MkdirAll(slots, 0o700); err != nil {
		t.Fatal(err)
	}
	// a stuck light repeat holds the slot
	release, err := takeSlot(filepath.Join(slots, shadowLightLockName))
	if err != nil || release == nil {
		t.Fatalf("take the light slot: %v", err)
	}
	defer release()
	specPath, _ := launchSpec(t, slots, "--all")
	done := make(chan error, 1)
	go func() { done <- runShadowLauncher(specPath, slotsLog(specPath), backendDB) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("light repeat waits for the slot past the limit")
	}
	if got := rec.runs(); len(got) != 0 {
		t.Fatalf("a repeat that never got the slot ran %q", got)
	}
	if data, err := os.ReadFile(slotsLog(specPath)); err != nil || !strings.Contains(string(data), "light slot not free within 100ms; repeat dropped") {
		t.Fatalf("errors.log = %q, %v", data, err)
	}
	if _, err := os.Stat(specPath); !os.IsNotExist(err) {
		t.Fatalf("spec of a dropped repeat left behind: %v", err)
	}
}

func TestLightShadowRepeatIsStoppedAfterTheLimit(t *testing.T) {
	stubShadowReadSize(t, heavyThreshold-1)
	oldLimit := shadowLightLimit
	shadowLightLimit = 100 * time.Millisecond
	t.Cleanup(func() { shadowLightLimit = oldLimit })
	old := shadowCommand
	shadowCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		// a stuck repeat
		return exec.CommandContext(ctx, "/bin/sh", "-c", "exec sleep 30")
	}
	t.Cleanup(func() { shadowCommand = old })
	slots := filepath.Join(t.TempDir(), "slots")
	specPath, _ := launchSpec(t, slots, "--all")
	done := make(chan error, 1)
	go func() { done <- runShadowLauncher(specPath, slotsLog(specPath), backendDB) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("light repeat runs past the limit")
	}
	if data, err := os.ReadFile(slotsLog(specPath)); err != nil || !strings.Contains(string(data), "light repeat ran past 100ms; stopped") {
		t.Fatalf("errors.log = %q, %v", data, err)
	}
	if _, err := os.Stat(specPath); !os.IsNotExist(err) {
		t.Fatalf("spec of a stopped repeat left behind: %v", err)
	}
	release, err := takeSlot(filepath.Join(slots, shadowLightLockName))
	if err != nil || release == nil {
		t.Fatalf("light slot still held after the stopped repeat: %v", err)
	}
	release()
}
