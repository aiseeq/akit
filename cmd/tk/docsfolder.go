package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/aiseeq/akit/v2/ticketref"
)

// newTicketProject is the project whose docs/tasks takes a ticket meant for path:
// a path into the docs folder of a project means that project. Tickets already in
// a queue nested there are named, since the new one does not join them.
func newTicketProject(path string, errout io.Writer) (string, error) {
	var strays []string
	for {
		owner, err := docsFolderOwner(path)
		if err != nil {
			return "", err
		}
		if owner.project == "" {
			resolved, err := normalizedRoot(path)
			if err != nil {
				return "", fmt.Errorf("resolve project %s: %w", path, err)
			}
			if owner, err = docsFolderOwner(resolved); err != nil {
				return "", err
			}
		}
		if owner.project == "" {
			break
		}
		if owner.stray != "" {
			strays = append(strays, owner.stray)
		}
		path = owner.project
	}
	for _, stray := range strays {
		fmt.Fprintf(errout, "tk: %s holds tickets apart from the queue of %s: move them to %s, where the new ticket goes\n", stray, path, filepath.Join(path, "docs/tasks"))
	}
	return path, nil
}

// projectForNew is where tk new --to puts a ticket. A bare name asks for the project
// so named; a path can as well end in the docs folder of one.
func projectForNew(name, target string, errout io.Writer) (string, error) {
	if filepath.Base(name) == filepath.Clean(name) {
		if holds, err := pathExists(filepath.Join(target, "tasks")); err != nil || !holds {
			return target, err
		}
	}
	return newTicketProject(target, errout)
}

// docsOwner: stray is a queue nested in the docs folder that holds tickets.
type docsOwner struct{ project, stray string }

// docsFolderOwner names the folder above path when path is its docs folder, or the
// tasks folder in it, and nothing when path is a project of its own: the root of a
// repository, the home folder, or a folder whose tickets are only in its own docs/tasks.
func docsFolderOwner(path string) (docsOwner, error) {
	parent := filepath.Dir(path)
	queue := filepath.Join(path, "tasks")
	if filepath.Base(path) == "tasks" && filepath.Base(parent) == "docs" {
		queue = path
	} else if filepath.Base(path) != "docs" {
		return docsOwner{}, nil
	}
	if home, err := isHome(path); err != nil || home {
		return docsOwner{}, err
	}
	nested := filepath.Join(path, "docs/tasks")
	hasNested, err := pathExists(nested)
	if err != nil {
		return docsOwner{}, err
	}
	hasQueue, err := pathExists(queue)
	if err != nil {
		return docsOwner{}, err
	}
	if queue != path {
		git, err := pathExists(filepath.Join(path, ".git"))
		if err != nil {
			return docsOwner{}, err
		}
		if git && hasQueue && !hasNested {
			return docsOwner{}, fmt.Errorf("%s is a repository with tasks and without docs/tasks: pass --to %s for that tasks folder, or create %s", path, parent, nested)
		}
		if git || hasNested && !hasQueue {
			return docsOwner{}, nil
		}
	}
	nestedTickets, err := hasTickets(nested)
	if err != nil || !nestedTickets {
		return docsOwner{project: parent}, err
	}
	queueTickets, err := hasTickets(append([]string{queue}, ticketref.FolderArchives(queue)...)...)
	if err != nil || !queueTickets {
		return docsOwner{}, err
	}
	return docsOwner{project: parent, stray: nested}, nil
}

// readsPastNested: a nested queue without tickets would only hide the queue of the project.
func readsPastNested(path string) (bool, error) {
	owner, err := docsFolderOwner(path)
	return owner.project != "" && owner.stray == "", err
}

func isHome(path string) (bool, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return false, fmt.Errorf("determine home directory: %w", err)
	}
	homeInfo, err := os.Stat(home)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect home directory: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", path, err)
	}
	return os.SameFile(homeInfo, info), nil
}

func hasTickets(dirs ...string) (bool, error) {
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("inspect %s: %w", dir, err)
		}
		for _, entry := range entries {
			if _, ok := parseTaskName(entry.Name()); ok && !entry.IsDir() {
				return true, nil
			}
		}
	}
	return false, nil
}

func pathExists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", path, err)
	}
	return true, nil
}
