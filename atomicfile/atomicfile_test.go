package atomicfile

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, entry := range entries {
		out = append(out, entry.Name())
	}
	return out
}

// writers are the ways to replace a file; those that take a function get the data a byte at a time.
var writers = map[string]func(string, []byte, fs.FileMode) error{
	"Write":         Write,
	"WriteSync":     WriteSync,
	"WriteFunc":     byBytes(WriteFunc),
	"WriteFuncSync": byBytes(WriteFuncSync),
}

func byBytes(write func(string, fs.FileMode, func(io.Writer) error) error) func(string, []byte, fs.FileMode) error {
	return func(path string, data []byte, perm fs.FileMode) error {
		return write(path, perm, func(w io.Writer) error {
			for i := range data {
				if _, err := w.Write(data[i : i+1]); err != nil {
					return err
				}
			}
			return nil
		})
	}
}

func TestWrite(t *testing.T) {
	for name, write := range writers {
		dir := t.TempDir()
		path := filepath.Join(dir, "state[1].json")
		for _, content := range []string{"long first content", "second"} {
			if err := write(path, []byte(content), 0o640); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != content {
				t.Fatalf("%s: read %q, %v, want %q", name, data, err, content)
			}
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o640 {
			t.Errorf("%s: mode %v, %v", name, info.Mode(), err)
		}
		if got := names(t, dir); len(got) != 1 {
			t.Errorf("%s left %q", name, got)
		}
	}
}

func TestOriginalName(t *testing.T) {
	for name, want := range map[string]string{
		".state[1].json.tmp-101": "state[1].json",
		".cache.gob.tmp-987654":  "cache.gob",
	} {
		if got, ok := OriginalName(name); !ok || got != want {
			t.Errorf("OriginalName(%q) = %q, %v; want %q", name, got, ok, want)
		}
	}
	for _, name := range []string{"state.json.tmp-101", ".state.tmp-", ".state.tmp-note", ".tmp-101", ".a/b.tmp-1"} {
		if got, ok := OriginalName(name); ok {
			t.Errorf("OriginalName(%q) = %q, true", name, got)
		}
	}
}

func TestWriteRemovesOnlyAbandonedFilesOfItsPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state[1].json") // a name with the signs of a glob
	now := time.Now()
	for name, age := range map[string]time.Duration{
		".state[1].json.tmp-101":  2 * staleAge,
		".state[1].json.tmp-102":  staleAge / 2,
		".state[1].json.tmp-note": 2 * staleAge, // not a name that Write gives
		".state[1].json.tmp-":     2 * staleAge,
		".other.json.tmp-103":     2 * staleAge,
	} {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, now, now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteFunc(path, 0o600, func(io.Writer) error { return nil }); err != nil {
		t.Fatal(err)
	}
	got := names(t, dir)
	want := []string{".other.json.tmp-103", ".state[1].json.tmp-", ".state[1].json.tmp-102", ".state[1].json.tmp-note", "state[1].json"}
	if !slices.Equal(got, want) {
		t.Errorf("files %q, want %q", got, want)
	}
}

func TestWriteIntoAFolderThatCannotBeListed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root lists every folder")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	path := filepath.Join(dir, "state")
	if err := Write(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "x" {
		t.Fatalf("read %q, %v", data, err)
	}
}

func TestFailedWriteKeepsTheOldFileAndLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state")
	if err := os.MkdirAll(filepath.Join(path, "sub"), 0o700); err != nil { // a rename onto it fails
		t.Fatal(err)
	}
	if err := Write(path, []byte("x"), 0o600); err == nil {
		t.Fatal("a write over a folder gave no error")
	}
	if got := names(t, dir); len(got) != 1 {
		t.Errorf("left %q", got)
	}
	if err := Write(filepath.Join(dir, "missing", "state"), nil, 0o600); err == nil {
		t.Fatal("a write into a missing folder gave no error")
	}
}

// The old content is there until the function has written all of the new one, and stays when it fails.
func TestFailedFunctionKeepsTheOldFileAndLeavesNothing(t *testing.T) {
	failure := errors.New("no more data")
	for name, write := range map[string]func(string, fs.FileMode, func(io.Writer) error) error{
		"WriteFunc": WriteFunc, "WriteFuncSync": WriteFuncSync,
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "state")
		if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := write(path, 0o600, func(w io.Writer) error {
			if _, err := w.Write(make([]byte, 1<<20)); err != nil {
				return err
			}
			if got := names(t, dir); len(got) != 2 {
				t.Errorf("%s: %q while the new content is written", name, got)
			}
			return failure
		})
		if !errors.Is(err, failure) {
			t.Errorf("%s: %v, want the error of the function", name, err)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != "old" {
			t.Errorf("%s: the old file is %d bytes, %v", name, len(data), err)
		}
		if got := names(t, dir); len(got) != 1 {
			t.Errorf("%s left %q", name, got)
		}
	}
}

// fill makes n files with names as long as a hash.
func fill(tb testing.TB, dir string, n int) {
	tb.Helper()
	for i := range n {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%064d", i)), nil, 0o600); err != nil {
			tb.Fatal(err)
		}
	}
}

// In a big folder an abandoned file goes too, though not at the next write.
func TestWriteSweepsABigFolderNowAndThen(t *testing.T) {
	dir := t.TempDir()
	fill(t, dir, 1000)
	info, err := os.Stat(dir)
	if err != nil || info.Size() <= alwaysSwept {
		t.Fatalf("the folder takes %d bytes, %v", info.Size(), err)
	}
	abandoned := filepath.Join(dir, ".state.tmp-101")
	const rounds = 10
	writes := 0
	for range rounds {
		if err := os.WriteFile(abandoned, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(abandoned, time.Time{}, time.Now().Add(-2*staleAge)); err != nil {
			t.Fatal(err)
		}
		for ; ; writes++ {
			if _, err := os.Lstat(abandoned); errors.Is(err, fs.ErrNotExist) {
				break
			}
			if writes > 1000*rounds {
				t.Fatal("the abandoned file stays")
			}
			if err := Write(filepath.Join(dir, "state"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if writes < 2*rounds {
		t.Errorf("%d writes for %d abandoned files: the folder is read nearly every time", writes, rounds)
	}
}

func BenchmarkWrite(b *testing.B) {
	for _, files := range []int{0, 20_000} {
		b.Run(fmt.Sprintf("files=%d", files), func(b *testing.B) {
			dir := b.TempDir()
			fill(b, dir, files)
			for b.Loop() {
				if err := Write(filepath.Join(dir, "state"), []byte("small"), 0o600); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
