package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// The export clears OUT_DIR only when git can bring every file back: a folder that already holds something must be
// the root of its own repository with nothing changed, untracked or ignored in it. Only tracked files are removed,
// then folders left empty; .git is not touched, and nothing new is written over an existing path.

// gitOutput runs git in dir. A hook or a caller may pass on GIT_DIR, GIT_INDEX_FILE and the like, which would make
// git answer about another repository, so no such variable reaches it.
func gitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"--no-optional-locks", "-C", dir}, args...)...)
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "GIT_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	out, err := cmd.Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(exit.Stderr)))
	}
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(out), nil
}

// exportMark is a file every export has: a repository without it holds something else.
const exportMark = "global/CLAUDE.md"

// committedFiles returns the files of OUT_DIR out that git can bring back, none for a missing or an empty folder.
// It refuses a folder that holds anything else and a repository of something other than an export.
func committedFiles(out string) ([]string, error) {
	entries, err := os.ReadDir(out)
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(entries) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("OUT_DIR: %w", err)
	}
	top, err := gitOutput(out, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("OUT_DIR is not empty and not a git repository, give a new folder: %w", err)
	}
	if top = strings.TrimSuffix(top, "\n"); top != out {
		return nil, fmt.Errorf("OUT_DIR is not empty and not the root of its git repository (%s), give a new folder", top)
	}
	// The options override a repository configuration that hides untracked files or submodule changes.
	status, err := gitOutput(out, "status", "--porcelain", "--untracked-files=normal", "--ignored=traditional", "--ignore-submodules=none")
	if err != nil {
		return nil, fmt.Errorf("OUT_DIR: %w", err)
	}
	if status != "" {
		first, _, _ := strings.Cut(status, "\n")
		return nil, fmt.Errorf("OUT_DIR holds what git cannot bring back (git status --ignored: %q), nothing is cleared: export into a new folder and check it there, the repository takes the final export; undo a failed one with git", first)
	}
	listed, err := gitOutput(out, "ls-files", "-v", "-z")
	if err != nil {
		return nil, fmt.Errorf("OUT_DIR: %w", err)
	}
	var files []string
	for line := range strings.SplitSeq(strings.TrimSuffix(listed, "\x00"), "\x00") {
		if line == "" {
			continue
		}
		// Any tag but H is a file whose changes git status does not report (assume-unchanged, skip-worktree).
		tag, name, _ := strings.Cut(line, " ")
		st, err := os.Lstat(filepath.Join(out, name))
		if tag != "H" || err != nil || st.IsDir() {
			return nil, fmt.Errorf("OUT_DIR holds %s, which git does not compare with its commit (submodule, skip-worktree or assume-unchanged), nothing is cleared: give a new folder", name)
		}
		files = append(files, name)
	}
	if len(files) > 0 && !slices.Contains(files, exportMark) {
		return nil, fmt.Errorf("OUT_DIR is a git repository without an earlier export (no %s), nothing is cleared: give a new folder", exportMark)
	}
	return files, nil
}

// clearOut removes files from OUT_DIR out, then every empty folder outside .git: git does not report those, and a
// skill may bring one. A folder that still holds something stops the run.
func clearOut(out string, files []string) error {
	root, err := os.OpenRoot(out)
	if err != nil {
		return fmt.Errorf("clear OUT_DIR: %w", err)
	}
	defer func() { _ = root.Close() }()
	for _, f := range files {
		if err := root.Remove(f); err != nil {
			return fmt.Errorf("clear OUT_DIR: %w", err)
		}
	}
	var dirs []string
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case p == ".git" && d.IsDir():
			return fs.SkipDir
		case p != "." && d.IsDir():
			dirs = append(dirs, p)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("clear OUT_DIR: %w", err)
	}
	for _, d := range slices.Backward(dirs) {
		if err := root.Remove(d); err != nil {
			return fmt.Errorf("clear OUT_DIR: %w", err)
		}
	}
	return nil
}

// checkCase refuses paths of the built export that differ only in case: in an OUT_DIR that ignores case they
// would meet in one path.
func checkCase(stage string) error {
	folded := map[string]string{}
	return filepath.WalkDir(stage, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		key := strings.ToLower(p)
		if other, ok := folded[key]; ok {
			return fmt.Errorf("export paths differ only in case: %s and %s", strings.TrimPrefix(other, stage+"/"), strings.TrimPrefix(p, stage+"/"))
		}
		folded[key] = p
		return nil
	})
}

// replaceExport puts the export built in stage into OUT_DIR out in place of the committed one.
func replaceExport(out, stage string) error {
	if err := checkCase(stage); err != nil {
		return err
	}
	entries, err := os.ReadDir(stage)
	if err != nil {
		return fmt.Errorf("read stage: %w", err)
	}
	files, err := committedFiles(out)
	if err != nil {
		return err
	}
	if err := mkdir(out); err != nil {
		return err
	}
	err = clearOut(out, files)
	for _, e := range entries {
		if err == nil {
			err = copyTree(filepath.Join(stage, e.Name()), filepath.Join(out, e.Name()))
		}
	}
	if err != nil {
		return fmt.Errorf("OUT_DIR is left incomplete, bring it back with git or give a new folder: %w", err)
	}
	return nil
}
