package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcriptdb"
)

func TestFreshnessLineUsesFullDateAcrossMidnight(t *testing.T) {
	now := time.Date(2026, 11, 25, 0, 1, 0, 0, time.Local)
	through := time.Date(2026, 11, 24, 23, 59, 0, 0, time.Local)
	got := transcriptdb.FreshnessLine("tl", through, now)
	want := "tl: данные актуальны на 2026-11-24 23:59:00\n"
	if !strings.Contains(got, want) {
		t.Fatalf("freshness line = %q, want date across midnight: %q", got, want)
	}
}

func TestFreshnessNamesUnreadTranscripts(t *testing.T) {
	at := time.Date(2026, 11, 24, 23, 59, 0, 0, time.Local)
	st := transcriptdb.State{DBThrough: at, Unread: []transcriptdb.UnreadFile{}}
	if got, want := st.Freshness("tl", at), transcriptdb.FreshnessLine("tl", at, at); got != want {
		t.Fatalf("all read: %q, want %q", got, want)
	}
	unknown := transcriptdb.State{DBThrough: at}
	if got := unknown.Freshness("tl", at); !strings.Contains(got, "полнота ответа не проверена") {
		t.Fatalf("a loader that has not looked yet: %q", got)
	}
	for _, path := range []string{"/a", "/b"} {
		st.Unread = append(st.Unread, transcriptdb.UnreadFile{Path: path, Error: "denied"})
	}
	want := "tl: ответ может быть неполным, не читаются транскрипты (2), первый: /a: denied; все — в unread файла state.json tlfeed\n"
	if got := st.Freshness("tl", at); !strings.HasSuffix(got, "\n"+want) {
		t.Fatalf("freshness %q, want the line %q", got, want)
	}
}

// The unread list names one transcript; the one that was asked for is named whatever its place, also when the database
// has nothing of it.
func TestUnreadTranscriptAskedForIsNamed(t *testing.T) {
	t.Parallel()
	e, paths, _ := dbCorpus(t)
	raw, err := os.ReadFile(dbStatePath(e.home))
	if err != nil {
		t.Fatal(err)
	}
	var st dbState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	st.Unread = []transcriptdb.UnreadFile{{Path: "/a/first.jsonl", Error: "denied"}, {Path: paths[1], Error: "permission denied"},
		{Path: "/a/aaaabbbb-cccc-4000-8000-0000" + sessionID[:8] + ".jsonl", Error: "denied"}}
	if raw, err = json.Marshal(st); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbStatePath(e.home), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ch := newFakeCH(t, paths, map[string]int{})
	e.serve(t, ch)
	want := "не читается запрошенный транскрипт " + paths[1] + ": permission denied"
	id := strings.TrimSuffix(filepath.Base(paths[1]), ".jsonl")
	for _, arg := range []string{id[:8], id[:8] + ":1", id[:8] + ":1-2", id[:8] + ":1..2", "id:" + id[:8] + ":1,2", paths[1]} {
		if code, _, stderr := runTL(t, e, arg, "--role", "all"); code == exitUsage || !strings.Contains(stderr, want) {
			t.Errorf("%s: %d %q", arg, code, stderr)
		}
	}
	first := strings.TrimSuffix(filepath.Base(paths[0]), ".jsonl")
	if code, _, stderr := runTL(t, e, first[:8], "--role", "all"); code != 0 || strings.Contains(stderr, "запрошенный") {
		t.Errorf("a transcript that reads: %d %q", code, stderr)
	}
	ch.files = ch.files[:1]
	if code, _, stderr := runTL(t, e, id[:8], "--role", "all"); code != exitUsage || !strings.Contains(stderr, want) {
		t.Errorf("not in the database: %d %q", code, stderr)
	}
}
