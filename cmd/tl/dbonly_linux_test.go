package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/proc"
	"github.com/aiseeq/akit/session"
	"golang.org/x/sys/unix"
)

func TestDBOnlyRefusesTranscriptReads(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, map[string]int{paths[1]: 1})
	ch.fail = map[string]bool{"events": true}
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	journal := filepath.Join(t.TempDir(), "refusals.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	t.Setenv("TL_SHADOW_RATE", "0")
	meta := strings.TrimSuffix(paths[2], ".jsonl") + ".meta.json"
	opened := watchTranscriptOpens(t, append(slices.Clone(paths), meta)...)
	tail := len(ch.files[1].raw)
	id := dbOtherSession[:8]
	tailRef := fmt.Sprintf("%s:%d", id, tail)
	for _, tc := range []struct {
		name, reason string
		args         []string
	}{
		{"query failure", "synthetic query failure", []string{"--all", "--since", "2026-10-25", "--grep", "needle"}},
		{"unloaded tail", "beyond the loaded event boundary", []string{tailRef}},
		{"range with unloaded tail", "beyond the loaded event boundary", []string{fmt.Sprintf("%s:%d-%d", id, tail-1, tail)}},
		{"usage with context", "--usage with -C", []string{"--usage", "-C", "2", "--all", "--grep", "needle"}},
		{"masked key in the form", "--usage with -C", []string{"--usage", "-C", "2", "--all", "--grep", dbOnlySyntheticKey}},
		{"retention", "predate retained events", []string{"--all", "--since", "2026-01-01", "--until", "2026-01-02", "--grep", "needle"}},
		{"direct subagent", "needs metadata", []string{paths[2]}},
		{"all with reference", "REF combined with --all", []string{"--all", id + ":2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertDBOnlyRefusal(t, e.now, tc.reason, tc.args...)
			if opened() {
				t.Error("db-only opened a transcript or subagent metadata")
			}
		})
	}
	if !slices.Contains(ch.requests(), "events") {
		t.Fatalf("the fallback test did not reach the events query: %v", ch.requests())
	}
	rows, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(rows)), "\n") {
		var rec shadowRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Primary != backendDBOnly || rec.Refused == "" || rec.Tail != "" {
			t.Fatalf("non-live db-only REF/refusal journal record: %+v", rec)
		}
	}
	t.Setenv("TL_BACKEND", backendFiles)
	t.Setenv("TL_SHADOW_RATE", "0")
	t.Setenv("TL_FALLBACK_CHILD", "")
	var out, stderr bytes.Buffer
	if code := start([]string{tailRef}, e.now, &out, &stderr); code != 0 || out.Len() == 0 || !opened() {
		t.Fatalf("db control did not read the fixture tail: exit=%d stderr=%q", code, stderr.String())
	}
}

func TestDBOnlyLiveTailReadsTranscriptAndJournalsAtZeroRate(t *testing.T) {
	e, paths, unloaded := dbCorpus(t)
	// Leave the last event out of the database so the requested line is a live tail.
	unloaded[paths[1]] = 1
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	stat, err := proc.ReadStat("/proc", os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	info := session.Info{Pid: os.Getpid(), SessionID: dbOtherSession, ProcStart: stat.Start, Name: "active-fixture"}
	data, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	registry := session.ForHome(e.home).Dir
	if err := os.MkdirAll(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, fmt.Sprintf("%d.json", info.Pid)), data, 0o600); err != nil {
		t.Fatal(err)
	}
	opened := watchTranscriptOpens(t, paths[1])
	before := shadowStarts.Load()
	var out, stderr bytes.Buffer
	t.Setenv("TL_SHADOW_RATE", "0")
	tailRef := fmt.Sprintf("%s:%d", info.Name, len(ch.files[1].raw))
	if code := start([]string{tailRef}, e.now, &out, &stderr); code != 0 || out.Len() == 0 {
		t.Fatalf("db-only live reference: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
	if !opened() || shadowStarts.Load() != before {
		journal, _ := os.ReadFile(shadowJournal(e.home))
		t.Fatalf("db-only did not read the live tail from disk or started a shadow repeat: opened=%v shadows=%d/%d stdout=%q stderr=%q journal=%q", opened(), shadowStarts.Load(), before, out.String(), stderr.String(), journal)
	}
	data, err = os.ReadFile(shadowJournal(e.home))
	if err != nil {
		t.Fatal(err)
	}
	var rec shadowRecord
	if err := json.Unmarshal(bytes.TrimSpace(data), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Primary != backendDBOnly || rec.Tail == "" || rec.Refused != "" || strings.Join(rec.Args, " ") != tailRef {
		t.Fatalf("tail journal record: %+v", rec)
	}
}

func TestDBOnlyLiveTailResolvesUnloadedSessionByNameIDAndPath(t *testing.T) {
	for _, form := range []string{"name", "id", "path"} {
		t.Run(form, func(t *testing.T) {
			e, paths, _ := dbCorpus(t)
			liveID := "8a8b8c8d-0000-4000-8000-000000000001"
			livePath := writeReviewClaude(t, e, "-home-x-live", liveID,
				userRecord("2026-10-25T10:10:00.000Z", "live-only marker"))
			ch := newFakeCH(t, paths, nil)
			srv := httptest.NewServer(ch)
			t.Cleanup(srv.Close)
			dbOnlyEnvironment(t, e, srv.URL)
			nameLiveSession(t, e.home, "active-unloaded", liveID)
			journal := filepath.Join(t.TempDir(), "journal.jsonl")
			t.Setenv("TL_SHADOW_JOURNAL", journal)
			t.Setenv("TL_SHADOW_RATE", "0")
			id := map[string]string{"name": "active-unloaded", "id": liveID, "path": livePath}[form]
			var out, stderr bytes.Buffer
			code := start([]string{id + ":1"}, e.now, &out, &stderr)
			if code != 0 || !strings.Contains(out.String(), "live-only marker") {
				t.Fatalf("live REF via %s: exit=%d stdout=%q stderr=%q", form, code, out.String(), stderr.String())
			}
			records := readShadowRecords(t, journal)
			if len(records) != 1 || records[0].Tail == "" || records[0].Refused != "" || strings.Join(records[0].Args, " ") != id+":1" {
				t.Fatalf("journal for live REF via %s: %+v", form, records)
			}
		})
	}
}

func TestDBOnlyTailRequiresSelectedPathToBeLivePath(t *testing.T) {
	e, paths, unloaded := dbCorpus(t)
	unloaded[paths[1]] = 1
	ch := newFakeCH(t, paths, unloaded)
	ch.files[1].session = dbOtherSession // the full id, so only the path tells the old copy from the live one
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	livePath := writeReviewClaude(t, e, "-home-x-live-copy", dbOtherSession,
		userRecord("2026-10-25T10:10:00.000Z", "live duplicate path marker"))
	nameLiveSession(t, e.home, "active-duplicate", dbOtherSession)
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	t.Setenv("TL_SHADOW_RATE", "0")
	oldPath := paths[1]
	oldOpen := watchTranscriptOpens(t, oldPath)
	var out, stderr bytes.Buffer
	line := len(ch.files[1].raw)
	code := start([]string{fmt.Sprintf("%s:%d", oldPath, line)}, e.now, &out, &stderr)
	if code == 0 || out.Len() != 0 || oldOpen() {
		t.Fatalf("old transcript copy was read as live: exit=%d stdout=%q stderr=%q opened=%v", code, out.String(), stderr.String(), oldOpen())
	}
	records := readShadowRecords(t, journal)
	if len(records) != 1 || records[0].Refused == "" || records[0].Tail != "" {
		t.Fatalf("old path refusal journal: %+v", records)
	}

	var liveOut, liveErr bytes.Buffer
	code = start([]string{fmt.Sprintf("%s:1", livePath)}, e.now, &liveOut, &liveErr)
	if code != 0 || !strings.Contains(liveOut.String(), "live duplicate path marker") {
		t.Fatalf("live path was not read: exit=%d stdout=%q stderr=%q", code, liveOut.String(), liveErr.String())
	}
	records = readShadowRecords(t, journal)
	if len(records) != 2 || records[1].Tail == "" {
		t.Fatalf("live path tail was not journaled exactly once: %+v", records)
	}
}

func TestDBOnlyRefusalsJournalMissingLivePathAndAmbiguousPrefix(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		setup func(*testing.T, env, []string) []string
	}{
		{
			name: "missing live path",
			args: []string{"active-gone:99"},
			setup: func(t *testing.T, e env, paths []string) []string {
				nameLiveSession(t, e.home, "active-gone", "abcdef12-0000-4000-8000-000000000123")
				return paths
			},
		},
		{
			name: "ambiguous prefix",
			args: []string{"12345678:3"},
			setup: func(t *testing.T, e env, paths []string) []string {
				first := writeReviewClaude(t, e, "-home-x-duplicate-a", "12345678-0000-4000-8000-000000000001", userRecord("2026-10-25T10:10:00.000Z", "ambiguous candidate one"))
				second := writeReviewClaude(t, e, "-home-x-duplicate-b", "12345678-0000-4000-8000-000000000002", userRecord("2026-10-25T10:10:01.000Z", "ambiguous candidate two"))
				return append(paths, first, second)
			},
		},
		{
			name: "ambiguous prefix range",
			args: []string{"12345678:1-2"},
			setup: func(t *testing.T, e env, paths []string) []string {
				first := writeReviewClaude(t, e, "-home-x-duplicate-a", "12345678-0000-4000-8000-000000000001", userRecord("2026-10-25T10:10:00.000Z", "ambiguous candidate one"))
				second := writeReviewClaude(t, e, "-home-x-duplicate-b", "12345678-0000-4000-8000-000000000002", userRecord("2026-10-25T10:10:01.000Z", "ambiguous candidate two"))
				return append(paths, first, second)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, paths, _ := dbCorpus(t)
			paths = tc.setup(t, e, paths)
			ch := newFakeCH(t, paths, nil)
			srv := httptest.NewServer(ch)
			t.Cleanup(srv.Close)
			dbOnlyEnvironment(t, e, srv.URL)
			journal := filepath.Join(t.TempDir(), "journal.jsonl")
			t.Setenv("TL_SHADOW_JOURNAL", journal)
			t.Setenv("TL_SHADOW_RATE", "0")
			args := append(append([]string{}, tc.args...), "--width", "90")
			var out, stderr bytes.Buffer
			code := start(args, e.now, &out, &stderr)
			if code == 0 || out.Len() != 0 {
				t.Fatalf("REF was not refused: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
			records := readShadowRecords(t, journal)
			if len(records) != 1 || records[0].Refused == "" || records[0].Tail != "" || strings.Join(records[0].Args, " ") != strings.Join(args, " ") {
				t.Fatalf("refusal journal must contain exactly one record with full args: %+v", records)
			}
		})
	}
}

func TestDBOnlyQueryFailureIsNotTreatedAsLiveTail(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	ch.fail = map[string]bool{"raw": true}
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	nameLiveSession(t, e.home, "same-live-source", dbOtherSession)
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	opened := watchTranscriptOpens(t, paths[1])
	var out, stderr bytes.Buffer
	code := start([]string{dbOtherSession + ":2"}, e.now, &out, &stderr)
	if code == 0 || out.Len() != 0 || opened() {
		t.Fatalf("query failure read live file: exit=%d stdout=%q stderr=%q opened=%v", code, out.String(), stderr.String(), opened())
	}
	if !slices.Contains(ch.requests(), "raw") {
		t.Fatalf("query failure test did not issue a raw query: %v", ch.requests())
	}
	records := readShadowRecords(t, journal)
	if len(records) != 1 || records[0].Refused == "" || records[0].Tail != "" {
		t.Fatalf("query failure journal: %+v", records)
	}
}

func TestDBOnlyDoesNotUseAnotherLiveSessionWithSamePrefix(t *testing.T) {
	e, paths, unloaded := dbCorpus(t)
	unloaded[paths[1]] = 1
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	otherID := dbOtherSession[:8] + "-0000-4000-8000-000000000099"
	writeReviewClaude(t, e, "-home-x-live", otherID, userRecord("2026-10-25T10:10:00.000Z", "wrong live session"))
	nameLiveSession(t, e.home, "same-prefix-live", otherID)
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	opened := watchTranscriptOpens(t, paths[1])
	var out, stderr bytes.Buffer
	code := start([]string{dbOtherSession + ":999"}, e.now, &out, &stderr)
	if code == 0 || out.Len() != 0 || opened() {
		t.Fatalf("prefix collision read selected file: exit=%d stdout=%q stderr=%q opened=%v", code, out.String(), stderr.String(), opened())
	}
	records := readShadowRecords(t, journal)
	if len(records) != 1 || records[0].Refused == "" {
		t.Fatalf("prefix collision journal: %+v", records)
	}
}

func TestDBOnlyCheckArgsJournalsFullMaskedArgumentsOnce(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	secretArg := "--grep=" + dbOnlySyntheticKey
	var out, stderr bytes.Buffer
	code := start([]string{secretArg, "unknown-live-name"}, e.now, &out, &stderr)
	if code == 0 || out.Len() != 0 {
		t.Fatalf("unknown session accepted: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
	records := readShadowRecords(t, journal)
	wantArgs := strings.Join(hideArgs([]string{secretArg, "unknown-live-name"}), " ")
	if len(records) != 1 || records[0].Refused == "" || strings.Join(records[0].Args, " ") != wantArgs || strings.Contains(strings.Join(records[0].Args, " "), dbOnlySyntheticKey) {
		t.Fatalf("unknown session journal did not contain one masked full call: %+v", records)
	}
}

func TestDBOnlyJournalAppendFailureUsesCallStderr(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	block := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(block, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TL_SHADOW_JOURNAL", filepath.Join(block, "journal.jsonl"))
	var out, stderr bytes.Buffer
	code := start([]string{"unknown-live-name"}, e.now, &out, &stderr)
	if code != exitUsage || !strings.Contains(stderr.String(), "shadow journal:") || !strings.Contains(stderr.String(), "unknown SESSION") {
		t.Fatalf("journal write failure lost or changed refusal: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
}

func TestDBOnlyTailReadFailureIsJournaled(t *testing.T) {
	e, paths, unloaded := dbCorpus(t)
	unloaded[paths[1]] = 1
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	nameLiveSession(t, e.home, "active-fixture", dbOtherSession)
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	if err := os.WriteFile(paths[1], []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(paths[1]); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(paths[1], 0o700); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	code := start([]string{dbOtherSession + ":999"}, e.now, &out, &stderr)
	if code == 0 || !strings.Contains(out.String()+stderr.String(), "regular file") {
		t.Fatalf("unreadable live tail did not fail: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
	records := readShadowRecords(t, journal)
	if len(records) != 1 || records[0].Tail == "" {
		t.Fatalf("failed tail read was not journaled once: %+v", records)
	}
}

func readShadowRecords(t *testing.T, path string) []shadowRecord {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var records []shadowRecord
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		var rec shadowRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		records = append(records, rec)
	}
	return records
}

func TestShadowLauncherGuardUsesNormalizedBackend(t *testing.T) {
	for _, tc := range []struct {
		backend string
		allowed bool
	}{{"", false}, {backendDB, false}, {backendDBOnly, false}, {backendFiles, true}} {
		t.Run(tc.backend, func(t *testing.T) {
			t.Setenv("TL_BACKEND", tc.backend)
			if got := shadowLaunchAllowed(); got != tc.allowed {
				t.Fatalf("shadow launch allowed=%v for backend %q, want %v", got, tc.backend, tc.allowed)
			}
		})
	}
}

func TestDefaultAndDBBackendRefuseDatabaseOutageWithoutReadingFiles(t *testing.T) {
	for _, backend := range []string{"", backendDB} {
		t.Run(backend, func(t *testing.T) {
			e, paths, _ := dbCorpus(t)
			keepMask(t)
			t.Setenv("HOME", e.home)
			t.Setenv("TL_CLICKHOUSE_URL", "http://127.0.0.1:1")
			t.Setenv("TL_BACKEND", backend)
			t.Setenv("TL_SHADOW_RATE", "0")
			t.Setenv("TL_FALLBACK_CHILD", "")
			opened := watchTranscriptOpens(t, paths...)
			var out, stderr bytes.Buffer
			code := start([]string{"--all", "--grep", "needle"}, e.now, &out, &stderr)
			if code == 0 || out.Len() != 0 || opened() || !strings.Contains(stderr.String(), "needs transcript files") {
				t.Fatalf("backend %q: exit=%d stdout=%q stderr=%q", backend, code, out.String(), stderr.String())
			}
			data, err := os.ReadFile(shadowJournal(e.home))
			if err != nil {
				t.Fatal(err)
			}
			var rec shadowRecord
			if err := json.Unmarshal(bytes.TrimSpace(data), &rec); err != nil {
				t.Fatal(err)
			}
			if rec.Primary != backendDBOnly || rec.Refused == "" || rec.Tail != "" || strings.Join(rec.Args, " ") != "--all --grep needle" {
				t.Fatalf("refusal journal record: %+v", rec)
			}
		})
	}
}

func TestDBOnlyWaitRejectsPartlyLoadedTranscript(t *testing.T) {
	e, files, _ := waitCorpus(t)
	ch := waitServer(t, files)
	ch.row = func(_ string, _ int, f *chFile, row *waitFileRow) {
		if f.path == files["plain"] {
			row.size++
		}
	}
	dbOnlyEnvironment(t, e, os.Getenv("TL_CLICKHOUSE_URL"))
	opened := watchTranscriptOpens(t, files["plain"])
	assertDBOnlyRefusal(t, e.now, "loaded in part", "00000011-0000", "--wait", waitProgram)
	if opened() {
		t.Fatal("db-only opened a partly loaded wait transcript")
	}
}

func dbOnlyEnvironment(t *testing.T, e env, url string) {
	t.Helper()
	keepMask(t)
	t.Setenv("HOME", e.home)
	t.Setenv("TL_CLICKHOUSE_URL", url)
	t.Setenv("TL_BACKEND", backendDBOnly)
	t.Setenv("TL_SHADOW_RATE", "1")
	t.Setenv("TL_FALLBACK_CHILD", "1")
	t.Setenv("TL_DB_TRACE", "1")
}

// dbOnlySyntheticKey is a made-up token of a form the secret mask hides.
var dbOnlySyntheticKey = "sk-" + strings.Repeat("a1B", 12)

func assertDBOnlyRefusal(t *testing.T, now time.Time, reason string, args ...string) {
	t.Helper()
	var out, stderr bytes.Buffer
	code := start(args, now, &out, &stderr)
	line := stderr.String()
	form, _ := hide(strings.Join(args, " "))
	if code != exitUsage || out.Len() != 0 || strings.Count(line, "\n") != 1 ||
		!strings.Contains(line, form) || strings.Contains(line, dbOnlySyntheticKey) ||
		!strings.Contains(line, "needs transcript files") || !strings.Contains(line, reason) {
		t.Fatalf("db-only refusal: exit=%d stdout bytes=%d stderr=%q", code, out.Len(), line)
	}
}

func watchTranscriptOpens(t *testing.T, paths ...string) func() bool {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	for _, path := range paths {
		if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN); err != nil {
			t.Fatal(err)
		}
	}
	return func() bool {
		t.Helper()
		var events [4096]byte
		n, err := unix.Read(fd, events[:])
		if err != nil && !errors.Is(err, unix.EAGAIN) {
			t.Fatal(err)
		}
		return n > 0
	}
}
