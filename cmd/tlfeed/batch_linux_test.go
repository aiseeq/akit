package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/aiseeq/akit/proc"
)

func TestBatchSignal(t *testing.T) {
	if os.Getenv("TLFEED_SIGNAL_HELPER") == "1" {
		home := os.Getenv("XDG_RUNTIME_DIR")
		os.Exit(run([]string{"--home", home, "--state", filepath.Join(home, "state.json"),
			"--url", os.Getenv("TLFEED_SIGNAL_TEST_URL"), "--tick=100ms", "--beat=10ms",
			"--batch-delay=1h", "--no-inotify", "--sweep=20ms"}, os.Stdout, os.Stderr))
	}
	h := newHarness(t)
	path := rolloutPath(h.home)
	data := waitRollout(waitBase)
	n := cutAtLine(data, 1)
	write(t, path, data[:n])
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBatchSignal$")
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+h.home, "TLFEED_SIGNAL_HELPER=1", "TLFEED_SIGNAL_TEST_URL="+h.srv.base)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	read := func() stateFile {
		var state stateFile
		if b, err := os.ReadFile(filepath.Join(h.home, "state.json")); err == nil {
			if err := json.Unmarshal(b, &state); err != nil {
				t.Fatal(err)
			}
		}
		return state
	}
	appended := false
	for {
		st := read()
		if !appended && st.DBThrough != "" {
			appendTo(t, path, data[n:])
			appended = true
		}
		if appended && st.LagBytes > 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("no buffered lines before signal: %+v", st)
		case <-time.After(5 * time.Millisecond):
		}
	}
	if _, err := proc.StopChild(cmd.Process.Pid, 5*time.Second, func() error {
		return proc.SignalChild(cmd.Process.Pid, syscall.SIGTERM)
	}); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if st := read(); st.LagBytes != 0 || st.Error != "" {
		t.Fatalf("final state: %+v", st)
	}
	if got := h.fake.sentTo("raw"); len(got) != 2 || len(got[1].rows) != 9 {
		t.Fatalf("expected the header and one flush on SIGTERM, got %d raw inserts", len(got))
	}
}
