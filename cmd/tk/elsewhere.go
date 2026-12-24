package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aiseeq/akit/v2/taskroots"
	"github.com/aiseeq/akit/v2/taskstate"
	"github.com/aiseeq/akit/v2/ticketref"
)

// maxNamedFiles is how many tickets of one name the refusal gives with their files; of more, a slug handed out to many
// projects, it gives the references alone.
const maxNamedFiles = 3

// elsewhereHint ends the refusal of a ticket that is not where the command looked: every ticket with that name, the
// archives too, with its file and the reference that reaches it, or where it has looked. Only names of files are read.
func elsewhereHint(ref string) string {
	id := filepath.Base(ref)
	projects, problems := ticketProjects()
	var open, archived []namedTicket
	for _, project := range projects {
		found, err := ticketFiles(project, id)
		if err != nil {
			problems = append(problems, err)
		}
		for _, path := range found {
			t := namedTicket{path: path}
			t.ref, t.noRef = ticketAddress(project, path, len(found) > 1)
			if isArchivedTask(path) {
				archived = append(archived, t)
			} else {
				open = append(open, t)
			}
		}
	}
	var hint strings.Builder
	switch {
	case len(open)+len(archived) == 0:
		hint.WriteString("; looked in docs/tasks and the archives of this project, ~, ~/git, ~/work and every project in ~/git and ~/work")
	case len(open)+len(archived) <= maxNamedFiles:
		for _, t := range open {
			hint.WriteString("; there is " + t.named())
		}
		for _, t := range archived {
			hint.WriteString("; there is " + t.named() + " in the archive" + t.readBy())
		}
	default:
		if len(open) > 0 {
			hint.WriteString("; there are " + strings.Join(references(open), ", "))
		}
		if len(archived) > 0 {
			hint.WriteString("; in the archives, for tk show only: " + strings.Join(references(archived), ", "))
		}
	}
	for _, err := range problems {
		fmt.Fprintf(&hint, "; not checked: %v", err)
	}
	return hint.String()
}

// namedTicket is a ticket with the name asked for. noRef tells why no reference names it: ref is empty then.
type namedTicket struct {
	path, ref string
	noRef     error
}

func (t namedTicket) named() string {
	if t.noRef != nil {
		return fmt.Sprintf("%s (no reference to it: %v)", t.path, t.noRef)
	}
	return t.ref + " (" + t.path + ")"
}

// readBy is the command that reads an archived ticket: tk show takes one after git/PROJECT or work/PROJECT, and not
// after home, git or work alone.
func (t namedTicket) readBy() string {
	if strings.Count(t.ref, "/") < 2 {
		return ", read the file"
	}
	return ", tk show " + t.ref + " reads it"
}

func references(tickets []namedTicket) []string {
	refs := make([]string, len(tickets))
	for i, t := range tickets {
		refs[i] = cmp.Or(t.ref, t.path)
	}
	return refs
}

// ticketProjects are the folders a ticket reference can name, and the project of the current folder.
func ticketProjects() ([]string, []error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, []error{err}
	}
	var problems []error
	projects := []string{home}
	for _, name := range ticketref.RootNames {
		base := ticketref.RootPath(home, name)
		if base == home {
			continue
		}
		found, err := taskroots.Find(base, os.ReadDir, os.Lstat, func(string) (bool, error) { return true, nil })
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			problems = append(problems, err)
		}
		projects = append(projects, found...)
	}
	root, _, main, found, err := resolveTaskBase()
	if err != nil {
		return projects, append(problems, err)
	}
	if main != "" {
		root = main
	}
	if found && !slices.Contains(projects, root) {
		projects = append(projects, root)
	}
	return projects, problems
}

// ticketFiles are the tickets of a project, archived ones last, that id names now or named before a change of priority.
func ticketFiles(project, id string) ([]string, error) {
	archive, err := ticketref.ArchiveDir(project)
	if err != nil {
		return nil, err
	}
	asked := taskstate.FilenameParts(strings.TrimSuffix(id, ".md") + ".md")
	var files []string
	for _, dir := range []string{filepath.Join(project, "docs/tasks"), archive} {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return files, err
		}
		for _, entry := range entries {
			name, ok := parseTaskName(entry.Name())
			if !ok || entry.IsDir() {
				continue
			}
			renamed := asked != nil && asked[1] == name.date && asked[2] == name.clock && asked[5] == name.slug
			if renamed || taskstate.MatchesID(entry.Name(), name.slug, id, nil) {
				files = append(files, filepath.Join(dir, entry.Name()))
			}
		}
	}
	return files, nil
}

// ticketAddress is the reference every command takes for a ticket of another project: by the slug, or by the name of
// the file when the project has several tickets with that slug.
func ticketAddress(project, path string, several bool) (string, error) {
	id := strings.TrimSuffix(filepath.Base(path), ".md")
	if name, ok := parseTaskName(filepath.Base(path)); ok && !several {
		id = name.slug
	}
	resolved, err := normalizedRoot(project)
	if err != nil {
		return "", err
	}
	return fullTicketRef(resolved, id)
}
