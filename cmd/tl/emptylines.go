package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"
)

// emptyLines collects the requested lines that hold no event, as spans by the ID they were asked with: a range of
// a transcript has many of them, and one notice names them all.
type emptyLines map[string][][2]int

func (e emptyLines) add(ref eventRef) {
	spans := e[ref.id]
	if n := len(spans); n > 0 && spans[n-1][1]+1 == ref.line {
		spans[n-1][1]++
		return
	}
	e[ref.id] = append(spans, [2]int{ref.line, ref.line})
}

// print writes the notices of the transcripts in refs, one line each, and forgets them.
func (e emptyLines) print(w io.Writer, refs []eventRef) {
	for _, ref := range refs {
		spans := e[ref.id]
		if len(spans) == 0 {
			continue
		}
		lines := make([]string, len(spans))
		for i, s := range spans {
			lines[i] = strconv.Itoa(s[0])
			if s[1] > s[0] {
				lines[i] = fmt.Sprintf("%d-%d", s[0], s[1])
			}
		}
		fmt.Fprintf(w, "tl: no event at %s:%s (service record, unparsable line or out of range)\n", strings.TrimPrefix(ref.id, idPrefix), strings.Join(lines, ","))
		delete(e, ref.id)
	}
}
