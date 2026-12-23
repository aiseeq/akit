package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/aiseeq/akit/v2/transcriptdb"
)

func TestReviewInstructionSameMetadataEdit(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	path := filepath.Join(root, "a.md")
	write(t, path, "before\n")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	_, entry, _, _, err := instructionData(path, info, instructionCached{})
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, "needle\n")
	if err = os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, _, _, _, err := instructionData(path, info, entry)
	if err != nil || string(data) != "needle\n" {
		t.Fatalf("warm data %q error %v; wanted needle", data, err)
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
