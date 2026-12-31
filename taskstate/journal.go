package taskstate

import (
	"strings"
	"time"
)

// JournalRecord is a dated record of a ticket journal. Stamp is its time in the layout "2006-01-02 15:04", also for an
// hour written with one digit, so stamps compare as text. Status is the status of tk that the record sets, whole ("в
// работе"); a record that sets none has its first word there, like "note", or nothing. Line is the first line of the
// record, Offset is where it begins in the ticket, and Continued says that the record has more text below.
type JournalRecord struct {
	Stamp     string
	Status    string
	Line      string
	Offset    int
	Continued bool
}

const (
	stampLayout = "2006-01-02 15:04"
	blanks      = " \t\r"
)

// JournalRecords returns the dated records from all ## Журнал sections in text order; a line without a date and a time is
// not a record. A heading with a ForPeople continuation is not a journal heading.
func JournalRecords(body string) []JournalRecord {
	var records []JournalRecord
	active := false
	offset := 0
	head := 0 // the records of the journals above, of which this one continues none
	for line, code := range Lines(body) {
		if !code && IsHeading(line) {
			active = isJournalHeading(line)
			head = len(records)
		} else if active {
			if stamp, status, ok := recordHead(line); ok && !code {
				records = append(records, JournalRecord{
					Stamp: stamp, Status: status, Line: strings.TrimSuffix(line, "\r"), Offset: offset,
				})
			} else if len(records) > head && strings.TrimSpace(line) != "" {
				records[len(records)-1].Continued = true
			}
		}
		offset += len(line) + 1
	}
	return records
}

// recordHead reads the time and the status of a journal record. It looks only at the beginning of the line: the text of a
// record may be long.
func recordHead(line string) (stamp, status string, ok bool) {
	rest, ok := strings.CutPrefix(line, "- ")
	if !ok {
		return "", "", false
	}
	date, rest := cutWord(rest)
	clock, rest := cutWord(rest)
	stamp = date + " " + clock
	at, err := time.Parse(stampLayout, stamp)
	if err != nil {
		return "", "", false //nolint:error-masked-as-false-bool // A line that does not begin with a time is text, not a record.
	}
	if len(stamp) < len(stampLayout) {
		stamp = at.Format(stampLayout)
	}
	status, rest = cutWord(rest)
	if second, _ := cutWord(rest); ValidStatus(status + " " + second) {
		status += " " + second
	}
	return stamp, status, true
}

// cutWord cuts the first word off s, with nothing left of s when there is none.
func cutWord(s string) (word, rest string) {
	s = strings.TrimLeft(s, blanks)
	if end := strings.IndexAny(s, blanks); end >= 0 {
		return s[:end], s[end:]
	}
	return s, ""
}

// LastClosingRecord returns the last record in text order with status, or the last record with any closing status when
// status is empty. Text order and not the latest stamp: a ticket is as the last record left it.
func LastClosingRecord(body, status string) (JournalRecord, bool) {
	var last JournalRecord
	found := false
	for _, record := range JournalRecords(body) {
		if ClosedStatus(record.Status) && (status == "" || record.Status == status) {
			last, found = record, true
		}
	}
	return last, found
}
