// Package taskroots finds projects that contain a docs/tasks directory.
package taskroots

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ReadDirFunc reads the direct entries of a directory.
type ReadDirFunc func(string) ([]os.DirEntry, error)

// LstatFunc reads file metadata without following symbolic links.
type LstatFunc func(string) (os.FileInfo, error)

// HasTasksFunc reports whether a project has a docs/tasks directory.
// The caller chooses how filesystem errors are handled.
type HasTasksFunc func(project string) (bool, error)

// Find returns root and its direct child directories that have docs/tasks.
// Candidates whose .git marker is a file are skipped. Read and inspection
// errors are returned to the caller for policy decisions.
func Find(root string, readDir ReadDirFunc, lstat LstatFunc, hasTasks HasTasksFunc) ([]string, error) {
	entries, err := readDir(root)
	if err != nil {
		return nil, fmt.Errorf("read repository directory %q: %w", root, err)
	}
	candidates := []string{root}
	for _, entry := range entries {
		if entry.IsDir() {
			candidates = append(candidates, filepath.Join(root, entry.Name()))
		}
	}

	var projects []string
	for _, project := range candidates {
		gitInfo, err := lstat(filepath.Join(project, ".git"))
		if err == nil && !gitInfo.IsDir() {
			continue
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("check repository marker in %q: %w", project, err)
		}
		has, err := hasTasks(project)
		if err != nil {
			return nil, fmt.Errorf("check task directory in %q: %w", project, err)
		}
		if has {
			projects = append(projects, project)
		}
	}
	return projects, nil
}
