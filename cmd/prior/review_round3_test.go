package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReviewR3RootReplacedByFile(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := filepath.Join(t.TempDir(), "runs.md")
	write(t, filepath.Join(root, "a.md"), "needle\n")
	if _, errs := runMarkdownFiles(root); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	write(t, root, "needle root\n")
	files, errs := runMarkdownFiles(root)
	if len(errs) != 0 || len(files) != 1 || files[0] != root {
		t.Fatalf("replacement: files=%v errors=%v; cold walk includes root", files, errs)
	}
}

func TestReviewR3TreeTransitions(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := filepath.Join(t.TempDir(), "runs")
	path := filepath.Join(root, "one.md")
	write(t, path, "needle\n")
	if _, errs := runMarkdownFiles(root); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(path, "nested.md"), "needle nested\n")
	files, errs := runMarkdownFiles(root)
	if len(errs) != 0 || len(files) != 1 || files[0] != filepath.Join(path, "nested.md") {
		t.Fatalf("file to directory: %v %v", files, errs)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if _, errs := runMarkdownFiles(root); len(errs) == 0 {
		t.Fatal("deleted root accepted")
	}
	write(t, filepath.Join(root, "back.md"), "needle back\n")
	files, errs = runMarkdownFiles(root)
	if len(errs) != 0 || len(files) != 1 || files[0] != filepath.Join(root, "back.md") {
		t.Fatalf("restored root: %v %v", files, errs)
	}
}

func TestReviewR3RepeatedReportEditsBounded(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	path := filepath.Join(root, "a.md")
	for i := range 100 {
		want := fmt.Sprintf("needle %03d", i)
		write(t, path, want+"\n")
		if got := runReports(t, root, "needle")[path]; got.err != nil || got.line != want {
			t.Fatalf("iteration %d: %+v", i, got)
		}
		info, err := os.Stat(cachePath(runContentName))
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > 1000 {
			t.Fatalf("iteration %d: content grew to %d", i, info.Size())
		}
	}
}

func TestReviewR3DirectoryReplacingInstructionEvicted(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	home := t.TempDir()
	path := filepath.Join(home, "AGENTS.md")
	write(t, path, "needle\n")
	var notes []string
	readInstructionDocs([]instructionFile{{path: path}}, home, query{}, &notes)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	readInstructionDocs(nil, home, query{}, &notes)
	if _, ok := loadInstructionCache().Files[path]; ok {
		t.Fatal("replaced instruction retained")
	}
}

func TestReviewR3OrphanContentAfterInterruptedInitialWrite(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	write(t, filepath.Join(root, "a.md"), "needle\n")
	// Simulate a process interrupted after appending but before its first index rename.
	if err := os.MkdirAll(filepath.Dir(cachePath(runContentName)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath(runContentName), []byte(strings.Repeat("orphan", 10000)), 0600); err != nil {
		t.Fatal(err)
	}
	got := runReports(t, root, "needle")
	if got[filepath.Join(root, "a.md")].line != "needle" {
		t.Fatalf("wrong result: %v", got)
	}
	info, err := os.Stat(cachePath(runContentName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > 1000 {
		t.Fatalf("orphan content never compacted: %d bytes", info.Size())
	}
}

func TestReviewR3InterruptedCompactionTemporaryFile(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	write(t, filepath.Join(root, "a.md"), "needle\n")
	runReports(t, root, "needle")
	// A killed process cannot run saveCacheBytes' deferred removal.
	orphan, writing := cachePath(".prior-cache-interrupted.tmp"), cachePath(".prior-cache-writing.tmp")
	write(t, orphan, "x")
	write(t, writing, "x")
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(orphan, old, old); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "a.md"), "another needle\n")
	runReports(t, root, "needle")
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Errorf("the temporary file of a killed process stays: %v", err)
	}
	if _, err := os.Stat(writing); err != nil {
		t.Errorf("the temporary file of a process that writes it is gone: %v", err)
	}
}
