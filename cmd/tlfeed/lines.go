package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/transcript"
)

// event_lines gets the lines a loader sends together with their events. Of a file loaded before the table was there,
// files.el_from says up to which line rows are missing; the passes make them from raw and events, a portion each, the
// newest files first and a file from its end. tl searches raw for a file until its el_from is 0.

// A portion of the fill: its raw bytes, by the mean length of the lines of a file, and its files.
const (
	fillBytes = 32 << 20
	fillFiles = 200
)

// lineKept is the SQL of what event_lines keeps of a line: images and documents, signatures of thinking and encrypted
// reasoning, all base64, go, each for the byte 02. The fields beside a value tell that it is one of these: a path, a
// number or a transaction under "data" stays.
func lineKept(line string) string {
	sql := strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace
	return fmt.Sprintf(`if(multiSearchAny(%[1]s, ['encrypted_content', 'signature', 'base64', 'redacted_thinking']), `+
		`replaceRegexpAll(%[1]s, '%[2]s', '\\1\\2\x02\\3'), %[1]s)`, line, sql(base64Re))
}

// base64Re finds the base64 of a line, with what tells it: the groups 1 and 2 before it, 3 after it. A transcript shown
// by a tool has its quotes escaped. RE2 takes twice the CPU for a least length of 200 in place of 64.
var base64Re = func() string {
	const (
		quote = `\\*"`
		value = `[A-Za-z0-9+/_=-]{64,}`
		media = `[a-z]+/[\w.+-]+`
	)
	field := func(name string) string { return quote + name + quote + ": ?" + quote }
	next := quote + ", ?"
	return `(` + strings.Join([]string{
		field("encrypted_content"),
		`data:` + media + `;base64,`,
		field("type") + `base64` + next + `(?:` + field("media_type") + media + next + `)?` + field("data"),
		field("type") + `redacted_thinking` + next + field("data"),
		`"thinking":"(?:[^"\\]|\\.)*","signature":"`,
		`\\+"thinking\\+": ?\\+"[^"\\]*\\+", ?\\+"signature\\+": ?\\+"`,
	}, "|") + `)` + value + `|(` + field("base64") + `)` + value + `(` + next + field("type") + media + `)`
}()

// fillBudget — how long one pass fills event_lines: portions are taken while it lasts, one at least.
var fillBudget = 500 * time.Millisecond

// fillLimit is the time of one portion: the new lines wait for it, so it is less than a tick. A portion is 2–3 s of CPU.
var fillLimit = 10 * time.Second

// fillFileLimit is how many fillLimit a portion of one file gets. It is measured by the mean length of the lines of the
// file, so one line of 200 MiB among short ones can be in it: 22 s of CPU, and no halves make that less.
const fillFileLimit = 12

// fillPause — how long the fill rests after a portion the server did not make. A file whose portion failed on its own
// waits twice as long each time, up to an hour, and the others go on.
var fillPause = time.Minute

// lineTime is the time of the event_lines row of a line whose first event is e, false for a line of no row: those past
// the retention would go at once. An event without a time counts from now.
func lineTime(e *transcript.Event, now time.Time) (time.Time, bool) {
	if e.Time.IsZero() {
		return now, true
	}
	return e.Time, e.Time.After(now.Add(-transcript.EventRetention))
}

// findFill queues the files whose lines event_lines lacks. Rows it has below el_from are of a portion whose files rows
// were not written, or of a file that a loader without the table has changed since: they go first.
func (l *loader) findFill() error {
	var rows [][]string
	if err := l.retry("find event_lines rows of an unfinished fill", func() error {
		data, err := l.srv.query(context.Background(), fmt.Sprintf("SELECT file_id, min(line) FROM %s.event_lines GROUP BY file_id FORMAT TabSeparated", l.cfg.db), 10*time.Minute)
		rows = tsvRows(data)
		return err
	}); err != nil {
		return err
	}
	least := make(map[uint64]int, len(rows))
	for _, r := range rows {
		p := &fields{row: r}
		least[p.uint(0)] = p.int(1)
		if p.err != nil {
			return fmt.Errorf("event_lines: %w", p.err)
		}
	}
	var stale []*file
	old := l.now().Add(-transcript.EventRetention)
	for _, f := range l.all {
		if n, ok := least[f.id]; ok && n <= int(f.elFrom) {
			stale = append(stale, f)
		}
	}
	for part := range slices.Chunk(stale, filesBatch) {
		if err := l.dropLines(part, make([]uint32, len(part))); err != nil {
			return err
		}
	}
	var whole []*file // nothing to fill: no lines read for events, or all past the retention
	for _, f := range l.all {
		if f.elFrom == 0 {
			continue
		}
		if f.elFrom = min(f.elFrom, uint32(f.evLines)); f.elFrom > 0 && (f.last.IsZero() || f.last.After(old)) {
			l.fill = append(l.fill, f)
		} else {
			f.elFrom, whole = 0, append(whole, f)
		}
		f.ack.elFrom = f.elFrom
	}
	if err := l.storeFilesKeepSize(whole, gensOf(whole)); err != nil {
		return err
	}
	slices.SortStableFunc(l.fill, func(a, b *file) int { return b.last.Compare(a.last) })
	if len(l.fill) > 0 {
		l.logf("event_lines: %d file(s) to fill from raw, for %s a pass", len(l.fill), fillBudget)
	}
	return nil
}

// dropLines deletes the rows of a portion that has no files rows with its el_from. The delete holds for the files rows
// written now: one of a stopped loader that the server runs late would take the rows filled since.
func (l *loader) dropLines(files []*file, from []uint32) error {
	if err := l.storeFilesKeepSize(files, gensOf(files)); err != nil {
		return err
	}
	l.stopPieces()
	return l.write("delete event_lines rows of an unfinished fill", fmt.Sprintf("DELETE FROM %[1]s.event_lines WHERE (%[2]s) AND "+
		"file_id IN (SELECT file_id FROM %[1]s.files FINAL WHERE ver = %[3]d)", l.cfg.db, fillLines(files, from), l.ver), nil)
}

// fillLines — the condition of the lines of files past from up to their el_from.
func fillLines(files []*file, from []uint32) string {
	ids, lines := make([]string, len(files)), make([]string, len(files))
	for i, f := range files {
		ids[i] = strconv.FormatUint(f.id, 10)
		lines[i] = fmt.Sprintf("(file_id = %d AND line > %d AND line <= %d)", f.id, from[i], f.elFrom)
	}
	return "file_id IN (" + strings.Join(ids, ",") + ") AND (" + strings.Join(lines, " OR ") + ")"
}

// portion takes files for one insert off the queue: a part of a portion that failed, if there is one, and new files
// else. from[i] is the line after which the rows of files[i] are made.
func (l *loader) portion() (files []*file, from []uint32) {
	for {
		queue, n := &l.fill, len(l.fillParts)
		if n > 0 {
			queue = &l.fillParts[n-1]
		}
		if files, from = takePortion(queue); len(files) > 0 || n == 0 {
			return files, from
		}
		l.fillParts = l.fillParts[:n-1]
	}
}

// takePortion takes a portion off a queue; a file that is more than that stays the first in it. Each failure of the
// first file on its own halves the portion, so of its lines only a bad one stays.
func takePortion(queue *[]*file) (files []*file, from []uint32) {
	for left := int64(fillBytes); len(*queue) > 0 && len(files) < fillFiles && left > 0; {
		f := (*queue)[0]
		if f.elFrom > 0 { // 0: loaded anew since it was queued
			if f.fillFails > 0 {
				left >>= min(f.fillFails, 30)
			}
			mean := f.ingested/int64(max(f.lines, 1)) + 1
			n := uint32(min(int64(f.elFrom), left/mean+1))
			files, from = append(files, f), append(from, f.elFrom-n)
			left -= int64(n) * mean
			if n < f.elFrom {
				return files, from
			}
		}
		*queue = (*queue)[1:]
	}
	return files, from
}

// fillEventLines makes the rows of queued files while budget lasts (0: of all of them). The files rows with the new
// el_from go after the rows, so a file is searched there only once it has them all; rows without their files rows go at
// the next start. The insert has no deduplication: its blocks may differ when it is sent again, and a block dropped for
// a repeat would be lines lost.
func (l *loader) fillEventLines(budget time.Duration) error {
	start := l.now()
	l.fillHeld = slices.DeleteFunc(l.fillHeld, func(f *file) bool {
		due := !start.Before(f.fillAfter)
		if due {
			l.fillParts = append(l.fillParts, []*file{f})
		}
		return due
	})
	if len(l.fill)+len(l.fillParts) == 0 || budget > 0 && start.Before(l.fillAfter) {
		return nil
	}
	if err := l.flush(); err != nil {
		return err
	}
	for taken := 0; budget <= 0 || taken == 0 || l.now().Sub(start) < budget; taken++ {
		files, from := l.portion()
		if len(files) == 0 {
			break
		}
		if err := l.fillPortion(files, from, portionLimit(files, budget)); errors.Is(err, errStopped) || err != nil && budget <= 0 {
			return fmt.Errorf("fill event_lines: %w", err)
		} else if err != nil {
			return l.putOff(files, from, err)
		}
		for i, f := range files {
			f.elFrom, f.fillFails = from[i], 0
		}
		if err := l.storeFilesKeepSize(files, gensOf(files)); err != nil {
			return err
		}
		for _, f := range files {
			f.commit()
		}
	}
	if len(l.fill)+len(l.fillParts)+len(l.fillHeld) == 0 {
		l.logf("event_lines: filled from raw")
	}
	return nil
}

func portionLimit(files []*file, budget time.Duration) time.Duration {
	switch {
	case budget <= 0: // no new lines wait
		return 10 * time.Minute
	case len(files) == 1:
		return fillLimit * fillFileLimit
	}
	return fillLimit
}

// putOff takes back a portion that failed: the rows that the server did make of it go, and it is sent again in halves,
// so that a bad file ends up alone and waits without the others.
func (l *loader) putOff(files []*file, from []uint32, cause error) error {
	if err := l.dropLines(files, from); err != nil {
		return err
	}
	queue := &l.fill
	if n := len(l.fillParts); n > 0 {
		queue = &l.fillParts[n-1]
	}
	if last := files[len(files)-1]; len(*queue) > 0 && (*queue)[0] == last {
		*queue = (*queue)[1:]
	}
	now := l.now()
	l.fillAfter = now.Add(fillPause)
	if half := len(files) / 2; half > 0 {
		l.fillParts = append(l.fillParts, files[half:], files[:half])
		l.logf("fill event_lines: %v (%d file(s), to go in halves)", cause, len(files))
		return nil
	}
	f := files[0]
	pause := min(fillPause<<min(f.fillFails, 10), time.Hour)
	f.fillFails++
	f.fillAfter = now.Add(pause)
	l.fillHeld = append(l.fillHeld, f)
	l.logf("fill event_lines: %v (file %d put off for %s)", cause, f.id, pause)
	return nil
}

// fillPortion makes the rows of a portion. When it gives an error, the server does not work at the insert any more,
// except after a stop: then the insert ends by its own limit or by the next start (killOthers).
func (l *loader) fillPortion(files []*file, from []uint32, limit time.Duration) error {
	db, lines, now, id := l.cfg.db, fillLines(files, from), l.now().UTC(), l.queryID()
	q := fmt.Sprintf("INSERT INTO %s.event_lines (ts, file_id, line, role, raw) SELECT if(e.at = 0, toDateTime64(%d, 3, 'UTC'), e.at), r.file_id, r.line, e.first_role, r.kept "+
		"FROM (SELECT file_id, line, %s AS kept FROM %s.raw WHERE %s AND %s) AS r "+
		"INNER JOIN (SELECT file_id, line, max(ts) AS at, argMin(role, seq) AS first_role FROM %s.events WHERE %s AND (ts = 0 OR %s) GROUP BY file_id, line) AS e "+
		"ON r.file_id = e.file_id AND r.line = e.line",
		db, now.Unix(), lineKept("raw"), db, lines, l.genIs(files...), db, lines, eventWithinRetentionAt("ts", now, eventRetentionDays))
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	go func() {
		select {
		case <-l.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	err := l.srv.post(ctx, q, nil, url.Values{"query_id": {id}, "insert_deduplicate": {"0"}, "async_insert": {"0"},
		"max_threads": {"1"}, "max_insert_threads": {"1"}, "max_block_size": {"1024"}, "preferred_block_size_bytes": {"16000000"},
		"min_insert_block_size_bytes": {strconv.Itoa(fillBytes)}, "max_memory_usage": {strconv.Itoa(1 << 30)},
		"max_execution_time": {strconv.Itoa(int(limit.Seconds()) + 1)}}, nil, 0)
	if err == nil {
		return nil
	}
	select {
	case <-l.stop:
		return errStopped
	default:
	}
	if kill := l.write("stop a portion of event_lines", fmt.Sprintf("KILL QUERY WHERE query_id = '%s' SYNC", id), nil); kill != nil {
		return kill
	}
	return err
}

// linedQuery gives the files filled whose event_lines rows are not of the same lines as their events: file id, lines
// in event_lines, lines in events. where picks among files.
func linedQuery(db, where string, now time.Time) string {
	filled := " WHERE el_from = 0"
	if where != "" {
		filled = where + " AND el_from = 0"
	}
	kept := eventWithinRetentionAt("ts", now, eventRetentionDays)
	return fmt.Sprintf("SELECT file_id, uniqExactIf(line, made) AS have, uniqExactIf(line, NOT made) AS want FROM ("+
		"SELECT file_id, line, true AS made FROM %[1]s.event_lines WHERE %[2]s UNION ALL SELECT file_id, line, false FROM %[1]s.events WHERE ts = 0 OR %[2]s"+
		") WHERE file_id IN (SELECT file_id FROM %[1]s.files FINAL%[3]s) GROUP BY file_id HAVING have != uniqExact(line) OR want != uniqExact(line) FORMAT TabSeparated",
		db, kept, filled)
}
