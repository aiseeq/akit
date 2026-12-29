package ticketref

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestArchiveDirsListsTheCurrentPlaceFirst(t *testing.T) {
	project, store := t.TempDir(), t.TempDir()
	inside, beside := filepath.Join(project, "docs/tasks/archive"), filepath.Join(project, "docs/tasks-archive")
	check := func(want ...string) {
		t.Helper()
		got, err := ArchiveDirs(project)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("ArchiveDirs = %q, %v, want %q", got, err, want)
		}
		if current, err := ArchiveDir(project); err != nil || current != want[0] {
			t.Fatalf("ArchiveDir = %q, %v, want %q", current, err, want[0])
		}
	}
	check(beside, inside)
	if err := os.MkdirAll(filepath.Join(project, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(store, filepath.Join(project, "docs/tasks")); err != nil {
		t.Fatal(err)
	}
	check(inside, beside)
	if got := FolderArchives("/srv/tickets/demo/"); !slices.Equal(got, []string{"/srv/tickets/demo/archive", "/srv/tickets/demo-archive"}) {
		t.Fatalf("FolderArchives = %q", got)
	}
}
