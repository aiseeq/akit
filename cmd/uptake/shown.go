package main

import (
	"regexp"
	"strings"
)

// shownLines are the numbered lines of a file below a refusal of sub, as they are or in a string of JSON.
var shownLines = regexp.MustCompile(`(; closest text, [^\n]*?:)(?:(?:\r?\n {4}\d+\t[^\n]*)+|(?:\\n {4}\d+\\t(?:[^\\"\n]|\\[^n])*)+)`)

// withoutShownText drops the lines of the file a refusal of sub shows: they are not what the tool says, and a file
// may hold any text, that of a usage error or of a success too.
func withoutShownText(out string) string {
	if !strings.Contains(out, "; closest text, ") {
		return out
	}
	return shownLines.ReplaceAllString(out, "$1")
}
