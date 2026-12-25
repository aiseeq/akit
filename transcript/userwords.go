package transcript

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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

// TextPart is a run of a user's message: typed, or pasted from somewhere and so of an unknown author.
type TextPart struct {
	Text   string // without the tags of the paste
	Pasted bool
}

var pasteOpen = regexp.MustCompile(`<pasted_content id="([^"<>\n]*)">`)

// SplitPasted divides a message of the user into the typed and the pasted text: Claude Code puts a long paste between
// <pasted_content id="X"> and </pasted_content id="X">. Without the closing tag the paste goes to the end. The words in
// a paste may be anyone's: an agent's, a colleague's or the user's own.
func SplitPasted(text string) []TextPart {
	var parts []TextPart
	for {
		at := pasteOpen.FindStringSubmatchIndex(text)
		if at == nil {
			break
		}
		if at[0] > 0 {
			parts = append(parts, TextPart{Text: text[:at[0]]})
		}
		pasted, rest, _ := strings.Cut(text[at[1]:], fmt.Sprintf("</pasted_content id=%q>", text[at[2]:at[3]]))
		parts = append(parts, TextPart{Text: pasted, Pasted: true})
		text = rest
	}
	if text != "" || len(parts) == 0 {
		parts = append(parts, TextPart{Text: text})
	}
	return parts
}
