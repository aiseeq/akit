package main

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRunWordIndexPhraseCandidates(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", t.TempDir())
	root := t.TempDir()
	for i := range 50 {
		write(t, filepath.Join(root, fmt.Sprintf("%02d.md", i)), fmt.Sprintf("kel:elv:lvi:vin:in :n m: mo:moo:oon %d\n", i))
	}
	write(t, filepath.Join(root, "match.md"), "prefix KELVIN moon suffix\n")
	write(t, filepath.Join(root, "candidate.md"), "kelvin elsewhere\nmoon is separate\n")
	write(t, filepath.Join(root, "other.md"), "an exceptional result\n")
	write(t, filepath.Join(root, "onlyone.md"), "kelvin only\n")
	renderRunReports(t, root, "unrelated")
	q, err := newQuery([]string{"kelvin moon", "exceptional"})
	if err != nil {
		t.Fatal(err)
	}
	queries, exact := runWordQueries(q)
	if exact {
		t.Fatal("phrase must be verified against report text")
	}
	candidates := loadRunWordCandidates(queries)
	separate := sha256.Sum256([]byte("kelvin elsewhere\nmoon is separate\n"))
	if hit, known := candidates.hits[[16]byte(separate[:16])]; !known || !hit {
		t.Fatalf("separated tokens must remain a candidate: known=%v hit=%v", known, hit)
	}
	onlyOne := sha256.Sum256([]byte("kelvin only\n"))
	if hit, known := candidates.hits[[16]byte(onlyOne[:16])]; !known || hit {
		t.Fatalf("missing tokens: known=%v hit=%v", known, hit)
	}
	want := renderRunReports(t, root, "(?:kelvin moon|exceptional)")
	var reads atomic.Int32
	runEntryReadHook = func(string) { reads.Add(1) }
	t.Cleanup(func() { runEntryReadHook = nil })
	got := renderRunReports(t, root, "kelvin moon", "exceptional")
	if got != want || !strings.Contains(got, "match.md:") || strings.Contains(got, "candidate.md:") {
		t.Fatalf("phrase candidates: got %q, want %q", got, want)
	}
	if n := reads.Load(); n > 3 {
		t.Fatalf("read %d report bodies, want at most 3 candidates", n)
	}
}
