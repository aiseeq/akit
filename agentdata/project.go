// Package agentdata maps project roots to agent-data ticket names and search roots.
package agentdata

import (
	"fmt"
	"path/filepath"
	"strings"
)

type projectSpace struct {
	directory string
	name      string
}

// projectSpaces defines the named project spaces beneath a home directory.
var projectSpaces = []projectSpace{
	{directory: "git", name: "git-admin"},
	{directory: "work", name: "work-admin"},
	{directory: ".", name: "lead"},
}

// ProjectName returns the ticket project name for a main project root.
func ProjectName(home, root string) (string, error) {
	home, err := filepath.Abs(home)
	if err != nil {
		return "", fmt.Errorf("home directory: %w", err)
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("project root: %w", err)
	}
	for _, space := range projectSpaces {
		base := home
		if space.directory != "." {
			base = filepath.Join(home, space.directory)
		}
		if root == base {
			return space.name, nil
		}
		rel, relErr := filepath.Rel(base, root)
		if relErr == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			if space.directory == "." {
				continue
			}
			project := filepath.Base(rel)
			if component(project) {
				return project, nil
			}
		}
	}
	return "", fmt.Errorf("invalid project root %q", root)
}

// TicketRoots returns the ticket directories searched for a project name.
func TicketRoots(home, project string) []string {
	for _, space := range projectSpaces {
		if project != space.name {
			continue
		}
		base := home
		if space.directory != "." {
			base = filepath.Join(home, space.directory)
		}
		return []string{filepath.Join(base, "docs", "tasks")}
	}
	return []string{
		filepath.Join(home, "git", project, "docs", "tasks"),
		filepath.Join(home, "work", project, "docs", "tasks"),
		filepath.Join(home, "git", "tasks", project),
		filepath.Join(home, "work", "tasks", project),
	}
}

// TicketWriteDir returns the agent-data path for a project root and ticket slug.
func TicketWriteDir(home, root, slug string) (string, error) {
	if !component(slug) {
		return "", fmt.Errorf("invalid ticket slug %q", slug)
	}
	project, err := ProjectName(home, root)
	if err != nil {
		return "", err
	}
	home, err = filepath.Abs(home)
	if err != nil {
		return "", fmt.Errorf("home directory: %w", err)
	}
	return filepath.Join(home, "agent-data", "ticket", project, slug), nil
}

func component(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\\`) && filepath.Base(s) == s
}
