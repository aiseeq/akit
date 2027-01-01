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
	"unicode"
	"unicode/utf8"
)

// RootNames are the names of the folders with tickets of their own that are no project.
var RootNames = []string{"home", "git", "work"}

// The syntax of the names of a ticket, for a regular expression that reads them inside a longer text. They have no groups.
const (
	SlugPattern       = `[a-z0-9]+(?:-[a-z0-9]+)*`
	TrackerKeyPattern = `[A-Z][A-Z0-9_]*-[0-9]+` // of a ticket moved to a tracker, as a command can name it
)

// FileNamePattern is the syntax of the file name of a ticket without .md. Its groups are the date, the time, the priority,
// the difficulty, empty if there is none, and the slug.
const FileNamePattern = `([0-9]{8})-([0-9]{4})-([A-Z]+)-(?:(DO|HUNT|ARCH)-)?(` + SlugPattern + `)`

var slugRE = regexp.MustCompile(`^` + SlugPattern + `$`)
var ticketIDRE = regexp.MustCompile(`^` + FileNamePattern + `(?:\.md)?$`)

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
	return FindProjectIn(home, name)
}

// FindProjectIn gives the folder NAME of home/git or home/work. It is not found when neither or both have it.
func FindProjectIn(home, name string) (string, bool, error) {
	if !ValidProjectName(name) {
		return "", false, nil
	}
	found, err := LookUpProject(home, name)
	return found.Path, found.Path != "", err
}

// ProjectLookup is where the folder of a project was looked for and found.
type ProjectLookup struct {
	Git, Work string // the folders the project could be
	Path      string // the one it is, empty when neither or both are there
	Both      bool
}

// LookUpProject looks for the folder NAME in home/git and home/work.
func LookUpProject(home, name string) (ProjectLookup, error) {
	found := ProjectLookup{Git: filepath.Join(home, "git", name), Work: filepath.Join(home, "work", name)}
	inGit, err := isDir(found.Git)
	if err != nil {
		return found, err
	}
	inWork, err := isDir(found.Work)
	if err != nil {
		return found, err
	}
	var space string
	if space, found.Both = ProjectSpace(inGit, inWork); space != "" {
		found.Path = filepath.Join(home, space, name)
	}
	return found, nil
}

// ProjectSpace chooses between $HOME/git and $HOME/work for a project by whether each has a folder of its name: space is
// git or work, or empty when neither has it, or both do.
func ProjectSpace(inGit, inWork bool) (space string, both bool) {
	switch {
	case inGit && inWork:
		return "", true
	case inGit:
		return "git", false
	case inWork:
		return "work", false
	}
	return "", false
}

// isDir tells whether path is a folder or a link to one.
func isDir(path string) (bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil && info.IsDir(), err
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
	tasks := filepath.Join(project, "docs/tasks")
	archives := FolderArchives(tasks)
	info, err := os.Lstat(tasks)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return archives[0], nil
	}
	return archives[1], nil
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

// Mentions tells whether text has name, a slug or a file name of a ticket, as a whole and not as a part of a longer name:
// fix-time is not in cache-fix-time. An empty name is nowhere.
func Mentions(text, name string) bool {
	if name == "" {
		return false
	}
	for from := 0; ; {
		at := strings.Index(text[from:], name)
		if at < 0 {
			return false
		}
		at += from
		// At an end of the text there is no rune, and what is decoded there is no part of a name.
		before, _ := utf8.DecodeLastRuneInString(text[:at])
		after, _ := utf8.DecodeRuneInString(text[at+len(name):])
		if !nameRune(before) && !nameRune(after) {
			return true
		}
		from = at + 1
	}
}

func nameRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '-' || r == '_'
}

// InTasks tells whether path, absolute or from root, is a file right in the docs/tasks of root: an open ticket of that
// project, and not one of its archive or of a project inside it.
func InTasks(path, root string) bool {
	if path == "" {
		return false
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	return filepath.Dir(filepath.Clean(path)) == filepath.Join(root, "docs", "tasks")
}

// StoreDirs are the folders of a repository where tk keeps its tickets, open and archived, as Git writes their paths.
func StoreDirs() [2]string { return [2]string{"docs/tasks", "docs/tasks-archive"} }

// InStore tells whether path, as Git writes it, is one of StoreDirs or in one: a change there is no change of the code.
func InStore(path string) bool {
	for _, dir := range StoreDirs() {
		if path == dir || strings.HasPrefix(path, dir+"/") {
			return true
		}
	}
	return false
}
