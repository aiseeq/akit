package session

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOnlyTranscript(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "project", "id.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, info, err := OnlyTranscript(root, "id")
	wantInfo, statErr := os.Stat(path)
	if err != nil || got != path || statErr != nil || !os.SameFile(info, wantInfo) {
		t.Fatalf("one = %q, %v, %v", got, info, err)
	}
	if _, _, err := OnlyTranscript(root, "missing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing error = %v", err)
	}
	second := filepath.Join(root, "other", "id.jsonl")
	if err := os.MkdirAll(filepath.Dir(second), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OnlyTranscript(root, "id"); !errors.Is(err, ErrSeveralTranscripts) {
		t.Fatalf("several error = %v", err)
	}
	if _, _, err := OnlyTranscript(path, "id"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a file in place of the projects = %v, want an error that is not of a missing transcript", err)
	}
}

func TestOnlyTranscriptThroughALink(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "project", "id.jsonl")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("project", filepath.Join(root, "same")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _, err := OnlyTranscript(root, "id"); err != nil || got != path {
		t.Fatalf("one file, shown twice = %q, %v; want %q", got, err, path)
	}
}

func TestTranscriptInAFolderThatIsNotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "closed"), 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OnlyTranscript(root, "id"); !errors.Is(err, os.ErrPermission) {
		t.Errorf("OnlyTranscript = %v, want the failure of the folder", err)
	}
	if _, err := TranscriptPath(root, "id"); !errors.Is(err, os.ErrPermission) {
		t.Errorf("TranscriptPath = %v, want the failure of the folder", err)
	}
}
