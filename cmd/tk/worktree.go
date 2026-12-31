package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/aiseeq/akit/v2/gitroot"
)

var errWorktreeAnswer = errors.New("git rev-parse: want toplevel and common dir")

// currentWorktree returns the root and the common Git directory of the working tree the current folder is in, an error
// outside of one. Every command begins with it, so it starts Git only where the files alone do not tell what Git says.
func currentWorktree() (root, common string, err error) {
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_CEILING_DIRECTORIES"} {
		if _, set := os.LookupEnv(name); set {
			return gitWorktree()
		}
	}
	dir, err := filepath.Abs(".")
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		return "", "", fmt.Errorf("current folder: %w", err)
	}
	repo, err := gitroot.Read(dir)
	if errors.Is(err, gitroot.ErrNotRepository) {
		return "", "", err
	}
	if err == nil && !insideGitDir(dir, repo.Root) {
		if ordinary, configErr := ordinaryWorktree(repo.CommonDir); configErr == nil && ordinary {
			return repo.Root, repo.CommonDir, nil
		}
	}
	return gitWorktree() // it also says what is wrong with a broken repository
}

// ordinaryWorktree reports that nothing in the config of the repository can move its working tree or take it away:
// core.worktree, core.bare or extensions.worktreeConfig; Git does not take these from an included file. A mention elsewhere
// only costs a start of Git.
func ordinaryWorktree(common string) (bool, error) {
	data, err := os.ReadFile(filepath.Join(common, "config"))
	if err != nil {
		return false, fmt.Errorf("read the config of the repository: %w", err)
	}
	config := strings.ReplaceAll(strings.ToLower(string(data)), "bare = false", "")
	for _, word := range []string{"bare", "worktree"} {
		if strings.Contains(config, word) {
			return false, nil
		}
	}
	return true, nil
}

// insideGitDir reports that dir may be in a Git directory below root, .git or a bare repository, which is no working tree.
func insideGitDir(dir, root string) bool {
	for ; dir != root && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, "HEAD")); !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

func gitWorktree() (root, common string, err error) {
	out, err := exec.Command("git", "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir").Output()
	if err != nil {
		return "", "", fmt.Errorf("git rev-parse: %w", err)
	}
	lines, err := gitroot.ParseRevParsePaths(string(out), 2)
	if err != nil {
		return "", "", fmt.Errorf("%w, got %q", errWorktreeAnswer, out)
	}
	return lines[0], lines[1], nil
}
