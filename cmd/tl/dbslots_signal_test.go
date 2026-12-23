package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/proc"
)

// A call stuck on a full stdout ends on the first signal, and the kernel gives its slot back: the reader of the
// pipe can itself be waiting for the call to end.
func TestDBSlotSignalOnFullStdout(t *testing.T) {
	if os.Getenv("TL_SIGNAL_CHILD") == "1" {
		now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
		os.Exit(start([]string{"--all", "--role", "all", "--raw", "hello", "--json"}, now, os.Stdout, os.Stderr))
	}
	e := fakeHome(t)
	t.Setenv("TL_DB_SLOTS", "1")
	t.Setenv("HOME", e.home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(e.home, ".local", "state"))
	t.Setenv("XDG_CONFIG_HOME", e.home)
	msg := userRecord("2026-10-25T10:10:00Z", "hello "+strings.Repeat("abc ", 60000))
	path := writeReviewClaude(t, e, "-home-x-proj", "6a7b8c9d-0000-4000-8000-000000000006", msg)
	ch := newFakeCH(t, []string{path}, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("log_comment") == "tl:raw-json" {
			io.Copy(io.Discard, r.Body)
			fmt.Fprintf(w, "4194304\t1\t%s\n", tsvEscape(msg))
			return
		}
		ch.ServeHTTP(w, r)
	}))
	defer srv.Close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDBSlotSignalOnFullStdout$")
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), "TL_SIGNAL_CHILD=1", "TL_CLICKHOUSE_URL="+srv.URL)
	reader, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := io.ReadFull(reader, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	probeSlot(t, false)
	if _, err := proc.StopCmd(cmd, 5*time.Second, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	if status := cmd.ProcessState.Sys().(syscall.WaitStatus); status.Signal() != syscall.SIGTERM {
		t.Errorf("the call outlived SIGTERM while its stdout was full: %v", cmd.ProcessState)
	}
	probeSlot(t, true)
}
