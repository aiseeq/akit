package main

import (
	"regexp"
	"slices"
	"strings"
)

// waitForms goes with the usage line of tk wait: TEXT there does not say that a date comes first.
const waitForms = `  TEXT starts with a date: tk wait ID --until '2026-12-29 09:00: what is awaited'
  the same: tk wait ID '2026-12-29 09:00' 'what is awaited'
`

// signalForms goes with the usage line of tk signal: what it does and what it prints.
const signalForms = `  For a watcher: one trouble, one open ticket. The tickets of CLASS are CLASS and CLASS-NUMBER[-NUMBER].
  An open one gets the note; when there is none, a new one is created from --text under a free name.
  Prints one line, exit code 0 for each:
    created SLUG PATH
    noted SLUG PATH
    tracked SLUG PATH   open, but its file is under git: nothing is written, bring the note to its master another way
    none [SLUG PATH]    none is open and there is no --text; the last closed one is named, if any
`

// newAdvice names what the draft check returns most drafts for.
const newAdvice = `Before you file a draft, see to what most drafts are returned for:
  - name every place that calls the code to be changed, and what else the change can break;
  - open the quoted request at its source, with what its author said later;
  - the acceptance has to fail without the change.
`

const wholeHelpHint = "(tk -h: all commands and flags, statuses, exit codes)\n"

var (
	// flagEntryRE is the first line of a flag entry with the argument name: "  --until TEXT   wait: …".
	flagEntryRE = regexp.MustCompile(`^  (--[a-z-]+)(?: +[A-Z][A-Z|-]*)? +`)
	// flagLabelRE is a label of a flag entry, the commands the text after it is about: "new/set: ", "check, done: ".
	flagLabelRE = regexp.MustCompile(`(?:^|[;,] )([a-z]+(?:(?:/|, )[a-z]+)*): `)
	flagNameRE  = regexp.MustCompile(`--[a-z][a-z-]*`)
)

type flagEntry struct {
	name   string
	lines  []string // as printed, continuation lines included
	labels []string
}

// flagEntries reads the Flags section of the help. An entry that starts without a label is for every command
// that takes the flag, so it has no labels.
func flagEntries(help string) []flagEntry {
	_, section, _ := strings.Cut(help, "\nFlags:\n")
	var entries []flagEntry
	open := false
	for line := range strings.Lines(section) {
		blank := strings.TrimSpace(line) == ""
		if !blank && line[0] != ' ' {
			break // the next section
		}
		if m := flagEntryRE.FindStringSubmatch(line); m != nil {
			entries = append(entries, flagEntry{name: m[1], lines: []string{line}, labels: flagLabels(line[len(m[0]):])})
			open = true
			continue
		}
		open = open && !blank && strings.HasPrefix(line, "   ")
		if open {
			last := &entries[len(entries)-1]
			last.lines = append(last.lines, line)
		}
	}
	return entries
}

func flagLabels(text string) []string {
	if first := flagLabelRE.FindStringIndex(text); first == nil || first[0] != 0 {
		return nil
	}
	var labels []string
	for _, m := range flagLabelRE.FindAllStringSubmatch(text, -1) {
		labels = append(labels, strings.FieldsFunc(m[1], func(r rune) bool { return r == '/' || r == ',' || r == ' ' })...)
	}
	return labels
}

// commandUsage is the usage lines of one command, "" for an unknown one.
func commandUsage(help, cmd string) string {
	section, _, _ := strings.Cut(help, "\nFlags:\n")
	var out strings.Builder
	for line := range strings.Lines(section + "\n") {
		if strings.HasPrefix(line, "  tk "+cmd+" ") || line == "  tk "+cmd+"\n" {
			out.WriteString(line)
		}
	}
	return out.String()
}

// subUsage is what the help says about one command: its usage lines and the entries of its flags, "" for an unknown
// command. A flag belongs to the command when a usage line of the command names it or a label of the entry names the
// command. When the two disagree the entry is shown, so a forgotten label or usage line does not hide a flag.
func subUsage(help, cmd string) string {
	lines := commandUsage(help, cmd)
	if lines == "" {
		return ""
	}
	entries := flagEntries(help)
	usageLines, _, _ := strings.Cut(help, "\nFlags:\n")
	own, anywhere := flagNames(lines), flagNames(usageLines)
	described := map[string]bool{} // the flags with an entry that is about this command
	for _, e := range entries {
		if len(e.labels) == 0 || slices.Contains(e.labels, cmd) {
			described[e.name] = true
		}
	}
	var out strings.Builder
	out.WriteString(lines + commandForms(cmd))
	for _, e := range entries {
		var show bool
		switch {
		case slices.Contains(e.labels, cmd):
			show = true
		case len(e.labels) == 0:
			show = own[e.name] || !anywhere[e.name]
		default: // labelled for other commands only
			show = own[e.name] && !described[e.name]
		}
		if show {
			out.WriteString(strings.Join(e.lines, ""))
		}
	}
	if cmd == "new" {
		out.WriteString(newAdvice)
	}
	out.WriteString(wholeHelpHint)
	return out.String()
}

func flagNames(text string) map[string]bool {
	names := map[string]bool{}
	for _, name := range flagNameRE.FindAllString(text, -1) {
		names[name] = true
	}
	return names
}

func commandForms(cmd string) string {
	switch cmd {
	case "wait":
		return waitForms
	case "signal":
		return signalForms
	}
	return ""
}

// helpText answers -h: about the command it stands with, or the whole help.
func helpText(args []string) string {
	if len(args) > 0 {
		if text := subUsage(usage, args[0]); text != "" {
			return text
		}
	}
	return usage
}

// usageHint follows a usage error: how the command is called. Its last line marks the output as a usage error for
// the programs that read it, so it stays the same for every command.
func usageHint(args []string) string {
	hint := "(tk -h for usage)\n"
	if len(args) > 0 {
		if lines := commandUsage(usage, args[0]); lines != "" {
			return lines + commandForms(args[0]) + hint
		}
	}
	return hint
}

// commandAliases replaces the names agents write for a command of tk: list is ls; help and help COMMAND are -h.
func commandAliases(args []string) []string {
	if len(args) == 0 {
		return args
	}
	switch args[0] {
	case "list":
		return append([]string{"ls"}, args[1:]...)
	case "help":
		if len(args) > 1 {
			return append(commandAliases(args[1:]), "-h")
		}
		return []string{"-h"}
	}
	return args
}
