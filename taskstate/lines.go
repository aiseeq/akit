package taskstate

import (
	"iter"
	"strings"
)

// Lines gives the lines of a ticket, each with whether it is code: of a fenced block, its fences included. A "## " line
// begins a section unless it is code. A fence that nothing closes opens no block, and the journal has none: tk indents
// the text of its records, and a block left open in a note must not hide what follows.
func Lines(body string) iter.Seq2[string, bool] {
	return func(yield func(string, bool) bool) {
		block := 0 // the lines left of the block
		journal := false
		for rest, more := body, true; more; {
			var line string
			line, rest, more = strings.Cut(rest, "\n")
			if block == 0 && !journal {
				block = blockLines(line, rest)
			}
			code := block > 0
			if code {
				block--
			} else if IsHeading(line) {
				journal = line == "## Журнал"
			}
			if !yield(line, code) {
				return
			}
		}
	}
}

// IsHeading tells whether a line that is not code begins a section.
func IsHeading(line string) bool { return strings.HasPrefix(line, "## ") }

// Title is the first line that is not blank, when it is a "# " one: a later line of that form is text.
func Title(body string) (title string, ok bool) {
	for line := range strings.SplitSeq(body, "\n") {
		if strings.TrimSpace(line) != "" {
			return strings.CutPrefix(line, "# ")
		}
	}
	return "", false
}

// blockLines counts the lines of the block that line opens before rest, 0 when it opens none.
func blockLines(line, rest string) int {
	mark, indent := fence(line)
	if mark == "" || mark[0] == '`' && strings.Contains(strings.TrimLeft(strings.TrimSpace(line), "`"), "`") {
		return 0
	}
	n := 1
	for next := range strings.SplitSeq(rest, "\n") {
		n++
		// Deeper by four, a fence is text of the block, or of a journal record below an unclosed one.
		closing, depth := fence(next)
		if strings.HasPrefix(closing, mark) && depth < indent+4 && strings.TrimSpace(next) == closing {
			return n
		}
	}
	return 0
}

// fence is the run of three or more ` or ~ that begins the line, and its indent.
func fence(line string) (mark string, indent int) {
	text := strings.TrimLeft(line, " \t")
	for _, char := range []string{"`", "~"} {
		if mark := text[:len(text)-len(strings.TrimLeft(text, char))]; len(mark) >= 3 {
			return mark, len(line) - len(text)
		}
	}
	return "", 0
}
