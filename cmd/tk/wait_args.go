package main

import (
	"errors"
	"regexp"
	"strings"
)

var (
	// waitStampRE is a time with no text after it: a date, a date with a clock, a clock; then possibly a zone.
	waitStampRE = regexp.MustCompile(`^\d\S*(?: \d{1,2}:\S+)?(?: [A-Z]{1,5}(?:[+-][\d:]+)?)?$`)
	waitClockRE = regexp.MustCompile(`^\d{1,2}:\d\S*$`)
	waitZoneRE  = regexp.MustCompile(`^(?:Z|UTC|GMT|CET|CEST)(?:[+-][\d:]+)?$`)
)

// joinWaitText gives --until the words written after the ID: tk wait ID DATE TEXT, tk wait ID --until DATE TEXT.
// The words follow a time alone; when --until has its text already, a word more is a mistake, such as a second
// ticket. Whether the time is right is checked later, the same way as for --until in one piece.
func joinWaitText(o *options, pos []string) ([]string, error) {
	if len(pos) < 2 {
		return pos, nil
	}
	head, words := o.until, pos[1:]
	if head == "" && len(words) == 1 {
		o.until = words[0]
		return pos[:1], nil
	}
	if head == "" {
		head, words = words[0], words[1:]
	}
	head = strings.TrimRight(strings.TrimSpace(head), ":,;. ")
	for len(words) > 0 && (!strings.Contains(head, " ") && !strings.Contains(head, ":") && waitClockRE.MatchString(words[0]) ||
		strings.Contains(head, ":") && waitStampRE.MatchString(head) && waitZoneRE.MatchString(words[0])) {
		head, words = head+" "+words[0], words[1:]
	}
	text := strings.Join(words, " ")
	switch {
	case text == "":
		o.until = head
	case waitStampRE.MatchString(head):
		o.until = head + ": " + text
	case head == "" || head[0] < '0' || head[0] > '9':
		o.until = strings.TrimSpace(head + " " + text) // no date: refused with the form to use
	default:
		return nil, errors.New("too many arguments")
	}
	return pos[:1], nil
}
