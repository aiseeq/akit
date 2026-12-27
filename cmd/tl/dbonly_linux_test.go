package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
	"golang.org/x/sys/unix"
)

func TestDBOnlyRefusesTranscriptReads(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, map[string]int{paths[1]: 1})
	ch.fail = map[string]bool{"events": true}
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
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
		{"usage with context", "--usage with -C", []string{"--usage", "-C", "2", "--all", "--grep", "needle"}},
		{"masked key in the form", "--usage with -C", []string{"--usage", "-C", "2", "--all", "--grep", dbOnlySyntheticKey}},
		{"retention", "predate retained events", []string{"--all", "--since", "2026-01-01", "--until", "2026-01-02", "--grep", "needle"}},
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
		t.Fatalf("the query failure test did not reach the events query: %v", ch.requests())
	}
	assertDBOnlyRefusal(t, e.now, "REF", tailRef)
	if opened() {
		t.Fatal("unloaded prefix REF opened the transcript")
	}
}

func TestDBOnlyDirectSubagentWithoutOpeningFiles(t *testing.T) {
	e := fakeHome(t)
	const parentID = "7f7f7f7f-0000-4000-8000-000000000001"
	const agentID = "a2862bbc5cc3b31bc"
	parent := writeReviewClaude(t, e, "-home-x-proj", parentID,
		userRecord("2026-10-25T10:00:00Z", "parent"))
	sub := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", parentID, "subagents", "agent-"+agentID+".jsonl")
	writeWorkFile(t, sub, []string{userRecord("2026-10-25T10:00:01Z", "subagent needle")})
	meta := strings.TrimSuffix(sub, ".jsonl") + ".meta.json"
	if err := os.WriteFile(meta, []byte(`{"description":"Synthetic direct subagent","agentType":"explore","parentAgentId":"parent-agent","toolUseId":"tool-1","isFork":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := []string{parent, sub}
	ch := newFakeCH(t, paths, nil)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	c, err := newCHClient(srv.URL, "default")
	if err != nil {
		t.Fatal(err)
	}
	d := &dbPath{c: c, ctx: context.Background(), opts: options{all: true, codex: true, codexExt: true,
		since: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}, e: e}
	if err := d.loadFiles(); err != nil {
		t.Fatal(err)
	}
	wantAgent := transcript.AgentMeta{Type: "explore", ParentAgent: "parent-agent", ToolUseID: "tool-1", Fork: true}
	if got := d.source(d.files[sub]).Agent; got != wantAgent {
		t.Fatalf("loaded subagent metadata = %+v, want %+v", got, wantAgent)
	}
	dbOnlyEnvironment(t, e, srv.URL)
	opened := watchTranscriptOpens(t, parent, sub, meta)

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"prefix with grep", []string{"a2862bbc", "--grep", "needle"}},
		{"full id with grep", []string{agentID, "--grep", "needle"}},
		{"full id with grep and raw", []string{agentID, "--grep", "needle", "--raw", "needle"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dbOut, dbErr bytes.Buffer
			if code := start(tc.args, e.now, &dbOut, &dbErr); code != 0 {
				t.Fatalf("db-only: exit=%d stdout=%q stderr=%q", code, dbOut.String(), dbErr.String())
			}
			if opened() {
				t.Fatal("db-only opened a transcript or subagent metadata")
			}
			if !strings.Contains(dbOut.String(), "a2862bbc:1 user subagent needle") {
				t.Fatalf("missing subagent event: %q", dbOut.String())
			}
			if !strings.Contains(dbOut.String(), `"Synthetic direct subagent"`) {
				t.Fatalf("subagent description missing from output: %q", dbOut.String())
			}
		})
	}
}

func TestDBOnlyIDPrefixedLiveNames(t *testing.T) {
	e := fakeHome(t)
	const parentID = "7f7f7f7f-0000-4000-8000-000000000001"
	parent := writeReviewClaude(t, e, "-home-x-proj", parentID,
		userRecord("2026-10-25T10:00:00Z", "parent first"),
		userRecord("2026-10-25T10:00:01Z", "parent second"))
	nameLiveSession(t, e.home, "lead", parentID)
	paths := []string{parent}
	ch := newFakeCH(t, paths, nil)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)

	for _, arg := range []string{"id:lead", "id:lead:1", "lead", "lead:1"} {
		t.Run(arg, func(t *testing.T) {
			var dbOut, dbErr bytes.Buffer
			dbCode := start([]string{arg}, e.now, &dbOut, &dbErr)
			if dbCode != 0 || !strings.Contains(dbOut.String(), "parent first") || strings.Contains(dbOut.String(), "parent second") == strings.HasSuffix(arg, ":1") {
				t.Fatalf("live session %q: exit=%d stdout=%q stderr=%q", arg, dbCode, dbOut.String(), dbErr.String())
			}
		})
	}
}

func TestDBOnlyLiteralIDPrefixedLiveNamePassesNameCheck(t *testing.T) {
	e := fakeHome(t)
	const parentID = "7f7f7f7f-0000-4000-8000-000000000002"
	parent := writeReviewClaude(t, e, "-home-x-proj", parentID,
		userRecord("2026-10-25T10:00:00Z", "parent first"))
	nameLiveSession(t, e.home, "id:gone", parentID)
	ch := newFakeCH(t, []string{parent}, nil)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)

	var out, errOut bytes.Buffer
	start([]string{"id:gone"}, e.now, &out, &errOut)
	if strings.Contains(errOut.String(), "unknown SESSION") {
		t.Fatalf("a live name spelled with the id: prefix was refused by the name check: %q", errOut.String())
	}
}

func TestDBOnlyRefusesMissingLivePathAndAmbiguousPrefix(t *testing.T) {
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
			args := append(append([]string{}, tc.args...), "--width", "90")
			var out, stderr bytes.Buffer
			code := start(args, e.now, &out, &stderr)
			if code == 0 || out.Len() != 0 {
				t.Fatalf("REF was not refused: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
			if strings.Contains(tc.name, "ambiguous") {
				dbErr := stderr.String()
				if !strings.Contains(dbErr, " is ambiguous: ") {
					t.Fatalf("missing ambiguity: %s", dbErr)
				}
				for _, candidate := range []string{"12345678-0000-4000-8000-000000000001", "12345678-0000-4000-8000-000000000002"} {
					if !strings.Contains(dbErr, candidate) {
						t.Errorf("ambiguous refusal omits candidate %q: %q", candidate, dbErr)
					}
				}
			}
		})
	}
}

func TestDBOnlyQueryFailureDoesNotReadLiveFile(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	ch.fail = map[string]bool{"raw": true}
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	nameLiveSession(t, e.home, "same-live-source", dbOtherSession)
	opened := watchTranscriptOpens(t, paths[1])
	var out, stderr bytes.Buffer
	code := start([]string{dbOtherSession + ":2"}, e.now, &out, &stderr)
	if code == 0 || out.Len() != 0 || opened() {
		t.Fatalf("query failure read live file: exit=%d stdout=%q stderr=%q opened=%v", code, out.String(), stderr.String(), opened())
	}
	if !slices.Contains(ch.requests(), "raw") {
		t.Fatalf("query failure test did not issue a raw query: %v", ch.requests())
	}
}

func TestDBOnlyLiveFullIDReadsUnloadedLinesAndRanges(t *testing.T) {
	e, paths, unloaded := dbCorpus(t)
	unloaded[paths[1]] = 3
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	nameLiveSession(t, e.home, "active-fixture", dbOtherSession)
	openCount := watchTranscriptOpenCount(t, paths[1])
	for _, tc := range []struct {
		ref  string
		want string
	}{
		{fmt.Sprintf("%s:%d", dbOtherSession, len(ch.files[1].raw)), "Готово и хвост"},
		{fmt.Sprintf("%s:%d-%d", dbOtherSession, len(ch.files[1].raw)-2, len(ch.files[1].raw)), "Готово и хвост"},
	} {
		var out, stderr bytes.Buffer
		code := start([]string{tc.ref}, e.now, &out, &stderr)
		opens := openCount()
		if code != 0 || !strings.Contains(out.String(), tc.want) || opens != 1 {
			t.Fatalf("live full-ID tail failed for %q: exit=%d stdout=%q stderr=%q opens=%d", tc.ref, code, out.String(), stderr.String(), opens)
		}
	}
}

func TestDBOnlyLiveTailAllowsDirtyZeroLineSnapshot(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	f := ch.files[1]
	f.dirty, f.lines, f.evLines = 1, 0, 0
	f.ingested, f.size = 123, 0
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	nameLiveSession(t, e.home, "active-dirty-tail", dbOtherSession)
	validationCalls := 0
	oldHook := validateDBOnlyDirtyHook
	validateDBOnlyDirtyHook = func() { validationCalls++ }
	t.Cleanup(func() { validateDBOnlyDirtyHook = oldHook })
	opens := watchTranscriptOpenCount(t, paths[1])
	line := len(f.raw)
	var out, stderr bytes.Buffer
	code := start([]string{fmt.Sprintf("%s:%d", dbOtherSession, line)}, e.now, &out, &stderr)
	if code != 0 || out.Len() == 0 || opens() != 1 || validationCalls != 0 || strings.Contains(stderr.String(), "loaded in part") {
		t.Fatalf("dirty live tail did not use the live-tail path: exit=%d stdout=%q stderr=%q opens=%d dirty validations=%d", code, out.String(), stderr.String(), opens(), validationCalls)
	}
}

func TestDBOnlyOrdinaryFormsBoundDirtyTranscripts(t *testing.T) {
	for _, form := range []struct {
		name string
		args func(string) []string
	}{
		{name: "all window", args: func(_ string) []string {
			return []string{"--all", "--since", "2026-10-25T00:00:00Z", "--until", "2026-10-26T00:00:00Z", "--role", "all", "--max", "0"}
		}},
		{name: "session", args: func(id string) []string { return []string{id, "--role", "all", "--max", "0"} }},
	} {
		t.Run(form.name, func(t *testing.T) {
			e, paths, _ := dbCorpus(t)
			ch := newFakeCH(t, paths, nil)
			f := ch.files[1]
			boundary := f.lines
			f.dirty, f.ingested, f.size = 1, 123, 0
			f.lines, f.evLines = boundary, boundary
			f.raw = append(f.raw, userRecord("2026-10-25T10:21:00.000Z", "DIRTY_AFTER_BOUNDARY_SENTINEL"))
			f.events = append(f.events, chEvent{ev: transcript.Event{Line: boundary + 1, Time: time.Date(2026, 10, 25, 10, 21, 0, 0, time.UTC), Role: transcript.User, Text: "DIRTY_AFTER_BOUNDARY_SENTINEL"}, seq: 1})
			srv := httptest.NewServer(ch)
			t.Cleanup(srv.Close)
			dbOnlyEnvironment(t, e, srv.URL)
			opened := watchTranscriptOpens(t, paths[1])
			args := form.args(dbOtherSession)
			var out, stderr bytes.Buffer
			code := start(args, e.now, &out, &stderr)
			if code != 0 || strings.Contains(out.String(), "DIRTY_AFTER_BOUNDARY_SENTINEL") || opened() {
				t.Fatalf("dirty ordinary read crossed the loaded boundary: exit=%d stdout sentinel=%v stderr=%q opened=%v", code, strings.Contains(out.String(), "DIRTY_AFTER_BOUNDARY_SENTINEL"), stderr.String(), opened())
			}
			if got := strings.Count(stderr.String(), "догружается, учтено строк"); got != 1 || !strings.Contains(stderr.String(), fmt.Sprintf("учтено строк %d", boundary)) {
				t.Fatalf("dirty transcript warning count/boundary: stderr=%q", stderr.String())
			}
		})
	}
}

func TestDBOnlyOrdinaryFormsRefuseDirtyWithoutLoadedLines(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ingested uint64 // zero models a rewind; positive models a new dirty file
		args     func(string) []string
	}{
		{name: "rewind", args: func(id string) []string { return []string{id} }},
		{name: "new session file", ingested: 5, args: func(id string) []string { return []string{id} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, paths, _ := dbCorpus(t)
			ch := newFakeCH(t, paths, nil)
			ch.files[1].dirty, ch.files[1].lines, ch.files[1].evLines = 1, 0, 0
			ch.files[1].ingested, ch.files[1].size = tc.ingested, 0
			srv := httptest.NewServer(ch)
			t.Cleanup(srv.Close)
			dbOnlyEnvironment(t, e, srv.URL)
			args := tc.args(dbOtherSession)
			var out, stderr bytes.Buffer
			code := start(args, e.now, &out, &stderr)
			if code != exitUsage || out.Len() != 0 || !strings.Contains(stderr.String(), "transcript is loaded in part") {
				t.Fatalf("dirty file without loaded lines was not refused: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
		})
	}
}

// A transcript without a loaded line yet is named beside the answer of --all, which has the others.
func TestAllLeavesOutUnloadedTranscript(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	f := ch.files[1]
	f.dirty, f.lines, f.evLines = 1, 0, 0
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	for name, sizes := range map[string][2]uint64{"new": {0, 500}, "read again from the start": {123, 0}} {
		f.ingested, f.size = sizes[0], sizes[1]
		for pattern, want := range map[string]struct {
			code int
			text string
		}{"привет": {0, "привет, сделай sub"}, "нет такого слова": {exitNone, "tl: no events"}} {
			var out, stderr bytes.Buffer
			code := start([]string{"--all", "--grep", pattern, "--since", "2026-10-25T00:00:00Z", "--until", "2026-10-26T00:00:00Z"}, e.now, &out, &stderr)
			if code != want.code || strings.Contains(out.String(), dbOtherSession[:8]+":") || !strings.Contains(out.String(), want.text) ||
				strings.Count(stderr.String(), dbOtherSession[:8]) != 1 || !strings.Contains(stderr.String(), "в ответ не вошёл") ||
				!strings.Contains(out.String(), "; 1 transcript(s) without lines in the database yet left out: "+dbOtherSession[:8]) {
				t.Errorf("%s, %s: exit=%d stdout=%q stderr=%q", name, pattern, code, out.String(), stderr.String())
			}
		}
	}
}

func TestDBOnlyREFHonorsDirtySnapshot(t *testing.T) {
	for _, tc := range []struct {
		name     string
		boundary int
		wantCode int
	}{
		{name: "loaded line", boundary: 2, wantCode: 0},
		{name: "rewound file", boundary: 0, wantCode: exitUsage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, paths, _ := dbCorpus(t)
			ch := newFakeCH(t, paths, nil)
			f := ch.files[1]
			f.dirty, f.ingested, f.size = 1, 123, 0
			f.lines, f.evLines = tc.boundary, tc.boundary
			f.raw = append(f.raw, userRecord("2026-10-25T10:21:00.000Z", "REF_AFTER_DIRTY_BOUNDARY_SENTINEL"))
			f.events = append(f.events, chEvent{ev: transcript.Event{Line: tc.boundary + 1, Time: time.Date(2026, 10, 25, 10, 21, 0, 0, time.UTC), Role: transcript.User, Text: "REF_AFTER_DIRTY_BOUNDARY_SENTINEL"}, seq: 1})
			srv := httptest.NewServer(ch)
			t.Cleanup(srv.Close)
			dbOnlyEnvironment(t, e, srv.URL)
			opened := watchTranscriptOpens(t, paths[1])
			var out, stderr bytes.Buffer
			code := start([]string{dbOtherSession + ":2"}, e.now, &out, &stderr)
			if code != tc.wantCode || opened() || strings.Contains(out.String(), "REF_AFTER_DIRTY_BOUNDARY_SENTINEL") {
				t.Fatalf("REF crossed or ignored dirty snapshot: exit=%d want=%d stdout=%q stderr=%q opened=%v", code, tc.wantCode, out.String(), stderr.String(), opened())
			}
			if tc.boundary > 0 {
				if strings.Count(stderr.String(), "догружается, учтено строк") != 1 {
					t.Fatalf("loaded REF did not use one warned snapshot: stdout=%q stderr=%q", out.String(), stderr.String())
				}
			}
		})
	}
}

func TestDBOnlyUsageHonorsCleanEventSnapshot(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	// The main fixture has no usage. Select the second file, whose later events
	// contain three distinct usage replies, and take a clean snapshot before them.
	ch := newFakeCH(t, paths[1:2], nil)
	f := ch.files[0]
	firstUsageLine := 0
	for _, event := range f.events {
		if event.ev.Reply != nil && event.ev.Reply.Usage != nil {
			firstUsageLine = event.ev.Line
			break
		}
	}
	if firstUsageLine < 2 {
		t.Fatal("fixture must contain usage after at least one loaded event")
	}
	f.evLines = firstUsageLine - 1 // Usage rows remain in events, as when loading starts after files was selected.
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	var out, stderr bytes.Buffer
	code := start([]string{"--usage", "--all", "--since", "2026-10-25T00:00:00Z", "--until", "2026-10-26T00:00:00Z"}, e.now, &out, &stderr)
	if code != exitNone {
		t.Fatalf("usage query failed: exit=%d stderr=%q", code, stderr.String())
	}
	if !strings.Contains(out.String(), "no model replies with usage") {
		t.Fatalf("usage included events beyond the clean files snapshot: %q", out.String())
	}
	// This query used to substitute an unbounded line limit for clean files rows.
	ch.mu.Lock()
	queries := strings.Join(ch.usageSQL, "\n")
	ch.mu.Unlock()
	if !strings.Contains(queries, "line <= transform(file_id") || !strings.Contains(queries, "{ev_lines:Array(UInt64)}") {
		t.Fatal("usage events query did not apply the files snapshot ev_lines")
	}
}

func TestDBOnlyLiveTailRejectsNonFullRefsAndDeadSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		ref  string
		live bool
	}{
		{"prefix", dbOtherSession[:8] + ":99", true},
		{"live name", "active-fixture:99", true},
		{"path", "PATH:99", true},
		{"dead full id", dbOtherSession + ":99", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, paths, unloaded := dbCorpus(t)
			unloaded[paths[1]] = 1
			ch := newFakeCH(t, paths, unloaded)
			srv := httptest.NewServer(ch)
			t.Cleanup(srv.Close)
			dbOnlyEnvironment(t, e, srv.URL)
			if tc.live {
				nameLiveSession(t, e.home, "active-fixture", dbOtherSession)
			}
			ref := tc.ref
			if tc.name == "path" {
				ref = paths[1] + ":99"
			}
			opened := watchTranscriptOpens(t, paths[1])
			var out, stderr bytes.Buffer
			code := start([]string{ref}, e.now, &out, &stderr)
			if code == 0 || out.Len() != 0 || opened() {
				t.Fatalf("invalid tail REF was read: exit=%d stdout=%q stderr=%q opened=%v", code, out.String(), stderr.String(), opened())
			}
		})
	}
}

func TestDBOnlyLiveTailUsesLatestDatabaseCopy(t *testing.T) {
	e, paths, unloaded := dbCorpus(t)
	unloaded[paths[1]] = 1
	latest := writeReviewClaude(t, e, "-home-x-newer", dbOtherSession,
		userRecord("2026-10-25T11:09:00.000Z", "loaded live copy"),
		userRecord("2026-10-25T11:10:00.000Z", "latest live copy"))
	paths = append(paths, latest)
	unloaded[latest] = 1
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	nameLiveSession(t, e.home, "active-fixture", dbOtherSession)
	oldOpened := watchTranscriptOpens(t, paths[1])
	latestOpened := watchTranscriptOpens(t, latest)
	var out, stderr bytes.Buffer
	code := start([]string{dbOtherSession + ":2"}, e.now, &out, &stderr)
	if code != 0 || !strings.Contains(out.String(), "latest live copy") || strings.Contains(out.String(), "простое решение") || oldOpened() || !latestOpened() {
		t.Fatalf("latest database copy was not used: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
	if _, err := os.Stat(paths[1]); err != nil {
		t.Fatal(err)
	}
}

func TestDBOnlyLiveTailRangeSkipsServiceLine(t *testing.T) {
	e, paths, unloaded := dbCorpus(t)
	id := "abcdef00-0000-4000-8000-000000000099"
	path := writeReviewClaude(t, e, "-home-x-tail-gap", id,
		userRecord("2026-10-25T10:10:00.000Z", "loaded event"),
		`{"type":"queue-operation"}`,
		userRecord("2026-10-25T10:10:02.000Z", "event after service line"))
	paths[1] = path
	unloaded[path] = 2
	ch := newFakeCH(t, paths, unloaded)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	nameLiveSession(t, e.home, "active-gap", id)
	ref := id + ":2-3"

	opened := watchTranscriptOpens(t, path)
	var dbOut, dbErr bytes.Buffer
	dbCode := start([]string{ref}, e.now, &dbOut, &dbErr)
	if dbCode != exitNone || !strings.Contains(dbOut.String(), "event after service line") || !strings.Contains(dbOut.String(), "no event at "+id+":2") {
		t.Fatalf("service line range: exit=%d stdout=%q stderr=%q", dbCode, dbOut.String(), dbErr.String())
	}
	if !opened() {
		t.Fatalf("tail file was not read: opened=%v", opened())
	}
}

func TestDBOnlyLiveTailRejectsLinesPastEOF(t *testing.T) {
	for _, tc := range []struct {
		name string
		refs func(int) string
	}{
		{name: "single", refs: func(last int) string { return fmt.Sprintf("%s:%d", dbOtherSession, last+1) }},
		{name: "list", refs: func(last int) string { return fmt.Sprintf("%s:%d,%d", dbOtherSession, last+1, last+2) }},
		{name: "range", refs: func(last int) string { return fmt.Sprintf("%s:%d-%d", dbOtherSession, last+1, last+2) }},
		{name: "mixed list", refs: func(last int) string { return fmt.Sprintf("%s:%d,%d", dbOtherSession, last, last+1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, paths, unloaded := dbCorpus(t)
			unloaded[paths[1]] = 1
			ch := newFakeCH(t, paths, unloaded)
			srv := httptest.NewServer(ch)
			t.Cleanup(srv.Close)
			dbOnlyEnvironment(t, e, srv.URL)
			nameLiveSession(t, e.home, "active-eof", dbOtherSession)
			opened := watchTranscriptOpens(t, paths[1])
			last := len(ch.files[1].raw)
			var out, stderr bytes.Buffer
			code := start([]string{tc.refs(last)}, e.now, &out, &stderr)
			if code != exitUsage || !opened() {
				t.Fatalf("past-EOF tail line was not refused: exit=%d stdout=%q stderr=%q opened=%v", code, out.String(), stderr.String(), opened())
			}
			if out.Len() != 0 || !strings.Contains(stderr.String(), "live tail: no line") {
				t.Fatalf("partial result past EOF: stdout=%q stderr=%q", out.String(), stderr.String())
			}
		})
	}
}

func TestDBOnlyFullUUIDCodexRefKeepsContext(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	id := "0199aaaa-0000-7000-8000-000000000001"
	ref := id + ":5"
	var dbOut, dbErr bytes.Buffer
	dbCode := start([]string{ref}, e.now, &dbOut, &dbErr)
	if dbCode != 0 || !strings.Contains(dbOut.String(), "out exec") {
		t.Fatalf("lost exec context: exit=%d stdout=%q stderr=%q", dbCode, dbOut.String(), dbErr.String())
	}
}

func TestDBOnlyDirtyValidationRefMatrix(t *testing.T) {
	for _, tc := range []struct {
		name string
		path int
		args []string
	}{
		{"Codex REF", 3, []string{"0199aaaa-0000-7000-8000-000000000001:5"}},
		{"Codex REF with wait", 3, []string{"0199aaaa-0000-7000-8000-000000000001:5", "--wait", "toolprog"}},
		{"Codex REF with wait all", 3, []string{"0199aaaa-0000-7000-8000-000000000001:5", "--wait-all"}},
		{"Claude REF", 1, []string{dbOtherSession + ":2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, paths, _ := dbCorpus(t)
			ch := newFakeCH(t, paths, nil)
			ch.files[tc.path].dirty = 1
			srv := httptest.NewServer(ch)
			t.Cleanup(srv.Close)
			dbOnlyEnvironment(t, e, srv.URL)
			validationCalls := 0
			oldHook := validateDBOnlyDirtyHook
			validateDBOnlyDirtyHook = func() { validationCalls++ }
			t.Cleanup(func() { validateDBOnlyDirtyHook = oldHook })
			var out, stderr bytes.Buffer
			code := start(tc.args, e.now, &out, &stderr)
			if code >= exitUsage {
				t.Fatalf("REF answer failed: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
			if validationCalls != 1 {
				t.Fatalf("dirty validation calls for one REF answer file = %d, want 1; stdout=%q stderr=%q", validationCalls, out.String(), stderr.String())
			}
			if warnings := strings.Count(stderr.String(), "догружается, учтено строк"); warnings != 1 {
				t.Fatalf("dirty REF warnings=%d, want 1; stdout=%q stderr=%q", warnings, out.String(), stderr.String())
			}
		})
	}
}

func TestDBOnlyRepeatedDirtyREFsRefusePartialSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name string
		file int
		ref  string
	}{
		{"grouped Claude REF", 1, dbOtherSession + ":1,2"},
		{"grouped Codex REF", 3, "0199aaaa-0000-7000-8000-000000000001:4,5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, paths, _ := dbCorpus(t)
			ch := newFakeCH(t, paths, nil)
			ch.files[tc.file].dirty, ch.files[tc.file].lines, ch.files[tc.file].evLines = 1, 0, 0
			srv := httptest.NewServer(ch)
			t.Cleanup(srv.Close)
			dbOnlyEnvironment(t, e, srv.URL)
			var out, stderr bytes.Buffer
			code := start([]string{tc.ref}, e.now, &out, &stderr)
			if code != exitUsage || out.Len() != 0 || !strings.Contains(stderr.String(), "transcript is loaded in part (dirty=1") {
				t.Fatalf("dirty grouped REF was not refused: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
		})
	}
}

func TestDBOnlyUnknownSecondIDKeepsRefusalCausePriority(t *testing.T) {
	for _, tc := range []struct {
		name  string
		file  int
		first string
	}{
		{"Claude ID", 1, dbOtherSession},
		{"Claude prefix", 1, dbOtherSession[:8]},
		{"Codex ID", 3, "0199aaaa-0000-7000-8000-000000000001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, paths, _ := dbCorpus(t)
			ch := newFakeCH(t, paths, nil)
			ch.files[tc.file].dirty, ch.files[tc.file].lines, ch.files[tc.file].evLines = 1, 0, 0
			srv := httptest.NewServer(ch)
			t.Cleanup(srv.Close)
			dbOnlyEnvironment(t, e, srv.URL)
			var out, stderr bytes.Buffer
			code := start([]string{tc.first, "00000099-0000"}, e.now, &out, &stderr)
			if code != exitUsage || out.Len() != 0 {
				t.Fatalf("dirty snapshot plus unknown second ID: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
			if got := stderr.String(); !strings.Contains(got, "transcript is loaded in part (dirty=1") {
				t.Fatalf("first dirty snapshot must retain refusal priority, got %q", got)
			}
		})
	}
}

func TestDBOnlyUnknownSecondIDIgnoresAutoSubagentDirty(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	ch.files[2].dirty, ch.files[2].lines, ch.files[2].evLines = 1, 0, 0
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	var out, stderr bytes.Buffer
	code := start([]string{dbOtherSession, "00000099-0000", "--subagents"}, e.now, &out, &stderr)
	if code != exitUsage || out.Len() != 0 {
		t.Fatalf("clean named source plus unknown second ID: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
	if got := stderr.String(); !strings.Contains(got, "no transcript with this id in the database") {
		t.Fatalf("auto-added dirty subagent must not override unknown second ID, got %q", got)
	}
}

func TestDefaultAndDBBackendRefuseDatabaseOutageWithoutReadingFiles(t *testing.T) {
	for _, backend := range []string{"", "db", "db-only"} {
		t.Run(backend, func(t *testing.T) {
			e, paths, _ := dbCorpus(t)
			keepMask(t)
			t.Setenv("HOME", e.home)
			t.Setenv("TL_CLICKHOUSE_URL", "http://127.0.0.1:1")
			t.Setenv("TL_BACKEND", backend)
			opened := watchTranscriptOpens(t, paths...)
			var out, stderr bytes.Buffer
			code := start([]string{"--all", "--grep", "needle"}, e.now, &out, &stderr)
			if code == 0 || out.Len() != 0 || opened() || !strings.Contains(stderr.String(), " refused: ") {
				t.Fatalf("backend %q: exit=%d stdout=%q stderr=%q", backend, code, out.String(), stderr.String())
			}
		})
	}
}

func TestDBOnlyWaitRejectsPartlyLoadedTranscript(t *testing.T) {
	e, files, _ := waitCorpus(t)
	ch := newWaitCH(t, files)
	ch.row = func(_ string, _ int, f *chFile, row *waitFileRow) {
		if f.path == files["plain"] {
			row.size++
		}
	}
	dbOnlyEnvironment(t, e, e.serve(t, ch).URL)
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
	t.Setenv("TL_BACKEND", "")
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
		!strings.Contains(line, " refused: ") || !strings.Contains(line, reason) {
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

func watchTranscriptOpenCount(t *testing.T, path string) func() int {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_CLOSE_NOWRITE); err != nil {
		t.Fatal(err)
	}
	return func() int {
		t.Helper()
		var events [4096]byte
		n, err := unix.Read(fd, events[:])
		if err != nil && !errors.Is(err, unix.EAGAIN) {
			t.Fatal(err)
		}
		count := 0
		for off := 0; off+unix.SizeofInotifyEvent <= n; {
			mask := binary.NativeEndian.Uint32(events[off+4 : off+8])
			if mask&unix.IN_OPEN != 0 {
				count++
			}
			nameLen := int(binary.NativeEndian.Uint32(events[off+12 : off+16]))
			off += unix.SizeofInotifyEvent + nameLen
		}
		return count
	}
}

// Discovery must use the loader catalog even when the only local child is unindexed.
func TestDBDoesNotScanTranscriptDirectories(t *testing.T) {
	t.Parallel()
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	e.serve(t, ch)
	nameLiveSession(t, e.home, "active-indexed", dbOtherSession)
	subdir := filepath.Dir(paths[2])
	mustDo(t, os.Remove(paths[2]))
	writeWorkFile(t, filepath.Join(subdir, "agent-cafebabe.jsonl"), []string{userRecord("2026-10-25T10:10:02Z", "unindexed child")})
	external := filepath.Join(e.home, ".codex", "sessions")
	mustDo(t, os.MkdirAll(external, 0700))
	opened := watchTranscriptOpens(t, filepath.Join(e.home, ".claude", "projects"), filepath.Dir(paths[0]), subdir, external)
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"--all", "--codex", "--codex-ext", "--role", "all"}, 0},
		{[]string{dbOtherSession, "--subagents"}, 0},
		{[]string{"active-indexed"}, 0},
		{[]string{"active-indexed:2"}, 0},
		{[]string{"deadbeef:1"}, exitUsage},
		{[]string{"deadbeef"}, exitUsage},
	} {
		code, out, errs := runTL(t, e, tc.args...)
		if opened() || code != tc.code || strings.Contains(out, "unindexed child") {
			t.Fatalf("%q: unexpected directory access or answer: %d %q %q", tc.args, code, out, errs)
		}
	}
}
