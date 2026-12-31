// Package gitroot resolves the main Git checkout from repository paths.
package gitroot

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// MainFromCommon returns the parent of a common directory named .git.
// It returns an empty string for other common directory names.
func MainFromCommon(common string) string {
	if filepath.Base(common) != ".git" {
		return ""
	}
	return filepath.Dir(common)
}

// ErrBareRepository means that the first worktree is a bare repository.
var ErrBareRepository = errors.New("first worktree entry is bare")

// ErrNoMainCheckout means that Git does not know the main checkout: its common directory is apart from it, and
// core.worktree is not set.
var ErrNoMainCheckout = errors.New("the main checkout is not configured")

// ProjectPath is the folder of the repository with the common directory common, told without Git: the parent of .git, or
// common itself under another name.
func ProjectPath(common string) string {
	return cmp.Or(MainFromCommon(common), common)
}

// MainWorktreePath is MainWorktree, or ProjectPath where there is no main checkout to name: a bare repository and
// ErrNoMainCheckout.
func MainWorktreePath(root, gitDir, commonDir string, git func(...string) (string, error)) (string, error) {
	main, err := MainWorktree(root, gitDir, commonDir, git)
	if errors.Is(err, ErrBareRepository) || errors.Is(err, ErrNoMainCheckout) {
		return ProjectPath(commonDir), nil
	}
	return main, err
}

// MainWorktree resolves the first checkout listed by Git. root, gitDir and
// commonDir are absolute paths from the current repository. git runs Git in
// that repository and returns standard output.
func MainWorktree(root, gitDir, commonDir string, git func(...string) (string, error)) (string, error) {
	out, err := git("worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", fmt.Errorf("listing worktrees: %w", err)
	}
	trees, err := ParseWorktrees(out)
	if err != nil {
		return "", err
	}
	if trees[0].Bare {
		return "", ErrBareRepository
	}
	worktree := trees[0].Path
	if filepath.Clean(worktree) == filepath.Clean(commonDir) {
		if filepath.Clean(gitDir) == filepath.Clean(commonDir) {
			return root, nil
		}
		configured, err := git("config", "--path", "--default", "", "--get", "core.worktree")
		if err != nil {
			return "", fmt.Errorf("reading core.worktree: %w", err)
		}
		if strings.TrimSpace(configured) == "" {
			return "", fmt.Errorf("git worktree list reports the common directory %s and %w", commonDir, ErrNoMainCheckout)
		}
		configured = filepath.FromSlash(strings.TrimSpace(configured))
		if !filepath.IsAbs(configured) {
			configured = filepath.Join(commonDir, configured)
		}
		return filepath.Clean(configured), nil
	}
	return worktree, nil
}
