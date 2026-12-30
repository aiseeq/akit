// Command livetest runs the live tests of the module (TestLive..., dbtest.Live) against a ClickHouse server of its own:
// a free port, a folder of its own, both gone after the run. Without a server it fails, so a pass means the queries ran.
//
//	go run ./internal/livetest [-p N] [-run REGEXP]
//
// The binary is AKIT_CLICKHOUSE_BIN, clickhouse in PATH or ~/.local/opt/clickhouse/current/clickhouse.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
)

// Exit codes besides those of go test.
const (
	failed      = 2 // no server, or it did not live to the end
	interrupted = 130
)

// The kernel kills the server when the thread that started it ends: the main one ends with the process.
func init() { runtime.LockOSThread() }

func main() {
	threads := flag.Int("p", runtime.NumCPU(), "packages, and tests of a package, that run at a time")
	tests := flag.String("run", "^TestLive", "the tests to run, as in go test")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	code, err := program(ctx, *threads, *tests)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "livetest:", err)
	}
	os.Exit(code)
}

func program(ctx context.Context, threads int, tests string) (int, error) {
	bin, err := findServer()
	if err != nil {
		return failed, err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return failed, fmt.Errorf("folder for the server: %w", err)
	}
	// -count=1: an answer from the cache of go test says nothing about this server.
	return run(ctx, bin, filepath.Join(cache, "akit-livetest"),
		"go", "test", "-json", "-count=1", "-timeout", "0", "-p", strconv.Itoa(threads), "-parallel", strconv.Itoa(threads), "-run", tests, "./...")
}

func findServer() (string, error) {
	if bin := os.Getenv("AKIT_CLICKHOUSE_BIN"); bin != "" {
		found, err := exec.LookPath(bin)
		if err != nil {
			return "", fmt.Errorf("no ClickHouse server to test against: AKIT_CLICKHOUSE_BIN: %w", err)
		}
		return filepath.Abs(found)
	}
	if bin, err := exec.LookPath("clickhouse"); err == nil {
		return filepath.Abs(bin)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("look for a ClickHouse server: %w", err)
	}
	bin := filepath.Join(home, ".local", "opt", "clickhouse", "current", "clickhouse")
	if _, err := exec.LookPath(bin); err != nil {
		return "", fmt.Errorf("no ClickHouse server to test against: neither AKIT_CLICKHOUSE_BIN, nor clickhouse in PATH, nor %s", bin)
	}
	return bin, nil
}

// run gives the command a server that lives in a new folder of parent, and returns the exit code of the command.
func run(ctx context.Context, bin, parent string, command ...string) (code int, err error) {
	dir, release, err := newFolder(ctx, parent)
	if err != nil {
		return failed, fmt.Errorf("folder for the server: %w", err)
	}
	defer func() {
		if e := release(); e != nil {
			code, err = max(code, failed), errors.Join(err, e)
		}
	}()
	srv, err := start(ctx, bin, dir)
	if err != nil {
		return failed, err
	}
	defer func() {
		if e := srv.stop(); e != nil {
			code, err = max(code, failed), errors.Join(err, e)
		}
	}()
	return srv.test(ctx, command)
}
