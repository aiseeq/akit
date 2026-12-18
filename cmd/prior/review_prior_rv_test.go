package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"github.com/aiseeq/akit/v2/transcriptdb"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestReviewSameMetadataEdits(t *testing.T) {
	for _, kind := range []string{"report", "instruction"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
			root := t.TempDir()
			path := filepath.Join(root, "a.md")
			write(t, path, "before\n")
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "report" {
				runReports(t, root, "needle")
			} else {
				_, _, _, _, err = instructionData(path, info, instructionCached{})
				if err != nil {
					t.Fatal(err)
				}
			}
			var entry instructionCached
			if kind == "instruction" {
				_, entry, _, _, err = instructionData(path, info, instructionCached{})
				if err != nil {
					t.Fatal(err)
				}
			}
			write(t, path, "needle\n")
			if err = os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
			if kind == "report" {
				got := runReports(t, root, "needle")[path]
				if got.line != "needle" {
					t.Errorf("warm result %+v; wanted needle", got)
				}
			} else {
				info, err = os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				data, _, _, _, err := instructionData(path, info, entry)
				if err != nil || string(data) != "needle\n" {
					t.Errorf("warm data %q error %v; wanted needle", data, err)
				}
			}
		})
	}
}

func TestReviewReportChangesDuringReadSameSize(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	path := filepath.Join(root, "a.md")
	write(t, path, "before\n")
	runSourceReadHook = func(p string) { runSourceReadHook = nil; write(t, p, "needle\n") }
	t.Cleanup(func() { runSourceReadHook = nil })
	runReports(t, root, "needle")
	got := runReports(t, root, "needle")[path]
	if got.line != "needle" {
		t.Fatalf("next call %+v, want needle", got)
	}
}

func TestReviewRunTreeStatPermissionError(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("requires non-root")
	}
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	parent := t.TempDir()
	root := filepath.Join(parent, "runs")
	write(t, filepath.Join(root, "day", "a.md"), "needle\n")
	_, errs := runMarkdownFiles(root)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0700) })
	files, errs := runMarkdownFiles(root)
	if len(errs) == 0 {
		t.Fatalf("unreadable tree returned files %v with no error", files)
	}
}

func TestReviewWrongValidCachedGzip(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	path := filepath.Join(root, "a.md")
	write(t, path, "needle A\n")
	runReports(t, root, "needle")
	index, err := loadRunIndex()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := index.lookup(path)
	if !ok {
		t.Fatal("missing entry")
	}
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, _ = z.Write([]byte("needle B\n"))
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	if uint64(b.Len()) != entry.ContentSize {
		t.Fatalf("compressed sizes %d %d", b.Len(), entry.ContentSize)
	}
	f, err := os.OpenFile(cachePath(runContentName), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt(b.Bytes(), entry.ContentAt)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	got := runReports(t, root, "needle")[path]
	if got.line != "needle A" {
		t.Fatalf("warm result %+v, want original needle A", got)
	}
}

func TestReviewRunContentCompactsOldVersions(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	path := filepath.Join(root, "a.md")
	write(t, path, "needle 00\n")
	if got := runReports(t, root, "needle")[path]; got.line != "needle 00" {
		t.Fatalf("initial report %+v", got)
	}
	contentPath := cachePath(runContentName)
	initial, err := os.Stat(contentPath)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 8; i++ {
		write(t, path, fmt.Sprintf("needle %02d\n", i))
		if got := runReports(t, root, "needle")[path]; got.err != nil || got.line != fmt.Sprintf("needle %02d", i) {
			t.Fatalf("revision %d: %+v", i, got)
		}
	}
	after, err := os.Stat(contentPath)
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() > initial.Size()+64 {
		t.Fatalf("content cache grew from %d to %d bytes after replacing one report", initial.Size(), after.Size())
	}
}

func TestReviewBloomCases(t *testing.T) {
	for _, tc := range []struct{ word, text string }{{"Σίσυφος", "ΣΊΣΥΦΟΣ"}, {"kelvin", "KELVIN"}, {"ё", "Ё"}, {"ſecret", "SECRET"}, {"needle", "first\nNEEDLE\nlast"}, {"[а-я]+", "ЖУРНАЛ"}} {
		q, err := newQuery([]string{tc.word})
		if err != nil {
			t.Fatal(err)
		}
		if !q.any.MatchString(tc.text) {
			t.Fatalf("bad fixture %q %q", tc.word, tc.text)
		}
		if !runFilterMayMatchBloom(q.runs, runTextBloom([]byte(tc.text))) {
			t.Errorf("false reject %q in %q", tc.word, tc.text)
		}
	}
}

func TestReviewTreeSnapshotBetweenScans(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	write(t, filepath.Join(root, "day", "old.md"), "old\n")
	files, errs := scanRunMarkdownFiles(root)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	added := filepath.Join(root, "day", "new.md")
	write(t, added, "needle\n")
	saveRunTree(root, files)
	got, errs := runMarkdownFiles(root)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if slices.Contains(got, added) {
		return
	}
	t.Fatalf("new report missing permanently from tree: %v", got)
}

func TestReviewCorruptGzipFallsBackAndRepairs(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	path := filepath.Join(root, "a.md")
	write(t, path, "needle A\n")
	runReports(t, root, "needle")
	index, err := loadRunIndex()
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := index.lookup(path)
	if !ok {
		t.Fatal("missing entry")
	}
	f, err := os.OpenFile(cachePath(runContentName), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteAt([]byte{0}, entry.ContentAt); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		got := runReports(t, root, "needle")[path]
		if got.err != nil || got.line != "needle A" {
			t.Fatalf("call %d: %+v", i, got)
		}
	}
}

func TestReviewMmapFailureFallsBack(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	path := filepath.Join(root, "a.md")
	write(t, path, "needle A\n")
	runReports(t, root, "needle")
	cache := cachePath(runContentName)
	if err := os.Remove(cache); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	got := runReports(t, root, "needle")[path]
	if got.err != nil || got.line != "needle A" {
		t.Fatalf("fallback: %+v", got)
	}
	if err := os.Remove(cache); err != nil {
		t.Fatal(err)
	}
	got = runReports(t, root, "needle")[path]
	if got.err != nil || got.line != "needle A" {
		t.Fatalf("recovery: %+v", got)
	}
}

func TestReviewTruncatedDatabaseGzipIsError(t *testing.T) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, _ = z.Write([]byte("one\ttwo\n"))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	raw := b.Bytes()
	raw = raw[:len(raw)-4]
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(raw)
	}))
	defer s.Close()
	c, err := transcriptdb.New(s.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := c.SelectTSV(context.Background(), transcriptdb.Query{Name: "review", SQL: "SELECT 1", Compress: true})
	if err == nil || rows != nil {
		t.Fatalf("rows %v err %v; expected error and no partial rows", rows, err)
	}
}

func TestReviewSameSecondNanosecondChange(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	path := filepath.Join(root, "a.md")
	write(t, path, "before\n")
	stamp := time.Now().Truncate(time.Second).Add(100 * time.Millisecond)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	runReports(t, root, "needle")
	write(t, path, "needle\n")
	stamp = stamp.Add(100 * time.Millisecond)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	got := runReports(t, root, "needle")[path]
	if got.err != nil || got.line != "needle" {
		t.Fatalf("same second change %+v", got)
	}
}

func TestReviewTreeSameMetadataReplacement(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	day := filepath.Join(root, "day")
	old := filepath.Join(day, "old.md")
	write(t, old, "old\n")
	_, errs := runMarkdownFiles(root)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	info, err := os.Stat(day)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(old); err != nil {
		t.Fatal(err)
	}
	added := filepath.Join(day, "new.md")
	write(t, added, "needle\n")
	if err = os.Chtimes(day, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(day)
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() != info.Size() {
		t.Skip("filesystem directory size changed")
	}
	files, errs := runMarkdownFiles(root)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if slices.Contains(files, added) {
		return
	}
	t.Fatalf("replacement absent from tree: %v", files)
}
