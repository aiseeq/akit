package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A tool installed a second ago has to be found: the cards are reconciled at every search.
func TestCardsAreSyncedAtEverySearch(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(dir, "cache"))
	inventory, runs := filepath.Join(dir, "inventory"), filepath.Join(dir, "runs")
	write(t, inventory, "#!/bin/sh\necho >> '"+runs+"'\n")
	if err := os.Chmod(inventory, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, runs, "")
	for range 2 {
		if note := syncCards(inventory); note != "" {
			t.Fatalf("a clean reconcile says %q", note)
		}
	}
	info, err := os.Stat(runs)
	if err != nil || info.Size() != 2 {
		t.Fatalf("two searches in a row: %v, %v, want two reconciles", info, err)
	}
	if note := syncCards(filepath.Join(dir, "missing")); !strings.Contains(note, "сверка") {
		t.Fatalf("no program: %q", note)
	}
}
