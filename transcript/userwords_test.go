package transcript

import "testing"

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
