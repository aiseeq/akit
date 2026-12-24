package main

import (
	"errors"
	"strings"
	"unicode"
)

// joinWaitText gives --until the words written after the time: tk wait ID DATE TEXT, tk wait ID --until DATE TEXT.
// The words are only put together: the time and the zone are read as in --until of one piece. A word more is refused
// where it may be a second ticket: before the flag, before the ID after the flag, and after a value with its own text.
func joinWaitText(o *options, pos []string) ([]string, error) {
	if len(pos) < 2 {
		return pos, nil
	}
	words := pos[1:]
	if o.until != "" {
		if o.beforeUntil != 1 {
			return nil, errors.New("too many arguments")
		}
		words = append([]string{o.until}, words...)
	}
	if _, text, _ := strings.Cut(words[0], " "); len(words) > 1 && strings.ContainsFunc(text, unicode.IsLetter) {
		return nil, errors.New("too many arguments")
	}
	o.until = strings.Join(words, " ")
	return pos[:1], nil
}
