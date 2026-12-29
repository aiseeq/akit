package gitroot

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseRevParsePathsPreservesSpaces(t *testing.T) {
	got, err := ParseRevParsePaths("/home/a b/project\n/home/a b/project/.git\n", 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/home/a b/project", "/home/a b/project/.git"}
	if !slices.Equal(got, want) {
		t.Fatalf("ParseRevParsePaths = %q, want %q", got, want)
	}
	if _, err := ParseRevParsePaths("one\n", 2); err == nil {
		t.Fatal("accepted a response with too few paths")
	}
}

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

// writeHead replaces HEAD of the Git directory with a file or, with a target, with a symbolic link.
func writeHead(t *testing.T, gitDir, content, target string) {
	t.Helper()
	head := filepath.Join(gitDir, "HEAD")
	if err := os.Remove(head); err != nil {
		t.Fatal(err)
	}
	err := os.WriteFile(head, []byte(content), 0o644)
	if target != "" {
		err = errors.Join(os.Remove(head), os.Symlink(target, head))
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestHeadAsGitTakesIt(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "init", "-q", "-b", "main")
	runGitTest(t, repo, "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-q", "--allow-empty", "-m", "one")
	runGitTest(t, repo, "pack-refs", "--all")
	gitDir := filepath.Join(repo, ".git")
	want, err := Read(repo)
	if err != nil {
		t.Fatal(err)
	}
	commit := runGitTest(t, repo, "rev-parse", "HEAD")
	for _, tc := range []struct{ name, content, target, ref string }{
		{"as written by git", "ref: refs/heads/main\n", "", "refs/heads/main"},
		{"no blank", "ref:refs/heads/main\n", "", "refs/heads/main"},
		{"blanks", "ref: \t  refs/heads/main\n", "", "refs/heads/main"},
		{"link to a packed ref", "", "refs/heads/main", "refs/heads/main"},
		{"detached", commit + "\n", "", ""},
	} {
		writeHead(t, gitDir, tc.content, tc.target)
		if got := runGitTest(t, repo, "rev-parse", "HEAD"); got != commit {
			t.Errorf("%s: git reads commit %s, want %s", tc.name, got, commit)
		}
		if ref, err := HeadRef(gitDir); err != nil || ref != tc.ref {
			t.Errorf("%s: HeadRef = %q, %v; want %q", tc.name, ref, err, tc.ref)
		}
		if err := CheckGitDir(gitDir); err != nil {
			t.Errorf("%s: CheckGitDir = %v", tc.name, err)
		}
		if got, err := Read(repo); err != nil || got != want {
			t.Errorf("%s: Read = %+v, %v; want %+v", tc.name, got, err, want)
		}
	}
	for _, tc := range []struct{ name, content, target string }{
		{"text", "garbage\n", ""},
		{"ref outside refs", "ref: heads/main\n", ""},
		{"empty", "", ""},
		{"not hex", strings.Repeat("z", 40), ""},
		{"link outside refs", "", "config"},
		{"dangling link", "", "nothing"},
	} {
		writeHead(t, gitDir, tc.content, tc.target)
		if err := CheckGitDir(gitDir); !errors.Is(err, ErrNotGitDir) {
			t.Errorf("%s: CheckGitDir = %v; want ErrNotGitDir", tc.name, err)
		}
	}
}

// Git itself says which contents of HEAD make a repository.
func TestCheckGitDirAgreesWithGit(t *testing.T) {
	repo := t.TempDir()
	runGitTest(t, repo, "init", "-q", "-b", "main")
	gitDir := filepath.Join(repo, ".git")
	hash := strings.Repeat("0a1B", 10)
	taken := 0
	contents := []string{
		" ref: refs/heads/main\n", "\nref: refs/heads/main\n", "ref:refs/heads/main", "ref:\trefs/heads/main\n", "ref:\r\n refs/heads/main\n",
		"ref:\vrefs/heads/main\n", "ref:\u00a0refs/heads/main\n", "ref: refs/heads/main\nmore\n", "ref: refs/\n", "ref: refs", "ref:", "Ref: refs/heads/main\n",
	}
	for _, digits := range []string{hash, hash + hash[:24], hash[:39], hash[:39] + "g", hash + "g"} {
		contents = append(contents, digits, " "+digits, "\t"+digits, digits+"\n", digits+"\nmore\n", digits+" more", digits+"\tmore", digits+"0")
	}
	for _, content := range contents {
		writeHead(t, gitDir, content, "")
		cmd := exec.Command("git", "rev-parse", "--git-dir")
		cmd.Dir = gitDir
		cmd.Env = append(os.Environ(), "GIT_CEILING_DIRECTORIES="+repo, "LC_ALL=C")
		out, gitErr := cmd.CombinedOutput()
		if gitErr != nil && !strings.Contains(string(out), "not a git repository") {
			t.Fatalf("%q: git: %v: %s", content, gitErr, out)
		}
		if gitErr == nil {
			taken++
		}
		if err := CheckGitDir(gitDir); (err == nil) != (gitErr == nil) || err != nil && !errors.Is(err, ErrNotGitDir) {
			t.Errorf("%q: CheckGitDir = %v, git: %v %s", content, err, gitErr, out)
		}
	}
	if taken == 0 || taken == len(contents) {
		t.Errorf("git takes %d of %d contents", taken, len(contents))
	}
}

func TestUnreadableHeadIsNotAForeignFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, filepath.Join(dir, "missing"), file, filepath.Join(file, "below")} {
		if err := CheckGitDir(path); !errors.Is(err, ErrNotGitDir) {
			t.Errorf("%s: CheckGitDir = %v; want ErrNotGitDir", path, err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	if err := CheckGitDir(dir); !errors.Is(err, os.ErrPermission) || errors.Is(err, ErrNotGitDir) {
		t.Errorf("no right to read HEAD: CheckGitDir = %v", err)
	}
}
