package edit_test

import (
	"strings"
	"testing"

	"github.com/aiseeq/akit/v2/edit"
)

// A caller that looks for the place itself gets the texts in the line ends of the file.
func TestTextsForFollowsTheLineEndsOfTheFile(t *testing.T) {
	const spec = "<<<<<<< SEARCH\none\ntwo\n=======\nthree\nfour\n>>>>>>> REPLACE\n"
	const oldLF, newLF = "one\ntwo", "three\nfour"
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	for _, tc := range []struct{ name, spec, content, old, repl string }{
		{"spec and file in CRLF", crlf(spec), crlf("one\ntwo\n"), crlf(oldLF), crlf(newLF)},
		{"spec in CRLF, file in LF", crlf(spec), "one\ntwo\n", oldLF, newLF},
		{"spec in LF, file in CRLF", spec, crlf("one\ntwo\n"), oldLF, newLF},
		{"spec and file in LF", spec, "one\ntwo\n", oldLF, newLF},
	} {
		edits, err := edit.ParseSpecFor(strings.NewReader(tc.spec), "file.txt")
		if err != nil || len(edits) != 1 {
			t.Fatalf("%s: %d edits, %v", tc.name, len(edits), err)
		}
		if old, repl := edits[0].TextsFor(tc.content); old != tc.old || repl != tc.repl {
			t.Errorf("%s: %q, %q; want %q, %q", tc.name, old, repl, tc.old, tc.repl)
		}
	}
}
