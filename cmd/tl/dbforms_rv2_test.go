package main

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiseeq/akit/transcript"
)

// Regression checks for the second review's synthetic cases.
func TestReview2SyntheticPrefilter(t *testing.T) {
	cases := []struct {
		name, key string
		raw       []string
	}{
		{"compact", "context compacted", []string{`{"type":"user","timestamp":"2026-10-25T10:00:00Z","isCompactSummary":true,"message":{"content":"summary"}}`}},
		{"empty-reply", "response without text", []string{`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"content":[],"usage":{"input_tokens":1}}}`}},
		{"codex-call", "echo hello", []string{`{"type":"response_item","timestamp":"2026-10-25T10:00:00Z","payload":{"type":"function_call","name":"exec_command","call_id":"x","arguments":"{\"cmd\":[\"echo\",\"hello\"]}"}}`}},
		{"codex-custom-call", "echo hello", []string{`{"type":"response_item","timestamp":"2026-10-25T10:00:00Z","payload":{"type":"custom_tool_call","name":"exec_command","call_id":"x","input":"exec_command({cmd:\"echo hello\"})"}}`}},
		{"codex-response-message", `(?s)alpha.*beta`, []string{`{"type":"response_item","timestamp":"2026-10-25T10:00:00Z","payload":{"type":"message","role":"assistant","content":[{"type":"input_text","text":"alpha"},{"type":"input_text","text":"beta"}]}}`}},
		{"codex-compacted", "context compacted", []string{`{"type":"compacted","timestamp":"2026-10-25T10:00:00Z","payload":{}}`}},
		{"send-message", "alice: hello", []string{`{"type":"assistant","timestamp":"2026-10-25T10:00:00Z","message":{"content":[{"type":"tool_use","id":"x","name":"SendMessage","input":{"to":"alice","message":"hello"}}]}}`}},
		{"attachment", "alice hello", []string{`{"type":"attachment","timestamp":"2026-10-25T10:00:00Z","attachment":{"type":"queued_command","origin":{"kind":"peer"},"prompt":"<cross-session-message from-name=\"alice\">hello</cross-session-message>"}}`}},
		{"joined-content-parts", `(?s)alpha.*beta`, []string{`{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"content":[{"type":"text","text":"alpha"},{"type":"text","text":"beta"}]}}`}},
		{"peer-origin", "alice hello", []string{`{"type":"user","timestamp":"2026-10-25T10:00:00Z","origin":{"kind":"peer"},"message":{"content":"Another Claude session sent a message:<cross-session-message from-name=\"alice\">hello</cross-session-message>"}}`}},
		{"meta-prompt", "meta hidden", []string{`{"type":"user","timestamp":"2026-10-25T10:00:00Z","isMeta":true,"message":{"content":"hidden"}}`}},
		{"default-prompt-who", "prompt hello", []string{`{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"content":"hello"}}`}},
		{"synthetic-prompt-who", "prompt", []string{`{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"content":"hello"}}`}},
		{"system-who", "system warning", []string{`{"type":"system","timestamp":"2026-10-25T10:00:00Z","content":"warning"}`}},
		{"origin-kind-note", "notification arrived", []string{`{"type":"user","timestamp":"2026-10-25T10:00:00Z","origin":{"kind":"notification"},"message":{"content":"notification arrived"}}`}},
		{"codex-token-count", "100%", []string{`{"timestamp":"2026-10-25T10:00:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":100.0,"window_minutes":10080}}}}`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "test.jsonl")
			if strings.HasPrefix(tc.name, "codex-") {
				p = filepath.Join(t.TempDir(), ".codex", "sessions", "2026", "10", "25", "rollout-2026-10-25T10-00-00-90000000-0000-4000-8000-000000000700.jsonl")
			}
			writeWorkFile(t, p, tc.raw)
			re := regexp.MustCompile("(?i)" + worktimePattern(tc.key))
			literals, err := worktimePrefilter(worktimePattern(tc.key))
			if err != nil {
				t.Fatal(err)
			}
			var all, filtered []string
			_, err = transcript.Read(p, nil, func(ev transcript.Event) {
				if isKeyEvent(ev.Role) && re.MatchString(ev.Who+" "+ev.Shown()) {
					all = append(all, ev.Who+" "+ev.Shown())
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = transcript.ReadWithTools(p, worktimeKeep(literals), func(ev transcript.Event) {
				if isKeyEvent(ev.Role) && re.MatchString(ev.Who+" "+ev.Shown()) {
					filtered = append(filtered, ev.Who+" "+ev.Shown())
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("literals=%q all=%q filtered=%q", literals, all, filtered)
			if len(all) != 1 || strings.Join(all, "\n") != strings.Join(filtered, "\n") {
				t.Fatalf("filtered events differ: all=%q filtered=%q", all, filtered)
			}
		})
	}
}

func TestReview2RawPrefilterOnlyKeepsRelevantEscapes(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		literal string
		keep    bool
	}{
		{"unrelated unicode escape", `{"message":"hello \u4e2d"}`, "TL_BACKEND", false},
		{"escaped matching ascii", `{"message":"\u0046OO"}`, "FOO", true},
		{"escaped matching unicode", `{"message":"\u0130"}`, "İ", true},
		{"escaped space without phrase", `{"message":"hello\nworld"}`, "TL_BACKEND", false},
		{"unrelated tool marker", `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Write","input":{"file_path":"notes.txt"}}]}}`, "TL_BACKEND", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := worktimeKeep([]string{tc.literal})([]byte(tc.raw), transcript.ToolNames{})
			if got != tc.keep {
				t.Fatalf("worktimeKeep(%q, %q) = %v, want %v", tc.raw, tc.literal, got, tc.keep)
			}
		})
	}
}

func TestDBWorktimeNoLiteralFallback(t *testing.T) {
	e := fakeHome(t)
	p := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000701.jsonl")
	writeWorkFile(t, p, []string{workRecord(t, "user", e.now.Add(-time.Hour), "abc", "")})
	ch := newFakeCH(t, []string{p}, nil)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	e.backend = backendFiles
	fc, fo, fe := runTL(t, e, "--all", "--worktime", "--grep", "[a-z]+")
	e.backend = backendDB
	dc, dout, de := runTL(t, e, "--all", "--worktime", "--grep", "[a-z]+")
	t.Logf("files=%d %q %q db=%d %q %q", fc, fo, fe, dc, dout, de)
	if fc != dc || fo != dout || strings.Contains(de, "reading files instead") || !slices.Contains(ch.requests(), "worktime") {
		t.Fatalf("no-literal regexp was not answered from the database: files=%d %q (%q), db=%d %q (%q)", fc, fo, fe, dc, dout, de)
	}
}

func TestDBWorktimeFileStartsSecondQuery(t *testing.T) {
	e := fakeHome(t)
	paths := []string{
		filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000705.jsonl"),
		filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000706.jsonl"),
	}
	want := e.now.Add(-time.Hour).Truncate(time.Second)
	files := make(map[string]*dbFile, len(paths))
	for i, p := range paths {
		writeWorkFile(t, p, []string{`{"type":"queue-operation"}`, workRecord(t, "user", want.Add(time.Duration(i)*time.Minute), "KEY", "")})
	}
	ch := newFakeCH(t, paths, nil)
	for i, p := range paths {
		files[p] = &dbFile{id: ch.files[i].id, path: p, mtime: e.now, lines: 2}
	}
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	c, err := newCHClientFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	d := &dbPath{c: c, ctx: context.Background(), files: files}
	if err := d.loadFileStarts(); err != nil {
		t.Fatal(err)
	}
	for i, p := range paths {
		if got := files[p].start; !got.Equal(want.Add(time.Duration(i) * time.Minute)) {
			t.Fatalf("file %d start=%s, want %s; requests=%v", i, got, want.Add(time.Duration(i)*time.Minute), ch.requests())
		}
	}
	if !slices.Contains(ch.requests(), "files-start-rest") {
		t.Fatalf("missing second start query: %v", ch.requests())
	}
}

func TestReview2UntilStartRows(t *testing.T) {
	cutoff := time.Date(2026, 10, 25, 10, 30, 0, 0, time.UTC)
	cases := []struct {
		name  string
		raw   []string
		first time.Time
		want  time.Time
	}{
		{"service-then-event", []string{`{"type":"queue-operation"}`, `{"type":"queue-operation","timestamp":"2026-10-25T10:00:00Z"}`, `{"type":"user","timestamp":"2026-10-25T11:00:00Z","message":{"content":"KEY"}}`}, cutoff.Add(30 * time.Minute), cutoff.Add(-30 * time.Minute)},
		{"out-of-order", []string{`{"type":"queue-operation","timestamp":"2026-10-25T11:00:00Z"}`, `{"type":"user","timestamp":"2026-10-25T10:00:00Z","message":{"content":"KEY"}}`}, cutoff.Add(-30 * time.Minute), cutoff.Add(30 * time.Minute)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "session.jsonl")
			writeWorkFile(t, p, tc.raw)
			ch := newFakeCH(t, []string{p}, nil)
			srv := httptest.NewServer(ch)
			defer srv.Close()
			t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
			c, err := newCHClientFromEnv()
			if err != nil {
				t.Fatal(err)
			}
			// loaded before the stored starts and modified after --until: only raw tells whether it starts after it
			f := &dbFile{id: ch.files[0].id, path: p, first: tc.first, mtime: cutoff.Add(time.Hour), lines: len(tc.raw)}
			d := &dbPath{c: c, ctx: context.Background(), opts: options{until: cutoff}, files: map[string]*dbFile{p: f}}
			if err := d.loadFileStarts(); err != nil {
				t.Fatal(err)
			}
			t.Logf("got=%s expected=%s", f.start, tc.want)
			if !f.start.Equal(tc.want) {
				t.Fatalf("got start %s, want %s", f.start, tc.want)
			}
		})
	}
}

func TestReview2CodexEventMode(t *testing.T) {
	e := fakeHome(t)
	p := filepath.Join(e.home, ".codex", "sessions", "2026", "10", "25", "rollout-2026-10-25T10-00-00-90000000-0000-4000-8000-000000000702.jsonl")
	writeWorkFile(t, p, []string{`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"90000000-0000-4000-8000-000000000702"}}`, `{"timestamp":"2026-10-25T10:01:00Z","type":"event_msg","payload":{"type":"agent_message","message":"Proceed?"}}`})
	ch := newFakeCH(t, []string{p}, nil)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	e.backend = backendFiles
	fc, fo, fe := runTL(t, e, p, "--open-questions")
	e.backend = backendDB
	dc, dout, de := runTL(t, e, p, "--open-questions")
	t.Logf("files=%d %q %q db=%d %q %q", fc, fo, fe, dc, dout, de)
	if fc != dc || fo != dout || strings.Contains(de, "reading files instead") {
		t.Fatalf("DB must parse event_msg like files: files=%d %q (%q), db=%d %q (%q)", fc, fo, fe, dc, dout, de)
	}
}

func TestReview2FoldAndCaseRegexp(t *testing.T) {
	for _, tc := range []struct{ name, key, value string }{{"turkish-dot", "İ", "İ"}, {"case-sensitive", "(?-i:FOO)", "FOO"}} {
		t.Run(tc.name, func(t *testing.T) {
			e := fakeHome(t)
			p := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000703.jsonl")
			writeWorkFile(t, p, []string{workRecord(t, "user", e.now.Add(-time.Hour), tc.value, ""), workRecord(t, "agent", e.now.Add(-time.Hour+time.Minute), "done", "")})
			ch := newFakeCH(t, []string{p}, nil)
			srv := httptest.NewServer(ch)
			defer srv.Close()
			t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
			e.backend = backendFiles
			fc, fo, fe := runTL(t, e, "--all", "--worktime", "--grep", tc.key)
			e.backend = backendDB
			dc, dout, de := runTL(t, e, "--all", "--worktime", "--grep", tc.key)
			t.Logf("files=%d %q %q db=%d %q %q", fc, fo, fe, dc, dout, de)
			if fc != dc || fo != dout || strings.Contains(de, "reading files instead") {
				t.Fatalf("DB differs: files=%d %q (%q), db=%d %q (%q)", fc, fo, fe, dc, dout, de)
			}
		})
	}
}

func TestReview2MalformedNonmatchingRow(t *testing.T) {
	got := map[string][]time.Time{}
	err := appendWorktimeRow(got, map[uint64]source{1: {Path: "x"}}, []string{"bad-file-id", "bad-timestamp"})
	t.Logf("malformed row: err=%v result=%v", err, got)
	if err == nil || len(got) != 0 {
		t.Fatalf("malformed numeric columns must fail: err=%v result=%v", err, got)
	}
}
