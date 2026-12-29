package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/proc"
	"github.com/aiseeq/akit/v2/session"
	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

func TestDBFilePredicateCarriesProjectCWDAndLiveSession(t *testing.T) {
	project := &dbPath{opts: options{all: true, codex: true, project: "akit"}}
	w := project.allFilePredicate()
	if !strings.Contains(w.sql, "position(cwd, {project:String}) > 0") {
		t.Fatalf("codex project predicate omits stored cwd: %s", w.sql)
	}

	home := t.TempDir()
	stat, err := proc.ReadStat("/proc", os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	alive := session.Info{Pid: os.Getpid(), SessionID: "0199aaaa-0000-7000-8000-000000000001", ProcStart: stat.Start, Name: "live-name"}
	registry := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(alive)
	if err := os.WriteFile(filepath.Join(registry, fmt.Sprintf("%d.json", alive.Pid)), data, 0o600); err != nil {
		t.Fatal(err)
	}
	d := &dbPath{opts: options{args: []string{"live-name"}}, e: env{home: home}}
	w, err = d.sessionFilePredicate()
	if err != nil {
		t.Fatal(err)
	}
	if w.params["find_id_0"] != alive.SessionID || !strings.Contains(w.sql, "startsWith(session") {
		t.Fatalf("live name predicate = SQL %q params %v", w.sql, w.params)
	}
}

func TestDBSessionFilePredicateCopiesAndDeduplicatesArgs(t *testing.T) {
	args := []string{"aaaa1111:1", "bbbb2222:1", "aaaa1111:2"}
	before := slices.Clone(args)
	d := &dbPath{opts: options{args: args}, e: env{home: t.TempDir()}}
	w, err := d.sessionFilePredicate()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(args, before) {
		t.Fatalf("session predicate changed args: %v; want %v", args, before)
	}
	if w.params["find_id_0"] != "aaaa1111" || w.params["find_id_1"] != "bbbb2222" || len(w.params) != 2 {
		t.Fatalf("session predicate params = %v; want unique ids in first-seen order", w.params)
	}
}

func TestDBShortLinksUseNamesOutsideFilteredFiles(t *testing.T) {
	t.Parallel()
	e, paths, unloaded := dbCorpus(t)
	extra := writeReviewClaude(t, e, "-home-x-other", "01a20453-0000-4000-8000-000000000099", userRecord("2026-11-24T10:00:00.000Z", "outside"))
	extra2 := writeReviewClaude(t, e, "-home-x-other", "01a20453-0000-4000-8000-000000000098", userRecord("2026-11-24T10:00:00.000Z", "outside two"))
	ch := newFakeCH(t, append(paths, extra, extra2), unloaded)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	c, err := newCHClient(srv.URL, "tr")
	if err != nil {
		t.Fatal(err)
	}
	d := &dbPath{c: c, ctx: context.Background()}
	shown := []source{{Path: extra, ID: "01a20453"}}
	names, err := d.linkNames(shown)
	if err != nil {
		t.Fatal(err)
	}
	wantNames := []string{extra2, extra}
	slices.Sort(names)
	if !slices.Equal(names, wantNames) {
		t.Fatalf("link names = %v, want both colliding names %v", names, wantNames)
	}
	want := sourceLinkIDs(shown, shown, names, e.home, nil)[extra]
	withoutExtra2 := sourceLinkIDs(shown, shown, []string{extra}, e.home, nil)[extra]
	if want == "01a20453:" || !strings.Contains(want, "-") || want == withoutExtra2 {
		t.Fatalf("link id %q did not use both full database names (without second name: %q)", want, withoutExtra2)
	}
}

func TestDBResultUsesNamesOutsideFilteredFiles(t *testing.T) {
	t.Parallel()
	e, paths, unloaded := dbCorpus(t)
	extra := writeReviewClaude(t, e, "-home-x-other", "1a2b3c4d-1111-4111-8111-111111111111",
		userRecord("2026-10-25T10:00:00.000Z", "outside project"))
	ch := newFakeCH(t, append(paths, extra), unloaded)
	e.serve(t, ch)
	args := []string{"--all", "--project", "-home-x-proj", "--role", "all", "--max", "0"}
	code, out, stderr := runTL(t, e, args...)
	if code != 0 || !strings.Contains(out, "1a2b3c4d-0:") || strings.Contains(out, "outside project") {
		t.Fatalf("filtered link ids: exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	for _, path := range []string{"/home/x/proj", "/home/x/proj/"} {
		args[2] = path
		if _, byPath, stderr := runTL(t, e, args...); byPath != out {
			t.Errorf("--project %s: stdout=%q stderr=%q, want %q", path, byPath, stderr, out)
		}
	}
}

func TestDBResultAvoidsLiveSessionLinkNames(t *testing.T) {
	t.Parallel()
	e, paths, unloaded := dbCorpus(t)
	stat, err := proc.ReadStat("/proc", os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	info := session.Info{Pid: os.Getpid(), SessionID: "0199aaaa-0000-7000-8000-000000000001", ProcStart: stat.Start, Name: sessionID[:8]}
	registry := filepath.Join(e.home, ".claude", "sessions")
	if err := os.MkdirAll(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, fmt.Sprintf("%d.json", info.Pid)), data, 0o600); err != nil {
		t.Fatal(err)
	}
	ch := newFakeCH(t, paths, unloaded)
	e.serve(t, ch)
	args := []string{"--all", "--role", "all", "--max", "0"}
	code, out, stderr := runTL(t, e, args...)
	if code != 0 || !strings.Contains(out, "1a2b3c4d-:") || strings.Contains(out, " 1a2b3c4d:") {
		t.Fatalf("live-name links: exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
}

func TestDBCodexProjectUsesRolloutCWD(t *testing.T) {
	t.Parallel()
	e, paths, unloaded := dbCorpus(t)
	rollout := filepath.Join(e.home, ".local", "state", "worker", "w2", "codex", "sessions", "2026", "11", "24",
		"rollout-2026-11-24T10-00-00-0199cccc-0000-7000-8000-000000000003.jsonl")
	writeWorkFile(t, rollout, []string{
		`{"timestamp":"2026-11-24T10:00:00.000Z","type":"session_meta","payload":{"id":"0199cccc","cwd":"/work/akit"}}`,
		`{"timestamp":"2026-11-24T10:00:01.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"codex project match"}]}}`,
	})
	probeServe(t, &e, append(paths, rollout), unloaded)
	for _, project := range []string{"akit", "/work/akit", "/work/akit/"} {
		checkDBOutput(t, e, 0, "codex project match", "", "--all", "--codex", "--project", project, "--role", "all", "--max", "0")
	}
}

func TestDBFindUsesSharedEventResolver(t *testing.T) {
	home := t.TempDir()
	projects := filepath.Join(home, ".claude", "projects", "-home-akit")
	if err := os.MkdirAll(projects, 0o700); err != nil {
		t.Fatal(err)
	}
	id := "00000077-0000-4000-8000-000000000077"
	path := filepath.Join(projects, id+".jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stat, err := proc.ReadStat("/proc", os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	info := session.Info{Pid: os.Getpid(), SessionID: id, ProcStart: stat.Start, Name: "live-name"}
	registry := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, fmt.Sprintf("%d.json", info.Pid)), data, 0o600); err != nil {
		t.Fatal(err)
	}
	d := &dbPath{e: env{home: home}, files: map[string]*dbFile{path: {path: path, session: id[:8]}}}
	for _, name := range []string{"live-name", id[:8]} {
		got, err := d.find(name)
		if err != nil || got != path {
			t.Errorf("find %q = %q, %v; want %q", name, got, err, path)
		}
	}
}

func TestDBFindSkipsGoneIDPrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gone-00000000-0000-4000-8000-000000000001.jsonl")
	d := &dbPath{e: env{home: t.TempDir()}, files: map[string]*dbFile{path: {path: path, name: "gone-session", session: "gone0000"}}}
	if got, err := d.find("gone0000"); err != nil || got != path {
		t.Fatalf("gone file lookup = %q, %v; want database path %q", got, err, path)
	}
}

func TestDBFindRejectsShortIDsAndUnloadedLiveSessions(t *testing.T) {
	d := &dbPath{e: env{home: t.TempDir()}, files: map[string]*dbFile{}}
	if _, err := d.find("abc"); err == nil || !strings.Contains(err.Error(), "at least 6") {
		t.Fatalf("short id error = %v", err)
	}
}

func TestDBUnloadedLiveSessionRefused(t *testing.T) {
	t.Parallel()
	e, paths, unloaded := dbCorpus(t)
	writeWorkFile(t, paths[0], []string{userRecord("2026-10-25T10:00:00.000Z", "synthetic live session")})
	stat, err := proc.ReadStat("/proc", os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	info := session.Info{Pid: os.Getpid(), SessionID: sessionID, ProcStart: stat.Start, Name: "active-fixture"}
	registry := filepath.Join(e.home, ".claude", "sessions")
	if err := os.MkdirAll(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, fmt.Sprintf("%d.json", info.Pid)), data, 0o600); err != nil {
		t.Fatal(err)
	}
	ch := newFakeCH(t, paths, unloaded)
	ch.files = ch.files[1:]
	e.serve(t, ch)
	code, out, stderr := runTL(t, e, "active-fixture", "--role", "all")
	if code != exitUsage || out != "" || !strings.Contains(stderr, "not loaded in the database") {
		t.Fatalf("unloaded live session: exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
}

func TestDBTranscriptMissingFromFilesRefusedForAllSessionForms(t *testing.T) {
	t.Parallel()
	e, paths, unloaded := dbCorpus(t)
	e.sessionID = sessionID
	stat, err := proc.ReadStat("/proc", os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	info := session.Info{Pid: os.Getpid(), SessionID: sessionID, ProcStart: stat.Start, Name: "active-fixture"}
	registry := filepath.Join(e.home, ".claude", "sessions")
	if err := os.MkdirAll(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, fmt.Sprintf("%d.json", info.Pid)), data, 0o600); err != nil {
		t.Fatal(err)
	}
	ch := newFakeCH(t, paths, unloaded)
	ch.files = ch.files[1:]
	e.serve(t, ch)

	for _, args := range [][]string{
		{sessionID[:8], "--role", "all"},
		{paths[0], "--role", "all"},
		{"--role", "all"},
	} {
		code, out, warning := runTL(t, e, args...)
		if code != exitUsage || out != "" || !strings.Contains(warning, "database:") {
			t.Errorf("%q: exit=%d stdout=%q stderr=%q", args, code, out, warning)
		}
	}
}

func TestDBRetentionBoundaryAt89Days(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	path := "/p/session.jsonl"
	src := source{Path: path}
	files := map[string]*dbFile{path: {path: path, first: now.Add(-90 * 24 * time.Hour)}}
	if !dbRetentionExceeded(options{}, []source{src}, files, now) {
		t.Fatal("old session stayed on the database path")
	}
	files[path].first = now.Add(-88 * 24 * time.Hour)
	if dbRetentionExceeded(options{}, []source{src}, files, now) {
		t.Fatal("recent session refused")
	}
	if !dbRetentionExceeded(options{since: now.Add(-90 * 24 * time.Hour)}, nil, nil, now) {
		t.Fatal("old --since window stayed on the database path")
	}
}

func TestDBRetentionTreatsZeroFirstTimestampAsUnknown(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	path := "/p/empty.jsonl"
	if dbRetentionExceeded(options{}, []source{{Path: path}}, map[string]*dbFile{path: {path: path}}, now) {
		t.Fatal("unknown first timestamp caused retention refusal")
	}
}

func TestDBEmptyFilesRowKeepsZeroFirstTimestampUnknown(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	now := time.Now()
	path := filepath.Join(e.home, ".claude", "projects", "-home-empty", "empty-00000000-0000-4000-8000-000000000001.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	probeServe(t, &e, []string{path}, nil)
	c, err := e.client()
	if err != nil {
		t.Fatal(err)
	}
	d := &dbPath{c: c, ctx: context.Background(), opts: options{all: true}, e: env{home: e.home, now: now}}
	if err := d.loadFiles(); err != nil {
		t.Fatal(err)
	}
	if !d.files[path].first.IsZero() || dbRetentionExceeded(options{}, []source{{Path: path}}, d.files, now) {
		t.Fatalf("empty files first=%v triggered retention refusal", d.files[path].first)
	}
}

func probeServe(t *testing.T, e *env, paths []string, unloaded map[string]int) {
	t.Helper()
	ch := newFakeCH(t, paths, unloaded)
	for _, f := range ch.files {
		if f.loaded.Year() < 2000 { // fake: no loaded line gives no load time
			f.loaded = time.Now()
		}
	}
	e.serve(t, ch)
}

// A codex rollout with a line that is not JSON and message events: the stored bad lines are parsed again.
func TestProbeCodexBadLineWithMessageEvents(t *testing.T) {
	t.Parallel()
	e, paths, unloaded := dbCorpus(t)
	rollout := filepath.Join(e.home, ".local", "state", "worker", "w1", "codex", "sessions", "2026", "10", "25",
		"rollout-2026-10-25T11-00-00-0199bbbb-0000-7000-8000-000000000002.jsonl")
	writeWorkFile(t, rollout, []string{
		`{"timestamp":"2026-10-25T11:00:00.000Z","type":"session_meta","payload":{"id":"0199bbbb","cwd":"/w"}}`,
		`{"timestamp":"2026-10-25T11:00:01.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"бриф sub"}]}}`,
		`not json at all`,
		`{"timestamp":"2026-10-25T11:00:02.000Z","type":"event_msg","payload":{"type":"user_message","message":"привет sub"}}`,
		`{"timestamp":"2026-10-25T11:00:03.000Z","type":"event_msg","payload":{"type":"agent_message","message":"ответ sub"}}`,
	})
	probeServe(t, &e, append(paths, rollout), unloaded)
	checkDBOutput(t, e, 0, "ответ sub", "", "--all", "--codex", "--role", "all", "--max", "0")
	checkDBOutput(t, e, 0, "привет sub", "", "--all", "--codex", "--grep", "sub", "--max", "0")
}

// Raw line accounting includes a bad line after the last stored event line.
func TestProbeBadRawLinePastLastEvent(t *testing.T) {
	t.Parallel()
	e, paths, unloaded := dbCorpus(t)
	p := writeReviewClaude(t, e, "-home-x-proj", "4b4b4b4b-0000-4000-8000-000000000008",
		userRecord("2026-10-25T10:20:00.000Z", "stored event sub"),
		`not json needle`)
	ch := newFakeCH(t, append(paths, p), unloaded)
	for _, f := range ch.files {
		if f.path == p {
			f.evLines = 1
		}
	}
	e.serve(t, ch)
	checkDBOutput(t, e, 0, "unparsable line", "", "--all", "--grep", "needle", "--max", "0")
}

// A Claude transcript with a bad line among records, no grep and grep.
func TestProbeClaudeBadLines(t *testing.T) {
	t.Parallel()
	e, paths, unloaded := dbCorpus(t)
	p := writeReviewClaude(t, e, "-home-x-proj", "4a4a4a4a-0000-4000-8000-000000000008",
		userRecord("2026-10-25T10:20:00.000Z", "первая sub"),
		`{"broken": `,
		`{"type":"user","timestamp":"bad","message":{"role":"user","content":"плохое время sub"}}`,
		userRecord("2026-10-25T10:20:02.000Z", "третья"))
	probeServe(t, &e, append(paths, p), unloaded)
	checkDBOutput(t, e, 0, "первая sub", "", "--all", "--role", "all", "--max", "0")
	checkDBOutput(t, e, 0, "первая sub", "третья", "--all", "--grep", "sub", "--max", "0")
	checkDBOutput(t, e, 1, "unparsable line", "", "--all", "--grep", "broken", "--max", "0")
	checkDBOutput(t, e, 0, "третья", "", "4a4a4a4a", "--role", "all")
}

// The home folder has a part named subagents: --no-subagents must keep the main transcripts.
func TestProbeHomeNamedSubagents(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	e.home = filepath.Join(e.home, "subagents", "h")
	statePath := dbStatePath(e.home)
	state := dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Unread: []transcriptdb.UnreadFile{}, Home: e.home}
	raw, _ := json.Marshal(state)
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	p := writeReviewClaude(t, e, "-home-x-proj", "5a5a5a5a-0000-4000-8000-000000000008",
		userRecord("2026-10-25T10:20:00.000Z", "главная сессия sub"))
	ch := newFakeCH(t, []string{p}, map[string]int{})
	for _, f := range ch.files {
		f.kind = "claude"
		f.parent = ""
	}
	e.serve(t, ch)
	checkDBOutput(t, e, 0, "главная сессия sub", "", "--all", "--no-subagents", "--grep", "sub", "--max", "0")
}

// An unreadable transcript with accessible metadata must remain queryable.
func TestProbeUnreadableStored(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads anything")
	}
	e, paths, unloaded := dbCorpus(t)
	p := writeReviewClaude(t, e, "-home-x-proj", "6a6a6a6a-0000-4000-8000-000000000008",
		userRecord("2026-10-25T10:20:00.000Z", "закрытый sub"))
	probeServe(t, &e, append(paths, p), unloaded)
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o600) })
	code, out, stderr := runTL(t, e, "--all", "--grep", "закрытый", "--max", "0")
	if code != 0 || !strings.Contains(out, "закрытый sub") {
		t.Fatalf("unreadable disk transcript affected database answer: code=%d out=%q stderr=%q", code, out, stderr)
	}
}

// The loader keeps the words of the user in Claude Code sessions past the event retention: a search of them alone
// stays on the database at any depth, while any other role or a Codex rollout is refused.
func TestDBRetentionKeepsClaudeUserWords(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	old := now.Add(-100 * 24 * time.Hour)
	claude := "/p/session.jsonl"
	codex := "/w/rollout-2026-08-01T10-00-00-0199aaaa-0000-7000-8000-000000000001.jsonl"
	sub := "/p/session/subagents/agent-a1.jsonl"
	files := map[string]*dbFile{claude: {path: claude, first: old}, codex: {path: codex, first: old}, sub: {path: sub, first: old}}
	userWords := map[transcript.Role]bool{transcript.User: true, transcript.Ask: true}
	for _, tc := range []struct {
		name    string
		opts    options
		sources []source
		want    bool
	}{
		{"user words of an old session", options{roles: userWords}, []source{{Path: claude}}, false},
		{"user words of an old window", options{roles: userWords, since: old}, nil, false},
		{"user and agent of an old session", options{roles: map[transcript.Role]bool{transcript.User: true, transcript.Agent: true}}, []source{{Path: claude}}, true},
		{"user words of an old rollout", options{roles: userWords, codex: true}, []source{{Path: codex}}, true},
		{"user words of an old window with codex", options{roles: userWords, codex: true, since: old}, nil, true},
		{"user words of an old window with codex-ext", options{roles: userWords, codexExt: true, since: old}, nil, true},
		{"no role filter", options{}, []source{{Path: claude}}, true},
		{"user words of an old subagent", options{roles: userWords}, []source{{Path: sub, ParentID: "session"}}, false},
		{"agent of an old subagent", options{roles: map[transcript.Role]bool{transcript.Agent: true}}, []source{{Path: sub, ParentID: "session"}}, true},
	} {
		if got := dbRetentionExceeded(tc.opts, tc.sources, files, now); got != tc.want {
			t.Errorf("%s: dbRetentionExceeded = %t, want %t", tc.name, got, tc.want)
		}
	}
}
