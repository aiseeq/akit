package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

func TestSocketReportReturnsOpenError(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	dir := t.TempDir()
	path := filepath.Join(dir, "socket.md")
	// Binding by a name relative to dir keeps the socket address under the
	// unix path limit whatever the length of TMPDIR.
	t.Chdir(dir)
	sock, err := net.Listen("unix", filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	defer sock.Close()
	got := runReports(t, dir, "needle")[path]
	if got.err == nil || !strings.Contains(got.err.Error(), "open ") {
		t.Fatalf("missing open error: %+v", got)
	}
}

func TestOldLayoutCleanupMarkerOnlyAfterSuccess(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache")
	t.Setenv("AKIT_PRIOR_CACHE_DIR", cache)
	old := filepath.Join(cache, "runs-index-v13.bin")
	write(t, old, "old")
	original := removeOldLayoutCacheFile
	t.Cleanup(func() { removeOldLayoutCacheFile = original })
	removeOldLayoutCacheFile = func(string) error { return errors.New("forced failure") }
	if err := ensureOldLayoutCacheCleanup(); err == nil {
		t.Fatal("failure lost")
	}
	marker := filepath.Join(cache, oldLayoutCleanupMarker)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("premature marker: %v", err)
	}
	removeOldLayoutCacheFile = original
	if err := ensureOldLayoutCacheCleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("old survived: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}
	write(t, old, "recreated")
	if err := ensureOldLayoutCacheCleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("marker failed to prevent repeated deletion: %v", err)
	}
}

func TestBloomRejectedReportDoesNotOpenSource(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	dir := t.TempDir()
	path := filepath.Join(dir, "report.md")
	write(t, path, "irrelevant text\n")
	if got := runReports(t, dir, "needle")[path]; got.err != nil {
		t.Fatal(got.err)
	}
	if err := syscall.Access(path, 4); err != nil {
		t.Fatalf("access should succeed: %v", err)
	}
	original := openRunSource
	var opens atomic.Int32
	t.Cleanup(func() { openRunSource = original })
	openRunSource = func(p string) (int, error) {
		if p == path {
			opens.Add(1)
		}
		return original(p)
	}
	got := runReports(t, dir, "needle")[path]
	if got.err != nil || opens.Load() != 0 {
		t.Fatalf("Bloom rejection opened source: result=%+v opens=%d", got, opens.Load())
	}
}
