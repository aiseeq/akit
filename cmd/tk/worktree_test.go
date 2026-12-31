package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/aiseeq/akit/v2/gitroot"
)

// What the files tell is what Git says, in every layout of a repository. The name of the test is in the paths, so it has
// none of the words the config is searched for.
func TestProjectRootIsWhatGitSays(t *testing.T) {
	base := t.TempDir()
	git := func(dir string, args ...string) {
		t.Helper()
		args = append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "protocol.file.allow=always"}, args...)
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	at := func(parts ...string) string { return filepath.Join(append([]string{base}, parts...)...) }
	mkdir := func(dir string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	repo := func(name string) string {
		t.Helper()
		mkdir(at(name, "a", "b"))
		git(at(name), "init", "-q", "-b", "main")
		git(at(name), "commit", "-q", "--allow-empty", "-m", "init")
		return at(name)
	}
	plain := repo("plain")
	git(plain, "worktree", "add", "-q", at("linked"), "-b", "feature")
	if err := os.Symlink(at("plain", "a"), at("link")); err != nil {
		t.Fatal(err)
	}
	mkdir(at("plain", "empty", ".git"))
	bare := repo("bare") // the folder of the worktrees of a bare repository in .git
	git(bare, "worktree", "add", "-q", at("bare", "tree"), "-b", "feature")
	git(bare, "config", "core.bare", "true")
	moved := repo("moved")
	git(moved, "config", "core.worktree", at("moved", "a"))
	super := repo("super")
	git(super, "submodule", "add", "-q", plain, "sub")
	perTree := repo("per-tree")
	git(perTree, "config", "extensions.worktreeConfig", "true")
	git(perTree, "config", "--worktree", "core.worktree", at("per-tree", "a"))
	included := repo("included")
	if err := os.WriteFile(at("included.config"), []byte("[core]\n\tworktree = "+at("included", "a")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(included, "config", "include.path", at("included.config"))
	broken := at("broken")
	mkdir(broken)
	if err := os.WriteFile(filepath.Join(broken, ".git"), []byte("gitdir: "+at("nowhere")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mkdir(at("outside"))
	git(plain, "init", "-q", "--bare", "a/store.git")
	if err := os.Symlink(at("plain", "a", "store.git", "refs"), at("plain", "refs")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ dir, name, value string }{
		{dir: plain}, {dir: at("plain", "a", "b")}, {dir: at("link")}, {dir: at("linked")}, {dir: at("plain", ".git")}, {dir: at("plain", ".git", "refs")}, {dir: at("plain", "a", "store.git", "refs")}, {dir: at("plain", "refs")}, {dir: at("plain", "empty")},
		{dir: bare}, {dir: at("bare", "a")}, {dir: at("bare", "tree")}, {dir: moved}, {dir: at("moved", "a", "b")}, {dir: super}, {dir: at("super", "sub")},
		{dir: perTree}, {dir: at("per-tree", "a")}, {dir: included}, {dir: at("included", "a")}, {dir: broken}, {dir: at("outside")},
		{at("outside"), "GIT_DIR", at("plain", ".git")}, {at("plain", "a"), "GIT_WORK_TREE", at("plain", "a")},
		{at("plain", "a", "b"), "GIT_CEILING_DIRECTORIES", at("plain", "a")}, {at("linked"), "GIT_COMMON_DIR", at("bare", ".git")},
	} {
		t.Run(c.dir[len(base)+1:]+" "+c.name, func(t *testing.T) {
			t.Chdir(c.dir)
			if c.name != "" {
				t.Setenv(c.name, c.value)
			}
			wantRoot, wantCommon, wantErr := gitWorktree()
			root, common, err := currentWorktree()
			if root != wantRoot || common != wantCommon || (err == nil) != (wantErr == nil) {
				t.Errorf("%q, %q, %v; git says %q, %q, %v", root, common, err, wantRoot, wantCommon, wantErr)
			}
		})
	}
}

// An ordinary repository is read without Git: there is none to start here.
func TestProjectRootStartsNoGit(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	t.Chdir(dir)
	t.Setenv("PATH", "")
	if root, _, err := currentWorktree(); err != nil || filepath.Base(root) != filepath.Base(dir) {
		t.Errorf("root %q, %v; want %q", root, err, dir)
	}
	t.Chdir(t.TempDir())
	if _, _, err := currentWorktree(); !errors.Is(err, gitroot.ErrNotRepository) {
		t.Errorf("outside of a repository: %v", err)
	}
}
