package atomicfile

import (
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

func TestWrite(t *testing.T) {
	for name, write := range map[string]func(string, []byte, fs.FileMode) error{"Write": Write, "WriteSync": WriteSync} {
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
	if err := Write(path, nil, 0o600); err != nil {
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
