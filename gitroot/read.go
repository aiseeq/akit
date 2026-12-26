package gitroot

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrDanglingGitfile identifies a worktree whose .git file points to a missing git directory.
var ErrDanglingGitfile = errors.New("worktree git directory does not exist")

// ErrNotRepository means that target is a directory with no .git up to the root, or not a directory at all. Broken Git
// metadata is another error.
var ErrNotRepository = errors.New("not inside a git repository")

// DanglingGitfileError reports the worktree root and unresolved path from its .git file.
type DanglingGitfileError struct {
	Root string
	Path string
}

func (e *DanglingGitfileError) Error() string {
	return fmt.Sprintf("%s: %s: %s", e.Root, e.Path, ErrDanglingGitfile)
}

func (e *DanglingGitfileError) Unwrap() error { return ErrDanglingGitfile }

// Repository holds the Git paths found by reading a directory's .git marker.
type Repository struct {
	Root      string
	GitDir    string
	CommonDir string
	MainRoot  string
}

// Read resolves the repository containing target without running Git.
// Empty .git directories are skipped as Git does. A dangling gitfile returns
// the worktree root and unresolved git directory in DanglingGitfileError.
//
// Read differs from Git in these cases:
//   - a .git directory with files but no HEAD is an error, while Git looks further up;
//   - Root is where .git was found, even if core.worktree names another working tree;
//   - a HEAD without the blank, "ref:refs/...", is an error, while Git takes it;
//   - inside a bare repository or a .git directory there is no .git to find: the
//     answer is that of the directories above, ErrNotRepository without one.
func Read(target string) (Repository, error) {
	abs, err := filepath.Abs(target)
	if err != nil {
		return Repository{}, fmt.Errorf("resolve directory %s: %w", target, err)
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return Repository{}, fmt.Errorf("resolve directory %s: %w", target, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return Repository{}, fmt.Errorf("stat directory %s: %w", abs, err)
	}
	if !info.IsDir() {
		return Repository{}, fmt.Errorf("%s is not a directory: %w", abs, ErrNotRepository)
	}
	for root := abs; ; root = filepath.Dir(root) {
		marker := filepath.Join(root, ".git")
		info, err := os.Stat(marker)
		if errors.Is(err, os.ErrNotExist) {
			// A dangling symbolic link is a broken marker, not a missing one.
			if _, linkErr := os.Lstat(marker); !errors.Is(linkErr, os.ErrNotExist) {
				return Repository{}, fmt.Errorf("inspect git marker %s: %w", marker, err)
			}
		} else if err != nil {
			return Repository{}, fmt.Errorf("inspect git marker %s: %w", marker, err)
		} else if !info.IsDir() {
			return repositoryAt(root, marker, false)
		} else {
			entries, err := os.ReadDir(marker)
			if err != nil {
				return Repository{}, fmt.Errorf("read git marker %s: %w", marker, err)
			}
			if len(entries) != 0 {
				return repositoryAt(root, marker, true)
			}
		}
		parent := filepath.Dir(root)
		if parent == root {
			break
		}
	}
	return Repository{}, fmt.Errorf("%s: %w", abs, ErrNotRepository)
}

func repositoryAt(root, marker string, isDir bool) (Repository, error) {
	gitDir := marker
	if !isDir {
		data, err := os.ReadFile(marker)
		if err != nil {
			return Repository{}, fmt.Errorf("read gitfile %s: %w", marker, err)
		}
		line := strings.TrimRight(string(data), "\r\n")
		if strings.ContainsAny(line, "\r\n") {
			return Repository{}, fmt.Errorf("invalid gitfile %s: expected one line", marker)
		}
		value, ok := strings.CutPrefix(line, "gitdir: ")
		if !ok || value == "" {
			return Repository{}, fmt.Errorf("invalid gitfile %s", marker)
		}
		gitDir = value
		if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Join(root, gitDir)
		}
	}
	gitDir = filepath.Clean(gitDir)
	if resolved, err := filepath.EvalSymlinks(gitDir); err == nil {
		gitDir = resolved
	} else if errors.Is(err, os.ErrNotExist) && !isDir {
		return Repository{}, &DanglingGitfileError{Root: root, Path: gitDir}
	} else {
		return Repository{}, fmt.Errorf("resolve git directory %s: %w", gitDir, err)
	}
	common := gitDir
	data, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err == nil {
		value := strings.TrimRight(string(data), "\r\n")
		if value == "" || strings.ContainsAny(value, "\r\n") {
			return Repository{}, fmt.Errorf("invalid commondir in %s", gitDir)
		}
		common = value
		if !filepath.IsAbs(common) {
			common = filepath.Join(gitDir, common)
		}
		common, err = filepath.EvalSymlinks(common)
		if err != nil {
			return Repository{}, fmt.Errorf("resolve common directory: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Repository{}, fmt.Errorf("read commondir in %s: %w", gitDir, err)
	}
	gitDir = filepath.Clean(gitDir)
	if err := CheckGitDir(gitDir); err != nil {
		return Repository{}, fmt.Errorf("invalid git directory %s: %w", gitDir, err)
	}
	common = filepath.Clean(common)
	if err := checkCommonDir(common); err != nil {
		return Repository{}, fmt.Errorf("invalid common directory %s: %w", common, err)
	}
	return Repository{Root: root, GitDir: gitDir, CommonDir: common, MainRoot: MainFromCommon(common)}, nil
}

// CheckGitDir reports why path cannot be a Git directory: one with a HEAD that names a ref or a commit.
func CheckGitDir(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat: %w", err)
	}
	if !info.IsDir() {
		return errors.New("not a directory")
	}
	head, err := os.ReadFile(filepath.Join(path, "HEAD"))
	if err != nil {
		return fmt.Errorf("read HEAD: %w", err)
	}
	line := strings.TrimSpace(string(head))
	if strings.HasPrefix(line, "ref: refs/") {
		return nil
	}
	if len(line) != 40 && len(line) != 64 {
		return errors.New("invalid HEAD")
	}
	if _, err := hex.DecodeString(line); err != nil {
		return fmt.Errorf("invalid detached HEAD: %w", err)
	}
	return nil
}

// checkCommonDir is CheckGitDir for the directory worktrees share: it also holds the objects and the refs.
func checkCommonDir(path string) error {
	if err := CheckGitDir(path); err != nil {
		return err
	}
	for _, name := range []string{"objects", "refs"} {
		entry, err := os.Stat(filepath.Join(path, name))
		if err != nil {
			return fmt.Errorf("stat %s: %w", name, err)
		}
		if !entry.IsDir() {
			return fmt.Errorf("%s is not a directory", name)
		}
	}
	return nil
}
