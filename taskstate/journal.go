package taskstate

import "strings"

// JournalRecord is a dated status record in a ticket journal.
type JournalRecord struct {
	Stamp  string
	Status string
	Line   string
	Offset int
}

// JournalRecords returns status records from exact ## Журнал sections in text order.
// A heading with a ForPeople continuation is not an exact journal heading.
func JournalRecords(body string) []JournalRecord {
	var records []JournalRecord
	active := false
	offset := 0
	for line, code := range Lines(body) {
		next := min(offset+len(line)+1, len(body))
		if !code && IsHeading(line) {
			active = line == journalHeading
		} else if active && !code && strings.HasPrefix(line, "- ") {
			fields := strings.Fields(line)
			if len(fields) >= 4 {
				records = append(records, JournalRecord{
					Stamp: fields[1] + " " + fields[2], Status: fields[3], Line: line, Offset: offset,
				})
			}
		}
		offset = next
	}
	return records
}

// LastClosingRecord returns the last record in text order with status, or the
// last record with any closing status when status is empty.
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
