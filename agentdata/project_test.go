package agentdata

import (
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestProjectNameAndTicketRoots(t *testing.T) {
	home := t.TempDir()
	for _, tc := range []struct {
		root    string
		project string
	}{
		{root: home, project: "lead"},
		{root: filepath.Join(home, "git"), project: "git-admin"},
		{root: filepath.Join(home, "work"), project: "work-admin"},
		{root: filepath.Join(home, "git", "p"), project: "p"},
		{root: filepath.Join(home, "work", "p"), project: "p"},
	} {
		got, err := ProjectName(home, tc.root)
		if err != nil || got != tc.project {
			t.Errorf("ProjectName(%q): got %q, %v; want %q", tc.root, got, err, tc.project)
		}
	}

	for _, rel := range []string{"git/a/b", "work/a/b/c", "git/lead", "work/git-admin", "git/work-admin", "docs", "other/p", ".."} {
		if got, err := ProjectName(home, filepath.Join(home, rel)); err == nil {
			t.Errorf("ProjectName(%q) = %q, want an error: its tickets would not be found by this name", rel, got)
		}
	}

	for _, tc := range []struct {
		project string
		root    string
	}{
		{project: "lead", root: filepath.Join(home, "docs", "tasks")},
		{project: "git-admin", root: filepath.Join(home, "git", "docs", "tasks")},
		{project: "work-admin", root: filepath.Join(home, "work", "docs", "tasks")},
	} {
		roots := TicketRoots(home, tc.project)
		if !reflect.DeepEqual(roots, []string{tc.root}) {
			t.Errorf("TicketRoots(%q): got %#v; want [%q]", tc.project, roots, tc.root)
		}
	}

	got := TicketRoots(home, "p")
	want := []string{
		filepath.Join(home, "git", "p", "docs", "tasks"),
		filepath.Join(home, "work", "p", "docs", "tasks"),
		filepath.Join(home, "git", "tasks", "p"),
		filepath.Join(home, "work", "tasks", "p"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("TicketRoots(%q): got %#v; want %#v", "p", got, want)
	}
}

func TestTicketWriteDir(t *testing.T) {
	home := t.TempDir()
	for _, tc := range []struct {
		root    string
		project string
	}{
		{root: home, project: "lead"},
		{root: filepath.Join(home, "git"), project: "git-admin"},
		{root: filepath.Join(home, "work"), project: "work-admin"},
		{root: filepath.Join(home, "git", "project-a"), project: "project-a"},
		{root: filepath.Join(home, "work", "project-b"), project: "project-b"},
	} {
		got, err := TicketWriteDir(home, tc.root, "task-slug")
		want := filepath.Join(home, "agent-data", "ticket", tc.project, "task-slug")
		if err != nil || got != want {
			t.Errorf("TicketWriteDir(%q): got %q, %v; want %q", tc.root, got, err, want)
		}
	}

	for _, slug := range []string{"", ".", "..", "../escape", `a\\b`, "a/b"} {
		if got, err := TicketWriteDir(home, filepath.Join(home, "git", "p"), slug); err == nil || got != "" {
			t.Errorf("unsafe slug %q accepted as %q (%v)", slug, got, err)
		}
	}
}

// Whatever root gets a name, the tickets of that name are searched in this root.
func TestTicketRootsFindEveryNamedRoot(t *testing.T) {
	home := t.TempDir()
	for rel, named := range map[string]bool{".": true, "git": true, "work": true, "git/p": true, "work/p": true, "git/tasks": true,
		"git/a/b": false, "git/lead": false, "work/lead": false} {
		root := filepath.Join(home, rel)
		name, err := ProjectName(home, root)
		if (err == nil) != named {
			t.Errorf("%s is named %q, %v; named %t expected", rel, name, err, named)
		}
		if err != nil {
			t.Logf("%s has no name: %v", rel, err)
			continue
		}
		if want := filepath.Join(root, "docs", "tasks"); !slices.Contains(TicketRoots(home, name), want) {
			t.Errorf("%s is named %q, but its tickets in %s are not searched", rel, name, want)
		}
	}
}
