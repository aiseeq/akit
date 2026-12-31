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
	if _, _, err := OnlyTranscript(path, "id"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file root error = %v", err)
	}
}
