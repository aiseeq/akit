package main

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aiseeq/akit/transcript"
	"github.com/aiseeq/akit/transcript/waitrec"
)

// waitCallRow is a row of wait_calls.
type waitCallRow struct {
	ver    int
	seq    uint64
	rec    string
	record waitrec.Record
	gen    uint64
}

// waitGen is the generation of the files rows of the fake.
const waitGen = 7

// storeWaits fills wait_calls as the loader does: a row for each command and output of the events, and for each
// completion of a rollout.
func (s *waitCH) storeWaits(t *testing.T) {
	t.Helper()
	s.waits = map[uint64][]waitCallRow{}
	s.coverage = map[uint64]waitCoverageRow{}
	for _, f := range s.files {
		rows := []waitCallRow{}
		for _, e := range f.events {
			if e.ev.Role == transcript.Cmd || e.ev.Role == transcript.Out {
				rows = append(rows, waitCallRow{waitrec.Version, e.seq, string(e.ev.Role), waitrec.FromEvent(e.ev), waitGen})
			}
		}
		if waitrec.IsRollout(f.path) {
			s.coverage[f.id] = waitCoverageRow{gen: waitGen, lines: f.lines, parserVersion: waitrec.Version}
			_, err := transcript.ReadReaderCalls(f.path, strings.NewReader(strings.Join(f.raw[:f.lines], "\n")+"\n"), func(transcript.Event) {}, func(c transcript.CodexCommandResult) {
				if record, ok := waitrec.Stored(c); ok {
					rows = append(rows, waitCallRow{waitrec.Version, 0, "done", record, waitGen})
				}
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		s.waits[f.id] = rows
	}
}

const (
	wantWaitLines      = "file_id IN {files:Array(UInt64)} AND line <= transform(file_id, {files:Array(UInt64)}, {lines:Array(UInt64)}, toUInt64(0))"
	wantWaitEventLines = "file_id IN {files:Array(UInt64)} AND line <= transform(file_id, {files:Array(UInt64)}, {event_lines:Array(UInt64)}, toUInt64(0))"
	wantWaitRows       = "ver = {ver:UInt16} AND gen = transform(file_id, {files:Array(UInt64)}, {gens:Array(UInt64)}, toUInt64(0)) AND " + wantWaitLines
	wantSince          = "ts >= {since:DateTime64(3, 'UTC')}"
	wantTaken          = "(" + wantSince + " OR line >= transform(file_id, {files:Array(UInt64)}, {from:Array(UInt64)}, toUInt64(0)))"
	wantCovered        = "SELECT file_id, side, count(), groupBitXor(cityHash64(line, seq, kind, ts)), sumIf(bytes, " + wantSince + "), minIf(line, " + wantSince + "), countIf(" + wantSince + "), min(line) FROM (" +
		"SELECT file_id, 'events' AS side, line, seq, toString(role) AS kind, ts, toUInt64(0) AS bytes FROM events WHERE role IN ('cmd', 'out') AND " + wantWaitEventLines + " AND " + wantSince +
		" UNION ALL SELECT file_id, 'calls' AS side, line, seq, toString(rec) AS kind, ts, length(command) + length(err_text) AS bytes FROM wait_calls WHERE rec IN ('cmd', 'out') AND " + wantWaitRows + " AND " + wantSince +
		") GROUP BY file_id, side FORMAT TabSeparated"
	wantCoveredHead = "SELECT file_id, side, count(), groupBitXor(cityHash64(line, seq, kind, ts)), sumIf(bytes, " + wantTaken + "), minIf(line, " + wantTaken + "), countIf(" + wantTaken + "), min(line) FROM ("
	wantCoveredLeft = " UNION ALL SELECT file_id, 'early', line, seq, toString(rec), ts, toUInt64(0) FROM wait_calls WHERE rec = 'cmd' AND " + wantWaitRows + " AND NOT " + wantTaken + " AND (" +
		"(file_id, call_id) IN (SELECT file_id, call_id FROM wait_calls WHERE " + wantWaitRows + " AND rec = 'cmd' AND " + wantTaken + ")" +
		" OR poll AND (file_id, call_id) IN (SELECT file_id, call_id FROM wait_calls WHERE " + wantWaitRows + " AND rec = 'out' AND " + wantTaken + ")" +
		" OR message_id != '' AND (file_id, message_id) IN (SELECT file_id, message_id FROM wait_calls WHERE " + wantWaitRows + " AND rec = 'cmd' AND " + wantTaken + "))" +
		` UNION ALL SELECT file_id, 'unrecorded', line, toUInt16(0), '', toDateTime64(0, 3, 'UTC'), toUInt64(0) FROM raw ARRAY JOIN extractAll(raw, '"(?:id|call_id)":\\s*"([^"]+)"') AS id` +
		" PREWHERE file_id IN {unrecorded:Array(UInt64)} AND NOT " + wantWaitFirst +
		" AND (file_id, line) IN (SELECT file_id, line FROM events WHERE role = 'cmd' AND " + wantWaitEventLines + " AND file_id IN {unrecorded:Array(UInt64)} AND NOT " + wantWaitFirst + ")" +
		" WHERE (file_id, id) IN (SELECT file_id, call_id FROM wait_calls WHERE rec IN ('cmd', 'out') AND " + wantWaitRows + " AND " + wantTaken +
		" UNION ALL SELECT file_id, message_id FROM wait_calls WHERE rec = 'cmd' AND message_id != '' AND " + wantWaitRows + " AND " + wantTaken + ")" +
		") GROUP BY file_id, side FORMAT TabSeparated"
	wantCoveredWhole = wantCoveredHead +
		"SELECT file_id, 'events' AS side, line, seq, toString(role) AS kind, ts, toUInt64(0) AS bytes FROM events WHERE role IN ('cmd', 'out') AND " + wantWaitEventLines + " AND (" + wantSince + " OR " + wantWaitFirst + ")" +
		" UNION ALL SELECT file_id, 'calls' AS side, line, seq, toString(rec) AS kind, ts, length(command) + length(err_text) AS bytes FROM wait_calls WHERE rec IN ('cmd', 'out') AND " + wantWaitRows + " AND (" + wantSince + " OR " + wantWaitFirst + ")" +
		wantCoveredLeft
	// wantEarly gives only the records taken from the line of the calls left out that the last round found
	wantEarly = wantCoveredHead +
		"SELECT file_id, 'calls' AS side, line, seq, toString(rec) AS kind, ts, length(command) + length(err_text) AS bytes FROM wait_calls WHERE rec IN ('cmd', 'out') AND " + wantWaitRows + " AND " + wantTaken +
		wantCoveredLeft
	wantRecorded         = "SELECT file_id, min(line) FROM wait_calls WHERE rec IN ('cmd', 'out') AND " + wantWaitRows + " GROUP BY file_id FORMAT TabSeparated"
	wantWaitFirst        = "line >= transform(file_id, {files:Array(UInt64)}, {first:Array(UInt64)}, toUInt64(0))"
	wantWaitCoveredFiles = "file_id IN (SELECT file_id FROM wait_complete_files FINAL WHERE parser_ver = {ver:UInt16} AND gen = transform(file_id, {files:Array(UInt64)}, {gens:Array(UInt64)}, toUInt64(0)) AND lines >= transform(file_id, {files:Array(UInt64)}, {lines:Array(UInt64)}, toUInt64(0)))"
	wantCompleted        = "SELECT file_id, side, count(), groupBitXor(cityHash64(line)), sum(bytes), 0, count(), 0 FROM (SELECT file_id, 'lines' AS side, line, toUInt64(0) AS bytes FROM raw PREWHERE " + wantWaitLines + " AND " + wantWaitFirst +
		` WHERE position(raw, '"CommandExecution"') > 0 AND position(raw, '"exit_code":-') = 0 AND NOT (` + wantWaitCoveredFiles + " AND toDateTime(fromUnixTimestamp64Milli(JSONExtractInt(raw, 'payload', 'completed_at_ms'), 'UTC')) >= {retained:DateTime64(3, 'UTC')}) UNION ALL SELECT file_id, 'lines', line, toUInt64(0) FROM wait_calls WHERE rec = 'done' AND " + wantWaitRows + " AND " + wantWaitFirst + " AND toDateTime(ts) >= {retained:DateTime64(3, 'UTC')} AND (" + wantWaitCoveredFiles + ") UNION ALL SELECT file_id, 'calls', line, length(command) FROM wait_calls WHERE rec = 'done' AND " + wantWaitRows + " AND " + wantWaitFirst + ") GROUP BY file_id, side FORMAT TabSeparated"
	wantRecords = "SELECT file_id, line, rec, toUnixTimestamp64Milli(ts), toUnixTimestamp64Milli(started), call_id, message_id, who, sidechain, bg, poll, running, session, command, err_text, ts_ns, started_ns " +
		"FROM wait_calls WHERE " + wantWaitRows + " AND (rec = 'done' AND " + wantWaitFirst + " OR rec IN ('cmd', 'out') AND " + wantTaken + ") ORDER BY file_id, line, seq, rec FORMAT TabSeparated"
)

var waitCallQueries = []string{"wait-recorded", "wait-covered", "wait-early", "wait-completed", "wait-completed-mark", "wait-completed-old", "wait-completed-marked", "wait-completed-raw", "wait-records"}

func waitCallKind(name, sql string) string {
	if name != "wait-completed" {
		return name
	}
	switch {
	case strings.Contains(sql, "FROM raw PREWHERE"):
		return "wait-completed-raw"
	case strings.Contains(sql, "SELECT file_id FROM wait_complete_files FINAL WHERE file_id IN"):
		return "wait-completed-mark"
	case strings.Contains(sql, "UNION DISTINCT SELECT file_id FROM events"):
		return "wait-completed-old"
	default:
		return "wait-completed-marked"
	}
}

// waitIDsRe is the pattern of waitIDs in the SQL.
var waitIDsRe = regexp.MustCompile(`"(?:id|call_id)":\s*"([^"]+)"`)

// waitCalls answers the queries of wait_calls; false — it answered that there is no such table.
func (s *waitCH) waitCalls(name string, q url.Values, sql string, w http.ResponseWriter, row func(...any)) bool {
	whole := name == "wait-covered" && sql == wantCoveredWhole || name == "wait-early"
	if want := map[string]string{"wait-recorded": wantRecorded, "wait-covered": wantCovered, "wait-completed-mark": waitCompletedMarkSQL() + " FORMAT TabSeparated", "wait-completed-old": waitCompletedOldSQL() + " FORMAT TabSeparated", "wait-completed-marked": waitCompletedMarkedSQL() + " FORMAT TabSeparated", "wait-completed-raw": waitCompletedRawSQL(wantWaitCoveredFiles) + " FORMAT TabSeparated", "wait-records": wantRecords}[name]; name != "wait-completed" && sql != want && !whole {
		s.t.Errorf("%s:\n%s\nwant %s", name, sql, want)
	}
	// a query of raw holds long texts: it goes with the small blocks of rawSettings
	for setting := range rawSettings {
		if strings.Contains(sql, "FROM raw") && q.Get(setting) != rawSettings.Get(setting) {
			s.t.Errorf("%s without %s=%s", name, setting, rawSettings.Get(setting))
		}
	}
	if s.waits == nil {
		w.Header().Set("X-ClickHouse-Exception-Code", "60")
		http.Error(w, "Code: 60. DB::Exception: Unknown table expression identifier 'wait_calls'", http.StatusNotFound)
		return false
	}
	since := chParseTime(s.t, q.Get("param_since"))
	ids, lines, gens, froms := chArray(q.Get("param_files")), chArray(q.Get("param_lines")), chArray(q.Get("param_gens")), chArray(q.Get("param_from"))
	for _, f := range s.files {
		at := slices.Index(ids, strconv.FormatUint(f.id, 10))
		if at < 0 {
			continue
		}
		last, err := strconv.Atoi(lines[at])
		if err != nil {
			s.t.Error(err)
		}
		if name == "wait-completed-mark" {
			if mark, ok := s.coverage[f.id]; ok && mark.gen == waitGen && mark.lines >= last && mark.parserVersion == waitrec.Version && q.Get("param_ver") == strconv.Itoa(mark.parserVersion) {
				row(f.id)
			}
			continue
		}
		if name == "wait-completed-old" {
			boundary := chParseTime(s.t, q.Get("param_retained"))
			old := false
			for _, r := range s.waits[f.id] {
				if r.rec == "done" && r.record.Line >= firstFromQuery(q, at) && r.record.Time.Before(boundary) {
					old = true
				}
			}
			for _, e := range f.events {
				if e.ev.Role == transcript.Cmd && e.ev.Line <= last && e.ev.Line >= firstFromQuery(q, at) && e.ev.Time.Before(boundary) {
					old = true
				}
			}
			if old {
				row(f.id)
			}
			continue
		}
		if name == "wait-completed-marked" || name == "wait-completed-raw" {
			s.waitCompletedSides(name, f, last, firstFromQuery(q, at), q, row)
			continue
		}
		took := func(r waitCallRow) bool {
			return strconv.Itoa(r.ver) == q.Get("param_ver") && strconv.FormatUint(r.gen, 10) == gens[at] && r.record.Line <= last
		}
		if name == "wait-recorded" {
			recorded := 0
			for _, r := range s.waits[f.id] {
				if r.rec != "done" && took(r) && (recorded == 0 || r.record.Line < recorded) {
					recorded = r.record.Line
				}
			}
			if recorded > 0 {
				row(f.id, recorded)
			}
			continue
		}
		first := 0
		if name != "wait-covered" || whole {
			if first, err = strconv.Atoi(chArray(q.Get("param_first"))[at]); err != nil {
				s.t.Error(err)
			}
		}
		fromLine, err := strconv.Atoi(froms[at])
		if err != nil {
			s.t.Error(err)
		}
		from := func(ts time.Time) bool { return !ts.Truncate(time.Millisecond).Before(since) }
		// taken are the commands and outputs from waitFrom and all from the line from
		taken := func(line int, ts time.Time) bool { return from(ts) || line >= fromLine }
		in := func(line int, ts time.Time) bool {
			if name == "wait-early" {
				return line <= last && taken(line, ts)
			}
			return line <= last && (from(ts) || whole && line >= first)
		}
		type sum struct{ n, hash, bytes, first, from, low uint64 }
		var events, calls, early, unrecorded sum
		add := func(s *sum, line int, seq uint64, rec string, ts time.Time, bytes int) {
			h := fnv.New64a()
			fmt.Fprintf(h, "%d %d %s %d", line, seq, rec, ts.UnixMilli())
			s.n, s.hash = s.n+1, s.hash^h.Sum64()
			if s.low == 0 || uint64(line) < s.low {
				s.low = uint64(line)
			}
			if name != "wait-covered" && name != "wait-early" || taken(line, ts) {
				if s.from == 0 || uint64(line) < s.first {
					s.first = uint64(line)
				}
				s.from, s.bytes = s.from+1, s.bytes+uint64(bytes)
			}
		}
		tell := func() {
			if events.n > 0 && name != "wait-early" {
				row(f.id, "lines", events.n, events.hash, 0, events.first, events.from, events.low)
			}
			if calls.n > 0 {
				row(f.id, "calls", calls.n, calls.hash, calls.bytes, calls.first, calls.from, calls.low)
			}
			if early.n > 0 {
				row(f.id, "early", early.n, early.hash, 0, 0, 0, early.low)
			}
			if unrecorded.n > 0 {
				row(f.id, "unrecorded", unrecorded.n, 0, 0, 0, 0, unrecorded.low)
			}
		}
		switch name {
		case "wait-completed":
			boundary := chParseTime(s.t, q.Get("param_retained"))
			covered := false
			if mark, ok := s.coverage[f.id]; ok {
				covered = mark.gen == waitGen && mark.lines >= last && mark.parserVersion == waitrec.Version && q.Get("param_ver") == strconv.Itoa(mark.parserVersion) && strings.Contains(sql, "wait_complete_files FINAL")
			}
			rawJoin, rawOp := "", ""
			for _, join := range []string{" AND ", " OR "} {
				if i := strings.LastIndex(sql, join+"toDateTime(fromUnixTimestamp64Milli(JSONExtractInt(raw, 'payload', 'completed_at_ms'), 'UTC')) "); i >= 0 {
					rawJoin = join
					rest := sql[i+len(join)+len("toDateTime(fromUnixTimestamp64Milli(JSONExtractInt(raw, 'payload', 'completed_at_ms'), 'UTC')) "):]
					for _, op := range []string{">=", ">"} {
						if strings.HasPrefix(rest, op+" {retained:DateTime64(3, 'UTC')}") {
							rawOp = op
							break
						}
					}
					break
				}
			}
			callOp := ""
			if _, rest, ok := strings.Cut(sql, "AND toDateTime(ts) "); ok {
				for _, op := range []string{">=", ">"} {
					if strings.HasPrefix(rest, op+" {retained:DateTime64(3, 'UTC')}") {
						callOp = op
						break
					}
				}
			}
			if rawJoin == "" || rawOp == "" || callOp == "" || !strings.Contains(sql, "AND NOT (") {
				s.t.Errorf("wait-completed model cannot evaluate retention predicates in %q", sql)
			}
			retained := func(at time.Time, op string) bool {
				at = at.UTC().Truncate(time.Second)
				if op == ">=" {
					return !at.Before(boundary)
				}
				return at.After(boundary)
			}
			completionTimes := map[int]time.Time{}
			if results, err := transcript.CodexCommandResults(f.path); err != nil {
				s.t.Errorf("read model raw completion timestamps: %v", err)
			} else {
				for _, result := range results {
					completionTimes[result.Line] = result.Completed.UTC().Truncate(time.Second)
				}
			}
			lineTime := func(line int) time.Time {
				if at := completionTimes[line]; !at.IsZero() {
					return at
				}
				for _, r := range s.waits[f.id] {
					if r.rec == "done" && r.record.Line == line {
						return r.record.Time.UTC().Truncate(time.Second)
					}
				}
				for _, event := range f.events {
					if event.ev.Line == line && event.ev.Role == transcript.Cmd {
						return event.ev.Time.UTC().Truncate(time.Second)
					}
				}
				return time.Time{}
			}
			if covered {
				for _, r := range s.waits[f.id] {
					if r.rec == "done" && retained(r.record.Time, callOp) && took(r) && r.record.Line >= first {
						add(&events, r.record.Line, 0, "", time.Time{}, 0)
					}
				}
			}
			readRaw := false
			for i, l := range f.raw[:last] {
				line := i + 1
				hasTime := retained(lineTime(line), rawOp)
				guard := covered && hasTime
				if rawJoin == " OR " {
					guard = covered || hasTime
				}
				if line >= first && strings.Contains(l, `"CommandExecution"`) && !strings.Contains(l, `"exit_code":-`) && !guard {
					readRaw = true
					add(&events, line, 0, "", time.Time{}, 0)
				}
			}
			if readRaw {
				s.mu.Lock()
				s.rawChecked = append(s.rawChecked, f.path)
				s.mu.Unlock()
			}
			for _, r := range s.waits[f.id] {
				// ClickHouse TTL has already removed expired done rows; raw still contains their completion lines.
				if r.rec == "done" && retained(r.record.Time, callOp) && took(r) && r.record.Line >= first {
					add(&calls, r.record.Line, 0, "", time.Time{}, len(r.record.Command))
				}
			}
			tell()
			continue
		case "wait-covered", "wait-early":
			for _, e := range f.events {
				if (e.ev.Role == transcript.Cmd || e.ev.Role == transcript.Out) && in(e.ev.Line, e.ev.Time) {
					add(&events, e.ev.Line, e.seq, string(e.ev.Role), e.ev.Time, 0)
				}
			}
			after := map[string]bool{}
			for _, r := range s.waits[f.id] {
				if r.rec != "done" && took(r) && in(r.record.Line, r.record.Time) {
					add(&calls, r.record.Line, r.seq, r.rec, r.record.Time, len(r.record.Command)+len(r.record.ErrText))
				}
				if r.rec != "done" && took(r) && taken(r.record.Line, r.record.Time) {
					after[r.rec+" call "+r.record.CallID] = true
					after[r.rec+" message "+r.record.MessageID] = true
				}
			}
			for _, r := range s.waits[f.id] {
				c := r.record
				if whole && r.rec == "cmd" && took(r) && !taken(c.Line, c.Time) &&
					(after["cmd call "+c.CallID] || c.Poll && after["out call "+c.CallID] || c.MessageID != "" && after["cmd message "+c.MessageID]) {
					add(&early, c.Line, r.seq, r.rec, c.Time, 0)
				}
			}
			searched := whole && slices.Contains(chArray(q.Get("param_unrecorded")), strconv.FormatUint(f.id, 10))
			if searched && (first <= 1 || first > last) {
				s.t.Errorf("the lines of %s before its first record %d of %d are searched", f.path, first, last)
			}
			commands := map[int]bool{}
			for _, e := range f.events {
				if searched && e.ev.Role == transcript.Cmd && e.ev.Line < first {
					commands[e.ev.Line] = true
				}
			}
			for line := range commands {
				for _, id := range waitIDsRe.FindAllStringSubmatch(f.raw[line-1], -1) {
					if after["cmd call "+id[1]] || after["out call "+id[1]] || after["cmd message "+id[1]] {
						unrecorded.n++
					}
				}
			}
			tell()
			continue
		}
		rows := slices.Clone(s.waits[f.id])
		slices.SortStableFunc(rows, func(a, b waitCallRow) int {
			if a.record.Line != b.record.Line {
				return a.record.Line - b.record.Line
			}
			return int(a.seq) - int(b.seq)
		})
		subMS := func(t time.Time) int { return t.Nanosecond() % int(time.Millisecond) }
		for _, r := range rows {
			if c := r.record; took(r) && (r.rec == "done" && c.Line >= first || r.rec != "done" && taken(c.Line, c.Time)) {
				row(f.id, c.Line, r.rec, c.Time.UnixMilli(), max(c.Started.UnixMilli(), 0), c.CallID, c.MessageID, c.Who, c.Sidechain, c.BG, c.Poll, c.Running, c.Session, c.Command, c.ErrText,
					subMS(c.Time), subMS(c.Started))
			}
		}
	}
	return true
}

func firstFromQuery(q url.Values, at int) int {
	values := chArray(q.Get("param_first"))
	if at < 0 || at >= len(values) {
		return 1
	}
	n, _ := strconv.Atoi(values[at])
	return n
}

func (s *waitCH) waitCompletedSides(name string, f *chFile, last, first int, q url.Values, row func(...any)) {
	boundary := chParseTime(s.t, q.Get("param_retained"))
	mark, ok := s.coverage[f.id]
	covered := ok && mark.gen == waitGen && mark.lines >= last && mark.parserVersion == waitrec.Version && q.Get("param_ver") == strconv.Itoa(mark.parserVersion)
	type total struct{ count, hash, bytes uint64 }
	var linesSide, callsSide total
	add := func(side *total, line int, bytes int) {
		side.count++
		side.hash ^= uint64(line)
		side.bytes += uint64(bytes)
	}
	if name == "wait-completed-raw" {
		results, err := transcript.CodexCommandResults(f.path)
		if err != nil {
			s.t.Errorf("raw completion timestamps: %v", err)
		}
		times := map[int]time.Time{}
		for _, result := range results {
			times[result.Line] = result.Completed
		}
		readRaw := false
		for i, raw := range f.raw[:min(last, len(f.raw))] {
			line := i + 1
			if line < first || !strings.Contains(raw, `"CommandExecution"`) || strings.Contains(raw, `"exit_code":-`) {
				continue
			}
			if covered && !times[line].Before(boundary) {
				continue
			}
			add(&linesSide, line, 0)
			readRaw = true
		}
		if readRaw {
			s.mu.Lock()
			s.rawChecked = append(s.rawChecked, f.path)
			s.mu.Unlock()
		}
	}
	for _, r := range s.waits[f.id] {
		if r.rec != "done" || r.record.Line < first || r.record.Line > last {
			continue
		}
		if name == "wait-completed-marked" {
			add(&callsSide, r.record.Line, len(r.record.Command))
			if !r.record.Time.Before(boundary) {
				add(&linesSide, r.record.Line, 0)
			}
		} else {
			add(&callsSide, r.record.Line, len(r.record.Command))
			if covered && !r.record.Time.Before(boundary) {
				add(&linesSide, r.record.Line, 0)
			}
		}
	}
	if linesSide.count > 0 {
		row(f.id, "lines", linesSide.count, linesSide.hash, linesSide.bytes, 0, linesSide.count, 0)
	}
	if callsSide.count > 0 {
		row(f.id, "calls", callsSide.count, callsSide.hash, callsSide.bytes, 0, callsSide.count, 0)
	}
}

// Fully loaded rollouts have a coverage mark, so wait-completed reads no raw lines for them.
var unsureRollouts []string

// The records answer as the files do: no line is read but those of a rollout whose completions do not agree.
func TestDBWaitAnswersFromRecords(t *testing.T) {
	e, files, _ := waitCorpus(t)
	ch := waitServer(t, files)
	ch.storeWaits(t)
	for _, args := range waitForms {
		ch.reset()
		e.backend, e.fallback = backendDB, &fallbackState{}
		if want, got := waitAnswer(t, e, backendFiles, args...), waitAnswer(t, e, backendDB, args...); got != want {
			t.Errorf("%q:\nfiles: %s\ndb: %s", args, want, got)
		}
		for _, name := range ch.readNames(files) {
			if !slices.Contains(unsureRollouts, name) {
				t.Errorf("%q: the lines of %s were read", args, name)
			}
		}
		if ch.count["wait-covered"] != 1 || e.fallback.lines != "" || e.fallback.reason != "" {
			t.Errorf("%q: asked %v, reasons %q %q", args, ch.count, e.fallback.lines, e.fallback.reason)
		}
	}
	ch.reset()
	waitAnswer(t, e, backendDB, waitForms[7]...)
	if read := ch.readNames(files); !slices.Equal(read, unsureRollouts) {
		t.Errorf("read the lines of %v, want %v", read, unsureRollouts)
	}
	for _, q := range ch.asked {
		if q.Get("log_comment") != "tl:wait-records" {
			continue
		}
		if q.Get("param_since") != "2026-10-25 08:00:00.000" || len(chArray(q.Get("param_files"))) != len(chArray(q.Get("param_lines"))) {
			t.Errorf("records asked by %v", q)
		}
		// no call before the window shares anything with those in it: the records are taken only from it
		for i, lines := range chArray(q.Get("param_lines")) {
			if n, err := strconv.Atoi(lines); err != nil || chArray(q.Get("param_from"))[i] != strconv.Itoa(n+1) {
				t.Errorf("records asked from %v of %v lines", q.Get("param_from"), lines)
			}
		}
	}
}

func TestDBWaitCompletionCoverageControlsRawRead(t *testing.T) {
	for name, change := range map[string]func(*waitCH, *chFile){
		"covered":              func(*waitCH, *chFile) {},
		"missing mark":         func(ch *waitCH, f *chFile) { delete(ch.coverage, f.id) },
		"other parser version": func(ch *waitCH, f *chFile) { mark := ch.coverage[f.id]; mark.parserVersion++; ch.coverage[f.id] = mark },
		"mark behind file":     func(ch *waitCH, f *chFile) { mark := ch.coverage[f.id]; mark.lines--; ch.coverage[f.id] = mark },
	} {
		t.Run(name, func(t *testing.T) {
			e, files, _ := waitCorpus(t)
			ch := waitServer(t, files)
			ch.storeWaits(t)
			var f *chFile
			for _, candidate := range ch.files {
				if candidate.path == files["rollout-ran"] {
					f = candidate
					break
				}
			}
			if f == nil {
				t.Fatal("rollout-ran fixture missing")
			}
			change(ch, f)
			ch.reset()
			args := waitForms[7]
			var trace strings.Builder
			e.dbTrace = &trace
			if want, got := waitAnswer(t, e, backendFiles, args...), waitAnswer(t, e, backendDB, args...); got != want {
				t.Fatalf("files: %s\ndb: %s\ntrace: %s", want, got, trace.String())
			}
			wantRaw := []string(nil)
			if name != "covered" {
				wantRaw = []string{files["rollout-ran"]}
			}
			ch.mu.Lock()
			gotRaw := slices.Clone(ch.rawChecked)
			ch.mu.Unlock()
			if !slices.Equal(gotRaw, wantRaw) {
				t.Fatalf("raw comparison used for %v, want %v", gotRaw, wantRaw)
			}
		})
	}
}

// The test server evaluates the marker and the TTL boundary against its rows and raw lines. A mark covers recent
// completions; old lines go back to raw, including the case where TTL has already removed their done rows.
func TestDBWaitCompletionRetentionModel(t *testing.T) {
	for _, tc := range []struct {
		name       string
		after      time.Duration
		deleteDone bool
		wantRaw    bool
	}{
		{"at boundary", 0, false, false},
		{"past boundary with done row", time.Second, false, true},
		{"past boundary after TTL deleted done", time.Second, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, files, _ := waitCorpus(t)
			ch := waitServer(t, files)
			ch.storeWaits(t)
			var rollout *chFile
			var done time.Time
			for _, f := range ch.files {
				if f.path != files["rollout-ran"] {
					continue
				}
				rollout = f
				results, err := transcript.CodexCommandResults(f.path)
				if err != nil {
					t.Fatal(err)
				}
				for _, result := range results {
					if done.IsZero() || result.Completed.Before(done) {
						done = result.Completed
					}
				}
			}
			if rollout == nil || done.IsZero() {
				t.Fatal("rollout completion fixture missing")
			}
			// Keep the fake file start at the first completion, then place the retention boundary there and cross it.
			rollout.first = done.UTC().Truncate(time.Second)
			e.now = done.UTC().Truncate(time.Second).Add(transcript.EventRetention - 24*time.Hour + tc.after)
			if tc.deleteDone {
				ch.waits[rollout.id] = slices.DeleteFunc(ch.waits[rollout.id], func(r waitCallRow) bool {
					return r.rec == "done" && r.record.Time.UTC().Truncate(time.Second).Before(transcript.EventRetentionBoundary(e.now))
				})
			}
			ch.reset()
			args := waitForms[7]
			var trace strings.Builder
			e.dbTrace = &trace
			if want, got := waitAnswer(t, e, backendFiles, args...), waitAnswer(t, e, backendDB, args...); got != want {
				t.Fatalf("files: %s\ndb: %s\ntrace: %s", want, got, trace.String())
			}
			gotRaw := slices.Contains(ch.readNames(files), "rollout-ran")
			if gotRaw != tc.wantRaw {
				t.Fatalf("raw read %v, want %v; trace: %s", gotRaw, tc.wantRaw, trace.String())
			}
		})
	}
}

// waitDamage changes the rows of wait_calls of one transcript.
type waitDamage struct {
	file   string
	change func([]waitCallRow) []waitCallRow
}

// Rows that differ from the events send their transcript to its lines, and the answer stays the one of the files.
func TestDBWaitReadsLinesOfDamagedRecords(t *testing.T) {
	first := func(change func(*waitCallRow)) func([]waitCallRow) []waitCallRow {
		return func(rows []waitCallRow) []waitCallRow {
			change(&rows[0])
			return rows
		}
	}
	noDone := func(n int) func([]waitCallRow) []waitCallRow {
		return func(rows []waitCallRow) []waitCallRow {
			return slices.DeleteFunc(rows, func(r waitCallRow) bool {
				if r.rec == "done" {
					n--
				}
				return r.rec == "done" && n == 0
			})
		}
	}
	for name, d := range map[string]waitDamage{
		"no rows":              {"plain", func([]waitCallRow) []waitCallRow { return nil }},
		"lost command":         {"plain", func(rows []waitCallRow) []waitCallRow { return rows[1:] }},
		"lost output":          {"plain", func(rows []waitCallRow) []waitCallRow { return rows[:len(rows)-1] }},
		"stored twice":         {"plain", func(rows []waitCallRow) []waitCallRow { return append(rows, rows[0]) }},
		"stored thrice":        {"plain", func(rows []waitCallRow) []waitCallRow { return append(rows, rows[0], rows[0]) }},
		"twice for another":    {"plain", func(rows []waitCallRow) []waitCallRow { rows[2] = rows[0]; return rows }},
		"another version":      {"plain", first(func(r *waitCallRow) { r.ver++ })},
		"another generation":   {"plain", first(func(r *waitCallRow) { r.gen++ })},
		"another time":         {"plain", first(func(r *waitCallRow) { r.record.Time = r.record.Time.Add(time.Millisecond) })},
		"another place":        {"plain", first(func(r *waitCallRow) { r.seq++ })},
		"another line":         {"plain", first(func(r *waitCallRow) { r.record.Line++ })},
		"another kind":         {"plain", first(func(r *waitCallRow) { r.rec = "out" })},
		"kept as a completion": {"plain", first(func(r *waitCallRow) { r.rec = "done" })},
		"left behind": {"plain", func(rows []waitCallRow) []waitCallRow {
			r := rows[0]
			r.seq += 5
			return append(rows, r)
		}},
		"first completion lost":      {"rollout-ran", noDone(1)},
		"last completion lost":       {"rollout-ran", noDone(3)},
		"completion of no version":   {"rollout-ran", func(rows []waitCallRow) []waitCallRow { rows[len(rows)-1].ver++; return rows }},
		"completion of another gen":  {"rollout-ran", func(rows []waitCallRow) []waitCallRow { rows[len(rows)-1].gen++; return rows }},
		"completion stored twice":    {"rollout-ran", func(rows []waitCallRow) []waitCallRow { return append(rows, rows[len(rows)-1]) }},
		"completion of another line": {"rollout-ran", func(rows []waitCallRow) []waitCallRow { rows[len(rows)-1].record.Line++; return rows }},
		"completions of one line":    {"rollout-ran", func(rows []waitCallRow) []waitCallRow { rows[len(rows)-2] = rows[len(rows)-1]; return rows }},
	} {
		t.Run(name, func(t *testing.T) {
			e, files, _ := waitCorpus(t)
			ch := waitServer(t, files)
			ch.storeWaits(t)
			for _, f := range ch.files {
				if f.path == files[d.file] {
					ch.waits[f.id] = d.change(ch.waits[f.id])
					delete(ch.coverage, f.id)
				}
			}
			want := append([]string{d.file}, unsureRollouts...)
			slices.Sort(want)
			for _, args := range [][]string{waitForms[0], waitForms[7]} {
				ch.reset()
				if want, got := waitAnswer(t, e, backendFiles, args...), waitAnswer(t, e, backendDB, args...); got != want {
					t.Errorf("%q:\nfiles: %s\ndb: %s", args, want, got)
				}
				if read := ch.readNames(files); !slices.Equal(read, want) {
					t.Errorf("%q: read the lines of %v, want %v", args, read, want)
				}
			}
		})
	}
}

// Without the table, or when it does not answer as asked, the call reads the lines of all its transcripts, and the
// journal tells why.
func TestDBWaitWithoutRecordsReadsLines(t *testing.T) {
	e, files, keep := waitCorpus(t)
	ch := waitServer(t, files)
	text := func(body string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) { _, _ = w.Write([]byte(body)) }
	}
	row := func(fields ...string) func(http.ResponseWriter) { return text(strings.Join(fields, "\t") + "\n") }
	record := func(at int, value string) func(http.ResponseWriter) {
		fields := strings.Fields("4194304 1 cmd 1 0 c m Bash false false false false s x e 0 0")
		fields[at] = value
		return row(fields...)
	}
	slices.Sort(keep)
	all := slices.Sorted(maps.Keys(files))
	// without completion marks the selection by stored commands is not trusted either
	readAll := map[string]bool{"completions refused": true, "completion fields": true}
	for _, tc := range []struct {
		name, query, want string
		answer            func(http.ResponseWriter)
	}{
		{"no table", "", "Unknown table", nil},
		{"refused", "wait-covered", "code 241", func(w http.ResponseWriter) {
			w.Header().Set("X-ClickHouse-Exception-Code", "241")
			http.Error(w, "Code: 241. DB::Exception: synthetic "+strings.Repeat("0", 1000), http.StatusInternalServerError)
		}},
		{"records refused", "wait-records", "code 241", func(w http.ResponseWriter) {
			w.Header().Set("X-ClickHouse-Exception-Code", "241")
			http.Error(w, "Code: 241. DB::Exception: synthetic", http.StatusInternalServerError)
		}},
		{"completions refused", "wait-completed-mark", "code 241", func(w http.ResponseWriter) {
			w.Header().Set("X-ClickHouse-Exception-Code", "241")
			http.Error(w, "Code: 241. DB::Exception: synthetic", http.StatusInternalServerError)
		}},
		{"fields", "wait-covered", "wait-covered: 4 fields in a row", row("1", "events", "2", "3")},
		{"id", "wait-covered", `"x"`, row("x", "events", "2", "3", "4", "5", "6", "7")},
		{"number", "wait-covered", `"x"`, row("1", "calls", "2", "3", "4", "5", "6", "x")},
		{"completion fields", "wait-completed-marked", "wait-completed: 4 fields in a row", row("1", "lines", "2", "3")},
		{"record fields", "wait-records", "2 fields in a row", row("1", "2")},
		{"record id", "wait-records", `"x"`, record(0, "x")},
		{"record line", "wait-records", `"x"`, record(1, "x")},
		{"record time", "wait-records", `"x"`, record(3, "x")},
		{"record start", "wait-records", `"x"`, record(4, "x")},
		{"record flag", "wait-records", `"maybe"`, record(11, "maybe")},
		{"record time past its millisecond", "wait-records", `"x"`, record(15, "x")},
		{"record start past its millisecond", "wait-records", `"x"`, record(16, "x")},
		{"record of another", "wait-records", "file id 7 was not asked for", record(0, "7")},
	} {
		if tc.answer != nil {
			ch.storeWaits(t)
		}
		ch.reset()
		ch.setAnswer(func(name string, _ int, w http.ResponseWriter, _ *http.Request) bool {
			if name == tc.query {
				tc.answer(w)
			}
			return name == tc.query
		})
		want := waitAnswer(t, e, backendFiles, waitForms[0]...)
		e.fallback = &fallbackState{}
		if got := waitAnswer(t, e, backendDB, waitForms[0]...); got != want {
			t.Errorf("%s:\nfiles: %s\ndb: %s", tc.name, want, got)
		}
		if !strings.Contains(e.fallback.lines, tc.want) || len(e.fallback.lines) > 310 || e.fallback.reason != "" {
			t.Errorf("%s: reason %q, of the fallback %q", tc.name, e.fallback.lines, e.fallback.reason)
		}
		wantRead := keep
		if readAll[tc.name] {
			wantRead = all
		}
		if read := ch.readNames(files); !slices.Equal(read, wantRead) {
			t.Errorf("%s: read %v\nwant %v", tc.name, read, wantRead)
		}
	}
	// the reason of a call that ends with a fallback is told besides the reason of the fallback
	ch.setAnswer(func(name string, _ int, w http.ResponseWriter, _ *http.Request) bool {
		if name == "wait-covered" || name == "raw" {
			http.Error(w, "Code: 241. DB::Exception: synthetic", http.StatusInternalServerError)
		}
		return name == "wait-covered" || name == "raw"
	})
	e.backend, e.fallback = backendDB, &fallbackState{}
	journal := filepath.Join(t.TempDir(), "journal.jsonl")
	t.Setenv("TL_SHADOW_JOURNAL", journal)
	if code, _, errs := runTL(t, e, waitForms[0]...); code != 0 || e.fallback.lines == "" || e.fallback.reason == "" {
		t.Errorf("exit %d, %q, reasons %q and %q", code, errs, e.fallback.lines, e.fallback.reason)
	}
	for _, tc := range []struct {
		state fallbackState
		want  string
		told  bool
	}{
		{fallbackState{}, "", false},
		{fallbackState{lines: "no table"}, `{"primary":"db","lines":"no table","diff":-1,"files_s":0,"db_s":1.5,"files_code":0,"db_code":3}`, true},
		{fallbackState{lines: "no table", reason: "cut"}, `{"primary":"db","fallback":"cut","lines":"no table","diff":-1,"files_s":1.5,"db_s":0,"files_code":3,"db_code":0}`, true},
	} {
		if err := os.WriteFile(journal, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if told := journalFallback(options{}, env{home: e.home, fallback: &tc.state}, 3, 1500*time.Millisecond, os.Stderr); told != tc.told {
			t.Errorf("%+v: told %v", tc.state, told)
		}
		data, err := os.ReadFile(journal)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) == 0 && tc.want == "" {
			continue
		}
		var rec shadowRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatalf("%q: %v", data, err)
		}
		got := fmt.Sprintf(`{"primary":%q,`, rec.Primary)
		if rec.Fallback != "" {
			got += fmt.Sprintf(`"fallback":%q,`, rec.Fallback)
		}
		got += fmt.Sprintf(`"lines":%q,"diff":%d,"files_s":%v,"db_s":%v,"files_code":%d,"db_code":%d}`, rec.Lines, rec.Diff, rec.FilesS, rec.DBS, rec.FilesCode, rec.DBCode)
		if got != tc.want {
			t.Errorf("%+v: journal %s, want %s", tc.state, got, tc.want)
		}
	}
}

// Between the new tl and the restart of the loader that adds gen to wait_calls the server knows no such column: each
// form reads the lines of all its transcripts at once, says nothing of it on stderr, and the journal keeps the reason.
func TestDBWaitBeforeTheLoaderAddsGen(t *testing.T) {
	e, files, _ := waitCorpus(t)
	ch := waitServer(t, files)
	ch.storeWaits(t)
	ch.setAnswer(func(name string, _ int, w http.ResponseWriter, _ *http.Request) bool {
		if name != "wait-covered" {
			return false
		}
		w.Header().Set("X-ClickHouse-Exception-Code", "47")
		http.Error(w, "Code: 47. DB::Exception: Unknown expression or function identifier `gen` in scope SELECT file_id FROM wait_calls", http.StatusNotFound)
		return true
	})
	for _, args := range waitForms {
		want := waitAnswer(t, e, backendFiles, args...)
		ch.reset()
		e.fallback = &fallbackState{}
		if got := waitAnswer(t, e, backendDB, args...); got != want {
			t.Errorf("%q:\nfiles: %s\ndb: %s", args, want, got)
		}
		if !strings.Contains(e.fallback.lines, "code 47") || e.fallback.reason != "" {
			t.Errorf("%q: reason %q, of the fallback %q", args, e.fallback.lines, e.fallback.reason)
		}
		if ch.count["wait-covered"] != 1 || ch.count["wait-completed"]+ch.count["wait-records"] != 0 {
			t.Errorf("%q: asked %v", args, ch.count)
		}
	}
}

// A transcript whose records come not as they were counted is read by its lines.
func TestDBWaitCountsTheRecordsThatCome(t *testing.T) {
	e, files, _ := waitCorpus(t)
	ch := waitServer(t, files)
	lose := func(n int) func([]waitCallRow) []waitCallRow {
		return func(rows []waitCallRow) []waitCallRow { return slices.Delete(rows, n, n+1) }
	}
	for name, d := range map[string]waitDamage{
		"output":     {"plain", lose(5)},
		"all":        {"plain", func([]waitCallRow) []waitCallRow { return []waitCallRow{} }},
		"one more":   {"plain", func(rows []waitCallRow) []waitCallRow { return append(rows, rows[5]) }},
		"completion": {"rollout-ran", func(rows []waitCallRow) []waitCallRow { return rows[:len(rows)-1] }},
	} {
		for _, args := range [][]string{waitForms[0], waitForms[7]} {
			want := waitAnswer(t, e, backendFiles, args...)
			ch.storeWaits(t)
			ch.reset()
			ch.setAnswer(func(query string, n int, _ http.ResponseWriter, _ *http.Request) bool {
				for _, f := range ch.files {
					if query == "wait-records" && n == 1 && f.path == files[d.file] {
						ch.waits[f.id] = d.change(ch.waits[f.id])
					}
				}
				return false
			})
			var trace strings.Builder
			e.dbTrace = &trace
			if got := waitAnswer(t, e, backendDB, args...); got != want {
				t.Errorf("%s, %q:\nfiles: %s\ndb: %s", name, args, want, got)
			}
			e.dbTrace = nil
			read := append([]string{d.file}, unsureRollouts...)
			slices.Sort(read)
			if got := ch.readNames(files); !slices.Equal(got, read) || !strings.Contains(trace.String(), " came\n") {
				t.Errorf("%s, %q: read the lines of %v, want %v\n%s", name, args, got, read, trace.String())
			}
		}
	}
}

// A transcript rewritten after its records were compared sends the call to the files, though none of its lines is read.
func TestDBWaitChecksWhatTheRecordsAnswer(t *testing.T) {
	e, files, _ := waitCorpus(t)
	ch := waitServer(t, files)
	ch.storeWaits(t)
	for _, f := range ch.files {
		if f.path != files["plain"] {
			continue
		}
		ch.setAnswer(func(query string, _ int, _ http.ResponseWriter, _ *http.Request) bool {
			if query == "wait-records" { // the records of the old lines are still there, with another command
				for i := range ch.waits[f.id] {
					ch.waits[f.id][i].record.Command = strings.Replace(ch.waits[f.id][i].record.Command, waitProgram, "otherprog", 1)
				}
			}
			return false
		})
	}
	ch.row = func(name string, _ int, f *chFile, r *waitFileRow) { changeGen(name, f.path == files["plain"], r) }
	for _, args := range [][]string{waitForms[0], waitForms[7]} {
		if reason := waitFallback(t, e, args...); !strings.Contains(reason, "was loaded anew during the read") {
			t.Errorf("%q: reason %q", args, reason)
		}
		if read := ch.readNames(files); slices.Contains(read, "plain") || ch.count["wait-records"] == 0 {
			t.Errorf("%q: read the lines of %v, asked %v", args, read, ch.count)
		}
		ch.storeWaits(t)
	}
}

// A transcript rewritten in place with the same lines and times and loaded again by a loader without the table has
// its old rows still there, which agree with the new events: their generation sends it to its lines.
func TestDBWaitReadsLinesOfARewrittenTranscript(t *testing.T) {
	e, files, _ := waitCorpus(t)
	ch := waitServer(t, files)
	ch.storeWaits(t)
	old := ch.waits
	data, err := os.ReadFile(files["plain"])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files["plain"], []byte(strings.ReplaceAll(string(data), waitProgram+" run", "toolgrog run")), 0o600); err != nil {
		t.Fatal(err)
	}
	ch = waitServer(t, files)
	ch.waits = old
	ch.row = func(_ string, _ int, f *chFile, r *waitFileRow) {
		if f.path == files["plain"] {
			r.gen = waitGen + 1
		}
	}
	for _, args := range [][]string{waitForms[0], waitForms[7], {"00000011-0000", "--wait", waitProgram}} {
		ch.reset()
		var trace strings.Builder
		e.dbTrace = &trace
		if want, got := waitAnswer(t, e, backendFiles, args...), waitAnswer(t, e, backendDB, args...); got != want {
			t.Errorf("%q:\nfiles: %s\ndb: %s", args, want, got)
		}
		e.dbTrace = nil
		// --wait over all transcripts leaves it out once its events tell it runs no such program
		read, narrows := ch.readNames(files), slices.Contains(args, "--all") && !slices.Contains(args, "--wait-all")
		if slices.Contains(read, "plain") == narrows || !strings.Contains(trace.String(), "/"+filepath.Base(files["plain"])+": 6 events, 0 records") {
			t.Errorf("%q: read the lines of %v\n%s", args, read, trace.String())
		}
	}
}

// earlyUse — a call of waitProgram at a clock time of 2026-10-25.
func earlyUse(clock, message, id string) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-10-25T%sZ","message":{"id":%q,"role":"assistant","content":[{"type":"tool_use","id":%q,"name":"Bash","input":{"command":"%s a"}}]}}`, clock, message, id, waitProgram)
}

// earlyOut — the result of call id at a clock time of 2026-10-25.
func earlyOut(clock, id string) string {
	return fmt.Sprintf(`{"type":"user","timestamp":"2026-10-25T%sZ","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":"ok"}]}}`, clock, id)
}

// --wait-all tracks all records of a transcript: a call before the records read that shares an id or a message with
// them, or with such a call, may change a wait of the window. The records are read from the earliest such call, and
// the transcript goes to its lines only when that takes more rounds than allowed.
func TestDBWaitAllTakesEarlyCalls(t *testing.T) {
	use, out := earlyUse, earlyOut
	poll := func(at, id string, session int) string { return codexExecRow(at, id, fmt.Sprintf(codexPoll, session)) }
	start := func(at, id string) string { return codexExecRow(at, id, fmt.Sprintf(codexStart, "long")) }
	for _, tc := range []struct {
		name   string
		rows   []string
		codex  bool
		rounds int  // of wait-early
		cap    int  // waitEarlyRounds, 0 for the default
		read   bool // the lines of the transcript
	}{
		// the call id was given two hours before the window, never answered: the files take the second call for a repeat
		{"repeated id", []string{use("08:00:00", "m1", "k1"), use("10:20:00", "m2", "k1"), out("10:20:10", "k1")}, false, 1, 0, false},
		// the first call of the message starts the second
		{"message of an hour and more", []string{use("08:59:00", "m1", "k1"), use("10:20:00", "m1", "k2"), out("10:20:05", "k1"), out("10:20:10", "k2")}, false, 1, 0, false},
		// the call of the message has the id of a call before it: the files take it for a repeat and do not let it start
		// the second call of the message
		{"chain", []string{use("07:00:00", "m0", "k1"), use("08:59:00", "m1", "k1"), use("10:20:00", "m1", "k2"), out("10:20:05", "k1"), out("10:20:10", "k2")}, false, 2, 0, false},
		{"chain past the rounds", []string{use("07:00:00", "m0", "k1"), use("08:59:00", "m1", "k1"), use("10:20:00", "m1", "k2"), out("10:20:05", "k1"), out("10:20:10", "k2")}, false, 1, 1, true},
		{"answered before", []string{use("08:00:00", "m1", "k1"), out("08:00:10", "k1"), use("10:20:00", "m2", "k2"), out("10:20:10", "k2")}, false, 0, 0, false},
		{"answered in the window", []string{use("08:00:00", "m1", "k1"), use("10:20:00", "m2", "k2"), out("10:20:05", "k1"), out("10:20:10", "k2")}, false, 0, 0, false},
		// a poll of Codex made before the records and answered after them
		{"poll", []string{`{"timestamp":"2026-10-25T08:50:00Z","type":"session_meta","payload":{"id":"cx"}}`,
			start("08:58:00", "p1"), codexExecOutput(t, "08:58:30", "p1", `{"wall_time_seconds":30.0,"session_id":68634,"output":""}`),
			poll("08:59:30", "p2", 68634), codexExecOutput(t, "09:03:00", "p2", "done\n"),
			start("10:20:00", "w1"), codexExecOutput(t, "10:20:30", "w1", `{"wall_time_seconds":30.0,"session_id":68634,"output":""}`),
			poll("10:20:31", "w2", 68634), codexExecOutput(t, "10:21:00", "w2", "done\n")}, true, 1, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.cap > 0 {
				waitEarlyRounds = tc.cap
				t.Cleanup(func() { waitEarlyRounds = 8 })
			}
			e := fakeHome(t)
			files := map[string]string{"fixture": filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl")}
			args := [][]string{{"--all", "--since", "2026-10-25T10:00:00Z", "--wait-all"}, {"--all", "--since", "2026-10-25T10:00:00Z", "--wait", waitProgram}}
			if tc.codex {
				files["early"] = filepath.Join(e.home, ".local", "state", "worker", "t48", "codex", "sessions", "2026", "10", "25",
					"rollout-2026-10-25T08-50-00-00000048-0000-7000-8000-000000000001.jsonl")
				writeWorkFile(t, files["early"], tc.rows)
				args = [][]string{{"--all", "--codex", "--since", "2026-10-25T10:00:00Z", "--wait-all"}, {"--all", "--codex", "--since", "2026-10-25T10:00:00Z", "--wait", "tk"}}
			} else {
				files["early"] = writeReviewClaude(t, e, "-home-x-proj", "00000042-0000-4000-8000-000000000001", tc.rows...)
			}
			ch := waitServer(t, files)
			ch.storeWaits(t)
			for _, args := range args {
				ch.reset()
				var trace strings.Builder
				e.dbTrace = &trace
				want, got := waitAnswer(t, e, backendFiles, args...), waitAnswer(t, e, backendDB, args...)
				e.dbTrace = nil
				if got != want {
					t.Errorf("%q:\nfiles: %s\ndb: %s", args, want, got)
				}
				// --wait tracks only the window
				all := slices.Contains(args, "--wait-all")
				if read := slices.Contains(ch.readNames(files), "early"); read != (tc.read && all) || ch.count["wait-early"] != map[bool]int{true: tc.rounds}[all] {
					t.Errorf("%q: read the lines of %v, %d rounds\n%s", args, ch.readNames(files), ch.count["wait-early"], trace.String())
				}
			}
		})
	}
}

// A transcript begun before wait_calls was there has no records of its first lines. --wait-all compares it from its
// first record, and the command lines before that are searched for the ids of the records instead.
func TestDBWaitAllBeforeTheTable(t *testing.T) {
	use, out := earlyUse, earlyOut
	for _, tc := range []struct {
		name string
		rows []string
		born int    // the first line with records
		lost int    // a line whose records are lost
		why  string // of the read
	}{
		{"no shared id", []string{use("06:00:00", "m0", "k0"), out("06:00:10", "k0"), use("08:00:00", "m1", "k1"), out("08:00:10", "k1"), use("10:20:00", "m2", "k2"), out("10:20:10", "k2")}, 3, 0, ""},
		{"all lines recorded", []string{use("06:00:00", "m0", "k0"), out("06:00:10", "k0"), use("10:20:00", "m2", "k2"), out("10:20:10", "k2")}, 1, 0, ""},
		{"repeated id", []string{use("06:00:00", "m0", "k2"), use("08:00:00", "m1", "k1"), out("08:00:10", "k1"), use("10:20:00", "m2", "k2"), out("10:20:10", "k2")}, 2, 0, "1 command lines without records"},
		{"message of an hour and more", []string{use("08:59:00", "m1", "k1"), use("10:20:00", "m1", "k2"), out("10:20:05", "k1"), out("10:20:10", "k2")}, 2, 0, "2 command lines without records"},
		{"id of an output", []string{use("06:00:00", "m0", "k0"), use("08:00:00", "m1", "k1"), out("08:00:10", "k1"), use("10:20:00", "m2", "k2"), out("10:20:05", "k0"), out("10:20:10", "k2")}, 2, 0, "1 command lines without records"},
		// the second line is taken for its message, and the first shares its id
		{"id of a call taken before the window", []string{use("06:00:00", "m0", "k1"), use("08:59:00", "m1", "k1"), use("10:20:00", "m1", "k2"), out("10:20:10", "k2")}, 2, 0, "1 command lines without records"},
		// the third line is taken for its id, and the first shares its message
		{"message of a call taken before the window", []string{use("06:00:00", "m5", "k0"), out("06:00:10", "k0"), use("08:00:00", "m5", "k2"), use("10:20:00", "m2", "k2"), out("10:20:10", "k2")}, 3, 0, "1 command lines without records"},
		{"no records, none in the window", []string{use("06:00:00", "m0", "k0"), out("06:00:10", "k0"), userRecord("2026-10-25T10:30:00.000Z", "later")}, 4, 0, ""},
		{"no records, none in the window, the last a command", []string{userRecord("2026-10-25T10:30:00.000Z", "later"), use("06:00:00", "m0", "k0")}, 3, 0, ""},
		{"a record lost before the window", []string{use("06:00:00", "m0", "k0"), out("06:00:10", "k0"), use("08:00:00", "m1", "k1"), out("08:00:10", "k1"), use("10:20:00", "m2", "k2"), out("10:20:10", "k2")}, 1, 3, "6 events, 5 records"},
		{"records begin in the window", []string{use("06:00:00", "m0", "k0"), out("06:00:10", "k0"), use("10:20:00", "m2", "k2"), out("10:20:10", "k2")}, 4, 0, "2 events, 1 records"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := fakeHome(t)
			files := map[string]string{
				"fixture": filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl"),
				"early":   writeReviewClaude(t, e, "-home-x-proj", "00000042-0000-4000-8000-000000000001", tc.rows...),
			}
			ch := waitServer(t, files)
			ch.storeWaits(t)
			for _, f := range ch.files {
				if f.path == files["early"] {
					ch.waits[f.id] = slices.DeleteFunc(ch.waits[f.id], func(r waitCallRow) bool { return r.record.Line < tc.born || r.record.Line == tc.lost })
				}
			}
			var trace strings.Builder
			e.dbTrace = &trace
			args := []string{"--all", "--since", "2026-10-25T10:00:00Z", "--wait-all"}
			if want, got := waitAnswer(t, e, backendFiles, args...), waitAnswer(t, e, backendDB, args...); got != want {
				t.Errorf("files: %s\ndb: %s", want, got)
			}
			if read := slices.Contains(ch.readNames(files), "early"); read != (tc.why != "") || !strings.Contains(trace.String(), tc.why) {
				t.Errorf("read the lines of %v\n%s", ch.readNames(files), trace.String())
			}
		})
	}
}

// When the first records are not told as asked, --wait-all reads the lines of all its transcripts.
func TestDBWaitAllWithoutFirstRecordsReadsLines(t *testing.T) {
	e := fakeHome(t)
	files := map[string]string{
		"fixture": filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl"),
		"early":   writeReviewClaude(t, e, "-home-x-proj", "00000042-0000-4000-8000-000000000001", earlyUse("10:20:00", "m2", "k2"), earlyOut("10:20:10", "k2")),
	}
	ch := waitServer(t, files)
	ch.storeWaits(t)
	args := []string{"--all", "--since", "2026-10-25T10:00:00Z", "--wait-all"}
	for _, tc := range []struct {
		name, want string
		answer     func(http.ResponseWriter)
	}{
		{"refused", "code 241", func(w http.ResponseWriter) {
			w.Header().Set("X-ClickHouse-Exception-Code", "241")
			http.Error(w, "Code: 241. DB::Exception: synthetic", http.StatusInternalServerError)
		}},
		{"fields", "wait-recorded: 3 fields in a row", func(w http.ResponseWriter) { _, _ = w.Write([]byte("1\t2\t3\n")) }},
		{"line", `"x"`, func(w http.ResponseWriter) { _, _ = w.Write([]byte("1\tx\n")) }},
	} {
		ch.reset()
		ch.setAnswer(func(name string, _ int, w http.ResponseWriter, _ *http.Request) bool {
			if name == "wait-recorded" {
				tc.answer(w)
			}
			return name == "wait-recorded"
		})
		want := waitAnswer(t, e, backendFiles, args...)
		e.fallback = &fallbackState{}
		if got := waitAnswer(t, e, backendDB, args...); got != want {
			t.Errorf("%s:\nfiles: %s\ndb: %s", tc.name, want, got)
		}
		if !strings.Contains(e.fallback.lines, tc.want) || e.fallback.reason != "" {
			t.Errorf("%s: reason %q, of the fallback %q", tc.name, e.fallback.lines, e.fallback.reason)
		}
		if read := ch.readNames(files); !slices.Contains(read, "early") {
			t.Errorf("%s: read %v", tc.name, read)
		}
	}
}

// Times finer than a millisecond come back whole: a wait of 2000.1 ms is not one of 2001.
func TestDBWaitTimesPastTheMillisecond(t *testing.T) {
	e := fakeHome(t)
	var rows []string
	for _, r := range waitRowsOf(1, 2, "u", waitProgram+" run") {
		if strings.Contains(r, "tool_use_id") {
			rows = append(rows, strings.Replace(r, `Z","message"`, `.001000Z","message"`, 1))
		} else {
			rows = append(rows, strings.Replace(r, `Z","message"`, `.000999Z","message"`, 1))
		}
	}
	files := map[string]string{
		"fixture": filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl"),
		"micro":   writeReviewClaude(t, e, "-home-x-proj", "00000043-0000-4000-8000-000000000001", rows...),
	}
	ch := waitServer(t, files)
	ch.storeWaits(t)
	for _, args := range [][]string{{"--all", "--since", "2026-10-25T09:00:00Z", "--wait-all"}, {"--all", "--since", "2026-10-25T09:00:00Z", "--wait", waitProgram}} {
		ch.reset()
		want, got := waitAnswer(t, e, backendFiles, args...), waitAnswer(t, e, backendDB, args...)
		if got != want || len(ch.read) > 0 || !strings.Contains(want, "9000") && !strings.Contains(want, "3 wait event(s)") {
			t.Errorf("%q: read %v\nfiles: %s\ndb: %s", args, ch.read, want, got)
		}
	}
}

// Rows of lines past the snapshot are of the next load.
func TestDBWaitReadsRecordsOfTheSnapshot(t *testing.T) {
	e, files, _ := waitCorpus(t)
	ch := waitServer(t, files)
	ch.storeWaits(t)
	for _, f := range ch.files {
		if f.path == files["plain"] {
			f.lines -= 2
			f.evLines -= 2
		}
	}
	got := waitAnswer(t, e, backendDB, "00000011-0000", "--wait", waitProgram)
	if !strings.Contains(got, "2 wait event(s)") || len(ch.read) > 0 {
		t.Errorf("read the lines of %v: %s", ch.read, got)
	}
}

// Both tables drop rows of the same age, so their equality proves nothing for a transcript that has such lines.
func TestDBWaitReadsLinesOfOldTranscripts(t *testing.T) {
	e, files, _ := waitCorpus(t)
	ch := waitServer(t, files)
	ch.storeWaits(t)
	kept := transcript.EventRetention - 24*time.Hour
	first := time.Date(2026, 10, 25, 10, 1, 0, 0, time.UTC) // of plain
	for _, tc := range []struct {
		name  string
		now   time.Time
		since string
		read  bool
		wait  bool // --wait instead of --wait-all
	}{
		{"kept", first.Add(kept), "", false, false},
		{"old", first.Add(kept + time.Millisecond), "", true, false},
		// --wait-all tracks the whole transcript, events have lost its start
		{"old, kept window", first.Add(kept + time.Millisecond), "2026-10-25T11:02:00Z", true, false},
		{"old, kept window, --wait", first.Add(kept + time.Millisecond), "2026-10-25T11:02:00Z", false, true},
		{"old, old window", first.Add(kept + time.Millisecond), "2026-10-25T11:01:00Z", true, false},
		{"old, old window, --wait", first.Add(kept + time.Millisecond), "2026-10-25T11:01:00Z", true, true},
		{"kept, old window", first.Add(kept), "2026-10-25T09:00:00Z", false, false},
	} {
		ch.reset()
		e.now = tc.now
		args := []string{"00000011-0000", "--wait-all"}
		if tc.wait {
			args = []string{"00000011-0000", "--wait", waitProgram}
		}
		if tc.since != "" {
			args = append(args, "--since", tc.since)
		}
		if want, got := waitAnswer(t, e, backendFiles, args...), waitAnswer(t, e, backendDB, args...); got != want {
			t.Errorf("%s:\nfiles: %s\ndb: %s", tc.name, want, got)
		}
		if read := len(ch.read) > 0; read != tc.read {
			t.Errorf("%s: read the lines of %v", tc.name, ch.read)
		}
	}
	// no event with a time: nothing tells how old the lines are
	ch.reset()
	e.now = first.Add(kept)
	for _, f := range ch.files {
		f.first = time.Time{}
	}
	waitAnswer(t, e, backendDB, "00000011-0000", "--wait-all")
	if len(ch.read) == 0 {
		t.Error("a transcript of unknown age was answered from the records")
	}
}

// The call goes to the machine queue by what it reads: the records of the transcripts wait_calls holds, a quarter of the
// rollout lines the server searches for their completions, the lines of the other transcripts.
func TestDBWaitAdmissionCountsRecords(t *testing.T) {
	e, files, _ := waitCorpus(t)
	ch := waitServer(t, files)
	ch.storeWaits(t)
	for id, rows := range ch.waits {
		for i := range rows {
			if rows[i].rec == "out" {
				ch.waits[id][i].record.ErrText = "an error"
			}
		}
	}
	var records, search, unsure, rollouts int64
	for _, f := range ch.files {
		for _, r := range ch.waits[f.id] {
			if r.rec != "done" && !r.record.Time.Before(time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC)) {
				records += int64(len(r.record.Command) + len(r.record.ErrText))
			}
		}
		if waitrec.IsRollout(f.path) {
			var size int64
			for _, l := range f.raw {
				size += int64(len(l)) + 1
			}
			rollouts += size
			search += size * int64(f.lines-1) / int64(f.lines) // the first line is no record
			if f.path != files["rollout-plain"] && f.path != files["ext"] {
				unsure += size
				delete(ch.coverage, f.id)
				ch.waits[f.id] = slices.DeleteFunc(ch.waits[f.id], func(r waitCallRow) bool { return r.rec == "done" && f.path != files["rollout-escaped"] })
			}
		}
	}
	records += search / 4
	if records+1 >= unsure || unsure >= rollouts {
		t.Fatalf("records %d, unsure %d, rollouts %d: the thresholds do not differ", records, unsure, rollouts)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "graft"), []byte("#!/bin/sh\necho queued\nexit 5\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin:/bin")
	unsetEnv(t, "GRAFT_THREADS")
	old := heavyThreshold
	t.Cleanup(func() { heavyThreshold = old })
	for _, tc := range []struct {
		args            []string
		threshold       int64
		queued, records bool
	}{
		{waitForms[7], records, true, true},
		{waitForms[7], records + 1, true, true},
		{waitForms[7], unsure, true, true},
		{waitForms[7], unsure + 1, false, true},
		{waitForms[0], records, true, true},
		{waitForms[0], unsure, true, true},
		{waitForms[0], 1 << 30, false, true},
	} {
		ch.reset()
		heavyThreshold = tc.threshold
		e.fallback = &fallbackState{}
		got := waitAnswer(t, e, backendDB, tc.args...)
		if queued := strings.HasPrefix(got, "exit 5\nqueued"); queued != tc.queued || (ch.count["wait-records"] > 0) != tc.records {
			t.Errorf("%q at %d: asked %v, %s", tc.args, tc.threshold, ch.count, got)
		}
	}
	// without the table the rollouts are searched
	ch.waits = nil
	heavyThreshold = rollouts
	e.fallback = &fallbackState{}
	if got := waitAnswer(t, e, backendDB, waitForms[0]...); !strings.HasPrefix(got, "exit 5\nqueued") || e.fallback.lines != "" {
		t.Errorf("without the table: %s, journal %q", got, e.fallback.lines)
	}
	ch.storeWaits(t)
	ch.setAnswer(func(name string, _ int, w http.ResponseWriter, _ *http.Request) bool {
		if name == "wait-records" {
			http.Error(w, "Code: 241. DB::Exception: synthetic", http.StatusInternalServerError)
		}
		return name == "wait-records"
	})
	if got := waitAnswer(t, e, backendDB, waitForms[0]...); !strings.HasPrefix(got, "exit 5\nqueued") {
		t.Errorf("after records that were refused: %s", got)
	}
}

// Server-side raw bytes and wait_calls records do not count as local file reads for admission.
func TestDBWaitAdmissionAddsLinesToRecords(t *testing.T) {
	e, files, _ := waitCorpus(t)
	only := map[string]string{"plain": files["plain"], "rollout-plain": files["rollout-plain"]}
	for name, path := range files {
		if only[name] == "" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
	}
	ch := waitServer(t, only)
	ch.storeWaits(t)
	var size int64
	for _, f := range ch.files {
		if f.path == only["rollout-plain"] {
			ch.waits[f.id] = nil
			delete(ch.coverage, f.id)
			for _, l := range f.raw {
				size += int64(len(l)) + 1
			}
			continue
		}
		for _, r := range ch.waits[f.id] {
			size += int64(len(r.record.Command) + len(r.record.ErrText))
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "graft"), []byte("#!/bin/sh\necho queued\nexit 5\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin:/bin")
	unsetEnv(t, "GRAFT_THREADS")
	old := heavyThreshold
	t.Cleanup(func() { heavyThreshold = old })
	want := waitAnswer(t, e, backendFiles, waitForms[7]...)
	ch.reset()
	heavyThreshold = size
	got := waitAnswer(t, e, backendDB, waitForms[7]...)
	if got != want || strings.HasPrefix(got, "exit 5\nqueued") || ch.count["wait-records"] == 0 || ch.count["raw"] == 0 {
		t.Errorf("at %d of %d: asked %v, files %q, db %q", heavyThreshold, size, ch.count, want, got)
	}
}

// Many records are asked in parts, each transcript in one.
func TestDBWaitAsksRecordsInParts(t *testing.T) {
	e, files, _ := waitCorpus(t)
	ch := waitServer(t, files)
	ch.storeWaits(t)
	oldRows, oldBytes := waitBatchRows, waitBatchBytes
	t.Cleanup(func() { waitBatchRows, waitBatchBytes = oldRows, oldBytes })
	want := waitAnswer(t, e, backendFiles, waitForms[7]...)
	for _, tc := range []struct {
		rows    int
		bytes   int64
		most    int // transcripts of one query
		queries int
	}{{6, 1 << 20, 1, 18}, {12, 1 << 20, 2, 11}, {1 << 20, 1, 1, 18}, {1 << 20, 100, 3, 11}, {1 << 20, 1 << 20, len(files), 1}} {
		waitBatchRows, waitBatchBytes = tc.rows, tc.bytes
		ch.reset()
		if got := waitAnswer(t, e, backendDB, waitForms[7]...); got != want {
			t.Errorf("%+v:\nfiles: %s\ndb: %s", tc, want, got)
		}
		asked, most := []string{}, 0
		for _, q := range ch.asked {
			if q.Get("log_comment") == "tl:wait-records" {
				ids := chArray(q.Get("param_files"))
				asked, most = append(asked, ids...), max(most, len(ids))
			}
		}
		if n := ch.count["wait-records"]; n != tc.queries {
			t.Errorf("%+v: %d queries", tc, n)
		}
		slices.Sort(asked)
		if all := len(asked); all != len(slices.Compact(asked)) || all < len(files)-4 || most > tc.most || tc.most < len(files) && most != tc.most || tc.most == len(files) && most != all {
			t.Errorf("%+v: %d transcripts asked, %d at once", tc, all, most)
		}
	}
}

// A command that a completion without an end or of another time takes is not taken by the next one, as in the files.
func TestDBWaitCompletionsAsFiles(t *testing.T) {
	e := fakeHome(t)
	path := filepath.Join(e.home, ".local", "state", "worker", "t1", "codex", "sessions", "2026", "10", "25", "rollout-2026-10-25T10-00-00-00000031-0000-7000-8000-000000000001.jsonl")
	row := func(started, completed int64, command string) string {
		return fmt.Sprintf(`{"timestamp":"2026-10-25T10:20:00Z","type":"event_msg","payload":{"type":"item_completed","started_at_ms":%d,"completed_at_ms":%d,"item":{"type":"CommandExecution","command":["/bin/bash","-lc",%q],"exit_code":0,"aggregated_output":"ok"}}}`, started, completed, command)
	}
	at := func(sec int) int64 { return time.Date(2026, 10, 25, 10, 10, sec, 0, time.UTC).UnixMilli() }
	call := func(id, clock string) string {
		return codexExecRow(clock, id, fmt.Sprintf("await tools.exec_command({cmd:%q})", waitProgram+" run"))
	}
	rows := []string{`{"timestamp":"2026-10-25T10:00:00Z","type":"session_meta","payload":{"id":"x"}}`,
		call("a", "10:10:00"), row(at(0), 0, waitProgram+" run"), codexExecOutput(t, "10:10:05", "a", "ok\n"),
		call("b", "10:10:10"), row(at(10), at(17)+1, waitProgram+" run"), codexExecOutput(t, "10:10:30", "b", "ok\n"),
		call("c", "10:10:40"), row(at(40), at(41), waitProgram+" run"), row(at(40), at(52), "otherprog"),
		strings.Replace(row(at(42), at(43), waitProgram+" run"), `"exit_code":0`, `"exit_code":-1`, 1), codexExecOutput(t, "10:10:59", "c", "ok\n"),
		call("d", "10:11:00"), codexExecOutput(t, "10:11:05", "d", "ok\n"), row(at(60), at(80), waitProgram+" run"),
		// the command still runs: its completion has no end, and the next one is of another call
		call("e", "10:12:00"), row(at(120), 0, waitProgram+" run"), row(at(121), at(122), waitProgram+" run"), codexExecOutput(t, "10:12:20", "e", "ok\n"),
	}
	writeWorkFile(t, path, rows)
	untimed := func(row, stamp string) string { return strings.Replace(row, `"timestamp":"`+stamp+`",`, "", 1) }
	pair := waitRowsOf(1, 5, "untimed", waitProgram+" run")
	plain := writeReviewClaude(t, e, "-home-x-proj", "00000032-0000-4000-8000-000000000001", untimed(pair[0], "2026-10-25T10:01:00Z"), pair[1], pair[2], pair[3])
	// a tool that takes no part in the chain of a message does not end it
	use := func(clock, message, id, name, command string) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-10-25T%sZ","message":{"id":%q,"role":"assistant","content":[{"type":"tool_use","id":%q,"name":%q,"input":{"command":%q}}]}}`, clock, message, id, name, command)
	}
	toolResult := func(clock, id string) string {
		return fmt.Sprintf(`{"type":"user","timestamp":"2026-10-25T%sZ","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":"ok"}]}}`, clock, id)
	}
	chained := writeReviewClaude(t, e, "-home-x-proj", "00000033-0000-4000-8000-000000000001", use("10:20:00", "m1", "k1", "Bash", waitProgram+" a"), use("10:20:01", "m1", "k2", "Bash", waitProgram+" b"),
		use("10:20:02", "m2", "k3", "Read", ""), toolResult("10:20:10", "k1"), toolResult("10:20:30", "k2"), toolResult("10:20:31", "k3"))
	ch := waitServer(t, map[string]string{"x": path, "untimed": plain, "chained": chained, "fixture": filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl")})
	ch.storeWaits(t)
	for _, args := range [][]string{
		{"--all", "--codex", "--since", "2026-10-25T09:00:00Z", "--wait", waitProgram},
		{"--all", "--codex", "--since", "2026-10-25T09:00:00Z", "--wait-all"},
		{"--all", "--codex", "--since", "2026-10-25T10:10:08Z", "--wait-all"},
		{"--all", "--codex", "--since", "2026-10-25T10:12:00Z", "--until", "2026-10-25T10:12:30Z", "--wait", waitProgram},
		{"--all", "--codex", "--wait-all"},
		{"--all", "--codex", "--wait", waitProgram},
		{"--all", "--codex", "--since", "1970-01-01T00:00:00Z", "--wait-all"},
		{"--all", "--codex", "--since", "2026-10-25T11:11:10Z", "--wait-all"}, // after the first completions
	} {
		want, got := waitAnswer(t, e, backendFiles, args...), waitAnswer(t, e, backendDB, args...)
		if got != want {
			t.Errorf("%q: read %v\nfiles: %s\ndb: %s", args, ch.read, want, got)
		}
	}
}

// A command is parsed once however many calls and trackers ask for it, and each is given what the parser gives.
func TestDBWaitParsesACommandOnce(t *testing.T) {
	var mu sync.Mutex
	parsed := map[string]int{}
	parse := parsedOnce(func(command string) ([]cachedShellCall, bool) {
		mu.Lock()
		parsed[command]++
		mu.Unlock()
		return []cachedShellCall{{Name: command}}, command == "bad"
	})
	ask := func(command string) {
		if calls, invalid := parse(command); len(calls) != 1 || calls[0].Name != command || invalid != (command == "bad") {
			t.Errorf("%q: %v %v", command, calls, invalid)
		}
	}
	for _, command := range []string{"a", "b", "a", "bad", "a", "b", "bad"} {
		ask(command)
	}
	if want := map[string]int{"a": 1, "b": 1, "bad": 1}; !maps.Equal(parsed, want) {
		t.Errorf("parsed %v, want %v", parsed, want)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for _, command := range []string{"a", "c", fmt.Sprint(i), "c"} {
				ask(command)
			}
		})
	}
	wg.Wait()
	if parsed["a"] != 1 || parsed["7"] != 1 || len(parsed) != 3+1+8 {
		t.Errorf("parsed %v", parsed)
	}
}

// The answer waits for the trackers: a transcript whose command is long to parse is still tracked when the last query
// ends, and its waits are in the answer as in the files.
func TestDBWaitAnswersAfterTheTrackers(t *testing.T) {
	e := fakeHome(t)
	// thousands of calls in one command: tens of milliseconds to parse, without the race detector
	slow := waitProgram + " run" + strings.Repeat(" | cat", 4000)
	path := writeReviewClaude(t, e, "-home-x-proj", "00000035-0000-4000-8000-000000000001", waitRowsOf(1, 5, "slow", slow)...)
	ch := waitServer(t, map[string]string{"slow": path, "fixture": filepath.Join(e.home, ".claude", "projects", "-home-x-proj", sessionID+".jsonl")})
	ch.storeWaits(t)
	for _, tc := range []struct {
		args  []string
		waits string // the waits of the slow transcript in the answer
	}{
		{[]string{"--all", "--since", "2026-10-25T09:00:00Z", "--wait-all"}, "\t" + waitProgram + "\trun\t3\t"},
		{[]string{"--all", "--since", "2026-10-25T09:00:00Z", "--wait", waitProgram}, "tl: 3 wait event(s)"},
	} {
		want, got := waitAnswer(t, e, backendFiles, tc.args...), waitAnswer(t, e, backendDB, tc.args...)
		if got != want || !strings.Contains(want, tc.waits) || len(ch.read) > 0 || ch.count["wait-records"] == 0 {
			t.Errorf("%q: read %v, asked %v\nfiles: %s\ndb: %s", tc.args, ch.read, ch.count, want, got)
		}
	}
}
