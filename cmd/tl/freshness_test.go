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
	t.Parallel()
	now := time.Date(2026, 11, 25, 0, 1, 0, 0, time.Local)
	through := time.Date(2026, 11, 24, 23, 59, 0, 0, time.Local)
	got := transcriptdb.FreshnessLine("tl", through, now)
	want := "tl: данные актуальны на 2026-11-24 23:59:00\n"
	if !strings.Contains(got, want) {
		t.Fatalf("freshness line = %q, want date across midnight: %q", got, want)
	}
}

func TestFreshnessNamesUnreadTranscripts(t *testing.T) {
	t.Parallel()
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
	want := "tl: ответ может быть неполным, не читаются транскрипты (2): /a: denied; /b: denied\n"
	if got := st.Freshness("tl", at); !strings.HasSuffix(got, "\n"+want) {
		t.Fatalf("freshness %q, want the line %q", got, want)
	}
}

// Every transcript that does not read is named, so the reader sees the one asked for, also when the database has nothing
// of it.
func TestUnreadTranscriptsAreNamed(t *testing.T) {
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
	st.Unread = []transcriptdb.UnreadFile{{Path: "/a/first.jsonl", Error: "denied"}, {Path: paths[1], Error: "permission denied"}}
	if raw, err = json.Marshal(st); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbStatePath(e.home), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ch := newFakeCH(t, paths, map[string]int{})
	e.serve(t, ch)
	want := "не читаются транскрипты (2): /a/first.jsonl: denied; " + paths[1] + ": permission denied"
	id := strings.TrimSuffix(filepath.Base(paths[1]), ".jsonl")[:8]
	if code, _, stderr := runTL(t, e, id, id, "--role", "all"); code != 0 || strings.Count(stderr, want) != 1 {
		t.Errorf("in the database: %d %q", code, stderr)
	}
	ch.files = ch.files[:1]
	if code, _, stderr := runTL(t, e, id, "--role", "all"); code != exitUsage || strings.Count(stderr, want) != 1 {
		t.Errorf("not in the database: %d %q", code, stderr)
	}
}
