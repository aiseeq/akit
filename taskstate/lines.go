package taskstate

import (
	"cmp"
	"iter"
	"strings"
)

const journalHeading = "## Журнал"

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
				journal = line == journalHeading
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

// OpenBlock finds a block that the author did not close: its line, from 1, and the line of the first heading it took in,
// 0 when it took none. The marks pair up in order: the next block closes the open one, and either a mark is left without
// a pair before the next heading, or a fence with words, which only opens, stands inside. A block that quotes a ticket
// leaves neither.
func OpenBlock(body string) (fenceLine, headingLine int) {
	lines := strings.Split(body, "\n")
	journal := false
	single := 0
	open, hidden, openMark := 0, 0, "" // the block with a heading inside, while its last line can be the first of another
	for at := 0; at < len(lines); at++ {
		line := lines[at]
		if IsHeading(line) {
			journal = line == journalHeading
			open = 0
		}
		if journal || !opens(line) {
			continue
		}
		mark, _ := fence(line)
		sameKind := strings.HasPrefix(mark, openMark)
		follows := open > 0 && sameKind && strings.TrimSpace(line) == mark
		n := blockLines(line, strings.Join(lines[at+1:], "\n"))
		if n == 0 {
			if follows {
				return open, hidden
			}
			single = cmp.Or(single, at+1)
			continue
		}
		heading, inner := 0, false
		for i, text := range lines[at+1 : at+n-1] {
			if heading == 0 && IsHeading(text) {
				heading = at + i + 2
			}
			within, depth := fence(text)
			inner = inner || opens(text) && strings.HasPrefix(within, mark) && depth <= closingDepth(line)
		}
		switch {
		case follows:
		case heading > 0:
			open, hidden, openMark = at+1, heading, mark
		case sameKind:
			open = 0
		default:
			inner = false
		}
		if inner && open > 0 {
			return open, hidden
		}
		at += n - 1
	}
	return single, 0
}

// noteIndent is the least indent of the lines of a journal record after its first one.
const noteIndent = 6

// blockLines counts the lines of the block that line opens before rest, 0 when it opens none or nothing closes it.
func blockLines(line, rest string) int {
	if !opens(line) {
		return 0
	}
	mark, _ := fence(line)
	limit := closingDepth(line)
	n := 1
	for next := range strings.SplitSeq(rest, "\n") {
		n++
		if next == journalHeading {
			limit = min(limit, noteIndent-1) // a block in a record of the journal does not close one above it
		}
		closing, depth := fence(next)
		if strings.HasPrefix(closing, mark) && depth <= limit && strings.TrimSpace(next) == closing {
			return n
		}
	}
	return 0
}

// opens tells whether the line has the form of the first one of a block.
func opens(line string) bool {
	mark, _ := fence(line)
	return mark != "" && (mark[0] != '`' || !strings.Contains(strings.TrimLeft(strings.TrimSpace(line), "`"), "`"))
}

// closingDepth is the greatest indent of the fence that closes the block of line: a deeper one is text of the block.
func closingDepth(line string) int {
	_, indent := fence(line)
	return max(indent, 3)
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
