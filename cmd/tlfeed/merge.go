package main

import (
	"context"
	"net/url"
	"time"
)

// mergeHour is the local hour from which the daily merge of files is due: people and their agents search least then.
const mergeHour = 5

// mergeTimeout ends a merge whose answer does not come; one of 150 thousand rows takes seconds.
const mergeTimeout = 10 * time.Minute

// mergeSlot is the last time the daily merge became due at now. A machine asleep at that hour merges once it is awake.
func mergeSlot(now time.Time) time.Time {
	slot := time.Date(now.Year(), now.Month(), now.Day(), mergeHour, 0, 0, 0, now.Location())
	if slot.After(now) {
		slot = time.Date(now.Year(), now.Month(), now.Day()-1, mergeHour, 0, 0, 0, now.Location())
	}
	return slot
}

// startFilesMerge merges files into one part, at most once between two slots. The merge cap of the table (ddl.go)
// keeps the old versions of a file in parts of their own, and every FINAL reads them all: in a month they are most of
// the rows. No setting of the table does this: under the cap min_age_to_force_merge_seconds joins only small parts,
// and by partition it waits for an hour without inserts.
//
// The merge runs beside the passes, so a slow or failed one holds no lines back; the state file keeps its time before
// it starts, so a loader that restarts does not begin another. A loader without a state file does not merge.
func (l *loader) startFilesMerge() {
	now := l.now()
	if !l.st.takeFilesMerge(now) {
		return
	}
	if err := l.st.write(now); err != nil {
		l.logf("merge of files put off for a day: %v", err)
		return
	}
	go l.mergeFiles()
}

// mergeFiles asks the server for the merge and logs how it ended. optimize_throw_if_noop makes a merge the server did
// not do an error.
func (l *loader) mergeFiles() {
	started := time.Now()
	err := l.srv.post(context.Background(), "OPTIMIZE TABLE "+l.cfg.db+".files FINAL", nil,
		url.Values{"optimize_throw_if_noop": {"1"}}, nil, mergeTimeout)
	if err != nil {
		l.logf("merge of files failed, the next try is in a day: %v", err)
		return
	}
	l.logf("files merged in %s", time.Since(started).Round(time.Millisecond))
}
