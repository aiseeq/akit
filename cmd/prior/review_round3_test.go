package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReviewR3DirectoryReplacingInstructionEvicted(t *testing.T) {
	t.Setenv("AKIT_PRIOR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	home := t.TempDir()
	path := filepath.Join(home, "AGENTS.md")
	write(t, path, "needle\n")
	var notes []string
	readInstructionDocs([]instructionFile{{path: path}}, home, query{}, &notes)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	readInstructionDocs(nil, home, query{}, &notes)
	if _, ok := loadInstructionCache().Files[path]; ok {
		t.Fatal("replaced instruction retained")
	}
}
