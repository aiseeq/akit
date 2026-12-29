package transcript

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// CodexRootsFile is the file that names the Codex session folders outside worker tasks: one folder per line, a
// glob allowed in any segment, "~/" for the home, '#' starting a comment. It sits under the home of the
// transcripts, so a loader with its own --home and tl in a shell read the same list.
func CodexRootsFile(home string) string {
	return filepath.Join(home, ".config", "akit", "codex-roots")
}

// DefaultCodexRoots are the folders used when CodexRootsFile does not exist: where the Codex CLI keeps its sessions.
func DefaultCodexRoots(home string) []string {
	return []string{filepath.Join(home, ".codex", "sessions")}
}

// CodexRoots lists the Codex session folders outside worker tasks: those of CodexRootsFile, or DefaultCodexRoots
// when there is no such file. A line that is not an absolute path or a valid glob is skipped and named in the error;
// the valid lines are returned with it.
func CodexRoots(home string) ([]string, error) {
	path := CodexRootsFile(home)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return DefaultCodexRoots(home), nil
	}
	if err != nil {
		return nil, fmt.Errorf("codex roots: %w", err)
	}
	var roots []string
	var bad []string
	s := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; s.Scan(); n++ {
		line, _, _ := strings.Cut(s.Text(), "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "~/"); ok {
			line = filepath.Join(home, rest)
		}
		if !filepath.IsAbs(line) {
			bad = append(bad, fmt.Sprintf("line %d %q: not an absolute path", n, line))
			continue
		}
		if _, err := filepath.Match(line, ""); err != nil {
			bad = append(bad, fmt.Sprintf("line %d %q: %v", n, line, err))
			continue
		}
		roots = append(roots, filepath.Clean(line))
	}
	if err := s.Err(); err != nil {
		return roots, fmt.Errorf("codex roots %s: %w", path, err)
	}
	if len(bad) > 0 {
		return roots, fmt.Errorf("codex roots %s: lines skipped: %s", path, strings.Join(bad, "; "))
	}
	return roots, nil
}

// CodexFolders are the existing folders the loader reads Codex rollouts from: those of worker tasks (WorkerSessions) and
// of CodexRoots, with the globs expanded. What could not be read, a line of the file or a folder on the way, is in the
// error; the other folders are returned with it.
func CodexFolders(home string) ([]string, error) {
	roots, err := CodexRoots(home)
	errs := []error{err}
	var folders []string
	for _, root := range append([]string{WorkerSessions(home)}, roots...) {
		found, err := expandFolders(root)
		errs = append(errs, err)
		folders = append(folders, found...)
	}
	slices.Sort(folders)
	return slices.Compact(folders), errors.Join(errs...)
}

// expandFolders is filepath.Glob for folders that does not pass over a folder it cannot read.
func expandFolders(pattern string) ([]string, error) {
	folders, unread, err := expandFoldersWithErrors(pattern)
	var errs []error
	for _, folder := range slices.Sorted(maps.Keys(unread)) {
		errs = append(errs, fmt.Errorf("codex folders %s: %w", pattern, unread[folder]))
	}
	return folders, errors.Join(append(errs, err)...)
}

func expandFoldersWithErrors(pattern string) ([]string, map[string]error, error) {
	base := CodexRootBase(pattern)
	folders := []string{base}
	unread := map[string]error{}
	for segment := range strings.SplitSeq(strings.TrimPrefix(filepath.Clean(pattern)[len(base):], "/"), "/") {
		if segment == "" {
			continue
		}
		var next []string
		for _, folder := range folders {
			entries, err := os.ReadDir(folder)
			if err != nil && !absent(err) {
				unread[folder] = err
			}
			for _, entry := range entries {
				ok, err := filepath.Match(segment, entry.Name())
				if err != nil {
					return nil, unread, fmt.Errorf("codex folders %s: %w", pattern, err)
				}
				if ok {
					next = append(next, filepath.Join(folder, entry.Name()))
				}
			}
		}
		folders = next
	}
	return slices.DeleteFunc(folders, func(folder string) bool {
		is, err := readableFolder(folder)
		if err != nil {
			unread[folder] = err
		}
		return !is
	}), unread, nil
}

// ExpandPattern lists the paths matching a file pattern without skipping folders that cannot be read.
func ExpandPattern(pattern string) ([]string, map[string]error, error) {
	folders, unread, err := expandFoldersWithErrors(filepath.Dir(pattern))
	if err != nil {
		return nil, unread, err
	}
	var paths []string
	name := filepath.Base(pattern)
	for _, folder := range folders {
		entries, readErr := os.ReadDir(folder)
		if readErr != nil {
			if !absent(readErr) {
				unread[folder] = readErr
			}
			continue
		}
		for _, entry := range entries {
			ok, matchErr := filepath.Match(name, entry.Name())
			if matchErr != nil {
				return nil, unread, fmt.Errorf("list %s: %w", pattern, matchErr)
			}
			if ok {
				paths = append(paths, filepath.Join(folder, entry.Name()))
			}
		}
	}
	return paths, unread, nil
}

// readableFolder: path is a folder; an error when there is something that cannot be listed and entered.
func readableFolder(path string) (bool, error) {
	info, err := os.Stat(path)
	if absent(err) || err == nil && !info.IsDir() {
		return false, nil
	}
	if err == nil {
		err = syscall.Access(path, 5) // R_OK | X_OK
	}
	if err != nil {
		return false, fmt.Errorf("open %s: %w", path, err)
	}
	return true, nil
}

// absent: there is no such folder, or a file stands in its place.
func absent(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) }

// CodexRolloutPattern is the glob of the rollouts under a Codex session folder: Codex files them by day.
func CodexRolloutPattern(root string) string {
	return filepath.Join(root, "*", "*", "*", "rollout-*.jsonl")
}

// CodexRootBase is the part of a session folder glob before its first pattern character: the folder that exists
// whatever the glob matches, where a watcher looks for new matches.
func CodexRootBase(root string) string {
	sep := string(filepath.Separator)
	segs := strings.Split(filepath.Clean(root), sep)
	for i, s := range segs {
		if strings.ContainsAny(s, `*?[\`) {
			if base := strings.Join(segs[:i], sep); base != "" {
				return base
			}
			return sep
		}
	}
	return filepath.Clean(root)
}

// CodexRootSources lists the rollouts under the given session folders (CodexRoots) modified since, chosen as
// AllSourcesWindow chooses: a project matches the path or the cwd of the session.
func CodexRootSources(roots []string, since, until time.Time, project string) ([]Source, error) {
	var paths []string
	for _, root := range roots {
		more, err := filepath.Glob(CodexRolloutPattern(root))
		if err != nil {
			return nil, fmt.Errorf("list codex rollouts %s: %w", root, err)
		}
		paths = append(paths, more...)
	}
	return SelectSources(paths, since, until, project)
}

// UnderCodexRoot reports whether path is a rollout under one of the session folders.
func UnderCodexRoot(roots []string, path string) bool {
	for _, root := range roots {
		if m, err := filepath.Match(CodexRolloutPattern(root), path); err == nil && m {
			return true
		}
	}
	return false
}
