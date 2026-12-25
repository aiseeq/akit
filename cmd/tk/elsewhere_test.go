package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const lookedIn = "looked in docs/tasks and the archives"

// strayTicket writes a ticket to a folder of a project under home and returns its path.
func strayTicket(t *testing.T, home, dir, name string) string {
	t.Helper()
	path := filepath.Join(home, dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# T\nСтатус: открыт\n\n## Журнал\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMissingTicketNamesWhereItIs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	strayTicket(t, home, "git/here/docs/tasks", "20260101-0000-MED-own.md")
	open := strayTicket(t, home, "work/there/docs/tasks", "20260101-0001-MED-DO-open-one.md")
	archived := strayTicket(t, home, "git/there/docs/tasks-archive", "20260101-0002-MED-old-one.md")
	ownArchived := strayTicket(t, home, "git/here/docs/tasks-archive", "20260101-0003-MED-own-old.md")
	spaceArchived := strayTicket(t, home, "git/docs/tasks-archive", "20260101-0004-MED-space-old.md")
	for _, project := range []string{"a", "b", "c"} {
		strayTicket(t, home, "git/"+project+"/docs/tasks", "20260101-0005-MED-shared-one.md")
	}
	strayTicket(t, home, "git/d/docs/tasks-archive", "20260101-0005-MED-shared-one.md")
	strayTicket(t, home, "git/twice/docs/tasks", "20260101-0006-MED-twin.md")
	strayTicket(t, home, "git/twice/docs/tasks", "20260101-0007-MED-twin.md")
	t.Chdir(filepath.Join(home, "git", "here"))

	for _, tc := range []struct {
		args []string
		want []string
		not  string
	}{
		{[]string{"show", "open-one"}, []string{`task "open-one" not found`, "there is work/there/open-one (" + open + ")"}, "archive"},
		{[]string{"note", "open-one", "text", "--by", "tester"}, []string{"there is work/there/open-one ("}, lookedIn},
		{[]string{"show", "20260101-0001-HIGH-open-one.md"}, []string{"there is work/there/open-one ("}, lookedIn},
		{[]string{"show", "git/there/open-one"}, []string{"not found in ", "there is work/there/open-one ("}, lookedIn},
		{[]string{"show", "old-one"}, []string{"there is git/there/old-one (" + archived + ") in the archive, tk show git/there/old-one reads it"}, lookedIn},
		{[]string{"start", "own-old", "--by", "tester"}, []string{ownArchived, "tk show git/here/own-old reads it"}, lookedIn},
		{[]string{"show", "space-old"}, []string{spaceArchived, "read the file"}, "tk show"},
		{[]string{"show", "shared-one"}, []string{"there are git/a/shared-one, git/b/shared-one, git/c/shared-one", "in the archives, for tk show only: git/d/shared-one"}, home},
		{[]string{"show", "twin"}, []string{"there is git/twice/20260101-0006-MED-twin (", "there is git/twice/20260101-0007-MED-twin ("}, lookedIn},
		{[]string{"show", "absent-one"}, []string{lookedIn}, "there is"},
		{[]string{"set", "own", "--blocks", "open-one", "--by", "tester"}, []string{"there is work/there/open-one ("}, lookedIn},
	} {
		var stdout, stderr bytes.Buffer
		if code := runMain(tc.args, time.Now(), &stdout, &stderr); code == 0 || stdout.Len() != 0 {
			t.Errorf("%q: code %d, stdout %q", tc.args, code, stdout.String())
		}
		for _, want := range tc.want {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("%q: no %q in %q", tc.args, want, stderr.String())
			}
		}
		if strings.Contains(stderr.String(), tc.not) {
			t.Errorf("%q: %q in %q", tc.args, tc.not, stderr.String())
		}
	}

	for _, ref := range []string{"work/there/open-one", "git/there/old-one", "git/d/shared-one", "git/twice/20260101-0007-MED-twin"} {
		var stdout, stderr bytes.Buffer
		if code := runMain([]string{"show", ref}, time.Now(), &stdout, &stderr); code != 0 {
			t.Errorf("the reference %s of a refusal does not open the ticket: %q", ref, stderr.String())
		}
	}
}

// A project outside git and work has no reference, and its own archive is still searched.
func TestMissingTicketOfALooseProjectNamesItsArchive(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	strayTicket(t, home, "loose/docs/tasks", "20260101-0000-MED-own.md")
	archived := strayTicket(t, home, "loose/docs/tasks-archive", "20260101-0001-MED-old-one.md")
	t.Chdir(filepath.Join(home, "loose"))
	var stdout, stderr bytes.Buffer
	if code := runMain([]string{"show", "old-one"}, time.Now(), &stdout, &stderr); code != exitNone || !strings.Contains(stderr.String(), "there is "+archived+" (no reference to it: ") || !strings.Contains(stderr.String(), " in the archive, read the file") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}
}

// A slug the project has twice: a refusal advises only a reference the command takes, and a link holds a slug.
func TestMissingTicketWithARepeatedSlugIsNamedByAWorkingReference(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	strayTicket(t, home, "git/here/docs/tasks", "20260101-0000-MED-own.md")
	strayTicket(t, home, "git/reuse/docs/tasks-archive", "20260101-0030-MED-again.md")
	strayTicket(t, home, "git/reuse/docs/tasks", "20260102-0031-MED-again.md")
	first := strayTicket(t, home, "git/twice/docs/tasks", "20260101-0006-MED-twin.md")
	strayTicket(t, home, "git/twice/docs/tasks", "20260101-0007-MED-twin.md")
	t.Chdir(filepath.Join(home, "git", "here"))
	refusal := func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		runMain(append(args, "--by", "tester"), time.Now(), &stdout, &stderr)
		return stderr.String()
	}
	for _, tc := range []struct {
		args      []string
		want, not string
	}{
		{[]string{"set", "own", "--blocks", "again"}, "there is git/reuse/again (", "git/reuse/20260102"},
		{[]string{"set", "own", "--unblocks", "again"}, "there is git/reuse/again (", "git/reuse/20260102"},
		{[]string{"note", "again", "text"}, "there is git/reuse/again (", "git/reuse/20260102"},
		{[]string{"note", "again", "text"}, "tk show git/reuse/20260101-0030-MED-again reads it", lookedIn},
		{[]string{"set", "own", "--blocks", "twin"}, "there is " + first + " (no reference to it: a link names a ticket by its slug, and ", "there is git/twice"},
		{[]string{"note", "20260101-0006-HIGH-twin.md", "text"}, "there is git/twice/20260101-0006-MED-twin (", "there is git/twice/twin"},
	} {
		got := refusal(tc.args...)
		if !strings.Contains(got, tc.want) || strings.Contains(got, tc.not) {
			t.Errorf("%q: want %q and no %q in %q", tc.args, tc.want, tc.not, got)
		}
	}
	for _, args := range [][]string{
		{"set", "own", "--blocks", "git/reuse/again"},
		{"set", "own", "--unblocks", "git/reuse/again"},
		{"note", "git/reuse/again", "text"},
		{"note", "git/twice/20260101-0006-MED-twin", "text"},
	} {
		var stdout, stderr bytes.Buffer
		if code := runMain(append(args, "--by", "tester"), time.Now(), &stdout, &stderr); code != 0 {
			t.Errorf("%q, a reference of a refusal: code %d, %q", args, code, stderr.String())
		}
	}
}

// One folder that cannot be read is named, and the tickets of the others are still found.
func TestMissingTicketPastAnUnreadableProject(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	strayTicket(t, home, "git/here/docs/tasks", "20260101-0000-MED-own.md")
	strayTicket(t, home, "git/there/docs/tasks", "20260101-0001-MED-open-one.md")
	closed := filepath.Join(home, "git", "closed")
	if err := os.Mkdir(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	t.Chdir(filepath.Join(home, "git", "here"))
	var stdout, stderr bytes.Buffer
	code := runMain([]string{"show", "open-one"}, time.Now(), &stdout, &stderr)
	for _, want := range []string{"there is git/there/open-one (", "not checked: ", closed} {
		if code != exitNone || !strings.Contains(stderr.String(), want) {
			t.Errorf("code %d, no %q in %q", code, want, stderr.String())
		}
	}
	if n := strings.Count(stderr.String(), "not checked"); n != 1 {
		t.Errorf("the folder is named %d times: %q", n, stderr.String())
	}
}
