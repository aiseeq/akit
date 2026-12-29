package transcript

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestCodexFoldersTellsOfAFolderItCannotRead(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	worker := filepath.Join(home, ".local", "state", "worker")
	var want []string
	for _, folder := range []string{filepath.Join(worker, "a", "codex", "sessions"), filepath.Join(home, ".codex", "sessions")} {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		want = append(want, folder)
	}
	slices.Sort(want)
	if err := os.WriteFile(filepath.Join(worker, "file"), nil, 0o600); err != nil { // a file on the way is no error
		t.Fatal(err)
	}
	if got, err := CodexFolders(home); err != nil || !slices.Equal(got, want) {
		t.Fatalf("CodexFolders = %q, %v, want %q", got, err, want)
	}
	closed := filepath.Join(worker, "b")
	if err := os.Mkdir(closed, 0); err != nil {
		t.Fatal(err)
	}
	if got, err := CodexFolders(home); !errors.Is(err, os.ErrPermission) || !slices.Equal(got, want) {
		t.Errorf("with a closed folder: %q, %v", got, err)
	}
	if err := os.Chmod(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	last := filepath.Join(home, ".codex", "sessions")
	for _, mode := range []os.FileMode{0, 0o400} { // 0400: the names are seen, the rollouts are not
		if err := os.Chmod(last, mode); err != nil {
			t.Fatal(err)
		}
		if got, err := CodexFolders(home); !errors.Is(err, os.ErrPermission) || slices.Contains(got, last) {
			t.Errorf("with a last folder of mode %o: %q, %v", mode, got, err)
		}
	}
}
