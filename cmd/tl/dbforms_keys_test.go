package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aiseeq/akit/transcript"
)

const (
	keyStamp  = `"timestamp":"2026-10-25T10:00:00Z"`
	keyClaude = "90000000-0000-4000-8000-000000000798.jsonl"
	keyCodex  = "rollout-2026-10-25T10-00-00-90000000-0000-4000-8000-000000000700.jsonl"
)

// keyCorpus writes the records as one transcript of an otherwise empty home with a database that has them all.
func keyCorpus(t *testing.T, codex bool, records []string) env {
	t.Helper()
	e := fakeHome(t)
	if err := os.Remove(filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl")); err != nil {
		t.Fatal(err)
	}
	path := keyCorpusPath(e, codex)
	writeWorkFile(t, path, records)
	srv := httptest.NewServer(newFakeCH(t, []string{path}, nil))
	t.Cleanup(srv.Close)
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	return e
}

func keyCorpusPath(e env, codex bool) string {
	if codex {
		return filepath.Join(e.home, ".local", "state", "worker", "w1", "codex", "sessions", "2026", "10", "25", keyCodex)
	}
	return filepath.Join(e.home, ".claude", "projects", "-home-x-proj", keyClaude)
}

// sameKeyAnswer runs --worktime over the files and the database and wants one answer of both.
func sameKeyAnswer(t *testing.T, e env, key string) (int, string) {
	t.Helper()
	args := []string{"--all", "--codex", "--worktime", "--since", "2026-10-01", "--grep=" + key}
	e.backend = backendFiles
	fc, fo, _ := runTL(t, e, args...)
	e.backend = backendDB
	dc, do, de := runTL(t, e, args...)
	if fc != dc || fo != do || strings.Contains(de, "reading files instead") {
		t.Errorf("key %q: files=(%d,%q) database=(%d,%q) stderr=%q", key, fc, fo, dc, do, de)
	}
	return fc, fo
}

func TestWorktimeKeyFoundInBothPaths(t *testing.T) {
	const tool = `{"type":"assistant",` + keyStamp + `,"message":{"id":"m","content":[{"type":"tool_use","id":"x","name":%q,"input":%s}]}}`
	human := func(text string) string {
		return `{"type":"user","origin":{"kind":"human"},` + keyStamp + `,"message":{"content":` + text + `}}`
	}
	agent := func(text string) string {
		return `{"type":"assistant",` + keyStamp + `,"message":{"id":"m","content":[{"type":"text","text":` + text + `}]}}`
	}
	for _, tc := range []struct{ name, record, key string }{
		{"lower key, upper text", agent(`"work on KEY-12 now"`), "key-12"},
		{"mixed key, upper text", agent(`"work on KEY-12 now"`), "Key-12"},
		{"upper key, lower text", agent(`"work on key-12 now"`), "KEY-12"},
		{"capitalized word", agent(`"Deploy finished"`), "deploy"},
		{"underscore in lower case", agent(`"TL_BACKEND set"`), "tl_backend"},
		{"Kelvin sign", agent("\"work on \u212aEY-12 now\""), "KEY-12"},
		{"Kelvin sign in the key", agent(`"work on KEY-12 now"`), "\u212aey-12"},
		{"long s", agent(`"a taſk now"`), "TASK"},
		{"dotted I", agent(`"an İ now"`), "İ"},
		{"final sigma", agent(`"ΟΔΟΣ here"`), "οδος"},
		{"lower Cyrillic", agent(`"Выкатка прошла"`), "выкатка"},
		{"percent", agent(`"got 100% now"`), "100%"},
		{"quote inside", agent(`"set foo\"bar now"`), `foo"bar`},
		{"quoted phrase", agent(`"status: \"done\" today"`), `status: "done"`},
		{"quoted word of the agent", agent(`"set \"status\" now"`), `"status"`},
		{"quoted word of the user", human(`"set \"status\" now"`), `"status"`},
		{"quoted phrase of the user", human(`"set \"all done\" now"`), `"all done"`},
		{"quoted word of a command", fmt.Sprintf(tool, "Bash", `{"command":"grep -n \"status\" a"}`), `"status"`},
		{"quoted phrase of a command", fmt.Sprintf(tool, "Bash", `{"command":"git commit -m \"fix\""}`), `-m "fix"`},
		{"who and text", fmt.Sprintf(tool, "Bash", `{"command":"git status"}`), "Bash git status"},
		{"who and path", fmt.Sprintf(tool, "Read", `{"file_path":"notes"}`), "read notes"},
		{"who and note", `{"type":"user",` + keyStamp + `,"origin":{"kind":"task-notification"},"message":{"content":"done"}}`, "task-notification done"},
		{"recipient", fmt.Sprintf(tool, "SendMessage", `{"to":"bob","message":"hi"}`), "bob:"},
		{"arrow", fmt.Sprintf(tool, "SendMessage", `{"to":"bob","message":"hi"}`), "→ bob"},
		{"around a reminder", human(`"see KEY<system-reminder>x</system-reminder>-12 now"`), "KEY-12"},
		{"escaped slash", agent(`"see a\/b now"`), "a/b"},
		{"case of a field name", `{"type":"user",` + keyStamp + `,"iscompactsummary":true,"message":{"content":"s"}}`, "context compacted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if code, out := sameKeyAnswer(t, keyCorpus(t, false, []string{tc.record}), tc.key); code != 0 || !strings.Contains(out, "total\t15m\n") {
				t.Errorf("key %q is not found: %d %q", tc.key, code, out)
			}
		})
	}
	const call = `{` + keyStamp + `,"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"x","arguments":%s}}`
	for _, tc := range []struct{ name, record, key string }{
		{"escape in arguments", fmt.Sprintf(call, `"{\"cmd\":\"echo \\u003cdiv\"}"`), "<div"},
		{"Cyrillic escape in arguments", fmt.Sprintf(call, `"{\"cmd\":\"echo \\u043f\\u0440\"}"`), "ПР"},
		{"underscore escape in arguments", fmt.Sprintf(call, `"{\"cmd\":\"echo TL\\u005fBACKEND\"}"`), "TL_BACKEND"},
		{"joined arguments", fmt.Sprintf(call, `"{\"command\":[\"bash\",\"-lc\",\"-\"]}"`), "-lc -"},
		{"escape in the code of a call", `{` + keyStamp + `,"type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"x","input":"exec({cmd:\"echo KEY\\u002d1\"})"}}`, "KEY-1"},
		{"escaped record type", `{` + keyStamp + `,"type":"compact\u0065d","payload":{}}`, "compacted"},
		{"escaped event type", `{` + keyStamp + `,"type":"event_msg","payload":{"type":"token\u005fcount","rate_limits":{"primary":{"used_percent":50.4,"window_minutes":10080}}}}`, "50%"},
		{"rounded number", `{` + keyStamp + `,"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":49.6,"window_minutes":10080}}}}`, "limit 50%"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if code, out := sameKeyAnswer(t, keyCorpus(t, true, []string{tc.record}), tc.key); code != 0 || !strings.Contains(out, "total\t15m\n") {
				t.Errorf("key %q is not found: %d %q", tc.key, code, out)
			}
		})
	}
}

// Every form case folding matches a rune with passes the prefilters of both paths.
func TestWorktimePrefiltersKeepEveryFold(t *testing.T) {
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		pieces := hayPieces(string(r))
		for f := r; ; {
			form := lowerUTF8(string(f))
			for _, p := range pieces {
				if p != form {
					t.Errorf("%U: piece %q, lowerUTF8 of its form %U is %q", r, p, f, form)
				}
			}
			if !hasFolded([]byte(string(f)), string(r)) {
				t.Errorf("%U: the file prefilter loses its form %U", r, f)
			}
			if f = unicode.SimpleFold(f); f == r {
				break
			}
		}
	}
	if p := hayPieces("KEY-ΣİſK"); !slices.Equal(p, []string{"ey-"}) {
		t.Errorf("runes with several lower cases are kept: %q", p)
	}
}

// keyRecord is one record of a random kind with the text in its fields, encoded with random JSON escapes.
func keyRecord(r *rand.Rand, codex bool, at time.Time, text func() string) string {
	stamp := at.UTC().Format(time.RFC3339Nano)
	m := func(kv ...any) map[string]any {
		out := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			out[kv[i].(string)] = kv[i+1]
		}
		return out
	}
	claude := func(typ string, kv ...any) map[string]any {
		return m(append([]any{"type", typ, "timestamp", stamp}, kv...)...)
	}
	user := func(content any, kv ...any) map[string]any {
		return claude("user", append(kv, "message", m("content", content))...)
	}
	assistant := func(parts ...any) map[string]any {
		return claude("assistant", "message", m("id", "m", "content", parts, "usage", m("input_tokens", 1)))
	}
	tool := func(name string, input any) map[string]any {
		return assistant(m("type", "tool_use", "id", "x", "name", name, "input", input))
	}
	letter := func() string {
		return `<cross-session-message from="a" from-name="` + text() + `">` + text() + `</cross-session-message>`
	}
	item := func(kv ...any) map[string]any {
		return m("timestamp", stamp, "type", "response_item", "payload", m(kv...))
	}
	inner := func(v any) string { return keyJSON(r, v) }
	var rec map[string]any
	if codex {
		rec = []func() map[string]any{
			func() map[string]any {
				return item("type", "message", "role", "user", "content", []any{m("type", "input_text", "text", text()), m("type", "input_text", "text", text())})
			},
			func() map[string]any {
				return item("type", "message", "role", "assistant", "content", []any{m("type", "output_text", "text", text()), m("type", "input_image")})
			},
			func() map[string]any {
				return item("type", "function_call", "name", "exec_command", "call_id", "x", "arguments", inner(m("cmd", text())))
			},
			func() map[string]any {
				return item("type", "function_call", "name", "shell", "call_id", "x", "arguments", inner(m("command", []string{text(), text()})))
			},
			func() map[string]any {
				return item("type", "function_call", "name", "wait", "call_id", "x", "arguments", text())
			},
			func() map[string]any {
				return item("type", "custom_tool_call", "name", "exec", "call_id", "x", "input", "exec({cmd:"+inner(text())+"})")
			},
			func() map[string]any {
				return item("type", "function_call_output", "call_id", "x", "output", text())
			},
			func() map[string]any { return m("timestamp", stamp, "type", "compacted", "payload", m()) },
			func() map[string]any {
				return m("timestamp", stamp, "type", "event_msg", "payload", m("type", "token_count",
					"rate_limits", m("primary", m("used_percent", float64(r.IntN(1000))/10, "window_minutes", 12))))
			},
		}[r.IntN(9)]()
	} else {
		rec = []func() map[string]any{
			func() map[string]any { return user(text(), "origin", m("kind", "human")) },
			func() map[string]any {
				return user(text()+"<system-reminder>"+text()+"</system-reminder>"+text(), "origin", m("kind", "human"))
			},
			func() map[string]any {
				return user([]any{m("type", "text", "text", text()), m("type", "text", "text", text()), m("type", "image")}, "origin", m("kind", "human"))
			},
			func() map[string]any {
				return user("Another Claude session sent a message:\n"+letter(), "origin", m("kind", "peer"))
			},
			func() map[string]any { return user(text(), "origin", m("kind", "notification")) },
			func() map[string]any { return user(text()) },
			func() map[string]any { return user(text(), "isMeta", true) },
			func() map[string]any { return user(text(), "isCompactSummary", true) },
			func() map[string]any {
				return user([]any{m("type", "tool_result", "tool_use_id", "x", "content", text())})
			},
			func() map[string]any { return assistant(m("type", "text", "text", text())) },
			func() map[string]any { return assistant(m("type", "thinking", "thinking", text())) },
			func() map[string]any { return assistant() },
			func() map[string]any { return tool("Bash", m("command", text())) },
			func() map[string]any { return tool("Read", m("file_path", text())) },
			func() map[string]any { return tool("SendMessage", m("to", text(), "message", text())) },
			func() map[string]any { return tool("Task", m("prompt", text())) },
			func() map[string]any { return claude("system", "subtype", "informational", "content", text()) },
			func() map[string]any {
				return claude("attachment", "attachment", m("type", "queued_command", "origin", m("kind", "peer"), "prompt", letter()))
			},
			func() map[string]any {
				return claude("attachment", "attachment", m("type", "queued_command", "origin", m("kind", "human"), "prompt", text()))
			},
			func() map[string]any { return claude("attachment", "attachment", m("type", "file", "content", text())) },
		}[r.IntN(20)]()
	}
	return keyJSON(r, rec)
}

// keyJSON encodes v plainly, with the HTML escapes of Go, with every rune past ASCII escaped, or with one letter of
// the line escaped too.
func keyJSON(r *rand.Rand, v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	form := r.IntN(4)
	enc.SetEscapeHTML(form == 1)
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	line := strings.TrimSuffix(b.String(), "\n")
	if form < 2 {
		return line
	}
	var out strings.Builder
	escaped := false
	for i, c := range line {
		letter := c < utf8.RuneSelf && unicode.IsLetter(c) && (i == 0 || line[i-1] != '\\') && form == 3 && r.IntN(40) == 0
		switch {
		case c > 0xffff:
			out.WriteString(fmt.Sprintf(`\u%04x\u%04x`, 0xd800+(c-0x10000)>>10, 0xdc00+(c-0x10000)&0x3ff))
		case c >= utf8.RuneSelf || letter && !escaped:
			escaped = escaped || letter
			fmt.Fprintf(&out, `\u%04x`, c)
		default:
			out.WriteRune(c)
		}
	}
	if !json.Valid([]byte(out.String())) { // an escape landed inside true, null or another escape
		return line
	}
	return out.String()
}

var keyWords = []string{"KEY", "key", "Task", "taſk", "\u212aey", "Ключ", "КЛЮЧ", "ключ", "ΟΔΟΣ", "İ", "ı", "TL_BACKEND", "tl_backend", "12", "50", "7",
	"prompt", "meta", "image", "compacted", "limit", "bash", "Read", "x", "a", "%", "_", "-", "\"", "'", "/", "<", ">", "&", ":", "#", "→", "\n", "\t", " ", " ", " ", " ",
	"\\", "^", "$", ".", "(", "[", "😀"}

func keyText(r *rand.Rand) string {
	var b strings.Builder
	for range 1 + r.IntN(8) {
		b.WriteString(keyWords[r.IntN(len(keyWords))])
	}
	return b.String()
}

// keyOf is a key cut from the text of an event — or of random words — in a random case; one with operators is
// quoted, so that it is a regexp of a literal.
func keyOf(r *rand.Rand, from []string) string {
	src := []rune(keyText(r))
	if len(from) > 0 && r.IntN(5) > 0 {
		src = []rune(from[r.IntN(len(from))])
	}
	at := r.IntN(len(src))
	// whole words match far more often than cuts inside them
	for at > 0 && r.IntN(4) > 0 && unicode.IsLetter(src[at-1]) {
		at--
	}
	end := at + 1 + r.IntN(min(12, len(src)-at))
	for end < len(src) && r.IntN(4) > 0 && unicode.IsLetter(src[end]) {
		end++
	}
	key := slices.Clone(src[at:end])
	for i, c := range key {
		switch r.IntN(4) {
		case 0:
			key[i] = unicode.SimpleFold(c)
		case 1:
			key[i] = unicode.ToUpper(c)
		}
	}
	if s := string(key); !plainWorktimeKey(s) {
		return regexp.QuoteMeta(s)
	}
	return string(key)
}

// For random keys and events of every kind the key search of the files finds all that reading every line finds —
// so no prefilter finds more — and the database answers the same.
func TestWorktimeKeySearchProperty(t *testing.T) {
	if testing.Short() {
		t.Skip("property check runs in graft test-heavy")
	}
	const seed = 20261025
	files, matches := 4000, 0
	dir := t.TempDir()
	for n := range files {
		r := rand.New(rand.NewPCG(seed, uint64(n)))
		codex := n%3 == 0
		name := keyClaude
		if codex {
			name = keyCodex
		}
		path := filepath.Join(dir, name)
		var lines []string
		for i := range 6 {
			lines = append(lines, keyRecord(r, codex, time.Date(2026, 10, 10+i, 10, 0, 0, 0, time.UTC), func() string { return keyText(r) }))
		}
		writeWorkFile(t, path, lines)
		var hays []string
		events := map[int][]string{}
		if _, err := transcript.Read(path, nil, func(ev transcript.Event) {
			if isKeyEvent(ev.Role) {
				hays = append(hays, ev.Who+" "+ev.Shown())
				events[ev.Line] = append(events[ev.Line], ev.Who+" "+ev.Shown())
			}
		}); err != nil {
			t.Fatal(err)
		}
		for range 4 {
			key := keyOf(r, hays)
			re, err := regexp.Compile("(?i)" + worktimePattern(key))
			if err != nil {
				t.Fatalf("key %q: %v", key, err)
			}
			literals, err := worktimePrefilter(worktimePattern(key))
			if err != nil {
				t.Fatal(err)
			}
			cond, params, err := worktimeCondition(key)
			if err != nil {
				t.Fatal(err)
			}
			keep := worktimeKeep(literals)
			param := func(name string) string { return params[name] }
			want := 0
			for line, texts := range events {
				for _, text := range texts {
					match := re.MatchString(text)
					if match {
						want++
						matches++
					}
					if match && keep != nil && !keep([]byte(lines[line-1]), transcript.ToolNames{}) {
						t.Errorf("key %q (literals %q): the files lose %q of %s", key, literals, text, lines[line-1])
					}
					got := hayPrefilterHolds(t, cond, lowerUTF8(text), param) && re2Match(tsvUnescape(params["grep"]), text)
					if got != match {
						t.Errorf("key %q: the database answers %v for %q, the files %v (%s %v)", key, got, text, match, cond, params)
					}
				}
			}
			got, err := readKeyTimes(source{Path: path}, re, literals)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != want {
				t.Errorf("key %q (literals %q): %d events found, want %d", key, literals, len(got), want)
			}
		}
		if t.Failed() {
			t.Fatalf("seed %d, file %d", seed, n)
		}
	}
	if matches < files {
		t.Fatalf("%d matches in %d files: the keys hardly match anything", matches, files)
	}
}

// The whole answer — output and code — is one for both paths: each event is on its own day, so each match is a line.
func TestWorktimeAnswersPropertyBothPaths(t *testing.T) {
	const seed = 20261026
	found := 0
	for n := range 300 {
		r := rand.New(rand.NewPCG(seed, uint64(n)))
		codex := n%3 == 0
		var lines, hays []string
		for i := range 8 {
			lines = append(lines, keyRecord(r, codex, time.Date(2026, 10, 12+i, 10, 0, 0, 0, time.UTC), func() string { return keyText(r) }))
		}
		e := keyCorpus(t, codex, lines)
		if _, err := transcript.Read(keyCorpusPath(e, codex), nil, func(ev transcript.Event) {
			if isKeyEvent(ev.Role) {
				hays = append(hays, ev.Who+" "+ev.Shown())
			}
		}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			key := keyOf(r, hays)
			if code, _ := sameKeyAnswer(t, e, key); code == 0 {
				found++
			}
		}
		if t.Failed() {
			t.Fatalf("seed %d, corpus %d: %s", seed, n, strings.Join(lines, "\n"))
		}
	}
	if found < 100 {
		t.Fatalf("only %d answers found a key", found)
	}
}

// A parent gone from the disk and the database is warned of once, however many of its subagents match.
func TestDBWorktimeWarnsOfMissingParentOnce(t *testing.T) {
	e := fakeHome(t)
	dir := filepath.Join(e.home, ".claude", "projects", "-home-x-proj", "90000000-0000-4000-8000-000000000720", "subagents")
	var paths []string
	for i, name := range []string{"agent-a1b2c3d4e5f6.jsonl", "agent-a1b2c3d4e5f7.jsonl"} {
		path := filepath.Join(dir, name)
		writeWorkFile(t, path, []string{workRecord(t, "agent", e.now.Add(time.Duration(i-60)*time.Minute), "ORPHAN-KEY", "")})
		paths = append(paths, path)
	}
	srv := httptest.NewServer(newFakeCH(t, paths, nil))
	defer srv.Close()
	t.Setenv("TL_CLICKHOUSE_URL", srv.URL)
	for _, backend := range []string{backendFiles, backendDB} {
		e.backend = backend
		code, out, stderr := runTL(t, e, "--all", "--worktime", "--grep", "ORPHAN-KEY")
		if code != 0 || strings.Count(stderr, "is missing; subagent uses its own key window") != 1 || strings.Contains(stderr, "reading files instead") {
			t.Errorf("%s: %d %q, stderr %q", backend, code, out, stderr)
		}
	}
}

// The raw prefilter looks for the longest run of letters, digits and _ of the key that the parser never writes itself.
func TestWorktimePrefilterLiterals(t *testing.T) {
	for _, tc := range []struct {
		key  string
		want []string
	}{
		{"AB-123456", []string{"123456"}},
		{"123456-AB", []string{"123456"}},
		{"TL_BACKEND", []string{"TL_BACKEND"}},
		{"100%", []string{"100"}},
		{`"status"`, []string{"status"}},
		{"reset limit", []string{"reset"}},
		{"foo.*barb", []string{"barb"}},
		{"(one|three)", []string{"one", "three"}},
		{"context compacted", nil},
		{"→ <", nil},
	} {
		got, err := worktimePrefilter(worktimePattern(tc.key))
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("worktimePrefilter of %q = %q, %v, want %q", tc.key, got, err, tc.want)
		}
	}
}
