package taskstate

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseFilenameAndStatus(t *testing.T) {
	stamp, slug, err := ParseFilename("20261201-1842-HIGH-ARCH-rush-mode.md")
	if err != nil || stamp != "20261201-1842" || slug != "rush-mode" {
		t.Fatalf("ParseFilename = %q %q %v", stamp, slug, err)
	}
	if _, _, err := ParseFilename("20260230-1842-HIGH-ARCH-rush-mode.md"); !errors.Is(err, ErrInvalidFilename) {
		t.Fatal("invalid date accepted")
	}
	status, err := Status("# task\n\nСтатус: отклонён\n")
	if err != nil || status != "отклонён" || !ClosedStatus(status) {
		t.Fatalf("Status = %q, %v", status, err)
	}
	if _, err := Status("Статус: unknown"); err == nil {
		t.Fatal("unknown status accepted")
	}
}

func TestFindByCreationStampUsesStampAndSavedSlug(t *testing.T) {
	project := t.TempDir()
	dir := filepath.Join(project, "docs", "tasks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	current := "20261201-1842-MED-current.md"
	body := "# renamed\n\nСтатус: в работе\n\n## Журнал\n- 2026-12-01 18:45 переименован — test: 20261201-1842-HIGH-old-slug.md → " + current + "\n"
	if err := os.WriteFile(filepath.Join(dir, current), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	// The same slug on a different creation stamp must never be selected.
	if err := os.WriteFile(filepath.Join(dir, "20261202-0900-HIGH-old-slug.md"), []byte("Статус: открыт\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := FindByCreationStamp(project, "20261201-1842", "old-slug")
	if err != nil || filepath.Base(got.Path) != current || got.Slug != "current" {
		t.Fatalf("FindByCreationStamp = %+v, %v", got, err)
	}
	if _, err := FindByCreationStamp(project, "20261203-0900", "old-slug"); err == nil {
		t.Fatal("missing creation stamp resolved by matching slug")
	}
}

func TestFindWithArchiveUsesTkShowIDForms(t *testing.T) {
	project := t.TempDir()
	dir := filepath.Join(project, "docs", "tasks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	filename := "20261201-1100-HIGH-current.md"
	body := "# current\n\nСтатус: в работе\n\n## Журнал\n- 2026-12-01 11:00 переименован — test: 20261201-1000-MED-old-name.md → " + filename + "\n"
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{
		"current", filename, "20261201-1100-HIGH-current", "20261201-1000-MED-old-name.md", "20261201-1000-MED-old-name",
	} {
		ticket, err := FindWithArchive(project, id)
		if err != nil || ticket.Slug != "current" {
			t.Errorf("FindWithArchive(%q) = %+v, %v", id, ticket, err)
		}
	}
}

func TestFindWithArchiveTreatsArchivedOpenTaskAsClosed(t *testing.T) {
	project := t.TempDir()
	archive := filepath.Join(project, "docs", "tasks-archive")
	if err := os.MkdirAll(archive, 0o755); err != nil {
		t.Fatal(err)
	}
	filename := "20261201-1100-HIGH-archived.md"
	if err := os.WriteFile(filepath.Join(archive, filename), []byte("Статус: в работе\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ticket, err := FindWithArchive(project, "archived")
	if err != nil || !ClosedStatus(ticket.Status) {
		t.Fatalf("archived ticket = %+v, %v; want closed", ticket, err)
	}
}

func TestFindPreservesArchivedTaskStatus(t *testing.T) {
	project := t.TempDir()
	archive := filepath.Join(project, "docs", "tasks-archive")
	if err := os.MkdirAll(archive, 0o755); err != nil {
		t.Fatal(err)
	}
	filename := "20261201-1100-HIGH-archived.md"
	if err := os.WriteFile(filepath.Join(archive, filename), []byte("Статус: в работе\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ticket, err := Find(archive, "archived")
	if err != nil || ticket.Status != "в работе" {
		t.Fatalf("archived ticket = %+v, %v; want its recorded status", ticket, err)
	}
}

func TestFindWithArchiveRejectsBrokenTasksSymlink(t *testing.T) {
	project := t.TempDir()
	docs := filepath.Join(project, "docs")
	if err := os.MkdirAll(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(project, "missing-tasks"), filepath.Join(docs, "tasks")); err != nil {
		t.Fatal(err)
	}
	if _, err := FindWithArchive(project, "ticket"); err == nil || !strings.Contains(err.Error(), "resolve task directory") {
		t.Fatalf("FindWithArchive error = %v; want broken symlink error", err)
	}
}

func TestFindWithArchivePreservesClosedArchivedStatus(t *testing.T) {
	project := t.TempDir()
	archive := filepath.Join(project, "docs", "tasks-archive")
	if err := os.MkdirAll(archive, 0o755); err != nil {
		t.Fatal(err)
	}
	filename := "20261201-1100-HIGH-archived.md"
	if err := os.WriteFile(filepath.Join(archive, filename), []byte("Статус: отклонён\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ticket, err := FindWithArchive(project, "archived")
	if err != nil || ticket.Status != "отклонён" {
		t.Fatalf("archived ticket = %+v, %v; want rejected status preserved", ticket, err)
	}
}

func TestRenameJournalMatchesOnlySourceFilename(t *testing.T) {
	body := "## Журнал\n- 2026-12-01 11:00 переименован — test: 20261201-1000-HIGH-old.md → 20261201-1100-MED-intermediate.md\n"
	if !MatchesID("20261201-1200-MED-current.md", "current", "20261201-1000-HIGH-old.md", historyFilenames(body)) {
		t.Fatal("source rename filename did not match")
	}
	if MatchesID("20261201-1200-MED-current.md", "current", "20261201-1100-MED-intermediate.md", historyFilenames(body)) {
		t.Fatal("rename destination filename matched, want tk main behavior")
	}
}

func TestFindByCreationStampAmongOthersOfTheMinute(t *testing.T) {
	const stamp = "20261201-1842"
	renamed := "Статус: открыт\n\n## Журнал\n- 2026-12-01 19:00 переименован — alice: " + stamp + "-MED-wanted.md → " + stamp + "-MED-second.md\n"
	for name, tc := range map[string]struct {
		files map[string]string // slug → text
		found string
		gone  bool
	}{
		"one other":               {files: map[string]string{"first": ""}, gone: true},
		"two others":              {files: map[string]string{"first": "", "third": ""}, gone: true},
		"found among others":      {files: map[string]string{"first": "", "third": "", "wanted": ""}, found: "wanted"},
		"found by its old name":   {files: map[string]string{"first": "", "second": renamed}, found: "second"},
		"two have it, one before": {files: map[string]string{"wanted": "", "second": renamed}},
	} {
		project := t.TempDir()
		dir := filepath.Join(project, "docs", "tasks")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for slug, text := range tc.files {
			if err := os.WriteFile(filepath.Join(dir, stamp+"-MED-"+slug+".md"), []byte(cmp.Or(text, "Статус: открыт\n")), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := FindByCreationStamp(project, stamp, "wanted")
		if got.Slug != tc.found || (err == nil) != (tc.found != "") || errors.Is(err, os.ErrNotExist) != tc.gone {
			t.Errorf("%s: %q, %v; want %q, not found %v", name, got.Slug, err, tc.found, tc.gone)
		}
	}
}

func TestFilenamePartsTakesADateThatDoesNotExist(t *testing.T) {
	name := "20260230-1200-MED-slug.md"
	parts := FilenameParts(name)
	if want := []string{name, "20260230", "1200", "MED", "", "slug"}; !slices.Equal(parts, want) {
		t.Fatalf("FilenameParts(%q) = %q, want %q", name, parts, want)
	}
	if _, _, err := ParseFilename(name); err == nil {
		t.Fatalf("ParseFilename(%q) takes a date that does not exist", name)
	}
}

func TestStatusReadsOnlyTheHeader(t *testing.T) {
	for body, want := range map[string]string{
		"# T\n\nСтатус: готово\n\n## Журнал\n":                 "готово",
		"# T\r\n\r\nСтатус: готово\r\n\r\n## Журнал\r\n":       "готово",
		"# T\nСтатус:  готово \n":                              "готово",
		"## Описание\nСтатус: готово\n":                        "открыт",
		"# T\n## Описание\nСтатус: выдумано\n":                 "открыт",
		"# T\nСтатус: в работе\n## Описание\nСтатус: готово\n": "в работе",
		"# T\n##\nСтатус: готово\n":                            "готово", // "##" alone is no section title
		"":                                                     "открыт",
	} {
		if got, err := Status(body); err != nil || got != want {
			t.Errorf("Status(%q) = %q, %v; want %q", body, got, err, want)
		}
	}
	if _, err := Status("# T\nСтатус: \n"); err == nil {
		t.Error("an empty status accepted")
	}
}
