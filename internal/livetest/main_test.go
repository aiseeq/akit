package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/filelock"
	"github.com/aiseeq/akit/v2/internal/dbtest"
	"github.com/aiseeq/akit/v2/pause"
)

// The test binary is the ClickHouse of the tests too, started as ClickHouse is; FAKE_SERVER names its behavior.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "server" {
		fmt.Fprintln(os.Stderr, fakeServer(os.Getenv("FAKE_SERVER")))
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func fakeServer(mode string) error {
	data, err := os.ReadFile(strings.TrimPrefix(os.Args[2], "--config-file="))
	if err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	value := func(name string) string {
		return string(regexp.MustCompile("<" + name + ">(.*)</" + name + ">").FindSubmatch(data)[1])
	}
	if mode == "broken" {
		return errors.New("bad settings")
	}
	l, err := net.Listen("tcp4", "127.0.0.1:"+value("http_port"))
	if err != nil {
		return fmt.Errorf("port: %w", err)
	}
	path := value("path")
	return http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, path) }))
}

func self(t *testing.T) string {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return bin
}

// runFake is run with the fake server.
func runFake(ctx context.Context, t *testing.T, parent string, command ...string) (int, error) {
	t.Helper()
	return run(ctx, self(t), parent, command...) //nolint:self-exec-in-test TestMain answers the child and exits before m.Run: glint#self-exec-answered-by-testmain-1230
}

func noFolders(t *testing.T, parent string) {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(parent, "run-*"))
	if err != nil || len(left) != 0 {
		t.Errorf("folders left: %q %v", left, err)
	}
}

func TestRunGivesTheCommandItsServer(t *testing.T) {
	t.Setenv("FAKE_SERVER", "good")
	t.Setenv("TL_CLICKHOUSE_URL", "http://127.0.0.1:1")
	t.Setenv(dbtest.ServerEnv, "http://127.0.0.1:1")
	t.Setenv("TRANSCRIPTDB_LIVE", "1")
	parent, seen := t.TempDir(), filepath.Join(t.TempDir(), "env")
	code, err := runFake(t.Context(), t, parent, "sh", "-c", `echo "$`+dbtest.ServerEnv+` $TL_CLICKHOUSE_URL $AKIT_CLICKHOUSE_BIN $TRANSCRIPTDB_LIVE" > "$0"; exit 3`, seen)
	if code != 3 || err != nil {
		t.Fatalf("code %d, %v; want the code of the command", code, err)
	}
	data, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(data))
	if len(f) != 3 || f[0] != f[1] || f[0] == "http://127.0.0.1:1" || f[2] != self(t) {
		t.Fatalf("environment of the command: %q", f)
	}
	client := http.Client{Timeout: time.Second}
	if resp, err := client.Get(f[0]); err == nil {
		_ = resp.Body.Close()
		t.Error("the server answers after the run")
	}
	noFolders(t, parent)
}

func TestRunWithoutAServerFails(t *testing.T) {
	t.Setenv("FAKE_SERVER", "broken")
	parent, ran := t.TempDir(), filepath.Join(t.TempDir(), "ran")
	code, err := runFake(t.Context(), t, parent, "touch", ran)
	if code == 0 || err == nil || !strings.Contains(err.Error(), "did not start") || !strings.Contains(err.Error(), "bad settings") {
		t.Errorf("code %d, %v; want the words of the server", code, err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the tests ran without a server")
	}
	noFolders(t, parent)
}

// A server that listens without a port of its own must not get the one found.
func TestFreePortIsOutsideTheRangeOfTheSystem(t *testing.T) {
	data, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		t.Skip(err)
	}
	var first, last int
	if _, err := fmt.Sscan(string(data), &first, &last); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		port, err := freePort()
		if err != nil || port < 1024 || port >= first && port <= last {
			t.Fatalf("port %d, %v; the system gives %d-%d", port, err, first, last)
		}
	}
}

func TestFindServerNamesWhatIsMissing(t *testing.T) {
	t.Setenv("AKIT_CLICKHOUSE_BIN", "")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	if bin, err := findServer(); err == nil || !strings.Contains(err.Error(), "no ClickHouse server") {
		t.Errorf("%q, %v", bin, err)
	}
	t.Setenv("AKIT_CLICKHOUSE_BIN", filepath.Join(t.TempDir(), "absent"))
	if bin, err := findServer(); err == nil || !strings.Contains(err.Error(), "AKIT_CLICKHOUSE_BIN") {
		t.Errorf("%q, %v", bin, err)
	}
}

func TestFindServerTakesANameInPath(t *testing.T) {
	dir := t.TempDir()
	want := filepath.Join(dir, "server-of-the-test")
	if err := os.WriteFile(want, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("AKIT_CLICKHOUSE_BIN", filepath.Base(want))
	if bin, err := findServer(); err != nil || bin != want {
		t.Errorf("%q, %v; want %q", bin, err, want)
	}
}

func TestInterruptEndsTheServerAndItsFolder(t *testing.T) {
	t.Setenv("FAKE_SERVER", "good")
	parent, started := t.TempDir(), filepath.Join(t.TempDir(), "started")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for pause.For(ctx, 10*time.Millisecond) == nil {
			if _, err := os.Stat(started); err == nil {
				cancel()
			}
		}
	}()
	code, err := runFake(ctx, t, parent, "sh", "-c", `touch "$0"; exec sleep 60`, started)
	if code != 130 || err == nil {
		t.Errorf("code %d, %v; want 130", code, err)
	}
	noFolders(t, parent)
}

func TestNewFolderSweepsWhatNobodyHolds(t *testing.T) {
	parent := t.TempDir()
	left, busy := filepath.Join(parent, "run-1"), filepath.Join(parent, "run-2")
	for _, dir := range []string{left, busy} {
		if err := os.MkdirAll(filepath.Join(dir, "data"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	held, err := hold(busy)
	if err != nil {
		t.Fatal(err)
	}
	defer filelock.Unlock(held)
	dir, release, err := newFolder(t.Context(), parent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(left); err == nil {
		t.Error("the folder of a killed run stayed")
	}
	if _, err := os.Stat(busy); err != nil {
		t.Errorf("the folder of another run: %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the folder stayed after its release")
	}
}
