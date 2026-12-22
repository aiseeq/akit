package taskstate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenGlintDebt(t *testing.T) {
	const open, closed = "# T\n\nСтатус: в работе\n", "# T\n\nСтатус: готово\n"
	for name, c := range map[string]struct {
		files map[string]string
		want  string
		fails bool
	}{
		"by slug":        {files: map[string]string{"20261201-1000-LOW-DO-old-glint-debt-1.md": open}, want: "old-glint-debt-1"},
		"no status":      {files: map[string]string{"20261201-1000-LOW-glint-debt.md": "# T\n"}, want: "glint-debt"},
		"russian title":  {files: map[string]string{"20261201-1000-LOW-DO-lint.md": "# Долг GLINT: rest\n\nСтатус: открыт\n"}, want: "lint"},
		"english title":  {files: map[string]string{"20261201-1000-LOW-DO-lint.md": "# Glint Debt\n\nСтатус: ждёт\n"}, want: "lint"},
		"title of other": {files: map[string]string{"20261201-1000-LOW-DO-lint.md": "# glint: new rule\n\nСтатус: открыт\n\n# glint debt\n"}},
		"closed":         {files: map[string]string{"20261201-1000-LOW-DO-glint-debt.md": closed, "20261202-1000-LOW-DO-glint-debt-2.md": "# T\n\nСтатус: отклонён\n"}},
		"first open":     {files: map[string]string{"20261201-1000-LOW-DO-glint-debt.md": closed, "20261203-1000-LOW-DO-glint-debt-3.md": open, "20261202-1000-LOW-DO-glint-debt-2.md": open}, want: "glint-debt-2"},
		"not a ticket":   {files: map[string]string{"glint-debt.md": open, "README.md": "# glint debt\n"}},
		"unknown status": {files: map[string]string{"20261201-1000-LOW-DO-glint-debt.md": "# T\n\nСтатус: странный\n", "20261202-1000-LOW-DO-glint-debt-2.md": open}, want: "glint-debt-2", fails: true},
		"unknown after":  {files: map[string]string{"20261201-1000-LOW-DO-glint-debt.md": open, "20261202-1000-LOW-DO-glint-debt-2.md": "# T\n\nСтатус: странный\n"}, want: "glint-debt", fails: true},
	} {
		dir := t.TempDir()
		for file, text := range c.files {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := OpenGlintDebt(dir); got != c.want || (err != nil) != c.fails {
			t.Errorf("%s: %q, %v; want %q", name, got, err, c.want)
		}
	}
	if got, err := OpenGlintDebt(filepath.Join(t.TempDir(), "absent")); got != "" || err != nil {
		t.Errorf("no folder: %q, %v", got, err)
	}
	dir := t.TempDir()
	if err := os.Symlink("absent", filepath.Join(dir, "20261201-1000-LOW-DO-glint-debt.md")); err != nil {
		t.Fatal(err)
	}
	if got, err := OpenGlintDebt(dir); got != "" || err == nil {
		t.Errorf("an unreadable ticket: %q, %v", got, err)
	}
}
