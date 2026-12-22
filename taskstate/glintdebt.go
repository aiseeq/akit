package taskstate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// OpenGlintDebt finds the open ticket for a project's glint debt in dir, a folder of tk tickets: its slug contains
// glint-debt, or its title names glint and a debt. The first by file name wins; none is an empty slug, a missing folder
// too. Tickets that could not be read are in err, also when another one is found.
func OpenGlintDebt(dir string) (slug string, err error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("ticket folder: %w", err)
	}
	var found string
	var errs []error
	for _, entry := range entries {
		_, slug, err := ParseFilename(entry.Name())
		if err != nil || entry.IsDir() {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			errs = append(errs, fmt.Errorf("ticket: %w", err))
			continue
		}
		if !strings.Contains(slug, "glint-debt") && !titleNamesGlintDebt(string(body)) {
			continue
		}
		status, err := Status(string(body))
		if err != nil {
			errs = append(errs, fmt.Errorf("ticket %s: %w", entry.Name(), err))
			continue
		}
		if found == "" && !ClosedStatus(status) {
			found = slug
		}
	}
	return found, errors.Join(errs...)
}

func titleNamesGlintDebt(body string) bool {
	for line := range strings.SplitSeq(body, "\n") {
		if title, ok := strings.CutPrefix(line, "# "); ok {
			title = strings.ToLower(title)
			return strings.Contains(title, "glint") && (strings.Contains(title, "долг") || strings.Contains(title, "debt"))
		}
	}
	return false
}
