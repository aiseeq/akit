// Package ticketref reads references to tk tickets and finds the project they name, whatever the current folder is.
//
// A reference is PROJECT/ID, git/PROJECT/ID or work/PROJECT/ID, where the projects are folders in $HOME/git and
// $HOME/work. home/ID, git/ID and work/ID name the tickets of $HOME, $HOME/git and $HOME/work themselves.
package ticketref

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// RootNames are the names of the folders with tickets of their own that are no project.
var RootNames = []string{"home", "git", "work"}

var slugRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
var ticketIDRE = regexp.MustCompile(`^[0-9]{8}-[0-9]{4}-[A-Z]+-(?:(?:DO|HUNT|ARCH)-)?[a-z0-9]+(?:-[a-z0-9]+)*(?:\.md)?$`)

// NoProjectError tells that a reference names no project, or more than one.
type NoProjectError struct{ msg string }

func (e *NoProjectError) Error() string { return e.msg }

// ValidSlug tells whether slug can be the slug of a ticket.
func ValidSlug(slug string) bool { return slugRE.MatchString(slug) }

// ValidID tells whether id can name a ticket of a project: a slug, or a file name with or without .md.
func ValidID(id string) bool { return ValidSlug(id) || ticketIDRE.MatchString(id) }

// Valid tells whether ref is an ID, or one after a project: git, work, NAME, git/NAME or work/NAME.
func Valid(ref string) bool {
	parts := strings.Split(ref, "/")
	known := len(parts) < 3 || len(parts) == 3 && (parts[0] == "git" || parts[0] == "work")
	return known && fs.ValidPath(ref) && ValidID(parts[len(parts)-1])
}

// Resolve gives the folder of the project that ref names, a Valid reference with a project, and the ticket's ID. The
// folder of git/NAME/ID and work/NAME/ID is not looked at. A project that is not there is a *NoProjectError.
func Resolve(ref string) (project, id string, err error) {
	name, id := filepath.Dir(ref), filepath.Base(ref)
	if strings.Contains(name, "/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", "", fmt.Errorf("home directory: %w", err)
		}
		return filepath.Join(home, name), id, nil
	}
	if slices.Contains(RootNames, name) {
		project, err = RootFolder(name)
		return project, id, err
	}
	project, ok, err := FindProject(name)
	if err == nil && !ok {
		err = &NoProjectError{fmt.Sprintf("project %s: want one under git or work", name)}
	}
	return project, id, err
}

// FindProject gives the folder NAME of $HOME/git or $HOME/work. It is not found when neither or both have it.
func FindProject(name string) (string, bool, error) {
	if !ValidProjectName(name) {
		return "", false, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false, fmt.Errorf("resolve project %s: %w", name, err)
	}
	gitPath, workPath := filepath.Join(home, "git", name), filepath.Join(home, "work", name)
	gitInfo, gitErr := os.Stat(gitPath)
	if gitErr != nil && !errors.Is(gitErr, os.ErrNotExist) {
		return "", false, gitErr
	}
	workInfo, workErr := os.Stat(workPath)
	if workErr != nil && !errors.Is(workErr, os.ErrNotExist) {
		return "", false, workErr
	}
	gitOK := gitErr == nil && gitInfo.IsDir()
	workOK := workErr == nil && workInfo.IsDir()
	if gitOK == workOK {
		return "", false, nil
	}
	if gitOK {
		return gitPath, true, nil
	}
	return workPath, true, nil
}

// ValidProjectName tells whether name is short enough for a folder.
func ValidProjectName(name string) bool { return len(name) <= 255 }

// RootFolder is the one folder with tickets that a name of RootNames stands for: the root, unless a project of that
// name has tickets too. None and several are a *NoProjectError.
func RootFolder(name string) (string, error) {
	found, err := RootFolders(name)
	if err != nil {
		return "", err
	}
	switch len(found) {
	case 0:
		return "", &NoProjectError{RootPath("~", name) + " has neither docs/tasks nor an archive"}
	case 1:
		return found[0], nil
	}
	return "", &NoProjectError{fmt.Sprintf("ticket reference %q is ambiguous among %s", name, strings.Join(found, ", "))}
}

// RootFolders are the folders with tickets a name of RootNames may stand for.
func RootFolders(name string) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("determine ticket reference root: %w", err)
	}
	var found []string
	for _, path := range []string{RootPath(home, name), filepath.Join(home, "git", name), filepath.Join(home, "work", name)} {
		ok, err := hasTaskStore(path)
		if err != nil {
			return nil, fmt.Errorf("inspect tickets of %s: %w", path, err)
		}
		if ok {
			found = append(found, path)
		}
	}
	return found, nil
}

// RootPath is the folder of a name of RootNames under home.
func RootPath(home, name string) string {
	if name == "home" {
		return home
	}
	return filepath.Join(home, name)
}

func hasTaskStore(project string) (bool, error) {
	tasks, err := os.Stat(filepath.Join(project, "docs", "tasks"))
	if err == nil && tasks.IsDir() {
		return true, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	archive, err := ArchiveDir(project)
	if err != nil {
		return false, err
	}
	info, err := os.Stat(archive)
	if err == nil {
		return info.IsDir(), nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// ArchiveDir is where tk archive moves the closed tickets of a project. A docs/tasks symlink leads to a store of its
// own, and the archive is inside it (docs/tasks/archive): beside the link it would land in the project, past the store.
func ArchiveDir(project string) (string, error) {
	info, err := os.Lstat(filepath.Join(project, "docs/tasks"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return filepath.Join(project, "docs/tasks", "archive"), nil
	}
	return filepath.Join(project, "docs/tasks-archive"), nil
}

// ArchiveDirs lists every place where the archive of a project may be, the current one (ArchiveDir) first: a reader of
// history needs both, since docs/tasks may have become a symlink, or stopped being one, after tickets were archived.
func ArchiveDirs(project string) ([]string, error) {
	current, err := ArchiveDir(project)
	if err != nil {
		return nil, err
	}
	dirs := FolderArchives(filepath.Join(project, "docs/tasks"))
	if dirs[0] != current {
		slices.Reverse(dirs)
	}
	return dirs, nil
}

// FolderArchives lists where the archive of a folder of tickets may be: inside it and beside it.
func FolderArchives(tasks string) []string {
	return []string{filepath.Join(tasks, "archive"), filepath.Clean(tasks) + "-archive"}
}
