package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Count successful writes, including writes to temporary files before rename.
func processWriteBytes(t *testing.T) int64 {
	t.Helper()
	data, err := os.ReadFile("/proc/self/io")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		var n int64
		if _, err := fmt.Sscanf(line, "wchar: %d", &n); err == nil {
			return n
		}
	}
	t.Fatal("missing wchar counter")
	return 0
}

func TestRunIndexDefersSmallUpdates(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", t.TempDir())
	root := t.TempDir()
	const count = 1024
	path := func(i int) string { return filepath.Join(root, fmt.Sprintf("%04d.md", i)) }
	for i := range count {
		write(t, path(i), "original\n")
	}
	renderRunReports(t, root, "needle")
	info, err := os.Stat(cachePath(runIndexName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() < count*runIndexRecordBytes {
		t.Fatal("missing initial records")
	}
	content, err := os.Stat(cachePath(runContentName))
	if err != nil {
		t.Fatal(err)
	}
	write(t, path(0), "needle added\n")
	for range 2 {
		before := processWriteBytes(t)
		got := renderRunReports(t, root, "needle")
		if n := processWriteBytes(t) - before; n >= info.Size() {
			t.Fatalf("one edit wrote %d bytes for a %d-byte index", n, info.Size())
		}
		if got != "0000.md: needle added\n" {
			t.Fatalf("pending edit: %q", got)
		}
		after, err := os.Stat(cachePath(runContentName))
		if err != nil {
			t.Fatal(err)
		}
		if after.Size() != content.Size() {
			t.Fatal("deferred edit left unreferenced content")
		}
	}
	// Changes accumulate against the last saved snapshot across calls.
	for i := 1; i < 64; i++ {
		write(t, path(i), "different\n")
	}
	before := processWriteBytes(t)
	renderRunReports(t, root, "needle")
	if n := processWriteBytes(t) - before; n >= info.Size() {
		t.Fatalf("first batch wrote %d bytes", n)
	}
	for i := 64; i < 128; i++ {
		write(t, path(i), "different\n")
	}
	before = processWriteBytes(t)
	renderRunReports(t, root, "needle")
	if n := processWriteBytes(t) - before; n < info.Size() {
		t.Fatalf("bulk edit wrote only %d bytes", n)
	}
	var reads atomic.Int32
	runSourceReadHook = func(string) { reads.Add(1) }
	t.Cleanup(func() { runSourceReadHook = nil })
	if got := renderRunReports(t, root, "needle"); got != "0000.md: needle added\n" || reads.Load() != 0 {
		t.Fatalf("saved snapshot: %q, %d source reads", got, reads.Load())
	}
}

func TestRunIndexSkipsUnindexablePath(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", t.TempDir())
	root := t.TempDir()
	write(t, filepath.Join(root, "report.md"), "needle\n")
	broken := filepath.Join(root, "missing.md")
	if err := os.Symlink("missing", broken); err != nil {
		t.Fatal(err)
	}
	runReports(t, root, "needle")
	before := processWriteBytes(t)
	got := runReports(t, root, "needle")
	if n := processWriteBytes(t) - before; n >= runIndexRecordBytes || got[broken].err == nil {
		t.Fatalf("broken link: %d bytes written, error %v", n, got[broken].err)
	}
}

func TestRunCacheRepairsDamagedFiles(t *testing.T) {
	for _, name := range []string{runIndexName, runContentName, runWordsName, "tree"} {
		for _, damage := range []string{"empty", "truncate", "flip"} {
			t.Run(name+"/"+damage, func(t *testing.T) {
				t.Setenv("AKIT_PRIOR_CACHE_DIR", t.TempDir())
				root := t.TempDir()
				write(t, filepath.Join(root, "a.md"), "needle here\n")
				// One damaged record must be repaired even when one edit would be deferred.
				if name == runIndexName {
					for i := range 64 {
						write(t, filepath.Join(root, fmt.Sprintf("b%d.md", i)), "filler\n")
					}
				}
				const want = "a.md: needle here\n"
				if got := renderRunReports(t, root, "needle"); got != want {
					t.Fatalf("initial: %q", got)
				}
				path := cachePath(name)
				if name == "tree" {
					path = runTreeCachePath(root)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				switch damage {
				case "empty":
					data = nil
				case "truncate":
					data = data[:len(data)-1]
				case "flip":
					data[16] ^= 1
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				if got := renderRunReports(t, root, "needle"); got != want {
					t.Fatalf("recovery: %q", got)
				}
				if _, ok, err := loadRunTree(root); err != nil || !ok {
					t.Fatalf("tree not repaired: %v", err)
				}
				words := loadRunWords(mustQuery(t, "needle"))
				if words.torn || len(words.hits) == 0 {
					t.Fatal("dictionary not repaired")
				}
				// A second search must return the line without opening the report.
				open := openRunSource
				openRunSource = func(string) (int, error) { return -1, os.ErrPermission }
				t.Cleanup(func() { openRunSource = open })
				if got := renderRunReports(t, root, "needle"); got != want {
					t.Fatalf("after repair: %q", got)
				}
			})
		}
	}
}

func TestRunDictionaryDropsUnusedTornTail(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", t.TempDir())
	root := t.TempDir()
	write(t, filepath.Join(root, "a.md"), "needle\n")
	renderRunReports(t, root, "needle")
	path := cachePath(runWordsName)
	valid, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(valid, 0xff), 0600); err != nil {
		t.Fatal(err)
	}
	if got := renderRunReports(t, root, "needle"); got != "a.md: needle\n" {
		t.Fatalf("torn tail: %q", got)
	}
	if words := loadRunWords(mustQuery(t, "needle")); words.torn || words.end != int64(len(valid)) {
		t.Fatal("failed to restore the valid prefix")
	}
}
