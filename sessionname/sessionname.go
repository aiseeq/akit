// Package sessionname maps project folders and their owning sessions.
// Folder-derived names are lowercase because the launcher names sessions that way;
// session names compare case-insensitively. A malformed table row is an error of the
// whole table: guessing another name could admit the wrong session. Outside the two
// project spaces, and deeper than right beneath them, an unmapped folder has no owner.
// Both listed and symlink-resolved paths match: some callers resolve project roots.
package sessionname

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// File is the session names table relative to the home directory.
var File = filepath.Join(".config", "cl", "names.tsv")

// Space names a project space relative to home.
type Space struct{ Directory, Name string }

// Spaces lists the named project spaces.
var Spaces = []Space{{"git", "git-admin"}, {"work", "work-admin"}, {".", "lead"}}

// Expand expands a home-relative path and cleans it.
func Expand(dir, home string) string {
	if dir == "~" {
		return filepath.Clean(home)
	}
	if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return filepath.Clean(dir)
}

// ReadTable reads the names table; a missing file is empty.
func ReadTable(path, home string) (map[string]string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read session names %s: %w", path, err)
	}
	defer f.Close()
	return Parse(f, path, home)
}

// Parse reads a tab-separated names table.
func Parse(r io.Reader, path, home string) (map[string]string, error) {
	table := map[string]string{}
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		dir, name, ok := strings.Cut(line, "\t")
		dir, name = Expand(strings.TrimSpace(dir), home), strings.TrimSpace(name)
		if !ok || name == "" || !filepath.IsAbs(dir) {
			return nil, fmt.Errorf("%s:%d: expected a folder, absolute or in ~/, and a name separated by a tab", path, n)
		}
		table[dir] = name
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read session names %s: %w", path, err)
	}
	return table, nil
}

func resolved(path string) string {
	p, err := filepath.EvalSymlinks(path)
	if err != nil { //nolint:silent-error-handling // Missing paths still match their cleaned spelling.
		return filepath.Clean(path)
	}
	return filepath.Clean(p)
}

// For returns the owning session, or an empty string when no owner is known.
func For(cwd, home string, table map[string]string) string {
	cwd = filepath.Clean(cwd)
	if name, ok := table[cwd]; ok {
		return name
	}
	target := resolved(cwd)
	for _, key := range slices.Sorted(maps.Keys(table)) { // sorted: several listed aliases may resolve to one folder
		if resolved(key) == target {
			return table[key]
		}
	}
	for _, s := range Spaces {
		if target == resolved(filepath.Join(home, s.Directory)) {
			return s.Name
		}
	}
	for _, path := range []string{cwd, target} {
		for _, s := range Spaces {
			if s.Directory != "." && resolved(filepath.Dir(path)) == resolved(filepath.Join(home, s.Directory)) {
				return Folder(filepath.Base(path))
			}
		}
	}
	return ""
}

// Admin returns the session of the project space that path is in, at any depth, or an empty string outside git and work.
// It compares the spelling of the paths and resolves no links.
func Admin(path, home string) string {
	for _, s := range Spaces {
		rel, err := filepath.Rel(filepath.Join(home, s.Directory), filepath.Clean(path))
		if s.Directory != "." && err == nil && filepath.IsLocal(rel) {
			return s.Name
		}
	}
	return ""
}

// Folder returns the launcher's conventional name for a project folder.
func Folder(name string) string { return strings.ToLower(name) + "-master" }

// ErrAmbiguous reports more than one conventional project folder.
var ErrAmbiguous = errors.New("ambiguous session project")

// Dirs returns existing folders owned by name, with a conventional folder first.
func Dirs(name, home string, table map[string]string) ([]string, error) {
	var conventional, mapped []string
	seen := map[string]bool{}
	add := func(p string, list *[]string) {
		info, err := os.Stat(p)
		if err != nil || !info.IsDir() || !strings.EqualFold(For(p, home, table), name) {
			return
		}
		key := resolved(p)
		if !seen[key] {
			seen[key] = true
			*list = append(*list, p)
		}
	}
	for _, root := range []string{"git", "work"} {
		entries, err := os.ReadDir(filepath.Join(home, root))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read project space %s: %w", root, err)
		}
		for _, entry := range entries {
			p := filepath.Join(home, root, entry.Name())
			if strings.EqualFold(Folder(entry.Name()), name) {
				add(p, &conventional)
			}
		}
	}
	if len(conventional) > 1 {
		return nil, fmt.Errorf("%w: %s and %s", ErrAmbiguous, conventional[0], conventional[1])
	}
	for _, p := range slices.Sorted(maps.Keys(table)) {
		add(p, &mapped)
	}
	for _, s := range Spaces {
		add(filepath.Join(home, s.Directory), &mapped)
	}
	return append(conventional, mapped...), nil
}

// Primary returns the conventional folder if present, otherwise a listed folder.
func Primary(name, home string, table map[string]string) (string, error) {
	dirs, err := Dirs(name, home, table)
	if err != nil || len(dirs) == 0 {
		return "", err
	}
	return dirs[0], nil
}
