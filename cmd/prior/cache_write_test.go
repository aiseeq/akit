package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCanWritePriorCacheChecksAccessWithoutProbeFile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cache")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AKIT_PRIOR_CACHE_DIR", root)
	if !canWritePriorCache() {
		t.Fatal("writable cache directory rejected")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("write check left entries %v, %v", entries, err)
	}
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	if canWritePriorCache() {
		t.Fatal("read-only cache directory accepted")
	}
	entries, err = os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("read-only write check left entries %v, %v", entries, err)
	}
}
