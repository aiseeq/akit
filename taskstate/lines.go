package taskstate

import (
	"iter"
	"strings"

	"github.com/aiseeq/akit/v2/mdfence"
)

const journalHeading = "## Журнал"

// isJournalHeading takes the heading of the journal with blanks at its end too, as in a file with CRLF line ends.
func isJournalHeading(line string) bool {
	rest, ok := strings.CutPrefix(line, journalHeading)
	return ok && strings.TrimRight(rest, blanks) == ""
}

// Lines gives the lines of a ticket, each with whether it is code: of a fenced block, its fences included. A "## " line
// begins a section unless it is code. A fence that nothing closes opens no block, and the journal has none: tk indents
// the text of its records, and a block left open in a note must not hide what follows.
func Lines(body string) iter.Seq2[string, bool] {
	return func(yield func(string, bool) bool) {
		block := 0 // the lines left of the block
		journal := false
		endless := map[fence]bool{} // the search for the end of such a fence has failed above, and would each time
		for rest, more := body, true; more; {
			var line string
			line, rest, more = strings.Cut(rest, "\n")
			if f := fenceOf(line); block == 0 && !journal && f.Mark != "" && !endless[f.bare()] {
				block = f.linesTo(rest)
				endless[f.bare()] = block == 0
			}
			code := block > 0
			if code {
				block--
			} else if IsHeading(line) {
				journal = isJournalHeading(line)
			}
			if isJournalHeading(line) {
				clear(endless) // below it a deep fence has an end that it had not above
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

// OpenBlock finds a block that took in a heading: the lines of its fence and of the heading, from 1. It tells whether a
// block of body is left open: some fence has no pair, or one with words, which only opens, stands inside that block or
// one below. A block that quotes a ticket leaves neither. Without such a block fenceLine is that of a fence without a pair.
func OpenBlock(body string) (fenceLine, headingLine int, open bool) {
	n, unpaired, journal := 0, 0, false
	block, start, nested := fence{}, 0, false
	paired := true // the blocks above end where they should: a fence with words has begun one
	for line, code := range Lines(body) {
		n++
		f := fenceOf(line)
		switch {
		case !code && IsHeading(line):
			journal = isJournalHeading(line)
		case !code:
			if f.Mark != "" && !journal && unpaired == 0 {
				unpaired = n
			}
		case block.Mark == "":
			block, start, nested = f, n, false
			paired = paired || f.Info != ""
		case f.ends(block, block.depth()):
			block = fence{}
		case IsHeading(line) && paired:
			fenceLine, headingLine, paired = start, n, false
		case f.bare().ends(block, block.depth()):
			nested = true
		}
		if nested && headingLine > 0 {
			return fenceLine, headingLine, true
		}
	}
	if headingLine == 0 {
		fenceLine = unpaired
	}
	return fenceLine, headingLine, unpaired > 0
}

// fence is a line that can begin a block, whatever its indent. Without words it can end one.
type fence struct{ mdfence.Fence }

// fenceOf reads the line as a fence, with an empty mark for another line.
func fenceOf(line string) fence {
	f, _ := mdfence.Parse(line)
	return fence{f}
}

// depth is the greatest indent of the fence that ends the block of f: a deeper one is text of the block.
func (f fence) depth() int { return max(len(f.Indent), 3) }

// ends tells whether f ends the block.
func (f fence) ends(block fence, depth int) bool {
	return f.Closes(block.Fence) && len(f.Indent) <= depth
}

// bare is f without its words.
func (f fence) bare() fence {
	f.Info = ""
	return f
}

// noteIndent is the least indent of the lines of a journal record after its first one.
const noteIndent = 6

// linesTo counts the lines of the block that f begins above rest, 0 when nothing ends it.
func (f fence) linesTo(rest string) int {
	n, depth := 1, f.depth()
	for line := range strings.SplitSeq(rest, "\n") {
		n++
		if isJournalHeading(line) {
			depth = min(depth, noteIndent-1) // a block in a record of the journal does not close one above it
		}
		if fenceOf(line).ends(f, depth) {
			return n
		}
	}
	return 0
}
