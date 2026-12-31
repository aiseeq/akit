package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/v2/pressure"
	"github.com/aiseeq/akit/v2/proc"
	"github.com/aiseeq/akit/v2/session"
	"github.com/aiseeq/akit/v2/timearg"
	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcript/testdata"
	"github.com/aiseeq/akit/v2/transcriptdb"
)

type dbState = transcriptdb.State

const sessionID = "1a2b3c4d-0000-4000-8000-000000000001"

// fakeHome is a home with one Claude Code transcript, the fixture of the transcript package. Nothing of it is in the
// environment of the process, so its tests can be parallel: the loader state is in the home itself, where tl looks
// without XDG_STATE_HOME, and serve gives the call its database.
func fakeHome(t *testing.T) env {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, ".claude", "projects", "-home-x-proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := testdata.Samples.ReadFile("claude.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sessionID+".jsonl"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	statePath := dbStatePath(home)
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	state, _ := json.Marshal(dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Unread: []transcriptdb.UnreadFile{}, Home: home})
	if err := os.WriteFile(statePath, state, 0o600); err != nil {
		t.Fatal(err)
	}
	return env{
		home:    home,
		now:     time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC),
		connect: noDatabase,
	}
}

// noDatabase connects to a port nothing listens on. A closed httptest server does not do for a parallel test: its port
// may be the next test's.
func noDatabase() (*chClient, error) { return newCHClient("http://127.0.0.1:1", "tr") }

// serve makes h the database of e alone, with SQL slots of its own.
func (e *env) serve(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	slots := &dbSlots{dir: t.TempDir(), count: defaultDBSlots, limits: pressure.DefaultLimits}
	e.connect = func() (*chClient, error) {
		c, err := transcriptdb.New(srv.URL, "tr")
		if err != nil {
			return nil, err
		}
		return c.WithTool("tl").WithQueryAdmission(slots.admit), nil
	}
	return srv
}

func dbStatePath(home string) string {
	return filepath.Join(home, ".local", "state", "akit", "tlfeed", "state.json")
}

func runTL(t *testing.T, e env, args ...string) (int, string, string) {
	t.Helper()
	opts, err := parseArgs(args, e.now)
	if err != nil {
		t.Fatalf("parseArgs %q: %v", args, err)
	}
	var out, errOut bytes.Buffer
	code := run(opts, e, &out, &errOut)
	errText := strings.ReplaceAll(errOut.String(), "tl: данные актуальны на "+freshnessIn(errOut.String())+"\n", "")
	return code, out.String(), errText
}

func freshnessIn(s string) string {
	const prefix = "tl: данные актуальны на "
	for line := range strings.SplitSeq(s, "\n") {
		if value, ok := strings.CutPrefix(line, prefix); ok {
			return value
		}
	}
	return "\x00"
}

func TestBackendCompatibility(t *testing.T) {
	e, paths, _ := dbCorpus(t)
	ch := newFakeCH(t, paths, nil)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	keepMask(t)
	t.Setenv("HOME", e.home)
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	t.Setenv("TL_DB_TRACE", "")
	for _, args := range [][]string{{"--all", "--grep", "needle"}, {"deadbeef:1"}, {"--bad-flag"}, {"--help"}} {
		unsetEnv(t, "TL_BACKEND")
		var out, errs bytes.Buffer
		want := start(args, e.now, &out, &errs)
		for _, value := range []string{"", "db", "db-only"} {
			t.Setenv("TL_BACKEND", value)
			var got, diag bytes.Buffer
			code := start(args, e.now, &got, &diag)
			warning := ""
			if value != "" {
				warning = "tl: TL_BACKEND is ignored since v2; tl reads only the database\n"
			}
			if code != want || got.String() != out.String() || diag.String() != warning+errs.String() {
				t.Fatalf("TL_BACKEND=%q %q: exit=%d stdout=%q stderr=%q", value, args, code, got.String(), diag.String())
			}
		}
	}
	before := len(ch.requests())
	for _, value := range []string{"files", "unknown", "DB", " db"} {
		t.Setenv("TL_BACKEND", value)
		var out, errs bytes.Buffer
		if code := start([]string{"--all"}, e.now, &out, &errs); code != exitUsage || out.Len() != 0 || errs.String() != "tl: TL_BACKEND=files was removed in v2; tl reads only the database\n" {
			t.Fatalf("TL_BACKEND=%q: exit=%d stdout=%q stderr=%q", value, code, out.String(), errs.String())
		}
	}
	if len(ch.requests()) != before {
		t.Fatal("invalid backend queried database")
	}
}

func TestReadDBStateHealth(t *testing.T) {
	home, stateHome := t.TempDir(), t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	path := filepath.Join(stateHome, "akit", "tlfeed", "state.json")
	write := func(st dbState) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	valid := dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Unread: []transcriptdb.UnreadFile{}, Home: home}
	if _, err := transcriptdb.CheckHealth(home); err == nil {
		t.Fatal("missing state accepted")
	}
	for _, tc := range []struct {
		name   string
		change func(*dbState)
	}{
		{"stale heartbeat", func(s *dbState) { s.Heartbeat = time.Now().Add(-11 * time.Minute).Format(time.RFC3339Nano) }},
		{"future heartbeat", func(s *dbState) { s.Heartbeat = time.Now().Add(2 * time.Minute).Format(time.RFC3339Nano) }},
		{"loader error", func(s *dbState) { s.Error = "insert failed" }},
		{"wrong home", func(s *dbState) { s.Home = t.TempDir() }},
		{"missing boundary", func(s *dbState) { s.DBThrough = time.Time{} }},
		{"stale boundary with fresh heartbeat", func(s *dbState) { s.DBThrough = time.Now().Add(-11 * time.Minute) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := valid
			tc.change(&st)
			write(st)
			if _, err := transcriptdb.CheckHealth(home); err == nil {
				t.Fatal("unhealthy state accepted")
			}
		})
	}
	write(valid)
	if got, err := transcriptdb.CheckHealth(home); err != nil || !got.DBThrough.Equal(valid.DBThrough) {
		t.Fatalf("valid state: %+v, %v", got, err)
	}
}

func TestUnhealthyDBStateRefusesWithoutReadingFiles(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	statePath := dbStatePath(e.home)
	base := dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Unread: []transcriptdb.UnreadFile{}, Home: e.home}
	for _, tc := range []struct {
		name    string
		mutate  func(*dbState)
		warning string
	}{
		{"missing", nil, "read tlfeed state"},
		{"stale", func(s *dbState) { s.Heartbeat = time.Now().Add(-11 * time.Minute).Format(time.RFC3339Nano) }, "heartbeat is stale"},
		{"error", func(s *dbState) { s.Error = "database error" }, "reports an error"},
		{"home", func(s *dbState) { s.Home = t.TempDir() }, "home does not match"},
		{"stale boundary", func(s *dbState) { s.DBThrough = time.Now().Add(-11 * time.Minute) }, "db_through is stale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.mutate == nil {
				_ = os.Remove(statePath)
			} else {
				st := base
				tc.mutate(&st)
				raw, _ := json.Marshal(st)
				if err := os.WriteFile(statePath, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			code, out, stderr := runTL(t, e, "--all", "--grep", "fixture")
			if code == 0 || out != "" || !strings.Contains(stderr, tc.warning) {
				t.Fatalf("unhealthy db was not refused: code=%d out=%q stderr=%q", code, out, stderr)
			}
		})
	}
}

func TestParseArgsErrors(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, args := range [][]string{
		{"--role", "boss"}, {"-C", "2"}, {"--codex"}, {"--max", "-1"}, {"--since"}, {"--frobnicate", "x"},
	} {
		if _, err := parseArgs(args, now); err == nil {
			t.Errorf("%q accepted", args)
		}
	}
}

// An unknown flag is named as such in the last place too, where a known one would lack its value.
func TestUnknownLastFlag(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"--frobnicate", "--limit"} {
		if _, err := parseArgs([]string{name}, time.Now()); err == nil || !strings.HasPrefix(err.Error(), "unknown flag "+name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := parseArgs([]string{"--since"}, time.Now()); err == nil || err.Error() != "--since needs a value" {
		t.Errorf("--since: %v", err)
	}
}

func TestRoleAliases(t *testing.T) {
	t.Parallel()
	for alias, role := range map[string]transcript.Role{"assistant": transcript.Agent, "tool": transcript.Cmd, "tool_use": transcript.Cmd, "bash": transcript.Cmd, "result": transcript.Out} {
		opts, err := parseArgs([]string{"--role", alias}, time.Now())
		if err != nil {
			t.Fatalf("%s: %v", alias, err)
		}
		if want := map[transcript.Role]bool{role: true}; !maps.Equal(opts.roles, want) {
			t.Errorf("%s: roles %v, want %v", alias, opts.roles, want)
		}
	}
}

// REF без --width печатает событие целиком, даже длиннее ширины списка по умолчанию.
func TestRefWithoutWidthIsWhole(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	long := strings.Repeat("длинный текст ", 40)
	line := `{"parentUuid":null,"type":"user","origin":{"kind":"human"},"timestamp":"2026-10-25T10:00:00.000Z","message":{"role":"user","content":"` + long + `"}}` + "\n"
	path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "9f8e7d6c-0000-4000-8000-000000000001.jsonl")
	if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runFixture(t, e, "9f8e7d6c:1")
	if code != 0 || !strings.Contains(out, strings.TrimSpace(long)) {
		t.Errorf("code %d, stderr %q, event cut:\n%s", code, errOut, out)
	}
}

func TestConversationByID(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	code, out, errOut := runFixture(t, e, "1a2b3c4d")
	if code != 0 {
		t.Fatalf("code %d, err %q", code, errOut)
	}
	for _, want := range []string{
		"== 1a2b3c4d main ~/.claude/projects/-home-x-proj/" + sessionID + ".jsonl",
		"1a2b3c4d:3 user привет, сделай sub",
		"1a2b3c4d:7 ask sub (Recommended) ← Какое имя?",
		"1a2b3c4d:8 peer reviewer: имя — sub",
		"1a2b3c4d:4 agent Делаю.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, " cmd ") || strings.Contains(out, " out ") {
		t.Errorf("tool events in the default roles:\n%s", out)
	}
}

func TestGrepWithContextAndMax(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	_, out, _ := runFixture(t, e, "1a2b3c4d", "--role", "all", "--grep", "имя", "-C", "1")
	// находки — ask (7) и peer (8), окрестность — cmd (6) и queued user (9)
	for _, want := range []string{":6 cmd", ":7 ask", ":8 peer", ":9 user"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, ":5 out") || strings.Contains(out, ":10 note") {
		t.Errorf("context wider than -C 1:\n%s", out)
	}
	_, out, _ = runFixture(t, e, "1a2b3c4d", "--max", "2")
	if !strings.Contains(out, "earlier not shown") || strings.Count(out, "1a2b3c4d:") != 2 {
		t.Errorf("--max 2:\n%s", out)
	}
}

func TestAllSinceAndNone(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	code, out, _ := runFixture(t, e, "--all", "--role", "user", "--grep", "СДЕЛАЙ SUB")
	if code != 0 || !strings.Contains(out, "1a2b3c4d:3 user") {
		t.Fatalf("code %d:\n%s", code, out)
	}
	code, out, _ = runFixture(t, e, "--all", "--grep", "нет такого текста")
	if code != exitNone || !strings.Contains(out, "no events in 1 transcript(s)") {
		t.Errorf("code %d:\n%s", code, out)
	}
	code, out, _ = runFixture(t, e, "1a2b3c4d", "--since", "2026-10-25T10:02:30Z")
	if code != 0 || strings.Contains(out, ":8 peer") || !strings.Contains(out, ":9 user") {
		t.Errorf("--since: code %d:\n%s", code, out)
	}
}

func TestSubagentsAndRawFilter(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	parentPath := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl")
	subDir := filepath.Join(strings.TrimSuffix(parentPath, ".jsonl"), "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const agentID = "abcdef0123456789"
	subPath := filepath.Join(subDir, "agent-"+agentID+".jsonl")
	row := `{"type":"user","isSidechain":true,"agentId":"abcdef0123456789","sessionId":"` + sessionID + `","timestamp":"2026-10-25T11:59:00Z","message":{"role":"user","content":"sub marker"}}` + "\n"
	row += `{"type":"user","agentId":"abcdef0123456789","sessionId":"` + sessionID + `","timestamp":"2026-10-25T11:59:01Z","message":{"role":"user","content":"sub marker ordinary"}}` + "\n"
	if err := os.WriteFile(subPath, []byte(row), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "agent-"+agentID+".meta.json"), []byte(`{"description":"Synthetic work"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runFixture(t, e, "--all", "--role", "all", "--since", "1h")
	if code != 0 || !strings.Contains(out, "== abcdef01 sub of 1a2b3c4d main \"Synthetic work\"") || !strings.Contains(out, "abcdef01:1 ") {
		t.Fatalf("--all: code %d:\n%s", code, out)
	}
	code, out, _ = runFixture(t, e, "--all", "--no-subagents", "--role", "all", "--since", "1h")
	if strings.Contains(out, "sub marker") {
		t.Fatalf("--no-subagents: code %d:\n%s", code, out)
	}
	for _, args := range [][]string{{"abcdef01:1"}, {"abcdef01", "--role", "all"}, {subPath, "--role", "all"}, {"1a2b3c4d", "--subagents", "--role", "all"}} {
		code, out, _ = runFixture(t, e, args...)
		if code != 0 || !strings.Contains(out, "sub marker") {
			t.Errorf("%q: code %d:\n%s", args, code, out)
		}
	}
	// Суб-агент по префиксу id и по пути — тот же заголовок и короткие ссылки, что в --all.
	for _, arg := range []string{"abcdef01", subPath} {
		code, out, _ = runFixture(t, e, arg, "--role", "all")
		if code != 0 || !strings.Contains(out, "== abcdef01 sub of 1a2b3c4d") || !strings.Contains(out, "abcdef01:1 ") {
			t.Errorf("%s: code %d:\n%s", arg, code, out)
		}
	}
	code, out, _ = runFixture(t, e, "--all", "--role", "all", "--since", "1h", "--raw", `"isSidechain":true`, "--grep", "sub marker")
	if code != 0 || !strings.Contains(out, "abcdef01:1 ") || strings.Contains(out, "abcdef01:2 ") {
		t.Errorf("--raw with --grep: code %d:\n%s", code, out)
	}
}

func TestRef(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	code, out, _ := runFixture(t, e, "1a2b3c4d:12")
	if code != 0 || !strings.Contains(out, "1a2b3c4d:12 user\nсмотри скрин\n[image]") {
		t.Errorf("code %d:\n%s", code, out)
	}
	if code, _, _ := runFixture(t, e, "1a2b3c4d:2"); code != exitNone {
		t.Errorf("service record: code %d", code)
	}
	plainCode, plain, _ := runFixture(t, e, "1a2b3c4d:12")
	prefixedCode, prefixed, _ := runFixture(t, e, "id:1a2b3c4d:12")
	if plainCode != prefixedCode || plain != prefixed {
		t.Errorf("id: reference differs: plain (%d, %q), prefixed (%d, %q)", plainCode, plain, prefixedCode, prefixed)
	}
	code, out, _ = runFixture(t, e, "--width", "3", "id:1a2b3c4d:12", "1a2b3c4d:3")
	if code != 0 || !strings.Contains(out, "смо…(+19)") || !strings.Contains(out, "при…(+15)") {
		t.Errorf("multiple refs with width: code %d:\n%s", code, out)
	}
	if _, err := parseArgs([]string{"--version"}, e.now); err != nil {
		t.Fatalf("--version parse: %v", err)
	}
	opts, _ := parseArgs([]string{"--version"}, e.now)
	var version bytes.Buffer
	if code := run(opts, e, &version, &bytes.Buffer{}); code != 0 || !strings.HasPrefix(version.String(), "tl (") {
		t.Errorf("--version: code %d, output %q", code, version.String())
	}
}

func TestResolveErrors(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	for _, args := range [][]string{{}, {"abc"}, {"deadbeef"}, {"--all", "1a2b3c4d"}} {
		code, _, errOut := runFixture(t, e, args...)
		if code != exitUsage {
			t.Errorf("%q: code %d", args, code)
		}
		if len(args) == 1 && args[0] == "deadbeef" && !strings.Contains(errOut, "no transcript with this id") {
			t.Errorf("session lookup error missing: %q", errOut)
		}
	}
}

func TestProblemsInSummary(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"user","timestamp":"2026-10-25T1` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	// строка 13 фикстуры испорчена нарочно, вторая — дописанная сейчас
	code, out, _ := runFixture(t, e, "1a2b3c4d")
	if code != 0 || !strings.Contains(out, "; 2 unparsable line(s) skipped") {
		t.Errorf("code %d:\n%s", code, out)
	}
	if _, err := timearg.Parse("1000000m", e.now); err == nil {
		t.Error("7-digit ago accepted")
	}
	if refs, err := splitRefs([]string{"1a2b3c4d:0"}); len(refs) != 0 || err != nil {
		t.Errorf("line 0 taken as a ref: %v %v", refs, err)
	}
}

func TestGrepFindsComposedText(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	// текст совпадения — Who, пробел и показанный текст: литерал шаблона может не лежать в сырой строке подряд
	for pattern, want := range map[string]string{
		"Bash go test":      ":4 cmd",
		"Bash ok":           ":5 out",
		"context compacted": ":11 note",
		`\[image\]`:         ":12 user",
		"→ main":            ":14 cmd",
	} {
		code, out, _ := runFixture(t, e, "1a2b3c4d", "--role", "all", "--grep", pattern)
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("--grep %q: code %d, no %q in:\n%s", pattern, code, want, out)
		}
	}
}

// A flag name other tools use for the event count points to --max.
func TestUnknownCountFlagNamesMax(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"--limit", "--head", "-n"} {
		_, err := parseArgs([]string{name, "3"}, time.Now())
		if err == nil || !strings.Contains(err.Error(), "--max") {
			t.Errorf("%s: error %v, want a pointer to --max", name, err)
		}
	}
}

// nameLiveSession registers name as a live session of this process that runs session id; a later call moves the name.
func nameLiveSession(t *testing.T, home, name, id string) {
	t.Helper()
	stat, err := proc.ReadStat("/proc", os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(session.Info{Pid: os.Getpid(), SessionID: id, ProcStart: stat.Start, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, fmt.Sprintf("%d.json", os.Getpid())), data, 0o600); err != nil {
		t.Fatal(err)
	}
}
func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// runFixture indexes only the synthetic home and explicit fixture paths in a test database.
func runFixture(t *testing.T, e env, args ...string) (int, string, string) {
	t.Helper()
	paths := make(map[string]string)
	err := filepath.WalkDir(e.home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() && strings.HasSuffix(path, ".jsonl") {
			paths[path] = path
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range args {
		path, _, _ := strings.Cut(arg, ":")
		if filepath.IsAbs(path) && strings.HasSuffix(path, ".jsonl") {
			paths[path] = path
		}
	}
	if slices.Contains(args, "--wait") || slices.Contains(args, "--wait-all") || slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--wait=") }) {
		waitServer(t, &e, paths)
	} else {
		probeServe(t, &e, slices.Sorted(maps.Keys(paths)), nil)
	}
	return runTL(t, e, args...)
}

func TestAllMissingTranscriptRootsRemainEmpty(t *testing.T) {
	t.Parallel()
	e := reviewHome(t)
	mustDo(t, os.Rename(filepath.Join(e.home, ".claude", "projects"), filepath.Join(e.home, "archived")))
	probeServe(t, &e, nil, nil)
	code, out, errs := runTL(t, e, "--all", "--codex", "--codex-ext")
	if code != exitNone || !strings.Contains(out, "no events in 0 transcript") || errs != "" {
		t.Fatalf("empty catalog: %d %q %q", code, out, errs)
	}
}

func TestReadFailureExitCodes(t *testing.T) {
	t.Parallel()
	e := fakeHome(t)
	path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl")
	probeServe(t, &e, []string{path}, nil)
	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{sessionID}, 0},
		{[]string{sessionID + ":3"}, 0},
		{[]string{"deadbeef-0000"}, exitUsage},
		{[]string{"deadbeef-0000:3"}, exitUsage},
		{[]string{sessionID + ":999"}, exitUsage},
		{[]string{sessionID, "--grep", "absent-in-fixture"}, exitNone},
		{[]string{"~/.claude/projects/missing/missing.jsonl"}, exitUsage},
		{[]string{"~/.claude/projects/missing/missing.jsonl:3"}, exitUsage},
	} {
		if code, out, errOut := runTL(t, e, tc.args...); code != tc.want || tc.want == exitUsage && out != "" {
			t.Errorf("%q: want exit %d, got %d %q %q", tc.args, tc.want, code, out, errOut)
		}
	}
	writeWorkFile(t, filepath.Join(e.home, ".claude", "sessions", "12345.json"), []string{"{"})
	if code, out, errs := runTL(t, e, "missing-name"); code != exitRead || out != "" || !strings.Contains(errs, "live sessions") {
		t.Errorf("broken registry: %d %q %q", code, out, errs)
	}
}
