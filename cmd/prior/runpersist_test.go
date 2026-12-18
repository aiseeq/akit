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

// One edit large enough to cost more than the snapshot is saved at once, and no cache with checksums waits for the disk.
func TestRunIndexSavesLargeEditWithoutSync(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", t.TempDir())
	root := t.TempDir()
	const count = 256
	path := func(i int) string { return filepath.Join(root, fmt.Sprintf("%04d.md", i)) }
	for i := range count {
		write(t, path(i), "original\n")
	}
	renderRunReports(t, root, "needle")
	caches := []string{cachePath(runIndexName), cachePath(runContentName), runTreeCachePath(root)}
	for _, cache := range caches {
		if err := os.WriteFile(cache, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var syncs, reads atomic.Int32
	syncFile := syncCacheFile
	syncCacheFile = func(f *os.File) error {
		syncs.Add(1)
		return syncFile(f)
	}
	t.Cleanup(func() { syncCacheFile = syncFile })
	renderRunReports(t, root, "needle")
	for _, cache := range caches {
		if info, err := os.Stat(cache); err != nil || info.Size() == 0 {
			t.Fatalf("%s is not rebuilt: %v", filepath.Base(cache), err)
		}
	}
	var large strings.Builder
	for i := 0; large.Len() < 512<<10; i++ {
		fmt.Fprintln(&large, i*i)
	}
	write(t, path(0), large.String()+"needle\n")
	renderRunReports(t, root, "needle")
	runSourceReadHook = func(string) { reads.Add(1) }
	t.Cleanup(func() { runSourceReadHook = nil })
	if got := renderRunReports(t, root, "needle"); got != "0000.md: needle\n" || reads.Load() != 0 {
		t.Fatalf("after a large edit: %q, %d source reads", got, reads.Load())
	}
	// The large report is gone, so its stored copy outweighs the rest and the contents are compacted.
	content := cachePath(runContentName)
	before, err := os.Stat(content)
	if err != nil {
		t.Fatal(err)
	}
	for i := range count {
		write(t, path(i), "replaced\n")
	}
	renderRunReports(t, root, "needle")
	if after, err := os.Stat(content); err != nil || after.Size() >= before.Size() {
		t.Fatalf("contents are not compacted: %v", err)
	}
	if n := syncs.Load(); n != 0 {
		t.Fatalf("%d waits for the disk", n)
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
				// With this many reports one edit is deferred, so only the repair flag saves the damaged record.
				for i := range 64 {
					write(t, filepath.Join(root, fmt.Sprintf("b%d.md", i)), "filler\n")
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
					at := 16
					if name == runContentName {
						at = len(data) - 20 // inside the record of a.md, the only one the search reads
					}
					data[at] ^= 1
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
