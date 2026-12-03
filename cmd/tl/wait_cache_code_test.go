package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiseeq/akit/internal/buildcode"
)

func setWaitCode(t *testing.T, code string) {
	t.Helper()
	old := buildcode.Wait
	buildcode.Wait = code
	t.Cleanup(func() { buildcode.Wait = old })
}

func TestWaitCacheCodeSeparatesEntries(t *testing.T) {
	e := fakeHome(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir := filepath.Join(os.Getenv("XDG_CACHE_HOME"), "akit", "tl-wait")
	spec := []struct {
		command string
		delay   int
		bg      bool
		output  bool
	}{{"tk done one", 1, false, true}, {"tk done two", 2, false, true}, {"tk done three", 3, false, true}}
	path := writeWaitTranscript(t, e, "code.jsonl", claudeWaitRows(spec))
	read := func(code string) string {
		t.Helper()
		setWaitCode(t, code)
		exit, out, errOut := runTL(t, e, "--wait", "tk done", "--q", "50", path)
		if exit != 0 || out != "2000\n" {
			t.Fatalf("code %q = (%d, %q, %q)", code, exit, out, errOut)
		}
		return errOut
	}
	const miss = "read without cache"
	noCode := func() {
		t.Helper()
		if errOut := read(""); strings.Count(errOut, errNoBuildCode.Error()) != 1 || strings.Contains(errOut, miss) {
			t.Fatalf("no code: %q", errOut)
		}
	}
	noCode()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("a build without a code wrote the cache: %v", err)
	}
	for i, step := range []struct {
		code string
		miss bool
	}{{"one", true}, {"one", false}, {"two", true}, {"two", false}, {"one", true}} {
		if errOut := read(step.code); strings.Contains(errOut, miss) != step.miss || strings.Contains(errOut, "unavailable") {
			t.Fatalf("step %d, code %q: %q, want miss %v", i, step.code, errOut, step.miss)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries: %v %v", entries, err)
	}
	// Запись под чужой код с теми же размером и временем не читается и сборкой без кода.
	entry := filepath.Join(dir, entries[0].Name())
	before, err := os.ReadFile(entry)
	if err != nil {
		t.Fatal(err)
	}
	noCode()
	if after, err := os.ReadFile(entry); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("a build without a code rewrote the entry: %v", err)
	}
}
