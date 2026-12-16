package main

import (
	"bytes"
	"encoding/binary"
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

	"github.com/aiseeq/akit/transcript"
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
		if rec.Primary != backendDBOnly || len(rec.Refused) == 0 {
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

func TestDBOnlyDirectSubagentMatchesFilesWithoutOpeningFiles(t *testing.T) {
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
	dbOnlyEnvironment(t, e, srv.URL)
	t.Setenv("TL_SHADOW_RATE", "0")
	t.Setenv("TL_FALLBACK_CHILD", "")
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
			t.Setenv("TL_BACKEND", backendFiles)
			var fileOut, fileErr bytes.Buffer
			if code := start(tc.args, e.now, &fileOut, &fileErr); code != 0 {
				t.Fatalf("files: exit=%d stdout=%q stderr=%q", code, fileOut.String(), fileErr.String())
			}
			if dbOut.String() != fileOut.String() {
				t.Fatalf("db-only stdout differs from files\ndb-only:\n%s\nfiles:\n%s", dbOut.String(), fileOut.String())
			}
			if !opened() {
				t.Fatal("files control did not open its transcript or metadata")
			}
			if !strings.Contains(dbOut.String(), `"Synthetic direct subagent"`) {
				t.Fatalf("subagent description missing from output: %q", dbOut.String())
			}
			t.Setenv("TL_BACKEND", backendDBOnly)
		})
	}
}

func TestDBOnlySessionArgumentMatrixMatchesFiles(t *testing.T) {
	const a = "7f7f7f7f-0000-4000-8000-000000000001"
	const b = "8f8f8f8f-0000-4000-8000-000000000002"
	for _, tc := range []struct {
		name, args, events                           string
		liveB, diagnostic                            string
		broken, dirty, unloaded, refuseTail, unknown bool
		duplicate, removeLatest, sameMTime           bool
		code, opens                                  int
	}{
		{name: "live", args: "lead", events: "A1 A2"},
		{name: "id live", args: "id:lead", events: "A1 A2"},
		{name: "id hyphenated", args: "id:active-fixture", events: "A1 A2"},
		{name: "dead", args: "goneforever", code: exitUsage, unknown: true},
		{name: "dead with digit", args: "sc2demu-master", code: exitUsage, unknown: true},
		{name: "hex prefix", args: a[:8], events: "A1 A2"},
		{name: "missing prefix", args: "12345678", code: exitUsage, unknown: true},
		{name: "subagent", args: "acompact-1234", events: "S1 S2"},
		{name: "subagent prefix", args: "acompact", events: "S1 S2"},
		{name: "double id", args: "id:id:lead", code: exitUsage, unknown: true},
		{name: "subagent line", args: "acompact:1", events: "S1"},
		{name: "subagent range", args: "acompact:1-2", events: "S1 S2"},
		{name: "id subagent range", args: "id:acompact-1234:1-2", events: "S1 S2"},
		{name: "dash", args: "id:1-2", liveB: "id", events: "B1 B2"},
		{name: "dots", args: "id:1..2", liveB: "id", events: "B1 B2"},
		{name: "list", args: "id:1,2", liveB: "id", events: "B1 B2"},
		{name: "collision session", args: a[:8], liveB: a[:8], events: "B1 B2"},
		{name: "collision line", args: a[:8] + ":1", liveB: a[:8], events: "B1"},
		{name: "collision group", args: a[:8] + ":1-2 " + a + ":1", liveB: a[:8], events: "B1 B2 A1"},
		{name: "collision dirty line", args: a + ":1", liveB: a, events: "B1", dirty: true, refuseTail: true},
		{name: "collision dirty range", args: a + ":1-2", liveB: a, events: "B1 B2", dirty: true, refuseTail: true},
		{name: "double id group", args: "id:id:lead:1-2 lead:1", code: exitUsage, events: "A1"},
		{name: "broken id", args: "id:" + a + ":1", broken: true, events: "A1"},
		{name: "broken line", args: a + ":1", broken: true, events: "A1"},
		{name: "broken range", args: a + ":1-2", broken: true, events: "A1 A2"},
		{name: "broken id range", args: "id:" + a + ":1-2", broken: true, events: "A1 A2"},
		{name: "unresolved after tail", args: a + ":2 goneforever:1", code: exitUsage, events: "A2", unloaded: true, refuseTail: true},
		{name: "unresolved before group", args: "goneforever:1 " + a + ":1-2", code: exitUsage, events: "A1 A2", unloaded: true, refuseTail: true},
		{name: "path range", args: "PATH:1-2", events: "A1 A2"},
		{name: "id path list", args: "id:PATH:1,2", events: "A1 A2"},
		{name: "tail control", args: a + ":1-2", events: "A1 A2", unloaded: true, opens: 1},
		{name: "prefixed tail", args: "id:" + a + ":2", events: "A2", unloaded: true, refuseTail: true},
		{name: "removed latest line", args: a + ":2", events: "A2", removeLatest: true, refuseTail: true},
		{name: "removed latest range", args: a + ":1-2", events: "A1 A2", removeLatest: true, sameMTime: true, refuseTail: true},
		{name: "ambiguous session", args: a, duplicate: true, code: exitUsage},
		{name: "ambiguous id session", args: "id:" + a, duplicate: true, code: exitUsage},
		{name: "broken missing session", args: "goneforever", broken: true, code: exitRead},
		{name: "broken missing ref", args: "goneforever:1", broken: true, code: exitRead},
		{name: "invalid range", args: "id:lead:0-1", liveB: "lead:0-1", code: exitUsage, diagnostic: "line number must be between"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := fakeHome(t)
			lines := func(prefix string) []string {
				return []string{userRecord("2026-10-25T10:00:00Z", "event-"+prefix+"1"), userRecord("2026-10-25T10:00:01Z", "event-"+prefix+"2")}
			}
			parent := writeReviewClaude(t, e, "-home-x-a", a, lines("A")...)
			other := writeReviewClaude(t, e, "-home-x-b", b, lines("B")...)
			sub := filepath.Join(strings.TrimSuffix(parent, ".jsonl"), "subagents", "agent-acompact-1234.jsonl")
			writeWorkFile(t, sub, lines("S"))
			registry := filepath.Join(e.home, ".claude", "sessions")
			if tc.liveB != "" {
				nameLiveSession(t, e.home, tc.liveB, b)
				// Keep both synthetic records alive with the test process.
				mustDo(t, os.Rename(filepath.Join(registry, fmt.Sprintf("%d.json", os.Getpid())), filepath.Join(registry, "9999998.json")))
			}
			name := "lead"
			if tc.name == "id hyphenated" {
				name = "active-fixture"
			}
			nameLiveSession(t, e.home, name, a)
			if tc.broken {
				mustDo(t, os.WriteFile(filepath.Join(registry, "9999999.json"), []byte("{"), 0600))
			}
			paths := []string{parent, other, sub}
			unloaded := map[string]int{}
			if tc.unloaded {
				unloaded[parent] = 1
			}
			if tc.duplicate || tc.removeLatest {
				latest := writeReviewClaude(t, e, "-home-x-new", a, lines("N")...)
				paths = append(paths, latest)
				if tc.removeLatest {
					unloaded[parent], unloaded[latest] = 1, 1
				}
			}
			ch := newFakeCH(t, paths, unloaded)
			if tc.removeLatest {
				old, latest := ch.files[0], ch.files[len(ch.files)-1]
				latest.mtime = old.mtime
				if !tc.sameMTime {
					// The newer mtime must win even with the smaller file ID.
					latest.mtime = old.mtime.Add(time.Hour)
					old.id, latest.id = latest.id, old.id
				}
				mustDo(t, os.Remove(latest.path))
				paths = paths[:len(paths)-1]
			}
			if tc.dirty {
				for _, f := range ch.files[:2] {
					f.dirty, f.lines, f.evLines = 1, 0, 0
				}
			}
			srv := httptest.NewServer(ch)
			t.Cleanup(srv.Close)
			dbOnlyEnvironment(t, e, srv.URL)
			journal := filepath.Join(t.TempDir(), "journal.jsonl")
			t.Setenv("TL_SHADOW_JOURNAL", journal)
			t.Setenv("TL_SHADOW_RATE", "0")
			args := strings.Fields(tc.args)
			for i := range args {
				args[i] = strings.ReplaceAll(args[i], "PATH", parent)
			}
			openCount := watchTranscriptOpenCount(t, paths...)
			var out, stderr bytes.Buffer
			code := start(args, e.now, &out, &stderr)
			opens := openCount()
			var tails []string
			var records []shadowRecord
			if _, err := os.Stat(journal); !errors.Is(err, os.ErrNotExist) {
				records = readShadowRecords(t, journal)
				for _, rec := range records {
					tails = append(tails, rec.Tail...)
				}
			}
			if tc.code == exitRead && (len(records) != 1 || len(records[0].Refused) == 0 || records[0].DBCode != exitRead) {
				t.Errorf("missing read refusal: %+v", records)
			}
			t.Setenv("TL_BACKEND", backendFiles)
			var fileOut, fileErr bytes.Buffer
			fileCode := start(args, e.now, &fileOut, &fileErr)
			events := func(s string) string {
				var found []string
				for _, part := range strings.Split(s, "event-")[1:] {
					found = append(found, part[:min(2, len(part))])
				}
				return strings.Join(found, " ")
			}
			e.backend = backendDB
			innerCode, innerOut, innerErr := runTL(t, e, args...)
			t.Logf("files=%d[%s] db-only=%d[%s] equal=%t opens=%d tail=%d db=%d[%s]", fileCode, events(fileOut.String()), code, events(out.String()), code == fileCode && out.String() == fileOut.String(), opens, len(tails), innerCode, events(innerOut))
			if fileCode != tc.code || events(fileOut.String()) != tc.events || tc.events == "" && fileOut.Len() != 0 {
				t.Errorf("files: exit=%d stdout=%q stderr=%q", fileCode, fileOut.String(), fileErr.String())
			}
			if tc.diagnostic != "" && (!strings.Contains(fileErr.String(), tc.diagnostic) || !strings.Contains(stderr.String(), tc.diagnostic) || !strings.Contains(innerErr, tc.diagnostic)) {
				t.Errorf("want %q in stderr, files=%q db-only=%q db=%q", tc.diagnostic, fileErr.String(), stderr.String(), innerErr)
			}
			if innerCode != fileCode || innerOut != fileOut.String() {
				t.Errorf("internal db differs from files: exit=%d stdout=%q stderr=%q", innerCode, innerOut, innerErr)
			}
			wantCode, wantOut := fileCode, fileOut.String()
			if tc.refuseTail {
				// Files can read these lines. The database must refuse the entire tail request.
				wantCode, wantOut = exitUsage, ""
			}
			if code != wantCode || out.String() != wantOut || tc.unknown && !strings.Contains(stderr.String(), "unknown SESSION") {
				t.Errorf("db-only: exit=%d stdout=%q stderr=%q, files=(%d,%q)", code, out.String(), stderr.String(), fileCode, fileOut.String())
			}
			if opens != tc.opens || len(tails) != tc.opens || len(tails) == 1 && (!strings.Contains(tails[0], "id="+a+" ") || !strings.Contains(tails[0], parent) || !strings.HasSuffix(tails[0], "lines=2")) {
				t.Errorf("opens=%d tail=%v", opens, tails)
			}
		})
	}
}

func TestDBOnlyRepeatedIDBeforeDatabaseLookup(t *testing.T) {
	e := fakeHome(t)
	ch := newFakeCH(t, nil, nil)
	ch.fail = map[string]bool{"files": true}
	srv := httptest.NewServer(ch)
	defer srv.Close()
	dbOnlyEnvironment(t, e, srv.URL)
	for _, arg := range []string{"id:id:lead", "id:id:lead:1-2"} {
		var out, stderr bytes.Buffer
		code := start([]string{arg}, e.now, &out, &stderr)
		if code != exitUsage || out.Len() != 0 || !strings.Contains(stderr.String(), "unknown SESSION") || len(ch.requests()) != 0 {
			t.Fatalf("%s: exit=%d stdout=%q stderr=%q queries=%v", arg, code, out.String(), stderr.String(), ch.requests())
		}
	}
}

func TestSplitRefsKeepsIDPrefixedLineAndRangeRefs(t *testing.T) {
	for _, tc := range []struct {
		arg        string
		first, end int
	}{
		{arg: "id:7f7f7f7f-0000-4000-8000-000000000001:12", first: 12, end: 12},
		{arg: "id:acompact-1234:2-5", first: 2, end: 5},
	} {
		refs, err := splitRefs([]string{tc.arg})
		if err != nil || len(refs) != tc.end-tc.first+1 {
			t.Fatalf("splitRefs(%q) = (%+v, %v), want REF lines %d-%d", tc.arg, refs, err, tc.first, tc.end)
		}
		for i, ref := range refs {
			if ref.line != tc.first+i {
				t.Fatalf("splitRefs(%q) line %d = %d, want %d", tc.arg, i, ref.line, tc.first+i)
			}
		}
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
			if len(records) != 1 || len(records[0].Refused) == 0 || records[0].DBCode != code || strings.Join(records[0].Args, " ") != strings.Join(args, " ") {
				t.Fatalf("refusal journal must contain exactly one record with full args: %+v", records)
			}
			if strings.Contains(tc.name, "ambiguous") {
				dbErr := stderr.String()
				t.Setenv("TL_BACKEND", backendFiles)
				var fileOut, fileErr bytes.Buffer
				fileCode := start(args, e.now, &fileOut, &fileErr)
				t.Setenv("TL_BACKEND", backendDBOnly)
				var dbDetails, fileDetails []string
				for line := range strings.SplitSeq(dbErr, "\n") {
					if strings.Contains(line, " is ambiguous: ") {
						dbDetails = append(dbDetails, line)
					}
				}
				for line := range strings.SplitSeq(fileErr.String(), "\n") {
					if strings.Contains(line, " is ambiguous: ") {
						fileDetails = append(fileDetails, line)
					}
				}
				if fileCode != code || fileOut.String() != out.String() || strings.Join(fileDetails, "\n") != strings.Join(dbDetails, "\n") {
					t.Errorf("ambiguous refusal differs by backend: db-only=(%d,%q,%q), files=(%d,%q,%q)", code, out.String(), dbDetails, fileCode, fileOut.String(), fileDetails)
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
	if len(records) != 1 || len(records[0].Refused) == 0 {
		t.Fatalf("query failure journal: %+v", records)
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
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	t.Setenv("TL_SHADOW_RATE", "0")
	openCount := watchTranscriptOpenCount(t, paths[1])
	for _, tc := range []struct {
		ref  string
		want string
	}{
		{fmt.Sprintf("%s:%d", dbOtherSession, len(ch.files[1].raw)), "Готово и хвост"},
		{fmt.Sprintf("%s:%d-%d", dbOtherSession, len(ch.files[1].raw)-2, len(ch.files[1].raw)), "Готово и хвост"},
	} {
		if err := os.Remove(journal); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		code := start([]string{tc.ref}, e.now, &out, &stderr)
		opens := openCount()
		if code != 0 || !strings.Contains(out.String(), tc.want) || opens != 1 {
			t.Fatalf("live full-ID tail failed for %q: exit=%d stdout=%q stderr=%q opens=%d", tc.ref, code, out.String(), stderr.String(), opens)
		}
		records := readShadowRecords(t, journal)
		if len(records) != 1 || len(records[0].Tail) == 0 || len(records[0].Refused) != 0 || records[0].DBCode != code ||
			!strings.Contains(strings.Join(records[0].Tail, "\n"), "id="+dbOtherSession+" ") {
			t.Fatalf("live tail journal: %+v", records)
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
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	t.Setenv("TL_SHADOW_RATE", "0")
	opens := watchTranscriptOpenCount(t, paths[1])
	line := len(f.raw)
	var out, stderr bytes.Buffer
	code := start([]string{fmt.Sprintf("%s:%d", dbOtherSession, line)}, e.now, &out, &stderr)
	if code != 0 || out.Len() == 0 || opens() != 1 || strings.Contains(stderr.String(), "loaded in part") {
		t.Fatalf("dirty live tail did not use the live-tail path: exit=%d stdout=%q stderr=%q opens=%d", code, out.String(), stderr.String(), opens())
	}
	records := readShadowRecords(t, journal)
	if len(records) != 1 || len(records[0].Tail) != 1 || len(records[0].Refused) != 0 || records[0].DBCode != code ||
		!strings.Contains(records[0].Tail[0], "id="+dbOtherSession+" ") {
		t.Fatalf("dirty live-tail journal: %+v", records)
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
			journal := filepath.Join(t.TempDir(), "journal.jsonl")
			t.Setenv("TL_SHADOW_JOURNAL", journal)
			t.Setenv("TL_SHADOW_RATE", "0")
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
			if _, err := os.Stat(journal); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("successful dirty read unexpectedly journaled a refusal: stat error=%v", err)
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
		{name: "rewind all", args: func(_ string) []string {
			return []string{"--all", "--since", "2026-10-25T00:00:00Z", "--until", "2026-10-26T00:00:00Z"}
		}},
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
			journal := filepath.Join(t.TempDir(), "journal.jsonl")
			t.Setenv("TL_SHADOW_JOURNAL", journal)
			t.Setenv("TL_SHADOW_RATE", "0")
			args := tc.args(dbOtherSession)
			var out, stderr bytes.Buffer
			code := start(args, e.now, &out, &stderr)
			if code != exitUsage || out.Len() != 0 || !strings.Contains(stderr.String(), "transcript is loaded in part") {
				t.Fatalf("dirty file without loaded lines was not refused: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
			records := readShadowRecords(t, journal)
			if len(records) != 1 || len(records[0].Refused) == 0 || records[0].DBCode != code {
				t.Fatalf("dirty partial refusal journal: %+v", records)
			}
		})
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
			journal := filepath.Join(t.TempDir(), "journal.jsonl")
			t.Setenv("TL_SHADOW_JOURNAL", journal)
			t.Setenv("TL_SHADOW_RATE", "0")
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
				if _, err := os.Stat(journal); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("successful dirty REF journaled a refusal: stat error=%v", err)
				}
			} else {
				records := readShadowRecords(t, journal)
				if len(records) != 1 || len(records[0].Refused) == 0 || records[0].DBCode != exitUsage {
					t.Fatalf("dirty REF without loaded lines was not journaled: %+v", records)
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
			journal := filepath.Join(t.TempDir(), "journal.jsonl")
			t.Setenv("TL_SHADOW_JOURNAL", journal)
			t.Setenv("TL_SHADOW_RATE", "0")
			opened := watchTranscriptOpens(t, paths[1])
			var out, stderr bytes.Buffer
			code := start([]string{ref}, e.now, &out, &stderr)
			if code == 0 || out.Len() != 0 || opened() {
				t.Fatalf("invalid tail REF was read: exit=%d stdout=%q stderr=%q opened=%v", code, out.String(), stderr.String(), opened())
			}
			records := readShadowRecords(t, journal)
			if len(records) != 1 || len(records[0].Refused) == 0 || len(records[0].Tail) != 0 {
				t.Fatalf("invalid tail refusal journal: %+v", records)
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
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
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
	records := readShadowRecords(t, journal)
	if len(records) != 1 || len(records[0].Tail) != 1 || !strings.Contains(records[0].Tail[0], latest) {
		t.Fatalf("latest copy tail journal: %+v", records)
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

	t.Setenv("TL_BACKEND", backendFiles)
	var filesOut, filesErr bytes.Buffer
	filesCode := start([]string{ref}, e.now, &filesOut, &filesErr)
	t.Setenv("TL_BACKEND", backendDBOnly)
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	opened := watchTranscriptOpens(t, path)
	var dbOut, dbErr bytes.Buffer
	dbCode := start([]string{ref}, e.now, &dbOut, &dbErr)
	if dbCode != filesCode || dbCode != exitNone || dbOut.String() != filesOut.String() || !strings.Contains(dbOut.String(), "event after service line") || !strings.Contains(dbOut.String(), "no event") {
		t.Fatalf("tail range across service line differs from files: db exit=%d stdout=%q stderr=%q; files exit=%d stdout=%q stderr=%q",
			dbCode, dbOut.String(), dbErr.String(), filesCode, filesOut.String(), filesErr.String())
	}
	if !opened() {
		t.Fatalf("tail file was not read: opened=%v", opened())
	}
	records := readShadowRecords(t, journal)
	if len(records) != 1 || len(records[0].Refused) != 0 || len(records[0].Tail) != 1 || !strings.Contains(records[0].Tail[0], "lines=2,3") {
		t.Fatalf("service line range journal: %+v", records)
	}
}

func TestDBOnlyLiveTailRejectsLinesPastEOF(t *testing.T) {
	for _, tc := range []struct {
		name  string
		refs  func(int) string
		mixed bool
	}{
		{name: "single", refs: func(last int) string { return fmt.Sprintf("%s:%d", dbOtherSession, last+1) }},
		{name: "list", refs: func(last int) string { return fmt.Sprintf("%s:%d,%d", dbOtherSession, last+1, last+2) }},
		{name: "range", refs: func(last int) string { return fmt.Sprintf("%s:%d-%d", dbOtherSession, last+1, last+2) }},
		{name: "mixed list", refs: func(last int) string { return fmt.Sprintf("%s:%d,%d", dbOtherSession, last, last+1) }, mixed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, paths, unloaded := dbCorpus(t)
			unloaded[paths[1]] = 1
			ch := newFakeCH(t, paths, unloaded)
			srv := httptest.NewServer(ch)
			t.Cleanup(srv.Close)
			dbOnlyEnvironment(t, e, srv.URL)
			nameLiveSession(t, e.home, "active-eof", dbOtherSession)
			journal := filepath.Join(t.TempDir(), "journal.jsonl")
			t.Setenv("TL_SHADOW_JOURNAL", journal)
			t.Setenv("TL_SHADOW_RATE", "0")
			opened := watchTranscriptOpens(t, paths[1])
			last := len(ch.files[1].raw)
			var out, stderr bytes.Buffer
			code := start([]string{tc.refs(last)}, e.now, &out, &stderr)
			if code != exitUsage || !opened() {
				t.Fatalf("past-EOF tail line was not refused: exit=%d stdout=%q stderr=%q opened=%v", code, out.String(), stderr.String(), opened())
			}
			records := readShadowRecords(t, journal)
			wantTail := 0
			if tc.mixed {
				wantTail = 1
			}
			if len(records) != 1 || len(records[0].Refused) == 0 || len(records[0].Tail) != wantTail || records[0].DBCode != code {
				t.Fatalf("past-EOF tail journal: %+v", records)
			}
			if tc.mixed && !strings.Contains(records[0].Tail[0], fmt.Sprintf("lines=%d", last)) {
				t.Fatalf("mixed refs did not retain the existing tail line: %+v", records[0].Tail)
			}
		})
	}
}

func TestDBOnlyFullUUIDCodexRefMatchesFiles(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	id := "0199aaaa-0000-7000-8000-000000000001"
	ref := id + ":5"
	t.Setenv("TL_BACKEND", backendFiles)
	var filesOut, filesErr bytes.Buffer
	filesCode := start([]string{ref}, e.now, &filesOut, &filesErr)
	t.Setenv("TL_BACKEND", backendDBOnly)
	var dbOut, dbErr bytes.Buffer
	dbCode := start([]string{ref}, e.now, &dbOut, &dbErr)
	if dbCode != filesCode || dbOut.String() != filesOut.String() || !strings.Contains(filesOut.String(), "out exec") {
		t.Fatalf("full UUID Codex REF differs from files or lost exec context: db exit=%d stdout=%q stderr=%q; files exit=%d stdout=%q stderr=%q",
			dbCode, dbOut.String(), dbErr.String(), filesCode, filesOut.String(), filesErr.String())
	}
}

func TestDBOnlyJournalRefusedAndNumericTailLinesAreArrays(t *testing.T) {
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	refusals := []string{"first reason", "second reason"}
	tails := []dbOnlyTail{}
	e := env{home: t.TempDir(), backend: backendDBOnly, refusals: &refusals, tails: &tails}
	addDBOnlyTail(e, dbOnlyTail{id: dbOtherSession, path: "/transcript.jsonl", evLines: 8, lines: []int{10}})
	addDBOnlyTail(e, dbOnlyTail{id: dbOtherSession, path: "/transcript.jsonl", evLines: 8, lines: []int{9}})
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	journalDBOnly([]string{dbOtherSession + ":9,10"}, e, exitUsage, &bytes.Buffer{})
	data, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(data), &row); err != nil {
		t.Fatal(err)
	}
	var gotRefused []string
	if err := json.Unmarshal(row["refused"], &gotRefused); err != nil || !slices.Equal(gotRefused, refusals) {
		t.Fatalf("refused must be an ordered array: got %s err=%v", row["refused"], err)
	}
	var gotTail []string
	if err := json.Unmarshal(row["tail"], &gotTail); err != nil || len(gotTail) != 1 || !strings.HasSuffix(gotTail[0], "lines=9,10") {
		t.Fatalf("tail must be an array with numeric line ordering: got %s err=%v", row["tail"], err)
	}
}

func TestDBOnlyRangeRefusalsAreCombinedInOneJournalRow(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	t.Setenv("TL_SHADOW_RATE", "0")
	args := []string{t.TempDir() + ":1", dbOtherSession + ":99999999"}
	var out, stderr bytes.Buffer
	code := start(args, e.now, &out, &stderr)
	if code == 0 || out.Len() != 0 {
		t.Fatalf("invalid range accepted: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
	records := readShadowRecords(t, journal)
	if len(records) != 1 || records[0].DBCode != code || len(records[0].Refused) != 2 {
		t.Fatalf("distinct causes were not combined into one row: %+v stderr=%q", records, stderr.String())
	}
}

func TestDBOnlySuccessfulCallDoesNotJournal(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	srv := httptest.NewServer(ch)
	t.Cleanup(srv.Close)
	dbOnlyEnvironment(t, e, srv.URL)
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	t.Setenv("TL_SHADOW_RATE", "0")
	var out, stderr bytes.Buffer
	code := start([]string{"--all", "--grep", "needle"}, e.now, &out, &stderr)
	if code != 0 {
		t.Fatalf("successful database query failed: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
	if _, err := os.Stat(journal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successful call wrote a refusal journal: stat err=%v", err)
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
	if len(records) != 1 || len(records[0].Refused) == 0 || records[0].DBCode != code || strings.Join(records[0].Args, " ") != wantArgs || strings.Contains(strings.Join(records[0].Args, " "), dbOnlySyntheticKey) {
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
	if code != exitUsage || out.Len() != 0 || !strings.Contains(stderr.String(), "shadow journal:") || !strings.Contains(stderr.String(), "unknown SESSION") {
		t.Fatalf("journal write failure lost or changed refusal: exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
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
			if rec.Primary != backendDBOnly || len(rec.Refused) == 0 || rec.DBCode != code || strings.Join(rec.Args, " ") != "--all --grep needle" {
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

func watchTranscriptOpenCount(t *testing.T, paths ...string) func() int {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	for _, path := range paths {
		if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_CLOSE_NOWRITE); err != nil {
			t.Fatal(err)
		}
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
