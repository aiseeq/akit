package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTicketActionsAcceptProjectPaths(t *testing.T) {
	forms := []struct {
		ref, project string
	}{
		{"git/path-ticket", "git"},
		{"work/path-ticket", "work"},
		{"alpha/path-ticket", "git/alpha"},
		{"git/alpha/path-ticket", "git/alpha"},
		{"beta/path-ticket", "work/beta"},
		{"work/beta/path-ticket", "work/beta"},
	}
	commands := []struct {
		name string
		args func(string) []string
	}{
		{"show", func(ref string) []string { return []string{"show", ref} }},
		{"note", func(ref string) []string { return []string{"note", ref, "progress", "--by", "actor"} }},
		{"reject", func(ref string) []string { return []string{"reject", ref, "--why", "not needed", "--by", "actor"} }},
	}
	for _, command := range commands {
		for _, form := range forms {
			t.Run(command.name+" "+form.ref, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				current := filepath.Join(home, "work", "current")
				project := filepath.Join(home, filepath.FromSlash(form.project))
				path := duplicateIDTicket(t, project, "path-ticket", "открыт", time.Now().Format("20060102-1504"))
				if err := os.MkdirAll(filepath.Join(current, "docs", "tasks"), 0o755); err != nil {
					t.Fatal(err)
				}
				t.Chdir(current)
				var stdout, stderr bytes.Buffer
				if code := runMain(command.args(form.ref), time.Now(), &stdout, &stderr); code != 0 {
					t.Fatalf("%s = code %d, stdout %q, stderr %q", form.ref, code, stdout.String(), stderr.String())
				}
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if command.name == "show" && !strings.Contains(stdout.String(), "Статус: открыт") {
					t.Fatalf("show output = %q", stdout.String())
				}
				if command.name == "note" && !strings.Contains(string(body), "progress") {
					t.Fatalf("note did not update ticket: %s", body)
				}
				if command.name == "reject" && !strings.Contains(string(body), "Статус: отклонён") {
					t.Fatalf("reject did not update ticket: %s", body)
				}
			})
		}
	}
}

func TestTicketPathRefusalsDoNotWrite(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	current := filepath.Join(home, "work", "current")
	alphaGit := filepath.Join(home, "git", "alpha")
	alphaWork := filepath.Join(home, "work", "alpha")
	for _, root := range []string{current, alphaGit, alphaWork} {
		if err := os.MkdirAll(filepath.Join(root, "docs", "tasks"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitTicket := duplicateIDTicket(t, alphaGit, "path-ticket", "открыт", time.Now().Format("20060102-1504"))
	workTicket := duplicateIDTicket(t, alphaWork, "path-ticket", "открыт", time.Now().Format("20060102-1504"))
	beforeGit, err := os.ReadFile(gitTicket)
	if err != nil {
		t.Fatal(err)
	}
	beforeWork, err := os.ReadFile(workTicket)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(current)
	for _, tc := range []struct{ id, want string }{
		{"missing/path-ticket", "project missing"},
		{"alpha/path-ticket", "project alpha"},
		{"git/missing/path-ticket", filepath.Join(home, "git", "missing")},
		{"git/../path-ticket", "ID is the ticket slug"},
		{"../git/alpha/path-ticket", "ID is the ticket slug"},
		{"git//path-ticket", "ID is the ticket slug"},
		{"/path-ticket", "ID is the ticket slug"},
		{"other/alpha/path-ticket", "ID is the ticket slug"},
		{"git/alpha/not a slug", "ID is the ticket slug"},
	} {
		args := []string{"note", tc.id, "must not write", "--by", "actor"}
		var stdout, stderr bytes.Buffer
		if code := runMain(args, time.Now(), &stdout, &stderr); code != exitUsage || stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("note %q = code %d, stdout %q, stderr %q; want error containing %q", tc.id, code, stdout.String(), stderr.String(), tc.want)
		}
	}
	afterGit, err := os.ReadFile(gitTicket)
	if err != nil || !bytes.Equal(beforeGit, afterGit) {
		t.Fatalf("git ticket changed: read error %v", err)
	}
	afterWork, err := os.ReadFile(workTicket)
	if err != nil || !bytes.Equal(beforeWork, afterWork) {
		t.Fatalf("work ticket changed: read error %v", err)
	}
}

func TestTicketPathTextIsReadWhereTheCallerIs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project, current := filepath.Join(home, "git", "alpha"), filepath.Join(home, "work", "current")
	ticket := duplicateIDTicket(t, project, "path-ticket", "открыт", time.Now().Format("20060102-1504"))
	if err := os.MkdirAll(filepath.Join(current, "docs", "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	for dir, text := range map[string]string{project: "text of the project", current: "text of the caller"} {
		if err := os.WriteFile(filepath.Join(dir, "text.md"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(current)
	var stdout, stderr bytes.Buffer
	if code := runMain([]string{"note", "alpha/path-ticket", "--text", "text.md", "--by", "actor"}, time.Now(), &stdout, &stderr); code != 0 {
		t.Fatalf("code %d, stderr %q", code, stderr.String())
	}
	if body, err := os.ReadFile(ticket); err != nil || !strings.Contains(string(body), "text of the caller") {
		t.Errorf("note took another text: %v\n%s", err, body)
	}
}
