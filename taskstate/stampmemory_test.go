package taskstate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const memoryStamp = "20261130-1111"

// settledProject has one ticket, and folders that have not changed for an hour.
func settledProject(t *testing.T) (project, ticket string) {
	t.Helper()
	project = t.TempDir()
	for _, dir := range []string{"tasks", "tasks-archive"} {
		if err := os.MkdirAll(filepath.Join(project, "docs", dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ticket = filepath.Join(project, "docs", "tasks", memoryStamp+"-HIGH-HUNT-target.md")
	writeTicket(t, ticket, "в работе")
	settle(t, project)
	return project, ticket
}

func settle(t *testing.T, project string) {
	t.Helper()
	hourAgo := time.Now().Add(-time.Hour)
	for _, dir := range []string{"tasks", "tasks-archive"} {
		if err := os.Chtimes(filepath.Join(project, "docs", dir), hourAgo, hourAgo); err != nil {
			t.Fatal(err)
		}
	}
}

func writeTicket(t *testing.T, path, status string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("# t\n\nСтатус: "+status+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// forbidListing leaves the files of the task folder readable by name; only a listing of it fails.
func forbidListing(t *testing.T, project string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root lists any folder")
	}
	dir := filepath.Join(project, "docs", "tasks")
	if err := os.Chmod(dir, 0o311); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Error(err)
		}
	})
}

func findTarget(t *testing.T, project string) Ticket {
	t.Helper()
	got, err := FindByCreationStamp(project, memoryStamp, "target")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestSecondLookupDoesNotListFoldersAndSeesTheTicketClosed(t *testing.T) {
	project, ticket := settledProject(t)
	if got := findTarget(t, project); got.Status != "в работе" {
		t.Fatalf("status %q", got.Status)
	}
	forbidListing(t, project)
	if got := findTarget(t, project); got.Path != ticket || got.Status != "в работе" {
		t.Fatalf("second lookup: %+v", got)
	}
	writeTicket(t, ticket, "готово")
	if got := findTarget(t, project); got.Status != "готово" {
		t.Fatalf("a closed ticket is seen as %q", got.Status)
	}
}

func TestLookupListsFoldersAgainRightAfterTheirChange(t *testing.T) {
	project, _ := settledProject(t)
	writeTicket(t, filepath.Join(project, "docs", "tasks", "20261201-1010-LOW-DO-other.md"), "открыт")
	findTarget(t, project)
	forbidListing(t, project)
	if _, err := FindByCreationStamp(project, memoryStamp, "target"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("the folder changed within the step of file times, its listing is remembered: %v", err)
	}
}

func TestRememberedTicketRenamedMovedOrDoubledIsFoundAnew(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(project, ticket string) (string, error)
	}{
		{"renamed", func(project, ticket string) (string, error) {
			to := filepath.Join(project, "docs", "tasks", memoryStamp+"-LOW-DO-target.md")
			return to, os.Rename(ticket, to)
		}},
		{"archived", func(project, ticket string) (string, error) {
			to := filepath.Join(project, "docs", "tasks-archive", filepath.Base(ticket))
			return to, os.Rename(ticket, to)
		}},
		{"removed", func(_, ticket string) (string, error) { return "", os.Remove(ticket) }},
		{"doubled", func(project, ticket string) (string, error) {
			body, err := os.ReadFile(ticket)
			if err != nil {
				return "", err
			}
			return "", os.WriteFile(filepath.Join(project, "docs", "tasks-archive", filepath.Base(ticket)), body, 0o644)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project, ticket := settledProject(t)
			findTarget(t, project)
			want, err := tc.change(project, ticket)
			if err != nil {
				t.Fatal(err)
			}
			got, err := FindByCreationStamp(project, memoryStamp, "target")
			if want == "" {
				if err == nil {
					t.Fatalf("found %+v", got)
				}
				return
			}
			if err != nil || got.Path != want {
				t.Fatalf("found %+v, %v; want %s", got, err, want)
			}
		})
	}
}
