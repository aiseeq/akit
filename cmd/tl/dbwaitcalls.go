package main

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"sync"
	"time"

	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcript/waitrec"
)

// The loader keeps the wait records of the lines in wait_calls, so a call need not parse the lines anew. It is
// trusted one transcript at a time: lines loaded before the table was there or by a loader without it have no rows,
// and a transcript loaded again by such a loader keeps the rows of its old lines, which may say other things now with
// the same times. Such a loader gives the transcript a new generation, so only the rows of the generation of the
// snapshot are read, and they are first compared with events, which every loader writes; a transcript that differs is
// read by its lines.

// waitBefore is how long before --since the records are read: a call of the window starts no earlier than its message,
// and the calls of one message are seldom further apart. --wait tracks only the records of the window. --wait-all
// tracks all records of a transcript, so for it waitCovered also finds the calls before that share an id or a message
// with those after, and the records are read from the earliest of them.
const waitBefore = time.Hour

// waitBatchRows and waitBatchBytes bound the answer of one query for the records.
var (
	waitBatchRows        = 8192
	waitBatchBytes int64 = 16 << 20
)

// storedWaits is a transcript whose records of the window wait_calls holds all.
type storedWaits struct {
	waitFile
	rows  int    // those from waitFrom, with the completions since the first once waitCompleted counted them
	bytes int64  // of their texts
	first uint64 // the line of the first record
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
	ids, lines, eventLines, gens, from := make([]uint64, len(files)), make([]uint64, len(files)), make([]uint64, len(files)), make([]uint64, len(files)), make([]uint64, len(files))
	for i := range files {
		ids[i], lines[i], gens[i] = files[i].row.ID, uint64(files[i].row.Lines), files[i].gen
		eventLines[i] = ^uint64(0)
		if files[i].row.Dirty != 0 {
			eventLines[i] = uint64(files[i].row.EvLines)
		}
		if from[i] = files[i].from; from[i] == 0 {
			from[i] = lines[i] + 1
		}
	}
	return map[string]string{"files": chUints(ids), "lines": chUints(lines), "event_lines": chUints(eventLines), "gens": chUints(gens), "from": chUints(from), "since": chTime(d.waitFrom()), "ver": strconv.Itoa(waitrec.Version)}
}

const (
	waitLines      = "file_id IN {files:Array(UInt64)} AND line <= transform(file_id, {files:Array(UInt64)}, {lines:Array(UInt64)}, toUInt64(0))"
	waitEventLines = "file_id IN {files:Array(UInt64)} AND line <= transform(file_id, {files:Array(UInt64)}, {event_lines:Array(UInt64)}, toUInt64(0))"
	// waitRows are the rows of wait_calls a call may take: of its version and of the generation of the snapshot.
	waitRows  = "ver = {ver:UInt16} AND gen = transform(file_id, {files:Array(UInt64)}, {gens:Array(UInt64)}, toUInt64(0)) AND " + waitLines
	waitFirst = "line >= transform(file_id, {files:Array(UInt64)}, {first:Array(UInt64)}, toUInt64(0))"
	waitSince = "ts >= {since:DateTime64(3, 'UTC')}"
	// waitTaken are the commands and outputs the call reads: those from waitFrom and all from the line from.
	waitTaken = "(" + waitSince + " OR line >= transform(file_id, {files:Array(UInt64)}, {from:Array(UInt64)}, toUInt64(0)))"
)

// waitEarlyRounds bounds how often waitCovered moves the start of the records of one transcript to an earlier call.
var waitEarlyRounds = 8

// waitWhole tells whether waitCovered compares the records of the whole transcripts: --wait-all tracks them all, so
// calls before waitFrom may change a wait of the window.
func (d *dbPath) waitWhole() bool { return d.opts.waitAll && !d.opts.since.IsZero() }

// waitCovered parts the transcripts into those whose commands and outputs wait_calls holds as events does and the rest.
// The number is compared besides the hash: two equal rows leave the xor as it was. Rows go from both tables when their
// time of keeping ends, which the comparison does not show, so a transcript with such lines is of the rest. For
// --wait-all the transcripts are compared from waitFrom or from their first record, whichever is earlier. Its tracker
// of the lines sees the calls before waitFrom too: one with the id of a call taken or of an output of a poll it made,
// or with the message of a call taken, may change a wait of the window. Then the records are taken from the line of the
// earliest such call as well, and the calls left out are searched again, until none is found: a call left out then
// shares nothing with those taken, so the tracker of the lines comes to each of them as the one of the records does,
// and a wait it gives a call left out begins before waitFrom, out of the window. A transcript that needs more rounds
// than waitEarlyRounds is of the rest. The lines before the first record were loaded without the table, so their ids
// are searched in raw: a command line there that holds an id of a call or an output taken, or the message of such a
// call, sends the transcript to its lines. Only transcripts with records past their first line are searched; the search
// is repeated by the call run under the machine queue, as the rest of the comparison: it is of the transcripts that
// began before the table, and their lines read under the queue cost more.
func (d *dbPath) waitCovered(files []waitFile) (covered []storedWaits, rest []waitFile, err error) {
	kept := transcript.EventRetentionBoundary(d.e.now)
	whole := d.waitWhole()
	var ask []waitFile
	for i := range files {
		if (whole || d.waitFrom().Before(kept)) && files[i].first.Before(kept) {
			d.waitTellRaw(files[i].src.Path, "older than the kept events")
			rest = append(rest, files[i])
			continue
		}
		ask = append(ask, files[i])
	}
	if len(ask) == 0 {
		return nil, rest, nil
	}
	recorded := make(map[uint64]uint64, len(ask))
	if whole {
		first, err := d.waitRecorded(ask)
		if err != nil {
			return nil, nil, err
		}
		for i := range ask {
			recorded[ask[i].row.ID] = first[i]
		}
	}
	q := chQuery{Name: "wait-covered", SQL: waitCoveredSQL(whole, true)}
	for round := 0; len(ask) > 0; round++ {
		q.Params = d.waitParams(ask)
		if whole {
			q.Params["first"], q.Params["unrecorded"] = waitUnrecorded(ask, recorded)
			q.Settings = rawSettings
		}
		sides, err := d.waitSides(q)
		if err != nil {
			return nil, nil, err
		}
		done, differ, again := d.waitSort(round, ask, sides)
		covered, rest = append(covered, done...), append(rest, differ...)
		// the comparison of the first round holds: the records taken now are among those it compared
		ask, q = again, chQuery{Name: "wait-early", SQL: waitCoveredSQL(whole, false)}
	}
	return covered, rest, nil
}

// waitUnrecorded are the first records of the transcripts and those of them whose lines before it are searched. A
// transcript without records is not searched: with a command or an output from waitFrom it differs anyway, and without
// one it has no wait.
func waitUnrecorded(files []waitFile, recorded map[uint64]uint64) (first, unrecorded string) {
	lines, searched := make([]uint64, len(files)), []uint64{}
	for i := range files {
		if lines[i] = recorded[files[i].row.ID]; lines[i] > 1 && lines[i] <= uint64(files[i].row.Lines) {
			searched = append(searched, files[i].row.ID)
		}
	}
	return chUints(lines), chUints(searched)
}

// waitSort parts the transcripts of a round of waitCovered by its sides: those wait_calls holds, those whose lines are
// read, and those whose records are taken from an earlier call and searched again.
func (d *dbPath) waitSort(round int, ask []waitFile, sides map[uint64][4]waitSide) (covered []storedWaits, rest, again []waitFile) {
	for i := range ask {
		side := sides[ask[i].row.ID]
		switch {
		case round == 0 && !side[0].equal(side[1]):
			d.waitTellRaw(ask[i].src.Path, fmt.Sprintf("%d events, %d records", side[0].rows, side[1].rows))
			rest = append(rest, ask[i])
		case side[3].rows > 0:
			d.waitTellRaw(ask[i].src.Path, fmt.Sprintf("%d command lines without records share an id or a message with the records", side[3].rows))
			rest = append(rest, ask[i])
		case side[2].rows > 0 && round < waitEarlyRounds:
			ask[i].from = side[2].low
			again = append(again, ask[i])
		case side[2].rows > 0:
			d.waitTellRaw(ask[i].src.Path, fmt.Sprintf("%d calls before line %d share an id or a message with the records after %d rounds", side[2].rows, ask[i].from, round))
			rest = append(rest, ask[i])
		case side[1].from > 0: // otherwise no command of the window, no wait
			covered = append(covered, storedWaits{waitFile: ask[i], rows: int(side[1].from), bytes: int64(side[1].bytes), first: side[1].first})
		}
	}
	return covered, rest, again
}

// waitRecorded is, by transcript, the first line of a command or an output in wait_calls; past the last line if none.
func (d *dbPath) waitRecorded(files []waitFile) ([]uint64, error) {
	rows, err := d.waitQuery(chQuery{Name: "wait-recorded", SQL: "SELECT file_id, min(line) FROM wait_calls WHERE rec IN ('cmd', 'out') AND " + waitRows + " GROUP BY file_id", Params: d.waitParams(files)})
	if err != nil {
		return nil, err
	}
	recorded := make(map[uint64]uint64, len(rows))
	for _, row := range rows {
		if len(row) != 2 {
			return nil, fmt.Errorf("wait-recorded: %d fields in a row, want 2", len(row))
		}
		p := fields{row: row}
		if recorded[p.uint(0)] = p.uint(1); p.err != nil {
			return nil, fmt.Errorf("wait-recorded: %w", p.err)
		}
	}
	first := make([]uint64, len(files))
	for i := range files {
		if line, ok := recorded[files[i].row.ID]; ok {
			first[i] = line
		} else {
			first[i] = uint64(files[i].row.Lines) + 1
		}
	}
	return first, nil
}

// waitIDs finds in a raw line the ids of a call, an output or a message: "id" of Claude, "call_id" of Codex.
const waitIDs = `'"(?:id|call_id)":\\s*"([^"]+)"'`

// waitCoveredSQL compares the commands and outputs of events and wait_calls from waitFrom or, whole, from waitFrom or
// the first record, with the calls left out that the tracker would match to those taken and, whole, with the command
// lines before the first record whose ids it would. Without compare it gives only the records taken and the calls and
// lines that match them.
func waitCoveredSQL(whole, compare bool) string {
	taken, window := waitSince, " AND "+waitSince
	if whole {
		taken, window = waitTaken, " AND ("+waitSince+" OR "+waitFirst+")"
	}
	if !compare {
		window = " AND " + taken
	}
	after := func(rec, column string) string {
		return "(file_id, " + column + ") IN (SELECT file_id, " + column + " FROM wait_calls WHERE " + waitRows + " AND rec = '" + rec + "' AND " + taken + ")"
	}
	sql := "SELECT file_id, side, count(), groupBitXor(cityHash64(line, seq, kind, ts)), sumIf(bytes, " + taken + "), minIf(line, " + taken + "), countIf(" + taken + "), min(line) FROM ("
	if compare {
		sql += "SELECT file_id, 'events' AS side, line, seq, toString(role) AS kind, ts, toUInt64(0) AS bytes FROM events WHERE role IN ('cmd', 'out') AND " + waitEventLines + window + " UNION ALL "
	}
	sql += "SELECT file_id, 'calls' AS side, line, seq, toString(rec) AS kind, ts, length(command) + length(err_text) AS bytes FROM wait_calls WHERE rec IN ('cmd', 'out') AND " + waitRows + window
	if whole {
		sql += " UNION ALL SELECT file_id, 'early', line, seq, toString(rec), ts, toUInt64(0) FROM wait_calls WHERE rec = 'cmd' AND " + waitRows + " AND NOT " + taken + " AND (" +
			after("cmd", "call_id") + " OR poll AND " + after("out", "call_id") + " OR message_id != '' AND " + after("cmd", "message_id") + ")" +
			" UNION ALL SELECT file_id, 'unrecorded', line, toUInt16(0), '', toDateTime64(0, 3, 'UTC'), toUInt64(0) FROM raw ARRAY JOIN extractAll(raw, " + waitIDs + ") AS id" +
			" PREWHERE file_id IN {unrecorded:Array(UInt64)} AND NOT " + waitFirst +
			" AND (file_id, line) IN (SELECT file_id, line FROM events WHERE role = 'cmd' AND " + waitEventLines + " AND file_id IN {unrecorded:Array(UInt64)} AND NOT " + waitFirst + ")" +
			" WHERE (file_id, id) IN (SELECT file_id, call_id FROM wait_calls WHERE rec IN ('cmd', 'out') AND " + waitRows + " AND " + taken +
			" UNION ALL SELECT file_id, message_id FROM wait_calls WHERE rec = 'cmd' AND message_id != '' AND " + waitRows + " AND " + taken + ")"
	}
	return sql + ") GROUP BY file_id, side"
}

// waitSide is what one table has of a transcript; from — of its rows those taken, bytes and first of them; low — the
// first line of all.
type waitSide struct{ rows, hash, bytes, first, from, low uint64 }

func (s waitSide) equal(o waitSide) bool { return s.rows == o.rows && s.hash == o.hash }

// waitSides reads the sides of a comparison by file id: the lines or events, wait_calls, the calls left out, the
// unrecorded command lines.
func (d *dbPath) waitSides(q chQuery) (map[uint64][4]waitSide, error) {
	rows, err := d.waitQuery(q)
	if err != nil {
		return nil, err
	}
	sides := make(map[uint64][4]waitSide)
	for _, row := range rows {
		if len(row) != 8 {
			return nil, fmt.Errorf("%s: %d fields in a row, want 8", q.Name, len(row))
		}
		p := fields{row: row}
		id, side := p.uint(0), waitSide{p.uint(2), p.uint(3), p.uint(4), p.uint(5), p.uint(6), p.uint(7)}
		if p.err != nil {
			return nil, fmt.Errorf("%s: %w", q.Name, p.err)
		}
		all := sides[id]
		switch row[1] {
		case "calls":
			all[1] = side
		case "early":
			all[2] = side
		case "unrecorded":
			all[3] = side
		default:
			all[0] = side
		}
		sides[id] = all
	}
	return sides, nil
}

// waitCompleted parts the transcripts into those whose completions wait_calls holds as the lines do, all but rollouts
// among them, and the rest. Events know no completions. A wait_complete_files row proves wait_calls parsed the rollout
// from its first line through the snapshot, so those completions can be compared without reading raw; other rollouts
// keep the raw check for a loader without the table between loads. A completion before the first record of the window
// has no call there, and one with a negative exit code is none to the parser. One with the marker spelled by escapes
// would be overlooked: no Codex writes it so. Any other difference in what the server and the parser take for a
// completion sends the rollout to its lines.
func (d *dbPath) waitCompleted(files []storedWaits) (complete []storedWaits, rest []waitFile, err error) {
	var ask []waitFile
	firstByID := make(map[uint64]uint64)
	for i := range files {
		if waitrec.IsRollout(files[i].src.Path) {
			ask = append(ask, files[i].waitFile)
			firstByID[files[i].row.ID] = files[i].first
		}
	}
	if len(ask) == 0 {
		return files, nil, nil
	}
	params := d.waitParams(ask)
	first := make([]uint64, len(ask))
	for i := range ask {
		first[i] = firstByID[ask[i].row.ID]
	}
	params["first"] = chUints(first)
	covered := "file_id IN (SELECT file_id FROM wait_complete_files FINAL WHERE parser_ver = {ver:UInt16} AND gen = transform(file_id, {files:Array(UInt64)}, {gens:Array(UInt64)}, toUInt64(0)) AND lines >= transform(file_id, {files:Array(UInt64)}, {lines:Array(UInt64)}, toUInt64(0)))"
	params["retained"] = chTime(transcript.EventRetentionBoundary(d.e.now))
	// Separate the ordinary marked files from the raw fallback before building either data query. In particular,
	// the SQL for a current mark contains no reference to raw, so ClickHouse cannot open its parts speculatively.
	markedIDs, err := d.waitCompletedIDs(chQuery{Name: "wait-completed", SQL: waitCompletedMarkSQL(), Params: params})
	if err != nil {
		return nil, nil, err
	}
	oldIDs, err := d.waitCompletedIDs(chQuery{Name: "wait-completed", SQL: waitCompletedOldSQL(), Params: params})
	if err != nil {
		return nil, nil, err
	}
	sides, err := d.waitCompletedSides(ask, firstByID, markedIDs, oldIDs, params["retained"], covered)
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

func (d *dbPath) waitCompletedIDs(query chQuery) (map[uint64]bool, error) {
	rows, err := d.waitQuery(query)
	if err != nil {
		return nil, err
	}
	ids := make(map[uint64]bool, len(rows))
	for _, row := range rows {
		if len(row) != 1 {
			return nil, fmt.Errorf("%s: got %d fields, want 1", query.Name, len(row))
		}
		p := fields{row: row}
		id := p.uint(0)
		if p.err != nil {
			return nil, p.err
		}
		ids[id] = true
	}
	return ids, nil
}

func (d *dbPath) waitCompletedSides(ask []waitFile, firstByID map[uint64]uint64, markedIDs, oldIDs map[uint64]bool, retained, covered string) (map[uint64][4]waitSide, error) {
	var active, fallback []waitFile
	var activeFirst, fallbackFirst []uint64
	for i := range ask {
		f := &ask[i]
		if markedIDs[f.row.ID] && !oldIDs[f.row.ID] {
			active, activeFirst = append(active, *f), append(activeFirst, firstByID[f.row.ID])
		} else {
			fallback, fallbackFirst = append(fallback, *f), append(fallbackFirst, firstByID[f.row.ID])
		}
	}
	var sides map[uint64][4]waitSide
	if len(active) > 0 {
		params := d.waitParams(active)
		params["first"], params["retained"] = chUints(activeFirst), retained
		var err error
		sides, err = d.waitSides(chQuery{Name: "wait-completed", SQL: waitCompletedMarkedSQL(), Params: params})
		if err != nil {
			return nil, err
		}
	}
	if len(fallback) > 0 {
		params := d.waitParams(fallback)
		params["first"], params["retained"] = chUints(fallbackFirst), retained
		fallbackSides, err := d.waitSides(chQuery{Name: "wait-completed", SQL: waitCompletedRawSQL(covered), Params: params, Settings: rawSettings})
		if err != nil {
			return nil, err
		}
		if sides == nil {
			sides = make(map[uint64][4]waitSide)
		}
		maps.Copy(sides, fallbackSides)
	}
	return sides, nil
}

func waitCompletedMarkedSQL() string {
	return "SELECT file_id, side, count(), groupBitXor(cityHash64(line)), sum(bytes), 0, count(), 0 FROM (" +
		"SELECT file_id, 'lines' AS side, line, toUInt64(0) AS bytes FROM wait_calls WHERE rec = 'done' AND " + waitRows + " AND " + waitFirst + " AND toDateTime(ts) >= {retained:DateTime64(3, 'UTC')}" +
		" UNION ALL SELECT file_id, 'calls', line, length(command) FROM wait_calls WHERE rec = 'done' AND " + waitRows + " AND " + waitFirst +
		") GROUP BY file_id, side"
}

func waitCompletedMarkSQL() string {
	return "SELECT file_id FROM wait_complete_files FINAL WHERE file_id IN {files:Array(UInt64)} AND parser_ver = {ver:UInt16} AND gen = transform(file_id, {files:Array(UInt64)}, {gens:Array(UInt64)}, toUInt64(0)) AND lines >= transform(file_id, {files:Array(UInt64)}, {lines:Array(UInt64)}, toUInt64(0))"
}

func waitCompletedOldSQL() string {
	return "SELECT file_id FROM wait_calls WHERE rec = 'done' AND " + waitRows + " AND " + waitFirst + " AND toDateTime(ts) < {retained:DateTime64(3, 'UTC')} GROUP BY file_id UNION DISTINCT SELECT file_id FROM events WHERE role = 'cmd' AND " + waitEventLines + " AND " + waitFirst + " AND toDateTime(ts) < {retained:DateTime64(3, 'UTC')} GROUP BY file_id"
}

func waitCompletedRawSQL(covered string) string {
	return "SELECT file_id, side, count(), groupBitXor(cityHash64(line)), sum(bytes), 0, count(), 0 FROM (" +
		"SELECT file_id, 'lines' AS side, line, toUInt64(0) AS bytes FROM raw PREWHERE " + waitLines + " AND " + waitFirst + ` WHERE position(raw, '"CommandExecution"') > 0 AND position(raw, '"exit_code":-') = 0 AND (NOT (` + covered + ") OR (file_id, line) IN (SELECT file_id, line FROM wait_calls WHERE rec = 'done' AND " + waitRows + " AND " + waitFirst + " AND toDateTime(ts) < {retained:DateTime64(3, 'UTC')} UNION DISTINCT SELECT file_id, line FROM events WHERE role = 'cmd' AND " + waitEventLines + " AND " + waitFirst + " AND toDateTime(ts) < {retained:DateTime64(3, 'UTC')}))" +
		" UNION ALL SELECT file_id, 'lines', line, toUInt64(0) FROM wait_calls WHERE rec = 'done' AND " + waitRows + " AND " + waitFirst + " AND toDateTime(ts) >= {retained:DateTime64(3, 'UTC')} AND (" + covered + ")" +
		" UNION ALL SELECT file_id, 'calls', line, length(command) FROM wait_calls WHERE rec = 'done' AND " + waitRows + " AND " + waitFirst +
		") GROUP BY file_id, side"
}

func (d *dbPath) waitTellRaw(path, why string) {
	if d.trace != nil {
		d.traceMu.Lock()
		defer d.traceMu.Unlock()
		fmt.Fprintf(d.trace, "tl: db wait lines of %s: %s\n", path, why)
	}
}

// waitStored is what the trackers find in the records of the transcripts, and the transcripts whose records came not as
// they were counted. Parsing the commands costs more than their queries, so the trackers do not hold the streams of the
// server: a stream hands the transcripts of its answer to them and asks for the next batch.
func (d *dbPath) waitStored(files []storedWaits) (res result, rest []waitFile, err error) {
	var batches [][2]int // the transcripts files[lo:hi] of each query
	rows, bytes := 0, int64(0)
	for i := range files {
		if len(batches) == 0 || rows+files[i].rows > waitBatchRows || bytes+files[i].bytes > waitBatchBytes {
			batches = append(batches, [2]int{i, i})
			rows, bytes = 0, 0
		}
		batches[len(batches)-1][1] = i + 1
		rows += files[i].rows
		bytes += files[i].bytes
	}
	type tracked struct {
		waits  []time.Duration
		rows   []waitSample
		differ bool
	}
	found := make([]tracked, len(files))
	type job struct {
		i int
		r *fileWaits
	}
	jobs := make(chan job)
	parse := d.waitParser()
	var trackers sync.WaitGroup
	for range scanWorkerCount() {
		trackers.Go(func() {
			for j := range jobs {
				tracker := newWaitTracker(d.opts)
				tracker.parse = parse
				found[j.i].waits, found[j.i].rows = d.f.trackWaits(waitEventsOf(j.r.kept, j.r.results, nil), tracker)
			}
		})
	}
	ctx, cancel := context.WithCancelCause(d.ctx)
	defer cancel(nil)
	parallel(len(batches), min(dbWaitStreams, scanWorkerCount()), func(b int) {
		if ctx.Err() != nil {
			return
		}
		lo, hi := batches[b][0], batches[b][1]
		records, err := d.waitRecords(ctx, files[lo:hi])
		if err != nil {
			cancel(err)
			return
		}
		for i := lo; i < hi; i++ {
			r := records[files[i].row.ID]
			if r.rows != files[i].rows {
				d.waitTellRaw(files[i].src.Path, fmt.Sprintf("%d records of %d came", r.rows, files[i].rows))
				found[i].differ = true
				continue
			}
			jobs <- job{i, r}
		}
	})
	close(jobs)
	trackers.Wait()
	if ctx.Err() != nil {
		return result{}, nil, context.Cause(ctx)
	}
	for i := range found {
		if found[i].differ {
			rest = append(rest, files[i].waitFile)
			continue
		}
		res.waits = append(res.waits, found[i].waits...)
		res.waitRows = append(res.waitRows, found[i].rows...)
	}
	return res, rest, nil
}

// waitParser is parseWaitCalls once a command; for --wait it gives up at once a command that cannot run the program.
func (d *dbPath) waitParser() func(string) ([]cachedShellCall, bool) {
	if d.opts.waitAll {
		return parsedOnce(parseWaitCalls)
	}
	return parsedOnce(func(command string) ([]cachedShellCall, bool) {
		if !mayRunProgram(command, d.opts.waitProg) {
			return nil, true
		}
		return parseWaitCalls(command)
	})
}

// parsedOnce is parse that parses a command once and gives its calls again to the next call of it: many calls repeat a
// command, and its calls depend on nothing else. The calls given are shared, not to be changed.
func parsedOnce(parse func(string) ([]cachedShellCall, bool)) func(string) ([]cachedShellCall, bool) {
	type parsed struct {
		calls   []cachedShellCall
		invalid bool
	}
	var mu sync.Mutex
	seen := map[string]parsed{}
	return func(command string) ([]cachedShellCall, bool) {
		mu.Lock()
		p, ok := seen[command]
		mu.Unlock()
		if !ok {
			p.calls, p.invalid = parse(command)
			mu.Lock()
			seen[command] = p
			mu.Unlock()
		}
		return p.calls, p.invalid
	}
}

// fileWaits are the records of one transcript.
type fileWaits struct {
	rows    int
	kept    []waitrec.Record
	results []transcript.CodexCommandResult
}

// waitRecords are the records of the transcripts by file id: the commands and outputs taken, and the completions from
// the first of them by their line whatever their time: one that still ran has the time of its start.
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
		"sidechain, bg, poll, running, session, command, err_text, ts_ns, started_ns FROM wait_calls WHERE " + waitRows + " AND (rec = 'done' AND " + waitFirst + " OR rec IN ('cmd', 'out') AND " + waitTaken + ") ORDER BY file_id, line, seq, rec",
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

// waitRecordOf reads a row of wait-records: the times are in milliseconds, with their nanoseconds past them last.
func waitRecordOf(row []string) (id uint64, r waitrec.Record, err error) {
	if len(row) != 17 {
		return 0, r, fmt.Errorf("%d fields in a row, want 17", len(row))
	}
	p := fields{row: row}
	flag := func(i int) bool {
		v, err := strconv.ParseBool(row[i])
		if err != nil && p.err == nil {
			p.err = fmt.Errorf("field %d: %w", i+1, err)
		}
		return v
	}
	at := func(i, ns int) time.Time {
		ms, err := strconv.ParseInt(row[i], 10, 64)
		if err != nil && p.err == nil {
			p.err = fmt.Errorf("field %d: %w", i+1, err)
		}
		return time.UnixMilli(ms).Add(time.Duration(p.uint(ns)))
	}
	id = p.uint(0)
	r = waitrec.Record{Role: transcript.Role(row[2]), Line: p.int(1), Time: at(3, 15), Started: at(4, 16), CallID: row[5], MessageID: row[6], Who: row[7],
		Sidechain: flag(8), BG: flag(9), Poll: flag(10), Running: flag(11), Session: row[12], Command: row[13], ErrText: row[14]}
	return id, r, p.err
}

// waitFast is what wait_calls gives of the call and the transcripts it does not give. A table that does not answer gives
// none, and the journal tells why.
func (d *dbPath) waitFast(files []waitFile, admit func(size int64) (queued bool)) (res result, rest []waitFile, queued bool) {
	start := time.Now()
	var whole []waitFile
	for i := range files {
		if files[i].part != "" { // its records may lack what its lines have
			rest = append(rest, files[i])
		} else {
			whole = append(whole, files[i])
		}
	}
	covered, others, err := d.waitCovered(whole)
	rest = append(rest, others...)
	if err != nil {
		covered, rest = nil, files
		d.waitRaw(err)
	}
	d.tracef("wait covered", start, len(covered))
	searched := waitScanSize(rest)
	// Only transcript bytes read here count toward machine admission. The covered calls and completion
	// rows are already in ClickHouse; their size is not local file work and must not queue the caller.
	if queued = admit(searched); queued {
		return result{}, nil, true
	}
	start = time.Now()
	complete, unsure, err := d.waitCompleted(covered)
	// Without the completion marks nothing is known to be complete, so the selection by stored commands may leave
	// out a transcript whose calls are not stored: every transcript is read, whatever the query failed on. The error
	// itself goes to waitRaw below.
	d.waitReadAll = d.waitReadAll || err != nil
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
