package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func renderRunReports(t *testing.T, root string, words ...string) string {
	t.Helper()
	q, err := newQuery(words)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	runs(&out, q, root)
	return out.String()
}

func TestRunWordIndexKeepsSubstringMatches(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", t.TempDir())
	root := t.TempDir()
	for day := range 5 {
		for file := range 8 {
			body := fmt.Sprintf("header\n%d-%d preKELVINpost\nsecond match\n", day, file)
			if file == 0 {
				body = "shared ПЕРЕПРОВЕРКА\n"
			}
			write(t, filepath.Join(root, fmt.Sprintf("%d/%d.md", day, file)), body)
		}
	}
	write(t, filepath.Join(root, "5/miss.md"), "kel vin\nпро\nвер\n")
	// A different query builds the index. The regexp exercises the full scan.
	renderRunReports(t, root, "unrelated")
	want := renderRunReports(t, root, "kelvin|провер")
	if !strings.Contains(want, "… ещё 30 с совпадением, старейший: 0/0.md") || !strings.Contains(want, "1/7.md: 1-7 preKELVINpost") {
		t.Fatalf("bad reference output: %s", want)
	}
	var reads atomic.Int32
	runEntryReadHook = func(string) { reads.Add(1) }
	t.Cleanup(func() { runEntryReadHook = nil })
	if got := renderRunReports(t, root, "kelvin", "провер"); got != want {
		t.Fatalf("indexed output:\n%s\nwant:\n%s", got, want)
	}
	if got := reads.Load(); got != maxRuns {
		t.Fatalf("read %d bodies, want only the %d selected reports", got, maxRuns)
	}
}

func TestRunWordIndexChangesAndRecovery(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", t.TempDir())
	root := t.TempDir()
	path := filepath.Join(root, "one.md")
	write(t, path, "old match\n")
	renderRunReports(t, root, "match")
	write(t, path, "new value\n")
	write(t, filepath.Join(root, "two.md"), "other match\n")
	for range 2 {
		if got := renderRunReports(t, root, "match"); got != "two.md: other match\n" {
			t.Fatalf("stale results: %s", got)
		}
	}
	if got := renderRunReports(t, root, "new value"); got != "one.md: new value\n" {
		t.Fatalf("phrase fallback: %s", got)
	}
	index := cachePath(runWordsName)
	data, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err := os.WriteFile(index, data, 0600); err != nil {
		t.Fatal(err)
	}
	if got := renderRunReports(t, root, "value"); got != "one.md: new value\n" {
		t.Fatalf("damaged index fallback: %s", got)
	}
	if hits := loadRunWords(mustQuery(t, "value")).hits; len(hits) != 2 {
		t.Fatalf("repaired index has %d entries", len(hits))
	}
}

func TestRunWordIndexRefillsAfterEdit(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", t.TempDir())
	root := t.TempDir()
	for i := range maxRuns + 2 {
		write(t, filepath.Join(root, fmt.Sprintf("day/%02d.md", i)), fmt.Sprintf("match %d\n", i))
	}
	renderRunReports(t, root, "unrelated")
	// Change a selected report between the metadata check and loading its line.
	first := filepath.Join(root, "day/11.md")
	runEntryReadHook = func(path string) {
		if path == first {
			write(t, first, "removed\n")
		}
	}
	t.Cleanup(func() { runEntryReadHook = nil })
	got := renderRunReports(t, root, "match")
	runEntryReadHook = nil
	want := renderRunReports(t, root, "mat[ch]+")
	if got != want || !strings.Contains(got, "day/01.md: match 1\n") || !strings.Contains(got, "… ещё 1 с совпадением, старейший: day/00.md") {
		t.Fatalf("refill after edit:\n%s\nwant:\n%s", got, want)
	}
}

func TestRunWordIndexRejectsSwappedContentHash(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", t.TempDir())
	root := t.TempDir()
	a, b := filepath.Join(root, "a.md"), filepath.Join(root, "b.md")
	write(t, a, "needle\n")
	write(t, b, "other\n")
	renderRunReports(t, root, "unrelated")
	path := cachePath(runIndexName)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Replace only A's hash with the known negative hash of B.
	key := sha256.Sum256([]byte(a))
	hash := sha256.Sum256([]byte("other\n"))
	offset := 16
	if !bytes.Equal(data[offset:offset+runIndexKeyBytes], key[:]) {
		offset += runIndexHeaderBytes
	}
	if !bytes.Equal(data[offset:offset+runIndexKeyBytes], key[:]) {
		t.Fatal("missing report record")
	}
	copy(data[offset+runIndexKeyBytes+36:], hash[:16])
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := renderRunReports(t, root, "needle"); got != "a.md: needle\n" {
			t.Fatalf("swapped hash hid match: %q", got)
		}
	}
}

func TestRunWordIndexAppendsAndRepairsTail(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", t.TempDir())
	root := t.TempDir()
	write(t, filepath.Join(root, "a.md"), "first needle\n")
	renderRunReports(t, root, "other")
	path := cachePath(runWordsName)
	read := func() ([]byte, os.FileInfo) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return data, info
	}
	prefix, original := read()
	write(t, filepath.Join(root, "b.md"), "second needle\n")
	const want = "b.md: second needle\na.md: first needle\n"
	for range 2 {
		if got := renderRunReports(t, root, "needle"); got != want {
			t.Fatalf("append: %q", got)
		}
	}
	full, after := read()
	if !os.SameFile(original, after) || len(full) <= len(prefix) || !bytes.HasPrefix(full, prefix) {
		t.Fatal("append replaced the first batch")
	}
	for _, broken := range [][]byte{full[:len(full)-1], bytes.Clone(full)} {
		if len(broken) == len(full) {
			broken[len(prefix)+4] ^= 1
		}
		if err := os.WriteFile(path, broken, 0600); err != nil {
			t.Fatal(err)
		}
		words := loadRunWords(mustQuery(t, "needle"))
		if len(words.hits) != 1 || words.end != int64(len(prefix)) {
			t.Fatal("did not keep exactly the valid prefix")
		}
		if got := renderRunReports(t, root, "needle"); got != want {
			t.Fatalf("damaged tail: %q", got)
		}
		repaired, _ := read()
		if !bytes.Equal(repaired, full) {
			t.Fatal("invalid batch was not replaced")
		}
	}
}

func TestRunWordIndexAcrossBlocks(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", t.TempDir())
	root := t.TempDir()
	var text strings.Builder
	for i := range 2 * runWordBlockTokens {
		fmt.Fprintf(&text, "filler%d\n", i)
	}
	text.WriteString("last: Μῆνιν and preKelvinpost")
	write(t, filepath.Join(root, "a.md"), text.String())
	renderRunReports(t, root, "unrelated")
	for _, word := range []string{"Kelvin", "ῆ", "ER12", "ιν"} {
		got := renderRunReports(t, root, word)
		want := renderRunReports(t, root, "(?:"+word+")")
		if want == "(нет)\n" || got != want {
			t.Errorf("word %q: got %q, want %q", word, got, want)
		}
	}
}
