package transcript

import (
	"slices"
	"testing"
)

func TestUserSession(t *testing.T) {
	const id = "1a2b3c4d-0000-4000-8000-000000000001"
	for path, own := range map[string]bool{
		"/h/.claude/projects/-p/" + id + ".jsonl":                                    true,
		"/h/.claude/projects/-p/" + id + "/subagents/agent-abcdef.jsonl":             false,
		"/h/.claude/projects/-p/rollout-2026-10-31T09-00-00-" + id + ".jsonl":        false,
		"/h/.claude/projects/-p/deeper/" + id + ".jsonl":                             false,
		"/h/.claude/projects/-p/notes.jsonl":                                         false,
		"/h/.local/state/worker/w1/claude/projects/-p/" + id + ".jsonl":              false,
		"/h/.codex/sessions/2026/10/31/rollout-2026-10-31T09-00-00-" + id + ".jsonl": false,
	} {
		got, alien := UserSession(path, "/h/.claude/projects")
		if (got == id) != own || (alien == "") != own {
			t.Errorf("%s: id %q, alien %q", path, got, alien)
		}
	}
}

func TestUserEvent(t *testing.T) {
	agent, user, ask := Event{Role: Agent}, Event{Role: User}, Event{Role: Ask}
	side := Event{Role: User, Sidechain: true}
	for name, c := range map[string]struct {
		events []Event
		role   Role
		whose  string
	}{
		"user":      {[]Event{agent, user}, User, ""},
		"ask":       {[]Event{ask}, Ask, ""},
		"agent":     {[]Event{agent}, "", "the words of the agent"},
		"sidechain": {[]Event{side}, "", "a line of a sub-agent"},
		"nothing":   {},
	} {
		ev, whose := UserEvent(c.events)
		if whose != c.whose || (ev != nil) != (c.role != "") || ev != nil && ev.Role != c.role {
			t.Errorf("%s: %+v, %q", name, ev, whose)
		}
	}
}

func TestSplitPasted(t *testing.T) {
	typed := func(s string) TextPart { return TextPart{Text: s} }
	pasted := func(s string) TextPart { return TextPart{Text: s, Pasted: true} }
	for name, c := range map[string]struct {
		text string
		want []TextPart
	}{
		"no paste": {"do it", []TextPart{typed("do it")}},
		"empty":    {"", []TextPart{typed("")}},
		"between typed words": {"\"\n\n<pasted_content id=\"ab12\">\nShall I?\n</pasted_content id=\"ab12\">\n\n\" - yes",
			[]TextPart{typed("\"\n\n"), pasted("\nShall I?\n"), typed("\n\n\" - yes")}},
		"nothing else": {"<pasted_content id=\"ab12\">\nShall I?\n</pasted_content id=\"ab12\">", []TextPart{pasted("\nShall I?\n")}},
		"two with one id": {"<pasted_content id=\"a\">x</pasted_content id=\"a\"> yes <pasted_content id=\"a\">y</pasted_content id=\"a\"> no",
			[]TextPart{pasted("x"), typed(" yes "), pasted("y"), typed(" no")}},
		"a paste of a paste": {"<pasted_content id=\"a\">x <pasted_content id=\"b\">y</pasted_content id=\"b\"> z</pasted_content id=\"a\"> yes",
			[]TextPart{pasted("x <pasted_content id=\"b\">y</pasted_content id=\"b\"> z"), typed(" yes")}},
		"a plain closing tag": {"<pasted_content id=\"a\">x</pasted_content> yes", []TextPart{pasted("x"), typed(" yes")}},
		"no closing tag":      {"look: <pasted_content id=\"a\">x\ny", []TextPart{typed("look: "), pasted("x\ny")}},
		"a word about tags":   {"why is <pasted_content> shown?", []TextPart{typed("why is <pasted_content> shown?")}},
	} {
		if got := SplitPasted(c.text); !slices.Equal(got, c.want) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}
