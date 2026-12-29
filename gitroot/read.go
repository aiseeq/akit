package gitroot

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrDanglingGitfile identifies a worktree whose .git file points to a missing git directory.
var ErrDanglingGitfile = errors.New("worktree git directory does not exist")

// ErrNotRepository means that target is a directory with no .git up to the root, or not a directory at all. Broken Git
// metadata is another error.
var ErrNotRepository = errors.New("not inside a git repository")

// ErrNotGitDir means that a path is no Git directory: none is there, or its HEAD names neither a ref nor a commit. A
// failure to read it is another error.
var ErrNotGitDir = errors.New("not a git directory")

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
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return fmt.Errorf("%w: %w", ErrNotGitDir, err)
	}
	if err != nil {
		return fmt.Errorf("stat: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: not a directory", ErrNotGitDir)
	}
	_, err = HeadRef(path)
	return err
}

// HeadRef returns the ref that HEAD of the Git directory names, such as refs/heads/main, empty when HEAD is detached.
// It takes what Git takes: a line "ref:" with any blanks after it, or a symbolic link to refs/..., whose file is
// missing when the ref is packed. With the reftable format HEAD names the stub refs/heads/.invalid.
func HeadRef(gitDir string) (string, error) {
	path := filepath.Join(gitDir, "HEAD")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w: %w", ErrNotGitDir, err)
	}
	if err != nil {
		return "", fmt.Errorf("inspect HEAD: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return "", fmt.Errorf("read HEAD: %w", err)
		}
		if !strings.HasPrefix(target, "refs/") {
			return "", fmt.Errorf("%w: HEAD is a link to %s", ErrNotGitDir, target)
		}
		return target, nil
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: HEAD is not a file", ErrNotGitDir)
	}
	head, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read HEAD: %w", err)
	}
	if ref, ok := strings.CutPrefix(string(head), "ref:"); ok {
		if ref = strings.Trim(ref, " \t\r\n"); strings.HasPrefix(ref, "refs/") {
			return ref, nil
		}
		return "", fmt.Errorf("%w: invalid HEAD", ErrNotGitDir)
	}
	// Git reads the hash and nothing after it; a hash of 64 digits begins with 40 as well.
	if len(head) < 40 {
		return "", fmt.Errorf("%w: invalid HEAD", ErrNotGitDir)
	}
	if _, err := hex.Decode(make([]byte, 20), head[:40]); err != nil {
		return "", fmt.Errorf("%w: invalid detached HEAD: %w", ErrNotGitDir, err)
	}
	return "", nil
}

// ParseRevParsePaths splits a multi-path rev-parse response while preserving spaces inside paths.
func ParseRevParsePaths(output string, count int) ([]string, error) {
	output = strings.TrimSuffix(output, "\n")
	paths := strings.Split(output, "\n")
	if len(paths) != count {
		return nil, fmt.Errorf("want %d paths, got %d", count, len(paths))
	}
	for i := range paths {
		if paths[i] == "" {
			return nil, fmt.Errorf("path %d is empty", i+1)
		}
	}
	return paths, nil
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
