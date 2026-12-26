package taskstate

import (
	"regexp"
	"strings"
)

var peopleNote = regexp.MustCompile(`^- [0-9-]+ [0-9:]+ note — ([^ :]+)`)

// ForPeople keeps the title, sections and human-authored journal notes in ticket format.
func ForPeople(body string, masters ...string) string {
	internal := map[string]bool{"aguard": true, "graft": true, "worker": true, "tk": true}
	for _, name := range masters {
		if name != "" {
			internal[strings.ToLower(name)] = true
		}
	}
	var out []string
	section, journal, take, titled := false, false, false, false
	for line, code := range Lines(body) {
		if !code && strings.HasPrefix(line, "# ") && !section {
			if !titled {
				out = append(out, line)
				titled = true
			}
			continue
		}
		if !code && strings.HasPrefix(line, "## ") {
			if journal {
				break
			}
			section = true
			journal = strings.HasPrefix(line, "## Журнал")
			take = false
			if journal {
				out = append(out, line)
			}
			if journal {
				continue
			}
		}
		if journal && !code && strings.HasPrefix(line, "- ") {
			m := peopleNote.FindStringSubmatch(line)
			take = m != nil && !internal[strings.ToLower(m[1])]
		}
		if section && !journal || take {
			out = append(out, line)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n")) + "\n"
}
