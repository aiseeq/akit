package gitroot

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadMatchesGit(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) string { return runGitTest(t, dir, args...) }
	check := func(target, wantRoot string) Repository {
		t.Helper()
		got, err := Read(target)
		if err != nil {
			t.Fatalf("Read(%s): %v", target, err)
		}
		paths := strings.Split(run(target, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir"), "\n")
		if len(paths) != 3 {
			t.Fatalf("unexpected paths: %q", paths)
		}
		if got.Root != wantRoot || got.Root != paths[0] || got.GitDir != paths[1] || got.CommonDir != paths[2] {
			t.Fatalf("Read(%s) = %+v; git paths = %q", target, got, paths)
		}
		main, err := MainRoot(target)
		if err != nil || got.MainRoot != main {
			t.Fatalf("main root = %q, %v; want %q", got.MainRoot, err, main)
		}
		return got
	}

	main := filepath.Join(base, "checkout")
	run(base, "init", "-q", main)
	check(main, main)
	linkedMarker := filepath.Join(base, "marker-symlink")
	if err := os.Mkdir(linkedMarker, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(main, ".git"), filepath.Join(linkedMarker, ".git")); err != nil {
		t.Fatal(err)
	}
	got, err := Read(linkedMarker)
	if err != nil {
		t.Fatal(err)
	}
	wantGitDir := run(linkedMarker, "rev-parse", "--absolute-git-dir")
	wantGitDir, err = filepath.EvalSymlinks(wantGitDir)
	if err != nil || got.GitDir != wantGitDir || got.Root != linkedMarker {
		t.Fatalf("symlink .git = %+v, %v; want root %s and git-dir %s, resolve error %v", got, err, linkedMarker, wantGitDir, err)
	}
	empty := filepath.Join(main, "nested", ".git")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	check(filepath.Dir(empty), main)
	linked := filepath.Join(base, "linked")
	run(main, "worktree", "add", "-q", "--orphan", "-b", "linked", linked)
	check(linked, linked)

	separate := filepath.Join(base, "separate")
	metadata := filepath.Join(base, "metadata", "gitdir")
	if err := os.MkdirAll(filepath.Dir(metadata), 0o755); err != nil {
		t.Fatal(err)
	}
	run(base, "init", "-q", "--separate-git-dir", metadata, separate)
	gitfile := filepath.Join(separate, ".git")
	if err := os.WriteFile(gitfile, []byte("gitdir: ../metadata/gitdir\r\n\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	check(separate, separate)
	if err := os.WriteFile(gitfile, []byte("gitdir: ../metadata/gitdir"), 0o644); err != nil {
		t.Fatal(err)
	}
	check(separate, separate)
	if err := os.WriteFile(gitfile, []byte("gitdir: ../metadata/gitdir\nsecond\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(separate); err == nil || errors.Is(err, ErrDanglingGitfile) {
		t.Fatal("accepted gitfile with a second line")
	}
	if err := os.WriteFile(gitfile, []byte("gitdir:../metadata/gitdir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(separate); err == nil || errors.Is(err, ErrDanglingGitfile) {
		t.Fatal("accepted gitdir without required space")
	}

	bare := filepath.Join(base, "bare")
	run(base, "init", "-q", "--bare", bare)
	bareLinked := filepath.Join(base, "bare-linked")
	run(bare, "worktree", "add", "-q", "--orphan", "-b", "bare-linked", bareLinked)
	got = check(bareLinked, bareLinked)
	if got.CommonDir != bare || got.MainRoot != "" {
		t.Fatalf("bare repository worktree = %+v; want common directory %s and no main checkout", got, bare)
	}
}

func TestReadDanglingGitfile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".git")
	missing := filepath.Join(root, "missing-git-dir")
	if err := os.WriteFile(path, []byte("gitdir: missing-git-dir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Read(root)
	var dangling *DanglingGitfileError
	if !errors.Is(err, ErrDanglingGitfile) || !errors.As(err, &dangling) || dangling.Root != root || dangling.Path != missing {
		t.Fatalf("dangling error = %#v; want root %s, path %s", err, root, missing)
	}
	linkRoot := t.TempDir()
	if err := os.Symlink(filepath.Join(linkRoot, "missing-dir"), filepath.Join(linkRoot, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(linkRoot); err == nil || errors.Is(err, ErrNotRepository) {
		t.Fatalf("dangling .git symlink = %v; want an inspection error", err)
	}
}

func TestReadTellsBrokenGitfileFromNoRepository(t *testing.T) {
	base := t.TempDir()
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, []byte("plain"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(file); !errors.Is(err, ErrNotRepository) {
		t.Errorf("Read of a file = %v; want ErrNotRepository", err)
	}
	if _, err := Read(filepath.Join(file, "child")); err == nil || errors.Is(err, ErrNotRepository) {
		t.Errorf("Read below a file = %v; want the error of the path", err)
	}
	tree := filepath.Join(base, "tree")
	if err := os.Mkdir(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, gitdir := range []string{"../file", "../file/x"} {
		if err := os.WriteFile(filepath.Join(tree, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(tree); err == nil || errors.Is(err, ErrNotRepository) || errors.Is(err, ErrDanglingGitfile) {
			t.Errorf("gitdir: %s: Read = %v; want an error of the metadata", gitdir, err)
		}
	}
}

// The cases in which the comment of Read says that it differs from Git.
func TestReadDiffersFromGit(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "repo")
	other := filepath.Join(base, "other")
	runGitTest(t, base, "init", "-q", repo)
	noHead := filepath.Join(repo, "no-head")
	for _, dir := range []string{other, filepath.Join(noHead, ".git")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(noHead, ".git", "config"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := runGitTest(t, noHead, "rev-parse", "--show-toplevel"); got != repo {
		t.Errorf(".git without HEAD: git says %s, want %s", got, repo)
	}
	if _, err := Read(noHead); err == nil || errors.Is(err, ErrNotRepository) {
		t.Errorf(".git without HEAD: Read = %v; want an error of the metadata", err)
	}

	runGitTest(t, repo, "config", "core.worktree", other)
	if got := runGitTest(t, repo, "rev-parse", "--show-toplevel"); got != other {
		t.Errorf("core.worktree: git says %s, want %s", got, other)
	}
	if got, err := Read(repo); err != nil || got.Root != repo {
		t.Errorf("core.worktree: Read = %+v, %v; want the root %s", got, err, repo)
	}

	if err := os.WriteFile(filepath.Join(repo, ".git", "HEAD"), []byte("ref:refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := runGitTest(t, repo, "symbolic-ref", "HEAD"); got != "refs/heads/main" {
		t.Errorf("HEAD without the blank: git says %s", got)
	}
	if _, err := Read(repo); err == nil || errors.Is(err, ErrNotRepository) {
		t.Errorf("HEAD without the blank: Read = %v; want an error of the metadata", err)
	}

	bare := filepath.Join(base, "bare")
	runGitTest(t, base, "init", "-q", "--bare", bare)
	if got := runGitTest(t, bare, "rev-parse", "--absolute-git-dir"); got != bare {
		t.Errorf("bare repository: git says %s, want %s", got, bare)
	}
	if _, err := Read(bare); !errors.Is(err, ErrNotRepository) {
		t.Errorf("bare repository: Read = %v; want ErrNotRepository", err)
	}
}

func TestCleanLocalEnv(t *testing.T) {
	names, err := LocalEnvVars()
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Fatal("Git returned no local environment names")
	}
	input := []string{"GIT_DIR=/foreign", "GIT_INDEX_FILE=/foreign/index", "PATH=/bin", "NOT_GIT=value"}
	got := Without(input, []string{"GIT_DIR", "GIT_INDEX_FILE"})
	if strings.Join(got, "\n") != "PATH=/bin\nNOT_GIT=value" {
		t.Fatalf("Without = %q", got)
	}
	clean, err := CleanLocalEnv(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range clean {
		if strings.HasPrefix(entry, "GIT_DIR=") || strings.HasPrefix(entry, "GIT_INDEX_FILE=") {
			t.Fatalf("local Git variable survived cleanup: %q", entry)
		}
	}
}

func TestReadNamesTheMissingDirectory(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	_, err := Read(missing)
	if !errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrNotRepository) {
		t.Fatalf("Read of a missing directory = %v, want that it does not exist", err)
	}
	if !strings.HasPrefix(err.Error(), "resolve directory "+missing+": ") {
		t.Errorf("error %q does not name the directory", err)
	}
}
