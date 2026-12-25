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
// project is the one the command works in.
func elsewhereHint(project, ref string) string { return ticketHint(project, ref, false) }

// linkHint is elsewhereHint for --blocks and --unblocks, which name a ticket by its slug alone.
func linkHint(project, ref string) string { return ticketHint(project, ref, true) }

func ticketHint(own, ref string, bySlug bool) string {
	id := filepath.Base(ref)
	projects, problems := ticketProjects(own)
	var open, archived []namedTicket
	for _, project := range projects {
		found, err := ticketFiles(project, id)
		if err != nil {
			problems = append(problems, err)
		}
		for _, t := range found {
			t.ref, t.noRef = t.address(project, bySlug)
			if t.archived {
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

// namedTicket is a ticket with the name asked for. shared: the project finds another ticket under the same slug. noRef
// tells why no reference names it: ref is empty then.
type namedTicket struct {
	path, slug, ref  string
	archived, shared bool
	noRef            error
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

// ticketProjects are the folders a ticket reference can name, and own, the project of the command.
func ticketProjects(own string) ([]string, []error) {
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
		found, err := taskroots.Find(base, os.ReadDir, lstatMarker, func(string) (bool, error) { return true, nil })
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			problems = append(problems, err)
		}
		projects = append(projects, found...)
	}
	if own != "" && !slices.Contains(projects, own) {
		projects = append(projects, own)
	}
	return projects, problems
}

// lstatMarker keeps a folder that cannot be read among the projects: ticketFiles names it, and the others are not lost
// with it, as taskroots.Find gives none after an error.
func lstatMarker(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, os.ErrNotExist
	}
	return info, nil
}

// ticketFiles are the tickets of a project, archived ones last, that id names now or named before a change of priority.
func ticketFiles(project, id string) ([]namedTicket, error) {
	archive, err := ticketref.ArchiveDir(project)
	if err != nil {
		return nil, err
	}
	asked := taskstate.FilenameParts(strings.TrimSuffix(id, ".md") + ".md")
	var tickets []namedTicket
	slugs := map[string]int{}
	for _, dir := range []string{filepath.Join(project, "docs/tasks"), archive} {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return tickets, err
		}
		for _, entry := range entries {
			name, ok := parseTaskName(entry.Name())
			if !ok || entry.IsDir() {
				continue
			}
			slugs[name.slug]++
			renamed := asked != nil && asked[1] == name.date && asked[2] == name.clock && asked[5] == name.slug
			if renamed || taskstate.MatchesID(entry.Name(), name.slug, id, nil) {
				tickets = append(tickets, namedTicket{path: filepath.Join(dir, entry.Name()), slug: name.slug, archived: dir == archive})
			}
		}
		for i := range tickets { // an open ticket is found before the archived ones, so those do not count for it
			if t := &tickets[i]; t.archived == (dir == archive) {
				t.shared = slugs[t.slug] > 1
			}
		}
	}
	return tickets, nil
}

// address is the reference to a ticket of another project: by the slug, or by the name of the file when the slug would
// find another ticket too. A link holds a slug, so for bySlug such a ticket has no reference.
func (t namedTicket) address(project string, bySlug bool) (string, error) {
	id := t.slug
	if t.shared {
		if bySlug {
			return "", fmt.Errorf("a link names a ticket by its slug, and %s has several %s", project, t.slug)
		}
		id = strings.TrimSuffix(filepath.Base(t.path), ".md")
	}
	resolved, err := normalizedRoot(project)
	if err != nil {
		return "", err
	}
	return fullTicketRef(resolved, id)
}
