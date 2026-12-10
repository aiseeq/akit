package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupPolish(t *testing.T, threshold int, journalContents string) (string, string) {
	t.Helper()
	root := t.TempDir()
	config := filepath.Join(root, "config")
	t.Setenv("XDG_CONFIG_HOME", config)
	journal := filepath.Join(root, "synthetic-journal")
	if journalContents != "" {
		if err := os.WriteFile(journal, []byte(journalContents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	settingsDir := filepath.Join(config, "akit")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf("journal=%s\nskip-after=%d\n", journal, threshold)
	if err := os.WriteFile(filepath.Join(settingsDir, "polish"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, journal
}

func runPolishArgs(t *testing.T, args ...string) (error, string) {
	t.Helper()
	oldArgs, oldStdout := os.Args, os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	os.Args = append([]string{"page-shot"}, args...)
	result := run()
	_ = w.Close()
	os.Stdout = oldStdout
	os.Args = oldArgs
	var out bytes.Buffer
	if _, err := io.Copy(&out, r); err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	return result, out.String()
}

func TestPolishWritesRowAndUsesRecentCleanResults(t *testing.T) {
	page := filepath.Join(t.TempDir(), "page.html")
	_, journal := setupPolish(t, 2, "2026-01-01\t"+page+"\t0: старый формат\n")
	err, out := runPolishArgs(t, "--polished", "0", "--by", "synthetic", page)
	if err != nil {
		t.Fatalf("run() = %v", err)
	}
	if !strings.Contains(out, "2 выдач подряд без косяков") || !strings.Contains(out, "можно дать без полировки") {
		t.Fatalf("advice = %q", out)
	}
	data, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	row := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")[1]
	fields := strings.Split(row, "\t")
	if len(fields) != 4 || fields[0] == "" || fields[1] != page || fields[2] != "0" || fields[3] != "synthetic" {
		t.Fatalf("appended row fields = %#v", fields)
	}
}

func TestPolishStoresRelativeFileAsAbsolutePath(t *testing.T) {
	root, journal := setupPolish(t, 2, "")
	rel := filepath.Join("relative-page.html")
	oldDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldDir) })
	if err, _ := runPolishArgs(t, "--polished", "0", "--by", "synthetic", rel); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Split(strings.TrimSuffix(string(data), "\n"), "\t")
	if len(fields) != 4 || fields[1] != filepath.Join(root, rel) {
		t.Fatalf("row = %#v, want absolute page %q", fields, filepath.Join(root, rel))
	}
}

func TestPolishAddsMissingFinalNewline(t *testing.T) {
	page := filepath.Join(t.TempDir(), "page.html")
	_, journal := setupPolish(t, 3, "unrelated incomplete row")
	if err, _ := runPolishArgs(t, "--polished", "1", "--by", "synthetic", page); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("unrelated incomplete row\n")) {
		t.Fatalf("journal did not separate appended row: %q", data)
	}
}

func TestPolishErrorsDoNotChangeJournal(t *testing.T) {
	page := filepath.Join(t.TempDir(), "page.html")
	_, journal := setupPolish(t, 2, "keep this\n")
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"missing by", []string{"--polished", "0", page}},
		{"negative count", []string{"--polished", "-1", "--by", "x", page}},
		{"non integer count", []string{"--polished", "x", "--by", "x", page}},
		{"tab in author", []string{"--polished", "0", "--by", "bad\tname", page}},
		{"newline in author", []string{"--polished", "0", "--by", "bad\nname", page}},
		{"tab in page", []string{"--polished", "0", "--by", "x", "bad\tpage"}},
		{"newline in page", []string{"--polished", "0", "--by", "x", "bad\npage"}},
		{"shoot flag", []string{"--polished", "0", "--by", "x", "--at", "1s", page}},
		{"author without polish", []string{"--by", "x", page}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, err := os.ReadFile(journal)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := runPolishArgs(t, tc.args...)
			if exitCode(got) != 2 {
				t.Fatalf("exitCode(%v) = %d", got, exitCode(got))
			}
			after, err := os.ReadFile(journal)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("journal changed: before %q, after %q", before, after)
			}
		})
	}
}

func TestPolishCountsMalformedMatchingRowsAsFaults(t *testing.T) {
	page := filepath.Join(t.TempDir(), "page.html")
	for _, row := range []string{
		"2026-01-01\t" + page + "\tnot-a-number\n",
		"2026-01-01\t" + page + "\t-1\n",
	} {
		t.Run(strings.TrimSpace(row), func(t *testing.T) {
			setupPolish(t, 2, row)
			_, out := runPolishArgs(t, "--polished", "0", "--by", "synthetic", page)
			if !strings.Contains(out, "полировать и следующую выдачу") {
				t.Fatalf("advice = %q", out)
			}
		})
	}
}

func TestPolishUsesOnlyLatestResultsForThatPage(t *testing.T) {
	page := filepath.Join(t.TempDir(), "page.html")
	other := filepath.Join(t.TempDir(), "other.html")
	old := "2026-01-01\t" + page + "\t4\n" +
		"2026-01-02\t" + page + "\t0\n" +
		"2026-01-02\t" + other + "\t4\n"
	setupPolish(t, 2, old)
	_, out := runPolishArgs(t, "--polished", "0", "--by", "synthetic", page)
	if !strings.Contains(out, "можно дать без полировки") {
		t.Fatalf("advice = %q", out)
	}
}

func TestPolishConfigErrorsNameFileAndKey(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config")
	t.Setenv("XDG_CONFIG_HOME", config)
	page := filepath.Join(root, "page.html")
	if err, _ := runPolishArgs(t, "--polished", "0", "--by", "x", page); exitCode(err) != 2 || !strings.Contains(err.Error(), filepath.Join(config, "akit", "polish")) || !strings.Contains(err.Error(), "journal") {
		t.Fatalf("missing config error = %v", err)
	}
	settings := filepath.Join(config, "akit", "polish")
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte("journal=/synthetic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err, _ := runPolishArgs(t, "--polished", "0", "--by", "x", page); exitCode(err) != 2 || !strings.Contains(err.Error(), "skip-after") {
		t.Fatalf("missing key error = %v", err)
	}
}

func TestPolishConfigRejectsInvalidValues(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config")
	t.Setenv("XDG_CONFIG_HOME", config)
	settings := filepath.Join(config, "akit", "polish")
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	page := filepath.Join(root, "page.html")
	for _, tc := range []struct{ journal, threshold, key string }{
		{"relative/path", "2", "journal"},
		{"/synthetic", "0", "skip-after"},
		{"/synthetic", "invalid", "skip-after"},
	} {
		t.Run(tc.key+tc.threshold, func(t *testing.T) {
			body := "journal=" + tc.journal + "\nskip-after=" + tc.threshold + "\n"
			if err := os.WriteFile(settings, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			err, _ := runPolishArgs(t, "--polished", "0", "--by", "synthetic", page)
			if exitCode(err) != 2 || !strings.Contains(err.Error(), settings) || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("invalid settings error = %v", err)
			}
		})
	}
}

func TestPolishFaultStartsTheCountAnew(t *testing.T) {
	page := filepath.Join(t.TempDir(), "page.html")
	row := "2026-01-01\t" + page + "\t"
	setupPolish(t, 3, row+"0\n"+row+"0\n"+row+"3: a fault\n")
	for _, want := range []string{"полировать и следующую", "полировать и следующую", "можно дать без полировки"} {
		if _, out := runPolishArgs(t, "--polished", "0", "--by", "synthetic", page); !strings.Contains(out, want) {
			t.Errorf("advice = %q, want %q", out, want)
		}
	}
}

func TestPolishJournalInHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	if err := os.MkdirAll(filepath.Join(home, ".config", "akit"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".config", "akit", "polish"), []byte("journal=~/journal\nskip-after=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err, _ := runPolishArgs(t, "--polished", "0", "--by", "synthetic", "page.html"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "journal")); err != nil {
		t.Error(err)
	}
}
