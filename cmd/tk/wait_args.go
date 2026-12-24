package main

import (
	"errors"
	"strings"
	"unicode"
)

// joinWaitText reads tk wait ID DATE TEXT as --until "DATE TEXT". The words are only put together: the time and the
// zone are read as in --until of one piece. A word more is refused where it may be a second ticket: beside the flag
// and after a value with its own text.
func joinWaitText(o *options, pos []string) ([]string, error) {
	if len(pos) < 2 {
		return pos, nil
	}
	words := pos[1:]
	_, text, _ := strings.Cut(words[0], " ")
	if o.until != "" || len(words) > 1 && strings.ContainsFunc(text, unicode.IsLetter) {
		return nil, errors.New("too many arguments")
	}
	o.until = strings.Join(words, " ")
	return pos[:1], nil
}
