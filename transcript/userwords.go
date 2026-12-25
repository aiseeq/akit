package transcript

import (
	"fmt"
	"path/filepath"
	"slices"
)

// UserSession gives the id of the Claude Code session a user talks to in the transcript path, or says what the file
// is instead. projects is the folder of the session transcripts (EventRoots.Claude).
func UserSession(path, projects string) (id, alien string) {
	if IsRollout(path) {
		return "", "a Codex transcript, where the session that started it speaks as the user"
	}
	if SubAgentID(path) != "" {
		return "", "a transcript of a sub-agent, where its parent speaks as the user"
	}
	id = FindSessionID(filepath.Base(path))
	if id == "" || filepath.Clean(path) != filepath.Join(projects, filepath.Base(filepath.Dir(path)), id+".jsonl") {
		return "", "the file is not a session transcript of " + projects
	}
	return id, ""
}

// UserEvent picks the words of the user among the events of one line of a UserSession transcript, or says whose words
// the line has. A line without events has nobody's: "".
func UserEvent(events []Event) (ev *Event, whose string) {
	for i := range events {
		if slices.Contains(UserWordRoles, events[i].Role) && !events[i].Sidechain {
			return &events[i], ""
		}
	}
	if len(events) == 0 {
		return nil, ""
	}
	return nil, whoseWords(&events[0])
}

func whoseWords(ev *Event) string {
	switch {
	case ev.Sidechain:
		return "a line of a sub-agent"
	case ev.Role == Agent, ev.Role == Think:
		return "the words of the agent"
	case ev.Role == Peer:
		return fmt.Sprintf("a letter of the session %q", ev.Who)
	case ev.Role == Cmd:
		return "a call of " + ev.Who
	case ev.Role == Out:
		return "the output of " + ev.Who
	}
	return fmt.Sprintf("a record of the program (%s %s)", ev.Role, ev.Who)
}
