package taskstate

import (
	"slices"
	"strings"
)

// Written is who wrote a journal record and what: "- <time> <status> — <author> (session <session>): <text>".
type Written struct {
	Author  string
	Session string // the session that wrote for another author; empty when the record has none
	Text    string // on the first line of the record
}

// Written reads the author after the first " — " of the record; ": ", another " — " or the line end ends the name. A name may
// have a colon, like "fresh:4f1c", and in a record written by hand spaces.
func (r JournalRecord) Written() Written {
	_, after, ok := strings.Cut(r.Line, " — ")
	if !ok {
		return Written{}
	}
	at := len(after)
	textStart := len(after)
	for _, sep := range []string{": ", " — "} {
		if i := strings.Index(after, sep); i >= 0 && i < at {
			at = i
			textStart = i + len(sep)
		}
	}
	author := strings.TrimSpace(after[:at])
	text := strings.TrimSpace(after[textStart:])
	var session string
	const marker = " (session "
	if i := strings.LastIndex(author, marker); i >= 0 && strings.HasSuffix(author, ")") {
		session = strings.TrimSuffix(author[i+len(marker):], ")")
		author = strings.TrimSpace(author[:i])
	}
	return Written{Author: author, Session: session, Text: text}
}

// NormalizePrio gives the priority as tk writes it: MEDIUM is MED, and anything else is itself.
func NormalizePrio(prio string) string {
	if prio == "MEDIUM" {
		return "MED"
	}
	return prio
}

// PrioRank gives the place of a priority, 0 for CRIT to 3 for LOW; what is no priority comes after them all, at 4.
func PrioRank(prio string) int {
	switch NormalizePrio(prio) {
	case "CRIT":
		return 0
	case "HIGH":
		return 1
	case "MED":
		return 2
	case "LOW":
		return 3
	default:
		return 4
	}
}

// Started tells whether a ticket was ever taken in work, by the records of its journal, whatever its status is now.
func Started(body string) bool {
	return slices.ContainsFunc(JournalRecords(body), func(r JournalRecord) bool {
		return r.Status == "в работе" && r.Written().Author != ""
	})
}
