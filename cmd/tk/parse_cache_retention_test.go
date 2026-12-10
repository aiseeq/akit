package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseCacheRetentionAndDailyCleanupThroughRunMain(t *testing.T) {
	root, ticket := cacheProject(t, cacheBody("retention", "открыт", "x"))
	now := time.Date(2026, 12, 10, 15, 0, 0, 0, time.Local)
	oldNow := parseCacheNow
	parseCacheNow = func() time.Time { return now }
	defer func() { parseCacheNow = oldNow }()
	cachePath, _, err := parseCachePath(ticket)
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Dir(cachePath)
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var warmOut, warmErr bytes.Buffer
	if code := runMain([]string{"ls", "--root", root, "--all", "--json"}, now, &warmOut, &warmErr); code != 0 {
		t.Fatalf("initial runMain ls: code=%d stderr=%q", code, warmErr.String())
	}
	old := now.Add(-parseCacheRetention - time.Hour)
	if err := os.Chtimes(cachePath, old, old); err != nil {
		t.Fatal(err)
	}
	stalePath := filepath.Join(cacheDir, strings.Repeat("ab", 32)+".gz")
	foreignPath := filepath.Join(cacheDir, "backup.gz") // not a name of the cache: it stays whatever its age
	for _, path := range []string{stalePath, foreignPath} {
		if err := os.WriteFile(path, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	freshPath := filepath.Join(cacheDir, "fresh.gz")
	if err := os.WriteFile(freshPath, []byte("fresh"), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := now.Add(-time.Hour)
	if err := os.Chtimes(freshPath, fresh, fresh); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(cacheDir, ".cleanup-day")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(marker, old, old); err != nil {
		t.Fatal(err)
	}

	walks := 0
	oldHook := parseCacheBeforeCleanupWalk
	parseCacheBeforeCleanupWalk = func(string) { walks++ }
	defer func() { parseCacheBeforeCleanupWalk = oldHook }()
	run := func() {
		t.Helper()
		var out, errout bytes.Buffer
		if code := runMain([]string{"ls", "--root", root, "--all", "--json"}, now, &out, &errout); code != 0 {
			t.Fatalf("runMain ls: code=%d stderr=%q", code, errout.String())
		}
	}
	run()
	if walks != 1 {
		t.Fatalf("cleanup directory walks after first run = %d, want 1", walks)
	}
	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("stale cache remains, stat error = %v", err)
	}
	for _, path := range []string{cachePath, freshPath, foreignPath} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("freshly used cache %s: %v", path, err)
		}
	}
	usedInfo, err := os.Stat(cachePath)
	if err != nil || !usedInfo.ModTime().Equal(now) {
		t.Fatalf("used cache mtime = %v, err = %v; want %v", usedInfo, err, now)
	}
	run()
	if walks != 1 {
		t.Fatalf("cleanup directory walks after same-day run = %d, want 1", walks)
	}
	future := now.Add(48 * time.Hour) // the clock went back: the marker does not hold the walk off
	if err := os.Chtimes(marker, future, future); err != nil {
		t.Fatal(err)
	}
	run()
	if walks != 2 {
		t.Fatalf("cleanup directory walks with a future marker = %d, want 2", walks)
	}
}
