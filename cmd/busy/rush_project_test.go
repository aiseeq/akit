package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRushProjectNameInBothSpaces(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, space := range []string{"git", "work"} {
		if err := os.MkdirAll(filepath.Join(home, space, "sample"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := resolveRushProject("sample"); err == nil || !strings.Contains(err.Error(), "matches both") {
		t.Errorf("both: %v", err)
	}
	if _, err := resolveRushProject("missing"); err == nil || !strings.Contains(err.Error(), "not found in") {
		t.Errorf("missing: %v", err)
	}
}
