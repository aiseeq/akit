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
//   - the text of a quote (">") is prose, its fences too;
//   - a block that nothing closes runs to the end of the text, also when the list item it stands in ends before, and a
//     fence closes the block of an item from a lesser indent too;
//   - a list marker with nothing after it opens no item;
//   - prose at a lesser indent ends the item, also when it goes on with the paragraph of the item.
package mdfence

import (
	"iter"
	"regexp"
	"strings"
)

// Fence is a line that opens or closes a code block.
type Fence struct {
	Mark   string // the run of three or more ` or ~
	Indent string // the spaces and tabs before it
	Info   string // the words after it, without the spaces around them
}

// Parse reads a line as a fence. A line with more backticks after a run of them is none: it is code within the line.
// A deep indent, with which the line may be no fence where it stands, is for the caller to judge.
func Parse(line string) (fence Fence, ok bool) {
	text := strings.TrimSpace(line)
	for _, char := range []string{"`", "~"} {
		info := strings.TrimLeft(text, char)
		if mark := text[:len(text)-len(info)]; len(mark) >= 3 && (char == "~" || !strings.Contains(info, char)) {
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			return Fence{Mark: mark, Indent: indent, Info: strings.TrimSpace(info)}, true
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
	Text string // the line without its indent, list markers and spaces at the end; in code too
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
	block  int   // the line of the fence that opened the block, 0 outside one
	fence  Fence
}

// Next is the line after those given before; raw has no end of line.
func (w *Walker) Next(raw string) Line {
	w.number++
	text := strings.TrimSpace(raw)
	if text == "" {
		if w.block > 0 {
			return Line{Raw: raw, Kind: CodeLine, Block: w.block}
		}
		return Line{Raw: raw}
	}
	indent := column(0, raw[:strings.Index(raw, text)])
	for w.block == 0 && len(w.items) > 0 && indent < w.items[len(w.items)-1] {
		w.items = w.items[:len(w.items)-1]
	}
	base := 0
	if len(w.items) > 0 {
		base = w.items[len(w.items)-1]
	}
	deep := indent >= base+codeIndent
	content, items, deepInItem := cutMarkers(text, indent)
	line := Line{Raw: raw, Text: content}
	if w.block > 0 {
		if fence, ok := Parse(text); ok && !deep && fence.Closes(w.fence) {
			w.block = 0
			line.Kind = FenceLine
			return line
		}
		line.Kind, line.Block = CodeLine, w.block
		return line
	}
	if deep {
		line.Kind = CodeLine
		return line
	}
	w.items = append(w.items, items...)
	if deepInItem {
		line.Kind = CodeLine
	} else if fence, ok := Parse(content); ok {
		w.fence, w.block = fence, w.number
		line.Kind, line.Block = FenceLine, w.number
	}
	return line
}

var markerRE = regexp.MustCompile(`^(?:[-*+]|[0-9]{1,9}[.)])[ \t]+`)

// cutMarkers takes the markers of list items off text, which stands at column at: the columns where the text of each
// item begins, and whether what is left stands so far from the last marker that it is code.
func cutMarkers(text string, at int) (content string, items []int, code bool) {
	rule := len(text) - len(strings.TrimRight(text, "-* \t")) // a row of marks alone is a rule across the page
	for {
		marker := markerRE.FindString(text)
		if marker == "" || len(text) <= rule {
			return text, items, false
		}
		text = text[len(marker):]
		sign := strings.TrimRight(marker, " \t")
		end := column(at, sign)
		at = column(end, marker[len(sign):])
		if at > end+codeIndent { // the first space belongs to the marker
			return text, append(items, end+1), true
		}
		items = append(items, at)
	}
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
