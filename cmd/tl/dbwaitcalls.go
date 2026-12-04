package main

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcript/waitrec"
)

// The loader keeps the wait records of the lines in wait_calls, so a call need not parse the lines anew. It is
// trusted one transcript at a time: lines loaded before the table was there or by a loader without it have no rows,
// and a transcript loaded again by such a loader keeps the rows of its old lines. So the rows are first compared with
// events, which every loader writes; a transcript that differs is read by its lines.

// waitBefore is how long before --since a record can matter to a wait of the window: a call starts no earlier than
// its message, and the calls of one message are not further apart.
const waitBefore = time.Hour

// waitBatchRows and waitBatchBytes bound the answer of one query for the records.
var (
	waitBatchRows        = 8192
	waitBatchBytes int64 = 16 << 20
)

// storedWaits is a transcript whose records of the window wait_calls holds all.
type storedWaits struct {
	waitFile
	rows  int    // those of the window, with the completions since the first once waitCompleted counted them
	bytes int64  // of their texts
	first uint64 // the line of the first record
}

func storedWaitsSize(files []storedWaits) int64 {
	var size int64
	for i := range files {
		size += files[i].bytes
	}
	return size
}

// waitFrom is the time from which the records are read: 1970 without --since.
func (d *dbPath) waitFrom() time.Time {
	if d.opts.since.IsZero() {
		return time.Unix(0, 0)
	}
	return d.opts.since.Add(-waitBefore)
}

// waitParams bound the records of the transcripts by the snapshot and the window.
func (d *dbPath) waitParams(files []waitFile) map[string]string {
	ids, lines := make([]uint64, len(files)), make([]uint64, len(files))
	for i := range files {
		ids[i], lines[i] = files[i].row.ID, uint64(files[i].row.Lines)
	}
	return map[string]string{"files": chUints(ids), "lines": chUints(lines), "since": chTime(d.waitFrom()), "ver": strconv.Itoa(waitrec.Version)}
}

const (
	waitLines = "file_id IN {files:Array(UInt64)} AND line <= transform(file_id, {files:Array(UInt64)}, {lines:Array(UInt64)}, toUInt64(0))"
	waitFirst = "line >= transform(file_id, {files:Array(UInt64)}, {first:Array(UInt64)}, toUInt64(0))"
	waitSince = "ts >= {since:DateTime64(3, 'UTC')}"
)

// waitCovered parts the transcripts into those whose commands and outputs wait_calls holds as events does and the rest.
// The number is compared besides the hash: two equal rows leave the xor as it was. Rows go from both tables when their
// time of keeping ends, which the comparison does not show, so a transcript with such lines is of the rest.
func (d *dbPath) waitCovered(files []waitFile) (covered []storedWaits, rest []waitFile, err error) {
	kept := d.e.now.Add(-transcript.EventRetention + 24*time.Hour)
	var ask []waitFile
	for i := range files {
		if d.waitFrom().Before(kept) && files[i].first.Before(kept) {
			d.waitTellRaw(files[i].src.Path, "older than the kept events")
			rest = append(rest, files[i])
			continue
		}
		ask = append(ask, files[i])
	}
	if len(ask) == 0 {
		return nil, rest, nil
	}
	sides, err := d.waitSides(chQuery{Name: "wait-covered", SQL: "SELECT file_id, side, count(), groupBitXor(cityHash64(line, seq, rec, ts)), sum(bytes), min(line) FROM (" +
		"SELECT file_id, 'events' AS side, line, seq, toString(role) AS rec, ts, toUInt64(0) AS bytes FROM events WHERE role IN ('cmd', 'out') AND " + waitLines + " AND " + waitSince +
		" UNION ALL SELECT file_id, 'calls', line, seq, toString(rec), ts, length(command) + length(err_text) FROM wait_calls WHERE ver = {ver:UInt16} AND rec IN ('cmd', 'out') AND " + waitLines + " AND " + waitSince +
		") GROUP BY file_id, side", Params: d.waitParams(ask)})
	if err != nil {
		return nil, nil, err
	}
	for i := range ask {
		side := sides[ask[i].row.ID]
		if !side[0].equal(side[1]) {
			d.waitTellRaw(ask[i].src.Path, fmt.Sprintf("%d events, %d records", side[0].rows, side[1].rows))
			rest = append(rest, ask[i])
		} else if side[1].rows > 0 { // otherwise no command of the window, no wait
			covered = append(covered, storedWaits{waitFile: ask[i], rows: int(side[1].rows), bytes: int64(side[1].bytes), first: side[1].first})
		}
	}
	return covered, rest, nil
}

// waitSide is what one of two tables has of a transcript.
type waitSide struct{ rows, hash, bytes, first uint64 }

func (s waitSide) equal(o waitSide) bool { return s.rows == o.rows && s.hash == o.hash }

// waitSides reads the two sides of a comparison by file id; the second is wait_calls.
func (d *dbPath) waitSides(q chQuery) (map[uint64][2]waitSide, error) {
	rows, err := d.waitQuery(q)
	if err != nil {
		return nil, err
	}
	sides := make(map[uint64][2]waitSide)
	for _, row := range rows {
		if len(row) != 6 {
			return nil, fmt.Errorf("%s: %d fields in a row, want 6", q.Name, len(row))
		}
		p := fields{row: row}
		id, side := p.uint(0), waitSide{p.uint(2), p.uint(3), p.uint(4), p.uint(5)}
		if p.err != nil {
			return nil, fmt.Errorf("%s: %w", q.Name, p.err)
		}
		both := sides[id]
		if row[1] == "calls" {
			both[1] = side
		} else {
			both[0] = side
		}
		sides[id] = both
	}
	return sides, nil
}

// waitSearchShare is how many bytes searched by the server cost as much as one parsed here: about 2.5 CPU seconds a GiB
// against 10.
const waitSearchShare = 4

// waitSearchSize is how much waitCompleted searches.
func waitSearchSize(files []storedWaits) int64 {
	var size int64
	for i := range files {
		if f := &files[i]; waitrec.IsRollout(f.src.Path) {
			size += int64(f.row.Ingested) * (int64(f.row.Lines) - int64(f.first) + 1) / int64(f.row.Lines)
		}
	}
	return size / waitSearchShare
}

// waitCompleted parts the transcripts into those whose completions wait_calls holds as the lines do, all but rollouts
// among them, and the rest. Events know no completions, so only the lines tell whether a loader without the table took
// one between two loads of one with it. A completion before the first record of the window has no call there, and one
// with a negative exit code is none to the parser. One with the marker spelled by escapes would be overlooked: no Codex
// writes it so. Any other difference in what the server and the parser take for a completion sends the rollout to its
// lines.
func (d *dbPath) waitCompleted(files []storedWaits) (complete []storedWaits, rest []waitFile, err error) {
	var ask []waitFile
	var first []uint64
	for i := range files {
		if waitrec.IsRollout(files[i].src.Path) {
			ask, first = append(ask, files[i].waitFile), append(first, files[i].first)
		}
	}
	if len(ask) == 0 {
		return files, nil, nil
	}
	params := d.waitParams(ask)
	params["first"] = chUints(first)
	sides, err := d.waitSides(chQuery{Name: "wait-completed", SQL: "SELECT file_id, side, count(), groupBitXor(cityHash64(line)), sum(bytes), 0 FROM (" +
		"SELECT file_id, 'lines' AS side, line, toUInt64(0) AS bytes FROM raw PREWHERE " + waitLines + " AND " + waitFirst + ` WHERE position(raw, '"CommandExecution"') > 0 AND position(raw, '"exit_code":-') = 0` +
		" UNION ALL SELECT file_id, 'calls', line, length(command) FROM wait_calls WHERE ver = {ver:UInt16} AND rec = 'done' AND " + waitLines + " AND " + waitFirst +
		") GROUP BY file_id, side", Params: params, Settings: rawSettings})
	if err != nil {
		return nil, nil, err
	}
	for i := range files {
		side := sides[files[i].row.ID]
		if waitrec.IsRollout(files[i].src.Path) && !side[0].equal(side[1]) {
			d.waitTellRaw(files[i].src.Path, fmt.Sprintf("%d completions, %d records of them", side[0].rows, side[1].rows))
			rest = append(rest, files[i].waitFile)
			continue
		}
		f := files[i]
		f.rows += int(side[1].rows)
		f.bytes += int64(side[1].bytes)
		complete = append(complete, f)
	}
	return complete, rest, nil
}

func (d *dbPath) waitTellRaw(path, why string) {
	if d.trace != nil {
		d.traceMu.Lock()
		defer d.traceMu.Unlock()
		fmt.Fprintf(d.trace, "tl: db wait lines of %s: %s\n", path, why)
	}
}

// waitStored is what the trackers find in the records of the transcripts, and the transcripts whose records came not as
// they were counted.
func (d *dbPath) waitStored(files []storedWaits) (res result, rest []waitFile, err error) {
	var batches [][]storedWaits
	rows, bytes := 0, int64(0)
	for i := range files {
		if len(batches) == 0 || rows+files[i].rows > waitBatchRows || bytes+files[i].bytes > waitBatchBytes {
			batches = append(batches, nil)
			rows, bytes = 0, 0
		}
		last := &batches[len(batches)-1]
		*last = append(*last, files[i])
		rows += files[i].rows
		bytes += files[i].bytes
	}
	results, differ := make([]result, len(batches)), make([][]waitFile, len(batches))
	ctx, cancel := context.WithCancelCause(d.ctx)
	defer cancel(nil)
	parallel(len(batches), min(dbWaitStreams, scanWorkerCount()), func(i int) {
		if ctx.Err() != nil {
			return
		}
		records, err := d.waitRecords(ctx, batches[i])
		if err != nil {
			cancel(err)
			return
		}
		for k := range batches[i] {
			f := &batches[i][k]
			r := records[f.row.ID]
			if r.rows != f.rows {
				d.waitTellRaw(f.src.Path, fmt.Sprintf("%d records of %d came", r.rows, f.rows))
				differ[i] = append(differ[i], f.waitFile)
				continue
			}
			waits, rows := d.f.trackWaits(waitEventsOf(r.kept, r.results, d.waitParser()), newWaitTracker(d.opts))
			results[i].waits = append(results[i].waits, waits...)
			results[i].waitRows = append(results[i].waitRows, rows...)
		}
	})
	if ctx.Err() != nil {
		return result{}, nil, context.Cause(ctx)
	}
	for i := range results {
		rest = append(rest, differ[i]...)
		res.waits = append(res.waits, results[i].waits...)
		res.waitRows = append(res.waitRows, results[i].waitRows...)
	}
	return res, rest, nil
}

// waitParser is parseWaitCalls; for --wait it gives up at once a command that cannot run the program.
func (d *dbPath) waitParser() func(string) ([]cachedShellCall, bool) {
	if d.opts.waitAll {
		return parseWaitCalls
	}
	return func(command string) ([]cachedShellCall, bool) {
		if !mayRunProgram(command, d.opts.waitProg) {
			return nil, true
		}
		return parseWaitCalls(command)
	}
}

// fileWaits are the records of one transcript.
type fileWaits struct {
	rows    int
	kept    []waitrec.Record
	results []transcript.CodexCommandResult
}

// waitRecords are the records of the transcripts by file id. Completions are taken by their line whatever their time:
// one that still ran has the time of its start.
func (d *dbPath) waitRecords(ctx context.Context, stored []storedWaits) (map[uint64]*fileWaits, error) {
	files, first := make([]waitFile, len(stored)), make([]uint64, len(stored))
	records := make(map[uint64]*fileWaits, len(stored))
	for i := range stored {
		files[i], first[i] = stored[i].waitFile, stored[i].first
		records[files[i].row.ID] = &fileWaits{}
	}
	params := d.waitParams(files)
	params["first"] = chUints(first)
	rows, err := d.waitQueryIn(ctx, chQuery{Name: "wait-records", SQL: "SELECT file_id, line, rec, toUnixTimestamp64Milli(ts), toUnixTimestamp64Milli(started), call_id, message_id, who, " +
		"sidechain, bg, poll, running, session, command, err_text FROM wait_calls WHERE ver = {ver:UInt16} AND " + waitLines + " AND (rec = 'done' AND " + waitFirst + " OR rec IN ('cmd', 'out') AND " + waitSince + ") ORDER BY file_id, line, seq, rec",
		Params: params})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		id, r, err := waitRecordOf(row)
		if err != nil {
			return nil, fmt.Errorf("wait-records: %w", err)
		}
		f := records[id]
		if f == nil {
			return nil, fmt.Errorf("wait-records: file id %d was not asked for", id)
		}
		f.rows++
		switch {
		case row[2] == "done":
			result := transcript.CodexCommandResult{Line: r.Line, Started: r.Started, Completed: r.Time, Command: r.Command}
			if r.Running {
				result.Completed = time.Time{}
			}
			f.results = append(f.results, result)
		case waitrec.Keep(r):
			f.kept = append(f.kept, r)
		}
	}
	return records, nil
}

// waitRecordOf reads a row of wait-records.
func waitRecordOf(row []string) (id uint64, r waitrec.Record, err error) {
	if len(row) != 15 {
		return 0, r, fmt.Errorf("%d fields in a row, want 15", len(row))
	}
	p := fields{row: row}
	flag := func(i int) bool {
		v, err := strconv.ParseBool(row[i])
		if err != nil && p.err == nil {
			p.err = fmt.Errorf("field %d: %w", i+1, err)
		}
		return v
	}
	at := func(i int) time.Time {
		ms, err := strconv.ParseInt(row[i], 10, 64)
		if err != nil && p.err == nil {
			p.err = fmt.Errorf("field %d: %w", i+1, err)
		}
		return time.UnixMilli(ms)
	}
	id = p.uint(0)
	r = waitrec.Record{Role: transcript.Role(row[2]), Line: p.int(1), Time: at(3), Started: at(4), CallID: row[5], MessageID: row[6], Who: row[7],
		Sidechain: flag(8), BG: flag(9), Poll: flag(10), Running: flag(11), Session: row[12], Command: row[13], ErrText: row[14]}
	return id, r, p.err
}

// waitFast is what wait_calls gives of the call and the transcripts it does not give. A table that does not answer gives
// none, and the journal tells why.
func (d *dbPath) waitFast(files []waitFile, admit func(size int64) (queued bool)) (res result, rest []waitFile, queued bool) {
	start := time.Now()
	covered, rest, err := d.waitCovered(files)
	if err != nil {
		covered, rest = nil, files
		d.waitRaw(err)
	}
	d.tracef("wait covered", start, len(covered))
	searched := waitScanSize(rest)
	if queued = admit(searched + waitSearchSize(covered) + storedWaitsSize(covered)); queued {
		return result{}, nil, true
	}
	start = time.Now()
	complete, unsure, err := d.waitCompleted(covered)
	if err == nil {
		d.tracef("wait completed", start, len(complete))
		start = time.Now()
		var differ []waitFile
		res, differ, err = d.waitStored(complete)
		rest = append(append(rest, unsure...), differ...)
	}
	if err != nil {
		d.waitRaw(err)
		res, rest = result{}, files
	}
	d.tracef("wait records", start, len(complete))
	if more := waitScanSize(rest); more > searched && searched < heavyThreshold {
		queued = admit(more)
	}
	return res, rest, queued
}

// waitRaw notes for the journal why the call reads the lines of all its transcripts.
func (d *dbPath) waitRaw(err error) {
	reason := transcript.Short(hideSafe(err.Error()), 300) // the server repeats the file ids of the query
	d.waitTellRaw("all", reason)
	if d.e.fallback != nil {
		d.e.fallback.lines = reason
	}
}
