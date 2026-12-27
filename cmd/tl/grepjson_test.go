package main

import (
	"strings"
	"testing"
	"time"
)

// --grep --json prints the lines of the events --grep finds, as --raw --json prints those of its own.
func TestGrepJSON(t *testing.T) {
	plainMask(t)
	const id = "6a7b8c9d-0000-4000-8000-000000000006"
	key := "sk" + "-proj-" + strings.Repeat("x9Y8", 6)
	call := func(at, tool, input string) string {
		return `{"type":"tool_use","id":"` + at + `","name":"` + tool + `","input":` + input + `}`
	}
	record := func(at string, parts ...string) string {
		return `{"type":"assistant","timestamp":"2026-10-25T` + at + `Z","message":{"id":"m` + at + `","content":[` + strings.Join(parts, ",") + `]}}`
	}
	first := record("10:00:01", call("a", "Bash", `{"command":"echo marker A"}`), call("b", "Bash", `{"command":"echo marker B"}`))
	agent := record("10:00:02", call("c", "Agent", `{"prompt":"read `+key+`"}`))
	text := record("10:00:03", `{"type":"text","text":"the marker and the name Agent"}`)
	attach := `{"type":"attachment","timestamp":"2026-10-25T10:00:04Z","attachment":{"type":"invoked_skills","skills":[{"name":"one"}]}}`
	e := fakeHome(t)
	path := writeReviewClaude(t, e, "-home-x-proj", id, first, agent, text, attach)
	rollout := writeReviewCodex(t, e, "w1", "0199bbbb-0000-7000-8000-000000000002", "codex marker", time.Date(2026, 10, 25, 10, 0, 5, 0, time.UTC))
	probeServe(t, &e, []string{path, rollout}, nil)
	masked := strings.ReplaceAll(agent, key, "[скрыто:sk]")
	lines := func(rows ...string) string {
		if len(rows) == 0 {
			return ""
		}
		return strings.Join(rows, "\n") + "\n"
	}
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"a line of two events once", []string{"--all", "--role", "cmd", "--grep", "marker"}, lines(first)},
		{"name of a tool, masked", []string{"--all", "--role", "cmd", "--grep", "^Agent "}, lines(masked)},
		{"name of an attachment", []string{"--all", "--role", "attach", "--grep", "^invoked_skills "}, lines(attach)},
		{"default roles", []string{"--all", "--grep", "marker"}, lines(text)},
		{"session", []string{id, "--role", "all", "--grep", "marker"}, lines(first, text)},
		{"since", []string{"--all", "--role", "all", "--grep", "marker", "--since", "2026-10-25T10:00:03Z"}, lines(text)},
		{"until", []string{"--all", "--role", "all", "--grep", "marker", "--until", "2026-10-25T10:00:02Z"}, lines(first)},
		{"max counts events", []string{"--all", "--role", "all", "--grep", "marker", "--max", "2"}, lines(first, text)},
		{"max", []string{"--all", "--role", "all", "--grep", "marker", "--max", "1"}, lines(text)},
		{"with raw", []string{"--all", "--role", "all", "--grep", "marker", "--raw", `"text"`}, lines(text)},
		{"references", []string{id + ":1-3", "--role", "all", "--grep", "marker"}, lines(first, text)},
		{"none", []string{"--all", "--grep", "nowhere"}, ""},
	} {
		code, out, errOut := runTL(t, e, append(test.args, "--json")...)
		wantCode := 0
		if test.want == "" {
			wantCode = exitNone
		}
		note := map[string]string{"max counts events": "1", "max": "2"}[test.name]
		if note != "" {
			note = "tl: " + note + " earlier not shown (--since, --grep or --max 0)\n"
		}
		if code != wantCode || out != test.want || errOut != note {
			t.Errorf("%s: exit %d, stderr %q\n got %s\nwant %s", test.name, code, errOut, out, test.want)
		}
	}
	code, out, errOut := runTL(t, e, "--all", "--codex", "--role", "all", "--grep", "codex marker", "--json")
	if code != 0 || strings.Count(out, "\n") != 1 || !strings.Contains(out, `"response_item"`) || errOut != "" {
		t.Errorf("codex: exit %d, stderr %q, output %s", code, errOut, out)
	}
	for _, args := range [][]string{{"--all", "--grep", "marker"}, {"--all", "--role", "attach,agent", "--grep", "skills|marker"}} {
		_, grep, _ := runTL(t, e, append(args, "--json")...)
		raw := append([]string{}, args...)
		raw[len(raw)-2] = "--raw"
		if _, out, _ := runTL(t, e, append(raw, "--json", "--since", "2d")...); grep == "" || out != grep {
			t.Errorf("%q: --grep %q, --raw %q", args, grep, out)
		}
	}
}

func TestGrepJSONCombinations(t *testing.T) {
	t.Parallel()
	for want, args := range map[string][]string{
		"--json works with --grep or --raw":       {"--json"},
		"--json cannot be used with --usage":      {"--json", "--grep", "x", "--usage"},
		"-C or --around: it prints the whole":     {"--json", "--grep", "x", "-C", "2"},
		"--around: it prints the whole line of e": {"--json", "--grep", "x", "--around", "20"},
	} {
		if _, err := parseArgs(args, time.Now()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want %q", args, err, want)
		}
	}
}
