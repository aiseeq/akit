package taskroots

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestFindRootAndDirectChildren(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	child := filepath.Join(root, "child")
	nested := filepath.Join(child, "nested")
	gitDir := filepath.Join(root, "git-dir")
	file := filepath.Join(root, "ordinary-file")
	for _, dir := range []string{
		filepath.Join(root, "docs", "tasks"),
		filepath.Join(child, "docs", "tasks"),
		filepath.Join(nested, "docs", "tasks"),
		filepath.Join(gitDir, ".git"),
		filepath.Join(gitDir, "docs", "tasks"),
		filepath.Join(root, "file-git", "docs", "tasks"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "file-git", ".git"), []byte("gitdir: elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("not a project directory"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := Find(root, os.ReadDir, os.Lstat, func(project string) (bool, error) {
		if project == file {
			return true, nil
		}
		info, err := os.Stat(filepath.Join(project, "docs", "tasks"))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return err == nil && info.IsDir(), err
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{root, child, gitDir}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Find() = %q, want %q", got, want)
	}
}

func TestFindReturnsReadDirError(t *testing.T) {
	wantErr := errors.New("injected read failure")
	got, err := Find("root", func(string) ([]os.DirEntry, error) {
		return nil, wantErr
	}, os.Lstat, func(string) (bool, error) { return true, nil })
	if !errors.Is(err, wantErr) {
		t.Fatalf("Find() error = %v, want wrapped %v", err, wantErr)
	}
	if got != nil {
		t.Fatalf("Find() roots = %q, want nil", got)
	}
}

func TestFindReturnsLstatError(t *testing.T) {
	root := t.TempDir()
	wantErr := errors.New("injected lstat failure")
	got, err := Find(root, os.ReadDir, func(string) (os.FileInfo, error) {
		return nil, wantErr
	}, func(string) (bool, error) { return true, nil })
	if !errors.Is(err, wantErr) {
		t.Fatalf("Find() error = %v, want wrapped %v", err, wantErr)
	}
	if got != nil {
		t.Fatalf("Find() roots = %q, want nil", got)
	}
}

func TestFindReturnsHasTasksError(t *testing.T) {
	root := t.TempDir()
	wantErr := errors.New("injected task directory failure")
	got, err := Find(root, os.ReadDir, os.Lstat, func(string) (bool, error) {
		return false, wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("Find() error = %v, want wrapped %v", err, wantErr)
	}
	if got != nil {
		t.Fatalf("Find() roots = %q, want nil", got)
	}
}
