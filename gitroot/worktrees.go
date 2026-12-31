package gitroot

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// Worktree is an entry of git worktree list.
type Worktree struct {
	Path       string
	Head       string // the commit; empty for a bare repository and for a branch without commits
	Branch     string // without refs/heads/; empty when none is checked out
	Bare       bool
	Locked     bool
	LockReason string
	Prunable   bool
}

// ParseWorktrees reads the output of git worktree list --porcelain -z, in the order of Git: the main worktree is the
// first. The output without -z, and one that is cut off, is an error.
func ParseWorktrees(out string) ([]Worktree, error) {
	body, ok := strings.CutSuffix(out, "\x00\x00")
	if !ok {
		return nil, errors.New("git worktree list --porcelain -z: the output does not end with a whole entry")
	}
	var trees []Worktree
	for entry := range strings.SplitSeq(body, "\x00\x00") {
		tree, err := parseWorktree(entry)
		if err != nil {
			return nil, err
		}
		trees = append(trees, tree)
	}
	return trees, nil
}

func parseWorktree(entry string) (Worktree, error) {
	first, attributes, _ := strings.Cut(entry, "\x00")
	path, ok := strings.CutPrefix(first, "worktree ")
	if !ok || path == "" {
		return Worktree{}, fmt.Errorf("unexpected git worktree list entry: %q", entry)
	}
	tree := Worktree{Path: filepath.FromSlash(path)}
	for attribute := range strings.SplitSeq(attributes, "\x00") {
		name, value, _ := strings.Cut(attribute, " ")
		switch name {
		case "HEAD":
			// Git writes zeros for a branch without commits.
			if strings.Trim(value, "0") != "" {
				tree.Head = value
			}
		case "branch":
			tree.Branch = strings.TrimPrefix(value, "refs/heads/")
		case "bare":
			tree.Bare = true
		case "locked":
			tree.Locked, tree.LockReason = true, value
		case "prunable":
			tree.Prunable = true
		}
	}
	return tree, nil
}
