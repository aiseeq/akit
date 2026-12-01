package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestReviewR2ParallelHelper(t *testing.T) {
	root := os.Getenv("PRIOR_REVIEW_R2_ROOT")
	if root == "" {
		t.Skip("subprocess helper")
	}
	q, err := newQuery([]string{"needle"})
	if err != nil {
		t.Fatal(err)
	}
	files := []string{filepath.Join(root, "a.md"), filepath.Join(root, "b.md")}
	for range 20 {
		got := matchRunFilesCached(q, files)
		for i, r := range got {
			if r.err != nil || r.line != "needle "+filepath.Base(root)+" "+filepath.Base(files[i]) {
				t.Fatalf("incorrect result for %s: %+v", files[i], r)
			}
		}
	}
}

func TestReviewR2ParallelCompaction(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache")
	base := t.TempDir()
	var children []*exec.Cmd
	var outputs [2]bytes.Buffer
	for i, name := range []string{"first", "second"} {
		root := filepath.Join(base, name)
		for _, file := range []string{"a.md", "b.md"} {
			write(t, filepath.Join(root, file), "needle "+name+" "+file+"\n")
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestReviewR2ParallelHelper$")
		cmd.Env = append(os.Environ(), "AKIT_PRIOR_CACHE_DIR="+cache, "PRIOR_REVIEW_R2_ROOT="+root)
		cmd.Stdout, cmd.Stderr = &outputs[i], &outputs[i]
		children = append(children, cmd)
	}
	for _, cmd := range children {
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
	}
	for i, cmd := range children {
		if err := cmd.Wait(); err != nil {
			t.Errorf("child %d: %v\n%s", i, err, &outputs[i])
		}
	}
}

func TestReviewR2OrdinarySourceFreshness(t *testing.T) {
	for _, kind := range []string{"instruction", "fragment", "mechanism"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
			home := t.TempDir()
			var path string
			var search func() string
			if kind == "mechanism" {
				dir := filepath.Join(home, "mechanisms")
				path = filepath.Join(dir, "sample.md")
				q, err := newQuery([]string{"needle"})
				if err != nil {
					t.Fatal(err)
				}
				search = func() string {
					var out bytes.Buffer
					mechanisms(&out, q, paths{mechanisms: dir, inventory: filepath.Join(home, "absent")})
					return out.String()
				}
			} else {
				path = filepath.Join(home, "AGENTS.md")
				if kind == "fragment" {
					path = filepath.Join(home, ".claude", "codex", "frag", "skill", "sample.md")
				}
				search = func() string { return searchInstructions(t, home, "needle") }
			}
			write(t, path, "# before\n- rule before\n")
			if strings.Contains(search(), "rule needle") {
				t.Fatal("unexpected initial match")
			}
			write(t, path, "# title\n- rule needle\n")
			if got := search(); !strings.Contains(got, "rule needle") {
				t.Fatalf("edit missing: %s", got)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if got := search(); strings.Contains(got, "rule needle") {
				t.Fatalf("deleted source present: %s", got)
			}
			write(t, path, "# title\n- rule needle again\n")
			if got := search(); !strings.Contains(got, "rule needle again") {
				t.Fatalf("added source missing: %s", got)
			}
		})
	}
}

func TestReviewR2DirectoryReplacedByFile(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	day := filepath.Join(root, "day")
	write(t, filepath.Join(day, "nested", "old.md"), "old\n")
	keep := filepath.Join(root, "keep.md")
	write(t, keep, "needle\n")
	if _, errs := runMarkdownFiles(root); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err := os.RemoveAll(day); err != nil {
		t.Fatal(err)
	}
	write(t, day, "regular file\n")
	for range 2 {
		files, errs := runMarkdownFiles(root)
		if len(errs) != 0 || len(files) != 1 || files[0] != keep {
			t.Fatalf("after replacement files=%v errors=%v; want only %s", files, errs, keep)
		}
	}
}

func TestReviewR2RemovedRootReportsError(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := filepath.Join(t.TempDir(), "runs")
	write(t, filepath.Join(root, "a.md"), "needle\n")
	if _, errs := runMarkdownFiles(root); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if files, errs := runMarkdownFiles(root); len(errs) == 0 {
		t.Fatalf("missing root silently reported as files=%v", files)
	}
}

// Model a reader between two independent content and index renames.
func TestReviewR2ContentRenamedBeforeIndex(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	a, b := filepath.Join(root, "a.md"), filepath.Join(root, "b.md")
	write(t, a, "needle A\n")
	write(t, b, "needle B\n")
	runReports(t, root, "needle")
	index, err := loadRunIndex()
	if err != nil {
		t.Fatal(err)
	}
	index, err = mapRunIndexContents(index)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Munmap(index.content)
	first, okA := index.lookup(a)
	second, okB := index.lookup(b)
	if !okA || !okB {
		t.Fatal("missing cached entries")
	}
	entries := []runIndexEntry{second, first}
	if err := compactRunContents(entries, index); err != nil {
		t.Fatal(err)
	}
	got := runReports(t, root, "needle")
	if got[a].line != "needle A" || got[b].line != "needle B" {
		t.Fatalf("mixed content/index: a=%+v b=%+v", got[a], got[b])
	}
}

func TestReviewR2DeletedInstructionCacheEvicted(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	home := t.TempDir()
	path := filepath.Join(home, "AGENTS.md")
	write(t, path, "needle\n")
	var notes []string
	readInstructionDocs([]instructionFile{{path: path}}, home, &notes)
	if _, ok := loadInstructionCache().Files[path]; !ok {
		t.Fatal("fixture not cached")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	readInstructionDocs(nil, home, &notes)
	if _, ok := loadInstructionCache().Files[path]; ok {
		t.Fatal("deleted instruction still in persisted cache")
	}
}

// A rebuild caused by a matching report should not inspect unrelated contents.
func TestReviewR2RebuildAvoidsUnmatchedContents(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	a := filepath.Join(root, "a.md")
	b := filepath.Join(root, "b.md")
	write(t, a, "needle 1\n")
	write(t, b, "unrelated\n")
	runReports(t, root, "needle")
	index, err := loadRunIndex()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := index.lookup(b)
	if !ok {
		t.Fatal("missing unrelated report")
	}
	f, err := os.OpenFile(cachePath(runContentName), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt([]byte{0}, entry.ContentAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	write(t, a, "needle 2\n")
	runReports(t, root, "needle")
	index, err = loadRunIndex()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := index.lookup(b); !ok {
		t.Fatal("rebuild inspected and discarded unrelated gzip")
	}
}

func TestReviewR2BloomRejectionSkipsMappedContents(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	path := filepath.Join(root, "unrelated.md")
	write(t, path, "unrelated words only\n")
	runReports(t, root, "needle")
	reads := 0
	runEntryReadHook = func(string) { reads++ }
	t.Cleanup(func() { runEntryReadHook = nil })
	runReports(t, root, "needle")
	if reads != 0 {
		t.Fatalf("Bloom-rejected report read from mmap %d times", reads)
	}
}
