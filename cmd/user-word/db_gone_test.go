package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// What the files gave before the transcripts left the disk the database gives after, by every form.
func TestTranscriptGoneFromDisk(t *testing.T) {
	const day = "2026-10-31"
	stamp := func(s string) string { return day + "T" + s + "Z" }
	old := time.Now().UTC().AddDate(0, 0, -120)
	oldStamp := func(d time.Duration) string {
		return time.Date(old.Year(), old.Month(), old.Day(), 10, 0, 0, 0, time.UTC).Add(d).Format(time.RFC3339)
	}
	talk := []string{agent(stamp("09:59:00"), "Какой кэш?"), human(stamp("10:00:00"), "оставь кэш сборки"), agent(stamp("10:01:00"), "Оставлю")}
	for _, tc := range []struct {
		name   string
		lines  []string
		adjust func(c *fakeCorpus, p string)
	}{
		{name: "whole events", lines: talk},
		{name: "events not loaded", lines: talk, adjust: func(c *fakeCorpus, p string) { c.evLines[p] = 0 }},
		{name: "malformed line", lines: append(slices.Clone(talk), `{"broken кэш сборки`)},
		{name: "past the event retention", lines: []string{agent(oldStamp(0), "Какой кэш?"), human(oldStamp(time.Minute), "оставь кэш сборки")},
			adjust: func(c *fakeCorpus, _ string) {
				c.events = slices.DeleteFunc(c.events, func(e fakeEvent) bool { return e.role == "agent" })
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() { activeWordDB = nil }()
			e := testEnv(t)
			p := writeTranscript(t, e.home, "-home-x-proj", "gone-session", tc.lines...)
			other := writeTranscript(t, e.home, "-home-x-proj", "other", agent(stamp("08:00:00"), "о другом"))
			later := writeTranscript(t, e.home, "-home-x-aaa", "stays", human(stamp("10:30:00"), "и ещё раз кэш сборки"))
			dir := t.TempDir()
			brief := writeBrief(t, dir, "Кэш (пользователь 31.10: «кэш сборки»), ссылка `user-word "+p+" 'оставь кэш'`, короткая `user-word "+
				strings.Replace(p, "gone-session", "gone…", 1)+" 'оставь кэш'`.\n")
			link := writeBrief(t, t.TempDir(), "Ссылка `user-word "+strings.Replace(p, "gone-session", "gone…", 1)+" 'оставь кэш'`.\n")
			forms := [][]string{
				{"--search", "кэш сборки"},
				{"--search", "оставь кэш", "--project", "/home/x/proj"},
				{"--search", "кэш сборки", "--project", "aaa"},
				{"--search", "оставь кэш", "--since", day},
				{"--search", "оставь кэш", "--since", "2026-11-01"},
				{"--brief", brief, "--until", "2026-11-30 11:00"},
				{"--brief", link, "--until", "2026-11-30 11:00"},
				{p, "кэш сборки"},
				{p, "нет такого"},
			}
			type answer struct {
				code        int
				out, stderr string
			}
			ask := func(args []string) answer {
				code, out, stderr := runUW(t, e, args...)
				return answer{code, out, withoutFreshness(stderr)}
			}
			t.Setenv("TL_BACKEND", "files")
			var want []answer
			for _, args := range forms {
				want = append(want, ask(args))
			}
			if !strings.Contains(want[0].out, p) || !strings.Contains(want[0].out, later) {
				t.Fatalf("the files do not give both lines: %+v", want[0])
			}
			t.Setenv("TL_BACKEND", "")
			fakeCorpusDBAdjust(t, e, func(c *fakeCorpus) {
				if tc.adjust != nil {
					tc.adjust(c, p)
				}
			})
			for _, path := range []string{p, other} {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			for i, args := range forms {
				if got := ask(args); got != want[i] {
					t.Errorf("%q\nafter:  %+v\nbefore: %+v", args, got, want[i])
				}
			}
		})
	}
}

// A line repeated in two transcripts is found in the one on disk.
func TestTranscriptGoneFromDiskRepeatedLine(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	line := human("2026-10-31T10:00:00Z", "оставь кэш сборки")
	gone := writeTranscript(t, e.home, "-home-x-proj", "a-gone", line)
	stays := writeTranscript(t, e.home, "-home-x-proj", "z-stays", line)
	fakeCorpusDB(t, e)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := runUW(t, e, "--search", "кэш сборки"); code != 0 || !strings.Contains(out, stays) || strings.Contains(out, gone) {
		t.Errorf("code %d\n%s%s", code, out, stderr)
	}
}

// A transcript in a folder that cannot be read is not gone: as by the files.
func TestTranscriptFolderUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any folder")
	}
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	p := writeTranscript(t, e.home, "-home-x-proj", "hidden", human("2026-10-31T10:00:00Z", "оставь кэш сборки"))
	brief := writeBrief(t, t.TempDir(), "Кэш (пользователь 31.10: «оставь кэш сборки»), `user-word "+p+" 'кэш'`.\n")
	fakeCorpusDB(t, e)
	dir := filepath.Dir(p)
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	for _, args := range [][]string{{"--search", "кэш сборки"}, {p, "кэш сборки"}, {"--brief", brief, "--until", "2026-10-31 11:00"}} {
		code, out, stderr := runUW(t, e, args...)
		t.Setenv("TL_BACKEND", "files")
		codeFiles, outFiles, stderrFiles := runUW(t, e, args...)
		t.Setenv("TL_BACKEND", "")
		if code != codeFiles || out != outFiles || withoutFreshness(stderr) != stderrFiles {
			t.Errorf("%q\nfiles:    %d %q %q\ndatabase: %d %q %q", args, codeFiles, outFiles, stderrFiles, code, out, stderr)
		}
	}
}

// Of the transcripts gone from disk whose events are whole raw lines are read only for the one a brief quotes.
func TestTranscriptGoneFromDiskReadsEvents(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	for i := range 5 {
		writeTranscript(t, e.home, "-home-x-proj", fmt.Sprintf("gone-%d", i), human("2026-10-31T10:00:00Z", "другая реплика"))
	}
	writeTranscript(t, e.home, "-home-x-proj", "gone-hit", human("2026-10-31T10:00:00Z", "оставь кэш сборки"))
	brief := writeBrief(t, t.TempDir(), "Кэш (пользователь 31.10: «оставь кэш сборки»).\n")
	queries := fakeCorpusDBAdjust(t, e, nil)
	if err := os.RemoveAll(filepath.Join(e.home, ".claude", "projects")); err != nil {
		t.Fatal(err)
	}
	for i, args := range [][]string{{"--search", "оставь кэш"}, {"--brief", brief, "--until", "2026-10-31 11:00"}} {
		clear(queries)
		if code, out, stderr := runUW(t, e, args...); code != 0 {
			t.Errorf("%q: code %d\n%s%s", args, code, out, stderr)
		}
		if n := queries["user-word:raw"]; n > i {
			t.Errorf("%q: %d transcripts read line by line: %v", args, n, queries)
		}
	}
}

// A transcript neither on disk nor in the database, and a database that does not answer: as by the files.
func TestTranscriptGoneEverywhere(t *testing.T) {
	defer func() { activeWordDB = nil }()
	e := testEnv(t)
	healthyLoader(t, e.home, time.Now())
	p := writeTranscript(t, e.home, "-home-x-proj", "gone", human("2026-10-31T10:00:00Z", "оставь кэш сборки"))
	brief := writeBrief(t, t.TempDir(), "Кэш (пользователь 31.10: «оставь кэш сборки»), `user-word "+strings.Replace(p, "gone", "go…", 1)+" 'кэш'`.\n")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	forms := [][]string{{"--search", "кэш сборки"}, {p, "кэш сборки"}, {"--brief", brief, "--until", "2026-10-31 11:00"}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "synthetic unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	for _, backend := range []string{"no answer", "no transcript"} {
		for _, args := range forms {
			t.Setenv("TL_BACKEND", "files")
			code, out, stderr := runUW(t, e, args...)
			t.Setenv("TL_BACKEND", "")
			if backend == "no answer" {
				t.Setenv("TL_CLICKHOUSE_URL", server.URL)
			} else {
				fakeCorpusDB(t, e)
			}
			codeDB, outDB, stderrDB := runUW(t, e, args...)
			if codeDB != code || outDB != out || !strings.HasSuffix(stderrDB, stderr) {
				t.Errorf("%s %q\nfiles:    %d %q %q\ndatabase: %d %q %q", backend, args, code, out, stderr, codeDB, outDB, stderrDB)
			}
		}
	}
}
