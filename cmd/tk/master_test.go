package main

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A project outside the project spaces has no owner in the table: its work in progress and the dispute over its draft
// still go by the name of its folder.
func TestMasterOfAProjectOutsideTheSpaces(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	project := filepath.Join(home, "data", "deep", "Sample")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	files, err := readFrozenFiles()
	if err != nil {
		t.Fatal(err)
	}
	if owner, err := files.masterName(project); err != nil || owner != "" {
		t.Errorf("owner %q, %v", owner, err)
	}
	if name, err := files.matchedMaster(project); err != nil || name != "sample-master" {
		t.Errorf("matched to %q, %v", name, err)
	}
	if got := projectDeciders(draft{root: project}, io.Discard); !slices.Equal(got, []string{"sample-master"}) {
		t.Errorf("deciders %q", got)
	}
	writeNames(t, home, "no tab\n")
	if got := projectDeciders(draft{root: project}, io.Discard); !slices.Equal(got, []string{"sample-master"}) {
		t.Errorf("deciders with a malformed table %q", got)
	}
}

func TestExecutorProjectOfSeveralFolders(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	path := func(name string) string { return filepath.Join(home, "work", name) }
	for _, dir := range []string{"river", "bay/docs/tasks", "cove/docs/tasks", "bare"} {
		if err := os.MkdirAll(path(dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The folder of the convention comes first, and its docs/tasks is not a folder.
	if err := os.Mkdir(path("river/docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path("river/docs/tasks"), "moved\n")
	writeNames(t, home, "~/work/bay\triver-master\n~/work/cove\triver-master\n~/work/bare\tlone-master\n")
	files, err := readFrozenFiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, executor, current, want string }{
		{"the current root is his", "river-master", path("cove"), path("cove")},
		{"the first with tickets", "river-master", home, path("bay")},
		{"none with tickets", "lone-master", home, path("bare")},
		{"no folder", "stranger", home, ""},
	} {
		got, found, err := files.executorProject(tc.executor, tc.current, io.Discard)
		if err != nil || got != tc.want || found != (tc.want != "") {
			t.Errorf("%s: %q, %v, %v; want %q", tc.name, got, found, err, tc.want)
		}
	}
}
