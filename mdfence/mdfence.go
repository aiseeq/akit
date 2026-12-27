// Package mdfence tells the code blocks of a Markdown text from its prose, line by line, by the rules of CommonMark.
//
// Lines walks a whole text and knows its lists:
//
//	for number, line := range mdfence.Lines(text) {
//		if line.Kind == mdfence.TextLine {
//			// line.Raw is prose at line number
//		}
//	}
//
// Walker gives the same line by line, for a caller whose next line depends on the answer to the last one.
//
// Parse reads one line, for a caller with its own rules of what a block is.
//
// The simplifications:
//   - the text of a quote (">") is prose, its code and headings too, and the line after it may go on with that prose;
//   - HTML is a paragraph like others: it does not end a list item, an indented line right after it is prose, and a
//     fence in it opens a block;
//   - the definition of a link is a paragraph like others;
//   - a block that nothing closes runs to the end of the text, also when the list item it stands in ends before, and a
//     fence closes the block of an item from a lesser indent too.
package mdfence

import (
	"iter"
	"regexp"
	"strings"
)

// blanks are what Markdown takes for blank in a line, "\r" for the end of the line; a no-break space is text.
const blanks = " \t\r\n"

// Fence is a line that opens or closes a code block.
type Fence struct {
	Mark   string // the run of three or more ` or ~
	Indent string // the spaces and tabs before it
	Info   string // the words after it, without the spaces around them
}

// Parse reads a line as a fence. A line with more backticks after a run of them is none: it is code within the line.
// A deep indent, with which the line may be no fence where it stands, is for the caller to judge.
func Parse(line string) (fence Fence, ok bool) {
	text := strings.Trim(line, blanks)
	for _, char := range []string{"`", "~"} {
		info := strings.TrimLeft(text, char)
		if mark := text[:len(text)-len(info)]; len(mark) >= 3 && (char == "~" || !strings.Contains(info, char)) {
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			return Fence{Mark: mark, Indent: indent, Info: strings.Trim(info, blanks)}, true
		}
	}
	return Fence{}, false
}

// Closes tells whether f ends the block that open began: a run of the same character, no shorter, with no words. The
// indent of f is for the caller to judge.
func (f Fence) Closes(open Fence) bool {
	return open.Mark != "" && f.Info == "" && strings.HasPrefix(f.Mark, open.Mark)
}

// Kind is what a line is.
type Kind int

// The kinds of a Line.
const (
	TextLine  Kind = iota
	CodeLine       // in a block between its fences, or code by its indent
	FenceLine      // opens or closes a block
)

// Line is a line of a text.
type Line struct {
	Raw  string // the line as it is
	Text string // the line without its indent, list markers and spaces at the end; in code and in a paragraph too
	Kind Kind
	// Block is the number of the line that opened the block still open after this line, 0 without one: at a closing
	// fence and at code by its indent. That of the last line tells whether the text leaves a block open.
	Block int
}

// Lines gives the lines of text, as strings.Split cuts them, with their numbers from 1.
func Lines(text string) iter.Seq2[int, Line] {
	return func(yield func(int, Line) bool) {
		var w Walker
		for raw := range strings.SplitSeq(text, "\n") {
			if line := w.Next(raw); !yield(w.number, line) {
				return
			}
		}
	}
}

// codeIndent is how much deeper than the text around it a line has to stand to be code.
const codeIndent = 4

// Walker walks a text whose lines come one at a time. The zero value stands before the first line.
type Walker struct {
	number int   // of the last line; what follows is what the lines up to it leave open
	items  []int // the columns where the text of the open list items begins, the outer first
	bare   bool  // the last item has a marker and no text yet
	block  int   // the line of the fence that opened the block, 0 outside one
	fence  Fence
	open   paragraph
}

// paragraph tells what paragraph the next line may go on with.
type paragraph int

const (
	noParagraph    paragraph = iota
	itemParagraph            // in the last open item, or in the text outside of any
	quoteParagraph           // in a quote there
)

// Next is the line after those given before; raw has no end of line.
func (w *Walker) Next(raw string) Line {
	w.number++
	text := strings.Trim(raw, blanks)
	if text == "" {
		if w.block > 0 {
			return Line{Raw: raw, Kind: CodeLine, Block: w.block}
		}
		if w.bare { // text after a blank line is not of this item
			w.items = w.items[:len(w.items)-1]
		}
		w.bare, w.open = false, noParagraph
		return Line{Raw: raw}
	}
	indent := column(0, raw[:strings.Index(raw, text)])
	tail := ruleTail(text)
	cut := cutMarkers(text, indent, tail, false)
	line := Line{Raw: raw, Text: cut.text}
	if w.block == 0 {
		return w.outside(line, text, indent, tail, cut)
	}
	base := 0
	if len(w.items) > 0 {
		base = w.items[len(w.items)-1]
	}
	if fence, ok := Parse(text); ok && indent < base+codeIndent && fence.Closes(w.fence) {
		w.block = 0
		line.Kind = FenceLine
		return line
	}
	line.Kind, line.Block = CodeLine, w.block
	return line
}

// outside goes on with a line that stands outside of any block; text is the line without its indent, cut is the line as
// it is when it goes on with no paragraph.
func (w *Walker) outside(line Line, text string, indent, tail int, cut cutLine) Line {
	within, base := len(w.items), 0 // the items the line stands in by its indent, and where the last of them begins
	for within > 0 && indent < w.items[within-1] {
		within--
	}
	if within > 0 {
		base = w.items[within-1]
	}
	if indent >= base+codeIndent {
		if w.open == noParagraph { // code does not interrupt a paragraph
			w.items, w.bare = w.items[:within], false
			line.Kind = CodeLine
		}
		return line
	}
	goesOn := w.open == itemParagraph && within == len(w.items)
	if goesOn && isUnderline(text) { // the paragraph was a heading
		w.open = noParagraph
		return line
	}
	if goesOn {
		cut = cutMarkers(text, indent, tail, true)
	}
	starts := startsParagraph(cut.text, tail)
	if w.open != noParagraph && len(cut.items) == 0 && starts == itemParagraph {
		return line // also at a lesser indent than the paragraph
	}
	w.items, w.bare = append(w.items[:within], cut.items...), cut.text == ""
	w.open = noParagraph
	if cut.code {
		line.Kind = CodeLine
	} else if fence, ok := Parse(cut.text); ok {
		w.fence, w.block = fence, w.number
		line.Kind, line.Block = FenceLine, w.number
	} else {
		w.open = starts
	}
	return line
}

var markerRE = regexp.MustCompile(`^(?:[-*+]|[0-9]{1,9}[.)])(?:[ \t]+|$)`)

// isUnderline tells whether a line makes the paragraph above it a heading.
func isUnderline(text string) bool {
	return strings.Trim(text, "-") == "" || strings.Trim(text, "=") == ""
}

// isHeading is asked about a text without blanks around it.
func isHeading(text string) bool {
	words := strings.TrimLeft(text, "#")
	return len(text)-len(words) <= 6 && (words == "" || strings.Contains(blanks, words[:1]))
}

// ruleTail is how much of the end of a text is one of the marks of a rule and blanks. It is counted once for a line:
// a line of many markers would be read from each of them to its end otherwise.
func ruleTail(text string) int {
	last := text[len(text)-1:]
	if !strings.Contains("-*_", last) {
		return 0
	}
	return len(text) - len(strings.TrimRight(text, last+blanks))
}

// isRule tells whether the end of a text is a rule, as "* * *"; tail is that of the whole.
func isRule(end string, tail int) bool {
	return end != "" && len(end) <= tail && strings.Count(end, end[:1]) >= 3
}

// startsParagraph tells what paragraph a line with this text leaves open when it goes on with none.
func startsParagraph(text string, tail int) paragraph {
	kind := itemParagraph
	for strings.HasPrefix(text, ">") {
		kind = quoteParagraph
		text = cutMarkers(strings.TrimLeft(text[1:], blanks), 0, tail, false).text
	}
	if _, fence := Parse(text); fence || text == "" || isHeading(text) || isRule(text, tail) {
		return noParagraph
	}
	return kind
}

// cutLine is a line without the markers of the list items it opens.
type cutLine struct {
	text  string
	items []int // the columns where the text of each item begins
	code  bool  // the text stands so far from the last marker that it is code
}

// cutMarkers takes the markers off text, which stands at column at. In a paragraph only some of them open an item.
func cutMarkers(text string, at, tail int, inParagraph bool) cutLine {
	cut := cutLine{text: text}
	for !isRule(cut.text, tail) {
		marker := markerRE.FindString(cut.text)
		sign := strings.TrimRight(marker, blanks)
		if marker == "" || inParagraph && (marker == cut.text || len(sign) > 1 && strings.TrimLeft(sign[:len(sign)-1], "0") != "1") {
			break
		}
		inParagraph = false
		cut.text = cut.text[len(marker):]
		end := column(at, sign)
		at = column(end, marker[len(sign):])
		if cut.text == "" || at > end+codeIndent { // the first space belongs to the marker
			cut.items, cut.code = append(cut.items, end+1), cut.text != ""
			break
		}
		cut.items = append(cut.items, at)
	}
	return cut
}

// column is where text that begins at column from ends. A tab leads to the next multiple of four.
func column(from int, text string) int {
	for _, char := range text {
		from++
		if char == '\t' {
			from = (from + 3) / 4 * 4
		}
	}
	return from
}
