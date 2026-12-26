package taskstate

import (
	"regexp"
	"strings"
)

var peopleNote = regexp.MustCompile(`^- [0-9-]+ [0-9:]+ note — ([^ :]+)`)

// ForPeople keeps, in ticket format, what people outside the sessions get: the title, the sections above the journal and
// the notes that neither a service nor one of masters wrote. A section below the journal stays out: a note may quote a
// heading, and what follows it is the journal still.
func ForPeople(body string, masters ...string) string {
	internal := map[string]bool{"aguard": true, "graft": true, "worker": true, "tk": true}
	for _, name := range masters {
		if name != "" {
			internal[strings.ToLower(name)] = true
		}
	}
	var out []string
	var journal, past, take bool // in a journal, below the first one, in a note for people
	titled, section := false, false
	for line, code := range Lines(body) {
		switch {
		case !code && IsHeading(line):
			section, take = true, false
			journal = line == journalHeading
			past = past || journal
			if journal || !past {
				out = append(out, line)
			}
			continue
		case !section:
			if !titled && !code && strings.HasPrefix(line, "# ") {
				out, titled = append(out, line), true
			}
			continue
		case journal && strings.HasPrefix(line, "- "):
			m := peopleNote.FindStringSubmatch(line)
			take = m != nil && !internal[strings.ToLower(m[1])]
		}
		if !past || take {
			out = append(out, line)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n")) + "\n"
}
