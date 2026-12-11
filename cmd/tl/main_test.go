package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/timearg"
	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcriptdb"
)

const sessionID = "1a2b3c4d-0000-4000-8000-000000000001"

// fakeHome — домашняя папка с одним транскриптом Claude Code из фикстуры пакета transcript.
func fakeHome(t *testing.T) env {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	home := t.TempDir()
	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	dir := filepath.Join(home, ".claude", "projects", "-home-x-proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("../../transcript/testdata/claude.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sessionID+".jsonl"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(stateHome, "akit", "tlfeed")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	state, _ := json.Marshal(dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Home: home})
	if err := os.WriteFile(filepath.Join(stateDir, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	return env{home: home, now: now}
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

func TestFallbackChildEnvEmptyIsFalseAndInvalidIsRejected(t *testing.T) {
	keepMask(t)
	t.Setenv("TL_FALLBACK_CHILD", "")
	var stdout, stderr bytes.Buffer
	if code := start([]string{"--version"}, time.Now(), &stdout, &stderr); code != 0 || stdout.Len() == 0 {
		t.Fatalf("empty TL_FALLBACK_CHILD: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	t.Setenv("TL_FALLBACK_CHILD", "perhaps")
	stdout.Reset()
	stderr.Reset()
	if code := start([]string{"--version"}, time.Now(), &stdout, &stderr); code != exitUsage || !strings.Contains(stderr.String(), "TL_FALLBACK_CHILD") {
		t.Fatalf("invalid TL_FALLBACK_CHILD: code=%d stderr=%q", code, stderr.String())
	}
}

func TestOptionalBooleanEnvironment(t *testing.T) {
	for _, name := range []string{"TL_FALLBACK_CHILD", "TL_SHADOW_SLOTS_HELD"} {
		t.Run(name, func(t *testing.T) {
			for _, value := range []struct {
				name string
				raw  string
				set  bool
				want bool
				bad  bool
			}{{name: "unset"}, {name: "empty", set: true}, {name: "true", raw: "true", set: true, want: true}, {name: "false", raw: "false", set: true}, {name: "invalid", raw: "perhaps", set: true, bad: true}} {
				t.Run(value.name, func(t *testing.T) {
					if value.set {
						t.Setenv(name, value.raw)
					} else {
						old, had := os.LookupEnv(name)
						if err := os.Unsetenv(name); err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() {
							if had {
								_ = os.Setenv(name, old)
							} else {
								_ = os.Unsetenv(name)
							}
						})
					}
					got, err := parseBoolEnv(name)
					if value.bad && err == nil || !value.bad && (err != nil || got != value.want) {
						t.Errorf("parseBoolEnv(%s=%q) = (%t,%v), want (%t, error=%t)", name, os.Getenv(name), got, err, value.want, value.bad)
					}
				})
			}
		})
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
	valid := dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Home: home}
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

func TestUnhealthyDBStateFallsBackToFiles(t *testing.T) {
	e := fakeHome(t)
	statePath := filepath.Join(os.Getenv("XDG_STATE_HOME"), "akit", "tlfeed", "state.json")
	base := dbState{Heartbeat: time.Now().Format(time.RFC3339Nano), DBThrough: time.Now(), Home: e.home}
	for _, tc := range []struct {
		name    string
		mutate  func(*dbState)
		warning string
	}{
		{"missing, asked by name", nil, "read tlfeed state"},
		{"missing, by default", nil, ""},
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
			// A home without a loader reads the files quietly unless TL_BACKEND=db names the database.
			if tc.warning != "" {
				t.Setenv("TL_BACKEND", backendDB)
			} else {
				t.Setenv("TL_BACKEND", "")
			}
			e.backend = backendFiles
			wantCode, wantOut, _ := runTL(t, e, "--all", "--grep", "fixture")
			e.backend = backendDB
			code, out, stderr := runTL(t, e, "--all", "--grep", "fixture")
			if tc.warning == "" {
				if code != wantCode || out != wantOut || stderr != "" {
					t.Fatalf("no loader by default: code=%d out=%q stderr=%q; want code=%d out=%q and no warning", code, out, stderr, wantCode, wantOut)
				}
				return
			}
			if code != wantCode || out != wantOut || !strings.Contains(stderr, tc.warning) || !strings.Contains(stderr, "reading files instead") {
				t.Fatalf("fallback code=%d out=%q stderr=%q; want code=%d out=%q warning %q", code, out, stderr, wantCode, wantOut, tc.warning)
			}
		})
	}
}

// An error of reading has an exit code of its own: whoever asks tells it from a session or a line that does not exist.
func TestReadFailureExitCodes(t *testing.T) {
	const unknown = "deadbeef-0000"
	projects := filepath.Join(".claude", "projects")
	project := filepath.Join(projects, "-home-x-proj")
	for _, tc := range []struct {
		name, args string
		closed     string // the place that cannot be read
		broken     string // a file written with broken contents
		linked     string // a folder moved elsewhere, with a link to it left in its place
		code       int
		says       string
	}{
		{name: "session", args: sessionID},
		{name: "line", args: sessionID + ":3"},
		{name: "unknown session", args: unknown, code: exitUsage, says: "no transcript with this id"},
		{name: "unknown session of a line", args: unknown + ":3", code: exitUsage, says: "no transcript with this id"},
		{name: "no such line", args: sessionID + ":999", code: exitNone},
		{name: "nothing found", args: sessionID + " --grep not-in-fixture", code: exitNone},
		{name: "no such file", args: "~/.claude/projects/missing/missing.jsonl", code: exitUsage},
		{name: "no such file of a line", args: "~/.claude/projects/missing/missing.jsonl:3", code: exitUsage},

		{name: "closed transcript", args: sessionID, closed: filepath.Join(project, sessionID+".jsonl"), code: exitRead, says: "permission denied"},
		{name: "line of a closed transcript", args: sessionID + ":3", closed: filepath.Join(project, sessionID+".jsonl"), code: exitRead, says: "permission denied"},
		{name: "usage of a closed transcript", args: "--usage " + sessionID, closed: filepath.Join(project, sessionID+".jsonl"), code: exitRead, says: "permission denied"},
		{name: "questions of a closed transcript", args: "--open-questions " + sessionID, closed: filepath.Join(project, sessionID+".jsonl"), code: exitRead, says: "permission denied"},
		{name: "work time of a closed transcript", args: "--all --since 2020-01-01 --worktime --grep PROJ", closed: filepath.Join(project, sessionID+".jsonl"), code: exitRead, says: "permission denied"},
		{name: "closed projects", args: sessionID, closed: projects, code: exitRead, says: "projects"},
		{name: "line in closed projects", args: sessionID + ":3", closed: projects, code: exitRead, says: "projects"},
		{name: "closed project", args: sessionID, closed: project, code: exitRead, says: "-home-x-proj"},
		{name: "line in a closed project", args: sessionID + ":3", closed: project, code: exitRead, says: "-home-x-proj"},
		{name: "line in a closed project behind a link", args: sessionID + ":3", closed: project, linked: project, code: exitRead, says: "-home-x-proj"},
		{name: "file in a closed project", args: "~/.claude/projects/-home-x-proj/" + sessionID + ".jsonl:3", closed: project, code: exitRead, says: "permission denied"},
		{name: "all of a closed project", args: "--all --since 2020-01-01", closed: project, code: exitRead, says: "-home-x-proj"},
		{name: "nothing found in all that can be read", args: "--all --since 2020-01-01 --grep not-in-fixture", closed: filepath.Join(projects, "other"), code: exitRead, says: "other"},
		{name: "usage of nothing that can be read", args: "--all --since 2020-01-01 --usage", closed: project, code: exitRead, says: "-home-x-proj"},
		{name: "closed sessions of another agent", args: unknown + ":3", closed: filepath.Join(".codex", "sessions", "2026"), code: exitRead, says: "2026"},
		{name: "closed sessions of another agent among all", args: "--all --codex-ext --since 2020-01-01 --grep not-in-fixture", closed: filepath.Join(".codex", "sessions", "2026"), code: exitRead, says: "2026"},
		{name: "work time of all that can be read", args: "--all --since 2020-01-01 --worktime --grep not-in-fixture", closed: filepath.Join(projects, "other"), code: exitRead, says: "other"},
		{name: "waits of all that can be read", args: "--all --since 2020-01-01 --wait graft", closed: filepath.Join(projects, "other"), code: exitRead, says: "other"},
		{name: "waits of a closed transcript", args: sessionID + " --wait graft", closed: filepath.Join(project, sessionID+".jsonl"), code: exitRead, says: "permission denied"},
		{name: "all waits of a closed transcript", args: sessionID + " --wait-all", closed: filepath.Join(project, sessionID+".jsonl"), code: exitRead, says: "permission denied"},
		{name: "few waits", args: "--all --since 2020-01-01 --wait graft", code: exitFew},
		{name: "broken list of folders", args: unknown + ":3", broken: filepath.Join(".config", "akit", "codex-roots"), code: exitRead, says: "not an absolute path"},
		{name: "session with a broken list of folders", args: unknown, broken: filepath.Join(".config", "akit", "codex-roots"), code: exitRead, says: "not an absolute path"},
		{name: "all with a broken list of folders", args: "--all --codex-ext --since 2020-01-01 --grep not-in-fixture", broken: filepath.Join(".config", "akit", "codex-roots"), code: exitRead, says: "not an absolute path"},
		{name: "closed registry", args: unknown, closed: filepath.Join(".claude", "sessions"), code: exitRead, says: "permission denied"},
		{name: "broken registry", args: unknown + ":3", broken: filepath.Join(".claude", "sessions", "12345.json"), code: exitRead, says: "12345"},

		{name: "session next to a closed project", args: sessionID, closed: filepath.Join(projects, "other")},
		{name: "line next to a closed project", args: sessionID + ":3", closed: filepath.Join(projects, "other")},
		{name: "all next to a closed project", args: "--all --since 2020-01-01", closed: filepath.Join(projects, "other")},
		{name: "session with a closed registry", args: sessionID, closed: filepath.Join(".claude", "sessions")},
		{name: "line with a broken registry", args: sessionID + ":3", broken: filepath.Join(".claude", "sessions", "12345.json")},
		{name: "nothing found in a session next to a closed project", args: sessionID + " --grep not-in-fixture", closed: filepath.Join(projects, "other"), code: exitNone},
		{name: "nothing found in all that is asked for", args: "--all --since 2020-01-01 --grep not-in-fixture", closed: filepath.Join(".codex", "sessions", "2026"), code: exitNone},
		{name: "unknown session next to a file", args: unknown, linked: filepath.Join(project, sessionID+".jsonl"), code: exitUsage},
		{name: "no such file next to a closed project", args: "~/.claude/projects/missing/missing.jsonl:3", closed: filepath.Join(projects, "other"), code: exitUsage},
		{name: "a call that says nothing to look for", args: "--all " + sessionID, closed: projects, code: exitUsage},
	} {
		for _, backend := range []string{backendFiles, backendDB} {
			t.Run(backend+"/"+tc.name, func(t *testing.T) {
				if os.Geteuid() == 0 && tc.closed != "" {
					t.Skip("permission checks do not restrict root")
				}
				e := fakeHome(t)
				t.Setenv("HOME", e.home)
				t.Setenv("TL_BACKEND", backend)
				if backend == backendDB {
					t.Setenv("TL_CLICKHOUSE_URL", "http://127.0.0.1:1") // no database: the files answer
				}
				closed := filepath.Join(e.home, tc.closed)
				if tc.linked != "" {
					closed = filepath.Join(t.TempDir(), "moved")
					mustDo(t, os.Rename(filepath.Join(e.home, tc.linked), closed))
					mustDo(t, os.Symlink(closed, filepath.Join(e.home, tc.linked)))
				}
				if tc.broken != "" {
					writeWorkFile(t, filepath.Join(e.home, tc.broken), []string{"{"})
				}
				if tc.closed != "" {
					if filepath.Ext(closed) == "" {
						mustDo(t, os.MkdirAll(closed, 0o700))
					}
					mustDo(t, os.Chmod(closed, 0))
					t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
				}
				var stdout, stderr bytes.Buffer
				code := start(strings.Fields(tc.args), e.now, &stdout, &stderr)
				if code != tc.code || !strings.Contains(stdout.String()+stderr.String(), tc.says) {
					t.Errorf("exit code %d, want %d and %q; stdout=%q stderr=%q", code, tc.code, tc.says, stdout.String(), stderr.String())
				}
			})
		}
	}
}

func TestUnreadableTranscriptWithHitsKeepsSuccessCode(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission checks do not restrict root")
	}
	for _, backend := range []string{backendFiles, backendDB} {
		t.Run(backend, func(t *testing.T) {
			e := fakeHome(t)
			t.Setenv("HOME", e.home)
			t.Setenv("TL_BACKEND", backend)
			if backend == backendDB {
				t.Setenv("TL_CLICKHOUSE_URL", "http://127.0.0.1:1") // no database: the files answer
			}
			dir := filepath.Join(e.home, ".claude", "projects", "-home-x-proj")
			bad := filepath.Join(dir, sessionID+".jsonl")
			data, err := os.ReadFile(bad)
			if err != nil {
				t.Fatal(err)
			}
			goodID := "9a2b3c4d-0000-4000-8000-000000000001"
			if err := os.WriteFile(filepath.Join(dir, goodID+".jsonl"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(bad, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(bad, 0o600) })
			var stdout, stderr bytes.Buffer
			code := start([]string{"--all", "--since", "2020-01-01"}, e.now, &stdout, &stderr)
			if code != 0 || !strings.Contains(stdout.String(), "event(s)") {
				t.Fatalf("partial read: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestParseArgsErrors(t *testing.T) {
	now := time.Now()
	for _, args := range [][]string{
		{"--role", "boss"}, {"-C", "2"}, {"--codex"}, {"--max", "-1"}, {"--since"}, {"--frobnicate", "x"},
	} {
		if _, err := parseArgs(args, now); err == nil {
			t.Errorf("%q accepted", args)
		}
	}
}

func TestRoleAliases(t *testing.T) {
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
	e := fakeHome(t)
	long := strings.Repeat("длинный текст ", 40)
	line := `{"parentUuid":null,"type":"user","origin":{"kind":"human"},"timestamp":"2026-10-25T10:00:00.000Z","message":{"role":"user","content":"` + long + `"}}` + "\n"
	path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "9f8e7d6c-0000-4000-8000-000000000001.jsonl")
	if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTL(t, e, "9f8e7d6c:1")
	if code != 0 || !strings.Contains(out, strings.TrimSpace(long)) {
		t.Errorf("code %d, stderr %q, event cut:\n%s", code, errOut, out)
	}
}

func TestConversationByID(t *testing.T) {
	e := fakeHome(t)
	code, out, errOut := runTL(t, e, "1a2b3c4d")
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
	e := fakeHome(t)
	_, out, _ := runTL(t, e, "1a2b3c4d", "--role", "all", "--grep", "имя", "-C", "1")
	// находки — ask (7) и peer (8), окрестность — cmd (6) и queued user (9)
	for _, want := range []string{":6 cmd", ":7 ask", ":8 peer", ":9 user"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, ":5 out") || strings.Contains(out, ":10 note") {
		t.Errorf("context wider than -C 1:\n%s", out)
	}
	_, out, _ = runTL(t, e, "1a2b3c4d", "--max", "2")
	if !strings.Contains(out, "earlier not shown") || strings.Count(out, "1a2b3c4d:") != 2 {
		t.Errorf("--max 2:\n%s", out)
	}
}

func TestAllSinceAndNone(t *testing.T) {
	e := fakeHome(t)
	code, out, _ := runTL(t, e, "--all", "--role", "user", "--grep", "СДЕЛАЙ SUB")
	if code != 0 || !strings.Contains(out, "1a2b3c4d:3 user") {
		t.Fatalf("code %d:\n%s", code, out)
	}
	code, out, _ = runTL(t, e, "--all", "--grep", "нет такого текста")
	if code != exitNone || !strings.Contains(out, "no events in 1 transcript(s)") {
		t.Errorf("code %d:\n%s", code, out)
	}
	code, out, _ = runTL(t, e, "1a2b3c4d", "--since", "2026-10-25T10:02:30Z")
	if code != 0 || strings.Contains(out, ":8 peer") || !strings.Contains(out, ":9 user") {
		t.Errorf("--since: code %d:\n%s", code, out)
	}
}

func TestAllMissingTranscriptRootsRemainEmpty(t *testing.T) {
	e := env{home: t.TempDir(), now: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	opts, err := parseArgs([]string{"--all"}, e.now)
	if err != nil {
		t.Fatal(err)
	}
	sources, err := resolve(opts, e)
	if err != nil {
		t.Fatalf("resolve with absent roots: %v", err)
	}
	if len(sources) != 0 {
		t.Fatalf("sources = %v, want none", sources)
	}
}

func TestSubagentsAndRawFilter(t *testing.T) {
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
	code, out, _ := runTL(t, e, "--all", "--role", "all", "--since", "1h")
	if code != 0 || !strings.Contains(out, "== abcdef01 sub of 1a2b3c4d main \"Synthetic work\"") || !strings.Contains(out, "abcdef01:1 ") {
		t.Fatalf("--all: code %d:\n%s", code, out)
	}
	code, out, _ = runTL(t, e, "--all", "--no-subagents", "--role", "all", "--since", "1h")
	if strings.Contains(out, "sub marker") {
		t.Fatalf("--no-subagents: code %d:\n%s", code, out)
	}
	for _, args := range [][]string{{"abcdef01:1"}, {"abcdef01", "--role", "all"}, {subPath, "--role", "all"}, {"1a2b3c4d", "--subagents", "--role", "all"}} {
		code, out, _ = runTL(t, e, args...)
		if code != 0 || !strings.Contains(out, "sub marker") {
			t.Errorf("%q: code %d:\n%s", args, code, out)
		}
	}
	// Суб-агент по префиксу id и по пути — тот же заголовок и короткие ссылки, что в --all.
	for _, arg := range []string{"abcdef01", subPath} {
		code, out, _ = runTL(t, e, arg, "--role", "all")
		if code != 0 || !strings.Contains(out, "== abcdef01 sub of 1a2b3c4d") || !strings.Contains(out, "abcdef01:1 ") {
			t.Errorf("%s: code %d:\n%s", arg, code, out)
		}
	}
	code, out, _ = runTL(t, e, "--all", "--role", "all", "--since", "1h", "--raw", `"isSidechain":true`, "--grep", "sub marker")
	if code != 0 || !strings.Contains(out, "abcdef01:1 ") || strings.Contains(out, "abcdef01:2 ") {
		t.Errorf("--raw with --grep: code %d:\n%s", code, out)
	}
}

func TestRef(t *testing.T) {
	e := fakeHome(t)
	code, out, _ := runTL(t, e, "1a2b3c4d:12")
	if code != 0 || !strings.Contains(out, "1a2b3c4d:12 user\nсмотри скрин\n[image]") {
		t.Errorf("code %d:\n%s", code, out)
	}
	if code, _, _ := runTL(t, e, "1a2b3c4d:2"); code != exitNone {
		t.Errorf("service record: code %d", code)
	}
	plainCode, plain, _ := runTL(t, e, "1a2b3c4d:12")
	prefixedCode, prefixed, _ := runTL(t, e, "id:1a2b3c4d:12")
	if plainCode != prefixedCode || plain != prefixed {
		t.Errorf("id: reference differs: plain (%d, %q), prefixed (%d, %q)", plainCode, plain, prefixedCode, prefixed)
	}
	code, out, _ = runTL(t, e, "--width", "3", "id:1a2b3c4d:12", "1a2b3c4d:3")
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
	e := fakeHome(t)
	for _, args := range [][]string{{}, {"abc"}, {"deadbeef"}, {"--all", "1a2b3c4d"}} {
		code, _, errOut := runTL(t, e, args...)
		if code != exitUsage {
			t.Errorf("%q: code %d", args, code)
		}
		if len(args) == 1 && args[0] == "deadbeef" && (!strings.Contains(errOut, "--grep") || !strings.Contains(errOut, "--project")) {
			t.Errorf("session lookup hint missing: %q", errOut)
		}
	}
}

func TestProblemsInSummary(t *testing.T) {
	e := fakeHome(t)
	path := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"user","timestamp":"2026-10-25T1`); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	// строка 13 фикстуры испорчена нарочно, вторая — дописанная сейчас
	code, out, _ := runTL(t, e, "1a2b3c4d")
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
	e := fakeHome(t)
	// текст совпадения — Who, пробел и показанный текст: литерал шаблона может не лежать в сырой строке подряд
	for pattern, want := range map[string]string{
		"Bash go test":      ":4 cmd",
		"Bash ok":           ":5 out",
		"context compacted": ":11 note",
		`\[image\]`:         ":12 user",
		"→ main":            ":14 cmd",
	} {
		code, out, _ := runTL(t, e, "1a2b3c4d", "--role", "all", "--grep", pattern)
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("--grep %q: code %d, no %q in:\n%s", pattern, code, want, out)
		}
	}
}

// A flag name other tools use for the event count points to --max.
func TestUnknownCountFlagNamesMax(t *testing.T) {
	for _, name := range []string{"--limit", "--head", "-n"} {
		_, err := parseArgs([]string{name, "3"}, time.Now())
		if err == nil || !strings.Contains(err.Error(), "--max") {
			t.Errorf("%s: error %v, want a pointer to --max", name, err)
		}
	}
}

// orderLog records the writes to stdout and stderr in the order they came.
type orderLog struct {
	name  string
	order *[]string
}

func (w orderLog) Write(p []byte) (int, error) {
	*w.order = append(*w.order, w.name+": "+string(p))
	return len(p), nil
}

// A fallback to the files is told on stderr before the files are read: a caller that stops tl by a deadline
// still sees why it was slow.
func TestFallbackWarningGoesOutBeforeTheFiles(t *testing.T) {
	e := fakeHome(t)
	statePath := filepath.Join(os.Getenv("XDG_STATE_HOME"), "akit", "tlfeed", "state.json")
	raw, _ := json.Marshal(dbState{Heartbeat: time.Now().Add(-time.Hour).Format(time.RFC3339Nano), DBThrough: time.Now(), Home: e.home})
	if err := os.WriteFile(statePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	e.backend = backendDB
	opts, err := parseArgs([]string{"--all", "--grep", "fixture"}, e.now)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	run(opts, e, orderLog{"stdout", &order}, orderLog{"stderr", &order})
	if len(order) < 2 || !strings.HasPrefix(order[0], "stderr: tl: database: ") || !strings.Contains(order[0], "reading files instead") {
		t.Fatalf("writes %q: want the fallback warning first, before the answer", order)
	}
}
